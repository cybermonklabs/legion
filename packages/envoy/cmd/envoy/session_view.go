package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSessionView(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "view (SESSION | --self)", Short: "Show one Envoy session.", RunE: runSessionView}
	clikit.AddOutputFlags(cmd)
	cmd.Flags().Bool("self", false, "Show the detected credential session and reply address")
	cmd.ValidArgsFunction = sessionCompletion()
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "A session ID reads that session from the listener. With --self, discover the calling session and its reply address. It does not list other sessions. Use session list to search for sessions.",
		Input:        "None. The command does not read stdin.",
		Output:       "Details for SESSION. With --self, credential_session names the owner session and reply_address is where direct replies go, or null when no reply address is set.",
		Fields:       []string{"session_id", "state", "machine_id", "host", "machine_label", "tmux_place", "dir", "port", "title", "capabilities", "self_subscribed", "topics", "roles", "updated_at", "last_seen", "plugin", "plugin_version", "delivery", "client_instance_id", "credential_session", "reply_address", "reason", "session", "connected", "refused", "role", "registration_error", "/tmux_place/socket", "/tmux_place/server_pid", "/tmux_place/session_name", "/tmux_place/window_id", "/tmux_place/window_index", "/tmux_place/window_name", "/tmux_place/pane_id", "/tmux_place/pane_index", "/tmux_place/layout", "/tmux_place/zoomed", "/capabilities/-", "/topics/-", "/roles/-", "/topics/-/topic", "/topics/-/source", "/refused/-", "/refused/-/topic", "/refused/-/reason"},
		OutputSchema: outputSchema("session-view"),
		Errors:       "There is no matching session (SESSION_NOT_FOUND) or detected session (NO_SESSION), the identity of this agent session cannot be read (UNKNOWN_IDENTITY), or a request failed (refused, not_connected, no_session, turn_over, SESSION_CHANGED).",
		Authority:    "The local socket acts for its owning session. Without a socket, --self reads the detected session from the listener with that session's credential; an agent session whose identity cannot be read gets UNKNOWN_IDENTITY.",
		Examples:     []clikit.Example{{Command: "envoy session view --self", Class: "fake"}},
		Arguments:    []clikit.Argument{{Name: "SESSION", Binding: "session", Required: false, Selector: "self", Description: "SESSION identifies the item. Without it, use --self."}},
	})
}
