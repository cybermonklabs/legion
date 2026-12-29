import { describe, expect, test } from "bun:test";
import {
  decodeRoleCatchupAnswer,
  encodeRoleCatchupAnswer,
  type RoleMailCopy,
} from "@legion/contracts/envoy-native";
import blankFields from "../../../contracts/fixtures/envelope-blank-fields.json";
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
  expect<unknown>(readRoleCopy(REVIEWER, copy({}))).toEqual({ known: { ...ENVELOPE, format: 1 } });
});

type Row = (typeof envelopes.formats)[number];

function bodyOf(row: Row): string {
  let body = row.body ?? "";
  if (row.with !== undefined) {
    const members = new Map<string, string>(envelopes.sender_base as [string, string][]);
    for (const [key, value] of Object.entries(row.with)) members.set(key, value);
    body = `{${[...members].map(([key, value]) => `"${key}":${value}`).join(",")}}`;
  }
  const { nest, zeros, splice } = row;
  if (nest) body = body.replace(nest.at, "[".repeat(nest.depth) + "]".repeat(nest.depth));
  if (zeros) body = body.replace(zeros.at, "0".repeat(zeros.count));
  const units = splice?.units;
  return units ? body.replace(splice.at, String.fromCharCode(...units)) : body;
}

const isBytes = ({ splice }: Row) => splice !== undefined && splice.units === undefined;

describe("each shared row is read as the Go library reads it", () => {
  for (const row of envelopes.formats.filter((row) => !isBytes(row))) {
    test(row.name, () => {
      const read = readRoleCopy(REVIEWER, copy({ body: bodyOf(row) }));
      if (row.status === "unsupported") expect(read).toEqual({ newer: row.format as number });
      else if (row.status === "malformed") expect(read).toEqual({ never: { kind: "unreadable" } });
      else {
        const { known } = read as { known: Record<string, unknown> };
        for (const [key, value] of Object.entries({ format: row.format, ...row.reads })) {
          expect(known[key]).toStrictEqual(value);
        }
        for (const key of row.omits ?? []) expect(known).not.toHaveProperty(key);
      }
    });
  }

  for (const { name, set, valid } of blankFields.cases) {
    test(name, () => {
      const envelope = { ...blankFields.base, ...set };
      const read = readRoleCopy(REVIEWER, copy({ body: JSON.stringify(envelope) }));
      expect<unknown>(read).toEqual(
        valid ? { known: { ...envelope, format: 1 } } : { never: { kind: "unreadable" } }
      );
    });
  }

  for (const row of envelopes.formats.filter(isBytes)) {
    test(`${row.name}: the page that carries it is not read`, () => {
      const { at = "", bytes = [] } = row.splice ?? {};
      const page = encodeRoleCatchupAnswer({
        result: "page",
        next: 1n,
        more: false,
        gap_at: null,
        copies: [copy({ body: bodyOf(row) })],
      });
      const [before = "", after = ""] = page.split(at);
      const text = new TextEncoder();
      const whole = Uint8Array.from([...text.encode(before), ...bytes, ...text.encode(after)]);
      expect(() => decodeRoleCatchupAnswer(whole)).toThrow("UTF-8");
    });
  }
});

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
