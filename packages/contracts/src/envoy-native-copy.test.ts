import { describe, expect, test } from "bun:test";
import * as copy from "./envoy-native-copy";

const id = "0123456789abcdef0123456789abcdef";
const header = {
  mailbox_id: `${id}.${id}`,
  before: 0n,
  log_seq: 1n,
  log_id: `${id}.${id}`,
  list_seq: 1n,
  message_id: "a".repeat(64),
  kind: "message" as const,
  log_time: 1798500000000000000n,
  change: 2n,
};
const body = {
  first_at: 1798500000000,
  publication_digest: "a".repeat(64),
  publisher: "dispatch" as const,
  mention_dedupe_keys: { ses_a: "mention-a" },
  origin_subject: "notifications.dispatch.ACME.events",
  origin_project: "ACME",
  body: '{ "event_id" : "message" }',
};

test("copy headers reject every missing or doubled known value", () => {
  const lines = copy.copyHeaderLines(header);
  for (const [name, value] of lines) {
    expect(() => copy.parseCopyHeader(lines.filter(([key]) => key !== name))).toThrow();
    expect(() => copy.parseCopyHeader([...lines, [name.toLowerCase(), value]])).toThrow();
  }
});

test("copy headers refuse malformed fields and forbidden transport headers", () => {
  const lines = copy.copyHeaderLines(header);
  for (const [name, value] of [
    ["Envoy-Log-Seq", "01"],
    ["Envoy-Mailbox-Before", "-1"],
    ["Envoy-Log-Time", "9223372036854775808"],
    ["Envoy-Change", "18446744073709551616"],
    ["Envoy-Kind", "future"],
  ]) {
    expect(() =>
      copy.parseCopyHeader(lines.map(([key, old]) => [key, key === name ? (value as string) : old]))
    ).toThrow();
  }
  for (const name of ["Nats-Msg-Id", "Nats-TTL"])
    expect(() => copy.parseCopyHeader([...lines, [name, "x"]])).toThrow();
});

for (const kind of ["message", "too_large", "project_removed"] as const) {
  test(`every header of kind ${kind} carries its message id`, () => {
    const parsed = copy.parseCopyHeader(copy.copyHeaderLines({ ...header, kind }));
    expect(parsed.kind).toBe(kind);
    expect(parsed.message_id).toBe(header.message_id);
  });
}

test("a gap entry's header carries its message id and change, and no source", () => {
  const { log_seq, list_seq, log_time, ...rest } = header;
  const gap = { ...rest, kind: "gap" } as const;
  expect(copy.parseCopyHeader(copy.copyHeaderLines(gap))).toEqual(gap);
  for (const source of [{ log_seq }, { list_seq }, { log_time }])
    expect(() => copy.copyHeaderLines({ ...gap, ...source } as never)).toThrow();
});

describe("copy body", () => {
  test("round trips without parsing or rewriting the envelope text", () => {
    for (const kind of ["message", "too_large"] as const)
      expect(copy.decodeCopyBody(kind, copy.encodeCopyBody(kind, body))).toEqual(body);
  });
  test("follows the kind of its copy, not the fields it holds", () => {
    const removal = { first_at: body.first_at, origin_project: "ACME" };
    expect(copy.decodeRemovalBody(copy.encodeRemovalBody(removal))).toEqual(removal);
    expect(() => copy.encodeCopyBody("message", removal as never)).toThrow();
    expect(() => copy.decodeRemovalBody(copy.encodeCopyBody("message", body))).toThrow();
    expect(() => copy.encodeRemovalBody({ ...removal, origin_project: "" })).toThrow();
    for (const kind of ["project_removed", "gap", "future"])
      expect(() => copy.encodeCopyBody(kind as copy.CopyKind, body), kind).toThrow();
  });
  test("refuses fields that belong in a header", () => {
    for (const extra of [{ log_seq: "1" }, { kind: "message" }, { message_id: header.message_id }])
      expect(() => copy.decodeCopyBody("message", JSON.stringify({ ...body, ...extra }))).toThrow();
  });
});
