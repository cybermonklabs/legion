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

interface VectorFile {
  type: string;
  valid: { name: string; value: string; encoded?: string }[];
  read_only?: { name: string; reason: string; value: string }[];
  refused: { name: string; value: string }[];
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

function read<T>(file: string): T {
  return JSON.parse(readFileSync(path.join(import.meta.dir, file), "utf8")) as T;
}

const VECTORS = [
  ...Object.keys(CODECS).map((type) =>
    read<VectorFile>(`../../envoy/listenerwire/testdata/catchup/${type}.json`)
  ),
  ...read<VectorFile[]>("../fixtures/envoy-native/sender-budget.json"),
];

for (const vectors of VECTORS) {
  const codec = CODECS[vectors.type];
  if (codec === undefined) throw new Error(`no codec of ${vectors.type}`);
  describe(vectors.type, () => {
    for (const row of vectors.valid) {
      test(`reads ${row.name}`, () => {
        const want = row.encoded ?? row.value;
        expect(codec.roundTrip(row.value)).toBe(want);
        expect(codec.roundTrip(textBytes(row.value))).toBe(want);
      });
    }
    for (const row of vectors.read_only ?? []) {
      test(`reads alone ${row.name}`, () => {
        const answer = decodeCatchupChargeAnswer(row.value);
        expect(answer).toEqual({
          request_id: "0123456789abcdef0123456789abcdef",
          refusal: { code: "unavailable", retry_after_ms: 2000, reason: row.reason },
        });
        expect(() => encodeCatchupChargeAnswer(answer)).toThrow(/^sender budget/);
      });
    }
    for (const row of vectors.refused) {
      test(`refuses ${row.name}`, () => {
        expect(() => codec.decode(row.value)).toThrow(/^sender budget/);
        expect(() => codec.decode(textBytes(row.value))).toThrow(/^sender budget/);
      });
    }
  });
}

test("each decoder refuses a body that is not UTF-8", () => {
  for (const [text, decode] of [
    ['{"v":1,"b":5,"t":7}\u00ff', decodeCatchupBudgetRecord],
    [
      '{"request_id":"0123456789abcdef0123456789abcdef","source":"agent","later":"\u00ff"}',
      decodeCatchupChargeRequest,
    ],
    [
      '{"request_id":"0123456789abcdef0123456789abcdef","result":{"counted":true},"later":"\u00ff"}',
      decodeCatchupChargeAnswer,
    ],
  ] as const) {
    expect(() => decode(Buffer.from(text, "latin1"))).toThrow("not UTF-8");
  }
});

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
