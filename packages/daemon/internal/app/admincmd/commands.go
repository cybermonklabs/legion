// Package admincmd defines the administrative commands run by legiond.
package admincmd

import (
	"io"

	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/spf13/cobra"
)

// Commands returns the daemon's administrative commands. The controller's foreground probe
// receives stderr directly; the commands' own diagnostics use the URL redaction writer.
func Commands(stdout, stderr io.Writer) []*cobra.Command {
	own := redact.Writer(stderr)
	controller := clicmd.Group(&cobra.Command{Use: "controller", Short: "start the operator's controller, the interactive Oh My Pi session an operator talks to"}, NewControllerStartCommand(own, stderr))
	return []*cobra.Command{controller, newProbeBootCommand(stdout, own), NewMergeHistoryReportCommand(stdout, own)}
}
