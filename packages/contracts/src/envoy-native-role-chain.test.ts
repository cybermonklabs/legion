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
  ROLE_CHAIN_ANSWER_MAX_BYTES,
  ROLE_CHAIN_PAGE_METADATA_MAX_BYTES,
  ROLE_CHAIN_REQUEST_MAX_BYTES,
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
  stream_id?: string;
  sequence?: number;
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

const FILL = /\{\{(.)\*(\d+)\}\}/gu;

const vectors = JSON.parse(
  readFileSync(
    path.join(import.meta.dir, "../fixtures/envoy-native/role-chain.json"),
    "utf8"
  ).replace(FILL, (_, character: string, count: string) => character.repeat(Number(count)))
) as Vectors;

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

function expectWritableRequest(request: RoleChainRequest | null): void {
  if (request !== null) expect(() => encodeRoleChainRequest(request)).not.toThrow();
}

test("the shared chain fixture holds its rows", () => {
  expect(vectors.requests.length).toBeGreaterThanOrEqual(17);
  expect(vectors.request_refusals.length).toBeGreaterThanOrEqual(67);
  expect(vectors.answers.length).toBeGreaterThanOrEqual(41);
  expect(vectors.decode_only.length).toBeGreaterThanOrEqual(1);
  expect(vectors.answer_refusals.length).toBeGreaterThanOrEqual(78);
  expect(vectors.encoder_refusals.length).toBeGreaterThanOrEqual(27);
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
      const body = vectorBody(vector.encoded, vector.splice);
      expect(refusalOf(body)).toBe(vector.refusal);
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
      expectWritableRequest(vector.request);
      const body = vectorBody(vector.encoded, vector.splice);
      expect(() => decodeRoleChainAnswer(body, vector.request)).toThrow();
    });
  }
  for (const vector of vectors.encoder_refusals) {
    const value = vector.answer;
    if (value === undefined) continue;
    test(`${vector.name} is not written`, () => {
      expectWritableRequest(vector.request);
      const answer = answerOf(value);
      expect(() => encodeRoleChainAnswer(answer, vector.request)).toThrow();
    });
  }
});

describe("an answer codec takes no request the request encoder refuses", () => {
  const restart = '{"protocol":1,"outcome":"restart"}';
  const unavailable = '{"protocol":1,"outcome":"unavailable","retry_after_ms":1000}';
  const restartAnswer: RoleChainAnswer = { outcome: "restart" };
  const requests: [string, RoleChainRequest][] = [
    [
      "an empty session beside a continuation",
      { kind: "chain", session: "", continuation: "Q2hhaW4tcGFnZS0y" },
    ],
    ["an empty session and no continuation", { kind: "chain", session: "", continuation: null }],
    ["an empty-string continuation", { kind: "chain", session: "ses_d", continuation: "" }],
    [
      "a session id with a dot",
      { kind: "chain", session: "ses.d", continuation: "Q2hhaW4tcGFnZS0y" },
    ],
    [
      "a kind this version does not know",
      {
        kind: "sweep_watermark_v2",
        session: "ses_d",
        continuation: "Q2hhaW4tcGFnZS0y",
      } as unknown as RoleChainRequest,
    ],
    [
      "a continuation outside the base64url alphabet",
      { kind: "chain", session: "ses_d", continuation: "Q2hh+W4" },
    ],
    [
      "a sweep_watermark request with an empty role",
      {
        kind: "sweep_watermark",
        role: "",
        subject: "notifications.envoy.mailbox.role.INFRA.legion-infra-architect",
      },
    ],
    [
      "a sweep_watermark request for another role's mailbox",
      {
        kind: "sweep_watermark",
        role: "legion-infra-architect",
        subject: "notifications.envoy.mailbox.role.INFRA.legion-infra-reviewer",
      },
    ],
  ];
  for (const [name, request] of requests) {
    test(`${name} is refused before the answer is read`, () => {
      expect(() => encodeRoleChainRequest(request)).toThrow();
      expect(() => decodeRoleChainAnswer(restart, request)).toThrow();
      expect(() => decodeRoleChainAnswer(unavailable, request)).toThrow();
      expect(() => encodeRoleChainAnswer(restartAnswer, request)).toThrow();
      expect(() =>
        encodeRoleChainAnswer({ outcome: "unavailable", retry_after_ms: 1000 }, request)
      ).toThrow();
    });
  }
});

function takeRows(vector: Vectors["page_take"][number]): RoleChainRow[] {
  return vector.sessions.slice(1).map((predecessor, i) =>
    row({
      successor: vector.sessions[i] as string,
      predecessor,
      effective_end: vector.effective_end,
      state: vector.state,
    })
  );
}

describe("TestRoleChainPageTakeVectors", () => {
  for (const vector of vectors.page_take) {
    test(`${vector.name}: ${vector.take} taken in ${vector.page_bytes} bytes`, () => {
      const rows = takeRows(vector);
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

const GO_JSON_MAX_DEPTH = 10000;

function protocolOfItsForm(encoded: string): bigint | undefined {
  const tokens = [...encoded.matchAll(/"protocol":(-?[0-9][0-9.eE+-]*)/gu)].map(
    (match) => match[1]
  );
  const token = tokens.length === 1 ? (tokens[0] ?? "") : "";
  if (!/^(0|[1-9][0-9]*)$/u.test(token)) return undefined;
  return BigInt(token) <= BigInt(Number.MAX_SAFE_INTEGER) ? BigInt(token) : undefined;
}

function isJsonArray(text: string): boolean {
  try {
    return Array.isArray(JSON.parse(text));
  } catch {
    return false;
  }
}

function nesting(text: string): { depth: number; trailing: boolean } {
  let depth = 0;
  let deepest = 0;
  let closedAt = -1;
  let inString = false;
  for (let at = 0; at < text.length; at++) {
    const character = text[at];
    if (inString) {
      if (character === "\\") at++;
      else if (character === '"') inString = false;
    } else if (character === '"') {
      inString = true;
    } else if (character === "{" || character === "[") {
      depth += 1;
      deepest = Math.max(deepest, depth);
    } else if (character === "}" || character === "]") {
      depth -= 1;
      if (depth === 0 && closedAt < 0) closedAt = at;
    }
  }
  return { depth: deepest, trailing: closedAt >= 0 && text.slice(closedAt + 1).trim() !== "" };
}

function holdsLoneSurrogate(text: string): boolean {
  const unit = (at: number) =>
    /^\\u[0-9a-fA-F]{4}/u.test(text.slice(at, at + 6))
      ? Number.parseInt(text.slice(at + 2, at + 6), 16)
      : -1;
  for (let at = 0; at < text.length; at++) {
    if (text[at] !== "\\") continue;
    const first = unit(at);
    if (first >= 0xd800 && first <= 0xdbff) {
      const second = unit(at + 6);
      if (second < 0xdc00 || second > 0xdfff) return true;
      at += 11;
    } else if (first >= 0xdc00 && first <= 0xdfff) {
      return true;
    } else {
      at += first < 0 ? 1 : 5;
    }
  }
  return false;
}

function isUtf8(body: string | Uint8Array): boolean {
  try {
    new TextDecoder("utf-8", { fatal: true }).decode(
      typeof body === "string" ? textBytes(body) : body
    );
    return true;
  } catch {
    return false;
  }
}

describe("TestRoleChainVectorClasses", () => {
  test("a body fault refuses a request malformed whose protocol is of its form and not 1, for each fault", () => {
    const faults: Record<string, (vector: Vectors["request_refusals"][number]) => boolean> = {
      "bytes after the object": (vector) => nesting(vector.encoded).trailing,
      "bytes that are not UTF-8": (vector) => !isUtf8(vectorBody(vector.encoded, vector.splice)),
      "a lone surrogate": (vector) => holdsLoneSurrogate(vector.encoded),
      "a JSON list": (vector) => isJsonArray(vector.encoded),
      "a body opening 10,001 levels": (vector) => nesting(vector.encoded).depth > GO_JSON_MAX_DEPTH,
      "a body past the request bound": (vector) =>
        utf8Bytes(vector.encoded) > ROLE_CHAIN_REQUEST_MAX_BYTES,
    };
    const ofTheClass = vectors.request_refusals.filter((vector) => {
      const protocol = protocolOfItsForm(vector.encoded);
      return vector.refusal === "malformed" && protocol !== undefined && protocol !== 1n;
    });
    expect(
      Object.entries(faults).flatMap(([fault, holds]) => (ofTheClass.some(holds) ? [] : [fault]))
    ).toEqual([]);
  });

  test("the take cases at the page byte bound give ends of each length from 0 to 9 fraction digits", () => {
    const lengths = new Set(
      vectors.page_take
        .filter((vector) => vector.page_bytes === ROLE_CHAIN_ANSWER_MAX_BYTES)
        .map((vector) => /\.([0-9]+)Z$/u.exec(vector.effective_end)?.[1]?.length ?? 0)
    );
    expect([...lengths].sort((a, b) => a - b)).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8, 9]);
  });

  test("a take case stops at the first row that does not fit while a later row fits what is left", () => {
    const lateFits = vectors.page_take.filter((vector) => {
      const rowBytes = takeRows(vector).map(roleChainRowBytes);
      const take = roleChainPageTake(rowBytes);
      const used =
        ROLE_CHAIN_PAGE_METADATA_MAX_BYTES +
        rowBytes.slice(0, take).reduce((sum, bytes) => sum + bytes, 0) +
        take -
        1;
      return rowBytes
        .slice(take + 1)
        .some((bytes) => used + 1 + bytes <= ROLE_CHAIN_ANSWER_MAX_BYTES);
    });
    expect(lateFits.map((vector) => vector.name)).not.toEqual([]);
  });
});
