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
	cmd.Flags().Bool("all", false, "Read every matching session in one request and return items and total")
	cmd.Args = listArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.List, Source: "local",
		Description: "List sessions on the listener. The listener applies the filters before it cuts the page. This does not contact or message any session. Use session view for one session.",
		Input:       "None. The command does not read stdin.",
		Output:      "One bounded page by default. JSON for one page is a bare array; --all returns {items, total} for every matching session from one read, with total the number of items.",
		Fields:      []string{"session_id", "state", "machine_id", "host", "machine_label", "tmux_place", "dir", "port", "title", "capabilities", "self_subscribed", "topics", "roles", "updated_at", "last_seen", "plugin", "plugin_version", "delivery", "client_instance_id", "/tmux_place/socket", "/tmux_place/server_pid", "/tmux_place/session_name", "/tmux_place/window_id", "/tmux_place/window_index", "/tmux_place/window_name", "/tmux_place/pane_id", "/tmux_place/pane_index", "/tmux_place/layout", "/tmux_place/zoomed", "/capabilities/-", "/topics/-", "/roles/-"},
		Errors:      "The listener refused the read or could not answer, or a bounded page had no readable total (INVALID_SESSION_TOTAL). A listener whose session list is refilling answers refilling; run the command again. In an agent session whose identity cannot be read, with no socket and no bearer, it exits 1 (UNKNOWN_IDENTITY) and reads nothing.",
		Authority:   "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session.",
		Examples:    []clikit.Example{{Command: "envoy session list --limit 10", Class: "fake"}},
	})
}
