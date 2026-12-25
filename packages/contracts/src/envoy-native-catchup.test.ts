import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  acceptFrameMailbox,
  buildInheritedReadAnswer,
  decodeInheritedReadAnswer,
  decodeInheritedReadRequest,
  decodePredecessorMail,
  decodeProgressReport,
  decodeRoleCatchupAnswer,
  decodeRoleCatchupRequest,
  encodeInheritedReadAnswer,
  encodeInheritedReadRequest,
  encodePredecessorMail,
  encodeProgressReport,
  encodeRoleCatchupAnswer,
  encodeRoleCatchupRequest,
  type FrameAcceptanceContext,
  type InheritedReadAnswer,
  type InheritedReadRequest,
  inheritedReadPageTake,
  type PredecessorSeq,
  progressReportWithin,
  type RoleCatchupAnswer,
  type RoleCatchupRequest,
} from "./envoy-native-catchup";
import { gapRangeDigest, SEQUENCE_MAX } from "./envoy-native-digest";
import {
  buildRoleCopyHeader,
  buildServiceFrame,
  decodeFrame,
  decodeRestoredThrough,
  encodeHeaderBlock,
  encodeRestoredThrough,
  type FrameRefusal,
  headerBlockBytes,
  JSON_SEQUENCE_MAX,
  type NativeHeaders,
  NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
  PROJECT_KEY_MAX_BYTES,
  ROLE_COPY_HEADER_MAX_BYTES,
  ROLE_SERVICE_FRAME_HEADER_MAX_BYTES,
  ROLE_SERVICE_FRAME_MAX_BYTES,
  SESSION_CONTEXTS_HEADER,
  SESSION_CONTEXTS_MAX_IDS,
  STORED_READ_PAGE_MAX_ITEMS,
  STREAM_ID_MAX_BYTES,
  serviceFrameMaxBytes,
  storedReadPageBudgetBytes,
} from "./envoy-native-frames";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_ROLE_MAILBOX_PREFIX,
  roleCatchupSubject,
  roleMailboxSubject,
} from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import { NATS_MAX_CONTROL_LINE_BYTES, SUBJECT_MAX_BYTES } from "./subject";

function read<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

interface EntryVector {
  session: string;
  last_seq: string;
}
interface RequestVector {
  request: string;
  progress: EntryVector[];
  from: string | null;
}
interface AnswerVector {
  request: string;
  covered: EntryVector[];
  next: string | null;
}
interface RefusalVector {
  name: string;
  encoded: string;
  splice?: VectorSplice;
  reason?: string;
}
interface FrameVector {
  name: string;
  input: {
    stored: {
      subject: string;
      sequence: string;
      stored_at_ns: string;
      headers: NativeHeaders;
    };
    read_stream_id: string;
    request_id: string;
    last_sequence: string;
  };
  headers: NativeHeaders;
  frame: unknown;
}
interface RoleRequestVector {
  request: string;
  project: string;
  role: string;
  position: string;
  max_frames: number;
  max_bytes: number;
}

const inherited = read<{
  progress_reports: { name: string; report: EntryVector[]; encoded: string }[];
  progress_report_refusals: RefusalVector[];
  predecessor_mail: { name: string; held: boolean; encoded: string }[];
  predecessor_mail_refusals: RefusalVector[];
  requests: { name: string; request: RequestVector; encoded: string }[];
  request_refusals: RefusalVector[];
  answers: { name: string; answer: AnswerVector; encoded: string }[];
  answer_refusals: RefusalVector[];
  within: {
    name: string;
    report: EntryVector[];
    answer_before: AnswerVector | null;
    within: boolean;
  }[];
  takes: {
    name: string;
    predecessors: string[];
    source_limit: number;
    taken?: number;
    refused?: boolean;
  }[];
  pages: {
    name: string;
    source_limit: number;
    page_budget_bytes: number;
    chain: EntryVector[];
    reads: {
      request: RequestVector;
      request_encoded: string;
      taken: number;
      answer_encoded: string;
    }[];
  }[];
  frames: FrameVector[];
  acceptance: {
    name: string;
    context: {
      session: string;
      role_mailboxes: string[];
      pending: FrameAcceptanceContext["pending"] | null;
    };
    headers: NativeHeaders;
    refused?: FrameRefusal;
    accepted?: boolean;
  }[];
}>("inherited-read");
const role = read<{
  requests: {
    name: string;
    session: string;
    context: string;
    subject: string;
    request: RoleRequestVector;
    encoded: string;
  }[];
  encoder_refusals: { name: string; answer: unknown }[];
  request_refusals: RefusalVector[];
  frames: FrameVector[];
  answers: { name: string; request?: RoleRequestVector; encoded: string; answer: unknown }[];
  answer_refusals: RefusalVector[];
  page_bounds: {
    requests: { name: string; request: RoleRequestVector; encoded: string }[];
    request_refusals: RefusalVector[];
    answers: { name: string; request: RoleRequestVector; encoded: string; answer: unknown }[];
    answer_refusals: RefusalVector[];
  };
}>("role-catchup");
const restored = read<{
  restored_through: {
    name: string;
    mailbox_stream_id: string;
    tail: string;
    restored_through?: string;
    decoded?: string | null;
    refused?: boolean;
  }[];
}>("frames").restored_through;

function entries(values: EntryVector[]): PredecessorSeq[] {
  return values.map((value) => ({ session: value.session, last_seq: BigInt(value.last_seq) }));
}
function request(value: RequestVector): InheritedReadRequest {
  return { ...value, progress: entries(value.progress) };
}
function answer(value: AnswerVector): InheritedReadAnswer {
  return { ...value, covered: entries(value.covered) };
}
function roleRequest(value: RoleRequestVector): RoleCatchupRequest {
  return { ...value, position: BigInt(value.position) };
}
function asVector(value: unknown): unknown {
  return JSON.parse(
    JSON.stringify(value, (_key, item) => (typeof item === "bigint" ? item.toString() : item))
  );
}

function checkFrame(vector: FrameVector) {
  const input = vector.input;
  const built = buildServiceFrame({
    kind: "catchup",
    stored: {
      subject: input.stored.subject,
      sequence: BigInt(input.stored.sequence),
      storedAtNs: BigInt(input.stored.stored_at_ns),
      headers: input.stored.headers,
    },
    readStreamId: input.read_stream_id,
    requestId: input.request_id,
    lastSequence: BigInt(input.last_sequence),
  });
  expect(built).toEqual({ ok: true, value: vector.headers });
  const decoded = decodeFrame(vector.headers, new Uint8Array(0));
  if (!decoded.ok) throw new Error(JSON.stringify(decoded.refusal));
  expect(asVector(decoded.value)).toEqual(vector.frame);
  return decoded.value;
}

describe("TestInheritedReadVectors", () => {
  test("the shared vectors contain every required form", () => {
    expect(inherited.progress_reports.length).toBeGreaterThanOrEqual(3);
    expect(inherited.requests.length).toBeGreaterThanOrEqual(3);
    expect(inherited.answers.length).toBeGreaterThanOrEqual(4);
    expect(inherited.predecessor_mail.length).toBe(2);
    expect(inherited.pages.length).toBeGreaterThanOrEqual(1);
    expect(inherited.frames.length).toBeGreaterThanOrEqual(2);
  });
  for (const vector of inherited.progress_reports) {
    test(vector.name, () => {
      expect(encodeProgressReport(entries(vector.report))).toBe(vector.encoded);
      expect(asVector(decodeProgressReport(vector.encoded))).toEqual(vector.report);
      expect(asVector(decodeProgressReport(textBytes(vector.encoded)))).toEqual(vector.report);
    });
  }
  for (const vector of inherited.predecessor_mail) {
    test(vector.name, () => {
      expect(encodePredecessorMail(vector.held)).toBe(vector.encoded);
      expect(decodePredecessorMail(vector.encoded)).toBe(vector.held);
      expect(decodePredecessorMail(textBytes(vector.encoded))).toBe(vector.held);
    });
  }
  for (const vector of inherited.requests) {
    test(vector.name, () => {
      expect(encodeInheritedReadRequest(request(vector.request))).toBe(vector.encoded);
      expect(asVector(decodeInheritedReadRequest(vector.encoded))).toEqual(vector.request);
      expect(asVector(decodeInheritedReadRequest(textBytes(vector.encoded)))).toEqual(
        vector.request
      );
    });
  }
  for (const vector of inherited.answers) {
    test(vector.name, () => {
      expect(encodeInheritedReadAnswer(answer(vector.answer))).toBe(vector.encoded);
      expect(asVector(decodeInheritedReadAnswer(vector.encoded))).toEqual(vector.answer);
      expect(asVector(decodeInheritedReadAnswer(textBytes(vector.encoded)))).toEqual(vector.answer);
    });
  }
  const refusalNames = new Set<string>();
  for (const [kind, vectors, decode] of [
    ["progress report", inherited.progress_report_refusals, decodeProgressReport],
    ["predecessor mail", inherited.predecessor_mail_refusals, decodePredecessorMail],
    ["request", inherited.request_refusals, decodeInheritedReadRequest],
    ["answer", inherited.answer_refusals, decodeInheritedReadAnswer],
  ] as const) {
    for (const vector of vectors) {
      const name = refusalNames.has(vector.name) ? `${vector.name} (${kind})` : vector.name;
      refusalNames.add(vector.name);
      test(`refuses ${name}`, () => {
        const body = vectorBody(vector.encoded, vector.splice);
        expect(refusalOf(() => decode(body))).toEndWith(vector.reason ?? "");
      });
    }
  }
  for (const vector of inherited.within) {
    test(vector.name, () => {
      expect(
        progressReportWithin(
          entries(vector.report),
          vector.answer_before === null ? null : answer(vector.answer_before)
        )
      ).toBe(vector.within);
    });
  }
  for (const vector of inherited.takes) {
    test(vector.name, () => {
      const input = vector.predecessors.map((session) => ({ session, last_seq: 1n }));
      if (vector.refused) {
        expect(() => inheritedReadPageTake(input, vector.source_limit)).toThrow();
      } else {
        if (vector.taken === undefined) throw new Error("a take vector has no expected count");
        expect(inheritedReadPageTake(input, vector.source_limit)).toBe(vector.taken);
      }
    });
  }
  for (const vector of inherited.pages) {
    test(vector.name, () => {
      const budget = storedReadPageBudgetBytes(vector.source_limit);
      expect(budget).toBe(vector.page_budget_bytes);
      expect(vector.reads.length).toBe(2);
      let rest = entries(vector.chain);
      let before: InheritedReadAnswer | null = null;
      for (const read of vector.reads) {
        const req = request(read.request);
        expect(encodeInheritedReadRequest(req)).toBe(read.request_encoded);
        expect(asVector(decodeInheritedReadRequest(read.request_encoded))).toEqual(read.request);
        expect(req.from).toBe(before?.next ?? null);
        expect(progressReportWithin(req.progress, before)).toBe(true);
        const built = buildInheritedReadAnswer(req.request, rest, vector.source_limit);
        expect(built.covered).toEqual(rest.slice(0, read.taken));
        expect(built.next).toBe(rest[read.taken]?.session ?? null);
        expect(encodeInheritedReadAnswer(built)).toBe(read.answer_encoded);
        expect(decodeInheritedReadAnswer(read.answer_encoded)).toEqual(built);
        expect(Buffer.byteLength(read.answer_encoded)).toBeLessThanOrEqual(budget);
        if (built.next !== null) {
          expect(Buffer.byteLength(read.answer_encoded)).toBe(budget);
          const tooMany = {
            request: req.request,
            covered: rest.slice(0, read.taken + 1),
            next: rest[read.taken + 1]?.session ?? null,
          };
          expect(Buffer.byteLength(encodeInheritedReadAnswer(tooMany))).toBeGreaterThan(budget);
          expect(built.covered.some((entry) => entry.session === built.next)).toBe(false);
        }
        rest = rest.slice(read.taken);
        before = built;
      }
      expect(rest).toEqual([]);
      expect(before?.next).toBeNull();
    });
  }
  for (const vector of inherited.frames) {
    test(vector.name, () => {
      const frame = checkFrame(vector);
      const owner = vector.input.stored.subject.split(".");
      expect(frame.mailbox_session).toBe(owner[4]);
      expect(frame.mailbox_context).toBe(owner[5]);
    });
  }
  test("a chain whose whole answer is one byte past the budget leaves its last entry to the next page", () => {
    const sourceLimit = 87197;
    const requestId = "0f1e2d3c4b5a69788796a5b4c3d2e1f0";
    const budget = storedReadPageBudgetBytes(sourceLimit);
    const size = (covered: PredecessorSeq[]) =>
      Buffer.byteLength(encodeInheritedReadAnswer({ request: requestId, covered, next: null }));
    const entry = (i: number, length: number): PredecessorSeq => {
      const prefix = `ses_${i}_`;
      return { session: prefix + "x".repeat(length - prefix.length), last_seq: 1n };
    };
    const chain: PredecessorSeq[] = [];
    while (size([...chain, entry(chain.length, ENVOY_NATIVE_SESSION_ID_MAX_BYTES)]) <= budget + 1) {
      chain.push(entry(chain.length, ENVOY_NATIVE_SESSION_ID_MAX_BYTES));
    }
    const last = entry(chain.length, 16 + budget + 1 - size([...chain, entry(chain.length, 16)]));
    chain.push(last);
    expect(size(chain)).toBe(budget + 1);
    const built = buildInheritedReadAnswer(requestId, chain, sourceLimit);
    expect(Buffer.byteLength(encodeInheritedReadAnswer(built))).toBeLessThanOrEqual(budget);
    expect(built.covered).toEqual(chain.slice(0, -1));
    expect(built.next).toBe(last.session);
  });
  test("a page whose covered entries fit the budget only without its next leaves its last covered entry to the next page", () => {
    const sourceLimit = 87197;
    const requestId = "0f1e2d3c4b5a69788796a5b4c3d2e1f0";
    const budget = storedReadPageBudgetBytes(sourceLimit);
    const size = (covered: PredecessorSeq[], next: string | null) =>
      Buffer.byteLength(encodeInheritedReadAnswer({ request: requestId, covered, next }));
    const entry = (i: number, length: number): PredecessorSeq => {
      const prefix = `ses_${i}_`;
      return { session: prefix + "x".repeat(length - prefix.length), last_seq: 1n };
    };
    const covered: PredecessorSeq[] = [];
    while (
      size([...covered, entry(covered.length, ENVOY_NATIVE_SESSION_ID_MAX_BYTES)], null) <= budget
    ) {
      covered.push(entry(covered.length, ENVOY_NATIVE_SESSION_ID_MAX_BYTES));
    }
    const last = entry(
      covered.length,
      16 + budget - size([...covered, entry(covered.length, 16)], null)
    );
    covered.push(last);
    const next = entry(covered.length, ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
    expect(size(covered, null)).toBe(budget);
    expect(size(covered, next.session)).toBeGreaterThan(budget);
    const built = buildInheritedReadAnswer(requestId, [...covered, next], sourceLimit);
    expect(Buffer.byteLength(encodeInheritedReadAnswer(built))).toBeLessThanOrEqual(budget);
    expect(built.covered).toEqual(covered.slice(0, -1));
    expect(built.next).toBe(last.session);
  });
});

describe("TestInheritedReadFrameAcceptanceVectors", () => {
  test("each accepted or refused mailbox matches its committed outcome", () => {
    expect(inherited.acceptance.length).toBeGreaterThanOrEqual(13);
    for (const vector of inherited.acceptance) {
      const decoded = decodeFrame(vector.headers, new Uint8Array(0));
      if (vector.refused !== undefined) {
        expect(decoded, vector.name).toEqual({ ok: false, refusal: vector.refused });
        continue;
      }
      if (!decoded.ok) throw new Error(`${vector.name}: ${JSON.stringify(decoded.refusal)}`);
      if (vector.accepted === undefined) throw new Error("an acceptance vector has no verdict");
      const context: FrameAcceptanceContext = {
        session: vector.context.session,
        roleMailboxes: vector.context.role_mailboxes,
        ...(vector.context.pending === null ? {} : { pending: vector.context.pending }),
      };
      expect(acceptFrameMailbox(decoded.value, context), vector.name).toBe(vector.accepted);
      if (
        vector.accepted &&
        decoded.value.mailbox_session !== undefined &&
        decoded.value.mailbox_session !== context.session
      ) {
        expect(acceptFrameMailbox({ ...decoded.value, kind: "role" }, context)).toBe(false);
      }
    }
    const accepted = inherited.acceptance[0];
    const uncovered = inherited.acceptance[1];
    if (accepted === undefined || uncovered === undefined) throw new Error("no coverage pair");
    expect(accepted.accepted).toBe(true);
    expect(uncovered.accepted).toBe(false);
    const withoutSubject = (headers: NativeHeaders) =>
      headers.filter(([name]) => name !== "Nats-Subject");
    expect(withoutSubject(uncovered.headers)).toEqual(withoutSubject(accepted.headers));
  });
});

describe("TestRoleCatchupVectors", () => {
  for (const vector of role.requests) {
    test(vector.name, () => {
      expect(roleCatchupSubject(vector.session, vector.context)).toBe(vector.subject);
      expect(encodeRoleCatchupRequest(roleRequest(vector.request))).toBe(vector.encoded);
      expect(asVector(decodeRoleCatchupRequest(vector.encoded))).toEqual(vector.request);
      expect(asVector(decodeRoleCatchupRequest(textBytes(vector.encoded)))).toEqual(vector.request);
    });
  }
  test("the frames of the request keep one catch-up chain and the answer counts them all", () => {
    const first = role.requests[0];
    if (first === undefined) throw new Error("no role request");
    let previous = BigInt(first.request.position);
    expect(role.frames.length).toBeGreaterThanOrEqual(3);
    for (const vector of role.frames) {
      const frame = checkFrame(vector);
      expect(frame.kind).toBe("catchup");
      expect(frame.catchup_request_id).toBe(first.request.request);
      expect(frame.last_sequence).toBe(previous);
      previous = frame.sequence;
    }
    const last = role.answers[0];
    if (last === undefined) throw new Error("no role answer");
    const decoded = decodeRoleCatchupAnswer(last.encoded, roleRequest(first.request));
    if (decoded.outcome === "unavailable") throw new Error("no role page");
    expect({ frames: decoded.frames, last_seq: decoded.last_seq }).toEqual({
      frames: role.frames.length,
      last_seq: previous,
    });
  });
  for (const vector of role.answers) {
    test(vector.name, () => {
      const first = role.requests[0];
      if (first === undefined) throw new Error("no role request");
      const req = roleRequest(vector.request ?? first.request);
      const decoded = decodeRoleCatchupAnswer(vector.encoded, req);
      expect(asVector(decoded)).toEqual(vector.answer);
      expect(asVector(decodeRoleCatchupAnswer(textBytes(vector.encoded), req))).toEqual(
        vector.answer
      );
      expect(encodeRoleCatchupAnswer(decoded, req)).toBe(vector.encoded);
      if (decoded.outcome === "unavailable") return;
      for (const gap of decoded.gaps) {
        expect(gap).not.toHaveProperty("copy");
        expect(gap).not.toHaveProperty("publication_digest");
        expect(gap).not.toHaveProperty("handled_message");
        if (gap.form === "range") {
          expect(gap.digest).toBe(
            gapRangeDigest(
              roleMailboxSubject(req.project, req.role),
              decoded.mailbox_stream_id,
              gap.from as bigint,
              gap.through as bigint
            )
          );
          expect(gap).not.toHaveProperty("covered_seq");
        }
      }
    });
  }
  for (const vector of role.request_refusals) {
    test(`refuses ${vector.name}`, () => {
      const body = vectorBody(vector.encoded, vector.splice);
      expect(refusalOf(() => decodeRoleCatchupRequest(body))).toEndWith(vector.reason ?? "");
    });
  }
  for (const vector of role.answer_refusals) {
    test(`refuses ${vector.name}`, () => {
      const first = role.requests[0];
      if (first === undefined) throw new Error("no role request");
      const body = vectorBody(vector.encoded, vector.splice);
      expect(refusalOf(() => decodeRoleCatchupAnswer(body, roleRequest(first.request)))).toEndWith(
        vector.reason ?? ""
      );
    });
  }
  for (const vector of role.encoder_refusals) {
    test(`refuses encoding ${vector.name}`, () => {
      const first = role.requests[0];
      if (first === undefined) throw new Error("no role request");
      const value = vector.answer as Record<string, unknown>;
      const answer = {
        ...value,
        ...("last_seq" in value ? { last_seq: BigInt(value.last_seq as string) } : {}),
      } as unknown as RoleCatchupAnswer;
      expect(() => encodeRoleCatchupAnswer(answer, roleRequest(first.request))).toThrow();
    });
  }
});

describe("TestRoleCatchupPageBoundVectors", () => {
  const bounds = role.page_bounds;
  test("the requests hold each end of both bounds' ranges", () => {
    expect({
      frames: bounds.requests.map((vector) => vector.request.max_frames).sort((a, b) => a - b),
      bytes: bounds.requests.map((vector) => vector.request.max_bytes).sort((a, b) => a - b),
      refusals: bounds.request_refusals.length,
      answers: bounds.answers.length,
      answerRefusals: bounds.answer_refusals.length,
    }).toEqual({
      frames: [1, STORED_READ_PAGE_MAX_ITEMS],
      bytes: [ROLE_SERVICE_FRAME_MAX_BYTES, JSON_SEQUENCE_MAX],
      refusals: 6,
      answers: 1,
      answerRefusals: 7,
    });
  });
  for (const vector of bounds.requests) {
    test(vector.name, () => {
      expect(encodeRoleCatchupRequest(roleRequest(vector.request))).toBe(vector.encoded);
      expect(asVector(decodeRoleCatchupRequest(vector.encoded))).toEqual(vector.request);
      expect(asVector(decodeRoleCatchupRequest(textBytes(vector.encoded)))).toEqual(vector.request);
    });
  }
  for (const vector of bounds.request_refusals) {
    test(`refuses ${vector.name}`, () => {
      const body = vectorBody(vector.encoded, vector.splice);
      expect(refusalOf(() => decodeRoleCatchupRequest(body))).toEndWith(vector.reason ?? "");
      const fields = JSON.parse(vector.encoded);
      if ("max_frames" in fields && "max_bytes" in fields) {
        expect(() =>
          encodeRoleCatchupRequest({ ...fields, position: BigInt(fields.position) })
        ).toThrow();
      }
    });
  }
  for (const vector of bounds.answers) {
    test(vector.name, () => {
      const req = roleRequest(vector.request);
      const decoded = decodeRoleCatchupAnswer(vector.encoded, req);
      expect(asVector(decoded)).toEqual(vector.answer);
      expect(encodeRoleCatchupAnswer(decoded, req)).toBe(vector.encoded);
      if (decoded.outcome === "unavailable") throw new Error("no bounded role page");
      const page = role.frames.slice(0, req.max_frames);
      const tail = role.frames[role.frames.length - 1];
      if (tail === undefined) throw new Error("no role frame");
      expect({
        framesOfTheRequest: page.every((frame) => frame.input.request_id === req.request),
        framesCounted: decoded.frames,
        lastFrame: page[page.length - 1]?.input.stored.sequence,
        belowTheTail: decoded.last_seq < BigInt(tail.input.stored.sequence),
        gapsAboveIt: decoded.gaps
          .map((gap) => gap.through ?? gap.covered_seq)
          .filter((seq) => seq === undefined || seq > decoded.last_seq),
      }).toEqual({
        framesOfTheRequest: true,
        framesCounted: page.length,
        lastFrame: decoded.last_seq.toString(),
        belowTheTail: true,
        gapsAboveIt: [],
      });
    });
  }
  for (const vector of bounds.answer_refusals) {
    test(`refuses ${vector.name}`, () => {
      const answered = bounds.answers[0];
      if (answered === undefined) throw new Error("no answer to a bounded request");
      const req = roleRequest(answered.request);
      const body = vectorBody(vector.encoded, vector.splice);
      expect(refusalOf(() => decodeRoleCatchupAnswer(body, req))).toEndWith(vector.reason ?? "");
      const fields = JSON.parse(vector.encoded);
      if (typeof fields.frames === "number") {
        expect(() =>
          encodeRoleCatchupAnswer({ ...fields, last_seq: BigInt(fields.last_seq) }, req)
        ).toThrow();
      }
    });
  }
});

describe("TestTheLargestRoleServiceFrame", () => {
  test("the exported largest role service frame is the largest role frame with its wire overhead", () => {
    const mailboxSubject = roleMailboxSubject(
      "INFRA",
      "r".repeat(SUBJECT_MAX_BYTES - `${ENVOY_ROLE_MAILBOX_PREFIX}INFRA.`.length)
    );
    const origin = "notifications.agent.INFRA.";
    const stored = buildRoleCopyHeader({
      originSubject: origin + "a".repeat(SUBJECT_MAX_BYTES - origin.length),
      sender: "ses_b",
      publicationId: { kind: "msg_id", text: "pub-78" },
      originProject: `A${"B".repeat(PROJECT_KEY_MAX_BYTES - 1)}`,
      mailboxSubject,
      mailboxStreamId: "s".repeat(STREAM_ID_MAX_BYTES),
      predecessor: SEQUENCE_MAX - 1n,
    });
    const frame = buildServiceFrame({
      kind: "role",
      stored: {
        subject: mailboxSubject,
        sequence: SEQUENCE_MAX,
        storedAtNs: 2n ** 63n - 1n,
        headers: stored,
      },
      readStreamId: "s".repeat(STREAM_ID_MAX_BYTES),
      holder: "h".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
      holderGeneration: SEQUENCE_MAX,
      holderEpoch: SEQUENCE_MAX,
    });
    if (!frame.ok) throw new Error(`refused: ${JSON.stringify(frame.refusal)}`);
    const body = new Uint8Array(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES);
    const frameBytes = utf8Bytes(encodeHeaderBlock(frame.value)) + body.byteLength;
    const wireOverhead = NATS_MAX_CONTROL_LINE_BYTES + "\r\n".length;
    expect({
      copyHeaderBytes: headerBlockBytes(stored),
      frameHeaderBytes: headerBlockBytes(frame.value),
      carriesContexts: frame.value.some(([name]) => name === SESSION_CONTEXTS_HEADER),
      withinTheLargestCap:
        frameBytes <=
        serviceFrameMaxBytes(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES, SESSION_CONTEXTS_MAX_IDS),
      withItsWireOverhead: frameBytes + wireOverhead,
    }).toEqual({
      copyHeaderBytes: ROLE_COPY_HEADER_MAX_BYTES,
      frameHeaderBytes: ROLE_SERVICE_FRAME_HEADER_MAX_BYTES,
      carriesContexts: false,
      withinTheLargestCap: true,
      withItsWireOverhead: ROLE_SERVICE_FRAME_MAX_BYTES,
    });
  });
});

describe("TestCatchupAnswerRestoredThroughVectors", () => {
  test("the shared vectors include a restore boundary, its absence and a value above the tail", () => {
    expect(restored.length).toBeGreaterThanOrEqual(11);
  });
  for (const vector of restored) {
    test(vector.name, () => {
      const tail = BigInt(vector.tail);
      const decoded = decodeRestoredThrough(
        vector.mailbox_stream_id,
        tail,
        vector.restored_through
      );
      if (vector.refused) {
        expect(decoded).toBeUndefined();
        if (vector.restored_through !== undefined && /^[0-9]+$/.test(vector.restored_through)) {
          expect(() =>
            encodeRestoredThrough(
              vector.mailbox_stream_id,
              tail,
              BigInt(vector.restored_through as string)
            )
          ).toThrow();
        }
      } else if (vector.decoded === null) {
        expect(decoded).toBeNull();
        expect(vector.restored_through).toBeUndefined();
      } else {
        expect(decoded).toBe(BigInt(vector.decoded as string));
        expect(encodeRestoredThrough(vector.mailbox_stream_id, tail, decoded as bigint)).toBe(
          vector.restored_through as string
        );
      }
    });
  }
});
