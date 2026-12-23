// Command legion-harness runs the Legion agent harness. Legion execs it with
// the command line as typed after `legion`.
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// The worker image and release archive stamp the same revision and release as legion.
var revision, release string

func dispatchRelease() string {
	if release != "" {
		return release
	}
	return revision
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func newHarnessRoot(stdout, stderr io.Writer) *cobra.Command {
	root := cli.Group(&cobra.Command{Use: "legion", SilenceErrors: true, SilenceUsage: true},
		newHarnessCommand(stdout, stderr),
	)
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetHelpCommand(cli.NewHelpCommand())
	return root
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	stderr = redact.Writer(stderr)
	root := newHarnessRoot(stdout, stderr)
	root.SetIn(stdin)
	return cli.Execute(ctx, root, args)
}
