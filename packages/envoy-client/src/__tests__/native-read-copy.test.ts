import { expect, test } from "bun:test";
import {
  decodeRoleCatchupAnswer,
  encodeRoleCatchupAnswer,
  type RoleMailCopy,
} from "@legion/contracts/envoy-native";
import { playSharedEnvelopes } from "../../test/native/shared-envelopes";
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
  expect<unknown>(readRoleCopy(REVIEWER, copy({}))).toEqual({ known: { ...ENVELOPE, format: 1 } });
});

playSharedEnvelopes(
  (body) => {
    const read = readRoleCopy(REVIEWER, copy({ body }));
    if (!("never" in read)) return read;
    expect(read).toEqual({ never: { kind: "unreadable" } });
    return "unreadable";
  },
  {
    encode: (body) =>
      encodeRoleCatchupAnswer({
        result: "page",
        next: 1n,
        more: false,
        gap_at: null,
        copies: [copy({ body })],
      }),
    decode: decodeRoleCatchupAnswer,
  }
);

test("R9: one in a higher format is newer, whatever else it holds", () => {
  expect(readRoleCopy(REVIEWER, copy({ body: '{"format":2,"later":true}' }))).toEqual({ newer: 2 });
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
