package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSessionBroadcast(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "broadcast", Short: "Send a direct message to each session in a filtered snapshot.", RunE: runSessionBroadcast}
	clikit.AddOutputFlags(cmd)
	broadcastFilterFlags(cmd)
	messageFlags(cmd)
	cmd.Flags().String("invocation-id", "", "UUID from which recipient keys are derived; defaults to a generated UUID")
	cmd.Flags().Bool("dry-run", false, "Read and show the listener snapshot without sending")
	cmd.Args = broadcastArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Read the whole matching session list in one answer with no limit, on this machine unless --machine or --all-machines selects others, then send to each recipient other than the caller. Subagent sessions are always left out. A dry run reads the listener and prints that snapshot without sending. A later send reads a new snapshot and can reach a different set. Use session send for one recipient.",
		Input:        "Use --message-file PATH to read the body, or --message-file - to read stdin once. Use --message TEXT only outside an agent session. Inline bodies can be expanded by the shell before Envoy sees them. A preview can run without a body.",
		Output:       "The preview returns query, the listener filters that the send uses, with items and total from its read of the listener. A send reports every recipient it reached: sent, stored (a 202 answer: the listener stored the message and no live session took it) or failed. It exits 0 when each recipient is sent or stored. Each recipient has a key derived from the invocation ID and that session ID.",
		Fields:       []string{"query", "items", "total", "invocation_id", "sent", "stored", "failed", "/items/-", "/items/-/session_id", "/items/-/state", "/items/-/machine_id", "/items/-/host", "/items/-/machine_label", "/items/-/tmux_place", "/items/-/dir", "/items/-/port", "/items/-/title", "/items/-/capabilities", "/items/-/self_subscribed", "/items/-/topics", "/items/-/roles", "/items/-/updated_at", "/items/-/last_seen", "/items/-/plugin", "/items/-/plugin_version", "/items/-/delivery", "/items/-/client_instance_id", "/sent/-", "/sent/-/session_id", "/sent/-/key", "/sent/-/answer", "/stored/-", "/stored/-/session_id", "/stored/-/key", "/stored/-/answer", "/failed/-", "/failed/-/session_id", "/failed/-/key", "/failed/-/applied", "/failed/-/problem"},
		OutputSchema: outputSchema("session-broadcast"),
		Errors:       "The session list read or a delivery failed. A listener whose session list is refilling answers refilling; run the command again. The problem lists each write step, what happened to it and its key; send a step whose outcome is unknown, or whose answer was lost after the write (answer_lost), again with session send --idempotency-key and that key. In an agent session whose identity cannot be read, with no socket, it exits 1 (UNKNOWN_IDENTITY) and sends nothing. With a socket, GET /session answered refused (403) or not_connected (503) exits 1 and sends nothing; retryable says whether a second try can help.",
		Authority:    "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session. A standalone call with no available credential requires a listener that accepts unauthenticated calls.",
		Examples:     []clikit.Example{{Command: "envoy session broadcast --dry-run --all-machines --title example", Class: "fake"}},
		Marks:        clikit.Marks{Writes: true, Idempotent: true},
		ExitCodes:    []clikit.Exit{{Code: outcomeUnknown, Meaning: "A send's outcome is unknown. The problem lists each recipient whose outcome is unknown with that send's key; send to each again with envoy session send RECIPIENT --idempotency-key KEY and the same message."}},
		Flags:        messageFlagDetails(),
		Steps:        []clikit.WriteStep{{Name: "send to each recipient", Role: "main", Condition: "--dry-run is false", BuiltFromRead: true}},
		RefusedFlags: map[string]string{"subagents": "session list"},
	})
}
