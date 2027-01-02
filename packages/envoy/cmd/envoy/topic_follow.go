package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addTopicFollow(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "follow TOPIC", Short: "Subscribe the calling session to one topic.", RunE: runTopicFollow}
	clikit.AddOutputFlags(cmd)

	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Save one topic subscription for this session. Registration can take effect later on reconnect. This sends no message. Use topic publish to send to subscribers.",
		Input:        "None. The command does not read stdin.",
		Output:       "Added and already-followed topics, partial refusals, warnings and any registration error.",
		Fields:       []string{"added", "already", "refused", "warnings", "registration_error", "/added/-", "/already/-", "/refused/-", "/refused/-/topic", "/refused/-/reason", "/warnings/-"},
		OutputSchema: outputSchema("topic-follow"),
		Errors:       "Without a socket, it exits 1 (NO_SOCKET) and sends nothing. The local program refused the request or could not answer: no_session, not_connected, turn_over or SESSION_CHANGED. A role's topic or another agent's inbox is invalid, with the socket's reason.",
		Authority:    "Requires the calling session’s local Envoy socket, which acts for its owning session. Without a socket, nothing goes to the listener.",
		Examples: []clikit.Example{
			{Command: "envoy topic follow notifications.team.example", Class: "fake"},
			{Command: "envoy topic follow 'notifications.github.example-org.example-repo.pr.7.>'", Class: "fake"},
			{Command: "envoy topic follow 'notifications.dispatch.issue.EXAMPLE.EXAMPLE-7.>'", Class: "fake"},
		},
		Arguments: []clikit.Argument{{Name: "TOPIC", Binding: "topic", Required: true, Selector: "", Description: "TOPIC identifies the item."}},
		Marks:     clikit.Marks{Writes: true, Idempotent: true},
		ExitCodes: []clikit.Exit{{Code: outcomeUnknown, Meaning: "The request reached the socket and its answer was lost. The command does not replay it."}},
	})
}
