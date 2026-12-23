// Command legion-harness runs the Legion agent harness. Legion execs it for
// `legion harness ...`; the companion is also callable directly.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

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
	args := os.Args[1:]
	// Keep Legion's public command paths in usage, errors and shell completion.
	if len(args) == 0 || !(args[0] == "harness" || len(args) > 1 && args[1] == "harness" &&
		(args[0] == "help" || args[0] == "__complete" || args[0] == "__completeNoDesc")) {
		args = append([]string{"harness"}, args...)
	}
	os.Exit(run(ctx, args, os.Stdin, os.Stdout, os.Stderr))
}

func newHarnessRoot(stdout, stderr io.Writer) *cobra.Command {
	root := &cobra.Command{Use: "legion", SilenceErrors: true, SilenceUsage: true}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.AddCommand(newHarnessCommand(stdout, stderr))
	root.SetHelpCommand(&cobra.Command{
		Use: "help [command]",
		Args: func(cmd *cobra.Command, args []string) error {
			if target, rest, err := cmd.Root().Find(args); err != nil || target == nil || len(rest) > 0 {
				return usageError{fmt.Errorf("unknown help topic %q", strings.Join(args, " "))}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			target, _, _ := cmd.Root().Find(args)
			target.InitDefaultHelpFlag()
			return target.Help()
		},
	})
	return root
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	stderr = redact.Writer(stderr)
	root := newHarnessRoot(stdout, stderr)
	root.SetIn(stdin)
	root.SetArgs(args)
	cmd, err := root.ExecuteContextC(ctx)
	var code exitCode
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &usage):
		path := cmd.CommandPath()
		fmt.Fprintf(stderr, "%s: %v\nRun '%s --help' for usage.\n", path, usage.error, path)
		return 2
	default:
		fmt.Fprintf(stderr, "%s: %v\n", cmd.CommandPath(), err)
		return 1
	}
}

type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

func runs(do func(context.Context, []string) int) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if code := do(cmd.Context(), args); code != 0 {
			return exitCode(code)
		}
		return nil
	}
}

func noArguments(_ *cobra.Command, args []string) error {
	if len(args) != 0 {
		return usageError{fmt.Errorf("unexpected argument %q", args[0])}
	}
	return nil
}

func group(cmd *cobra.Command) *cobra.Command {
	cmd.SuggestionsMinimumDistance = 2
	cmd.Args = commandNamed
	cmd.SetFlagErrorFunc(func(failed *cobra.Command, err error) error {
		if words := failed.Flags().Args(); failed == cmd && len(words) > 0 {
			return commandNamed(failed, words)
		}
		return usageError{err}
	})
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		fmt.Fprint(cmd.ErrOrStderr(), cmd.UsageString())
		return exitCode(2)
	}
	return cmd
}

func commandNamed(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	err := fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
	if names := cmd.SuggestionsFor(args[0]); len(names) > 0 {
		err = fmt.Errorf("%w\n\nDid you mean this?\n\t%s", err, strings.Join(names, "\n\t"))
	}
	return usageError{err}
}
