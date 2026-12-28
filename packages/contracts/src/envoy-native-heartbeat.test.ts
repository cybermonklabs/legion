import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeHeartbeatAnswer,
  decodeHeartbeatRequest,
  decodeReadServiceRecord,
  ENVOY_HEARTBEAT_VERB,
  encodeHeartbeatAnswer,
  encodeHeartbeatRequest,
  encodeReadServiceRecord,
} from "./envoy-native-heartbeat";
import { sessionServiceSubject } from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

interface VectorTable {
  valid: { name: string; value: string; encoded?: string }[];
  refused: { name: string; value: string; splice?: VectorSplice; reason: string }[];
}

type Body = string | Uint8Array;

const vectors = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/heartbeat.json"), "utf8")
) as {
  subject: { session: string; context: string; subject: string };
  requests: VectorTable;
  read_service: VectorTable;
  answers: VectorTable & { read_only: { name: string; value: string; code: string }[] };
};
const { session } = vectors.subject;
const request_id = "0123456789abcdef0123456789abcdef";

test("a heartbeat goes to the subject of its session and context", () => {
  const { context, subject } = vectors.subject;
  expect(sessionServiceSubject(ENVOY_HEARTBEAT_VERB, session, context)).toBe(subject);
});

const CODECS = {
  "heartbeat request": {
    table: vectors.requests,
    decode: (body: Body) => decodeHeartbeatRequest(body, session),
    roundTrip: (body: Body) => encodeHeartbeatRequest(decodeHeartbeatRequest(body, session)),
  },
  "heartbeat answer": {
    table: vectors.answers,
    decode: decodeHeartbeatAnswer,
    roundTrip: (body: Body) => encodeHeartbeatAnswer(decodeHeartbeatAnswer(body)),
  },
  "read service record": {
    table: vectors.read_service,
    decode: decodeReadServiceRecord,
    roundTrip: (body: Body) => encodeReadServiceRecord(decodeReadServiceRecord(body)),
  },
};

for (const [type, { table, decode, roundTrip }] of Object.entries(CODECS)) {
  describe(type, () => {
    for (const row of table.valid) {
      test(`reads ${row.name}`, () => {
        const want = row.encoded ?? row.value;
        expect(roundTrip(row.value)).toBe(want);
        expect(roundTrip(textBytes(row.value))).toBe(want);
      });
    }
    for (const row of table.refused) {
      test(`refuses ${row.name}`, () => {
        const bodies = row.splice
          ? [vectorBody(row.value, row.splice)]
          : [row.value, textBytes(row.value)];
        for (const body of bodies) {
          const refusal = refusalOf(() => decode(body));
          expect(refusal).toStartWith(type);
          expect(row.reason).not.toBe("");
          expect(refusal).toContain(row.reason);
        }
      });
    }
  });
}

for (const row of vectors.answers.read_only) {
  test(`reads and does not write ${row.name}`, () => {
    const answer = decodeHeartbeatAnswer(row.value);
    expect(answer).toEqual({ request_id, refusal: { code: row.code } });
    expect(() => encodeHeartbeatAnswer(answer)).toThrow(/^heartbeat answer: code/);
  });
}

test("each encoder refuses a value its decoder refuses", () => {
  for (const encode of [
    () => encodeHeartbeatRequest({ request_id: "x", end: "i1" }),
    () => encodeHeartbeatRequest({ request_id, end: "" }),
    () => encodeHeartbeatRequest({ request_id, end: "\ud800" }),
    () => encodeReadServiceRecord({ since: "2026-12-27T22:30:00Z" }),
    () => encodeReadServiceRecord({ since: "2026-12-27", previous: "2026-12-27T23:30:00Z" }),
    () => encodeHeartbeatAnswer({ request_id: "x", result: { presence: "stands" } }),
    () => encodeHeartbeatAnswer({ request_id, refusal: { code: "unavailable" } }),
    () =>
      encodeHeartbeatAnswer({ request_id, refusal: { code: "unavailable", retry_after_ms: 0 } }),
    () =>
      encodeHeartbeatAnswer({ request_id, refusal: { code: "bad_request", retry_after_ms: 1 } }),
    () =>
      encodeHeartbeatAnswer({
        request_id,
        result: { presence: "stands" },
        refusal: { code: "bad_request" },
      }),
  ]) {
    expect(encode).toThrow(/^(heartbeat (request|answer)|read service record)/);
  }
});
