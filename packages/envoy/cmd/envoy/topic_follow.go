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
		Kind: clikit.Composite, Source: "local",
		Description: "Save one topic subscription for this session. Registration can take effect later on reconnect. This sends no message. Use topic publish to send to subscribers.",
		Input:       "None. The command does not read stdin.",
		Output:      "Added and already-followed topics, partial refusals, warnings and any registration error.",
		Fields:      []string{"added", "already", "refused", "warnings", "registration_error"},
		Errors:      "The local program or listener refused the request or could not answer. Errors include no_session, not_connected, turn_over, and SESSION_CHANGED.",
		Authority:   "The local socket acts for its owning session. Without a socket, the listener requires a detected session and its credential under the usual listener rules.",
		Examples:    []clikit.Example{{Command: "envoy topic follow notifications.team.example", Class: "fake"}},
		Arguments:   []clikit.Argument{{Name: "TOPIC", Binding: "topic", Required: true, Selector: "", Description: "TOPIC identifies the item."}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true},
		ExitCodes:   []clikit.Exit{{Code: outcomeUnknown, Meaning: "The request reached the socket and its answer was lost. The command does not replay it."}},
	})
}
