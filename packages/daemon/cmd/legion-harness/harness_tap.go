package main

import (
	"context"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/acptap"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

func init() { registerHarnessCommand(newHarnessTapCommand) }

func newHarnessTapCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tap --log FILE [--inject after-response:METHOD=FILE]... -- AGENT [ARG]...",
		Short: "run an ACP agent for a client and record the messages between them",
	}
	var log string
	var injects []string
	cmd.Flags().StringVar(&log, "log", "", "create a private JSONL log at FILE, which must not exist")
	cmd.Flags().StringArrayVar(&injects, "inject", nil, "after-response:METHOD=FILE: send FILE's lines to the client after the first answer to METHOD")
	cmd.RunE = cli.Runs(func(ctx context.Context, args []string) int {
		if cmd.ArgsLenAtDash() != 0 || len(args) == 0 {
			return cli.Refuse(cmd, "the agent command must follow --")
		}
		if log == "" {
			return cli.Refuse(cmd, "--log names no file")
		}
		cfg := acptap.Config{Log: log, Command: args}
		for _, spec := range injects {
			inject, err := acptap.ParseInject(spec)
			if err != nil {
				return cli.Refuse(cmd, "%v", err)
			}
			cfg.Injects = append(cfg.Injects, inject)
		}
		// Closing a terminal can send SIGHUP instead of the SIGINT or SIGTERM main handles.
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGHUP)
		defer stop()
		code, err := acptap.Run(ctx, cfg, cmd.InOrStdin(), stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "legion-harness tap: %v\n", err)
		}
		return code
	})
	return cmd
}
