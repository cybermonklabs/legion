package clicmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// Root is the root of a command line named name: it prints no usage or error of its own, which
// Status prints; its lines go to stderr through the URL rule (redact.Writer); and a flag it cannot
// read is a usage error.
func Root(name string, stdin io.Reader, stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{Use: name, SilenceUsage: true, SilenceErrors: true}
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(redact.Writer(stderr))
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return UsageError{Err: err} })
	return root
}

// Execute runs root on args and answers the process's exit status (Status).
func Execute(ctx context.Context, root *cobra.Command, args []string) int {
	root.SetArgs(args)
	cmd, err := root.ExecuteContextC(ctx)
	return Status(root, cmd, err)
}

// Status is the exit status of cmd, the command root ran, ending in err: 0 for none, the
// command's own status (ExitCode), 2 for a usage error, printed with the command's help line
// (Refuse), and 1 for any other error, printed on root's stderr naming the command.
func Status(root, cmd *cobra.Command, err error) int {
	var code ExitCode
	var usage UsageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &usage):
		return Refuse(cmd, "%v", usage.Err)
	}
	_, _ = fmt.Fprintf(root.ErrOrStderr(), "%s: %v\n", cmd.CommandPath(), err)
	return 1
}
