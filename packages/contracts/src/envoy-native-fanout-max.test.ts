import { expect, test } from "bun:test";
import * as c from "./envoy-native-copy";
import * as f from "./envoy-native-fanout";
import { headerBlockBytes, STORE_IDENTITY_MAX_BYTES } from "./envoy-native-frames";
import {
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  ENVOY_SESSION_LIST_MAX_BYTES,
} from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

const u = 18446744073709551615n;
const ns = 9223372036854775807n;
const id = "f".repeat(32);
const store = "s".repeat(STORE_IDENTITY_MAX_BYTES);
const digest = "f".repeat(64);
const entry = {
  log_seq: u,
  write_id: id,
  first_seq: u,
  write_before: id,
  stored_at: ns,
  log_id: store,
  records_id: store,
};

const bytes = (text: string) => new TextEncoder().encode(text).length;

for (const [name, text, max] of [
  [
    "row",
    () =>
      f.encodeFanoutRow({
        copy: u,
        stored_at: ns,
        mailbox_id: store,
        message_id: digest,
        log_id: store,
        log_seq: u,
        log_time: ns,
        change: u,
        from_change: u,
        list: entry,
        previous_list: entry,
        removal_seq: u,
        steps: Array(f.FANOUT_STEPS_MAX).fill(u),
        subagent_before_list: { log_seq: u, stored_at: ns },
        ready_owed: { log_seq: u, write_id: id },
      }),
    f.FANOUT_ROW_MAX_BYTES,
  ],
  [
    "place",
    () =>
      f.encodeFanoutPlace({
        log_id: store,
        log_seq: u,
        log_at: ns,
        mailbox_id: store,
        mailbox_seq: u,
        named_seq: u,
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
        log_seq: u,
        list: `{"a":"${"l".repeat(ENVOY_SESSION_LIST_MAX_BYTES - 8)}"}`,
        list_log_seq: u,
        list_log_id: store,
        list_write_id: id,
        list_count_from: u,
        change: u,
        reason: "rights_not_readable",
        new_session: {
          counts: Array(f.FANOUT_NEW_SESSION_NAMES).fill({ count: u, last_seq: u }),
          log_first: u,
        },
      }),
    f.FANOUT_BEHIND_MAX_BYTES,
  ],
  [
    "sign",
    () =>
      f.encodeFanoutSign({
        store,
        bucket: store,
        seq: u,
        publication_digest: digest,
        stored_at: ns,
      }),
    f.FANOUT_SIGN_MAX_BYTES,
  ],
  [
    "loss",
    () =>
      f.encodeFanoutLoss({ value: id, before: id, through: u, at: u, stream_id: "s".repeat(64) }),
    f.FANOUT_LOSS_MAX_BYTES,
  ],
  [
    "gap",
    () =>
      c.encodeFanoutGap({
        reason: "chain_not_readable",
        last_lost_log_seq: u,
        since: Number.MAX_SAFE_INTEGER,
      }),
    c.FANOUT_GAP_MAX_BYTES,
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
] as const) {
  test(`the largest ${name} reaches its byte bound and reads back`, () => {
    expect(bytes(text())).toBe(max);
  });
}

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
    before: u,
    log_seq: u,
    log_id: store,
    list_seq: u,
    message_id: digest,
    kind: "project_removed",
    log_time: ns,
    change: u,
  } as const;
  expect(headerBlockBytes(c.copyHeaderLines(largest))).toBe(c.COPY_HEADER_BLOCK_MAX_BYTES);
  expect(c.parseCopyHeader(c.copyHeaderLines(largest))).toEqual(largest);
  expect(headerBlockBytes(c.copyHeaderLines({ ...largest, kind: "gap" }))).toBe(
    c.FANOUT_GAP_HEADER_MAX_BYTES
  );
});

test("every fanout key subject reaches its maximum", () => {
  const sid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  for (const [key, max] of [
    [f.fanoutRowKey(f.FANOUT_SLICES - 1, sid), f.FANOUT_ROW_SUBJECT_MAX_BYTES],
    [f.fanoutBehindKey(f.FANOUT_SLICES - 1, sid), f.FANOUT_BEHIND_SUBJECT_MAX_BYTES],
    [f.fanoutPlaceKey(f.FANOUT_SLICES - 1), f.FANOUT_PLACE_SUBJECT_MAX_BYTES],
    [f.fanoutOwnerKey(f.FANOUT_SLICES - 1), f.FANOUT_OWNER_SUBJECT_MAX_BYTES],
    [f.fanoutSignKey(f.FANOUT_SLICES - 1), f.FANOUT_SIGN_SUBJECT_MAX_BYTES],
    [f.fanoutLossKey("mailboxes"), f.FANOUT_LOSS_SUBJECT_MAX_BYTES],
  ] as const) {
    expect(`$KV.envoy_fanout.${key}`.length).toBe(max);
  }
});
