package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSessionSend(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "send SESSION", Short: "Send a direct message to one session.", RunE: runSessionSend}
	clikit.AddOutputFlags(cmd)
	messageFlags(cmd)
	messageFieldFlags(cmd)
	cmd.Flags().String("idempotency-key", "", "Key to use for this message; defaults to a generated UUID")
	cmd.Args = messageArgs
	cmd.ValidArgsFunction = sessionCompletion()
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Source: "local", Right: clikit.NoRight,
		Description: "Send one message to SESSION as source agent and use the reply address when it exists. Delivery is asynchronous. This does not publish to a topic. Use topic publish for subscribers.",
		Input:       "Use --message-file PATH to read the body, or --message-file - to read stdin once. Use --message TEXT only outside an agent session. Inline bodies can be expanded by the shell before Envoy sees them.",
		Output:      "The listener’s direct-send response, or its 202 answer when no live session took the message and the listener stored it. JSON preserves successful response bytes.",
		Fields:      []string{"format", "event_id", "source", "source_event_id", "source_session", "source_dedupe_key", "topic", "dedupe_key", "issued_at", "expires_at", "kept_at", "holder_epoch", "mention_dedupe_keys", "role", "payload_summary", "payload_ref", "payload", "trace_id", "sender", "/sender/session_id", "/sender/machine", "/sender/cwd", "expects_reply", "recipient", "recipient_state", "state", "last_seen", "holder", "kept", "kept_until", "duplicate", "/mention_dedupe_keys/-"},
		Errors:      "The listener refused the message or delivery failed, and nothing is stored. A 202 answer, in which the listener stored the message and no live session took it, is no failure: it exits 0, the text says so, and --json prints the listener's answer with kept and kept_until. In an agent session whose identity cannot be read, with no socket, it exits 1 (UNKNOWN_IDENTITY) and sends nothing. With a socket, GET /session answered refused (403) or not_connected (503) exits 1 and sends nothing; retryable says whether a second try can help.",
		Authority:   "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session. A standalone call with no available credential requires a listener that accepts unauthenticated calls.",
		Examples:    []clikit.Example{{Command: "envoy session send 11111111-1111-1111-1111-111111111111 --message-file -", Class: "fake"}},
		Arguments:   []clikit.Argument{{Name: "SESSION", Binding: "session", Required: true, Selector: "", Description: "SESSION identifies the item."}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true},
		ExitCodes:   []clikit.Exit{{Code: outcomeUnknown, Meaning: "The write may have landed. Rerun with --idempotency-key and the original key and inputs."}},
		Flags:       sendFlagDetails(),
	})
}
