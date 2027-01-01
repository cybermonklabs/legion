import { expect, test } from "bun:test";
import * as c from "./envoy-native-copy";
import * as f from "./envoy-native-fanout";
import { headerBlockBytes, JSON_SEQUENCE_MAX, STREAM_ID_MAX_BYTES } from "./envoy-native-frames";
import { SESSION_STORE_ID_MAX_BYTES, SESSION_WORD_MAX_BYTES } from "./envoy-native-session-call";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_LIST_MAX_BYTES,
} from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

const ns = 9223372036854775807n;
const seq = BigInt(JSON_SEQUENCE_MAX);
const id = "f".repeat(32);
const store = "s".repeat(SESSION_STORE_ID_MAX_BYTES);
const digest = "f".repeat(64);
const entry = {
  log_seq: seq,
  write_id: id,
  first_seq: seq,
  write_before: id,
  stored_at: ns,
  log_id: store,
  records_id: store,
};
const sign = { store, bucket: store, seq, stored_at: seq };
const look = { look_sum: "f".repeat(16), look_seq: seq, look_at: seq };
const lookText = `,"look_sum":"${look.look_sum}","look_seq":"${seq}","look_at":"${seq}"`;
const keyPrefix = `$KV.${f.FANOUT_BUCKET}.`;

const bytes = (text: string) => new TextEncoder().encode(text).length;

for (const [name, text, max] of [
  [
    "row",
    () =>
      f.encodeFanoutRow({
        copy: seq,
        gap: true,
        stored_at: ns,
        mailbox_id: store,
        message_id: digest,
        log_id: store,
        log_seq: seq,
        log_time: ns,
        change: seq,
        from_change: seq,
        from_list_log_seq: seq,
        list: entry,
        previous_list: entry,
        removal_seq: seq,
        steps: Array(f.FANOUT_STEPS_MAX).fill(seq),
        subagent_before_list: { log_seq: seq, stored_at: ns },
        ready_owed: { log_seq: seq, write_id: id },
      }),
    f.FANOUT_ROW_MAX_BYTES,
  ],
  [
    "place",
    () =>
      f.encodeFanoutPlace({
        log_id: store,
        log_seq: seq,
        log_at: ns,
        ...look,
        look_at: ns,
        began: { log_id: store, log_seq: seq },
        mailbox_id: store,
        mailbox_seq: seq,
        named_seq: seq,
        named_log_id: store,
        named_at: ns,
        empty_at: ns,
        stopped: { cause: "hub_refused", since: ns },
      }),
    f.FANOUT_PLACE_MAX_BYTES,
  ],
  [
    "owner",
    () => f.encodeFanoutOwner({ process: '"'.repeat(f.FANOUT_PROCESS_MAX_BYTES) }),
    f.FANOUT_OWNER_MAX_BYTES,
  ],
  [
    "behind",
    () =>
      f.encodeFanoutBehind({
        log_id: store,
        log_seq: seq,
        log_at: ns,
        list: `{"a":"${"l".repeat(ENVOY_SESSION_LIST_MAX_BYTES - 8)}"}`,
        list_log_seq: seq,
        list_log_id: store,
        list_write_id: id,
        list_count_from: seq,
        change: seq,
        reason: "rights_not_readable",
        new_session: {
          counts: Array(f.FANOUT_NEW_SESSION_NAMES).fill({ count: seq, last_seq: seq }),
          log_first: seq,
        },
        owes_since: Number.MAX_SAFE_INTEGER,
      }),
    f.FANOUT_BEHIND_MAX_BYTES,
  ],
  ["place sign", () => f.encodeFanoutSign({ ...sign, ...look }), f.FANOUT_SIGN_MAX_BYTES],
  [
    "copy or log sign",
    () => f.encodeFanoutSign({ ...sign, publication_digest: digest }),
    f.FANOUT_SIGN_MAX_BYTES - (bytes(lookText) - bytes(`,"publication_digest":"${digest}"`)),
  ],
  [
    "row-entry sign",
    () => f.encodeFanoutSign({ ...sign, write_id: id }),
    f.FANOUT_SIGN_MAX_BYTES - (bytes(lookText) - bytes(`,"write_id":"${id}"`)),
  ],
  [
    "sign of a time alone",
    () => f.encodeFanoutSign(sign),
    f.FANOUT_SIGN_MAX_BYTES - bytes(lookText),
  ],
  [
    "loss",
    () =>
      f.encodeFanoutLoss({
        value: id,
        before: id,
        through: seq,
        at: seq,
        stream_id: "s".repeat(STREAM_ID_MAX_BYTES),
      }),
    f.FANOUT_LOSS_MAX_BYTES,
  ],
  [
    "listed gap",
    () =>
      c.encodeFanoutGap({
        reason: "chain_not_readable",
        last_lost_log_seq: seq,
        since: Number.MAX_SAFE_INTEGER,
      }),
    c.FANOUT_GAP_MAX_BYTES - (SESSION_WORD_MAX_BYTES - "chain_not_readable".length),
  ],
  [
    "copy body",
    () =>
      c.encodeCopyBody("message", {
        first_at: Number.MAX_SAFE_INTEGER,
        publication_digest: digest,
        publisher: "legion-daemon",
        mention_dedupe_keys: { s: "m".repeat(c.COPY_MENTION_KEYS_MAX_BYTES - 8) },
        origin_subject: '"'.repeat(SUBJECT_MAX_BYTES),
        origin_project: "A123456789",
        protected_projects: [
          ...Array.from(
            { length: c.COPY_PROTECTED_PROJECTS_MAX },
            (_, i) => `A${String(i).padStart(9, "0")}`
          ),
          "login:",
        ],
        source_projects: Array.from(
          { length: c.COPY_SOURCE_PROJECTS_MAX },
          (_, i) => `A${String(i).padStart(9, "0")}`
        ),
        body: "b".repeat(c.COPY_TEXT_MAX_BYTES - 2),
      }),
    c.COPY_BODY_MAX_BYTES,
  ],
  [
    "removal body",
    () => c.encodeRemovalBody({ first_at: Number.MAX_SAFE_INTEGER, origin_project: "A123456789" }),
    c.REMOVAL_BODY_MAX_BYTES,
  ],
] as const) {
  test(`the largest ${name} reaches its byte bound and reads back`, () => {
    expect(bytes(text())).toBe(max);
  });
}

test("the largest signs of all forms read back unchanged", () => {
  for (const value of [
    { ...sign, ...look },
    { ...sign, publication_digest: digest },
    { ...sign, write_id: id },
    sign,
  ])
    expect(f.decodeFanoutSign(f.encodeFanoutSign(value))).toEqual(value);
});

test("one more byte of a bounded field passes no bound", () => {
  expect(() =>
    f.encodeFanoutOwner({ process: "p".repeat(f.FANOUT_PROCESS_MAX_BYTES + 1) })
  ).toThrow();
  expect(() =>
    c.encodeCopyBody("message", {
      first_at: 1,
      publication_digest: digest,
      publisher: "agent",
      mention_dedupe_keys: {},
      origin_subject: "a",
      origin_project: "",
      protected_projects: [],
      body: "b".repeat(c.COPY_TEXT_MAX_BYTES - 1),
    })
  ).toThrow();
});

test("the largest copy and gap header blocks reach their bounds", () => {
  const largest = {
    mailbox_id: store,
    before: seq,
    log_seq: seq,
    log_id: store,
    list_seq: seq,
    message_id: digest,
    kind: "project_removed",
    log_time: ns,
    change: seq,
    first_subject: "s".repeat(SUBJECT_MAX_BYTES),
  } as const;
  expect(headerBlockBytes(c.copyHeaderLines(largest))).toBe(c.COPY_HEADER_BLOCK_MAX_BYTES);
  expect(c.parseCopyHeader(c.copyHeaderLines(largest))).toEqual(largest);
  const { log_seq: _, list_seq: __, log_time: ___, first_subject: ____, ...gap } = largest;
  expect(headerBlockBytes(c.copyHeaderLines({ ...gap, kind: "gap" }))).toBe(
    c.FANOUT_GAP_HEADER_MAX_BYTES
  );
});

test("every fanout key subject reaches its maximum", () => {
  const sid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const row = f.fanoutRowKey(f.FANOUT_SLICES - 1, sid);
  expect(bytes(row)).toBe(f.FANOUT_KEY_MAX_BYTES);
  for (const [key, max] of [
    [row, f.FANOUT_ROW_SUBJECT_MAX_BYTES],
    [f.fanoutBehindKey(f.FANOUT_SLICES - 1, sid), f.FANOUT_BEHIND_SUBJECT_MAX_BYTES],
    [f.fanoutPlaceKey(f.FANOUT_SLICES - 1), f.FANOUT_PLACE_SUBJECT_MAX_BYTES],
    [f.fanoutOwnerKey(f.FANOUT_SLICES - 1), f.FANOUT_OWNER_SUBJECT_MAX_BYTES],
    [f.fanoutSignKey(f.FANOUT_SLICES - 1), f.FANOUT_SIGN_SUBJECT_MAX_BYTES],
    [f.fanoutLossKey("mailboxes"), f.FANOUT_LOSS_SUBJECT_MAX_BYTES],
  ] as const) {
    expect(bytes(`${keyPrefix}${key}`)).toBe(max);
  }
  expect(f.FANOUT_ROW_SUBJECT_MAX_BYTES).toBeLessThanOrEqual(SUBJECT_MAX_BYTES);
});
