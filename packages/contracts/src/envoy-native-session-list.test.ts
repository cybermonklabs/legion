import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import * as lists from "./envoy-native-session-list";
import { textBytes } from "./envoy-native-text";
import { refusalOf } from "./envoy-native-vectors.test-support";

interface Vector {
  name: string;
  body: string;
  decoded?: unknown;
  encoded?: string;
  read_only?: true;
  refused?: true;
  reason?: string;
}

const { description: _, ...tables } = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/session-list.json"), "utf8")
) as Record<string, Vector[]>;

const codecs: Record<
  string,
  readonly [decode: (body: string | Uint8Array) => object, encode: (value: never) => string]
> = {
  list_requests: [lists.decodeSessionListRequest, lists.encodeSessionListRequest],
  list_answers: [lists.decodeSessionListAnswer, lists.encodeSessionListAnswer],
};

function plain(value: unknown): unknown {
  return JSON.parse(
    JSON.stringify(value, (_key, field) => {
      if (field instanceof Map) return Object.fromEntries(field);
      return typeof field === "bigint" ? Number(field) : field;
    })
  );
}

test("every table of the vectors has its codec", () => {
  expect(Object.keys(tables).sort()).toEqual(Object.keys(codecs).sort());
});

for (const [table, [decode, encode]] of Object.entries(codecs)) {
  describe(table, () => {
    for (const vector of tables[table] ?? []) {
      test(`${vector.name} is ${vector.refused ? "refused" : "read"}`, () => {
        if (vector.refused) {
          const refusal = refusalOf(() => decode(vector.body));
          expect(refusal).toBeDefined();
          expect(refusal).toEndWith(vector.reason ?? "");
          return;
        }
        const decoded = decode(vector.body);
        expect(plain(decoded)).toEqual(vector.decoded);
        expect(decode(textBytes(vector.body))).toEqual(decoded);
        if (vector.read_only) {
          expect(() => encode(decoded as never)).toThrow();
          return;
        }
        expect(encode(decoded as never)).toBe(vector.encoded ?? vector.body);
      });
    }
  });
}

test("an encoder refuses what its decoder refuses", () => {
  const change: lists.SessionListChange = {
    request_id: "0123456789abcdef0123456789abcdef",
    start: false,
    base: { log_id: "l", list_seq: 1n, write: "4f".repeat(16) },
    add: [],
    remove: [],
    whole: false,
    saved: [],
    new_session: false,
  };
  const refused = (other: Partial<lists.SessionListChange>) =>
    refusalOf(() => lists.encodeSessionListRequest({ ...change, ...other }));
  expect(refused({})).toBeUndefined();
  expect(refused({ replaces: ["ses_b"] })).toBeUndefined();
  expect(refused({ start: true })).toContain("only one of start and presence");
  expect(refused({ whole: true })).toContain("without start");
  expect(refused({ last_write: null })).toContain("only one of whole and last_write");
  expect(refused({ came_by: null })).toContain("only one of whole and came_by");
  expect(refused({ base: { log_id: "", list_seq: 1n, write: "4f".repeat(16) } })).toContain(
    "log_id"
  );
  for (const write of ["", "4".repeat(31), "4F".repeat(16)]) {
    expect(refused({ base: { log_id: "l", list_seq: 1n, write } })).toContain("write");
  }
  expect(refused({ add: ["\ud800"] })).toBeDefined();
});

test("a start names at most the 1,000 newest sessions that it replaced", () => {
  const start: lists.SessionListChange = {
    request_id: "0123456789abcdef0123456789abcdef",
    start: true,
    base: null,
    add: [],
    remove: [],
    whole: false,
    saved: [],
    new_session: false,
    presence: {
      protocol: 1,
      session_id: "ses_a",
      client_instance_id: "i1",
      instance_missing: false,
      plugin: "p",
      plugin_version: "1",
      machine_id: "",
      host: "",
      dir: "",
      title: "",
      capabilities: [],
    },
  };
  const named = (count: number): lists.SessionListChange => ({
    ...start,
    replaces: Array.from({ length: count }, (_, i) => `s${i}`),
  });
  const most = named(1000);
  expect(lists.decodeSessionListRequest(lists.encodeSessionListRequest(most))).toEqual(most);
  expect(refusalOf(() => lists.encodeSessionListRequest(named(1001)))).toEndWith(
    "1001 replaced sessions, more than 1000"
  );
  const other = { ...start, replaces: ["a.b"] };
  expect(refusalOf(() => lists.encodeSessionListRequest(other))).toContain("replaces 0");
});

test("an answer is not written that its decoder refuses", () => {
  const list: lists.SessionList = {
    log_id: "l",
    list_seq: 1n,
    write: "4f".repeat(16),
    list_id: "s1",
    topics: [],
    leaves_out: [],
    taken_off: new Map(),
  };
  const refused = (other: Partial<lists.SessionList>) =>
    refusalOf(() =>
      lists.encodeSessionListAnswer({
        request_id: "0123456789abcdef0123456789abcdef",
        result: { status: "changed", list: { ...list, ...other }, context_id: "5e".repeat(32) },
      })
    );
  expect(refused({})).toBeUndefined();
  expect(refused({ list_seq: 0n })).toContain("list_seq");
  expect(refused({ list_id: "" })).toContain("list_id");
  expect(refused({ write: "" })).toContain("write");
  expect(refused({ came_by: 0n })).toContain("came_by");
  expect(refused({ came_by: 1n })).toBeUndefined();
  expect(refused({ came_by: 9007199254740991n })).toBeUndefined();
  expect(refused({ came_by: 9007199254740992n })).toContain("whole number");
  expect(refused({ taken_off: new Map([["later_word", ["a"]]]) })).toBeUndefined();
  expect(refused({ taken_off: new Map([["No Right", ["a"]]]) })).toContain("a reason is not");
  expect(refused({ taken_off: new Map([["no_\ud800", ["a"]]]) })).toContain("a reason is not");
  expect(refused({ leaves_out: [{ topic: "a", what: ["later_word"] }] })).toBeUndefined();
  expect(refused({ leaves_out: [{ topic: "a", what: ["later_word", ""] }] })).toContain(
    "what 1 is not"
  );
  expect(refused({ left_out: 0n })).toBeUndefined();
  expect(refused({ left_out: 1n })).toContain("left_out_since");
  expect(refused({ left_out_since: 1 })).toContain("left_out_since without left_out");
});

test("an answer leaves out what is empty", () => {
  const list: lists.SessionList = {
    log_id: "l",
    list_seq: 1n,
    write: "4f".repeat(16),
    list_id: "s1",
    topics: [],
    leaves_out: [],
    taken_off: new Map(),
  };
  const lacks = { projects: [], others: false };
  const later = { topics: [], retry_after_ms: 1 };
  for (const result of [
    { status: "changed", list, context_id: "5e".repeat(32), lacks },
    { status: "no_list", last_write: null, lacks },
    { status: "stored", list, added: [], refused: [], later },
  ] as const) {
    const text = lists.encodeSessionListAnswer({ request_id: "0".repeat(32), result });
    expect(text).not.toMatch(/lacks|later/);
  }
});

test("a word on a replaced session carries its own fields alone", () => {
  const refused = (replaced: lists.SessionReplaced) =>
    refusalOf(() =>
      lists.encodeSessionListAnswer({
        request_id: "0123456789abcdef0123456789abcdef",
        result: {
          status: "stored",
          list: {
            log_id: "l",
            list_seq: 1n,
            write: "4f".repeat(16),
            list_id: "s1",
            topics: [],
            leaves_out: [],
            taken_off: new Map(),
          },
          added: [],
          refused: [],
          replaced: new Map([["ses_b", replaced]]),
        },
      })
    );
  expect(refused({ status: "held", by: "ses_c" })).toBeUndefined();
  expect(refused({ status: "try_again", retry_after_ms: 1 })).toBeUndefined();
  expect(refused({ status: "held" })).toContain("by is not a session id");
  expect(refused({ status: "try_again" })).toContain("retry_after_ms is not a whole number");
  expect(refused({ status: "taken", by: "ses_c" })).toContain("by beside the status taken");
  expect(refused({ status: "held", by: "ses_c", retry_after_ms: 1 })).toContain(
    "retry_after_ms beside the status held"
  );
  expect(refused({ status: "Later" })).toContain("status is not one lowercase word");
});

test("list answers carry only their own gap and move fields", () => {
  const list: lists.SessionList = {
    log_id: "l",
    list_seq: 1n,
    write: "4f".repeat(16),
    list_id: "s1",
    topics: [],
    leaves_out: [],
    taken_off: new Map(),
  };
  const gap = {
    gap_id: "7c".repeat(16),
    kind: "lost",
    session: "ses_a",
    mailbox_id: "m",
    since: 1,
    open_start: true,
  } as const;
  for (const result of [
    { status: "stored", list, added: [], refused: [], gap },
    { status: "changed", list, context_id: "5e".repeat(32), gap },
    { status: "no_list", last_write: "4f".repeat(16), came_by: 1n },
    { status: "no_list", last_write: null },
  ] as const) {
    const answer = { request_id: "0".repeat(32), result };
    expect(lists.decodeSessionListAnswer(lists.encodeSessionListAnswer(answer))).toEqual(answer);
  }
  for (const status of ["no_list", "ended"] as const) {
    const result = { status, last_write: null, gap };
    expect(() => lists.encodeSessionListAnswer({ request_id: "0".repeat(32), result })).toThrow(
      /gap/
    );
  }
  for (const change of [
    { gap_id: "" },
    { kind: "went_to" },
    { kind: "went_back" },
    { kind: "lost", to: "ses_b" },
  ]) {
    expect(() =>
      lists.encodeSessionListAnswer({
        request_id: "0".repeat(32),
        result: { status: "stored", list, added: [], refused: [], gap: { ...gap, ...change } },
      })
    ).toThrow();
  }
  expect(() =>
    lists.encodeSessionListAnswer({
      request_id: "0".repeat(32),
      result: { status: "no_list", last_write: null, came_by: 0n },
    })
  ).toThrow(/came_by/);
});
