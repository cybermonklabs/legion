import { describe, expect, test } from "bun:test";
import * as copy from "./envoy-native-copy";
import { headerBlockBytes } from "./envoy-native-frames";

const header = {
  mailbox_id: "mailbox",
  before: 0n,
  log_seq: 1n,
  log_id: "log",
  list_seq: 1n,
  message_id: "message",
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

test("copy headers round trip full-width decimal values", () => {
  const largest = {
    ...header,
    before: 18446744073709551615n,
    log_seq: 18446744073709551615n,
    list_seq: 18446744073709551615n,
    change: 18446744073709551615n,
    log_time: 9223372036854775807n,
  };
  expect(copy.parseCopyHeader(copy.copyHeaderLines(largest))).toEqual(largest);
});

test("copy headers reject every missing or doubled known value", () => {
  const lines = copy.copyHeaderLines(header);
  for (const [name] of lines) {
    expect(() => copy.parseCopyHeader(lines.filter(([key]) => key !== name))).toThrow();
    expect(() =>
      copy.parseCopyHeader([
        ...lines,
        [name.toLowerCase(), lines.find(([key]) => key === name)?.[1] ?? ""],
      ])
    ).toThrow();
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
    ["Envoy-Mailbox-Id", "bad id"],
    ["Envoy-Message-Id", "bad\r\nid"],
  ]) {
    expect(() =>
      copy.parseCopyHeader(lines.map(([key, old]) => [key, key === name ? value! : old]))
    ).toThrow();
  }
  for (const name of ["Nats-Msg-Id", "Nats-TTL"])
    expect(() => copy.parseCopyHeader([...lines, [name, "x"]])).toThrow();
});

for (const kind of ["message", "too_large", "project_removed", "gap"] as const) {
  test(`the header keeps ${kind}`, () =>
    expect(copy.parseCopyHeader(copy.copyHeaderLines({ ...header, kind })).kind).toBe(kind));
}

describe("copy body", () => {
  test("round trips without parsing or rewriting the envelope text", () => {
    expect(copy.decodeCopyBody(copy.encodeCopyBody(body))).toEqual(body);
  });
  test("refuses fields that belong in a header and malformed metadata", () => {
    for (const extra of [
      { log_seq: "1" },
      { kind: "message" },
      { first_at: 9007199254740992 },
      { publication_digest: "bad" },
      { mention_dedupe_keys: [] },
      { body: {} },
    ])
      expect(() => copy.decodeCopyBody(JSON.stringify({ ...body, ...extra }))).toThrow();
  });
  test("the body limit counts the encoded body string, including its quotes", () => {
    const largest = { ...body, body: "a".repeat(copy.COPY_TEXT_MAX_BYTES - 2) };
    expect(new TextEncoder().encode(JSON.stringify(largest.body)).length).toBe(
      copy.COPY_TEXT_MAX_BYTES
    );
    expect(copy.decodeCopyBody(copy.encodeCopyBody(largest))).toEqual(largest);
    expect(() => copy.encodeCopyBody({ ...largest, body: `${largest.body}a` })).toThrow();
  });
});

test("the largest copy header block reaches its exact bound", () => {
  const largest = {
    ...header,
    mailbox_id: "m".repeat(64),
    log_id: "l".repeat(64),
    message_id: "m".repeat(copy.COPY_MESSAGE_ID_MAX_BYTES),
    before: 18446744073709551615n,
    log_seq: 18446744073709551615n,
    list_seq: 18446744073709551615n,
    change: 18446744073709551615n,
    log_time: 9223372036854775807n,
    kind: "project_removed" as const,
  };
  expect(headerBlockBytes(copy.copyHeaderLines(largest))).toBe(copy.COPY_HEADER_MAX_BYTES);
});
