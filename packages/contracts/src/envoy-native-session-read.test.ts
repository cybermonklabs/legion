import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import * as reads from "./envoy-native-session-read";
import { textBytes } from "./envoy-native-text";
import { refusalOf } from "./envoy-native-vectors.test-support";

interface Vector {
  name: string;
  body: string;
  decoded?: unknown;
  encoded?: string;
  faults?: string[];
  refused?: true;
  reason?: string;
}

const { description: _, ...tables } = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/session-read.json"), "utf8")
) as Record<string, Vector[]>;

const codecs: Record<
  string,
  readonly [decode: (body: string | Uint8Array) => object, encode: (value: never) => string]
> = {
  read_requests: [reads.decodeSessionReadRequest, reads.encodeSessionReadRequest],
  page_answers: [reads.decodeSessionReadPageAnswer, reads.encodeSessionReadPageAnswer],
  one_answers: [reads.decodeSessionReadOneAnswer, reads.encodeSessionReadOneAnswer],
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
        expect(decode(textBytes(vector.body))).toEqual(decoded);
        expect(encode(decoded as never)).toBe(vector.encoded ?? vector.body);
      });
    }
  });
}

const request_id = "0123456789abcdef0123456789abcdef";
const message: reads.SessionStoredMessage = {
  log_seq: 1n,
  message_id: "a".repeat(64),
  kind: "message",
  first_at: 1,
  publication_digest: "b".repeat(64),
  publisher: "dispatch",
  mention_dedupe_keys: new Map(),
  origin_subject: "notifications.dispatch",
  origin_project: "",
  body: "{}",
};
const page: reads.SessionReadPage = {
  status: "page",
  log_id: "l",
  reached: 1n,
  more: false,
  unreadable: [],
  leaves_out: [],
  messages: [message],
};

test("an encoder refuses what its decoder refuses", () => {
  const request = { request_id, topic: "a", limit: 50 };
  const refusedRequest = (change: object) =>
    refusalOf(() => reads.encodeSessionReadRequest({ ...request, ...change }));
  expect(refusedRequest({})).toBeUndefined();
  expect(refusedRequest({ limit: 101 })).toContain("limit");
  expect(refusedRequest({ after: { log_id: "l", log_seq: 1n }, since: 1 })).toContain("since");
  expect(refusedRequest({ one: { log_id: "l", log_seq: 1n } })).toContain("more than one form");
  const lone = { log_id: "l", log_seq: 1n, session: "ses_a" };
  expect(refusalOf(() => reads.encodeSessionReadRequest({ request_id, one: lone }))).toContain(
    "mailbox_id"
  );

  const refusedPage = (change: Partial<reads.SessionReadPage>) =>
    refusalOf(() =>
      reads.encodeSessionReadPageAnswer({ request_id, result: { ...page, ...change } })
    );
  expect(refusedPage({})).toBeUndefined();
  expect(refusedPage({ reached: 0n })).toContain("behind the end of the page");
  expect(refusedPage({ unreadable: [{ from: 1n, to: 2n }] })).toContain("to is not");
  expect(refusedPage({ expired: { from: 1n, to: 2n } })).toContain("to is not");
  expect(refusedPage({ leaves_out: ["CI"] })).toContain("leaves_out 0 is not");
});

test("a message is not written that a session could not read", () => {
  const broken = { ...message, first_at: 0 };
  expect(
    refusalOf(() =>
      reads.encodeSessionReadPageAnswer({ request_id, result: { ...page, messages: [broken] } })
    )
  ).toContain("first_at");
  expect(
    refusalOf(() =>
      reads.encodeSessionReadOneAnswer({
        request_id,
        result: { status: "message", message: broken },
      })
    )
  ).toContain("first_at");
});
