package app

import (
	"context"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

type Streams struct {
	In  io.ReadCloser
	Out io.WriteCloser
	Err io.Writer
}

type commands struct {
	detectHost func() agentsession.Harness
	serve      func(context.Context, agentsession.Harness) error
	hook       func(context.Context, []string, agentsession.Harness) error
}

func newProgram(version string, streams Streams, services commands) *clikit.Program {
	root := &cobra.Command{Use: "agent-host", Short: "Run Envoy for a terminal session"}
	root.SetIn(streams.In)
	root.SetOut(streams.Out)
	root.SetErr(streams.Err)
	program := &clikit.Program{Root: root, Version: version}
	addServe(program, services)
	addHook(program, services)
	command := &cobra.Command{
		Use: "version", Short: "Print the agent-host version",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", cmd.Root().Name(), version)
			return err
		},
	}
	root.AddCommand(command)
	program.Declare(command, clikit.Declaration{
		Kind: clikit.Bytes, Source: "local", Right: clikit.NoRight,
		Description: "Print the version of this agent-host executable.",
		Input:       "No input.", Output: "The program name and version on one line.",
		Errors: "A write failure goes to stderr.", Authority: "The executable's build metadata.",
	})
	return program
}

func addServe(program *clikit.Program, services commands) {
	var host string
	cmd := &cobra.Command{
		Use: "serve", Short: "Receive Envoy messages and serve tools for a terminal host",
		RunE: func(cmd *cobra.Command, _ []string) error {
			selected := agentsession.Harness(host)
			if !cmd.Flags().Changed("host") {
				selected = services.detectHost()
				if selected == "" {
					return clikit.Usage("No terminal host was detected. Use --host to select omp, claude, or codex.")
				}
			}
			switch selected {
			case agentsession.OhMyPi, agentsession.ClaudeCode, agentsession.Codex:
				return services.serve(cmd.Context(), selected)
			default:
				return clikit.Usage("--host must be omp, claude, or codex.")
			}
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "Terminal host. With no flag, detect it from process ancestry.")
	program.Root.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Protocol, Source: "local", Right: clikit.NoRight,
		Description: "Connect the terminal host to Envoy and serve its tool catalogue.",
		Flags:       map[string]clikit.FlagDetails{"host": {Values: []string{"omp", "claude", "codex"}}},
		Input:       "The host protocol on stdin.", Output: "The host protocol on stdout and diagnostics on stderr.",
		Errors: "An unknown host is a usage error. Startup failures go to stderr.", Authority: "The terminal session's Envoy login.",
		Marks: clikit.Marks{EntryPoint: true},
	})
}

func addHook(program *clikit.Program, services commands) {
	var host string
	cmd := &cobra.Command{
		Use: "hook <name> [<args>...]", Short: "Run a Claude Code or Codex hook",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 || args[0] == "" {
				return clikit.Usage("Name one hook.")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			selected := agentsession.Harness(host)
			if selected != agentsession.ClaudeCode && selected != agentsession.Codex {
				return clikit.Usage("--host must be claude or codex.")
			}
			return services.hook(cmd.Context(), args, selected)
		},
	}
	cmd.Flags().StringVar(&host, "host", "", "Host that invoked the hook (required).")
	program.Root.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Protocol, Source: "local", Right: clikit.NoRight,
		Description: "Run one hook with the input and output format of its host.",
		Arguments: []clikit.Argument{
			{Name: "hook", Binding: "name", Description: "The hook to run.", Required: true},
			{Name: "args", Binding: "args", Description: "Arguments for the hook, in order."},
		},
		Flags:     map[string]clikit.FlagDetails{"host": {Values: []string{"claude", "codex"}}},
		Input:     "Hook arguments and the host's hook event on stdin.",
		Output:    "The hook result on stdout and diagnostics on stderr.",
		Errors:    "A hook needs a name and a supported host.",
		Authority: "The terminal session that invoked the hook.",
	})
}
