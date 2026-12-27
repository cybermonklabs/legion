import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeCatchupBudgetRecord,
  decodeCatchupChargeAnswer,
  decodeCatchupChargeRequest,
  encodeCatchupBudgetRecord,
  encodeCatchupChargeAnswer,
  encodeCatchupChargeRequest,
} from "./envoy-native-sender-budget";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

interface VectorTable {
  valid: { name: string; value: string; encoded?: string }[];
  read_only?: { name: string; reason: string; value: string }[];
  refused: { name: string; value: string; splice?: VectorSplice; reason: string }[];
}

type Body = string | Uint8Array;

const CODECS: Record<string, { decode(body: Body): unknown; roundTrip(body: Body): string }> = {
  CatchupBudgetRecord: {
    decode: decodeCatchupBudgetRecord,
    roundTrip: (body) => encodeCatchupBudgetRecord(decodeCatchupBudgetRecord(body)),
  },
  CatchupChargeRequest: {
    decode: decodeCatchupChargeRequest,
    roundTrip: (body) => encodeCatchupChargeRequest(decodeCatchupChargeRequest(body)),
  },
  CatchupChargeAnswer: {
    decode: decodeCatchupChargeAnswer,
    roundTrip: (body) => encodeCatchupChargeAnswer(decodeCatchupChargeAnswer(body)),
  },
};

const vectors = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/sender-budget.json"), "utf8")
) as { types: Record<string, VectorTable> };

test("each refused vector states its reason", () => {
  for (const { refused } of Object.values(vectors.types)) {
    expect(refused.filter((row) => !row.reason)).toEqual([]);
  }
});

for (const [type, codec] of Object.entries(CODECS)) {
  const table = vectors.types[type];
  if (!table?.valid.length || !table.refused.length) throw new Error(`no vectors of ${type}`);
  describe(type, () => {
    for (const row of table.valid) {
      test(`reads ${row.name}`, () => {
        const want = row.encoded ?? row.value;
        expect(codec.roundTrip(row.value)).toBe(want);
        expect(codec.roundTrip(textBytes(row.value))).toBe(want);
      });
    }
    for (const row of table.read_only ?? []) {
      test(`reads alone ${row.name}`, () => {
        const answer = decodeCatchupChargeAnswer(row.value);
        expect(answer).toEqual({
          request_id: "0123456789abcdef0123456789abcdef",
          refusal: { code: "unavailable", retry_after_ms: 2000, reason: row.reason },
        });
        expect(() => encodeCatchupChargeAnswer(answer)).toThrow(/^sender budget/);
      });
    }
    for (const row of table.refused) {
      test(`refuses ${row.name}`, () => {
        const bodies = row.splice
          ? [vectorBody(row.value, row.splice)]
          : [row.value, textBytes(row.value)];
        for (const body of bodies) {
          const refusal = refusalOf(() => codec.decode(body));
          expect(refusal).toStartWith("sender budget ");
          expect(refusal).toContain(row.reason);
        }
      });
    }
  });
}

test("each encoder refuses a value its decoder refuses", () => {
  const request_id = "0123456789abcdef0123456789abcdef";
  for (const encode of [
    () => encodeCatchupBudgetRecord({ b: Number.MAX_SAFE_INTEGER + 1, t: 7 }),
    () => encodeCatchupBudgetRecord({ b: 5, t: -1 }),
    () => encodeCatchupBudgetRecord({ b: 5, t: 7.5 }),
    () => encodeCatchupBudgetRecord({ b: Number.NaN, t: 7 }),
    () => encodeCatchupChargeRequest({ request_id: "", source: "agent" }),
    () => encodeCatchupChargeRequest({ request_id, source: "Agent" }),
    () => encodeCatchupChargeRequest({ request_id, source: "\ud800" }),
    () => encodeCatchupChargeAnswer({ request_id: "x", result: { counted: true } }),
    () => encodeCatchupChargeAnswer({ request_id, refusal: { code: "unavailable" } }),
    () =>
      encodeCatchupChargeAnswer({
        request_id,
        result: { counted: true },
        refusal: { code: "bad_request" },
      }),
    () =>
      encodeCatchupChargeAnswer({
        request_id,
        refusal: { code: "bad_request", retry_after_ms: 1 },
      }),
  ]) {
    expect(encode).toThrow(/^sender budget/);
  }
});
