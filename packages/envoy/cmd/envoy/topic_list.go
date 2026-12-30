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
		Kind: clikit.Composite, Source: "local",
		Description: "Read the session’s subscriptions and their registration state. This does not change subscriptions. Use topic follow to add one.",
		Input:       "None. The command does not read stdin.",
		Output:      "Topics and their sources, partial refusals, and any registration error.",
		Fields:      []string{"topics", "refused", "registration_error"},
		Errors:      "The local program or listener refused the request or could not answer. Errors include no_session, not_connected, turn_over, and SESSION_CHANGED.",
		Authority:   "The local socket acts for its owning session. Without a socket, the listener requires a detected session and its credential under the usual listener rules.",
		Examples:    []clikit.Example{{Command: "envoy topic list", Class: "fake"}},
	})
}
