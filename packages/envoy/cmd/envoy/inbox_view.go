package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addInboxView(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "view", Short: "Read recent messages from the local Envoy inbox.", RunE: runInboxView}
	clikit.AddOutputFlags(cmd)
	cmd.Flags().Int("limit", 50, "Maximum inbox messages to return, from 1 to 50")
	cmd.Args = inboxArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Read messages from this session’s local program, newest first, since that program started. This does not acknowledge messages or read another session’s inbox. Use topic list to inspect subscriptions.",
		Input:        "None. The command does not read stdin.",
		Output:       "One object with messages, each with its sender, time, topic, text and state.",
		Fields:       []string{"messages", "/messages/-", "/messages/-/id", "/messages/-/at", "/messages/-/from", "/messages/-/topic", "/messages/-/text", "/messages/-/state"},
		OutputSchema: outputSchema("inbox-view"),
		Errors:       "Without a socket, it exits 1 (NO_SOCKET) and reads nothing. The local program refused the request or could not answer: no_session, not_connected, turn_over or SESSION_CHANGED.",
		Authority:    "Requires the calling session’s local Envoy socket.",
		Examples:     []clikit.Example{{Command: "envoy inbox view --limit 10", Class: "fake"}},
	})
}
