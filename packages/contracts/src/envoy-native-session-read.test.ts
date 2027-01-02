import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import * as reads from "./envoy-native-session-read";
import * as pages from "./envoy-native-session-read-page";
import { refusalOf } from "./envoy-native-vectors.test-support";

interface Vector {
  name: string;
  subject?: string;
  body: string;
  decoded?: unknown;
  encoded?: string;
  faults?: string[];
  read_only?: true;
  refused?: true;
  request_id?: string;
  reason?: string;
}

const {
  description: _,
  ci_references: references,
  ...tables
} = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/session-read.json"), "utf8")
) as Record<string, Vector[]>;

const codecs: Record<
  string,
  readonly [decode: (body: string | Uint8Array) => object, encode: (value: never) => string]
> = {
  one_requests: [reads.decodeSessionReadOneRequest, reads.encodeSessionReadOneRequest],
  one_answers: [reads.decodeSessionReadOneAnswer, reads.encodeSessionReadOneAnswer],
  read_requests: [pages.decodeSessionReadRequest, pages.encodeSessionReadRequest],
  page_answers: [pages.decodeSessionReadPageAnswer, pages.encodeSessionReadPageAnswer],
};

function plain(value: unknown, faults: string[]): unknown {
  return JSON.parse(
    JSON.stringify(value, (key, field) => {
      if (key === "fault") {
        faults.push(field);
        return undefined;
      }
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
        const faults: string[] = [];
        expect(plain(decoded, faults)).toEqual(vector.decoded);
        expect(faults).toHaveLength(vector.faults?.length ?? 0);
        faults.forEach((fault, i) => {
          expect(fault).toEndWith(vector.faults?.[i] ?? "");
        });
        if (vector.read_only) {
          expect(() => encode(decoded as never)).toThrow();
          return;
        }
        expect(encode(decoded as never)).toBe(vector.encoded ?? vector.body);
      });
    }
  });
}

describe("ci_references", () => {
  for (const { name, subject = "", body, decoded, refused, reason = "" } of references ?? []) {
    test(`${name} is ${refused ? "refused" : decoded === null ? "no reference" : "read"}`, () => {
      const read = () => reads.decodeCiReference(subject, body) ?? null;
      if (refused) {
        const refusal = refusalOf(read);
        expect(refusal).toBeDefined();
        expect(refusal).toEndWith(reason);
        return;
      }
      expect(read() as unknown).toEqual(decoded);
    });
  }
});

test("a refused answer names its request where that can be read", () => {
  const refused = (tables.one_answers ?? []).filter((vector) => vector.refused);
  const named = refused.map(({ body }) => {
    try {
      return reads.decodeSessionReadOneAnswer(body);
    } catch (error) {
      return error instanceof reads.UnreadableSessionAnswer ? error.request_id : undefined;
    }
  });
  expect(named as unknown[]).toEqual(refused.map(({ request_id }) => request_id));
});

test("an answer is written only with the message that its status has", () => {
  const request_id = "0123456789abcdef0123456789abcdef";
  const message: reads.SessionStoredMessage = {
    log_seq: 1n,
    kind: "message",
    message_id: "4f".repeat(32),
    first_at: 1,
    publication_digest: "4f".repeat(32),
    publisher: "github",
    mention_dedupe_keys: new Map(),
    origin_subject: "notifications.github.acme.widgets.ci.status.failure",
    origin_project: "",
    body: "",
  };
  const refused = (result: reads.SessionReadOneResult) =>
    refusalOf(() => reads.encodeSessionReadOneAnswer({ request_id, result }));
  expect(refused({ status: "message", message })).toBeUndefined();
  expect(refused({ status: "message" })).toContain("message: not a JSON object");
  expect(refused({ status: "ended", message })).toContain("message beside the status ended");
});
