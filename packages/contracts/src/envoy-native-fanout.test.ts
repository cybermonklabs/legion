import { expect, test } from "bun:test";
import * as fanout from "./envoy-native-fanout";

const id = "0123456789abcdef0123456789abcdef";
const store = `${id}.${id}`;
const digest = "a".repeat(64);
const entry = {
  log_seq: 9n,
  write_id: id,
  first_seq: 8n,
  stored_at: 1798400000000000000n,
  log_id: store,
  records_id: store,
};

test("a row holds its numbers up to their bounds as bigints", () => {
  const row = {
    copy: 9007199254740991n,
    stored_at: 9223372036854775807n,
    mailbox_id: store,
    message_id: digest,
    log_id: store,
    log_seq: 9007199254740991n,
    log_time: 9223372036854775807n,
    change: 18446744073709551615n,
    steps: [9007199254740991n, 0n],
  };
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(row))).toEqual(row);
  expect(() => fanout.encodeFanoutRow({ ...row, stored_at: 9223372036854775808n })).toThrow();
  expect(() => fanout.encodeFanoutRow({ ...row, copy: 9007199254740992n })).toThrow();
});

test("a row before its first copy holds the move note, lists, removal and owed ready", () => {
  const row = {
    copy: 0n,
    log_id: store,
    from_change: 4n,
    list: { ...entry, write_before: id },
    previous_list: entry,
    removal_seq: 7n,
    subagent_before_list: { log_seq: 1n, stored_at: 1798300000000000000n },
    ready_owed: { log_seq: 9n, write_id: id },
  };
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(row))).toEqual(row);
  for (const field of [{ stored_at: 0n }, { message_id: digest }, { steps: [] }, { gap: true }])
    expect(() => fanout.encodeFanoutRow({ ...row, ...field } as never)).toThrow();
});

test("a gap row keeps its change and the gap's number where it applies, and no source time", () => {
  const gap = {
    copy: 8n,
    gap: true,
    stored_at: 1n,
    mailbox_id: store,
    message_id: digest,
    log_id: store,
    change: 2n,
    steps: [],
  } as const;
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(gap))).toEqual(gap);
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow({ ...gap, log_seq: 9n }))).toEqual({
    ...gap,
    log_seq: 9n,
  });
  expect(() => fanout.encodeFanoutRow({ ...gap, log_seq: 0n })).toThrow();
  expect(() => fanout.encodeFanoutRow({ ...gap, log_time: 1n })).toThrow();
  const { change: _, ...unchanged } = gap;
  expect(() => fanout.encodeFanoutRow(unchanged as never)).toThrow();
  const { gap: __, ...copy } = gap;
  expect(() => fanout.encodeFanoutRow(copy)).toThrow();
});

test("a sign names its message's digest or its list entry's writer id, exactly one", () => {
  const base = { store, bucket: store, seq: 9n, stored_at: 1798400000000000000n };
  for (const sign of [
    { ...base, publication_digest: digest },
    { ...base, write_id: id },
  ] as const)
    expect(fanout.decodeFanoutSign(fanout.encodeFanoutSign(sign))).toEqual(sign);
  expect(() =>
    fanout.encodeFanoutSign({ ...base, publication_digest: digest, write_id: id } as never)
  ).toThrow();
  expect(() => fanout.encodeFanoutSign(base as never)).toThrow();
});

test("a place names its log message's time exactly while it names a message", () => {
  const place = {
    log_id: store,
    log_seq: 10n,
    log_at: 2n,
    mailbox_id: store,
    mailbox_seq: 11n,
    named_seq: 9n,
    named_log_id: store,
    named_at: 1n,
    empty_at: 0n,
    stopped: { cause: "sign_note", since: 3n },
  } as const;
  expect(fanout.decodeFanoutPlace(fanout.encodeFanoutPlace(place))).toEqual(place);
  const { log_at: _, ...untimed } = place;
  expect(() => fanout.encodeFanoutPlace(untimed)).toThrow();
  expect(() => fanout.encodeFanoutPlace({ ...place, log_seq: 0n })).toThrow();
  expect(fanout.decodeFanoutPlace(fanout.encodeFanoutPlace({ ...untimed, log_seq: 0n }))).toEqual({
    ...untimed,
    log_seq: 0n,
  });
});

test("a first loss value names no earlier one and nothing it holds through", () => {
  const first = { value: id, before: "", through: 0n, at: 1798240800000n, stream_id: id };
  expect(fanout.decodeFanoutLoss(fanout.encodeFanoutLoss(first))).toEqual(first);
  expect(() => fanout.encodeFanoutLoss({ ...first, through: 1n })).toThrow();
});
