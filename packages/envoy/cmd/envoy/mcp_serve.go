package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addMCPServe(program *clikit.Program, root *cobra.Command) {
	parent := group(root, "mcp", "Serve Envoy to a program without a shell")
	cmd := &cobra.Command{Use: "serve", Short: "Serve the Envoy tools over MCP on stdin and stdout.", RunE: runMCPServe}
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Protocol, Source: "local", Right: clikit.NoRight,
		Description: "Serve the Envoy tools over the Model Context Protocol to one client on stdin and stdout, for a program without a shell. Tools use the same settings, session and credential rules as the command. With ENVOY_AGENT_SOCKET, tools act for the session the socket names and keep that session for the server's lifetime. Without it, the server starts no receiver: tools that need the local registration (topic follow, unfollow and list, the inbox and role claim) refuse, envoy_whoami gives the session that the environment names, and the others call the listener. Agents with a shell use the envoy commands instead.",
		Input:       "MCP JSON-RPC messages on stdin, one per line, from one client. The server stops when stdin ends.",
		Output:      "MCP JSON-RPC messages on stdout. Logs and a startup failure go to stderr.",
		Errors:      "The server does not start when the environment selects the Go harness without ENVOY_AGENT_SOCKET. With Envoy off, or with settings that cannot be read, it starts, lists no tool and answers each tool call with the JSON-RPC error \"Envoy is off for this session: \" and the reason. A tool's own failure is that tool's error result and does not stop the server.",
		Authority:   "Each tool uses the authority of the command it gives: the local socket for the calling session, and the listener bearer or broker credential for listener calls.",
		Examples:    []clikit.Example{{Command: "envoy mcp serve", Class: "fake"}},
		Marks:       clikit.Marks{EntryPoint: true},
	})
}
