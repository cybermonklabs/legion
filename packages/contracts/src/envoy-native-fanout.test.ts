import { expect, test } from "bun:test";
import { decodeFanoutGap } from "./envoy-native-copy";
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
    change: 9007199254740991n,
    steps: [9007199254740991n, 0n],
  };
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(row))).toEqual(row);
});

test("a row before its first copy holds the move note, lists, removal and owed ready", () => {
  const row = {
    copy: 0n,
    log_id: store,
    from_change: 4n,
    from_list_log_seq: 9n,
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

test("a gap row keeps its change, and a log number with the one time that says where it came from", () => {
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
  for (const row of [
    gap,
    { ...gap, log_seq: 9n, log_time: 1n },
    { ...gap, log_seq: 9n, gap_at: 1n },
  ])
    expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(row))).toEqual(row);
  for (const row of [
    { ...gap, log_seq: 0n, gap_at: 1n },
    { ...gap, log_time: 1n },
    { ...gap, gap_at: 1n },
    { ...gap, log_seq: 9n },
    { ...gap, log_seq: 9n, log_time: 1n, gap_at: 1n },
  ])
    expect(() => fanout.encodeFanoutRow(row)).toThrow();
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
    began: { log_id: store, log_seq: 0n },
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

test("a place holds the three values of the look's start together, or none of them", () => {
  const place = {
    log_id: store,
    log_seq: 10n,
    log_at: 2n,
    began: { log_id: store, log_seq: 0n },
    mailbox_id: store,
    mailbox_seq: 11n,
    named_seq: 0n,
    empty_at: 0n,
  } as const;
  const look = { look_sum: "00c1e0a9b4d3f2e1", look_seq: 7n, look_at: 1n } as const;
  for (const value of [
    place,
    { ...place, ...look },
    { ...place, ...look, look_at: 0n },
    { ...place, ...look, look_seq: 10n },
  ])
    expect(fanout.decodeFanoutPlace(fanout.encodeFanoutPlace(value))).toEqual(value);
  for (const name of Object.keys(look) as (keyof typeof look)[]) {
    const { [name]: one, ...others } = look;
    expect(() => fanout.encodeFanoutPlace({ ...place, ...others }), `without ${name}`).toThrow();
    expect(() => fanout.encodeFanoutPlace({ ...place, [name]: one }), `${name} alone`).toThrow();
  }
  expect(() => fanout.encodeFanoutPlace({ ...place, ...look, look_seq: 11n })).toThrow(
    "look_seq is above log_seq"
  );
});

test("a behind mark holds the time of an owed gap as the gap itself would", () => {
  const mark = {
    log_id: store,
    log_seq: 10n,
    list: "{}",
    list_log_seq: 9n,
    list_log_id: store,
    list_write_id: id,
    list_count_from: 7n,
    change: 2n,
    reason: "mailbox_refuses",
  } as const;
  const { since } = decodeFanoutGap('{"reason":"stood_still","since":1798240800000}');
  for (const value of [mark, { ...mark, owes_since: since }])
    expect(fanout.decodeFanoutBehind(fanout.encodeFanoutBehind(value))).toEqual(value);
  expect(() => fanout.encodeFanoutBehind({ ...mark, owes_since: 0 })).toThrow();
});

test("a first loss value names no earlier one and nothing it holds through", () => {
  const first = { value: id, before: "", through: 0n, at: 1798240800000n, stream_id: id };
  expect(fanout.decodeFanoutLoss(fanout.encodeFanoutLoss(first))).toEqual(first);
  expect(() => fanout.encodeFanoutLoss({ ...first, through: 1n })).toThrow();
});
