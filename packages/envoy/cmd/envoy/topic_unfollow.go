package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addTopicUnfollow(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "unfollow (TOPIC | --all)", Short: "Remove topic subscriptions of the calling session.", RunE: runTopicUnfollow}
	clikit.AddOutputFlags(cmd)
	cmd.Flags().Bool("all", false, "Remove every subscription the session may remove")
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local",
		Description: "Remove one subscription, or all removable subscriptions with --all. The inbox and role topics stay. Registration can take effect on reconnect. Use topic list to inspect subscriptions without changing them.",
		Input:       "None. The command does not read stdin.",
		Output:      "Removed topics, topics that stay and any registration error.",
		Fields:      []string{"removed", "kept", "registration_error"},
		Errors:      "The local program or listener refused the request or could not answer. Errors include no_session, not_connected, turn_over, and SESSION_CHANGED.",
		Authority:   "The local socket acts for its owning session. Without a socket, the listener requires a detected session and its credential under the usual listener rules.",
		Examples:    []clikit.Example{{Command: "envoy topic unfollow --all", Class: "fake"}},
		Arguments:   []clikit.Argument{{Name: "TOPIC", Binding: "topic", Required: false, Selector: "all", Description: "TOPIC identifies the item. Without it, use --all."}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true},
		ExitCodes:   []clikit.Exit{{Code: outcomeUnknown, Meaning: "The request reached the socket and its answer was lost. The command does not replay it."}},
	})
}
