import { expect, test } from "bun:test";
import {
  encodeSessionLiveCopy,
  type SessionMessageCopy,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { headers } from "@nats-io/nats-core";
import { SESSION } from "../../test/native/hub-bench";
import { linked as rig } from "../../test/native/mail-link-bench";

const copy: Omit<SessionMessageCopy, "seq"> = {
  session: SESSION,
  before: 0n,
  log_id: "l1",
  log_seq: 1n,
  list_seq: 1n,
  message_id: "a".repeat(64),
  kind: "message",
  first_at: 1,
  publication_digest: "b".repeat(64),
  publisher: "dispatch",
  mention_dedupe_keys: new Map(),
  origin_subject: `notifications.agent.ACME.${SESSION}`,
  origin_project: "ACME",
  body: "{}",
};

for (const fault of [
  "none",
  "foreign",
  "missing-id",
  "missing-before",
  "bad-sequence",
  "no-headers",
] as const) {
  test(`${fault} preserves ownership and recoverable mailbox numbers`, async () => {
    const r = rig();
    const encoded = encodeSessionLiveCopy("m1", copy);
    const made = headers();
    made.set("Nats-Stream", "ENVOY_MAILBOXES");
    if (fault !== "no-headers") {
      for (const [key, value] of encoded.headers) made.set(key, value);
      made.set(
        "Nats-Subject",
        sessionMailboxSubject(fault === "foreign" ? "another-session" : SESSION, r.context)
      );
      made.set("Nats-Sequence", fault === "bad-sequence" ? "bad" : "1");
    }
    if (fault === "missing-id") made.delete("Envoy-Message-Id");
    if (fault === "missing-before") made.delete("Envoy-Mailbox-Before");
    r.connection.publish(sessionLiveSubject(SESSION, r.context), encoded.body, { headers: made });
    await r.clock.runUntil(10);
    expect(r.live).toHaveLength(1);
    const event = r.live[0];
    if (fault === "missing-id")
      expect(event).toEqual({ kind: "live-unreadable", own: true, mailbox: { id: "m1", seq: 1n } });
    else if (fault === "bad-sequence" || fault === "no-headers")
      expect(event).toEqual({ kind: "live-unreadable", own: fault !== "no-headers" });
    else {
      expect(event).toMatchObject({
        kind: "live",
        own: fault !== "foreign",
        live: { mailbox_id: "m1", copy: { seq: 1n } },
      });
      if (fault === "missing-before")
        expect(event).toMatchObject({ live: { copy: { kind: "unreadable" } } });
    }
    await r.link.close();
  });
}

for (const change of [undefined, null, "no number"] as const) {
  test(`a gap entry counts by its number, with the headers beside it ${change === undefined ? "whole" : (change ?? "missing")}`, async () => {
    const r = rig();
    const made = headers();
    const fields = {
      "Envoy-Mailbox-Before": "40",
      "Envoy-Log-Id": "l1",
      "Envoy-Log-Seq": "7",
      "Envoy-List-Seq": "1",
    };
    for (const [key, value] of Object.entries(fields))
      if (change !== null) made.set(key, change ?? value);
    for (const [key, value] of Object.entries({
      "Envoy-Mailbox-Id": "m1",
      "Envoy-Kind": "gap",
      "Nats-Stream": "ENVOY_MAILBOXES",
      "Nats-Subject": sessionMailboxSubject(SESSION, r.context),
      "Nats-Sequence": "41",
    }))
      made.set(key, value);
    r.connection.publish(sessionLiveSubject(SESSION, r.context), "{}", { headers: made });
    await r.clock.runUntil(10);
    expect(r.live).toEqual([
      { kind: "live", own: true, live: { mailbox_id: "m1", copy: { kind: "gap", seq: 41n } } },
    ]);
    await r.link.close();
  });
}
