import { describe, expect, test } from "bun:test";
import * as subjects from "./envoy-native-subjects";
import * as fanout from "./envoy-native-fanout";

const max = "18446744073709551615";
const ns = "9223372036854775807";
const list = { log_seq: "9", first_seq: "8", write_id: "0123456789abcdef0123456789abcdef" };
const row = {
  copy: "7",
  stored_at: "1798500000000000000",
  mailbox_id: "mailbox",
  log_id: "log",
  log_seq: "10",
  message_id: "message",
  change: "2",
  from_change: "1",
  list,
  previous_list: { ...list, log_seq: "6", first_seq: "6" },
  steps: ["5", "0"],
  subagent_before_list: { log_seq: "1", stored_at: "1798400000000000000" },
};
const place = {
  log_id: "log",
  log_seq: "10",
  mailbox_id: "mailbox",
  mailbox_seq: "11",
  named_seq: "9",
  named_at: "1798500000000000000",
  empty_at: "1798500000000000001",
};

test("the session list subject uses the shared native prefix", () => {
  expect(subjects.ENVOY_SESSION_LIST_PREFIX + "ses_a").toBe("notifications.envoy.list.ses_a");
});

test("fanout keys refuse nonnative ids and slices", () => {
  expect(fanout.fanoutRowKey(7, "ses_a")).toBe("newest.7.ses_a");
  expect(fanout.fanoutPlaceKey(0)).toBe("place.0");
  expect(fanout.fanoutOwnerKey(3)).toBe("owner.3");
  for (const slice of [-1, 8, 1.5, NaN]) {
    expect(() => fanout.fanoutPlaceKey(slice)).toThrow();
    expect(() => fanout.fanoutOwnerKey(slice)).toThrow();
    expect(() => fanout.fanoutRowKey(slice, "ses_a")).toThrow();
  }
  for (const sid of ["", "a.b", "*", "a".repeat(subjects.ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1)]) {
    expect(() => fanout.fanoutRowKey(0, sid)).toThrow();
  }
});

const codecs = [
  ["row", fanout.encodeFanoutRow, fanout.decodeFanoutRow, row],
  ["place", fanout.encodeFanoutPlace, fanout.decodeFanoutPlace, place],
  ["owner", fanout.encodeFanoutOwner, fanout.decodeFanoutOwner, { process: "process-a" }],
] as const;
for (const [name, encode, decode, value] of codecs) {
  describe(name, () => {
    test("round trips decimal values without precision loss", () => {
      expect(decode(encode(value as never))).toEqual(value);
    });
    test("refuses missing, unknown and malformed fields", () => {
      expect(() => decode("{}")).toThrow();
      expect(() => decode(JSON.stringify({ ...value, unknown: true }))).toThrow();
      for (const key of Object.keys(value)) {
        if (["list", "previous_list", "subagent_before_list"].includes(key)) continue;
        expect(() => decode(JSON.stringify({ ...value, [key]: null }))).toThrow();
      }
    });
  });
}

test("rows preserve full uint64 and int64 bounds and refuse overflow", () => {
  const largest = {
    ...row,
    copy: max,
    stored_at: ns,
    log_seq: max,
    change: max,
    from_change: max,
    list: { ...list, log_seq: max, first_seq: max },
    previous_list: { ...list, log_seq: max, first_seq: max },
    steps: Array.from({ length: 255 }, () => max),
    subagent_before_list: { log_seq: max, stored_at: ns },
  };
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(largest))).toEqual(largest);
  for (const copy of ["18446744073709551616", "01", "-1", 9007199254740992]) {
    expect(() => fanout.decodeFanoutRow(JSON.stringify({ ...row, copy }))).toThrow();
  }
  expect(() => fanout.encodeFanoutRow({ ...row, stored_at: "9223372036854775808" })).toThrow();
  expect(() => fanout.encodeFanoutRow({ ...row, steps: Array(256).fill("0") })).toThrow();
});

test("a row before its first copy preserves lists and the subagent note", () => {
  const empty = {
    copy: "0",
    mailbox_id: "mailbox",
    list,
    previous_list: list,
    steps: [],
    subagent_before_list: row.subagent_before_list,
  };
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(empty))).toEqual(empty);
  const zeroes = {
    ...empty,
    stored_at: "0",
    log_id: "",
    log_seq: "0",
    message_id: "",
    change: "0",
    from_change: "0",
  };
  expect(fanout.decodeFanoutRow(JSON.stringify(zeroes))).toEqual(empty);
  expect(() =>
    fanout.decodeFanoutRow(JSON.stringify({ ...empty, message_id: "message" }))
  ).toThrow();
  expect(() => fanout.encodeFanoutRow({ ...empty, steps: ["0"] })).toThrow();
  const { mailbox_id: _, ...withoutMailbox } = empty;
  expect(fanout.decodeFanoutRow(fanout.encodeFanoutRow(withoutMailbox))).toEqual(withoutMailbox);
});

test("a row records an owed ready notice only as true", () => {
  expect(
    fanout.decodeFanoutRow(fanout.encodeFanoutRow({ ...row, ready_owed: true })).ready_owed
  ).toBe(true);
  expect(() => fanout.decodeFanoutRow(JSON.stringify({ ...row, ready_owed: false }))).toThrow();
});

test("a place keeps the log message time apart from the represented copy time", () => {
  const withLogTime = { ...place, log_at: "1798500000000000002" };
  expect(fanout.decodeFanoutPlace(JSON.stringify(withLogTime))).toEqual(withLogTime);
  expect(fanout.decodeFanoutPlace(fanout.encodeFanoutPlace(withLogTime))).toEqual(withLogTime);
  expect(fanout.decodeFanoutPlace(fanout.encodeFanoutPlace(place))).toEqual(place);
  for (const log_at of ["-1", "9223372036854775808", "01", null]) {
    expect(() => fanout.decodeFanoutPlace(JSON.stringify({ ...place, log_at }))).toThrow();
  }
});

test("loss keys name only the log and mailbox streams", () => {
  expect(fanout.fanoutLossKey("log")).toBe("loss.log");
  expect(fanout.fanoutLossKey("mailboxes")).toBe("loss.mailboxes");
  for (const store of ["", "mailbox", "LOG", "log.other", "log\n"])
    expect(() => fanout.fanoutLossKey(store)).toThrow();
  const first = {
    value: "0123456789abcdef0123456789abcdef",
    before: "",
    through: "0",
    stream_id: "log",
  };
  expect(fanout.decodeFanoutLoss(fanout.encodeFanoutLoss(first))).toEqual(first);
});
