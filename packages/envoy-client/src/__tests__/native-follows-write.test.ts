import { expect, test } from "bun:test";
import {
  answer,
  changed,
  hostList,
  knownMail,
  list,
  newFollows,
  nextList,
  remembered,
  restarted,
  saved,
  send,
  signed,
  stored,
  takeAnswer,
  writeOf,
} from "../../test/native/follows-bench";
import { hexId } from "../../test/native/hex-id";
import { change, type Follows, heartbeat, signIn } from "../native/follows";

const OTHER = hexId("another list");
const replaced = (seq: number, topics: readonly string[] = [], log_id = "l1") => ({
  ...list(seq, topics, log_id),
  write: OTHER,
});
const beat = (state: Follows, seq: number, list_write = writeOf(seq)): Follows =>
  heartbeat(state, state, knownMail({ log_id: "l1", list_seq: BigInt(seq), list_write }));
const started = (topics: readonly string[] = ["T"]): Follows =>
  saved(answer(remembered(hostList(topics)), stored(list(11, topics))));

test("FO1.1 and FO20.1: a start names the log, the number and the write that the host has saved", () => {
  const state = started();
  expect(state.savedList?.at).toEqual({ logId: "l1", listSeq: 11n, write: writeOf(11) });
  expect(nextList(restarted(state), 0)).toMatchObject({ start: true, add: [] });
  expect(nextList(restarted(state), 0)?.base).toEqual({
    log_id: "l1",
    list_seq: 11n,
    write: writeOf(11),
  });
});

test("FO1.2: the sign-in after a changed names the write that came with it, and the host saves that", () => {
  const state = answer(remembered(), changed(replaced(12, ["T"])));
  expect(state.news[0]?.news.list?.at).toEqual({ logId: "l1", listSeq: 12n, write: OTHER });
  expect(nextList(saved(state), 0)).toMatchObject({ start: true, whole: false });
  expect(nextList(saved(state), 0)?.base).toEqual({ log_id: "l1", list_seq: 12n, write: OTHER });
});

test("FO20.2 and FO20.3: a program that stops before the save starts from the older list and the waiting follow", () => {
  const follow = { id: "u", topic: "U", kind: "follow" } as const;
  const state = answer(change(started(), [follow]), stored(list(12, ["T", "U"])));
  const again = restarted(state, [follow]);
  expect(nextList(again, 0)?.base).toEqual({ log_id: "l1", list_seq: 11n, write: writeOf(11) });
  const done = saved(answer(saved(answer(again, changed(list(12, ["T", "U"])))), stored(list(13))));
  expect(nextList(done, 0)).toMatchObject({ start: false, add: ["U"] });
});

test("FO22.1 and FO22.4: no_list takes nothing from the saved base, whatever the log is called now", () => {
  const follow = { id: "u", topic: "U", kind: "follow" } as const;
  const state = saved(
    answer(remembered(hostList(["T"]), { changes: [follow] }), {
      status: "no_list",
      last_write: null,
    })
  );
  const whole = nextList(state, 0);
  expect(whole).toMatchObject({ start: true, whole: true, add: ["T"], remove: [] });
  expect(whole?.base).toEqual({ log_id: "l1", list_seq: 10n, write: writeOf(10) });
  const done = saved(answer(state, stored(list(3, ["T"], "l2"))));
  expect(nextList(done, 0)).toMatchObject({ start: false, whole: false, add: ["U"] });
});

test("LO2.3: a list that keeps its number and its write under another log is saved with all three", () => {
  const state = answer(remembered(), changed({ ...list(10, ["T"]), log_id: "l2" }));
  expect(state.news[0]?.news).toMatchObject({ takenOn: [], takenOff: [] });
  expect(state.news[0]?.news.list?.at).toEqual({ logId: "l2", listSeq: 10n, write: writeOf(10) });
  expect(nextList(saved(state), 0)).toMatchObject({ start: true, base: { log_id: "l2" } });
});

for (const topics of [["T"], ["V"]])
  test(`LO14.1 and LO14.2: the own number with another write asks once on the own base, where the topics are ${topics}`, () => {
    let state = started();
    const { firstList } = state;
    expect(nextList(beat(state, 11), 0)).toBeUndefined();
    state = beat(beat(state, 11, OTHER), 11, OTHER);
    const { call, state: out } = send(state);
    expect(call).toMatchObject({ start: false, whole: false, add: [], remove: [] });
    expect(call.base).toEqual({ log_id: "l1", list_seq: 11n, write: writeOf(11) });
    const heard = beat(out, 11, OTHER);
    state = takeAnswer(heard, call, changed(replaced(11, topics)), 0, () => 0);
    expect(state.firstList).toEqual(firstList);
    expect(state.news).toHaveLength(1);
    expect(state.news[0]?.news.list).toMatchObject({
      at: { logId: "l1", listSeq: 11n, write: OTHER },
      topics,
    });
    expect(nextList(beat(saved(state), 11, OTHER), 0)).toBeUndefined();
  });

test("LO14.3 and LO14.4: an own change and a restart name the write of the lost list", () => {
  const follow = { id: "u", topic: "U", kind: "follow" } as const;
  const base = { log_id: "l1", list_seq: 11n, write: writeOf(11) };
  expect(nextList(change(started(), [follow]), 0)?.base).toEqual(base);
  expect(nextList(restarted(started()), 0)?.base).toEqual(base);
});

test("rule 13: a list with the number that a heartbeat named, and another write, leaves its question open", () => {
  const { call, state } = send(signIn(signed(), "start"));
  const heard = beat(state, 12, OTHER);
  const taken = saved(takeAnswer(heard, call, stored(list(12)), 0, () => 0));
  expect(nextList(taken, 0)).toMatchObject({ start: false, add: [], base: { list_seq: 12n } });
  const settled = saved(takeAnswer(heard, call, stored(replaced(12)), 0, () => 0));
  expect(nextList(settled, 0)).toBeUndefined();
});

test("rule 13: a newer list settles the question about the own number with another write", () => {
  const { call, state } = send(signIn(signed(), "start"));
  const taken = saved(takeAnswer(beat(state, 10, OTHER), call, stored(list(11)), 0, () => 0));
  expect(nextList(taken, 0)).toBeUndefined();
});

test("rule 7: a session without a saved list names no base", () => {
  expect(nextList(newFollows({ changes: [], isNew: false }), 0)?.base).toBeNull();
});
