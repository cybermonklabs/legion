import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { CATCHUP_SENDING_LIFE_MS } from "./dispatch-api-constants";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
  CATCHUP_AUTHORITY_PART_MAX_BYTES,
  CATCHUP_AUTHORITY_PROJECTS_MAX,
  CATCHUP_AUTHORITY_REPOSITORIES_MAX,
  CATCHUP_AUTHORITY_VALIDATION_HEADER,
  CATCHUP_BUDGET_ENTRIES_MAX,
  CATCHUP_BUDGET_ENTRY_MAX_BYTES,
  CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES,
  CATCHUP_BUDGET_RECORD_MAX_BYTES,
  CATCHUP_CLOSING_RECORD_MAX_BYTES,
  CATCHUP_CONTEXT_CREATION_MAX_BYTES,
  CATCHUP_CONTEXT_HEAD_MAX_BYTES,
  CATCHUP_CONTEXT_SYNC_MAX_BYTES,
  CATCHUP_DEAD_LETTER_NOTICE_ENVELOPE_MAX_BYTES,
  CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES,
  CATCHUP_DEAD_LETTER_NOTICE_SOURCE,
  CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES,
  CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES,
  CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX,
  CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG,
  CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX,
  CATCHUP_FOLLOWER_INDEX_MAX_BYTES,
  CATCHUP_LIMITS,
  CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES,
  CATCHUP_PATTERN_INDEX_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX,
  CATCHUP_REFUSAL_CODES,
  CATCHUP_REFUSAL_REASONS,
  CATCHUP_REQUEST_MAX_BYTES,
  CATCHUP_RESPONSE_THRESHOLD_SETTING,
  CATCHUP_SENDER_BURST_MAX,
  CATCHUP_SERVED_MARKER_MAX_BYTES,
  CATCHUP_SESSION_EXPORTS,
  CATCHUP_SLOT_ENTRY_MAX_BYTES,
  CATCHUP_SLOT_LATCH_MAX_BYTES,
  CATCHUP_SLOT_RECORD_MAX_BYTES,
  CATCHUP_SLOTS_MAX,
  CATCHUP_TAIL_CHALLENGE_MAX_BYTES,
  CATCHUP_TAIL_REGISTRATION_MAX_BYTES,
  CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES,
  CATCHUP_TEXTS_DIGESTS_MAX,
  CATCHUP_VERBS,
  catchupBudgetKeyDigest,
  catchupDeadLetterDedupeKey,
  catchupDispatchFollowsSubject,
  catchupDispatchReplyPrefix,
  catchupDispatchUnfollowChangeId,
  catchupDispatchUnfollowSubject,
  catchupFollowerIndexKey,
  catchupGenerationKey,
  catchupPatternIndexKey,
  catchupReplaySubject,
  catchupServedDirectGetSubject,
  isCatchupDispatchSessionId,
  parseCatchupGenerationKey,
  parseCatchupIndexKey,
} from "./envoy-catchup";
import {
  type CatchupAuthority,
  type CatchupAuthorityIndex,
  type CatchupBudgetEntry,
  type CatchupBudgetRecord,
  type CatchupChainedTypeName,
  type CatchupContextHead,
  type CatchupDispatchFollowsAnswer,
  type CatchupDispatchUnfollowRequest,
  type CatchupPassRecord,
  type CatchupRefusal,
  type CatchupRepositoryAuthorityRecord,
  type CatchupSlot,
  type CatchupSlotRecord,
  CatchupUnknownFormError,
  decodeCatchup,
  decodeCatchupAuthorityParts,
  decodeCatchupChained,
  decodeCatchupFollowerIndex,
  decodeCatchupPatternIndex,
  decodeCatchupTextsAnswer,
  decodeCatchupTopicText,
  encodeCatchup,
  encodeCatchupAuthorityParts,
  encodeCatchupFollowerIndex,
  encodeCatchupPatternIndex,
  encodeCatchupTopicText,
} from "./envoy-catchup-codec";
import {
  CATCHUP_SHAPES,
  CATCHUP_VERB_TYPES,
  CATCHUP_WIRE_TYPES,
  type CatchupFieldType,
  type CatchupShape,
  type CatchupWireTypeName,
} from "./envoy-catchup-shapes";
import { contextId } from "./envoy-native-context";
import {
  ENVOY_CONTEXT_BINDING_MAX_BYTES,
  ENVOY_CONTEXT_CHALLENGE_MAX_BYTES,
  ENVOY_CONTEXT_MANIFEST_MAX_BYTES,
  ENVOY_CONTEXT_MANIFEST_MAX_TOPICS,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
  type EnvoyContextBinding,
  type EnvoyContextCommitAnswer,
  encodeEnvoyContextBinding,
  encodeEnvoyContextChallenge,
  encodeEnvoyContextManifest,
  encodeEnvoyContextPartRequest,
  envoyContextCkey,
  envoyTopicDigest,
} from "./envoy-native-context-records";
import { SEQUENCE_MAX } from "./envoy-native-digest";
import {
  formatSequence,
  headerBlockBytes,
  JSON_SEQUENCE_MAX,
  NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
  STREAM_ID_MAX_BYTES,
} from "./envoy-native-frames";
import {
  daemonReadSubject,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  sessionMailboxSubject,
  sessionServiceSubject,
} from "./envoy-native-subjects";
import { isRandomId, textBytes, wireText } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import { sha256Hex } from "./sha256";
import { SUBJECT_MAX_BYTES } from "./subject";

// The committed vectors of every catch-up wire type, packages/envoy/listenerwire/testdata/catchup/,
// which the Go codec runs too (listenerwire/catchup_live_test.go). A valid value decodes, encodes
// to the exact text both encoders write for it (`encoded` when the value is not that text itself)
// and decodes again to the same value; a refused one is refused.

interface VectorRow {
  name: string;
  value: string;
  encoded?: string;
}

interface Vectors<Row = VectorRow> {
  type: string;
  valid: Row[];
  refused: Row[];
  builders?: { fn: string; args: string[]; want: string | null }[];
}

function vectors<Row = VectorRow>(type: string): Vectors<Row> {
  return JSON.parse(
    readFileSync(
      path.join(import.meta.dir, `../../envoy/listenerwire/testdata/catchup/${type}.json`),
      "utf8"
    )
  ) as Vectors<Row>;
}

const BUILDERS: Record<string, (args: string[]) => string> = {
  CatchupReplaySubject: ([identity = ""]) => catchupReplaySubject(identity),
  CatchupServedDirectGetSubject: () => catchupServedDirectGetSubject(),
  CatchupGenerationKey: ([generation = ""]) => catchupGenerationKey(generation),
  ParseCatchupGenerationKey: ([key = ""]) => {
    const generation = parseCatchupGenerationKey(key);
    if (generation === undefined) throw new Error("not a generation key");
    return generation;
  },
  CatchupDeadLetterDedupeKey: ([sid = "", ctx = "", digest = ""]) =>
    catchupDeadLetterDedupeKey(sid, ctx, digest),
  CatchupBudgetKeyDigest: ([sid = "", publicationId = ""]) =>
    catchupBudgetKeyDigest(sid, publicationId),
  CatchupDispatchUnfollowSubject: ([identity = ""]) => catchupDispatchUnfollowSubject(identity),
  CatchupDispatchFollowsSubject: ([identity = ""]) => catchupDispatchFollowsSubject(identity),
  CatchupDispatchReplyPrefix: ([identity = ""]) => catchupDispatchReplyPrefix(identity),
  CatchupDispatchUnfollowChangeID: ([change = "", ctx = ""]) =>
    catchupDispatchUnfollowChangeId(change, ctx),
  ValidCatchupDispatchSessionID: ([sid = ""]) => {
    if (!isCatchupDispatchSessionId(sid)) throw new Error("not a session id Dispatch may name");
    return sid;
  },
  CatchupFollowerIndexKey: ([topicDigest = "", ckey = ""]) =>
    catchupFollowerIndexKey(topicDigest, ckey),
  CatchupPatternIndexKey: ([ckey = "", topicDigest = ""]) =>
    catchupPatternIndexKey(ckey, topicDigest),
  ParseCatchupIndexKey: ([key = ""]) => {
    const parsed = parseCatchupIndexKey(key);
    if (parsed === undefined) throw new Error("not an index key");
    return `ckey=${parsed.ckey} topic=${parsed.topicDigest} pattern=${parsed.pattern}`;
  },
};

for (const type of CATCHUP_WIRE_TYPES) {
  test(`every committed ${type} vector round-trips, and each refused one is refused`, () => {
    const file = vectors(type);
    expect(file.type).toBe(type);
    expect(file.valid.length).toBeGreaterThan(0);
    expect(file.refused.length).toBeGreaterThan(0);
    for (const row of file.valid) {
      expect(() => decodeCatchup(type as CatchupWireTypeName, row.value), row.name).not.toThrow();
      const decoded = decodeCatchup(type as CatchupWireTypeName, row.value);
      const encoded = encodeCatchup(type as CatchupWireTypeName, decoded);
      expect({ name: row.name, encoded }).toEqual({
        name: row.name,
        encoded: row.encoded ?? row.value,
      });
      expect<unknown>(decodeCatchup(type as CatchupWireTypeName, encoded)).toEqual(decoded);
    }
    for (const row of file.refused) {
      expect(() => decodeCatchup(type as CatchupWireTypeName, row.value), row.name).toThrow();
    }
    for (const row of file.builders ?? []) {
      const build = BUILDERS[row.fn];
      if (build === undefined) throw new Error(`no builder ${row.fn}`);
      if (row.want === null) {
        expect(() => build(row.args), `${row.fn}(${row.args.join(", ")})`).toThrow();
      } else {
        expect(build(row.args)).toBe(row.want);
      }
    }
  });
}

// Every context value carries version 2, and each decoder refuses another: each committed valid
// value of every shape of kind context_value, written with its v at 1 or at 3, is refused.
test("every context value refuses a version other than 2", () => {
  const values = Object.entries(CATCHUP_SHAPES as Record<string, CatchupShape>)
    .filter(([, shape]) => shape.kind === "context_value")
    .map(([name]) => name);
  expect(values.length).toBeGreaterThan(0);
  for (const type of values) {
    expect(CATCHUP_WIRE_TYPES as readonly string[]).toContain(type);
    for (const row of vectors(type).valid) {
      const canonical = row.encoded ?? row.value;
      expect(canonical.startsWith('{"v":2,'), `${type} ${row.name}`).toBe(true);
      for (const version of ["1", "3"]) {
        const other = `{"v":${version},${canonical.slice('{"v":2,'.length)}`;
        expect(
          () => decodeCatchup(type as CatchupWireTypeName, other),
          `${type} ${row.name} at v ${version}`
        ).toThrow();
      }
    }
  }
});

test("each object a field names is a shape, and each shape is reached from a wire type", () => {
  const shapes = CATCHUP_SHAPES as Record<string, CatchupShape>;
  const reached = new Set<string>();
  const visit = (name: string) => {
    if (reached.has(name)) return;
    const shape = shapes[name];
    if (shape === undefined) throw new Error(`no shape ${name}`);
    reached.add(name);
    for (const field of shape.fields) {
      const type: CatchupFieldType = field.type.of === "list" ? field.type.item : field.type;
      if (type.of === "object") visit(type.shape);
    }
  };
  for (const type of CATCHUP_WIRE_TYPES) visit(type);
  expect([...reached].sort()).toEqual(Object.keys(shapes).sort());
});

test("the verbs are one closed list, each with a request and an answer no other verb names", () => {
  expect(new Set(CATCHUP_VERBS).size).toBe(CATCHUP_VERBS.length);
  expect(Object.keys(CATCHUP_VERB_TYPES).sort()).toEqual([...CATCHUP_VERBS].sort());
  const named = Object.values(CATCHUP_VERB_TYPES).flat();
  expect(new Set(named).size).toBe(named.length);
  for (const name of named) expect(CATCHUP_WIRE_TYPES as readonly string[]).toContain(name);
});

/** Whether `pattern` covers `subject` under NATS wildcard rules. */
function covers(pattern: string, subject: string): boolean {
  const patternTokens = pattern.split(".");
  const tokens = subject.split(".");
  for (const [i, token] of patternTokens.entries()) {
    if (token === ">") return i === patternTokens.length - 1 && tokens.length > i;
    if (i >= tokens.length || (token !== "*" && token !== tokens[i])) return false;
  }
  return tokens.length === patternTokens.length;
}

test("the session export covers every session verb and neither the daemon's read nor the replay", () => {
  expect(CATCHUP_SESSION_EXPORTS).toHaveLength(1);
  const [exported] = CATCHUP_SESSION_EXPORTS;
  if (exported === undefined) throw new Error("no session export");
  expect(exported.response_threshold_setting).toBe(CATCHUP_RESPONSE_THRESHOLD_SETTING);
  for (const verb of CATCHUP_VERBS) {
    expect(covers(exported.subject, sessionServiceSubject(verb, "ses_a", "f".repeat(64)))).toBe(
      true
    );
  }
  for (const subject of [
    daemonReadSubject("infra"),
    catchupReplaySubject("operator-1"),
    "envoy.catchup.v1.tail.daemon.infra.x",
    "envoy.catchup.v1.read.operator.ses_a.x",
  ]) {
    expect({ subject, covered: covers(exported.subject, subject) }).toEqual({
      subject,
      covered: false,
    });
  }
});

test("every refusal code and reason is carried by an answer vector, and only those of the closed lists are", () => {
  const carried = new Set<string>();
  const reasons = new Set<string>();
  for (const type of CATCHUP_WIRE_TYPES.filter((name) => name.endsWith("Answer"))) {
    for (const row of vectors(type).valid) {
      const { refusal } = decodeCatchup(type, row.value) as { refusal?: CatchupRefusal };
      if (refusal === undefined) continue;
      carried.add(refusal.code);
      if (refusal.reason !== undefined) reasons.add(refusal.reason);
    }
  }
  expect([...carried].sort()).toEqual([...CATCHUP_REFUSAL_CODES].sort());
  expect([...reasons].sort()).toEqual([...CATCHUP_REFUSAL_REASONS].sort());
});

interface RestoredThroughRow {
  name: string;
  mailbox_stream_id: string;
  tail: string;
  restored_through?: string;
  decoded?: string | null;
  refused?: true;
}

interface EncodedRow {
  name: string;
  encoded: string;
  splice?: VectorSplice;
  canonical?: string;
}

function nativeFixture<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

// The registration member every tail result carries, beside the piece a test sets in a result.
const TAIL_REGISTRATION = `,"registration":{"change":"5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5","seq":4210,"stream":"9c56cc51b374c3ba189210d5b6d4bf57790d351c96c47c02190ecf1e430635ab","watermark":{"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","seq":1186,"at":"2026-12-12T09:30:00.5Z"},"accounted_seq":0}`;

// The tail answer holds restored_through to the native rule against its own identity and tail: each
// of the native contracts' restored_through vectors, set in a tail answer's result, decodes to the
// same value or is refused as that rule says.
test("the tail answer keeps the native restored_through vectors", () => {
  const rows = nativeFixture<{ restored_through: RestoredThroughRow[] }>("frames").restored_through;
  expect(rows.length).toBeGreaterThanOrEqual(11);
  for (const row of rows) {
    const restored =
      row.restored_through === undefined ? "" : `,"restored_through":${row.restored_through}`;
    const text = `{"request_id":"0123456789abcdef0123456789abcdef","result":{"mailbox_stream_id":${JSON.stringify(row.mailbox_stream_id)},"tail_seq":${row.tail},"tail_at":"2026-12-12T09:30:00.5Z","predecessor_mail":false${restored}${TAIL_REGISTRATION}}}`;
    if (row.refused) {
      expect(() => decodeCatchup("CatchupTailAnswer", text), row.name).toThrow();
      continue;
    }
    const answer = decodeCatchup("CatchupTailAnswer", text);
    const result = "result" in answer ? answer.result : undefined;
    expect({ name: row.name, restored: result?.restored_through }).toEqual({
      name: row.name,
      restored: row.decoded == null ? undefined : Number(row.decoded),
    });
    expect(encodeCatchup("CatchupTailAnswer", answer)).toBe(text);
  }
});

// Each container carries a native piece by that piece's own codec: every progress report, request
// and answer of the native contracts' inherited-read vectors is the tail request's progress, the
// inherited read's request and the inherited answer's result byte for byte; every binding of the
// context-records vectors is a registration's acknowledges and every challenge answer the tail
// answer's challenge, each encoded in its canonical order; and each piece those vectors refuse is
// refused inside the container, a piece padded past its bound or naming a member twice among them.
test("each container carries the native pieces' own bytes", () => {
  const fixture = nativeFixture<{
    progress_reports: EncodedRow[];
    progress_report_refusals: EncodedRow[];
    predecessor_mail: EncodedRow[];
    predecessor_mail_refusals: EncodedRow[];
    requests: EncodedRow[];
    request_refusals: EncodedRow[];
    answers: EncodedRow[];
    answer_refusals: EncodedRow[];
  }>("inherited-read");
  const native = nativeFixture<{
    bindings: VectorRow[];
    binding_orders: (VectorRow & { canonical: string })[];
    binding_refused: (VectorRow & { splice?: VectorSplice })[];
    challenges: VectorRow[];
    challenge_orders: (VectorRow & { canonical: string })[];
    challenge_refused: (VectorRow & { splice?: VectorSplice })[];
  }>("context-records");
  const nativeRows = (rows: (VectorRow & { canonical?: string; splice?: VectorSplice })[]) =>
    rows.map((row) => ({
      name: row.name,
      encoded: row.value,
      canonical: row.canonical,
      splice: row.splice,
    }));
  const requestId = "0f1e2d3c4b5a69788796a5b4c3d2e1f0";
  const tailResult = (mail: string) =>
    `{"request_id":"${requestId}","result":{"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","tail_seq":1186,"tail_at":"2026-12-12T09:30:00.5Z","predecessor_mail":${mail}${TAIL_REGISTRATION}}}`;
  const carried: [
    readonly EncodedRow[],
    readonly EncodedRow[],
    (piece: string) => string,
    CatchupWireTypeName,
  ][] = [
    [
      fixture.progress_reports,
      fixture.progress_report_refusals,
      (piece) => `{"request_id":"${requestId}","progress":${piece}}`,
      "CatchupTailRequest",
    ],
    [fixture.predecessor_mail, fixture.predecessor_mail_refusals, tailResult, "CatchupTailAnswer"],
    [fixture.requests, fixture.request_refusals, (piece) => piece, "CatchupInheritedRequest"],
    [
      fixture.answers,
      fixture.answer_refusals,
      (piece) => `{"request_id":"${requestId}","result":${piece}}`,
      "CatchupInheritedAnswer",
    ],
    [
      nativeRows([...native.bindings, ...native.binding_orders]),
      nativeRows([
        ...native.binding_refused,
        {
          ...(native.bindings[0] as VectorRow),
          name: "a binding's member name contains non-UTF-8 bytes",
          splice: { at: '"context"', bytes: [34, 255, 34] },
        },
      ]),
      (piece) =>
        `{"request_id":"${requestId}","change":"${requestId}","scope":"projects","read_only":false,"projects":[],"topics":[],"acknowledges":${piece}}`,
      "CatchupRegisterRequest",
    ],
    [
      nativeRows([...native.challenges, ...native.challenge_orders]),
      nativeRows([
        ...native.challenge_refused,
        {
          ...(native.challenges[0] as VectorRow),
          name: "a challenge binding's member name contains non-UTF-8 bytes",
          splice: { at: '"context"', bytes: [34, 255, 34] },
        },
      ]),
      (piece) => `{"request_id":"${requestId}","challenge":${piece}}`,
      "CatchupTailAnswer",
    ],
  ];
  for (const [valid, refused, contain, type] of carried) {
    expect(valid.length).toBeGreaterThan(0);
    expect(refused.length).toBeGreaterThan(0);
    for (const { name, encoded, canonical } of valid) {
      const text = contain(encoded);
      expect({ type, name, text: encodeCatchup(type, decodeCatchup(type, text)) }).toEqual({
        type,
        name,
        text: contain(canonical ?? encoded),
      });
      expect(decodeCatchup(type, textBytes(text)), `${type} ${name} as bytes`).toEqual(
        decodeCatchup(type, text)
      );
    }
    for (const { name, encoded, splice } of refused) {
      const body = vectorBody(contain(encoded), splice);
      expect(() => decodeCatchup(type, body), `${type} ${name}`).toThrow();
    }
  }
});

interface CommitAnswerRow {
  name: string;
  value: string;
  record: EnvoyContextCommitAnswer;
}

test("a bare registration result carries the native commit answer's own bytes", () => {
  expect(CATCHUP_WIRE_TYPES as readonly string[]).toContain("CatchupRegisterResult");
  const fixtures = JSON.parse(
    readFileSync(
      path.join(import.meta.dir, "../fixtures/envoy-native/context-records.json"),
      "utf8"
    )
  ) as {
    commit_answers: CommitAnswerRow[];
    commit_answer_refused: (VectorRow & { splice?: VectorSplice })[];
  };
  expect(fixtures.commit_answers.length).toBeGreaterThan(0);
  expect(fixtures.commit_answer_refused.length).toBeGreaterThan(0);
  // A follow's, an unfollow's or a retirement's commit answer names its own record's sequence as
  // seq, which no registration's answer does.
  expect(fixtures.commit_answers.some(({ record }) => record.seq !== record.registration_seq)).toBe(
    true
  );
  for (const { name, value, record } of fixtures.commit_answers) {
    const result = { commit: record, mailbox_stream_id: "n7Kd2pQwZr9xLmTa", accounted_seq: 0 };
    const text = `{"commit":${value},"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","accounted_seq":0}`;
    if (record.seq !== record.registration_seq) {
      expect(() => decodeCatchup("CatchupRegisterResult", text), name).toThrow();
      expect(() => encodeCatchup("CatchupRegisterResult", result), name).toThrow();
      continue;
    }
    expect({ name, text: encodeCatchup("CatchupRegisterResult", result) }).toEqual({ name, text });
    expect(decodeCatchup("CatchupRegisterResult", text)).toEqual(result);
  }
  for (const { name, value, splice } of fixtures.commit_answer_refused) {
    const text = `{"commit":${value},"mailbox_stream_id":"n7Kd2pQwZr9xLmTa","accounted_seq":0}`;
    expect(
      () =>
        decodeCatchup(
          "CatchupRegisterResult",
          wireText(vectorBody(text, splice), "CatchupRegisterResult")
        ),
      name
    ).toThrow();
  }
});

// The context values that are bytes rather than JSON, a topic text, its follower and pattern index
// values and a context's authority parts, have committed vectors of their own beside the wire
// types', each value in standard base64.

interface TopicTextRow {
  name: string;
  bytes: string;
  topic?: string;
}

interface AuthorityPartsRow {
  name: string;
  sid: string;
  ctx: string;
  parts: string[];
  scope?: string;
  read_only?: boolean;
  projects?: string[];
}

const fromBase64 = (text: string) => new Uint8Array(Buffer.from(text, "base64"));
const toBase64 = (bytes: Uint8Array) => Buffer.from(bytes).toString("base64");

test("every committed topic text decodes to its topic and encodes back, and each refused one is refused", () => {
  const file = vectors<TopicTextRow>("CatchupTopicText");
  expect(file.type).toBe("CatchupTopicText");
  expect(file.valid.length).toBeGreaterThan(0);
  expect(file.refused.length).toBeGreaterThan(0);
  for (const { name, bytes, topic = "" } of file.valid) {
    expect({ name, topic: decodeCatchupTopicText(fromBase64(bytes)) }).toEqual({ name, topic });
    expect({ name, bytes: toBase64(encodeCatchupTopicText(topic)) }).toEqual({ name, bytes });
  }
  for (const row of file.refused) {
    expect(() => decodeCatchupTopicText(fromBase64(row.bytes)), row.name).toThrow();
  }
});

interface IndexRow {
  name: string;
  key: string;
  bytes: string;
  sid?: string;
  ctx?: string;
  topic?: string;
}

// The follower and pattern index keys and values of a topic text, as listenerwire's
// TestTheIndexKeysAndValuesRoundTripTheirCommittedVectors runs the same files: each valid value
// decodes under its key to its sid, ctx and, for a pattern value, topic, those fields encode to it,
// and its key is the one the key builders give from the topic's digest and the context's ckey; each
// refused value is refused under its key; and each builder row answers as it says.
test("every committed index key and value decodes under its key and encodes back, and each refused one is refused", () => {
  for (const [type, pattern] of [
    ["CatchupFollowerIndex", false],
    ["CatchupPatternIndex", true],
  ] as const) {
    const file = vectors<IndexRow>(type);
    expect(file.type).toBe(type);
    expect(file.valid.length).toBeGreaterThan(0);
    expect(file.refused.length).toBeGreaterThan(0);
    const decode = (key: string, bytes: string) =>
      pattern
        ? decodeCatchupPatternIndex(key, fromBase64(bytes))
        : { ...decodeCatchupFollowerIndex(key, fromBase64(bytes)), topic: "" };
    for (const { name, key, bytes, sid = "", ctx = "", topic = "" } of file.valid) {
      expect({ name, value: decode(key, bytes) }).toEqual({
        name,
        value: { sid, ctx, topic: pattern ? topic : "" },
      });
      const encoded = pattern
        ? encodeCatchupPatternIndex(sid, ctx, topic)
        : encodeCatchupFollowerIndex(sid, ctx);
      expect({ name, bytes: toBase64(encoded) }).toEqual({ name, bytes });
      const ckey = envoyContextCkey(sid, ctx);
      const digest = envoyTopicDigest(topic);
      expect({
        name,
        key: pattern ? catchupPatternIndexKey(ckey, digest) : catchupFollowerIndexKey(digest, ckey),
      }).toEqual({ name, key });
    }
    for (const row of file.refused) {
      expect(() => decode(row.key, row.bytes), `${type} ${row.name}`).toThrow();
    }
    expect(file.builders?.length).toBeGreaterThan(0);
    for (const row of file.builders ?? []) {
      const build = BUILDERS[row.fn];
      if (build === undefined) throw new Error(`no builder ${row.fn}`);
      if (row.want === null) {
        expect(() => build(row.args), `${row.fn}(${row.args.join(", ")})`).toThrow();
      } else {
        expect(build(row.args)).toBe(row.want);
      }
    }
  }
});

// Each index key of a topic text is 131 bytes, and 157 as a subject of envoy_context_records,
// whatever the session id's length, and the largest index values encode at exactly their stated
// maxima, as listenerwire's TestTheLargestIndexValuesEncodeAtTheirStatedBytes measures them: a
// follower value of a sid of ENVOY_NATIVE_SESSION_ID_MAX_BYTES and a context id at
// CATCHUP_FOLLOWER_INDEX_MAX_BYTES, and a pattern value of those and a topic of
// CATCHUP_LIMITS.topic_bytes at CATCHUP_PATTERN_INDEX_MAX_BYTES; a sid or a topic one byte longer
// is refused.
test("the largest index values encode at their stated bytes", () => {
  expect([CATCHUP_FOLLOWER_INDEX_MAX_BYTES, CATCHUP_PATTERN_INDEX_MAX_BYTES]).toEqual([1970, 6003]);
  const sid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const ctx = "c".repeat(64);
  const topic = `notifications.${"t".repeat(CATCHUP_LIMITS.topic_bytes - "notifications.".length)}`;
  const ckey = envoyContextCkey(sid, ctx);
  const digest = envoyTopicDigest(topic);
  const follower = catchupFollowerIndexKey(digest, ckey);
  const pattern = catchupPatternIndexKey(ckey, digest);
  for (const key of [follower, pattern]) {
    expect([key.length, `$KV.${ENVOY_CONTEXT_RECORDS_BUCKET}.${key}`.length]).toEqual([131, 157]);
  }
  const f = encodeCatchupFollowerIndex(sid, ctx);
  expect(f.length).toBe(CATCHUP_FOLLOWER_INDEX_MAX_BYTES);
  expect(decodeCatchupFollowerIndex(follower, f)).toEqual({ sid, ctx });
  const w = encodeCatchupPatternIndex(sid, ctx, topic);
  expect(w.length).toBe(CATCHUP_PATTERN_INDEX_MAX_BYTES);
  expect(decodeCatchupPatternIndex(pattern, w)).toEqual({ sid, ctx, topic });
  expect(() => encodeCatchupFollowerIndex(`${sid}s`, ctx)).toThrow();
  expect(() => encodeCatchupPatternIndex(sid, ctx, `${topic}t`)).toThrow();
});

test("every committed authority's parts decode to it and it encodes to them, and each refused one is refused", () => {
  const file = vectors<AuthorityPartsRow>("CatchupAuthorityParts");
  expect(file.type).toBe("CatchupAuthorityParts");
  expect(file.valid.length).toBeGreaterThan(0);
  expect(file.refused.length).toBeGreaterThan(0);
  for (const {
    name,
    sid,
    ctx,
    parts,
    scope = "",
    read_only = false,
    projects = [],
  } of file.valid) {
    const authority: CatchupAuthority = { scope, read_only, projects };
    expect(contextId(sid, scope, read_only, projects)).toBe(ctx);
    expect({
      name,
      authority: decodeCatchupAuthorityParts(sid, ctx, parts.map(fromBase64)),
    }).toEqual({ name, authority });
    expect({ name, parts: encodeCatchupAuthorityParts(sid, authority).map(toBase64) }).toEqual({
      name,
      parts,
    });
  }
  for (const row of file.refused) {
    expect(
      () => decodeCatchupAuthorityParts(row.sid, row.ctx, row.parts.map(fromBase64)),
      row.name
    ).toThrow();
  }
});

// The head's stated bound is the size R7 gives. Legal values cap numbers at JSON_SEQUENCE_MAX (16
// digits) and pair `retirement` with kind `retirement`, so the largest legal head, with its
// transfer's place and expected_revision, encodes to 83,170 bytes (13 below the 83,183-byte bound).
// The other stated bounds sum each field's independent maximum with 20-digit numbers. The tail
// result's largest registration adds at most CATCHUP_TAIL_REGISTRATION_MAX_BYTES, and with the
// requested set at most CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES, below 64 KiB. The native encoders'
// largest binding and challenge answer fit the native bounds a registration and a tail answer carry
// them at. Each form of a flagged challenge, the restored answer over an activating retired head
// and the restored answer with the latched transfer's topics, encodes at its largest to the native
// challenge and the sum of its own fields, and the larger is within
// CATCHUP_TAIL_CHALLENGE_MAX_BYTES, below 64 KiB.
test("the largest legal context values encode within v62's sizes, and one past a bound is refused", () => {
  const digests = (n: number) =>
    Array.from({ length: n }, (_, i) => i.toString(16).padStart(64, "0"));
  const id = "f".repeat(32);
  const streamId = "s".repeat(STREAM_ID_MAX_BYTES);
  const identity = { origin: streamId, revision: JSON_SEQUENCE_MAX };
  const head: CatchupContextHead = {
    status: "registered",
    status_before: "registered",
    registration: {
      seq: JSON_SEQUENCE_MAX,
      stream: "f".repeat(64),
      id,
      identity,
      witness: { identity, stream: "f".repeat(64), seq: JSON_SEQUENCE_MAX },
      accepted: digests(CATCHUP_LIMITS.topics),
      watermark: {
        mailbox_stream_id: streamId,
        seq: JSON_SEQUENCE_MAX,
        at: "2999-12-31T23:59:59.123456789Z",
      },
      transfer: { id, start: JSON_SEQUENCE_MAX, floor_unknown: false },
      place: JSON_SEQUENCE_MAX,
    },
    follows: digests(CATCHUP_LIMITS.topics),
    change: {
      id,
      identity,
      kind: "retirement",
      topics: digests(2 * CATCHUP_LIMITS.topics).map((t) => ({ t, f: false, b: false })),
    },
    parts: JSON_SEQUENCE_MAX,
    retirement: { term: JSON_SEQUENCE_MAX, revision: JSON_SEQUENCE_MAX },
    collect: { keys: JSON_SEQUENCE_MAX },
    lost: "stale",
    expected_revision: JSON_SEQUENCE_MAX,
  };
  const largest = encodeCatchup("CatchupContextHead", head);
  expect(largest.length).toBe(83170);
  expect(largest.length).toBeLessThanOrEqual(CATCHUP_CONTEXT_HEAD_MAX_BYTES);
  const room = CATCHUP_CONTEXT_HEAD_MAX_BYTES - largest.length;
  const padded = (spaces: number) =>
    largest.replace(',"follows"', `,${" ".repeat(spaces)}"follows"`);
  expect(decodeCatchup("CatchupContextHead", padded(room))).toEqual(
    decodeCatchup("CatchupContextHead", largest)
  );
  expect(() => decodeCatchup("CatchupContextHead", padded(room + 1))).toThrow();
  const pastAccepted = {
    ...head,
    registration: { ...head.registration, accepted: digests(CATCHUP_LIMITS.topics + 1) },
  };
  expect(() => encodeCatchup("CatchupContextHead", pastAccepted)).toThrow();
  expect(() =>
    encodeCatchup("CatchupContextHead", { ...head, follows: digests(CATCHUP_LIMITS.topics + 1) })
  ).toThrow();
  const pastTouched = {
    ...head,
    change: {
      ...head.change,
      topics: [...head.change.topics, { t: "e".repeat(64), f: true, b: true }],
    },
  };
  expect(() => encodeCatchup("CatchupContextHead", pastTouched)).toThrow();

  expect(encodeCatchup("CatchupContextCreation", { create: true })).toBe('{"v":2,"create":true}');
  const abandoned = encodeCatchup("CatchupContextCreation", {
    create: true,
    collect: { keys: JSON_SEQUENCE_MAX },
  });
  expect(abandoned.length).toBeLessThanOrEqual(CATCHUP_CONTEXT_CREATION_MAX_BYTES);
  expect(encodeCatchup("CatchupContextSync", { nonce: id })).toHaveLength(
    CATCHUP_CONTEXT_SYNC_MAX_BYTES
  );
  const request = encodeCatchup("CatchupOwnerRetirementRequest", {
    sid: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
    ctx: "f".repeat(64),
    term: JSON_SEQUENCE_MAX,
    revision: JSON_SEQUENCE_MAX,
  });
  expect(request.length).toBeLessThanOrEqual(CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES);
  expect([
    CATCHUP_LIMITS.topic_bytes,
    CATCHUP_FOLLOWER_INDEX_MAX_BYTES,
    CATCHUP_PATTERN_INDEX_MAX_BYTES,
    CATCHUP_AUTHORITY_PART_MAX_BYTES,
    CATCHUP_CONTEXT_HEAD_MAX_BYTES,
    CATCHUP_CONTEXT_CREATION_MAX_BYTES,
    CATCHUP_CONTEXT_SYNC_MAX_BYTES,
    CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES,
  ]).toEqual([4032, 1970, 6003, 262144, 83183, 61, 50, 23735]);

  const longestTopic = `notifications.${"t".repeat(CATCHUP_LIMITS.topic_bytes - "notifications.".length)}`;
  expect(encodeCatchupTopicText(longestTopic)).toHaveLength(CATCHUP_LIMITS.topic_bytes);
  expect(() => encodeCatchupTopicText(`${longestTopic}t`)).toThrow();
  const longestSid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  expect(encodeCatchupFollowerIndex(longestSid, "f".repeat(64)).length).toBeLessThanOrEqual(
    CATCHUP_FOLLOWER_INDEX_MAX_BYTES
  );
  expect(
    encodeCatchupPatternIndex(longestSid, "f".repeat(64), longestTopic).length
  ).toBeLessThanOrEqual(CATCHUP_PATTERN_INDEX_MAX_BYTES);

  const tail = {
    mailbox_stream_id: streamId,
    tail_seq: JSON_SEQUENCE_MAX,
    tail_at: head.registration.watermark.at,
    predecessor_mail: false,
  };
  const registration = {
    change: id,
    seq: JSON_SEQUENCE_MAX,
    stream: "f".repeat(64),
    watermark: head.registration.watermark,
    accounted_seq: JSON_SEQUENCE_MAX,
    accounted_at: head.registration.watermark.at,
  };
  // The registration member is the result's last, so it runs from its key to the two braces that
  // close the result and the answer.
  const answer = encodeCatchup("CatchupTailAnswer", {
    request_id: id,
    result: { ...tail, registration },
  });
  const added = answer.length - "}}".length - answer.indexOf(',"registration":');
  expect(added).toBeLessThanOrEqual(CATCHUP_TAIL_REGISTRATION_MAX_BYTES);
  const withSet = encodeCatchup("CatchupTailAnswer", {
    request_id: id,
    result: {
      ...tail,
      registration: {
        ...registration,
        registration_set: true,
        newest_change: id,
        transfer: { id, start: JSON_SEQUENCE_MAX, floor_unknown: false },
        place: JSON_SEQUENCE_MAX,
        accepted: digests(CATCHUP_LIMITS.topics),
        session_transfer: id,
        session_place: JSON_SEQUENCE_MAX,
        follows: digests(CATCHUP_LIMITS.topics),
      },
    },
  });
  const setAdded = withSet.length - "}}".length - withSet.indexOf(',"registration":');
  expect(setAdded).toBe(35019);
  expect(setAdded).toBeLessThanOrEqual(CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES);
  expect(CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES).toBeLessThan(64 * 1024);
  const binding = largestBinding();
  expect(encodeEnvoyContextBinding(binding).length).toBeLessThanOrEqual(
    ENVOY_CONTEXT_BINDING_MAX_BYTES
  );
  const challenge = { change: id, challenge: binding, generation_seen: binding.at };
  expect(encodeEnvoyContextChallenge(challenge).length).toBeLessThanOrEqual(
    ENVOY_CONTEXT_CHALLENGE_MAX_BYTES
  );
  // Each form's largest is the native challenge and the fields it adds, whose object loses its
  // opening brace to the comma that joins them.
  const nativeBytes = encodeEnvoyContextChallenge(challenge).length;
  const restored = {
    registration_set: true,
    session_transfer: id,
    session_place: JSON_SEQUENCE_MAX,
    restored: true,
  } as const;
  const activated = {
    transfer: { id, start: JSON_SEQUENCE_MAX, floor_unknown: false },
    place: JSON_SEQUENCE_MAX,
    accepted: digests(CATCHUP_LIMITS.topics),
  };
  const latched = { transfer_topics: digests(CATCHUP_LIMITS.topics) };
  const forms = [activated, latched].map((own) => {
    const value = { ...challenge, ...restored, ...own };
    const encoded = encodeCatchup("CatchupTailAnswer", { request_id: id, challenge: value });
    expect(decodeCatchup("CatchupTailAnswer", encoded)).toEqual({
      request_id: id,
      challenge: value,
    });
    const bytes = utf8Bytes(JSON.stringify(JSON.parse(encoded).challenge));
    expect(bytes).toBe(nativeBytes + JSON.stringify({ ...restored, ...own }).length - 1);
    return { encoded, bytes };
  });
  expect(forms.map(({ bytes }) => bytes)).toEqual([18041, 17923]);
  const [{ encoded: flagged, bytes: flaggedBytes } = { encoded: "", bytes: 0 }] = forms;
  expect(flaggedBytes).toBeLessThanOrEqual(CATCHUP_TAIL_CHALLENGE_MAX_BYTES);
  expect(CATCHUP_TAIL_CHALLENGE_MAX_BYTES).toBeLessThan(64 * 1024);
  const challengeRoom = CATCHUP_TAIL_CHALLENGE_MAX_BYTES - flaggedBytes;
  const paddedChallenge = flagged.replace(
    ',"registration_set":',
    `,${" ".repeat(challengeRoom)}"registration_set":`
  );
  expect(() => decodeCatchup("CatchupTailAnswer", paddedChallenge)).not.toThrow();
  expect(() =>
    decodeCatchup("CatchupTailAnswer", paddedChallenge.replace('"v":1,', '"v":1, '))
  ).toThrow();
});

// Catch-up's marker on the key served is the one field served_at: with nine fraction digits it
// encodes in CATCHUP_SERVED_MARKER_MAX_BYTES, 46 bytes, and a decoder refuses one byte more.
test("the longest served marker encodes in CATCHUP_SERVED_MARKER_MAX_BYTES, and one byte more is refused", () => {
  const longest = encodeCatchup("CatchupServedMarker", {
    served_at: "2999-12-31T23:59:59.999999999Z",
  });
  expect(longest).toBe('{"served_at":"2999-12-31T23:59:59.999999999Z"}');
  expect(longest).toHaveLength(CATCHUP_SERVED_MARKER_MAX_BYTES);
  expect(CATCHUP_SERVED_MARKER_MAX_BYTES).toBe(46);
  expect(() => decodeCatchup("CatchupServedMarker", `${longest.slice(0, -1)} }`)).toThrow();
});

/** A row of a closing record's committed vectors, whose case names its part in the test below:
 *  the longest legal value, that value written with white space to one byte past
 *  CATCHUP_CLOSING_RECORD_MAX_BYTES, and a confirmation record of a form other than 3, form 2 and
 *  form 4 among them, alone (unknown_form) or beside a field of the wrong type
 *  (unknown_form_wrong_type), or of form 3 beside one (wrong_type). */
interface ClosingRow extends VectorRow {
  case?: string;
}

// R9's closing records over their committed vectors, which listenerwire/catchup_live_test.go runs
// too: the longest legal confirmation record and witness, each field at its longest, are the files'
// longest rows and encode at 322 and 183 bytes, within CATCHUP_CLOSING_RECORD_MAX_BYTES, 512; that
// longest written with white space to one byte past the bound is refused; and a confirmation
// record's decoder reads its form first, before the text rule too, so a form other than 3 is
// CatchupUnknownFormError whatever else the record breaks, and every other refusal, a form-3 record
// with a field of the wrong type or an escaped lone surrogate among them, is not. L,
// CATCHUP_SENDING_LIFE_MS, is ten minutes.
test("the closing records encode within their stated bytes, and a confirmation's form is read first", () => {
  expect(CATCHUP_CLOSING_RECORD_MAX_BYTES).toBe(512);
  expect(CATCHUP_SENDING_LIFE_MS).toBe(10 * 60 * 1000);
  const at = "2999-12-31T23:59:59.999999999Z";
  const stream = "s".repeat(STREAM_ID_MAX_BYTES);
  const longest = {
    CatchupVisibilityConfirmation: encodeCatchup("CatchupVisibilityConfirmation", {
      stream_id: stream,
      confirmed: JSON_SEQUENCE_MAX,
      confirmed_at: at,
      sending_life_ms: JSON_SEQUENCE_MAX,
      margin_ms: JSON_SEQUENCE_MAX,
      wait_began: at,
      wait_ended: at,
    }),
    CatchupWitness: encodeCatchup("CatchupWitness", {
      stream_id: stream,
      pass_seq: JSON_SEQUENCE_MAX,
      connection: "f".repeat(32),
      attempt: JSON_SEQUENCE_MAX,
    }),
  };
  const measured = { CatchupVisibilityConfirmation: 322, CatchupWitness: 183 };
  for (const type of ["CatchupVisibilityConfirmation", "CatchupWitness"] as const) {
    const file = vectors<ClosingRow>(type);
    const rows = file.valid.filter((row) => row.case === "longest");
    expect({ type, longest: rows.map((row) => row.encoded ?? row.value) }).toEqual({
      type,
      longest: [longest[type]],
    });
    expect({ type, bytes: utf8Bytes(longest[type]) }).toEqual({ type, bytes: measured[type] });
    expect(measured[type]).toBeLessThanOrEqual(CATCHUP_CLOSING_RECORD_MAX_BYTES);
    const past = file.refused.filter((row) => row.case === "past_bound");
    expect(past.length).toBeGreaterThan(0);
    for (const row of past) {
      expect({
        name: row.name,
        bytes: utf8Bytes(row.value),
        compact: JSON.stringify(JSON.parse(row.value)),
      }).toEqual({
        name: row.name,
        bytes: CATCHUP_CLOSING_RECORD_MAX_BYTES + 1,
        compact: longest[type],
      });
      expect(() => decodeCatchup(type, row.value), `${type} ${row.name}`).toThrow();
    }
  }
  const confirmations = vectors<ClosingRow>("CatchupVisibilityConfirmation").refused;
  for (const held of [
    "unknown_form",
    "unknown_form_wrong_type",
    "unknown_form_text",
    "wrong_type",
    "text",
  ]) {
    expect({ held, rows: confirmations.some((row) => row.case === held) }).toEqual({
      held,
      rows: true,
    });
  }
  for (const row of confirmations) {
    let refusal: unknown;
    try {
      decodeCatchup("CatchupVisibilityConfirmation", row.value);
    } catch (error) {
      refusal = error;
    }
    expect({
      name: row.name,
      refused: refusal !== undefined,
      unknownForm: refusal instanceof CatchupUnknownFormError,
    }).toEqual({
      name: row.name,
      refused: true,
      unknownForm: row.case?.startsWith("unknown_form") === true,
    });
  }
});

/** The largest native binding, each field at its longest with numbers at JSON_SEQUENCE_MAX. */
function largestBinding(): EnvoyContextBinding {
  return {
    context: "f".repeat(64),
    generation: "s".repeat(STREAM_ID_MAX_BYTES),
    revision: JSON_SEQUENCE_MAX,
    state: "f".repeat(64),
    history: "f".repeat(64),
    reason: "retired",
    retirement: { seq: JSON_SEQUENCE_MAX, stream: "s".repeat(STREAM_ID_MAX_BYTES) },
    at: "2999-12-31T23:59:59.123456789Z",
  };
}

/** n distinct followed subjects of `bytes` bytes each, every byte past `notifications.` one JSON
 *  writes as two: the first nine of those bytes tell each apart, `"` for a 0 bit and `\` for a 1. */
function wideTopics(n: number, bytes: number): string[] {
  const tokenBytes = bytes - "notifications.".length;
  return Array.from({ length: n }, (_, i) => {
    const bits = [...i.toString(2).padStart(9, "0")].map((bit) => (bit === "0" ? '"' : "\\"));
    return `notifications.${bits.join("")}${'"'.repeat(tokenBytes - bits.length)}`;
  });
}

// A registration whose topics are at their bounds, every byte past notifications. one JSON
// writes as two, with the token answer's fields of the committed vector and acknowledges at the
// largest native binding, encodes to exactly CATCHUP_REQUEST_MAX_BYTES, as the Go twin measures
// it; and the largest manifest that acknowledges that binding fits the native manifest's bound.
test("the largest registration request encodes to CATCHUP_REQUEST_MAX_BYTES", () => {
  const register = decodeCatchup(
    "CatchupRegisterRequest",
    (vectors("CatchupRegisterRequest").valid[0] as VectorRow).value
  );
  const topics = wideTopics(CATCHUP_LIMITS.topics, CATCHUP_LIMITS.topic_bytes);
  const binding = largestBinding();
  const request = encodeCatchup("CatchupRegisterRequest", {
    ...register,
    topics,
    start: JSON_SEQUENCE_MAX,
    expects_change: register.change,
    acknowledges: binding,
  });
  expect(request.length).toBe(CATCHUP_REQUEST_MAX_BYTES);
  const manifest = encodeEnvoyContextManifest({
    change: register.change,
    kind: "registration",
    topics: Array.from({ length: ENVOY_CONTEXT_MANIFEST_MAX_TOPICS }, (_, i) => ({
      t: i.toString(16).padStart(64, "0"),
      f: false,
    })),
    parts: JSON_SEQUENCE_MAX,
    expects_change: register.change,
    acknowledges: binding,
  });
  expect(manifest.length).toBeLessThanOrEqual(ENVOY_CONTEXT_MANIFEST_MAX_BYTES);
});

const DISPATCH_REQUEST_ID = "0123456789abcdef0123456789abcdef";
const DISPATCH_CHANGE = "fedcba9876543210fedcba9876543210";
/** The encoding of Dispatch's removal with a `person` asker and every field at its longest, below
 *  CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES, a `session` asker's. */
const PERSON_REQUEST_MAX_BYTES = 133541;

/** A request of Dispatch's removal as JSON writes it, the request's fields in table order, which
 *  may hold a value the encoder refuses. */
function dispatchRequest(
  fields: { sid?: string; topics?: readonly string[]; asker?: { kind: string; id: string } } = {}
): string {
  return JSON.stringify({
    request_id: DISPATCH_REQUEST_ID,
    sid: fields.sid ?? "ses_a",
    topics: fields.topics ?? ["notifications.github.acme.widgets.pr.42"],
    change: DISPATCH_CHANGE,
    asker: fields.asker ?? { kind: "person", id: "person-1" },
  });
}

/** A success answer of Dispatch's removal with these result fields after its change id. */
function dispatchResult(result: { contexts: number; seq?: number }): string {
  return JSON.stringify({
    request_id: DISPATCH_REQUEST_ID,
    result: { change: DISPATCH_CHANGE, ...result },
  });
}

// Case (27) of catchup-v-records, as listenerwire's TestTheDispatchUnfollowDecodersDecideEachCaseOf27
// runs it: each request and answer of the case decodes or is refused as R2 and R7 say, and each
// accepted one encodes back to its own text, the one padded to the request's maximum to its text
// with no padding. A sid that fails the native session-id rule, which the endpoint refuses
// `not_native`, decodes; one that is empty, past 1,905 bytes, holds a control character or has no
// UTF-8 encoding is refused. The largest request, a `session` asker's whose sid of 1,905 bytes JSON
// writes as two bytes each, the largest success answer and the largest refusal answer,
// `unavailable` with its retry interval, each fit their stated maximum, which counts every sid and
// topic byte as two JSON bytes and numbers of 20 digits: the largest request of each asker reaches
// exactly 14 bytes of each topic less, since `notifications.` is written as it is, and the answers
// reach less, since numbers stop at JSON_SEQUENCE_MAX. Each decoder takes its encoding padded to
// exactly its maximum and refuses one byte more, the answer's with a refusal at the refusal answer's
// maximum, 120 bytes, below the success answer's 163: a refusal answer of 120 bytes decodes and one
// of 121 is refused.
test("Dispatch's removal request and answer decode case (27), and the largest of each fits its maximum", () => {
  const longestSid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const quotedSid = '"'.repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const sixteen = Array.from(
    { length: CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX },
    (_, i) => `notifications.topic.${i}`
  );
  const plainTopics = Array.from(
    { length: CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX },
    (_, i) => `notifications.${i.toString(16).padStart(2, "0")}${"t".repeat(2000)}`
  );
  const plain = dispatchRequest({ topics: plainTopics });
  const sixByteEscapes = (text: string) =>
    [...textBytes(text)].map((byte) => `\\u${byte.toString(16).padStart(4, "0")}`).join("");
  const escaped = plain.replace(
    /"topics":\[.*\]/,
    `"topics":[${plainTopics.map((topic) => `"${sixByteEscapes(topic)}"`).join(",")}]`
  );
  expect(JSON.parse(escaped)).toEqual(JSON.parse(plain));
  expect(escaped.length).toBeGreaterThan(CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES);
  const widest = dispatchRequest({
    sid: quotedSid,
    topics: wideTopics(CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX, CATCHUP_LIMITS.topic_bytes),
    asker: { kind: "session", id: quotedSid },
  });
  const room = CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES - utf8Bytes(widest);
  expect(room).toBeGreaterThanOrEqual(0);
  const paddedWidest = (spaces: number) =>
    widest.replace(',"change"', `,${" ".repeat(spaces)}"change"`);
  const notUtf8 = textBytes(dispatchRequest({ sid: "ses_X" }));
  notUtf8[notUtf8.indexOf("X".charCodeAt(0))] = 0xff;
  const requests: [string, string | Uint8Array, boolean, string?][] = [
    ["16 topics", dispatchRequest({ topics: sixteen }), true],
    ["17 topics", dispatchRequest({ topics: [...sixteen, "notifications.topic.16"] }), false],
    [
      "a person asker with a 256-byte id",
      dispatchRequest({ asker: { kind: "person", id: "é".repeat(128) } }),
      true,
    ],
    [
      "a person asker with a 257-byte id",
      dispatchRequest({ asker: { kind: "person", id: `${"é".repeat(128)}a` } }),
      false,
    ],
    [
      "a session asker whose id is a sid of 1,905 bytes",
      dispatchRequest({ sid: longestSid, asker: { kind: "session", id: longestSid } }),
      true,
    ],
    [
      "an asker kind operator",
      dispatchRequest({ asker: { kind: "operator", id: "operator-1" } }),
      false,
    ],
    [
      "a session asker whose id is not sid",
      dispatchRequest({ asker: { kind: "session", id: "ses_b" } }),
      false,
    ],
    ["a sid that holds *", dispatchRequest({ sid: "ses*a" }), true],
    ["a sid that holds >", dispatchRequest({ sid: "ses>a" }), true],
    ["a sid that holds .", dispatchRequest({ sid: "ses.a" }), true],
    [
      "a sid that holds :",
      dispatchRequest({
        sid: "legion-daemon:INFRA",
        asker: { kind: "session", id: "legion-daemon:INFRA" },
      }),
      true,
    ],
    ["a sid of 1,906 bytes", dispatchRequest({ sid: `${longestSid}s` }), false],
    ["a sid that holds a control character", dispatchRequest({ sid: "ses\u0001a" }), false],
    ["a sid that is not valid UTF-8", notUtf8, false],
    ["a sid with no UTF-8 encoding", dispatchRequest({ sid: "ses\ud800a" }), false],
    [
      "a part request body",
      encodeEnvoyContextPartRequest({
        change: DISPATCH_CHANGE,
        items: [{ kind: "topic_text", index: 0, bytes: textBytes("notifications.topic.0") }],
      }),
      false,
    ],
    [
      "a manifest body",
      encodeEnvoyContextManifest({
        change: DISPATCH_CHANGE,
        kind: "unfollow",
        topics: [{ t: "f".repeat(64), f: false }],
        parts: 0,
      }),
      false,
    ],
    [
      "a session asker whose sid of 1,905 bytes is a double quote throughout, every byte escaped, at 136,840 bytes",
      paddedWidest(room),
      true,
      widest,
    ],
    ["that request one byte longer", paddedWidest(room + 1), false],
    ["a request of long topics written plainly", plain, true],
    ["the same request with each topic byte in a six-byte escape", escaped, false],
  ];
  for (const [name, body, accepted, encoded] of requests) {
    const decode = () => decodeCatchup("CatchupDispatchUnfollowRequest", wireText(body, name));
    if (accepted) {
      expect({ name, text: encodeCatchup("CatchupDispatchUnfollowRequest", decode()) }).toEqual({
        name,
        text: encoded ?? wireText(body, name),
      });
    } else {
      expect(decode, name).toThrow();
    }
  }
  const refusalAnswer = (retryAfterMs: number) =>
    JSON.stringify({
      request_id: DISPATCH_REQUEST_ID,
      refusal: { code: "transfer_pending", retry_after_ms: retryAfterMs },
    });
  const answers: [string, string, boolean][] = [
    ["contexts 0 and no seq", dispatchResult({ contexts: 0 }), true],
    ["contexts 0 and a seq", dispatchResult({ contexts: 0, seq: 7 }), false],
    ["a seq of 0", dispatchResult({ contexts: 2, seq: 0 }), false],
    ["contexts above 0 and no seq", dispatchResult({ contexts: 2 }), true],
    ["a refusal answer of exactly 120 bytes", refusalAnswer(10 ** 14), true],
    ["a refusal answer of 121 bytes", refusalAnswer(10 ** 15), false],
  ];
  expect([refusalAnswer(10 ** 14).length, refusalAnswer(10 ** 15).length]).toEqual([
    CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
    CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES + 1,
  ]);
  for (const [name, text, accepted] of answers) {
    const decode = () => decodeCatchup("CatchupDispatchUnfollowAnswer", text);
    if (accepted) {
      expect({ name, text: encodeCatchup("CatchupDispatchUnfollowAnswer", decode()) }).toEqual({
        name,
        text,
      });
    } else {
      expect(decode, name).toThrow();
    }
  }

  const largest: CatchupDispatchUnfollowRequest = {
    request_id: DISPATCH_REQUEST_ID,
    sid: quotedSid,
    topics: wideTopics(CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX, CATCHUP_LIMITS.topic_bytes),
    change: DISPATCH_CHANGE,
    asker: { kind: "session", id: quotedSid },
  };
  const request = encodeCatchup("CatchupDispatchUnfollowRequest", largest);
  const byPerson = encodeCatchup("CatchupDispatchUnfollowRequest", {
    ...largest,
    asker: { kind: "person", id: '"'.repeat(CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES) },
  });
  expect(byPerson.length).toBeLessThan(request.length);
  const unescaped = CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX * "notifications.".length;
  expect([
    CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES - request.length,
    PERSON_REQUEST_MAX_BYTES - byPerson.length,
  ]).toEqual([unescaped, unescaped]);
  const result = encodeCatchup("CatchupDispatchUnfollowAnswer", {
    request_id: DISPATCH_REQUEST_ID,
    result: { change: DISPATCH_CHANGE, contexts: JSON_SEQUENCE_MAX, seq: JSON_SEQUENCE_MAX },
  });
  expect(result.length).toBeLessThanOrEqual(CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES);
  const refusal = encodeCatchup("CatchupDispatchUnfollowAnswer", {
    request_id: DISPATCH_REQUEST_ID,
    refusal: { code: "unavailable", retry_after_ms: JSON_SEQUENCE_MAX },
  });
  expect(refusal.length).toBeLessThanOrEqual(CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES);
  for (const [type, text, marker, max] of [
    [
      "CatchupDispatchUnfollowRequest",
      request,
      ',"change"',
      CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
    ],
    [
      "CatchupDispatchUnfollowAnswer",
      result,
      ',"result"',
      CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
    ],
    [
      "CatchupDispatchUnfollowAnswer",
      refusal,
      ',"refusal"',
      CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
    ],
  ] as const) {
    const padded = (spaces: number) =>
      text.replace(marker, `,${" ".repeat(spaces)}${marker.slice(1)}`);
    const room = max - text.length;
    expect(decodeCatchup(type, padded(room))).toEqual(decodeCatchup(type, text));
    expect(() => decodeCatchup(type, padded(room + 1)), type).toThrow();
  }
  expect([
    CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
    CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
    CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
  ]).toEqual([136840, 163, 120]);
});

// The bounds Dispatch's removal holds a sid to, as listenerwire's
// TestValidCatchupDispatchSessionIDRefusesEachBound holds ValidCatchupDispatchSessionID to them: a
// session id that fails the native session-id rule is taken up to 1,905 UTF-8 bytes, and an empty
// one, one byte more, a control character and a lone surrogate, which has no UTF-8 encoding, are
// refused.
test("isCatchupDispatchSessionId takes a sid within Dispatch's bounds and refuses each bound", () => {
  const rows: [string, string, boolean][] = [
    ["a native session id", "ses_a", true],
    ["a native session id of 1,905 bytes", "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES), true],
    ["1,905 double quotes", '"'.repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES), true],
    ["one that holds *", "ses*a", true],
    ["one that holds >", "ses>a", true],
    ["one that holds .", "ses.a", true],
    ["one that holds :", "legion-daemon:INFRA", true],
    ["1,905 bytes of characters past ASCII", `${"é".repeat(952)}s`, true],
    ["an empty one", "", false],
    ["1,906 bytes", "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1), false],
    ["1,906 bytes of characters past ASCII", "é".repeat(953), false],
    ["a C0 control character", "ses\u0001a", false],
    ["DEL", "ses\u007fa", false],
    ["a C1 control character", "ses\u0085a", false],
    ["a lone surrogate", "ses\ud800a", false],
  ];
  for (const [name, sid, valid] of rows) {
    expect({ name, valid: isCatchupDispatchSessionId(sid) }).toEqual({ name, valid });
  }
});

// Dispatch's followers read answers one page of at most CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES,
// the bound of a part request body, as listenerwire's
// TestTheLargestDispatchFollowsPageEncodesAtItsStatedBytes measures it: a page of followers each at
// the native session-id bound and following both forms of a topic, each of CATCHUP_LIMITS.topic_bytes
// with every byte past `notifications.` one JSON writes as two, with a cursor at its last sid, holds
// as many as fit, so one follower more is refused; the decoder takes that page padded to exactly the
// maximum and refuses one byte more, and a follower of CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX such
// topics fits a page alone.
test("the largest page of Dispatch's followers read encodes within its stated bytes", () => {
  expect([CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES, ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES]).toEqual(
    [524288, 524288]
  );
  const forms = wideTopics(2, CATCHUP_LIMITS.topic_bytes);
  const sidOf = (i: number) =>
    `${i.toString().padStart(5, "0")}${"s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES - 5)}`;
  const page = (n: number): CatchupDispatchFollowsAnswer => ({
    request_id: DISPATCH_REQUEST_ID,
    result: {
      followers: Array.from({ length: n }, (_, i) => ({
        sid: sidOf(i),
        removable: false,
        topics: forms,
        more: 0,
      })),
      cursor: sidOf(n - 1),
    },
  });
  const one = encodeCatchup("CatchupDispatchFollowsAnswer", page(1)).length;
  const follower = encodeCatchup("CatchupDispatchFollowsAnswer", page(2)).length - one;
  const n = 1 + Math.floor((CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES - one) / follower);
  const largest = encodeCatchup("CatchupDispatchFollowsAnswer", page(n));
  expect(largest.length).toBeLessThanOrEqual(CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES);
  expect(() => encodeCatchup("CatchupDispatchFollowsAnswer", page(n + 1))).toThrow();
  const room = CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES - largest.length;
  const padded = (spaces: number) => largest.replace(',"cursor"', `,${" ".repeat(spaces)}"cursor"`);
  expect(decodeCatchup("CatchupDispatchFollowsAnswer", padded(room))).toEqual(
    decodeCatchup("CatchupDispatchFollowsAnswer", largest)
  );
  expect(() => decodeCatchup("CatchupDispatchFollowsAnswer", padded(room + 1))).toThrow();
  const widest = {
    sid: sidOf(0),
    removable: false,
    topics: wideTopics(CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX, CATCHUP_LIMITS.topic_bytes),
    more: JSON_SEQUENCE_MAX,
  };
  expect(
    encodeCatchup("CatchupDispatchFollowsAnswer", {
      request_id: DISPATCH_REQUEST_ID,
      result: { followers: [widest], cursor: widest.sid },
    }).length
  ).toBeLessThanOrEqual(CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES);
});

// The change id a context's commit of Dispatch's removal takes: the first 16 bytes of SHA-256 over
// the domain tag, Dispatch's change id and the context id, each as its byte length (an unsigned
// 64-bit big-endian integer) and its bytes, as 32 lowercase hexadecimal characters, the form of a
// change id. Each committed row of CatchupDispatchUnfollowRequest.json, which the Go twin's
// TestTheDispatchUnfollowChangeIDIsItsTwinsDigest runs too, is that digest, and differs from the
// digest without the tag; each refused row is refused.
test("the derived change id of Dispatch's removal matches its Go twin", () => {
  const rows = (vectors("CatchupDispatchUnfollowRequest").builders ?? []).filter(
    (row) => row.fn === "CatchupDispatchUnfollowChangeID"
  );
  expect(rows.some((row) => row.want !== null)).toBe(true);
  expect(rows.some((row) => row.want === null)).toBe(true);
  const digest = (...parts: string[]) => {
    const bytes = parts.flatMap((part) => {
      const text = textBytes(part);
      const length = new Uint8Array(8);
      new DataView(length.buffer).setBigUint64(0, BigInt(text.length));
      return [...length, ...text];
    });
    return sha256Hex(new Uint8Array(bytes)).slice(0, 32);
  };
  for (const { args, want } of rows) {
    const [change = "", ctx = ""] = args;
    if (want === null) {
      expect(() => catchupDispatchUnfollowChangeId(change, ctx), args.join(", ")).toThrow();
      continue;
    }
    expect(catchupDispatchUnfollowChangeId(change, ctx)).toBe(want);
    expect(want).toBe(digest(CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG, change, ctx));
    expect(want).not.toBe(digest(change, ctx));
    expect(isRandomId(want)).toBe(true);
  }
});

test("the largest predecessor progress encodes in CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES, and a ninth range and progress past sent_through are refused", () => {
  const progress = JSON_SEQUENCE_MAX - 3 * CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX - 1;
  const longest = {
    mailbox_stream_id: "m".repeat(STREAM_ID_MAX_BYTES),
    progress,
    sent_through: JSON_SEQUENCE_MAX,
    unsent: Array.from({ length: CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX }, (_, i) => ({
      first: progress + 1 + 3 * i,
      last: progress + 2 + 3 * i,
    })),
  };
  expect(encodeCatchup("CatchupPredecessorProgress", longest)).toHaveLength(
    CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES
  );
  expect(() =>
    encodeCatchup("CatchupPredecessorProgress", {
      ...longest,
      unsent: [...longest.unsent, { first: JSON_SEQUENCE_MAX, last: JSON_SEQUENCE_MAX }],
    })
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupPredecessorProgress", {
      ...longest,
      progress: JSON_SEQUENCE_MAX,
      sent_through: JSON_SEQUENCE_MAX - 1,
      unsent: [],
    })
  ).toThrow();
});

test("an authority past one part spans parts of CATCHUP_AUTHORITY_PART_MAX_BYTES, the last one shorter", () => {
  const sid = "ses_a";
  const authority: CatchupAuthority = {
    scope: "s".repeat(2 * CATCHUP_AUTHORITY_PART_MAX_BYTES + 1000),
    read_only: false,
    projects: ["INFRA", "LEGION"],
  };
  const ctx = contextId(sid, authority.scope, authority.read_only, authority.projects);
  const parts = encodeCatchupAuthorityParts(sid, authority);
  expect(parts.map((part) => part.length)).toEqual([
    CATCHUP_AUTHORITY_PART_MAX_BYTES,
    CATCHUP_AUTHORITY_PART_MAX_BYTES,
    1000 + `["envoy-context-v1","${sid}","",false,["INFRA","LEGION"]]`.length,
  ]);
  expect(decodeCatchupAuthorityParts(sid, ctx, parts)).toEqual(authority);
  expect(() => decodeCatchupAuthorityParts(sid, ctx, [...parts].reverse())).toThrow();

  // One part one byte past the bound is refused, though its bytes are the authority's.
  const overhead = `["envoy-context-v1","${sid}","",false,[]]`.length;
  const wide: CatchupAuthority = {
    scope: "s".repeat(CATCHUP_AUTHORITY_PART_MAX_BYTES + 1 - overhead),
    read_only: false,
    projects: [],
  };
  const wideCtx = contextId(sid, wide.scope, wide.read_only, wide.projects);
  const [head = new Uint8Array(), tail = new Uint8Array()] = encodeCatchupAuthorityParts(sid, wide);
  expect([head.length, tail.length]).toEqual([CATCHUP_AUTHORITY_PART_MAX_BYTES, 1]);
  expect(decodeCatchupAuthorityParts(sid, wideCtx, [head, tail])).toEqual(wide);
  const whole = new Uint8Array([...head, ...tail]);
  expect(() => decodeCatchupAuthorityParts(sid, wideCtx, [whole])).toThrow();

  // A full part followed by an empty one is refused, though their bytes are the authority's.
  const full: CatchupAuthority = {
    scope: "s".repeat(CATCHUP_AUTHORITY_PART_MAX_BYTES - overhead),
    read_only: false,
    projects: [],
  };
  const fullCtx = contextId(sid, full.scope, full.read_only, full.projects);
  const fullParts = encodeCatchupAuthorityParts(sid, full);
  expect(fullParts.map((part) => part.length)).toEqual([CATCHUP_AUTHORITY_PART_MAX_BYTES]);
  expect(() =>
    decodeCatchupAuthorityParts(sid, fullCtx, [...fullParts, new Uint8Array()])
  ).toThrow();
});

// Spec v51 states the sender budget's sizes: an entry in at most 137 bytes and a separating comma,
// the record's own fields in at most 50, so 7,000 entries, the most a record holds at the largest
// burst and rate, in 966,050 bytes. The largest legal entry, open, open and marked reused, and
// charged, and the largest record, each open entry marked reused with its made time kept, encode
// within them, a list one entry past the most is refused, and so is an encoding one byte past the
// record's bound.
test("the largest budget record encodes within v51's sizes, and one past a bound is refused", () => {
  const entry = (n: number): CatchupBudgetEntry => ({
    k: n.toString(16).padStart(64, "0"),
    i: "f".repeat(32),
    ...(n < CATCHUP_SENDER_BURST_MAX ? { r: JSON_SEQUENCE_MAX } : { c: JSON_SEQUENCE_MAX }),
  });
  const empty: CatchupBudgetRecord = { b: CATCHUP_SENDER_BURST_MAX, t: JSON_SEQUENCE_MAX, e: [] };
  const fields = encodeCatchup("CatchupBudgetRecord", empty).length;
  expect(fields).toBeLessThanOrEqual(CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES);
  const open: CatchupBudgetEntry = { k: entry(0).k, i: entry(0).i, o: JSON_SEQUENCE_MAX };
  for (const e of [open, entry(0), entry(CATCHUP_SENDER_BURST_MAX)]) {
    const one = encodeCatchup("CatchupBudgetRecord", { ...empty, e: [e] }).length;
    expect(one - fields).toBeLessThanOrEqual(CATCHUP_BUDGET_ENTRY_MAX_BYTES);
  }
  const entries = Array.from({ length: CATCHUP_BUDGET_ENTRIES_MAX }, (_, n) => entry(n));
  const largest = encodeCatchup("CatchupBudgetRecord", { ...empty, e: entries });
  expect(largest.length).toBeLessThanOrEqual(CATCHUP_BUDGET_RECORD_MAX_BYTES);
  expect(CATCHUP_BUDGET_RECORD_MAX_BYTES).toBe(966050);
  expect(() =>
    encodeCatchup("CatchupBudgetRecord", {
      ...empty,
      e: [...entries, entry(CATCHUP_BUDGET_ENTRIES_MAX)],
    })
  ).toThrow();
  const padded = (spaces: number) => largest.replace(',"e"', `,${" ".repeat(spaces)}"e"`);
  const room = CATCHUP_BUDGET_RECORD_MAX_BYTES - largest.length;
  expect(decodeCatchup("CatchupBudgetRecord", padded(room))).toEqual(
    decodeCatchup("CatchupBudgetRecord", largest)
  );
  expect(() => decodeCatchup("CatchupBudgetRecord", padded(room + 1))).toThrow();
});

// R2 states the slot record's largest legal case at a context cap of 64: 64 entries of at most 160
// bytes each with the 63 commas between them and a latch of at most 96 bytes, 16 + 64 × 160 + 63 +
// 1 + 9 + 96 + 1 = 10,426 bytes. With the real encoder the longest entry and the longest latch stay
// within their bounds, 64 longest entries with the longest latch encode in at most 10,426 bytes,
// and a record of 65 entries is refused by the encoder and, written out, by the decoder.
test("the slot record's largest case encodes in at most 10,426 bytes, and 65 entries are refused", () => {
  const slots = 64;
  const stated = 10426;
  expect({ max: CATCHUP_SLOTS_MAX, bytes: CATCHUP_SLOT_RECORD_MAX_BYTES }).toEqual({
    max: slots,
    bytes: stated,
  });
  expect(
    '{"v":1,"slots":['.length +
      slots * CATCHUP_SLOT_ENTRY_MAX_BYTES +
      slots -
      1 +
      "]".length +
      ',"latch":'.length +
      CATCHUP_SLOT_LATCH_MAX_BYTES +
      "}".length
  ).toBe(stated);
  const entry = (n: number): CatchupSlot => ({
    ctx: n.toString(16).padStart(64, "0"),
    change: "f".repeat(32),
  });
  const latch = { transfer: "f".repeat(32), place: JSON_SEQUENCE_MAX };
  const empty: CatchupSlotRecord = { slots: [] };
  const emptyBytes = encodeCatchup("CatchupSlotRecord", empty).length;
  expect(
    encodeCatchup("CatchupSlotRecord", { slots: [entry(0)] }).length - emptyBytes
  ).toBeLessThanOrEqual(CATCHUP_SLOT_ENTRY_MAX_BYTES);
  expect(
    encodeCatchup("CatchupSlotRecord", { ...empty, latch }).length - emptyBytes - ',"latch":'.length
  ).toBeLessThanOrEqual(CATCHUP_SLOT_LATCH_MAX_BYTES);
  const entries = Array.from({ length: slots }, (_, n) => entry(n));
  const largest = encodeCatchup("CatchupSlotRecord", { slots: entries, latch });
  expect(largest.length).toBeLessThanOrEqual(stated);
  expect(decodeCatchup("CatchupSlotRecord", largest)).toEqual({ slots: entries, latch });
  const padded = (spaces: number) => largest.replace(',"slots"', `,${" ".repeat(spaces)}"slots"`);
  const room = stated - largest.length;
  expect(decodeCatchup("CatchupSlotRecord", padded(room))).toEqual({ slots: entries, latch });
  expect(() => decodeCatchup("CatchupSlotRecord", padded(room + 1))).toThrow();
  expect(() =>
    encodeCatchup("CatchupSlotRecord", { slots: [...entries, entry(slots)], latch })
  ).toThrow();
  const extra = entry(slots);
  const written = largest.replace(
    '],"latch"',
    `,{"ctx":"${extra.ctx}","change":"${extra.change}"}],"latch"`
  );
  expect(written.length).toBeLessThanOrEqual(stated);
  expect(() => decodeCatchup("CatchupSlotRecord", written)).toThrow();
});

/** The text Go's json.Marshal writes for value: JSON.stringify's, but with each of `<`, `>`, `&`,
 *  U+2028 and U+2029 written as a six-byte `\u` escape. */
function goJSON(value: unknown): string {
  return JSON.stringify(value).replace(
    /[<>&\u2028\u2029]/g,
    (character) => `\\u${character.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

// A dead letter's record, its notice's payload and the notice's envelope with every field at its
// bound encode at their stated maxima, each below ENVOY_NOTIFICATIONS' source limit floor, and a
// record or a payload one byte past its maximum is refused. The mailbox subject is the longest
// session mailbox. The record and the payload are largest with a quote at each byte of every other
// subject and of the detail, which JSON writes as two bytes; the envelope, which Go's json.Marshal
// writes, with a `<` there and a control character at each of the 256 bytes of source_event_id,
// each of which it writes as six.
test("the largest dead-letter record, notice payload and notice envelope encode at their stated bytes", () => {
  const sid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const ctx = "c".repeat(64);
  const digest = "d".repeat(64);
  const reason = "r".repeat(CATCHUP_LIMITS.reason_bytes);
  const quotes = '"'.repeat(SUBJECT_MAX_BYTES);
  const payload = {
    recipient_session_id: sid,
    recipient_context_id: ctx,
    mailbox_subject: sessionMailboxSubject(sid, ctx),
    mailbox_seq: JSON_SEQUENCE_MAX,
    publication_digest: digest,
    origin_subject: quotes,
    reason,
    detail: '"'.repeat(CATCHUP_LIMITS.detail_bytes),
  };
  const record = {
    ...payload,
    mailbox_stream_id: "m".repeat(STREAM_ID_MAX_BYTES),
    origin_project: "PROJECTKEY",
    notice_subject: quotes,
    notice_nonce: "f".repeat(32),
  };
  const largestRecord = encodeCatchup("CatchupDeadLetterRecord", record);
  expect(largestRecord.length).toBe(CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES);
  expect(() =>
    decodeCatchup(
      "CatchupDeadLetterRecord",
      largestRecord.replace(',"mailbox_seq"', ', "mailbox_seq"')
    )
  ).toThrow();
  const largestPayload = encodeCatchup("CatchupDeadLetterNotice", payload);
  expect(largestPayload.length).toBe(CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES);
  expect(() =>
    decodeCatchup(
      "CatchupDeadLetterNotice",
      largestPayload.replace(',"mailbox_seq"', ', "mailbox_seq"')
    )
  ).toThrow();

  const angles = "<".repeat(SUBJECT_MAX_BYTES);
  const largestEnvelope = goJSON({
    event_id: "e".repeat(32),
    source: CATCHUP_DEAD_LETTER_NOTICE_SOURCE,
    source_event_id: "\u0001".repeat(CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES),
    topic: angles,
    dedupe_key: catchupDeadLetterDedupeKey(sid, ctx, digest),
    issued_at: JSON_SEQUENCE_MAX,
    payload_summary: `Session ${sid} refused your message for good: ${reason}.`,
    payload: encodeCatchup("CatchupDeadLetterNotice", {
      ...payload,
      origin_subject: angles,
      detail: "<".repeat(CATCHUP_LIMITS.detail_bytes),
    }),
    trace_id: "f".repeat(32),
  });
  expect(largestEnvelope.length).toBe(CATCHUP_DEAD_LETTER_NOTICE_ENVELOPE_MAX_BYTES);
  for (const encoded of [largestRecord, largestPayload, largestEnvelope]) {
    expect(encoded.length).toBeLessThan(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES);
  }
});

/** `n` project keys of PROJECT_KEY_PATTERN's longest form, ten characters, in ascending order. */
function longestProjects(n: number): string[] {
  return Array.from({ length: n }, (_, i) => `P${i.toString(36).toUpperCase().padStart(9, "0")}`);
}

/** `n` repository names of 100 characters, in ascending order, that a subject writes alike: the
 *  bits of each one's index choose `.` or `_` at its odd positions. */
function sharedKeyNames(n: number): string[] {
  const bits = Math.ceil(Math.log2(n));
  return Array.from({ length: n }, (_, i) => {
    const characters = Array.from({ length: 100 }, () => "n");
    for (let b = 0; b < bits; b++) characters[1 + 2 * b] = (i >> (bits - 1 - b)) & 1 ? "_" : ".";
    return characters.join("");
  }).sort();
}

// The repositories of one authority record share one key, so ENVOY_NOTIFICATIONS' floor of
// 87,791 bytes bounds the record and the index only through the counts the decoders refuse past.
// The largest legal record, a predecessor at JSON_SEQUENCE_MAX and 16 repositories of one key with
// owner and name at their longest, 256 projects of ten characters among them, encodes in 6,194
// bytes, below that floor, and the largest legal index, 400 keys of 140 bytes with sequences of 16
// digits, in 69,623 bytes; one repository, project or key more is refused, and so are repositories
// of two keys. A pass record with both sequences and its covered sequence at JSON_SEQUENCE_MAX,
// both identities at STREAM_ID_MAX_BYTES and a covered time with nine fraction digits encodes in
// 359 bytes with no project, and each longest project line, both revisions at JSON_SEQUENCE_MAX
// and refused_added at 400, adds 206 bytes and a comma between lines; a pass lists at most 256
// projects, so the largest legal pass encodes in 53,350 bytes and one line more is refused.
// A validation record's header line at the largest sequence it can name, one below the largest
// sequence, is 50 bytes.
test("the largest authority record and authority index encode below ENVOY_NOTIFICATIONS' floor", () => {
  const owner = "o".repeat(39);
  const record = (repositories: number, projects: number): CatchupRepositoryAuthorityRecord => ({
    predecessor_seq: JSON_SEQUENCE_MAX,
    repositories: sharedKeyNames(repositories).map((repo) => ({
      owner,
      repo,
      projects: longestProjects(projects),
    })),
  });
  const perRepository = CATCHUP_AUTHORITY_PROJECTS_MAX / CATCHUP_AUTHORITY_REPOSITORIES_MAX;
  const largest = encodeCatchup(
    "CatchupRepositoryAuthorityRecord",
    record(CATCHUP_AUTHORITY_REPOSITORIES_MAX, perRepository)
  );
  expect(largest.length).toBe(6194);
  expect(largest.length).toBeLessThan(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES);
  expect(decodeCatchup("CatchupRepositoryAuthorityRecord", largest)).toEqual(
    record(CATCHUP_AUTHORITY_REPOSITORIES_MAX, perRepository)
  );
  expect(() =>
    encodeCatchup(
      "CatchupRepositoryAuthorityRecord",
      record(CATCHUP_AUTHORITY_REPOSITORIES_MAX + 1, 1)
    )
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupRepositoryAuthorityRecord", record(1, CATCHUP_AUTHORITY_PROJECTS_MAX + 1))
  ).toThrow();
  const [first = "", second = ""] = sharedKeyNames(2);
  expect(() =>
    encodeCatchup("CatchupRepositoryAuthorityRecord", {
      predecessor_seq: 0,
      repositories: [
        { owner, repo: first, projects: longestProjects(129) },
        { owner, repo: second, projects: longestProjects(128) },
      ],
    })
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupRepositoryAuthorityRecord", {
      predecessor_seq: 0,
      repositories: [
        { owner: "acme", repo: "site_io", projects: ["INFRA"] },
        { owner: "acme", repo: "web", projects: ["INFRA"] },
      ],
    })
  ).toThrow();

  const index = (n: number): CatchupAuthorityIndex => ({
    keys: Array.from({ length: n }, (_, i) => ({
      key: `${owner}.k${i.toString(36).padStart(99, "0")}`,
      seq: JSON_SEQUENCE_MAX,
    })),
  });
  const largestIndex = encodeCatchup(
    "CatchupAuthorityIndex",
    index(CATCHUP_AUTHORITY_INDEX_KEYS_MAX)
  );
  expect(index(1).keys[0]?.key.length).toBe(140);
  expect(largestIndex.length).toBe(69623);
  expect(largestIndex.length).toBeLessThan(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES);
  expect(() =>
    encodeCatchup("CatchupAuthorityIndex", index(CATCHUP_AUTHORITY_INDEX_KEYS_MAX + 1))
  ).toThrow();
  expect([
    CATCHUP_AUTHORITY_REPOSITORIES_MAX,
    CATCHUP_AUTHORITY_PROJECTS_MAX,
    CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
    NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
  ]).toEqual([16, 256, 400, 87791]);

  const pass = (n: number): CatchupPassRecord => ({
    predecessor_seq: JSON_SEQUENCE_MAX,
    authority_index_seq: JSON_SEQUENCE_MAX,
    control_stream_id: "c".repeat(STREAM_ID_MAX_BYTES),
    notifications_stream_id: "n".repeat(STREAM_ID_MAX_BYTES),
    covered_seq: JSON_SEQUENCE_MAX,
    covered_at: "2026-12-21T09:30:00.123456789Z",
    projects: longestProjects(n).map((project) => ({
      project,
      outcome: "failed",
      last_succeeded_seq: JSON_SEQUENCE_MAX,
      visibility: "private",
      visibility_revision: JSON_SEQUENCE_MAX,
      fanout_applied_revision: JSON_SEQUENCE_MAX,
      refused_added: CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
    })),
  });
  for (const [n, size] of [
    [0, 359],
    [1, 565],
    [2, 772],
    [CATCHUP_AUTHORITY_PROJECTS_MAX, 53350],
  ] as const) {
    const value = pass(n);
    const encoded = encodeCatchup("CatchupPassRecord", value);
    expect(encoded.length).toBe(size);
    expect(decodeCatchup("CatchupPassRecord", encoded)).toEqual(value);
  }
  const over = pass(CATCHUP_AUTHORITY_PROJECTS_MAX + 1);
  expect(() => encodeCatchup("CatchupPassRecord", over)).toThrow();
  expect(() =>
    decodeCatchup("CatchupPassRecord", JSON.stringify({ protocol: 5, ...over }))
  ).toThrow();

  const validationLine =
    headerBlockBytes([[CATCHUP_AUTHORITY_VALIDATION_HEADER, formatSequence(SEQUENCE_MAX - 1n)]]) -
    headerBlockBytes([]);
  expect(validationLine).toBe(50);
});

interface AuthorityChainRow {
  name: string;
  type: CatchupChainedTypeName;
  seq: number;
  validation: string[];
  body: string;
  want: { validation: boolean; names: number } | null;
}

// The committed messages of an authority subject and of the pass subject,
// testdata/catchup/CatchupAuthorityChain.json, which listenerwire/catchup_live_test.go runs too:
// each valid one is a validation record or a record, as its row says, and names the sequence its
// row gives, a record the one decodeCatchup reads from its body; each refused one is refused.
test("every committed authority chain message names its row's sequence, and each refused one is refused", () => {
  const file = JSON.parse(
    readFileSync(
      path.join(
        import.meta.dir,
        "../../envoy/listenerwire/testdata/catchup/CatchupAuthorityChain.json"
      ),
      "utf8"
    )
  ) as { type: string; rows: AuthorityChainRow[] };
  expect(file.type).toBe("CatchupAuthorityChain");
  expect(file.rows.some((row) => row.want === null)).toBe(true);
  expect(file.rows.some((row) => row.want !== null)).toBe(true);
  for (const { name, type, seq, validation, body, want } of file.rows) {
    const decode = () => decodeCatchupChained(type, BigInt(seq), validation, body);
    if (want === null) {
      expect(decode, name).toThrow();
      continue;
    }
    const link = decode();
    expect({ name, validation: link.validation, names: link.names }).toEqual({
      name,
      validation: want.validation,
      names: BigInt(want.names),
    });
    if (!link.validation) expect(link.record).toEqual(decodeCatchup(type, body));
  }
});

interface CopyPassPair {
  name: string;
  copy: { seq: number; body: string };
  pass: { seq: number; body: string };
}

// Fan-out stores each pass first as its leading copy on ENVOY_CONTROL's pass subject, then as the
// pass record in ENVOY_NOTIFICATIONS, and the two carry the same decided fields byte for byte and
// differ only in predecessor_seq, each naming the message before it on its own stream's pass
// subject. Each committed pair's two bodies hold the same fields with the same values but
// predecessor_seq, which differs, and decodeCatchupChained reads each at its own sequence as a
// record equal to the other's but for predecessor_seq. listenerwire/catchup_live_test.go runs the
// same pairs.
test("a leading copy and its pass record decode to the same decided fields", () => {
  const file = JSON.parse(
    readFileSync(
      path.join(
        import.meta.dir,
        "../../envoy/listenerwire/testdata/catchup/CatchupAuthorityChain.json"
      ),
      "utf8"
    )
  ) as { pairs?: CopyPassPair[] };
  const pairs = file.pairs ?? [];
  expect(pairs.length).toBeGreaterThan(0);
  for (const { name, copy, pass } of pairs) {
    const [copyFields, passFields] = [copy, pass].map(
      (message) => JSON.parse(message.body) as Record<string, unknown>
    );
    const fieldNames = Object.keys(copyFields ?? {}).sort();
    expect({ name, fields: Object.keys(passFields ?? {}).sort() }).toEqual({
      name,
      fields: fieldNames,
    });
    for (const field of fieldNames) {
      const same = JSON.stringify(copyFields?.[field]) === JSON.stringify(passFields?.[field]);
      expect({ name, field, same }).toEqual({ name, field, same: field !== "predecessor_seq" });
    }
    const [copyLink, passLink] = [copy, pass].map((message) =>
      decodeCatchupChained("CatchupPassRecord", BigInt(message.seq), [], message.body)
    );
    if (copyLink?.validation !== false || passLink?.validation !== false) {
      throw new Error(`${name}: a message of the pair reads as a validation record`);
    }
    expect(copyLink.record.predecessor_seq).not.toBe(passLink.record.predecessor_seq);
    expect({ name, decided: { ...copyLink.record, predecessor_seq: 0 } }).toEqual({
      name,
      decided: { ...passLink.record, predecessor_seq: 0 },
    });
  }
});

test("a context hold encodes within its stated bytes", () => {
  const raw = encodeCatchup("CatchupContextHold", { r: "ffffffffffffffff", a: "ffffffffffffffff" });
  expect(raw).toBe('{"r":"ffffffffffffffff","a":"ffffffffffffffff"}');
  expect(utf8Bytes(raw)).toBe(47);
  const file = vectors<VectorRow>("CatchupContextHold");
  for (const row of file.valid) {
    expect(
      encodeCatchup("CatchupContextHold", decodeCatchup("CatchupContextHold", row.value))
    ).toBe(row.encoded ?? row.value);
  }
  for (const row of file.refused) {
    expect(() => decodeCatchup("CatchupContextHold", row.value), row.name).toThrow();
  }
});

test("a context byte budget encodes within its stated bytes", () => {
  expect(
    utf8Bytes(
      encodeCatchup("CatchupContextByteBudget", {
        b: 20157440,
        t: 9999999999999,
        n: "ffffffffffffffff",
      })
    )
  ).toBe(55);
  expect(
    utf8Bytes(
      encodeCatchup("CatchupContextByteBudget", {
        b: -264448,
        t: 9999999999999,
        n: "ffffffffffffffff",
      })
    )
  ).toBe(54);
  const file = vectors<VectorRow>("CatchupContextByteBudget");
  for (const row of file.valid) {
    expect(
      encodeCatchup(
        "CatchupContextByteBudget",
        decodeCatchup("CatchupContextByteBudget", row.value)
      )
    ).toBe(row.encoded ?? row.value);
  }
  for (const row of file.refused) {
    expect(() => decodeCatchup("CatchupContextByteBudget", row.value), row.name).toThrow();
  }
});

// A texts request takes 1 and 64 distinct digests. The largest texts answer is 64 texts of
// CATCHUP_LIMITS.topic_bytes, each JSON-escaped to twice its bytes, which encodes below NATS's
// 1 MiB payload and decodes against its request; a result of 64 texts and 64 missing digests, the
// most each list holds, which no request's decoder takes, stays below it too. A request of 0
// digests, of 65 or of one digest twice is refused, and so is an empty texts or a result with
// neither list. listenerwire/catchup_live_test.go builds the same requests and answers.
test("texts requests are bounded and the largest texts answer fits one message", () => {
  const texts = Array.from({ length: CATCHUP_TEXTS_DIGESTS_MAX }, (_, i) => {
    const prefix = `notifications.${i.toString().padStart(2, "0")}`;
    return prefix + '"'.repeat(CATCHUP_LIMITS.topic_bytes - prefix.length);
  });
  const digests = texts.map(envoyTopicDigest);
  const request_id = "f".repeat(32);
  const one = encodeCatchup("CatchupTextsRequest", { request_id, digests: digests.slice(0, 1) });
  expect(decodeCatchup("CatchupTextsRequest", one).digests).toEqual(digests.slice(0, 1));
  const request = decodeCatchup(
    "CatchupTextsRequest",
    encodeCatchup("CatchupTextsRequest", { request_id, digests })
  );
  expect(request.digests).toEqual(digests);
  expect(() => encodeCatchup("CatchupTextsRequest", { request_id, digests: [] })).toThrow();
  const answer = encodeCatchup("CatchupTextsAnswer", { request_id, result: { texts } });
  expect(utf8Bytes(answer)).toBeLessThan(1 << 20);
  expect(decodeCatchupTextsAnswer(answer, request)).toEqual({ request_id, result: { texts } });
  const gone = encodeCatchup("CatchupTextsAnswer", { request_id, result: { missing: digests } });
  expect(decodeCatchupTextsAnswer(gone, request)).toEqual({
    request_id,
    result: { missing: digests },
  });
  const both = encodeCatchup("CatchupTextsAnswer", {
    request_id,
    result: { texts, missing: digests },
  });
  expect(utf8Bytes(both)).toBeLessThan(1 << 20);
  expect(() => decodeCatchupTextsAnswer(both, request)).toThrow();
  expect(() =>
    encodeCatchup("CatchupTextsRequest", { request_id, digests: [...digests, "f".repeat(64)] })
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupTextsRequest", {
      request_id,
      digests: [...digests.slice(0, 1), ...digests.slice(0, 1)],
    })
  ).toThrow();
  expect(() =>
    encodeCatchup("CatchupTextsAnswer", { request_id, result: { texts: [] } })
  ).toThrow();
  expect(() => encodeCatchup("CatchupTextsAnswer", { request_id, result: {} })).toThrow();
});

/** A texts answer of testdata/catchup/CatchupTextsAnswer.json paired with the request it answers,
 *  and for a refused one the end of its refusal where the row names it. */
interface TextsAnswerRow {
  name: string;
  request: string;
  value: string;
  reason?: string;
}

// The texts answers paired with their requests, which listenerwire/catchup_live_test.go runs too:
// each valid one decodes against its request, as text and as bytes, to the value decodeCatchup
// reads, and they hold a result of texts alone, one of missing alone and one of both; each refused
// one is refused, for its reason where its row names one: an empty texts, an empty missing,
// neither, a missing digest the request did not name, a text or a missing digest not at its place,
// a digest answered twice or not at all, and another request's answer.
test("every texts answer vector decodes against the request it answers", () => {
  const file = vectors("CatchupTextsAnswer") as Vectors & {
    answers: TextsAnswerRow[];
    answer_refusals: TextsAnswerRow[];
  };
  const forms = new Set<string>();
  for (const row of file.answers) {
    const request = decodeCatchup("CatchupTextsRequest", row.request);
    const want = decodeCatchup("CatchupTextsAnswer", row.value);
    expect({ name: row.name, answer: decodeCatchupTextsAnswer(row.value, request) }).toEqual({
      name: row.name,
      answer: want,
    });
    expect(decodeCatchupTextsAnswer(textBytes(row.value), request)).toEqual(want);
    if ("result" in want) {
      forms.add(`texts ${"texts" in want.result}, missing ${"missing" in want.result}`);
    }
  }
  expect([...forms].sort()).toEqual([
    "texts false, missing true",
    "texts true, missing false",
    "texts true, missing true",
  ]);
  expect(file.answer_refusals.length).toBeGreaterThanOrEqual(10);
  for (const row of file.answer_refusals) {
    const request = decodeCatchup("CatchupTextsRequest", row.request);
    let refusal: string | undefined;
    try {
      decodeCatchupTextsAnswer(row.value, request);
    } catch (error) {
      refusal = (error as Error).message;
    }
    expect({ name: row.name, refused: refusal?.endsWith(row.reason ?? "") ?? false }).toEqual({
      name: row.name,
      refused: true,
    });
  }
});
