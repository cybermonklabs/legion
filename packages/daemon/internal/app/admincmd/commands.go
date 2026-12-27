package admincmd

import (
	"io"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/spf13/cobra"
)

// Commands returns the daemon's administrative commands. The controller's foreground probe
// receives stderr directly; the commands' own diagnostics use the URL redaction writer.
func Commands(stdout, stderr io.Writer, revision string) []*cobra.Command {
	own := redact.Writer(stderr)
	controller := clicmd.Group(&cobra.Command{Use: "controller", Short: clicmd.ControllerShort}, newControllerStartCommand(own, stderr))
	return []*cobra.Command{controller, newProbeBootCommand(stdout, own, revision), newMergeHistoryReportCommand(stdout, own),
		newTaskWorkflowRollbackCommand(stdout, own)}
}
