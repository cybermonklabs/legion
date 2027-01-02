package main

import (
	"context"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/terminationlog"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

// newExecutorTerminationEvidenceCommand runs the executor's own termination-message writer by
// itself, so that a check in a real pod measures the code an executor runs before it registers,
// not an imitation of it. It needs no configuration, database, credential or network.
func newExecutorTerminationEvidenceCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "write-termination-evidence",
		Short: "append an incarnation to this container's termination message, as an executor in a pod does before it registers",
		Long:  "Append the incarnation as a line of its own to the container's termination message and sync it. The file must already exist and stay within 1024 bytes; the command never creates or truncates it. It exits 0 only when the line is written and synced.",
		Args:  cli.NoArguments,
	}
	var incarnation, path string
	cmd.Flags().StringVar(&incarnation, "incarnation", "", "the incarnation to write, a UUID")
	cmd.Flags().StringVar(&path, "path", terminationlog.Path, "the container's termination message")
	cmd.RunE = cli.Runs(func(_ context.Context, _ []string) int {
		inc, err := uuid.Parse(incarnation)
		if err != nil || inc == uuid.Nil {
			fmt.Fprintf(stderr, "legion-harness executor write-termination-evidence: --incarnation %q is not a UUID\n", incarnation)
			return 2
		}
		if err := terminationlog.Append(path, inc); err != nil {
			fmt.Fprintf(stderr, "legion-harness executor write-termination-evidence: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}
