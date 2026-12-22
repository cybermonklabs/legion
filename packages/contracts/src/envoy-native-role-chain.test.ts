import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import { formatNatsTimeStamp, parseCanonicalTime } from "./envoy-native-frames";
import {
  decodeRoleChainAnswer,
  decodeRoleChainRequest,
  encodeRoleChainAnswer,
  encodeRoleChainRequest,
  ROLE_CHAIN_PAGE_METADATA_MAX_BYTES,
  type RoleChainAnswer,
  type RoleChainRequest,
  RoleChainRequestError,
  type RoleChainRow,
  type RoleChainState,
  roleChainPageTake,
  roleChainRowBytes,
} from "./envoy-native-role-chain";
import { textBytes } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

// fixtures/envoy-native/role-chain.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/role_chain_vectors_test.go), so the two codecs of the chain
// endpoint accept, refuse and write the same bytes. Each describe is named for its Go test.

interface RowValue {
  successor: string;
  predecessor: string;
  effective_end: string;
  state: string;
}
interface AnswerValue {
  outcome: string;
  rows?: RowValue[];
  continuation?: string | null;
  retry_after_ms?: number;
  reason?: string;
}
interface Vectors {
  requests: {
    name: string;
    encoded: string;
    bytes?: number;
    decoded: RoleChainRequest;
    canonical?: string;
  }[];
  request_refusals: {
    name: string;
    encoded: string;
    splice?: VectorSplice;
    bytes?: number;
    refusal: string;
  }[];
  answers: {
    name: string;
    request: RoleChainRequest | null;
    encoded: string;
    bytes?: number;
    decoded: AnswerValue;
    canonical?: string;
  }[];
  decode_only: {
    name: string;
    request: RoleChainRequest | null;
    encoded: string;
    decoded: AnswerValue;
  }[];
  answer_refusals: {
    name: string;
    request: RoleChainRequest | null;
    encoded: string;
    splice?: VectorSplice;
    bytes?: number;
  }[];
  encoder_refusals: {
    name: string;
    request: RoleChainRequest | null;
    answer?: AnswerValue;
  }[];
  page_take: {
    name: string;
    continuation: string;
    sessions: string[];
    state: RoleChainState;
    effective_end: string;
    take: number;
    page_bytes: number;
  }[];
}

/** `{{c*n}}`, the character c written n times, which the file writes for a long string. */
const FILL = /\{\{(.)\*(\d+)\}\}/gu;

const vectors = JSON.parse(
  readFileSync(
    path.join(import.meta.dir, "../fixtures/envoy-native/role-chain.json"),
    "utf8"
  ).replace(FILL, (_, character: string, count: string) => character.repeat(Number(count)))
) as Vectors;

/** A value's row with its end as nanoseconds, read with no stored-time bound so that a value past
 *  that bound reaches the encoder. */
function row(value: RowValue): RoleChainRow {
  const end = parseCanonicalTime(value.effective_end);
  if (end === undefined) throw new Error(`${value.effective_end} is no canonical time`);
  return { ...value, effective_end: end, state: value.state as RoleChainState };
}

function answerOf(value: AnswerValue): RoleChainAnswer {
  return (
    value.rows === undefined ? value : { ...value, rows: value.rows.map(row) }
  ) as RoleChainAnswer;
}

function plainAnswer(answer: RoleChainAnswer): AnswerValue {
  if (answer.outcome !== "page") return answer;
  return {
    ...answer,
    rows: answer.rows.map((r) => ({ ...r, effective_end: formatNatsTimeStamp(r.effective_end) })),
  };
}

/** The reason `decodeRoleChainRequest` refuses `body` with; any other throw fails the test. */
function refusalOf(body: string | Uint8Array): string | undefined {
  try {
    decodeRoleChainRequest(body);
  } catch (error) {
    if (!(error instanceof RoleChainRequestError)) throw error;
    return error.reason;
  }
  return undefined;
}

function expectBytes(vector: { encoded: string; bytes?: number }): void {
  if (vector.bytes !== undefined) expect(utf8Bytes(vector.encoded)).toBe(vector.bytes);
}

test("the shared chain fixture holds its rows", () => {
  expect(vectors.requests.length).toBeGreaterThanOrEqual(10);
  expect(vectors.request_refusals.length).toBeGreaterThanOrEqual(48);
  expect(vectors.answers.length).toBeGreaterThanOrEqual(32);
  expect(vectors.decode_only.length).toBeGreaterThanOrEqual(1);
  expect(vectors.answer_refusals.length).toBeGreaterThanOrEqual(57);
  expect(vectors.encoder_refusals.length).toBeGreaterThanOrEqual(18);
  expect(vectors.page_take.length).toBeGreaterThanOrEqual(15);
});

describe("TestRoleChainRequestVectors", () => {
  for (const vector of vectors.requests) {
    test(`${vector.name} is taken`, () => {
      expectBytes(vector);
      const request = decodeRoleChainRequest(vector.encoded);
      expect(request).toEqual(vector.decoded);
      expect(decodeRoleChainRequest(textBytes(vector.encoded))).toEqual(request);
      expect(encodeRoleChainRequest(request)).toBe(vector.canonical ?? vector.encoded);
    });
  }
  for (const vector of vectors.request_refusals) {
    test(`${vector.name} is refused ${vector.refusal}`, () => {
      expectBytes(vector);
      expect(refusalOf(vectorBody(vector.encoded, vector.splice))).toBe(vector.refusal);
    });
  }
  for (const vector of vectors.encoder_refusals) {
    if (vector.answer !== undefined || vector.request === null) continue;
    const request = vector.request;
    test(`${vector.name} is not written`, () => {
      expect(() => encodeRoleChainRequest(request)).toThrow();
    });
  }
});

describe("TestRoleChainAnswerVectors", () => {
  for (const vector of vectors.answers) {
    test(`${vector.name} is taken`, () => {
      expectBytes(vector);
      const answer = decodeRoleChainAnswer(vector.encoded, vector.request);
      expect(plainAnswer(answer)).toEqual(vector.decoded);
      expect(decodeRoleChainAnswer(textBytes(vector.encoded), vector.request)).toEqual(answer);
      expect(encodeRoleChainAnswer(answer, vector.request)).toBe(
        vector.canonical ?? vector.encoded
      );
    });
  }
  for (const vector of vectors.decode_only) {
    test(`${vector.name} is taken and not written`, () => {
      const answer = decodeRoleChainAnswer(vector.encoded, vector.request);
      expect(plainAnswer(answer)).toEqual(vector.decoded);
      expect(() => encodeRoleChainAnswer(answer, vector.request)).toThrow();
    });
  }
  for (const vector of vectors.answer_refusals) {
    test(`${vector.name} is refused`, () => {
      expectBytes(vector);
      expect(() =>
        decodeRoleChainAnswer(vectorBody(vector.encoded, vector.splice), vector.request)
      ).toThrow();
    });
  }
  for (const vector of vectors.encoder_refusals) {
    const value = vector.answer;
    if (value === undefined) continue;
    test(`${vector.name} is not written`, () => {
      expect(() => encodeRoleChainAnswer(answerOf(value), vector.request)).toThrow();
    });
  }
});

describe("TestRoleChainPageTakeVectors", () => {
  for (const vector of vectors.page_take) {
    test(`${vector.name}: ${vector.take} taken in ${vector.page_bytes} bytes`, () => {
      const rows = vector.sessions.slice(1).map((predecessor, i) =>
        row({
          successor: vector.sessions[i] as string,
          predecessor,
          effective_end: vector.effective_end,
          state: vector.state,
        })
      );
      const rowBytes = rows.map(roleChainRowBytes);
      const take = roleChainPageTake(rowBytes);
      expect(take).toBe(vector.take);
      const taken = rowBytes.slice(0, take);
      expect(
        ROLE_CHAIN_PAGE_METADATA_MAX_BYTES + taken.reduce((sum, bytes) => sum + bytes, 0) + take - 1
      ).toBe(vector.page_bytes);
      const page = encodeRoleChainAnswer(
        { outcome: "page", rows: rows.slice(0, take), continuation: vector.continuation },
        { kind: "chain", session: vector.sessions[0] as string, continuation: null }
      );
      expect(utf8Bytes(page)).toBe(vector.page_bytes);
    });
  }
});
