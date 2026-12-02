package upgrade

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/hakastein/go-youtrack"

	"github.com/hakastein/ytrack/internal/diag"
	"github.com/hakastein/ytrack/internal/render"
)

const (
	latestRelease = "https://api.github.com/repos/hakastein/ytrack/releases/latest"
	checksums     = "SHA256SUMS"
	answerLimit   = 1 << 20
)

var releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)

type release struct {
	Tag    string  `json:"tag_name"`
	Assets []asset `json:"assets"`
}

type asset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

func Run(ctx context.Context, client *http.Client, current, exe string) (string, *diag.Fault) {
	if !releaseVersion.MatchString(current) {
		message := "the version of this binary is unknown, so it is not replaced with a release"
		return "", &diag.Fault{Code: youtrack.CodeBadUsage, Message: message,
			Details: []youtrack.Pair{{Key: "version", Value: versionNode(current)}}}
	}
	latest, fault := latestOf(ctx, client)
	if fault != nil {
		return "", fault
	}
	if latest.Tag == current {
		return latest.Tag, nil
	}
	binary, sums, fault := assetsFor(latest)
	if fault != nil {
		return "", fault
	}
	sum, fault := checksumOf(ctx, client, sums, binary.Name)
	if fault != nil {
		return "", fault
	}
	if fault := replace(ctx, client, binary, sum, exe); fault != nil {
		return "", fault
	}
	return latest.Tag, nil
}

func versionNode(current string) *youtrack.Node {
	if current == "" {
		return youtrack.NewNull()
	}
	return youtrack.NewString(current)
}

func latestOf(ctx context.Context, client *http.Client) (release, *diag.Fault) {
	body, fault := get(ctx, client, latestRelease)
	if fault != nil {
		return release{}, fault
	}
	defer body.Close()
	var latest release
	if err := json.NewDecoder(io.LimitReader(body, answerLimit)).Decode(&latest); err != nil {
		return release{}, invalid(latestRelease, "the latest release cannot be read: "+err.Error())
	}
	if !releaseVersion.MatchString(latest.Tag) {
		return release{}, invalid(latestRelease, "the latest release is tagged "+render.Quote(latest.Tag)+
			", which is not a version of ytrack")
	}
	return latest, nil
}

func assetsFor(latest release) (binary, sums asset, fault *diag.Fault) {
	name := "ytrack-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var foundBinary, foundSums bool
	for _, a := range latest.Assets {
		switch a.Name {
		case name:
			binary, foundBinary = a, true
		case checksums:
			sums, foundSums = a, true
		}
	}
	for _, missing := range []struct {
		found bool
		name  string
	}{{foundBinary, name}, {foundSums, checksums}} {
		if !missing.found {
			return asset{}, asset{}, invalid(latestRelease, "release "+latest.Tag+" has no file "+
				render.Quote(missing.name))
		}
	}
	return binary, sums, nil
}

func checksumOf(ctx context.Context, client *http.Client, sums asset, name string) ([]byte, *diag.Fault) {
	body, fault := get(ctx, client, sums.URL)
	if fault != nil {
		return nil, fault
	}
	defer body.Close()
	lines := bufio.NewScanner(io.LimitReader(body, answerLimit))
	for lines.Scan() {
		hexSum, file, ok := strings.Cut(lines.Text(), "  ")
		if !ok || file != name {
			continue
		}
		sum, err := hex.DecodeString(hexSum)
		if err != nil || len(sum) != sha256.Size {
			return nil, invalid(sums.URL, "the checksum of "+render.Quote(name)+" is not a SHA-256 sum")
		}
		return sum, nil
	}
	if err := lines.Err(); err != nil {
		return nil, failed(sums.URL, err)
	}
	return nil, invalid(sums.URL, checksums+" has no line for "+render.Quote(name))
}

// Windows refuses to overwrite a running binary but lets it be renamed: exe steps aside to exe.old, and the next
// upgrade removes it.
func replace(ctx context.Context, client *http.Client, binary asset, sum []byte, exe string) *diag.Fault {
	old := exe + ".old"
	if err := os.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return accessFault(old, "the binary left by the previous upgrade cannot be removed", err)
	}
	info, err := os.Stat(exe)
	if err != nil {
		return accessFault(exe, "the binary cannot be read", err)
	}
	next, err := os.CreateTemp(filepath.Dir(exe), ".ytrack-upgrade-*")
	if err != nil {
		return accessFault(exe, "the release cannot be written next to the binary", err)
	}
	kept := false
	defer func() {
		if !kept {
			os.Remove(next.Name())
		}
	}()
	fault := download(ctx, client, binary, sum, next)
	if err := next.Close(); err != nil && fault == nil {
		fault = accessFault(exe, "the release cannot be written next to the binary", err)
	}
	if fault != nil {
		return fault
	}
	if err := os.Chmod(next.Name(), info.Mode().Perm()); err != nil {
		return accessFault(exe, "the release cannot be made executable", err)
	}
	if runtime.GOOS == "windows" {
		if err := os.Rename(exe, old); err != nil {
			return accessFault(exe, "the binary cannot be moved aside", err)
		}
	}
	if err := os.Rename(next.Name(), exe); err != nil {
		if runtime.GOOS == "windows" {
			if back := os.Rename(old, exe); back != nil {
				err = errors.Join(err, back)
			}
		}
		return accessFault(exe, "the release cannot take the place of the binary", err)
	}
	kept = true
	return nil
}

func download(ctx context.Context, client *http.Client, binary asset, sum []byte, to io.Writer) *diag.Fault {
	body, fault := get(ctx, client, binary.URL)
	if fault != nil {
		return fault
	}
	defer body.Close()
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(to, hash), body); err != nil {
		var onPath *fs.PathError
		if errors.As(err, &onPath) {
			return accessFault(onPath.Path, "the release cannot be written next to the binary", err)
		}
		return failed(binary.URL, err)
	}
	if got := hash.Sum(nil); string(got) != string(sum) {
		return invalid(binary.URL, fmt.Sprintf("%s has SHA-256 %x, and %s gives %x", render.Quote(binary.Name), got,
			checksums, sum))
	}
	return nil
}

func get(ctx context.Context, client *http.Client, url string) (io.ReadCloser, *diag.Fault) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, invalid(url, "the address cannot be requested: "+err.Error())
	}
	request.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	response, err := client.Do(request)
	if err != nil {
		return nil, failed(url, err)
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, &diag.Fault{Code: youtrack.CodeUpstreamFailed, Message: "GitHub answered " + response.Status,
			Details: []youtrack.Pair{{Key: "url", Value: youtrack.NewString(url)}}}
	}
	return response.Body, nil
}

func failed(url string, err error) *diag.Fault {
	return &diag.Fault{Code: youtrack.CodeUpstreamFailed, Message: err.Error(),
		Details: []youtrack.Pair{{Key: "url", Value: youtrack.NewString(url)}}}
}

func invalid(url, message string) *diag.Fault {
	return &diag.Fault{Code: youtrack.CodeUpstreamInvalid, Message: message,
		Details: []youtrack.Pair{{Key: "url", Value: youtrack.NewString(url)}}}
}

func accessFault(path, message string, err error) *diag.Fault {
	var onPath *fs.PathError
	var onLink *os.LinkError
	switch {
	case errors.As(err, &onPath):
		err = onPath.Err
	case errors.As(err, &onLink):
		err = onLink.Err
	}
	return &diag.Fault{Code: youtrack.CodeDenied, Message: message + ": " + err.Error(),
		Details: []youtrack.Pair{{Key: "directory", Value: youtrack.NewString(filepath.Dir(path))}}}
}
