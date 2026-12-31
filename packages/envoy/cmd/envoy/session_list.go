package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSessionList(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List live Envoy sessions.", RunE: runSessionList}
	clikit.AddOutputFlags(cmd)
	sessionFilterFlags(cmd, false)
	cmd.Flags().Int("limit", 50, "Sessions per page, from 1 to 1000")
	cmd.Flags().Bool("all", false, "Follow every page of one snapshot and return items and total")
	cmd.Args = listArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.List, Source: "local",
		Description: "List sessions on the listener. The listener filters before paging. This does not contact or message any session. Use session view for one session.",
		Input:       "None. The command does not read stdin.",
		Output:      "One bounded page by default. JSON for one page is a bare array; --all returns {items, total} from a complete snapshot.",
		Fields:      []string{"session_id", "state", "machine_id", "host", "machine_label", "tmux_place", "dir", "port", "title", "capabilities", "self_subscribed", "topics", "roles", "updated_at", "last_seen", "plugin", "plugin_version", "delivery", "client_instance_id"},
		Errors:      "The listener did not return a usable page or a complete snapshot (ALL_NEEDS_ONE_PAGE, page_token_invalid, page_token_filters).",
		Authority:   "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session.",
		Examples:    []clikit.Example{{Command: "envoy session list --limit 10", Class: "fake"}},
	})
}
