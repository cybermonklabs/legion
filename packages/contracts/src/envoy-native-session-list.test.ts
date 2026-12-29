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
    base: { log_id: "l", list_seq: 1n },
    add: [],
    remove: [],
    whole: false,
    saved: [],
    new_session: false,
  };
  const refused = (other: Partial<lists.SessionListChange>) =>
    refusalOf(() => lists.encodeSessionListRequest({ ...change, ...other }));
  expect(refused({})).toBeUndefined();
  expect(refused({ start: true })).toContain("only one of start and presence");
  expect(refused({ whole: true })).toContain("without start");
  expect(refused({ base: { log_id: "", list_seq: 1n } })).toContain("log_id");
  expect(refused({ add: ["\ud800"] })).toBeDefined();
});

test("an answer is not written that its decoder refuses", () => {
  const list: lists.SessionList = {
    log_id: "l",
    list_seq: 1n,
    list_id: "s1",
    topics: [],
    leaves_out: [],
    taken_off: new Map(),
  };
  const refused = (other: Partial<lists.SessionList>) =>
    refusalOf(() =>
      lists.encodeSessionListAnswer({
        request_id: "0123456789abcdef0123456789abcdef",
        result: { status: "changed", list: { ...list, ...other } },
      })
    );
  expect(refused({})).toBeUndefined();
  expect(refused({ list_seq: 0n })).toContain("list_seq");
  expect(refused({ list_id: "" })).toContain("list_id");
  expect(refused({ left_out: 0n })).toBeUndefined();
  expect(refused({ left_out: 1n })).toContain("left_out_since");
  expect(refused({ left_out_since: 1 })).toContain("left_out_since without left_out");
});
