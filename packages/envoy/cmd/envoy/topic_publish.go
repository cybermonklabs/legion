package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addTopicPublish(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "publish TOPIC", Short: "Publish a message to an Envoy topic.", RunE: runTopicPublish}
	clikit.AddOutputFlags(cmd)
	messageFlags(cmd)
	messageFieldFlags(cmd)
	cmd.Flags().String("idempotency-key", "", "Key to use for this message; defaults to a generated UUID")
	cmd.Flags().Bool("keep", false, "Control retention when supplied; omitted uses the listener default")
	cmd.Flags().String("payload-json", "", "Structured JSON payload data")
	cmd.Args = messageArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Source: "local", Right: clikit.NoRight,
		Description: "Publish to TOPIC as source agent, using the credential’s owner session when one exists. Delivery is asynchronous. This does not address one session directly. Use session send for a specific recipient.",
		Input:       "Use --message-file PATH to read the body, or --message-file - to read stdin once. Use --message TEXT only outside an agent session. Inline bodies can be expanded by the shell before Envoy sees them. Supply --payload-json for structured JSON payload data.",
		Output:      "The listener’s publish response. --keep and --keep=true request retention, --keep=false disables it, and omitting --keep leaves the listener default.",
		Fields:      []string{"format", "event_id", "source", "source_event_id", "source_session", "source_dedupe_key", "topic", "dedupe_key", "issued_at", "expires_at", "kept_at", "holder_epoch", "mention_dedupe_keys", "role", "payload_summary", "payload_ref", "payload", "trace_id", "sender", "/sender/session_id", "/sender/machine", "/sender/cwd", "expects_reply", "holder", "holder_state", "kept", "kept_reason", "recipient", "kept_until", "last_seen", "recipients", "recipients_connected", "duplicate", "warnings", "/mention_dedupe_keys/-", "/warnings/-"},
		Errors:      "The listener refused the message or delivery failed, and nothing is stored. A 202 answer, in which the listener stored the message and no live session took it, is no failure: it exits 0, the text says so, and --json prints the listener's answer with kept and kept_until. In an agent session whose identity cannot be read, with no socket, it exits 1 (UNKNOWN_IDENTITY) and sends nothing. With a socket, GET /session answered refused (403) or not_connected (503) exits 1 and sends nothing; retryable says whether a second try can help.",
		Authority:   "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session. A standalone call with no available credential requires a listener that accepts unauthenticated calls.",
		Examples:    []clikit.Example{{Command: "envoy topic publish notifications.team.example --message-file -", Class: "fake"}},
		Arguments:   []clikit.Argument{{Name: "TOPIC", Binding: "topic", Required: true, Selector: "", Description: "TOPIC identifies the item."}},
		Marks:       clikit.Marks{Writes: true, Idempotent: true},
		ExitCodes:   []clikit.Exit{{Code: outcomeUnknown, Meaning: "The write may have landed. Rerun with --idempotency-key and the original key and inputs."}},
		Flags:       sendFlagDetails(),
	})
}
