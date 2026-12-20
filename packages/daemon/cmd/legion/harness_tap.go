package main

import (
	"context"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/acptap"
)

func init() { registerHarnessCommand(newHarnessTapCommand) }

// newHarnessTapCommand is `legion harness tap`: an ACP client runs it in its agent's place, and it
// runs the agent after `--`, passing every line between the two unchanged and logging each one
// (acptap). Its stdout carries the agent's frames alone, so its own refusals go to stderr, beside
// the agent's stderr. SIGTERM, SIGINT and SIGHUP end it as a client's quit does: the agent is sent
// SIGTERM and the log still gets its exit. Its exit status is the agent's.
func newHarnessTapCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tap --log FILE [--inject after-response:METHOD=FILE]... -- AGENT [ARG]...",
		Short: "run an ACP agent for a client and log every line between them, to see what a client sends and what it is sent",
	}
	var log string
	var injects []string
	cmd.Flags().StringVar(&log, "log", "", "the JSONL file to log each line to, which must not exist yet (created 0600)")
	cmd.Flags().StringArrayVar(&injects, "inject", nil, "after-response:METHOD=FILE: once the agent has answered the first request of METHOD, write FILE's lines to the client as if the agent had")
	cmd.RunE = runs(func(ctx context.Context, args []string) int {
		argv, err := afterDash(cmd, args)
		switch {
		case err != nil:
			return refuse(cmd, "%v", err)
		case len(argv) == 0:
			return refuse(cmd, "no agent command: it follows --")
		case log == "":
			return refuse(cmd, "--log names no file")
		}
		cfg := acptap.Config{Log: log, Command: argv}
		for _, spec := range injects {
			inject, err := acptap.ParseInject(spec)
			if err != nil {
				return refuse(cmd, "%v", err)
			}
			cfg.Injects = append(cfg.Injects, inject)
		}
		frames, release, err := ownDescriptor(stdout)
		if err != nil {
			fmt.Fprintf(stderr, "legion harness tap: %v\n", err)
			return 1
		}
		defer release()
		// main ends ctx on SIGINT and SIGTERM; a client whose terminal closes sends SIGHUP, which
		// would otherwise kill the tap and leave its agent behind.
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		defer stop()
		code, err := acptap.Run(ctx, cfg, cmd.InOrStdin(), frames, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "legion harness tap: %v\n", err)
		}
		return code
	})
	return cmd
}
