package cli

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/hakastein/go-youtrack"

	"github.com/hakastein/ytrack/internal/diag"
	"github.com/hakastein/ytrack/internal/render"
	"github.com/hakastein/ytrack/internal/upgrade"
)

func newUpgrade(build *debug.BuildInfo, stdout io.Writer, renderer render.Renderer) *cobra.Command {
	command := newCommand("upgrade", func(cmd *cobra.Command, _ []string) *diag.Fault {
		current := ""
		if build != nil {
			current = build.Main.Version
		}
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		if err != nil {
			return &diag.Fault{Code: youtrack.CodeBadUsage, Message: "the binary cannot be found: " + err.Error()}
		}
		latest, fault := upgrade.Run(cmd.Context(), http.DefaultClient, current, exe)
		if fault != nil {
			return fault
		}
		return printNode(stdout, renderer, youtrack.NewMap(
			youtrack.Pair{Key: "from", Value: youtrack.NewString(current)},
			youtrack.Pair{Key: "to", Value: youtrack.NewString(latest)},
		))
	})
	command.Args = cobra.ExactArgs(0)
	command.Short = "Replace this binary with the latest release"
	return command
}
