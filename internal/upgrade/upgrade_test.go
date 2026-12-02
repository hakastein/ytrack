package upgrade_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/hakastein/go-youtrack"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hakastein/ytrack/internal/upgrade"
)

const (
	current = "v26.9.26.19"
	latest  = "v26.11.6.98"
	oldBody = "the binary that runs"
	newBody = "the binary of the latest release"
)

var platformAsset = func() string {
	name := "ytrack-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}()

type github struct {
	mu       sync.Mutex
	files    map[string]string
	statuses map[string]int
	asked    []string
}

func (g *github) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, r.URL.Path)
	if status, ok := g.statuses[r.URL.Path]; ok {
		w.WriteHeader(status)
		return
	}
	body, ok := g.files[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(body))
}

func (g *github) requests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.asked...)
}

func serve(t *testing.T, g *github) *http.Client {
	t.Helper()
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)
	transport := server.Client().Transport
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = "http", server.Listener.Addr().String()
		return transport.RoundTrip(r)
	})}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func releaseJSON(t *testing.T, tag string, assets ...string) string {
	t.Helper()
	type asset struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	}
	listed := make([]asset, 0, len(assets))
	for _, name := range assets {
		listed = append(listed, asset{Name: name, URL: "https://github.com/download/" + tag + "/" + name})
	}
	body, err := json.Marshal(struct {
		Tag    string  `json:"tag_name"`
		Assets []asset `json:"assets"`
	}{tag, listed})
	require.NoError(t, err)
	return string(body)
}

func sumLine(body, name string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func publishedRelease(t *testing.T) *github {
	t.Helper()
	return &github{files: map[string]string{
		"/repos/hakastein/ytrack/releases/latest":   releaseJSON(t, latest, "ytrack-plan9-mips", platformAsset, "SHA256SUMS"),
		"/download/" + latest + "/SHA256SUMS":       sumLine("another binary", "ytrack-plan9-mips") + sumLine(newBody, platformAsset),
		"/download/" + latest + "/" + platformAsset: newBody,
	}}
}

func installed(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "ytrack")
	require.NoError(t, os.WriteFile(exe, []byte(oldBody), 0o751))
	return exe
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestRunPutsTheLatestReleaseInPlaceOfTheBinary(t *testing.T) {
	t.Parallel()
	exe := installed(t)

	got, fault := upgrade.Run(t.Context(), serve(t, publishedRelease(t)), current, exe)

	require.Nil(t, fault)
	assert.Equal(t, latest, got)
	body, err := os.ReadFile(exe)
	require.NoError(t, err)
	assert.Equal(t, newBody, string(body))
	info, err := os.Stat(exe)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o751), info.Mode().Perm())
}

func TestRunLeavesABinaryOfTheLatestReleaseAsItIs(t *testing.T) {
	t.Parallel()
	exe := installed(t)
	g := publishedRelease(t)

	got, fault := upgrade.Run(t.Context(), serve(t, g), latest, exe)

	require.Nil(t, fault)
	assert.Equal(t, latest, got)
	assert.Equal(t, []string{"/repos/hakastein/ytrack/releases/latest"}, g.requests())
	body, err := os.ReadFile(exe)
	require.NoError(t, err)
	assert.Equal(t, oldBody, string(body))
}

func TestRunRefusesABinaryWithoutAReleaseVersionBeforeTheNetwork(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		version string
	}{
		{name: "a binary the Go toolchain did not build", version: ""},
		{name: "a build outside a checkout", version: "(devel)"},
		{name: "make build without VERSION", version: "v0.0.0-20261106141733-96f2fff8c2ee"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exe := installed(t)
			g := publishedRelease(t)

			_, fault := upgrade.Run(t.Context(), serve(t, g), tc.version, exe)

			require.NotNil(t, fault)
			assert.Equal(t, youtrack.CodeBadUsage, fault.Code)
			assert.Empty(t, g.requests())
		})
	}
}

func TestRunKeepsTheBinaryWhenTheReleaseCannotBeTaken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(t *testing.T, g *github)
		code   youtrack.Code
	}{
		{
			name: "GitHub fails",
			change: func(_ *testing.T, g *github) {
				g.statuses = map[string]int{"/repos/hakastein/ytrack/releases/latest": http.StatusBadGateway}
			},
			code: youtrack.CodeUpstreamFailed,
		},
		{
			name: "the latest release is tagged with no version",
			change: func(t *testing.T, g *github) {
				g.files["/repos/hakastein/ytrack/releases/latest"] = releaseJSON(t, "nightly", platformAsset, "SHA256SUMS")
			},
			code: youtrack.CodeUpstreamInvalid,
		},
		{
			name: "the release has no binary of this platform",
			change: func(t *testing.T, g *github) {
				g.files["/repos/hakastein/ytrack/releases/latest"] = releaseJSON(t, latest, "ytrack-plan9-mips", "SHA256SUMS")
			},
			code: youtrack.CodeUpstreamInvalid,
		},
		{
			name: "the release has no checksums",
			change: func(t *testing.T, g *github) {
				g.files["/repos/hakastein/ytrack/releases/latest"] = releaseJSON(t, latest, platformAsset)
			},
			code: youtrack.CodeUpstreamInvalid,
		},
		{
			name: "the checksums have no line for the binary",
			change: func(_ *testing.T, g *github) {
				g.files["/download/"+latest+"/SHA256SUMS"] = sumLine(newBody, "ytrack-plan9-mips")
			},
			code: youtrack.CodeUpstreamInvalid,
		},
		{
			name: "the binary downloaded is not the one summed",
			change: func(_ *testing.T, g *github) {
				g.files["/download/"+latest+"/"+platformAsset] = "a binary cut short"
			},
			code: youtrack.CodeUpstreamInvalid,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exe := installed(t)
			g := publishedRelease(t)
			tc.change(t, g)

			_, fault := upgrade.Run(t.Context(), serve(t, g), current, exe)

			require.NotNil(t, fault)
			assert.Equal(t, tc.code, fault.Code)
			body, err := os.ReadFile(exe)
			require.NoError(t, err)
			assert.Equal(t, oldBody, string(body))
			assert.Equal(t, []string{"ytrack"}, filesIn(t, filepath.Dir(exe)))
		})
	}
}
