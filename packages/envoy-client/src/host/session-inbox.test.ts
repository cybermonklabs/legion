import { describe, expect, test } from "bun:test";
import type { InboundEnvelope } from "@legion/contracts";
import { inboundTimestamp } from "../delivery";
import type { HandledIdentity } from "./identity";
import { T0 } from "./records-test-fixtures";
import { createSessionInbox, INBOX_LIMIT } from "./session-inbox";

const envelope = (label: string) =>
  ({ event_id: label, issued_at: T0, payload_summary: `words ${label}` }) as InboundEnvelope;

const identity = (eventId: string): HandledIdentity => ({
  sessionId: "ses_recorded",
  source: "github",
  eventId,
});

describe("the deliveries that envoy_inbox answers", () => {
  test("are the newest ones, the newest first", () => {
    const inbox = createSessionInbox();
    const labels = Array.from({ length: INBOX_LIMIT + 1 }, (_, index) => `event-${index}`);
    for (const label of labels) inbox.note(envelope(label), "ses_sender");
    expect(inbox.deliveries().map(({ event_id }) => event_id)).toEqual(labels.slice(1).reverse());
    expect(inbox.deliveries()[0]).toEqual({
      event_id: `event-${INBOX_LIMIT}`,
      at: inboundTimestamp(T0),
      from: "ses_sender",
      summary: `words event-${INBOX_LIMIT}`,
    });
  });

  test("name a repeat once where the host gives its identity, and each time where it does not", () => {
    const inbox = createSessionInbox();
    const once = { identity: identity("event-1"), now: T0 };
    expect(inbox.note(envelope("event-1"), "ses_sender", once)).toBe(true);
    expect(inbox.note(envelope("event-1"), "ses_sender", once)).toBe(false);
    expect(inbox.deliveries()).toHaveLength(1);
    expect(inbox.note(envelope("event-1"), "ses_sender")).toBe(true);
    expect(inbox.deliveries()).toHaveLength(2);
  });
});
