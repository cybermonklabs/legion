package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/answerrunner"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
)

// newAnswerRunnerCommand serves the shared socket in the sidecar. The main command context handles
// SIGTERM even when the sidecar runs as PID 1, so Serve can stop and reap its children.
func newAnswerRunnerCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "answer-runner --socket PATH",
		Short:  "run answer commands in the daemon's sidecar",
		Hidden: true,
	}
	socket := cmd.Flags().String("socket", "", "absolute path of the shared Unix socket")
	memoryWatch := cmd.Flags().Bool("memory-watch", true, "watch the runner's memory (set false only for the memory-watch negative control)")
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if err := clicmd.NoArguments(cmd, args); err != nil {
			return err
		}
		return answerSocketArgument(*socket)
	}
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		if err := answerrunner.Serve(ctx, *socket, func(format string, args ...any) {
			fmt.Fprintf(stderr, "legion answer-runner: "+format+"\n", args...)
		}, answerrunner.WithMemoryWatch(*memoryWatch)); err != nil {
			fmt.Fprintf(stderr, "legion answer-runner: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

// newAnswerRelayCommand runs the original program in the answer sidecar. Payload streams go to the
// original writers without CLI redaction, which would modify the engine's RPC bytes.
func newAnswerRelayCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:    "answer-relay --socket PATH -- PROGRAM [ARGS...]",
		Short:  "relay an answer command to the sidecar",
		Hidden: true,
	}
	socket := cmd.Flags().String("socket", "", "absolute path of the answer runner socket")
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		if err := answerSocketArgument(*socket); err != nil {
			return err
		}
		if len(args) == 0 || cmd.ArgsLenAtDash() != 0 || !filepath.IsAbs(args[0]) {
			return clicmd.UsageError{Err: fmt.Errorf("-- must be followed by an absolute program path and its arguments")}
		}
		return nil
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		code, err := answerrunner.Relay(cmd.Context(), *socket, args, os.Stdin, stdout, stderr)
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "legion answer-relay: %v\n", err)
		}
		if code != 0 {
			return clicmd.ExitCode(code)
		}
		return nil
	}
	return cmd
}

// answerSocketArgument rejects a socket path that is absent or depends on a container's cwd.
func answerSocketArgument(socket string) error {
	if !filepath.IsAbs(socket) {
		return clicmd.UsageError{Err: fmt.Errorf("--socket must name an absolute path")}
	}
	return nil
}
