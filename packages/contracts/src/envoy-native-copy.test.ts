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
  protected_projects: ["HIDE", "PRIV"],
  body: '{ "event_id" : "message" }',
};

const { log_seq: _, list_seq: __, log_time: ___, ...rest } = header;
const gap = { ...rest, kind: "gap" as const };

test("copy headers reject every missing or doubled known value", () => {
  const lines = copy.copyHeaderLines(header);
  for (const [name, value] of lines) {
    expect(() => copy.parseCopyHeader(lines.filter(([key]) => key !== name))).toThrow();
    expect(() => copy.parseCopyHeader([...lines, [name.toLowerCase(), value]])).toThrow();
  }
});

test("a copy header names the first subject where the log has another one", () => {
  const named = { ...header, first_subject: "notifications.agent.ses_a" };
  const lines = copy.copyHeaderLines(named);
  expect(lines).toEqual([
    ...copy.copyHeaderLines(header),
    ["Envoy-First-Subject", "notifications.agent.ses_a"],
  ]);
  expect(copy.parseCopyHeader(lines)).toEqual(named);
  expect(copy.parseCopyHeader(copy.copyHeaderLines(header))).toEqual(header);
  const unknown = { ...header, first_subject: copy.FIRST_SUBJECT_UNKNOWN };
  expect(copy.parseCopyHeader(copy.copyHeaderLines(unknown))).toEqual(unknown);
  expect(() => copy.copyHeaderLines({ ...header, first_subject: "" })).toThrow();
  // @ts-expect-error
  expect(() => copy.copyHeaderLines({ ...gap, first_subject: "a" })).toThrow("is not held here");
});

test("a copy header passes over a header that it does not know", () => {
  const lines = copy.copyHeaderLines(header);
  expect(copy.parseCopyHeader([...lines, ["Envoy-Later-Header", ""]])).toEqual(header);
});

test("a gap entry's header names no source message", () => {
  // @ts-expect-error
  expect(() => copy.copyHeaderLines({ ...header, kind: "gap" })).toThrow("is not held here");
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
    expect(() => copy.encodeRemovalBody(body)).toThrow();
    for (const kind of ["project_removed", "gap", "future"])
      expect(() => copy.encodeCopyBody(kind as copy.CopyKind, body), kind).toThrow();
  });
  test("lists what it asks of its reader, sorted and each once", () => {
    const keys = Array.from(
      { length: copy.COPY_PROTECTED_PROJECTS_MAX + 1 },
      (_, i) => `P${String(i).padStart(4, "0")}`
    );
    const full = keys.slice(1);
    const held = [
      [],
      ["PRIV"],
      full,
      ["login:"],
      ["login:ACME"],
      ["HIDE", "PRIV", "login:ACME,CORE"],
      [...full, "login:"],
      [`login:${full.join(",")}`],
      [...full.slice(1), "login:P0001"],
    ];
    for (const list of held) {
      const listed = { ...body, protected_projects: list };
      expect(copy.decodeCopyBody("message", copy.encodeCopyBody("message", listed))).toEqual(
        listed
      );
    }
    const refused = [
      undefined,
      null,
      "PRIV",
      ["PRIV", "HIDE"],
      ["PRIV", "PRIV"],
      ["priv"],
      keys,
      ["login:ACME", "HIDE"],
      ["login:ACME", "login:CORE"],
      ["login:CORE,ACME"],
      ["login:ACME,ACME"],
      ["login:acme"],
      ["login:ACME,"],
      ["login"],
      [`login:${keys.join(",")}`],
      [...full, "login:P0000"],
    ];
    for (const list of refused) {
      const listed = { ...body, protected_projects: list };
      const name = String(list).slice(0, 40);
      expect(() => copy.encodeCopyBody("message", listed as never), name).toThrow();
      expect(() => copy.decodeCopyBody("message", JSON.stringify(listed)), name).toThrow();
    }
  });
  test("refuses fields that belong in a header", () => {
    for (const extra of [{ log_seq: "1" }, { kind: "message" }, { message_id: header.message_id }])
      expect(() => copy.decodeCopyBody("message", JSON.stringify({ ...body, ...extra }))).toThrow();
  });
});
