import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  contextAuthorityKeySubject,
  contextHeadKeySubject,
  contextStagedKeySubject,
  contextTopicKeySubject,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextManifest,
  decodeEnvoyContextPartAnswer,
  decodeEnvoyContextPartRequest,
  decodeEnvoyContextRefusal,
  ENVOY_CONTEXT_CHANGE_KINDS,
  ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES,
  ENVOY_CONTEXT_MANIFEST_MAX_BYTES,
  ENVOY_CONTEXT_MANIFEST_MAX_TOPICS,
  ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES,
  ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
  ENVOY_CONTEXT_REFUSAL_MAX_BYTES,
  ENVOY_CONTEXT_REFUSALS,
  ENVOY_CONTEXT_SYNC_KEY,
  ENVOY_CONTEXT_SYNC_KEY_SUBJECT,
  type EnvoyContextManifestTopic,
  type EnvoyContextPartItem,
  type EnvoyContextPartKind,
  encodeEnvoyContextCommitAnswer,
  encodeEnvoyContextManifest,
  encodeEnvoyContextPartAnswer,
  encodeEnvoyContextPartRequest,
  encodeEnvoyContextRefusal,
  envoyContextAuthorityKey,
  envoyContextCkey,
  envoyContextHeadKey,
  envoyContextStagedKey,
  envoyContextTopicKey,
  envoyTopicDigest,
} from "./envoy-native-context-records";
import {
  JSON_SEQUENCE_MAX,
  mailboxMaxMsgSize,
  NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
  republishedFrameMaxBytes,
  serviceFrameMaxBytes,
  storedReadItemMaxBytes,
  storedReadPageBudgetBytes,
} from "./envoy-native-frames";
import {
  contextSubject,
  ENVOY_CONTEXT_SYNC_SUBJECT,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_RETIRE_PREFIX,
  retirementRequestSubject,
} from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import { NO_PROJECT, SUBJECT_MAX_BYTES } from "./subject";
import { subjectProject, subjectProjectFamilies } from "./subject-project";

// The context-record vectors, fixtures/envoy-native/context-records.json, which the Go twins run
// too (packages/envoy/listenerwire/native's context_records_vectors_test.go): the keys of a
// context's records, the topic digest, the head, sync and retirement-request subjects, the change
// codecs of the context operation and the source limit's case.

function vectors<T>(name: string): T {
  return JSON.parse(
    readFileSync(path.join(import.meta.dir, `../fixtures/envoy-native/${name}.json`), "utf8")
  ) as T;
}

interface PartKey {
  part: number;
  key: string;
  subject: string;
}

interface KeyRow {
  name: string;
  sid: string;
  ctx: string;
  ckey: string;
  head_key: string;
  head_key_subject: string;
  head_subject: string;
  topic: string;
  topic_digest: string;
  topic_key: string;
  topic_key_subject: string;
  authority: PartKey[];
  change: string;
  staged: PartKey[];
}

interface Valid {
  name: string;
  value: string;
  record: Record<string, unknown>;
}

interface Refused {
  name: string;
  value: string;
  splice?: VectorSplice;
  reason?: string;
}

interface PartRequestRow {
  name: string;
  body: string;
  record: { change: string; items: { kind: string; index: number; bytes: string }[] };
}

const records = vectors<{
  sync_key: string;
  sync_key_subject: string;
  keys: KeyRow[];
  key_refused: { name: string; sid: string; ctx: string }[];
  topic_refused: { name: string; topic: string }[];
  part_refused: { name: string; part: number }[];
  change_refused: { name: string; change: string }[];
  topic_digests: { name: string; topic: string; digest: string }[];
  subjects: { fn: string; args: (string | number)[]; want: string }[];
  subjects_refused: { fn: string; args: (string | number)[] }[];
  commit_answers: Valid[];
  commit_answer_refused: Refused[];
  part_requests: PartRequestRow[];
  part_request_refused: { name: string; body: string }[];
  manifests: Valid[];
  manifest_refused: Refused[];
  part_answers: Valid[];
  part_answer_refused: Refused[];
  refusals: Valid[];
  refusal_refused: Refused[];
  source_limit: {
    sourced_head_bytes: number;
    header_block_bytes: number;
    subject_bytes: number;
    source_limit_min_bytes: number;
  };
}>("context-records");

const budgets = vectors<{
  stages: {
    source_limit: number;
    context_cap: number;
    mailbox_max_msg_size: number;
    republished_frame_max_bytes: number;
    service_frame_max_bytes: number;
    stored_read_item_max_bytes: number;
    stored_read_page_budget_bytes: number;
  }[];
}>("budgets");

const hexBytes = (hex: string) => new Uint8Array(Buffer.from(hex, "hex"));
const hexOf = (bytes: Uint8Array) => Buffer.from(bytes).toString("hex");
const DECIMAL = /^(0|[1-9][0-9]*)$/;
const CHANGE = "5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5";
const CTX = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace";

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
test("the shared context-record vectors hold every section", () => {
  expect({
    keys: records.keys.length >= 6,
    key_refused: records.key_refused.length >= 5,
    topic_refused: records.topic_refused.length >= 3,
    part_refused: records.part_refused.length >= 3,
    change_refused: records.change_refused.length >= 3,
    topic_digests: records.topic_digests.length >= 4,
    subjects: records.subjects.length >= 5,
    subjects_refused: records.subjects_refused.length >= 4,
    commit_answers: records.commit_answers.length >= 3,
    commit_answer_refused: records.commit_answer_refused.length >= 22,
    part_requests: records.part_requests.length >= 4,
    part_request_refused: records.part_request_refused.length >= 14,
    manifests: records.manifests.length >= 4,
    manifest_refused: records.manifest_refused.length >= 15,
    part_answers: records.part_answers.length >= 2,
    part_answer_refused: records.part_answer_refused.length >= 5,
    refusals: records.refusals.length >= 9,
    refusal_refused: records.refusal_refused.length >= 7,
  }).toEqual({
    keys: true,
    key_refused: true,
    topic_refused: true,
    part_refused: true,
    change_refused: true,
    topic_digests: true,
    subjects: true,
    subjects_refused: true,
    commit_answers: true,
    commit_answer_refused: true,
    part_requests: true,
    part_request_refused: true,
    manifests: true,
    manifest_refused: true,
    part_answers: true,
    part_answer_refused: true,
    refusals: true,
    refusal_refused: true,
  });
});

// Every key of a context's records is its vector at a one-byte, a 254-byte and a bound-length
// session id: the ckey is the length-prefixed digest of envoy-context-key-v1, the session id and
// the context id, distinct for every (sid, ctx) pair, two contexts of one session among them; the
// head key names both in full and is exactly as long as the head subject; a topic-text key is 161
// bytes as a subject whatever the session id's length; and a part index is decimal with no
// leading zero.
test("each context-record key is its vector, a topic-text key 161 bytes as a subject", () => {
  for (const row of records.keys) {
    const built: KeyRow = {
      name: row.name,
      sid: row.sid,
      ctx: row.ctx,
      ckey: envoyContextCkey(row.sid, row.ctx),
      head_key: envoyContextHeadKey(row.sid, row.ctx),
      head_key_subject: contextHeadKeySubject(row.sid, row.ctx),
      head_subject: contextSubject(row.sid, row.ctx),
      topic: row.topic,
      topic_digest: envoyTopicDigest(row.topic),
      topic_key: envoyContextTopicKey(row.sid, row.ctx, row.topic_digest),
      topic_key_subject: contextTopicKeySubject(row.sid, row.ctx, row.topic_digest),
      authority: row.authority.map(({ part }) => ({
        part,
        key: envoyContextAuthorityKey(row.sid, row.ctx, part),
        subject: contextAuthorityKeySubject(row.sid, row.ctx, part),
      })),
      change: row.change,
      staged: row.staged.map(({ part }) => ({
        part,
        key: envoyContextStagedKey(row.sid, row.ctx, row.change, part),
        subject: contextStagedKeySubject(row.sid, row.ctx, row.change, part),
      })),
    };
    expect(built).toEqual(row);
    expect({
      name: row.name,
      headKeyLength: row.head_key_subject.length,
      topicKeySubjectBytes: utf8Bytes(row.topic_key_subject),
      headKeyNamesTheSession: row.head_key === `h.${row.sid}.${row.ctx}`,
      topicKeyStartsWithTheCkey: row.topic_key.startsWith(`${row.ckey}.topic.`),
    }).toEqual({
      name: row.name,
      headKeyLength: row.head_subject.length,
      topicKeySubjectBytes: 161,
      headKeyNamesTheSession: true,
      topicKeyStartsWithTheCkey: true,
    });
    for (const { part, key } of [...row.authority, ...row.staged]) {
      const n = key.slice(key.lastIndexOf(".") + 1);
      expect({ name: row.name, n, decimal: DECIMAL.test(n) }).toEqual({
        name: row.name,
        n: String(part),
        decimal: true,
      });
    }
  }
  expect(new Set(records.keys.map((row) => row.ckey)).size).toBe(records.keys.length);
  const sessions = records.keys.map((row) => row.sid);
  expect(new Set(sessions).size).toBeLessThan(sessions.length);
  expect(sessions.map((sid) => sid.length)).toEqual(
    expect.arrayContaining([1, 254, ENVOY_NATIVE_SESSION_ID_MAX_BYTES])
  );
  expect(records.keys.flatMap((row) => row.authority.map(({ part }) => part))).toEqual(
    expect.arrayContaining([0, 10])
  );
  expect({ key: records.sync_key, subject: records.sync_key_subject }).toEqual({
    key: ENVOY_CONTEXT_SYNC_KEY,
    subject: ENVOY_CONTEXT_SYNC_KEY_SUBJECT,
  });
});

// A session id past the native bound or of another form, a context id that is no digest, a topic
// that is no digest, a part index that is no whole number from 0 to JSON_SEQUENCE_MAX and a change
// id that is not 32 lowercase hexadecimal characters are refused by every builder that takes one.
test("each context-record key builder refuses each refused argument", () => {
  const topic = envoyTopicDigest("notifications.dispatch.issue.INFRA.>");
  for (const { name, sid, ctx } of records.key_refused) {
    for (const build of [
      () => envoyContextCkey(sid, ctx),
      () => envoyContextHeadKey(sid, ctx),
      () => contextHeadKeySubject(sid, ctx),
      () => contextSubject(sid, ctx),
      () => envoyContextTopicKey(sid, ctx, topic),
      () => contextTopicKeySubject(sid, ctx, topic),
      () => envoyContextAuthorityKey(sid, ctx, 0),
      () => contextAuthorityKeySubject(sid, ctx, 0),
      () => envoyContextStagedKey(sid, ctx, CHANGE, 0),
      () => contextStagedKeySubject(sid, ctx, CHANGE, 0),
    ]) {
      expect(build, name).toThrow();
    }
  }
  expect(records.key_refused.map(({ sid }) => sid.length)).toContain(
    ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1
  );
  for (const { name, topic: refused } of records.topic_refused) {
    expect(() => envoyContextTopicKey("ses_a", CTX, refused), name).toThrow();
    expect(() => contextTopicKeySubject("ses_a", CTX, refused), name).toThrow();
  }
  for (const { name, part } of records.part_refused) {
    expect(() => envoyContextAuthorityKey("ses_a", CTX, part), name).toThrow();
    expect(() => contextAuthorityKeySubject("ses_a", CTX, part), name).toThrow();
    expect(() => envoyContextStagedKey("ses_a", CTX, CHANGE, part), name).toThrow();
  }
  for (const { name, change } of records.change_refused) {
    expect(() => envoyContextStagedKey("ses_a", CTX, change, 0), name).toThrow();
    expect(() => contextStagedKeySubject("ses_a", CTX, change, 0), name).toThrow();
  }
});

// The topic digest of an empty topic, a multi-byte topic and a topic of SUBJECT_MAX_BYTES bytes,
// each under the tag envoy-topic-v1.
test("each topic digest is its vector", () => {
  for (const { name, topic, digest } of records.topic_digests) {
    expect({ name, digest: envoyTopicDigest(topic) }).toEqual({ name, digest });
  }
  const topics = records.topic_digests.map(({ topic }) => topic);
  expect(topics).toContain("");
  expect(topics.some((topic) => utf8Bytes(topic) > topic.length)).toBe(true);
  expect(topics.map((topic) => utf8Bytes(topic))).toContain(SUBJECT_MAX_BYTES);
});

const subjectBuilders: Record<string, (args: (string | number)[]) => string> = {
  contextSubject: (args) => contextSubject(args[0] as string, args[1] as string),
  contextSyncSubject: () => ENVOY_CONTEXT_SYNC_SUBJECT,
  retirementRequestSubject: (args) => retirementRequestSubject(args[0] as number),
};

// The head subject, the sync subject and a retirement-request subject are their vectors, each
// refused argument is refused, and subjectProject answers no project for each, a head subject at
// every session id of the key vectors among them, through rows it holds.
test("each head, sync and retirement-request subject is its vector and names no project", () => {
  const subjects = records.subjects.map(({ fn, args, want }) => {
    const build = subjectBuilders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect({ fn, args, got: build(args) }).toEqual({ fn, args, got: want });
    return want;
  });
  for (const { fn, args } of records.subjects_refused) {
    const build = subjectBuilders[fn];
    if (build === undefined) throw new Error(`the vectors name a builder, ${fn}, with no twin`);
    expect(() => build(args), `${fn}(${JSON.stringify(args)})`).toThrow();
  }
  expect(subjects).toContain(ENVOY_CONTEXT_SYNC_SUBJECT);
  expect(subjects.some((subject) => subject.startsWith(ENVOY_RETIRE_PREFIX))).toBe(true);
  expect(subjectProjectFamilies()).toEqual(
    expect.arrayContaining(["notifications.envoy.context.>", `${ENVOY_RETIRE_PREFIX}>`])
  );
  for (const subject of [...subjects, ...records.keys.map((row) => row.head_subject)]) {
    expect({ subject, read: subjectProject(subject) }).toEqual({
      subject,
      read: { project: NO_PROJECT, repo: "", ok: true },
    });
  }
});

// Each change codec writes its vector's bytes from its record and reads its record back from them,
// as text and as bytes: a commit answer naming registration_seq and registration_stream, a part
// request whose items give back their bytes unchanged (one of them no UTF-8 text), a manifest of
// each kind and a refusal answer of each word; and each refused vector is refused, for its reason
// where it names one, a JSON form that is not UTF-8 among them.
test("each change codec encodes to its vector and decodes to its record", () => {
  for (const { name, value, record } of records.commit_answers) {
    const decoded = decodeEnvoyContextCommitAnswer(value);
    expect({ name, decoded }).toEqual({ name, decoded: record as never });
    expect({ name, decoded: decodeEnvoyContextCommitAnswer(textBytes(value)) }).toEqual({
      name,
      decoded: record as never,
    });
    expect({ name, encoded: encodeEnvoyContextCommitAnswer(decoded) }).toEqual({
      name,
      encoded: value,
    });
    expect(value).toContain('"registration_seq":');
    expect(value).toContain('"registration_stream":');
  }
  for (const { name, value, record } of records.manifests) {
    const decoded = decodeEnvoyContextManifest(value);
    expect({ name, decoded }).toEqual({ name, decoded: record as never });
    expect({ name, decoded: decodeEnvoyContextManifest(textBytes(value)) }).toEqual({
      name,
      decoded: record as never,
    });
    expect({ name, encoded: encodeEnvoyContextManifest(decoded) }).toEqual({
      name,
      encoded: value,
    });
  }
  expect(records.manifests.map(({ record }) => record.kind)).toEqual(
    expect.arrayContaining([...ENVOY_CONTEXT_CHANGE_KINDS])
  );
  for (const { name, value, record } of records.part_answers) {
    const decoded = decodeEnvoyContextPartAnswer(value);
    expect({ name, decoded }).toEqual({ name, decoded: record as never });
    expect({ name, decoded: decodeEnvoyContextPartAnswer(textBytes(value)) }).toEqual({
      name,
      decoded: record as never,
    });
    expect({ name, encoded: encodeEnvoyContextPartAnswer(decoded) }).toEqual({
      name,
      encoded: value,
    });
  }
  for (const { name, value, record } of records.refusals) {
    const decoded = decodeEnvoyContextRefusal(value);
    expect({ name, decoded }).toEqual({ name, decoded: record as never });
    expect({ name, decoded: decodeEnvoyContextRefusal(textBytes(value)) }).toEqual({
      name,
      decoded: record as never,
    });
    expect({ name, encoded: encodeEnvoyContextRefusal(decoded) }).toEqual({ name, encoded: value });
  }
  expect(records.refusals.map(({ record }) => record.refused)).toEqual([...ENVOY_CONTEXT_REFUSALS]);
  let notText = 0;
  for (const { name, body, record } of records.part_requests) {
    const decoded = decodeEnvoyContextPartRequest(hexBytes(body));
    const items = decoded.items.map((item) => ({
      kind: item.kind as string,
      index: item.index,
      bytes: hexOf(item.bytes),
    }));
    expect({ name, change: decoded.change, items }).toEqual({ name, ...record });
    const encoded = encodeEnvoyContextPartRequest({
      change: record.change,
      items: record.items.map((item) => ({
        kind: item.kind as EnvoyContextPartKind,
        index: item.index,
        bytes: hexBytes(item.bytes),
      })),
    });
    expect({ name, encoded: hexOf(encoded) }).toEqual({ name, encoded: body });
    for (const item of record.items) {
      try {
        new TextDecoder("utf-8", { fatal: true }).decode(hexBytes(item.bytes));
      } catch {
        notText++;
      }
    }
  }
  expect(notText).toBeGreaterThan(0);
  const refusals: [string, Refused[], (body: string | Uint8Array) => unknown][] = [
    ["commit answer", records.commit_answer_refused, decodeEnvoyContextCommitAnswer],
    ["manifest", records.manifest_refused, decodeEnvoyContextManifest],
    ["part answer", records.part_answer_refused, decodeEnvoyContextPartAnswer],
    ["refusal answer", records.refusal_refused, decodeEnvoyContextRefusal],
  ];
  for (const [form, rows, decode] of refusals) {
    for (const row of rows) {
      const body = vectorBody(row.value, row.splice);
      expect(
        refusalOf(() => decode(body)),
        `${form}: ${row.name}`
      ).toEndWith(row.reason ?? "");
    }
  }
  for (const row of records.part_request_refused) {
    expect(() => decodeEnvoyContextPartRequest(hexBytes(row.body)), row.name).toThrow();
  }
  expect(records.manifest_refused.map(({ name }) => name)).toContain("a manifest of another kind");
});

const LONGEST_TIME = "2026-12-12T15:04:05.123456789Z";

/** The topics of the largest manifest: ENVOY_CONTEXT_MANIFEST_MAX_TOPICS distinct digests, each
 *  `f: false`, the longer boolean. */
function manifestTopics(count: number): EnvoyContextManifestTopic[] {
  return Array.from({ length: count }, (_, at) => ({
    t: envoyTopicDigest(`topic.${at}`),
    f: false,
  }));
}

/** Staged authority parts filling a part request body to exactly `bodyBytes` bytes. */
function filledItems(bodyBytes: number): EnvoyContextPartItem[] {
  const head = 1 + 32;
  const itemHead = 17;
  const first = 262_144;
  return [
    { kind: "staged_authority_part", index: JSON_SEQUENCE_MAX, bytes: new Uint8Array(first) },
    {
      kind: "staged_authority_part",
      index: JSON_SEQUENCE_MAX - 1,
      bytes: new Uint8Array(bodyBytes - head - 2 * itemHead - first),
    },
  ];
}

// The largest legal case of each form, built with the real encoders, fits its stated maximum, and
// each encoder refuses a value past it: a number past JSON_SEQUENCE_MAX, a body a byte past
// ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES and a manifest of one topic more than
// ENVOY_CONTEXT_MANIFEST_MAX_TOPICS.
test("the largest case of each change codec fits its maximum, and one past it is refused", () => {
  const commit = encodeEnvoyContextCommitAnswer({
    change: CHANGE,
    seq: JSON_SEQUENCE_MAX,
    registration_seq: JSON_SEQUENCE_MAX,
    registration_stream: "f".repeat(64),
    watermark: { seq: JSON_SEQUENCE_MAX, at: LONGEST_TIME },
  });
  const body = encodeEnvoyContextPartRequest({
    change: CHANGE,
    items: filledItems(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES),
  });
  const manifest = encodeEnvoyContextManifest({
    change: CHANGE,
    kind: "registration",
    topics: manifestTopics(ENVOY_CONTEXT_MANIFEST_MAX_TOPICS),
    parts: JSON_SEQUENCE_MAX,
  });
  const partAnswer = encodeEnvoyContextPartAnswer({ change: CHANGE, stored: JSON_SEQUENCE_MAX });
  const refusal = encodeEnvoyContextRefusal({
    change: CHANGE,
    refused: "authority_mismatch",
    retry_after_ms: JSON_SEQUENCE_MAX,
  });
  expect({
    commit: utf8Bytes(commit) <= ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES,
    body: body.length,
    manifest: utf8Bytes(manifest) <= ENVOY_CONTEXT_MANIFEST_MAX_BYTES,
    partAnswer: utf8Bytes(partAnswer) <= ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES,
    refusal: utf8Bytes(refusal) <= ENVOY_CONTEXT_REFUSAL_MAX_BYTES,
  }).toEqual({
    commit: true,
    body: ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
    manifest: true,
    partAnswer: true,
    refusal: true,
  });
  expect({
    commit: ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES,
    body: ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
    manifest: ENVOY_CONTEXT_MANIFEST_MAX_BYTES,
    topics: ENVOY_CONTEXT_MANIFEST_MAX_TOPICS,
    partAnswer: ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES,
    refusal: ENVOY_CONTEXT_REFUSAL_MAX_BYTES,
  }).toEqual({
    commit: 293,
    body: 524_288,
    manifest: 42_609,
    topics: 512,
    partAnswer: 81,
    refusal: 120,
  });
  expect(decodeEnvoyContextPartRequest(body).items.map((item) => item.bytes.length)).toEqual(
    filledItems(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES).map((item) => item.bytes.length)
  );
  expect(decodeEnvoyContextManifest(manifest).topics).toHaveLength(
    ENVOY_CONTEXT_MANIFEST_MAX_TOPICS
  );
  for (const decode of [
    () => decodeEnvoyContextCommitAnswer(commit),
    () => decodeEnvoyContextPartAnswer(partAnswer),
    () => decodeEnvoyContextRefusal(refusal),
  ]) {
    expect(decode).not.toThrow();
  }
  const past = JSON_SEQUENCE_MAX + 1;
  for (const [name, encode] of [
    [
      "a part request body a byte past its maximum",
      () =>
        encodeEnvoyContextPartRequest({
          change: CHANGE,
          items: filledItems(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES + 1),
        }),
    ],
    [
      "a manifest of one topic past its maximum",
      () =>
        encodeEnvoyContextManifest({
          change: CHANGE,
          kind: "registration",
          topics: manifestTopics(ENVOY_CONTEXT_MANIFEST_MAX_TOPICS + 1),
          parts: 0,
        }),
    ],
    [
      "a commit answer's seq past JSON_SEQUENCE_MAX",
      () =>
        encodeEnvoyContextCommitAnswer({
          change: CHANGE,
          seq: past,
          registration_seq: 1,
          registration_stream: "f".repeat(64),
          watermark: { seq: 0, at: LONGEST_TIME },
        }),
    ],
    [
      "a manifest's parts past JSON_SEQUENCE_MAX",
      () => encodeEnvoyContextManifest({ change: CHANGE, kind: "follow", topics: [], parts: past }),
    ],
    [
      "a part answer's count past JSON_SEQUENCE_MAX",
      () => encodeEnvoyContextPartAnswer({ change: CHANGE, stored: past }),
    ],
    [
      "a refusal's retry interval past JSON_SEQUENCE_MAX",
      () =>
        encodeEnvoyContextRefusal({ change: CHANGE, refused: "unavailable", retry_after_ms: past }),
    ],
  ] as const) {
    expect(encode, name).toThrow();
  }
  expect(() =>
    decodeEnvoyContextPartRequest(new Uint8Array(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES + 1).fill(1))
  ).toThrow();
});

// ENVOY_NOTIFICATIONS's source limit admits a sourced head of 82,589 bytes under its 4,608-byte
// header block; its subject, a 4,032-byte subject at most, counts toward no size. Every budget that
// takes a source limit takes it, to its committed budgets.
test("the exported source limit admits the largest sourced head, and every budget takes it", () => {
  const { sourced_head_bytes, header_block_bytes, subject_bytes, source_limit_min_bytes } =
    records.source_limit;
  expect({
    exported: NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
    admitsTheSourcedHead:
      NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES >= sourced_head_bytes + header_block_bytes,
    subjectFits: subject_bytes <= SUBJECT_MAX_BYTES,
  }).toEqual({ exported: source_limit_min_bytes, admitsTheSourcedHead: true, subjectFits: true });
  expect(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES).toBeGreaterThanOrEqual(87_197);
  const stages = budgets.stages.filter(
    (stage) => stage.source_limit === NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES
  );
  expect(stages.length).toBeGreaterThan(0);
  for (const stage of stages) {
    const cap = stage.context_cap;
    expect({
      cap,
      mailbox_max_msg_size: mailboxMaxMsgSize(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES, cap),
      republished_frame_max_bytes: republishedFrameMaxBytes(
        NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
        cap
      ),
      service_frame_max_bytes: serviceFrameMaxBytes(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES, cap),
      stored_read_item_max_bytes: storedReadItemMaxBytes(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES),
      stored_read_page_budget_bytes: storedReadPageBudgetBytes(
        NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES
      ),
    }).toEqual({
      cap,
      mailbox_max_msg_size: stage.mailbox_max_msg_size,
      republished_frame_max_bytes: stage.republished_frame_max_bytes,
      service_frame_max_bytes: stage.service_frame_max_bytes,
      stored_read_item_max_bytes: stage.stored_read_item_max_bytes,
      stored_read_page_budget_bytes: stage.stored_read_page_budget_bytes,
    });
  }
});
