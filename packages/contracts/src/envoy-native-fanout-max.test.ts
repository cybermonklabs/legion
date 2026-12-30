import { expect, test } from "bun:test";
import * as f from "./envoy-native-fanout";
import * as c from "./envoy-native-copy";
import { ENVOY_NATIVE_SESSION_ID_MAX_BYTES } from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

const u = "18446744073709551615";
const ns = "9223372036854775807";
const id = "f".repeat(32);
const stream = "s".repeat(64);
const list = { log_seq: u, first_seq: u, write_id: id };
const row = {
  copy: u,
  stored_at: ns,
  mailbox_id: stream,
  log_id: stream,
  log_seq: u,
  message_id: '"'.repeat(256),
  change: u,
  from_change: u,
  list,
  previous_list: list,
  steps: Array(255).fill(u),
  subagent_before_list: { log_seq: u, stored_at: ns },
  ready_owed: true as const,
};

for (const [name, text, max] of [
  ["row", () => f.encodeFanoutRow(row), f.FANOUT_ROW_MAX_BYTES],
  [
    "loss",
    () => f.encodeFanoutLoss({ value: id, before: id, through: u, stream_id: stream }),
    f.FANOUT_LOSS_MAX_BYTES,
  ],
  [
    "place",
    () =>
      f.encodeFanoutPlace({
        log_id: stream,
        log_seq: u,
        log_at: ns,
        mailbox_id: stream,
        mailbox_seq: u,
        named_seq: u,
        named_at: ns,
        empty_at: ns,
      }),
    f.FANOUT_PLACE_MAX_BYTES,
  ],
  ["owner", () => f.encodeFanoutOwner({ process: '"'.repeat(256) }), f.FANOUT_OWNER_MAX_BYTES],
  [
    "behind",
    () =>
      f.encodeFanoutBehind({
        log_id: stream,
        log_seq: u,
        list: `{"a":"${"l".repeat(f.SESSION_LIST_MAX_BYTES - 8)}"}`,
        change: u,
        reason: "rights_not_readable",
      }),
    f.FANOUT_BEHIND_MAX_BYTES,
  ],
  [
    "sign",
    () =>
      f.encodeFanoutSign({
        store: stream,
        bucket: stream,
        seq: u,
        publication_digest: "f".repeat(64),
        stored_at: ns,
      }),
    f.FANOUT_SIGN_MAX_BYTES,
  ],
  [
    "gap",
    () =>
      c.encodeFanoutGap({
        reason: "subagent_mail_before_list",
        last_lost_log_seq: u,
        since: Number.MAX_SAFE_INTEGER,
      }),
    c.FANOUT_GAP_MAX_BYTES,
  ],
] as const) {
  test(`${name} maximal encoding reaches its byte bound`, () => {
    expect(new TextEncoder().encode(text()).length).toBe(max);
  });
}

test("every fanout key subject reaches its maximum", () => {
  const sid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  for (const [key, max] of [
    [f.fanoutRowKey(7, sid), f.FANOUT_ROW_SUBJECT_MAX_BYTES],
    [f.fanoutBehindKey(7, sid), f.FANOUT_BEHIND_SUBJECT_MAX_BYTES],
    [f.fanoutPlaceKey(7), f.FANOUT_PLACE_SUBJECT_MAX_BYTES],
    [f.fanoutOwnerKey(7), f.FANOUT_OWNER_SUBJECT_MAX_BYTES],
    [f.fanoutLossKey("mailboxes"), f.FANOUT_LOSS_SUBJECT_MAX_BYTES],
    [f.fanoutSignKey(7), f.FANOUT_SIGN_SUBJECT_MAX_BYTES],
  ] as const) {
    expect(`$KV.envoy_fanout.${key}`.length).toBe(max);
  }
});

test("the largest copy body reaches its metadata and text bounds", () => {
  const mentions = { s: "m".repeat(c.COPY_MENTION_KEYS_MAX_BYTES - 8) };
  expect(JSON.stringify(mentions).length).toBe(c.COPY_MENTION_KEYS_MAX_BYTES);
  const text = c.encodeCopyBody({
    first_at: Number.MAX_SAFE_INTEGER,
    publication_digest: "f".repeat(64),
    publisher: "legion-daemon",
    mention_dedupe_keys: mentions,
    origin_subject: '"'.repeat(SUBJECT_MAX_BYTES),
    origin_project: "A123456789",
    body: "b".repeat(c.COPY_TEXT_MAX_BYTES - 2),
  });
  expect(new TextEncoder().encode(text).length).toBe(c.COPY_BODY_MAX_BYTES);
});
