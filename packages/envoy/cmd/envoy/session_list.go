package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSessionList(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "list", Short: "List live Envoy sessions.", RunE: runSessionList}
	clikit.AddOutputFlags(cmd)
	listFilterFlags(cmd)
	cmd.Flags().Int("limit", 100, "Sessions in the one bounded answer, from 1 to 1000")
	cmd.Flags().Bool("all", false, "Read every matching session in one answer with no limit and return items and total")
	cmd.Args = listArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.List, Source: "local",
		Description: "List sessions on the listener, on every machine unless --machine or --local selects one. The listener applies the filters before it cuts the answer at --limit. This does not contact or message any session. Use session view for one session, and session broadcast to send to the sessions of a filter.",
		Input:       "None. The command does not read stdin.",
		Output:      "One bounded answer of at most --limit sessions by default; JSON for it is the listener's bare array. --all sends no limit and returns {items, total} for every matching session from one answer, each item the listener's bytes and total the number of items.",
		Fields:      []string{"session_id", "state", "machine_id", "host", "machine_label", "tmux_place", "dir", "port", "title", "capabilities", "self_subscribed", "topics", "roles", "updated_at", "last_seen", "plugin", "plugin_version", "delivery", "client_instance_id", "/tmux_place/socket", "/tmux_place/server_pid", "/tmux_place/session_name", "/tmux_place/window_id", "/tmux_place/window_index", "/tmux_place/window_name", "/tmux_place/pane_id", "/tmux_place/pane_index", "/tmux_place/layout", "/tmux_place/zoomed", "/capabilities/-", "/topics/-", "/roles/-"},
		Errors:      "The listener refused the read or could not answer, or a bounded answer had no readable total (INVALID_SESSION_TOTAL). A listener whose session list is refilling answers refilling; run the command again. In an agent session whose identity cannot be read, with no socket and no bearer, it exits 1 (UNKNOWN_IDENTITY) and reads nothing.",
		Authority:   "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session.",
		Examples:    []clikit.Example{{Command: "envoy session list --local --limit 10", Class: "fake"}},
		// --all-machines selects every machine, which session list does by default.
		RefusedFlags: map[string]string{"all-machines": "session broadcast"},
	})
}
