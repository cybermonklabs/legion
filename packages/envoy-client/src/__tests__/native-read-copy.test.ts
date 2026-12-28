import { expect, test } from "bun:test";
import type { RoleMailCopy } from "@legion/contracts/envoy-native";
import envelopes from "../../../contracts/fixtures/envoy-native/envelope.json";
import { readRoleCopy } from "../native/read-copy";

const REVIEWER = { role: "reviewer", project: "ACME" };

function copy(change: Partial<RoleMailCopy>): RoleMailCopy {
  return {
    copy: "a".repeat(64),
    seq: 1n,
    first_at: 1,
    repeat: false,
    publication_digest: "b".repeat(64),
    origin_subject: "envoy.roles.v1.send.dispatch.dispatch",
    origin_project: "ACME",
    body: JSON.stringify(ENVELOPE),
    ...change,
  };
}

const ENVELOPE = {
  event_id: "e1",
  source: "agent",
  source_event_id: "e1",
  topic: "notifications.role.reviewer",
  dedupe_key: "e1",
  issued_at: 1,
  payload_summary: "a message",
  trace_id: "t1",
};

test("an envelope is known, also from Dispatch by the role service", () => {
  expect(readRoleCopy(REVIEWER, copy({}))).toBe("known");
});

test("each shared row is read as the Go library reads it", () => {
  const words = { supported: "known", unsupported: "newer" } as const;
  for (const { name, body, status } of envelopes.formats) {
    const read = readRoleCopy(REVIEWER, copy({ body }));
    const word =
      status in words ? words[status as keyof typeof words] : { never: { kind: "unreadable" } };
    expect([name, read]).toEqual([name, word]);
  }
});

test("R9: one in a higher format is newer, whatever else it holds", () => {
  expect(readRoleCopy(REVIEWER, copy({ body: '{"format":2,"later":true}' }))).toBe("newer");
});

test("R10: a body in a known format that does not parse is refused as unreadable", () => {
  for (const body of ["", "{", "[]", JSON.stringify({ ...ENVELOPE, event_id: 7 })]) {
    expect(readRoleCopy(REVIEWER, copy({ body }))).toEqual({ never: { kind: "unreadable" } });
  }
});

test("R11: agent input in a role's mailbox is refused by its origin subject alone", () => {
  const origins = [
    "notifications.legion.acme.input.v1.01a2a80a-e8ad-7241-9081-1218b905fe00.instruction",
    "notifications.legion.acme.input.v9.anything",
  ];
  for (const origin_subject of origins) {
    expect(readRoleCopy(REVIEWER, copy({ origin_subject, body: "{" }))).toEqual({
      never: { kind: "agent_input_refused", case: "role_mailbox" },
    });
  }
});
