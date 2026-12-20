package main

import (
	"context"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
)

func init() { registerHarnessCommand(newHarnessToolCommand) }

// newHarnessToolCommand is `legion harness tool <name>`, the process of one file tool call (read,
// write, edit or apply_patch) that the harness executor starts under toolwrap, as the tool user,
// in the session's workspace: the call's arguments on stdin, what the model reads on stdout, and
// exit status 1 for a refusal.
func newHarnessToolCommand(stdout, _ io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:    "tool <name>",
		Short:  "run one file tool call of a harness session (the harness executor runs it, never a person)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: runs(func(ctx context.Context, args []string) int {
			return tools.Main(ctx, args[0], os.Stdin, stdout)
		}),
	}
}
