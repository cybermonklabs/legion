import { decodeEnvelope } from "@legion/contracts";

export function envelopeText(summary: string, source = "agent"): string {
  return JSON.stringify({
    event_id: summary,
    source,
    source_event_id: summary,
    topic: "notifications.role.reviewer",
    dedupe_key: summary,
    issued_at: 1,
    payload_summary: summary,
    trace_id: "trace",
    sender: { session_id: "ses_a" },
  });
}

export const KNOWN = { known: decodeEnvelope(envelopeText("a message")) };
