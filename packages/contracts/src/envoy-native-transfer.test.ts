import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import { envoyTopicDigest } from "./envoy-native-context-records";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import {
  decodeEnvoyTransfer,
  decodeEnvoyTransferTopic,
  ENVOY_TRANSFER_ACTIVATED_MAX_BYTES,
  ENVOY_TRANSFER_COMMITTED_MAX_BYTES,
  ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS,
  ENVOY_TRANSFER_MAX_BYTES,
  ENVOY_TRANSFER_MAX_TOPICS,
  ENVOY_TRANSFER_OPEN_MAX_BYTES,
  ENVOY_TRANSFER_PROFILES,
  ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES,
  ENVOY_TRANSFER_STATES,
  type EnvoyTransferCommitted,
  encodeEnvoyTransfer,
  envoyTransferDigest,
  envoyTransferKey,
  envoyTransferTkey,
  envoyTransferTopicKey,
  envoyTransitionReason,
  parseEnvoyTransitionReason,
  transferTopicKeySubject,
} from "./envoy-native-records";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_ID_MAX_BYTES,
  transferKeySubject,
} from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import { NO_PROJECT, SUBJECT_MAX_BYTES } from "./subject";
import { subjectProject } from "./subject-project";

// The transfer vectors, fixtures/envoy-native/transfer.json, which the Go twins run too
// (packages/envoy/listenerwire/native's transfer_vectors_test.go and transfer_roundtrip_test.go):
// each state's exact bytes, which both encoders write, its key and its topic keys.

interface State {
  name: string;
  sid: string;
  key: string;
  source_stream_id: string;
  profile_version: string;
  value: string;
  record: Record<string, unknown>;
  followed?: { subject: string; key: string }[];
}

interface TopicKey {
  name: string;
  sid: string;
  transfer: string;
  subject: string;
  topic: string;
  tkey: string;
  key: string;
  key_subject: string;
}

const transfer = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/transfer.json"), "utf8")
) as {
  valid: State[];
  refused: { name: string; value: string; splice?: VectorSplice; reason?: string }[];
  reasons: { reason: string; transfer_id: string | null }[];
  topic_keys: TopicKey[];
  topic_key_refused: { name: string; sid: string; transfer: string; topic: string }[];
  topic_value_refused: { name: string; topic: string; value: string; splice?: VectorSplice }[];
  transfer_keys: { name: string; sid: string; key: string; subject: string }[];
  transfer_key_refused: { name: string; sid: string }[];
};

/** The field order every state's encoding keeps, each field present in its state. */
const FIELD_ORDER = [
  "v",
  "state",
  "transfer",
  "session",
  "source_stream",
  "profile",
  "start",
  "floor_unknown",
  "reason",
  "topics",
  "transition",
  "role_cut",
];

// Each section held at least this many rows when this was written: a read that finds a handful,
// or none, passes while covering nothing.
test("the shared transfer vectors hold every section", () => {
  expect(transfer.valid.length).toBeGreaterThanOrEqual(10);
  expect(transfer.refused.length).toBeGreaterThanOrEqual(49);
  expect(transfer.reasons.length).toBeGreaterThanOrEqual(7);
  expect(transfer.topic_keys.length).toBeGreaterThanOrEqual(6);
  expect(transfer.topic_key_refused.length).toBeGreaterThanOrEqual(7);
  expect(transfer.topic_value_refused.length).toBeGreaterThanOrEqual(5);
  expect(transfer.transfer_keys.length).toBeGreaterThanOrEqual(3);
  expect(transfer.transfer_key_refused.length).toBeGreaterThanOrEqual(2);
});

test("each transfer state decodes to its record and encodes to its committed bytes, in the stated field order and by its digests", () => {
  const states = new Set<string>();
  const reasons = new Set<string>();
  for (const row of transfer.valid) {
    const decoded = decodeEnvoyTransfer(row.value);
    expect<unknown>({ name: row.name, decoded }).toEqual({ name: row.name, decoded: row.record });
    expect<unknown>({ name: row.name, decoded: decodeEnvoyTransfer(textBytes(row.value)) }).toEqual(
      {
        name: row.name,
        decoded: row.record,
      }
    );
    expect({ name: row.name, encoded: encodeEnvoyTransfer(decoded) }).toEqual({
      name: row.name,
      encoded: row.value,
    });
    const fields = Object.keys(JSON.parse(row.value));
    expect({ name: row.name, fields }).toEqual({
      name: row.name,
      fields: FIELD_ORDER.filter((field) => fields.includes(field)),
    });
    expect(Object.keys(decoded.profile)).toEqual(["name", "version"]);
    // A state names the source stream and the profile version by their SHA-256 digests.
    expect({ name: row.name, source_stream: decoded.source_stream }).toEqual({
      name: row.name,
      source_stream: envoyTransferDigest(row.source_stream_id),
    });
    expect({ name: row.name, version: decoded.profile.version }).toEqual({
      name: row.name,
      version: envoyTransferDigest(row.profile_version),
    });
    expect(ENVOY_TRANSFER_PROFILES).toContain(decoded.profile.name);
    if ("transition" in decoded) {
      expect(Object.keys(JSON.parse(row.value).transition)).toEqual(["place", "link", "at"]);
      if (decoded.reason !== undefined) reasons.add(decoded.reason);
    }
    expect(envoyTransferKey(row.sid)).toBe(row.key);
    expect(row.key).toBe(row.sid);
    const subject = transferKeySubject(row.sid);
    expect(subject).toBe(`$KV.envoy_transfers.${row.key}`);
    expect(subjectProject(subject)).toEqual({ project: NO_PROJECT, repo: "", ok: true });
    states.add(decoded.state);
  }
  expect([...states].sort()).toEqual([...ENVOY_TRANSFER_STATES].sort());
  expect([...reasons].sort()).toEqual([...ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS].sort());
});

test("each refused transfer state is refused, for its reason where it names one", () => {
  for (const row of transfer.refused) {
    const body = vectorBody(row.value, row.splice);
    expect(
      refusalOf(() => decodeEnvoyTransfer(body)),
      row.name
    ).toEndWith(row.reason ?? "");
  }
});

test("a transition reason names its transfer, and any other form names none", () => {
  for (const row of transfer.reasons) {
    expect({ reason: row.reason, id: parseEnvoyTransitionReason(row.reason) ?? null }).toEqual({
      reason: row.reason,
      id: row.transfer_id,
    });
    if (row.transfer_id !== null) expect(envoyTransitionReason(row.transfer_id)).toBe(row.reason);
  }
});

// The twin of TestTransferTopicKeyVectors: each topic key is t.<tkey>.<topic>, its tkey the
// length-prefixed digest of the session id and the transfer id and its topic the subject's topic
// digest, 151 bytes as a subject whatever the session id's length, and its value the subject; the
// transfer key stays the session id.
test("each transfer topic key is t.<tkey>.<topic> of its subject, 151 bytes as a subject, its value the subject", () => {
  const sessionBytes = new Set<number>();
  for (const row of transfer.topic_keys) {
    expect({
      name: row.name,
      topic: envoyTopicDigest(row.subject),
      tkey: envoyTransferTkey(row.sid, row.transfer),
      key: envoyTransferTopicKey(row.sid, row.transfer, row.topic),
      key_subject: transferTopicKeySubject(row.sid, row.transfer, row.topic),
    }).toEqual({
      name: row.name,
      topic: row.topic,
      tkey: row.tkey,
      key: row.key,
      key_subject: row.key_subject,
    });
    expect(row.key).toBe(`t.${row.tkey}.${row.topic}`);
    expect(utf8Bytes(row.key_subject)).toBe(151);
    expect(subjectProject(row.key_subject)).toEqual({ project: NO_PROJECT, repo: "", ok: true });
    expect(utf8Bytes(row.subject)).toBeLessThanOrEqual(SUBJECT_MAX_BYTES);
    expect(decodeEnvoyTransferTopic(row.subject, row.topic)).toBe(row.subject);
    expect(decodeEnvoyTransferTopic(textBytes(row.subject), row.topic)).toBe(row.subject);
    sessionBytes.add(utf8Bytes(row.sid));
  }
  for (const bytes of [1, ENVOY_SESSION_ID_MAX_BYTES + 1, ENVOY_NATIVE_SESSION_ID_MAX_BYTES]) {
    expect(sessionBytes).toContain(bytes);
  }
  // Two subjects of one transfer share its tkey; two transfers of one session do not.
  const tkeys = new Map<string, Set<string>>();
  for (const row of transfer.topic_keys) {
    tkeys.set(
      `${row.sid}.${row.transfer}`,
      (tkeys.get(`${row.sid}.${row.transfer}`) ?? new Set()).add(row.tkey)
    );
  }
  for (const keys of tkeys.values()) expect(keys.size).toBe(1);
  const all = transfer.topic_keys.map((row) => row.tkey);
  expect(new Set(all).size).toBe(tkeys.size);
  expect(new Set(transfer.topic_keys.map((row) => row.key)).size).toBe(transfer.topic_keys.length);
  for (const row of transfer.topic_key_refused) {
    expect(() => envoyTransferTopicKey(row.sid, row.transfer, row.topic), row.name).toThrow();
    expect(() => transferTopicKeySubject(row.sid, row.transfer, row.topic), row.name).toThrow();
  }
  for (const row of transfer.topic_value_refused) {
    const body = vectorBody(row.value, row.splice);
    expect(() => decodeEnvoyTransferTopic(body, row.topic), row.name).toThrow();
  }
  for (const row of transfer.transfer_keys) {
    expect({ key: envoyTransferKey(row.sid), subject: transferKeySubject(row.sid) }).toEqual({
      key: row.key,
      subject: row.subject,
    });
    expect(row.key).toBe(row.sid);
    expect(utf8Bytes(row.subject)).toBeLessThanOrEqual(SUBJECT_MAX_BYTES);
  }
  for (const row of transfer.transfer_key_refused) {
    expect(() => envoyTransferKey(row.sid), row.name).toThrow();
    expect(() => transferKeySubject(row.sid), row.name).toThrow();
  }
});

test("a committed, open or activated state's topics are the digests of its followed subjects, each under its topic key", () => {
  let longest = 0;
  for (const row of transfer.valid) {
    if (row.followed === undefined) continue;
    const decoded = decodeEnvoyTransfer(row.value) as EnvoyTransferCommitted;
    expect({ name: row.name, topics: decoded.topics }).toEqual({
      name: row.name,
      topics: row.followed.map(({ subject }) => envoyTopicDigest(subject)),
    });
    // The same state naming its followed subjects in place of their digests is refused.
    if (row.followed.length > 0) {
      const named = { ...row.record, topics: row.followed.map(({ subject }) => subject) };
      expect(() => decodeEnvoyTransfer(JSON.stringify(named)), row.name).toThrow();
    }
    for (const [i, { subject, key }] of row.followed.entries()) {
      const topic = decoded.topics[i] as string;
      expect(key).toBe(envoyTransferTopicKey(decoded.session, decoded.transfer, topic));
      expect(utf8Bytes(transferTopicKeySubject(decoded.session, decoded.transfer, topic))).toBe(
        151
      );
      expect(decodeEnvoyTransferTopic(subject, topic)).toBe(subject);
      expect(row.value).not.toContain(subject);
      longest = Math.max(longest, utf8Bytes(subject));
    }
  }
  expect(longest).toBe(SUBJECT_MAX_BYTES);
});

// The size case: the largest legal committed, open and activated states, built with the real
// encoder, each fit its exported maximum, and one topic or one role-side cut byte more, or a
// session id a byte past the native bound, is refused.
test("the largest legal committed, open and activated states fit their exported maxima", () => {
  expect(ENVOY_TRANSFER_COMMITTED_MAX_BYTES).toBe(41_880);
  expect(ENVOY_TRANSFER_ACTIVATED_MAX_BYTES).toBe(
    ENVOY_TRANSFER_COMMITTED_MAX_BYTES + 14 + 2 * ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES
  );
  expect(ENVOY_TRANSFER_OPEN_MAX_BYTES).toBe(ENVOY_TRANSFER_ACTIVATED_MAX_BYTES - 5);
  expect(ENVOY_TRANSFER_MAX_BYTES).toBe(ENVOY_TRANSFER_ACTIVATED_MAX_BYTES);
  const longestReason = [...ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS].sort(
    (a, b) => b.length - a.length
  )[0] as (typeof ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS)[number];
  const committed: EnvoyTransferCommitted = {
    v: 1,
    state: "committed",
    transfer: "f".repeat(32),
    session: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
    source_stream: "f".repeat(64),
    profile: { name: "native", version: "f".repeat(64) },
    start: JSON_SEQUENCE_MAX,
    floor_unknown: true,
    reason: longestReason,
    topics: Array.from({ length: ENVOY_TRANSFER_MAX_TOPICS }, (_, i) =>
      envoyTopicDigest(`notifications.t${i}`)
    ),
    transition: {
      place: JSON_SEQUENCE_MAX,
      link: "f".repeat(64),
      at: "2999-12-31T23:59:59.123456789Z",
    },
  };
  const cut = '"'.repeat(ENVOY_TRANSFER_ROLE_CUT_MAX_BYTES);
  const sizes = {
    committed: utf8Bytes(encodeEnvoyTransfer(committed)),
    open: utf8Bytes(encodeEnvoyTransfer({ ...committed, state: "open", role_cut: cut })),
    activated: utf8Bytes(encodeEnvoyTransfer({ ...committed, state: "activated", role_cut: cut })),
  };
  expect(sizes.committed).toBeLessThanOrEqual(ENVOY_TRANSFER_COMMITTED_MAX_BYTES);
  expect(sizes.open).toBeLessThanOrEqual(ENVOY_TRANSFER_OPEN_MAX_BYTES);
  expect(sizes.activated).toBeLessThanOrEqual(ENVOY_TRANSFER_ACTIVATED_MAX_BYTES);
  // The role-side cut adds its field at its longest, each byte written as two.
  expect(sizes.activated - sizes.committed).toBe(
    ENVOY_TRANSFER_ACTIVATED_MAX_BYTES - ENVOY_TRANSFER_COMMITTED_MAX_BYTES
  );
  expect(sizes.activated - sizes.open).toBe(
    ENVOY_TRANSFER_ACTIVATED_MAX_BYTES - ENVOY_TRANSFER_OPEN_MAX_BYTES
  );
  for (const [name, over] of [
    [
      "one topic past the limit",
      { ...committed, topics: [...committed.topics, envoyTopicDigest("notifications.past")] },
    ],
    ["a session id a byte past the bound", { ...committed, session: `${committed.session}s` }],
    ["a start past 2^53 - 1", { ...committed, start: JSON_SEQUENCE_MAX + 1 }],
    ["a role-side cut a byte past its bound", { ...committed, state: "open", role_cut: `${cut}x` }],
  ] as const) {
    expect(() => encodeEnvoyTransfer(over as EnvoyTransferCommitted), name).toThrow(/^transfer/);
  }
  // A value of ENVOY_TRANSFER_MAX_BYTES, the largest legal activated state padded with the white
  // space JSON allows, decodes, and one byte more is refused, as the Go twin's round trip holds.
  const activated = encodeEnvoyTransfer({ ...committed, state: "activated", role_cut: cut });
  const padded = activated + " ".repeat(ENVOY_TRANSFER_MAX_BYTES - utf8Bytes(activated));
  expect(utf8Bytes(padded)).toBe(ENVOY_TRANSFER_MAX_BYTES);
  expect(decodeEnvoyTransfer(padded)).toEqual(decodeEnvoyTransfer(activated));
  expect(() => decodeEnvoyTransfer(`${padded} `)).toThrow(/^transfer/);
});
