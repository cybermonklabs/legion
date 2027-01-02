import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  decodeEnvoyTransfer,
  ENVOY_LISTED_TOPICS_MAX_BYTES,
  ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS,
  ENVOY_TRANSFER_LOST_MAX_BYTES,
  ENVOY_TRANSFER_MAX_BYTES,
  ENVOY_TRANSFER_SIDES,
  ENVOY_TRANSFER_START_SOURCES,
  ENVOY_TRANSFER_STATES,
  ENVOY_TRANSFER_STEPS,
  type EnvoyTransfer,
  type EnvoyTransferChange,
  type EnvoyTransferLoss,
  encodeEnvoyTransfer,
  envoyListedTopicsSize,
  envoyTransferKey,
} from "./envoy-native-records";
import { ENVOY_NATIVE_SESSION_ID_MAX_BYTES, transferKeySubject } from "./envoy-native-subjects";
import { textBytes } from "./envoy-native-text";
import {
  ENVOY_TRANSFER_LEFT_MAX_BYTES,
  type EnvoyTransferBack,
} from "./envoy-native-transfer-back";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";
import { NO_PROJECT, SUBJECT_MAX_BYTES } from "./subject";
import { subjectProject } from "./subject-project";

interface Valid {
  name: string;
  sid: string;
  key: string;
  value: string;
  record: EnvoyTransfer;
  reads_as_unknown?: true;
}

const transfer = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/transfer.json"), "utf8")
) as {
  valid: Valid[];
  refused: { name: string; value: string; splice?: VectorSplice; reason?: string }[];
  listed_topics: { name: string; topics: string[]; bytes: number }[];
  transfer_keys: { name: string; sid: string; key: string; subject: string }[];
  transfer_key_refused: { name: string; sid: string }[];
};

test("each record decodes from its text and its bytes, and encodes to them in the same field order", () => {
  const seen = {
    states: new Set<string>(),
    steps: new Set<string>(),
    sides: new Set<string>(),
    sources: new Set<string>(),
    reasons: new Set<string>(),
  };
  for (const { name, sid, key, value, record, reads_as_unknown } of transfer.valid) {
    const decoded = decodeEnvoyTransfer(value);
    expect({ name, decoded }).toEqual({ name, decoded: record });
    expect({ name, decoded: decodeEnvoyTransfer(textBytes(value)) }).toEqual({
      name,
      decoded: record,
    });
    const encoded = encodeEnvoyTransfer(decoded);
    expect({ name, encoded }).toEqual({
      name,
      encoded: reads_as_unknown ? JSON.stringify(record) : value,
    });
    expect({ key: envoyTransferKey(sid), sid: decoded.session }).toEqual({ key, sid });
    seen.states.add(decoded.state);
    if (decoded.state === "unknown") continue;
    if (decoded.state === "open") seen.steps.add(decoded.step);
    const change = decoded.change;
    if (change === undefined) continue;
    seen.sides.add(change.side);
    if (change.start === undefined) continue;
    seen.sources.add(change.source);
    if (change.reason !== undefined) seen.reasons.add(change.reason);
  }
  const all = (words: readonly string[]) => new Set(words);
  expect(seen).toEqual({
    states: all(ENVOY_TRANSFER_STATES),
    steps: all(ENVOY_TRANSFER_STEPS),
    sides: all(ENVOY_TRANSFER_SIDES),
    sources: all(ENVOY_TRANSFER_START_SOURCES),
    reasons: all(ENVOY_TRANSFER_FLOOR_UNKNOWN_REASONS),
  });
});

test("each refused record is refused, for its reason where it names one", () => {
  for (const row of transfer.refused) {
    const refusal = refusalOf(() => decodeEnvoyTransfer(vectorBody(row.value, row.splice)));
    expect(refusal, row.name).toStartWith("transfer");
    expect(refusal, row.name).toEndWith(row.reason ?? "");
  }
});

test("each record stands in one version alone", () => {
  const moves = transfer.valid.filter(({ record }) => record.state !== "unknown");
  for (const { name, value, record } of moves) {
    const other = record.v === 2 ? 3 : 2;
    const refusal = refusalOf(() =>
      decodeEnvoyTransfer(value.replace(`{"v":${record.v},`, `{"v":${other},`))
    );
    expect(refusal, name).toBe(
      `transfer: version ${other} of a record that takes version ${record.v}`
    );
  }
  expect(new Set(moves.map(({ record }) => record.v))).toEqual(new Set([2, 3]));
});

test("a record of a state outside the three does not encode", () => {
  const unknown = { v: 2, state: "paused", session: "ses_a" } as unknown as EnvoyTransfer;
  expect(() => encodeEnvoyTransfer(unknown)).toThrow("is no transfer state");
});

function topicsOf(bytes: number): string[] {
  const topics: string[] = [];
  let left = bytes - 1;
  for (let i = 0; left > 0; i++) {
    const size = left >= 2 * 258 ? 258 : left > 258 ? left - 129 : left;
    const head = `notifications.t${i}.`;
    topics.push(head + "x".repeat(size - 3 - head.length));
    left -= size;
  }
  return topics;
}

function withTopics(topics: readonly string[]): EnvoyTransfer {
  return {
    v: 2,
    state: "closed",
    session: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
    transfer: "f".repeat(32),
    to: "native",
    opened_at: "2999-12-31T23:59:59.123456789Z",
    run: "f".repeat(32),
    log: "n7Kd2pQwZr9xLmTa",
    change: {
      transfer: "f".repeat(32),
      place: 1,
      link: "f".repeat(64),
      at: "2999-12-31T23:59:59.123456789Z",
      side: "native",
      start: 1,
      source: "none",
      log: "n7Kd2pQwZr9xLmTa",
      floor_unknown: true,
      reason: "consumer_missing",
      topics,
    },
  };
}

test("the size of listed topics is their JSON text's, and a record takes exactly the most", () => {
  for (const { name, topics, bytes } of transfer.listed_topics) {
    expect({ name, bytes: envoyListedTopicsSize(topics) }).toEqual({ name, bytes });
  }
  const most = topicsOf(ENVOY_LISTED_TOPICS_MAX_BYTES);
  expect(envoyListedTopicsSize(most)).toBe(ENVOY_LISTED_TOPICS_MAX_BYTES);
  const encoded = encodeEnvoyTransfer(withTopics(most));
  expect(decodeEnvoyTransfer(encoded)).toEqual(withTopics(most));
  const over = topicsOf(ENVOY_LISTED_TOPICS_MAX_BYTES + 1);
  expect(envoyListedTopicsSize(over)).toBe(ENVOY_LISTED_TOPICS_MAX_BYTES + 1);
  expect(() => encodeEnvoyTransfer(withTopics(over))).toThrow("topics of more than 64000 bytes");
});

test("a list is bounded by its bytes and not by its topics", () => {
  const topics = Array.from({ length: 257 }, (_, i) => `notifications.t${i}`);
  expect(decodeEnvoyTransfer(encodeEnvoyTransfer(withTopics(topics)))).toEqual(withTopics(topics));
});

test("a record of the most bytes decodes, and one byte more is refused", () => {
  const text = encodeEnvoyTransfer(withTopics([]));
  const padded = text + " ".repeat(ENVOY_TRANSFER_MAX_BYTES - utf8Bytes(text));
  expect(decodeEnvoyTransfer(padded)).toEqual(withTopics([]));
  expect(() => decodeEnvoyTransfer(`${padded} `)).toThrow(/^transfer/);
});

const TIME = "2999-12-31T23:59:59.123456789Z";
const MOST = Number.MAX_SAFE_INTEGER;

function change(side: "legacy" | "native", more: object = {}): EnvoyTransferChange {
  const made = { transfer: "f".repeat(32), place: MOST, link: "f".repeat(64), at: TIME, side };
  return { ...made, ...more } as EnvoyTransferChange;
}

function start(more: object) {
  const topics = topicsOf(ENVOY_LISTED_TOPICS_MAX_BYTES);
  const log = "l".repeat(64);
  const place = { start: MOST, start_at: TIME, source: "none", log, floor_unknown: true };
  return { ...place, reason: "consumer_missing", topics, ...more };
}

function open(to: "legacy" | "native", step: string, more: object): EnvoyTransfer {
  return {
    v: 3,
    state: "open",
    session: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES),
    transfer: "f".repeat(32),
    to,
    opened_at: TIME,
    run: "f".repeat(32),
    log: "l".repeat(64),
    step,
    step_since: TIME,
    request: { to, after: "f".repeat(64) },
    path_link: "f".repeat(64),
    ...more,
  } as EnvoyTransfer;
}

function losses(bytes: number): readonly EnvoyTransferLoss[] {
  const loss = { since: TIME, access_facts: { projects: [""] } };
  const room = bytes - utf8Bytes(JSON.stringify(loss)) - 1;
  return [{ ...loss, access_facts: { projects: ["x".repeat(room)] } }];
}

function back(leftBytes: number): EnvoyTransferBack {
  const names = Array.from({ length: 20 }, () => "x".repeat(256));
  const left = {
    known: true,
    messages: MOST,
    oldest_at: TIME,
    sessions: names,
    more_sessions: MOST,
    senders: [...names],
    more_senders: true as const,
    subagents: names,
    more_subagents: MOST,
  };
  let over = leftBytes - utf8Bytes(JSON.stringify(left));
  for (let i = 0; over > 0; i++) {
    const quotes = Math.min(over, 256);
    left.senders[i] = '"'.repeat(quotes) + "x".repeat(256 - quotes);
    over -= quotes;
  }
  return {
    end_owed: { stay: MOST, log_id: "l".repeat(97), log_seq: MOST },
    unread_since: TIME,
    left,
    went_to: { session: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES), since: TIME },
    places: { since: TIME },
  };
}

test("the largest record of each kind fits, and no loss or mail left behind past its bytes", () => {
  const other = { transfer: "e".repeat(32) };
  const gone = (bytes: number) =>
    change("legacy", {
      ...start({
        lost: [{ since: TIME, open_start: true }],
        back: { ...back(bytes), places: { since: TIME, until: TIME } },
      }),
      ...other,
      place: MOST,
      continues: MOST - 1,
    });
  const ending = (bytes: number) => open("legacy", "end", { change: endOf(bytes) });
  const endOf = (bytes: number) =>
    change("legacy", start({ lost: [{ since: TIME, open_start: true }], back: back(bytes) }));
  const permitted = (bytes: number) =>
    open("native", "delete", {
      delete: true,
      change: change("native", start({ lost: losses(bytes) })),
    });
  const leaving = (bytes: number) =>
    open("legacy", "read", {
      change: change("legacy"),
      before: change("native", { ...start({ lost: losses(bytes) }), ...other }),
    });
  const returning = (bytes: number) =>
    open("native", "read", { change: change("native"), before: gone(bytes) });
  const lost = `lost of more than ${ENVOY_TRANSFER_LOST_MAX_BYTES} bytes`;
  const left = `left of more than ${ENVOY_TRANSFER_LEFT_MAX_BYTES} bytes`;
  for (const [record, bytes, refusal] of [
    [permitted, ENVOY_TRANSFER_LOST_MAX_BYTES, lost],
    [leaving, ENVOY_TRANSFER_LOST_MAX_BYTES, lost],
    [ending, ENVOY_TRANSFER_LEFT_MAX_BYTES, left],
    [returning, ENVOY_TRANSFER_LEFT_MAX_BYTES, left],
  ] as const) {
    const text = encodeEnvoyTransfer(record(bytes));
    expect(decodeEnvoyTransfer(text)).toEqual(record(bytes));
    expect(utf8Bytes(text)).toBeGreaterThan(80_000);
    expect(refusalOf(() => encodeEnvoyTransfer(record(bytes + 1)))).toEndWith(refusal);
  }
});

test("a session's record has its id as its key, under the bucket of no project", () => {
  for (const { sid, key, subject } of transfer.transfer_keys) {
    expect({ key: envoyTransferKey(sid), subject: transferKeySubject(sid) }).toEqual({
      key,
      subject,
    });
    expect(key).toBe(sid);
    expect(utf8Bytes(subject)).toBeLessThanOrEqual(SUBJECT_MAX_BYTES);
    expect(subjectProject(subject)).toEqual({ project: NO_PROJECT, repo: "", ok: true });
  }
  for (const { name, sid } of transfer.transfer_key_refused) {
    expect(() => envoyTransferKey(sid), name).toThrow();
    expect(() => transferKeySubject(sid), name).toThrow();
  }
});
