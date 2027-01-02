package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addTopicList(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List topics the calling session follows.", RunE: runTopicList}
	clikit.AddOutputFlags(cmd)

	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Read the session’s subscriptions and their registration state. This does not change subscriptions. Use topic follow to add one.",
		Input:        "None. The command does not read stdin.",
		Output:       "Topics and their sources, partial refusals, and any registration error.",
		Fields:       []string{"topics", "refused", "registration_error", "/topics/-", "/topics/-/topic", "/topics/-/source", "/refused/-", "/refused/-/topic", "/refused/-/reason"},
		OutputSchema: outputSchema("topic-list"),
		Errors:       "Without a socket, it exits 1 (NO_SOCKET) and reads nothing. The local program refused the request or could not answer: no_session, not_connected, turn_over or SESSION_CHANGED.",
		Authority:    "Requires the calling session’s local Envoy socket, which acts for its owning session. Without a socket, nothing goes to the listener.",
		Examples:     []clikit.Example{{Command: "envoy topic list", Class: "fake"}},
	})
}
