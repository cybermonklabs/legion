package main

import (
	"context"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
)

func init() { registerHarnessCommand(newHarnessToolwrapCommand) }

// newHarnessToolwrapCommand is `legion harness toolwrap`, the supervisor of one tool process,
// which a harness executor starts (executor.Toolwrap). It reads its spec and the executor's go on
// standard input and answers on standard output, so an executor runs it, never a person.
func newHarnessToolwrapCommand(stdout, _ io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:    "toolwrap",
		Short:  "supervise one tool process of a harness executor, outliving the executor (an executor runs it, never a person)",
		Hidden: true,
		Args:   noArguments,
		RunE: runs(func(context.Context, []string) int {
			return executor.Toolwrap(os.Stdin, stdout)
		}),
	}
}
