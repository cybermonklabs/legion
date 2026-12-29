import { expect, test } from "bun:test";
import * as c from "./envoy-native-copy";
import * as f from "./envoy-native-fanout";
import {
  headerBlockBytes,
  JSON_SEQUENCE_MAX,
  STORE_IDENTITY_MAX_BYTES,
  STREAM_ID_MAX_BYTES,
} from "./envoy-native-frames";
import { FANOUT_BUCKET } from "./envoy-native-marks";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_LIST_MAX_BYTES,
} from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

const u = 18446744073709551615n;
const ns = 9223372036854775807n;
const seq = BigInt(JSON_SEQUENCE_MAX);
const id = "f".repeat(32);
const store = "s".repeat(STORE_IDENTITY_MAX_BYTES);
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
const sign = { store, bucket: store, seq, stored_at: ns };
const keyPrefix = `$KV.${FANOUT_BUCKET}.`;

const bytes = (text: string) => new TextEncoder().encode(text).length;

for (const [name, text, max] of [
  [
    "row",
    () =>
      f.encodeFanoutRow({
        copy: seq,
        stored_at: ns,
        mailbox_id: store,
        message_id: digest,
        log_id: store,
        log_seq: seq,
        log_time: ns,
        change: u,
        from_change: seq,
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
        began: { log_id: store, log_seq: seq },
        mailbox_id: store,
        mailbox_seq: seq,
        named_seq: seq,
        named_log_id: store,
        named_at: ns,
        empty_at: ns,
        stopped: { cause: "mailboxes_full", since: ns },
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
        list: `{"a":"${"l".repeat(ENVOY_SESSION_LIST_MAX_BYTES - 8)}"}`,
        list_log_seq: seq,
        list_log_id: store,
        list_write_id: id,
        list_count_from: seq,
        change: u,
        reason: "rights_not_readable",
        new_session: {
          counts: Array(f.FANOUT_NEW_SESSION_NAMES).fill({ count: seq, last_seq: seq }),
          log_first: seq,
        },
      }),
    f.FANOUT_BEHIND_MAX_BYTES,
  ],
  [
    "copy or log sign",
    () => f.encodeFanoutSign({ ...sign, publication_digest: digest }),
    f.FANOUT_SIGN_MAX_BYTES,
  ],
  [
    "row-entry sign",
    () => f.encodeFanoutSign({ ...sign, write_id: id }),
    f.FANOUT_SIGN_MAX_BYTES -
      (bytes(`"publication_digest":"${digest}"`) - bytes(`"write_id":"${id}"`)),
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
    c.FANOUT_GAP_MAX_BYTES - (64 - "chain_not_readable".length),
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

test("the largest signs of both forms read back unchanged", () => {
  for (const value of [
    { ...sign, publication_digest: digest },
    { ...sign, write_id: id },
  ] as const)
    expect(f.decodeFanoutSign(f.encodeFanoutSign(value))).toEqual(value);
});

test("the largest gap entry holds a reason of 64 characters, and one of 65 is refused", () => {
  const gap = (reason: string) =>
    `{"reason":"${reason}","last_lost_log_seq":"${seq}","since":${Number.MAX_SAFE_INTEGER}}`;
  const largest = gap("z".repeat(64));
  expect(bytes(largest)).toBe(c.FANOUT_GAP_MAX_BYTES);
  expect(c.decodeFanoutGap(largest).reason).toBe("z".repeat(64));
  expect(() => c.decodeFanoutGap(gap("z".repeat(65)))).toThrow();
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
    change: u,
  } as const;
  expect(headerBlockBytes(c.copyHeaderLines(largest))).toBe(c.COPY_HEADER_BLOCK_MAX_BYTES);
  expect(c.parseCopyHeader(c.copyHeaderLines(largest))).toEqual(largest);
  const { log_seq: _, list_seq: __, log_time: ___, ...gap } = largest;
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
