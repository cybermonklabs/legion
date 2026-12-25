import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  contextAuthorityKeySubject,
  contextBudgetKeySubject,
  contextHeadKeySubject,
  contextHoldKeySubject,
  contextReadFenceKeySubject,
  contextSlotKeySubject,
  contextStagedKeySubject,
  contextTopicKeySubject,
  decodeEnvoyContextBinding,
  decodeEnvoyContextChallenge,
  decodeEnvoyContextCommitAnswer,
  decodeEnvoyContextManifest,
  decodeEnvoyContextPartAnswer,
  decodeEnvoyContextPartRequest,
  decodeEnvoyContextRefusal,
  decodeEnvoyContextRetirementPair,
  decodeEnvoyContextWatermark,
  ENVOY_CONTEXT_BINDING_MAX_BYTES,
  ENVOY_CONTEXT_CHALLENGE_MAX_BYTES,
  ENVOY_CONTEXT_CHALLENGE_REASONS,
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
  type EnvoyContextBinding,
  type EnvoyContextHistoryRestore,
  type EnvoyContextManifestTopic,
  type EnvoyContextPartItem,
  type EnvoyContextPartKind,
  encodeEnvoyContextBinding,
  encodeEnvoyContextChallenge,
  encodeEnvoyContextCommitAnswer,
  encodeEnvoyContextManifest,
  encodeEnvoyContextPartAnswer,
  encodeEnvoyContextPartRequest,
  encodeEnvoyContextRefusal,
  encodeEnvoyContextRetirementPair,
  encodeEnvoyContextWatermark,
  envoyContextAuthorityKey,
  envoyContextBudgetKey,
  envoyContextCkey,
  envoyContextHeadKey,
  envoyContextHistory,
  envoyContextHoldKey,
  envoyContextReadFenceKey,
  envoyContextSlotKey,
  envoyContextStagedKey,
  envoyContextTopicKey,
  envoyTopicDigest,
  gapChallengeRecordKey,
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

interface SessionKeyRow {
  name: string;
  sid: string;
  slot_key: string;
  slot_key_subject: string;
  read_fence_key: string;
  read_fence_key_subject: string;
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
  head_source_filters: string[];
  session_keys: SessionKeyRow[];
  session_key_refused: { name: string; sid: string }[];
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
  manifest_orders: { name: string; value: string; canonical: string }[];
  manifest_refused: Refused[];
  part_answers: Valid[];
  part_answer_refused: Refused[];
  refusals: Valid[];
  refusal_refused: Refused[];
  bindings: Valid[];
  binding_orders: { name: string; value: string; canonical: string }[];
  binding_refused: Refused[];
  challenges: Valid[];
  challenge_orders: { name: string; value: string; canonical: string }[];
  challenge_refused: Refused[];
  histories: {
    name: string;
    current: string;
    restores: EnvoyContextHistoryRestore[];
    history: string;
  }[];
  history_refused: { name: string; current: string; restores: EnvoyContextHistoryRestore[] }[];
  challenge_record_keys: { name: string; binding: string; key: string }[];
  watermarks: Valid[];
  watermark_refused: Refused[];
  retirement_pairs: Valid[];
  retirement_pair_refused: Refused[];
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
const holdsBytes = (rows: readonly { value: string }[], bytes: number) =>
  rows.some(({ value }) => utf8Bytes(value) === bytes);
const DECIMAL = /^(0|[1-9][0-9]*)$/;
const CHANGE = "5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5";
const CTX = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace";

test("the shared context-record vectors hold every section", () => {
  expect({
    keys: records.keys.length >= 6,
    key_refused: records.key_refused.length >= 5,
    session_keys: records.session_keys.length >= 4,
    session_key_refused: records.session_key_refused.length >= 4,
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
    manifests: records.manifests.length >= 5,
    manifest_orders: records.manifest_orders.length >= 2,
    manifest_refused: records.manifest_refused.length >= 23,
    part_answers: records.part_answers.length >= 2,
    part_answer_refused: records.part_answer_refused.length >= 5,
    refusals: records.refusals.length >= 10,
    refusal_refused: records.refusal_refused.length >= 7,
    bindings: records.bindings.length >= 2,
    binding_orders: records.binding_orders.length >= 3,
    binding_refused: records.binding_refused.length >= 28,
    challenges: records.challenges.length >= 2,
    challenge_orders: records.challenge_orders.length >= 3,
    challenge_refused: records.challenge_refused.length >= 12,
    histories: records.histories.length >= 6,
    history_refused: records.history_refused.length >= 3,
    challenge_record_keys: records.challenge_record_keys.length >= 5,
    watermarks: records.watermarks.length >= 3,
    watermark_refused: records.watermark_refused.length >= 9,
    retirement_pairs: records.retirement_pairs.length >= 2,
    retirement_pair_refused: records.retirement_pair_refused.length >= 8,
  }).toEqual({
    keys: true,
    key_refused: true,
    session_keys: true,
    session_key_refused: true,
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
    manifest_orders: true,
    manifest_refused: true,
    part_answers: true,
    part_answer_refused: true,
    refusals: true,
    refusal_refused: true,
    bindings: true,
    binding_orders: true,
    binding_refused: true,
    challenges: true,
    challenge_orders: true,
    challenge_refused: true,
    histories: true,
    history_refused: true,
    challenge_record_keys: true,
    watermarks: true,
    watermark_refused: true,
    retirement_pairs: true,
    retirement_pair_refused: true,
  });
});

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

function filterTakes(pattern: string, subject: string): boolean {
  const want = pattern.split(".");
  const got = subject.split(".");
  for (const [i, token] of want.entries()) {
    if (token === ">") return got.length > i;
    if (i >= got.length || (token !== "*" && token !== got[i])) return false;
  }
  return want.length === got.length;
}

describe("TestContextSlotAndFenceKeyVectors", () => {
  const headSourceTakes = (subject: string) =>
    records.head_source_filters.some((filter) => filterTakes(filter, subject));

  test("each key is its vector, outside the head source's filters and shorter than the head key", () => {
    expect(
      [...records.keys.map((row) => row.head_key_subject), ENVOY_CONTEXT_SYNC_KEY_SUBJECT].every(
        headSourceTakes
      )
    ).toBe(true);
    for (const row of records.session_keys) {
      const built: SessionKeyRow = {
        name: row.name,
        sid: row.sid,
        slot_key: envoyContextSlotKey(row.sid),
        slot_key_subject: contextSlotKeySubject(row.sid),
        read_fence_key: envoyContextReadFenceKey(row.sid),
        read_fence_key_subject: contextReadFenceKeySubject(row.sid),
      };
      expect(built).toEqual(row);
      const headKey = envoyContextHeadKey(row.sid, CTX);
      expect({
        name: row.name,
        slotTaken: headSourceTakes(row.slot_key_subject),
        fenceTaken: headSourceTakes(row.read_fence_key_subject),
        slotShorter: utf8Bytes(row.slot_key) < utf8Bytes(headKey),
        fenceShorter: utf8Bytes(row.read_fence_key) < utf8Bytes(headKey),
      }).toEqual({
        name: row.name,
        slotTaken: false,
        fenceTaken: false,
        slotShorter: true,
        fenceShorter: true,
      });
    }
    expect(records.session_keys.map(({ sid }) => utf8Bytes(sid))).toEqual(
      expect.arrayContaining([1, 254, ENVOY_NATIVE_SESSION_ID_MAX_BYTES])
    );
  });

  test("each builder refuses each refused session id, one a byte past the bound among them", () => {
    for (const { name, sid } of records.session_key_refused) {
      for (const build of [
        envoyContextSlotKey,
        envoyContextReadFenceKey,
        contextSlotKeySubject,
        contextReadFenceKeySubject,
      ]) {
        expect(() => build(sid), name).toThrow();
      }
    }
    expect(records.session_key_refused.map(({ sid }) => utf8Bytes(sid))).toContain(
      ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1
    );
  });
});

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
  for (const { name, value, canonical } of records.manifest_orders) {
    expect(value).not.toBe(canonical);
    expect({
      name,
      encoded: encodeEnvoyContextManifest(decodeEnvoyContextManifest(value)),
    }).toEqual({ name, encoded: canonical });
  }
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
  expect({
    atMaximum: holdsBytes(records.manifest_orders, ENVOY_CONTEXT_MANIFEST_MAX_BYTES),
    pastIt: holdsBytes(records.manifest_refused, ENVOY_CONTEXT_MANIFEST_MAX_BYTES + 1),
  }).toEqual({ atMaximum: true, pastIt: true });
});

describe("TestContextChallengeVectors", () => {
  test("each binding and challenge answer encodes to its vector, whatever order its members came in", () => {
    const forms = [
      [records.bindings, decodeEnvoyContextBinding, encodeEnvoyContextBinding],
      [records.challenges, decodeEnvoyContextChallenge, encodeEnvoyContextChallenge],
    ] as const;
    for (const [rows, decode, encode] of forms) {
      for (const { name, value, record } of rows) {
        const decoded = decode(value);
        expect({ name, decoded }).toEqual({ name, decoded: record as never });
        expect({ name, decoded: decode(textBytes(value)) }).toEqual({
          name,
          decoded: record as never,
        });
        expect({ name, encoded: encode(decoded as never) }).toEqual({ name, encoded: value });
      }
    }
    expect(records.bindings.map(({ record }) => record.reason)).toEqual([
      ...ENVOY_CONTEXT_CHALLENGE_REASONS,
    ]);
    for (const { name, value, canonical } of records.binding_orders) {
      expect(value).not.toBe(canonical);
      expect({
        name,
        encoded: encodeEnvoyContextBinding(decodeEnvoyContextBinding(value)),
      }).toEqual({
        name,
        encoded: canonical,
      });
    }
    for (const { name, value, canonical } of records.challenge_orders) {
      expect(value).not.toBe(canonical);
      expect({
        name,
        encoded: encodeEnvoyContextChallenge(decodeEnvoyContextChallenge(value)),
      }).toEqual({ name, encoded: canonical });
    }
    const refusals: [string, Refused[], (body: string | Uint8Array) => unknown][] = [
      ["binding", records.binding_refused, decodeEnvoyContextBinding],
      ["challenge answer", records.challenge_refused, decodeEnvoyContextChallenge],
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
    expect({
      bindingAtMaximum: holdsBytes(records.binding_orders, ENVOY_CONTEXT_BINDING_MAX_BYTES),
      bindingPastIt: holdsBytes(records.binding_refused, ENVOY_CONTEXT_BINDING_MAX_BYTES + 1),
      challengeAtMaximum: holdsBytes(records.challenge_orders, ENVOY_CONTEXT_CHALLENGE_MAX_BYTES),
      challengePastIt: holdsBytes(records.challenge_refused, ENVOY_CONTEXT_CHALLENGE_MAX_BYTES + 1),
    }).toEqual({
      bindingAtMaximum: true,
      bindingPastIt: true,
      challengeAtMaximum: true,
      challengePastIt: true,
    });
  });
});

test("each watermark and retirement pair encodes on its own to its vector", () => {
  const forms = [
    [records.watermarks, decodeEnvoyContextWatermark, encodeEnvoyContextWatermark],
    [records.retirement_pairs, decodeEnvoyContextRetirementPair, encodeEnvoyContextRetirementPair],
  ] as const;
  for (const [rows, decode, encode] of forms) {
    for (const { name, value, record } of rows) {
      const decoded = decode(value);
      expect({ name, decoded }).toEqual({ name, decoded: record as never });
      expect({ name, encoded: encode(decoded as never) }).toEqual({ name, encoded: value });
    }
  }
  const refusals: [string, Refused[], (body: string | Uint8Array) => unknown][] = [
    ["watermark", records.watermark_refused, decodeEnvoyContextWatermark],
    ["retirement pair", records.retirement_pair_refused, decodeEnvoyContextRetirementPair],
  ];
  for (const [form, rows, decode] of refusals) {
    for (const row of rows) {
      expect(
        refusalOf(() => decode(vectorBody(row.value, row.splice))),
        `${form}: ${row.name}`
      ).toEndWith(row.reason ?? "");
    }
  }
});

describe("TestContextHistoryVectors", () => {
  test("each history is its vector, and each refused history is refused", () => {
    for (const { name, current, restores, history } of records.histories) {
      expect({ name, history: envoyContextHistory(current, restores) }).toEqual({ name, history });
    }
    expect(new Set(records.histories.map(({ history }) => history)).size).toBe(
      records.histories.length
    );
    for (const { name, current, restores } of records.history_refused) {
      expect(() => envoyContextHistory(current, restores), name).toThrow();
    }
  });
});

describe("TestGapChallengeRecordKeyVectors", () => {
  test("a challenge's record key hashes the decoded binding's canonical text", () => {
    const keyOf = new Map<string, string>();
    for (const { name, binding, key } of records.challenge_record_keys) {
      const decoded = decodeEnvoyContextBinding(binding);
      expect({ name, key: gapChallengeRecordKey(decoded) }).toEqual({ name, key });
      const canonical = encodeEnvoyContextBinding(decoded);
      expect({ name, same: keyOf.get(canonical) ?? key }).toEqual({ name, same: key });
      keyOf.set(canonical, key);
    }
    expect(new Set(keyOf.values()).size).toBe(keyOf.size);
    expect(keyOf.size).toBeLessThan(records.challenge_record_keys.length);
  });
});

const LONGEST_TIME = "2026-12-12T15:04:05.123456789Z";

const LARGEST_BINDING: EnvoyContextBinding = {
  context: "f".repeat(64),
  generation: "s".repeat(64),
  revision: JSON_SEQUENCE_MAX,
  state: "f".repeat(64),
  history: "f".repeat(64),
  reason: "retired",
  retirement: { seq: JSON_SEQUENCE_MAX, stream: "s".repeat(64) },
  at: LONGEST_TIME,
};

function manifestTopics(count: number): EnvoyContextManifestTopic[] {
  return Array.from({ length: count }, (_, at) => ({
    t: envoyTopicDigest(`topic.${at}`),
    f: false,
  }));
}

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
    expects_change: CHANGE,
    acknowledges: LARGEST_BINDING,
  });
  const binding = encodeEnvoyContextBinding(LARGEST_BINDING);
  const challenge = encodeEnvoyContextChallenge({
    change: CHANGE,
    challenge: LARGEST_BINDING,
    generation_seen: LONGEST_TIME,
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
    binding: utf8Bytes(binding) <= ENVOY_CONTEXT_BINDING_MAX_BYTES,
    challenge: utf8Bytes(challenge) <= ENVOY_CONTEXT_CHALLENGE_MAX_BYTES,
    partAnswer: utf8Bytes(partAnswer) <= ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES,
    refusal: utf8Bytes(refusal) <= ENVOY_CONTEXT_REFUSAL_MAX_BYTES,
  }).toEqual({
    commit: true,
    body: ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
    manifest: true,
    binding: true,
    challenge: true,
    partAnswer: true,
    refusal: true,
  });
  expect({
    binding: utf8Bytes(binding),
    challenge: utf8Bytes(challenge),
    manifest: utf8Bytes(manifest),
  }).toEqual({ binding: 509, challenge: 624, manifest: 43_182 });
  expect({
    commit: ENVOY_CONTEXT_COMMIT_ANSWER_MAX_BYTES,
    body: ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES,
    manifest: ENVOY_CONTEXT_MANIFEST_MAX_BYTES,
    binding: ENVOY_CONTEXT_BINDING_MAX_BYTES,
    challenge: ENVOY_CONTEXT_CHALLENGE_MAX_BYTES,
    topics: ENVOY_CONTEXT_MANIFEST_MAX_TOPICS,
    partAnswer: ENVOY_CONTEXT_PART_ANSWER_MAX_BYTES,
    refusal: ENVOY_CONTEXT_REFUSAL_MAX_BYTES,
  }).toEqual({
    commit: 293,
    body: 524_288,
    manifest: 43_196,
    binding: 517,
    challenge: 632,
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
    () => decodeEnvoyContextBinding(binding),
    () => decodeEnvoyContextChallenge(challenge),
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
    [
      "a binding's revision past JSON_SEQUENCE_MAX",
      () => encodeEnvoyContextBinding({ ...LARGEST_BINDING, revision: past }),
    ],
    [
      "a challenge answer whose binding's retirement is past JSON_SEQUENCE_MAX",
      () =>
        encodeEnvoyContextChallenge({
          change: CHANGE,
          challenge: { ...LARGEST_BINDING, retirement: { seq: past, stream: "s".repeat(64) } },
        }),
    ],
    [
      "an unknown binding that names a retirement",
      () => encodeEnvoyContextBinding({ ...LARGEST_BINDING, reason: "unknown" }),
    ],
  ] as const) {
    expect(encode, name).toThrow();
  }
  expect(() =>
    decodeEnvoyContextPartRequest(new Uint8Array(ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES + 1).fill(1))
  ).toThrow();
});

test("the exported source limit admits the largest sourced head, and every budget takes it", () => {
  const { sourced_head_bytes, header_block_bytes, subject_bytes, source_limit_min_bytes } =
    records.source_limit;
  expect({
    exported: NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES,
    admitsTheSourcedHead:
      NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES >= sourced_head_bytes + header_block_bytes,
    subjectFits: subject_bytes <= SUBJECT_MAX_BYTES,
  }).toEqual({ exported: source_limit_min_bytes, admitsTheSourcedHead: true, subjectFits: true });
  expect(NOTIFICATIONS_SOURCE_LIMIT_MIN_BYTES).toBeGreaterThanOrEqual(87_791);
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

test("the context maintenance keys use their shared vectors", () => {
  const file = vectors<{
    maintenance_keys: {
      sid: string;
      ctx: string;
      hold: string;
      hold_subject: string;
      budget: string;
      budget_subject: string;
    }[];
  }>("context-records");
  expect(file.maintenance_keys.length).toBeGreaterThan(0);
  for (const row of file.maintenance_keys) {
    expect(envoyContextHoldKey(row.sid, row.ctx)).toBe(row.hold);
    expect(contextHoldKeySubject(row.sid, row.ctx)).toBe(row.hold_subject);
    expect(envoyContextBudgetKey(row.sid, row.ctx)).toBe(row.budget);
    expect(contextBudgetKeySubject(row.sid, row.ctx)).toBe(row.budget_subject);
    expect(() => envoyContextHoldKey("invalid.session", row.ctx)).toThrow();
    expect(() => envoyContextBudgetKey("invalid.session", row.ctx)).toThrow();
  }
});
