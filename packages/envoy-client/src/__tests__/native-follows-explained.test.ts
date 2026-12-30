import { expect, test } from "bun:test";
import {
  answer,
  asStored,
  changed,
  follow,
  hostList,
  list,
  nextList,
  remembered,
  restarted,
  saved,
  send,
  stored,
  takeAnswer,
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import { change, type Follows, isHostAsked, reconnect, signIn } from "../native/follows";

const elsewhere = (topic: string) => ({ topic, reason: "changed_elsewhere" }) as const;
const words = ({ news }: Follows) =>
  news.map((entry) => [entry.news.takenOff, entry.news.takenOn, entry.news.answered]);
const follows = (topics: readonly string[] = ["T"], at = 10): Follows =>
  saved(answer(remembered(hostList(topics, BigInt(at))), stored(list(at, topics))));
const again = { ...follow("f", "T"), wasFollowed: true as const };

test.each([
  ["without the mark", follow("f", "T")],
  ["with the mark", again],
])("rule 10: a topic that was off is told once though a follow of it waits, %s", (_name, word) => {
  const sent = send(change(follows(), [follow("x", "X")]));
  const waiting = change(sent.state, [word]);
  for (const result of [changed(list(12, ["U"])), stored(list(12, ["X"]))]) {
    let state = takeAnswer(waiting, sent.call, result, 0, () => 0);
    expect(state.news.at(-1)?.news.takenOff).toEqual([elsewhere("T")]);
    expect(state.news.at(-1)?.news.takenOn.filter(({ topic }) => topic === "T")).toEqual([]);
    state = saved(state);
    expect(state.savedList?.topics).not.toContain("T");
    expect(nextList(state, 0)?.changes.map(({ id }) => id)).toContain("f");
    const next = send(state);
    state = takeAnswer(next.state, next.call, changed(list(13, ["U"])), 0, () => 0);
    expect(state.news.flatMap(({ news }) => news.takenOff)).not.toContainEqual(elsewhere("T"));
  }
});

test("FO12: a start whose list lacks a topic that a removal took off before the stop tells it, and its follow goes out", () => {
  let state = answer(remembered(hostList(["T"]), { changes: [again] }), changed(list(11)));
  expect(words(state)).toEqual([[[elsewhere("T")], [], []]]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
  state = saved(answer(state, stored(list(11))));
  expect(nextList(state, 0)).toMatchObject({ add: ["T"], changes: [{ id: "f" }] });
});

test("rule 10: a topic that this answer names in later is not told as gone, whether its follow was in the call or not", () => {
  const later = { topics: ["T"], retry_after_ms: 30_000 };
  const sent = send(change(follows(), [follow("f", "T")]));
  const own = takeAnswer(sent.state, sent.call, { ...asStored(12, []), later }, 0, () => 0);
  const start = send(remembered(hostList(["T"]), { changes: [follow("f", "T")] }));
  const whole = takeAnswer(start.state, start.call, { ...asStored(12, []), later }, 0, () => 0);
  for (const state of [own, whole])
    expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual([]);
});

test("rule 10: nothing is told of a topic that a waiting end or an own try without an answer explains", () => {
  const ended = change(follows(), [unfollow("e", "T")]);
  expect(answer(ended, changed(list(12))).news.flatMap(({ news }) => news.takenOff)).toEqual([]);
  const tried = reconnect(send(ended).state);
  const back = change(tried, [follow("f", "T")]);
  const state = answer(back, changed(list(12)));
  expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual([]);
  expect(nextList(saved(state), 0)?.add).toEqual(["T"]);
});

const lost = (state: Follows) => state.news.flatMap(({ news }) => news.takenOff);
const back = (state: Follows): Follows => change(state, [follow("f", "T")]);

test("rule 10: an older end that a changed has answered explains nothing any more", () => {
  const next = back(
    saved(answer(change(follows(), [unfollow("e", "T")]), changed(list(13, ["T"]))))
  );
  const { state, call } = send(next);
  expect(call).toMatchObject({ base: { list_seq: 13n }, add: ["T"], remove: [] });
  const told = takeAnswer(state, call, changed(list(14)), 0, () => 0);
  expect(lost(told)).toEqual([elsewhere("T")]);
  expect(nextList(saved(told), 0)?.add).toEqual(["T"]);
});

test("rule 10: the answered try itself is no try without an answer", () => {
  const { state, call } = send(change(follows(), [unfollow("e", "T")]));
  expect(lost(takeAnswer(back(state), call, changed(list(12)), 0, () => 0))).toEqual([
    elsewhere("T"),
  ]);
  const twice = send(reconnect(state));
  const told = takeAnswer(back(twice.state), twice.call, changed(list(12)), 0, () => 0);
  expect(lost(told)).toEqual([]);
});

test("rule 10: an answer ends the older tries of an end with it", () => {
  const first = send(change(follows(), [unfollow("e", "T")]));
  const heard = saved(answer(reconnect(first.state), changed(list(13, ["T"]))));
  expect(lost(answer(back(heard), changed(list(14))))).toEqual([elsewhere("T")]);
});

test("rule 10: an older end explains again once it has gone out on the newer list without an answer", () => {
  const ended = saved(answer(change(follows(), [unfollow("e", "T")]), changed(list(13, ["T"]))));
  const tried = back(reconnect(send(ended).state));
  expect(lost(answer(tried, changed(list(14))))).toEqual([]);
});

test("rule 10: an end that a stopped program may have sent explains until the first answer", () => {
  const changes = [unfollow("e", "T"), follow("f", "T")];
  const started = remembered(hostList(["T"]), { changes });
  expect(lost(answer(started, changed(list(12))))).toEqual([]);
  const heard = saved(answer(started, changed(list(12, ["T"]))));
  expect(lost(answer(heard, changed(list(13))))).toEqual([elsewhere("T")]);
});

test("rule 10: a refusal of a list that is too large leaves the other tries without an answer", () => {
  const first = send(change(follows(), [unfollow("e", "T"), follow("x", "X")]));
  const { state, call } = send(reconnect(first.state));
  const split = takeAnswer(state, call, "list_too_large", 0, () => 0);
  expect(lost(answer(back(split), changed(list(12))))).toEqual([]);
  const alone = takeAnswer(first.state, first.call, "list_too_large", 0, () => 0);
  expect(lost(answer(back(alone), changed(list(12))))).toEqual([elsewhere("T")]);
});

test("rule 10: a no_list leaves the other tries of an older end without an answer", () => {
  const first = send(change(follows(), [unfollow("e", "T")]));
  const { state, call } = send(reconnect(first.state));
  const noList = { status: "no_list" } as const;
  const gone = saved(takeAnswer(state, call, noList, 0, () => 0));
  expect(lost(answer(back(gone), changed(list(12))))).toEqual([]);
  const alone = saved(takeAnswer(first.state, first.call, noList, 0, () => 0));
  expect(lost(answer(back(alone), changed(list(12))))).toEqual([elsewhere("T")]);
});

test("rule 10: an older follow that a changed has answered explains no topic that is on again", () => {
  const added = change(follows([]), [follow("f", "T")]);
  const next = change(saved(answer(added, changed(list(13)))), [unfollow("e", "T")]);
  const told = answer(next, changed(list(14, ["T"])));
  expect(told.news.flatMap(({ news }) => news.takenOn)).toEqual([elsewhere("T")]);
  expect(nextList(saved(told), 0)?.remove).toEqual(["T"]);
});

test("FO12: a topic that an own try without an answer brought is not told, and its end goes out", () => {
  const tried = reconnect(send(change(follows([]), [follow("f", "T")])).state);
  const state = answer(change(tried, [unfollow("e", "T")]), changed(list(12, ["T"])));
  expect(state.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
  expect(nextList(saved(state), 0)?.remove).toEqual(["T"]);
});

test("FO6: a topic that the host was told is on again, and that is gone, is told, though a follow of it waits without an answer", () => {
  const sent = send(change(follows(["T"], 20), [follow("x", "X")]));
  const lower = takeAnswer(sent.state, sent.call, changed(list(15)), 0, () => 0);
  const restored = wholeListAfterMark(lower, [follow("t", "T")]);
  expect(words(restored)).toEqual([[[], [elsewhere("T")], []]]);
  const tried = reconnect(send(saved(restored)).state);
  const on = saved(answer(tried, changed(list(16, ["T"]))));
  expect(on.savedList?.topics).toEqual(["T"]);
  const gone = answer(on, changed(list(17)));
  expect(words(gone)).toEqual([[[elsewhere("T")], [], []]]);
  expect(nextList(saved(gone), 0)?.add).toContain("T");
});

test.each([
  ["no follow", []],
  ["a waiting follow", [follow("f", "T")]],
  ["a waiting follow with the mark", [again]],
])(
  "FO4: not-known after a lower list tells its missing topic as gone, with %s",
  (_name, changes) => {
    let state = change(follows(["T", "U"], 20), changes);
    const sent = send(change(state, [follow("x", "X")]));
    state = takeAnswer(sent.state, sent.call, changed(list(15, ["U"])), 0, () => 0);
    expect(isHostAsked(state)).toBe(true);
    state = wholeListAfterMark(state, "not-known");
    expect(words(state)).toEqual([[[elsewhere("T")], [], []]]);
    expect(state.news.some(({ news }) => news.followsGone)).toBe(false);
    expect(nextList(state, 0)).toMatchObject({ whole: false, base: { list_seq: 15n } });
    state = saved(state);
    expect(state.savedList?.topics).toEqual(["U"]);
    expect(restarted(state).savedList?.topics).toEqual(["U"]);
  }
);

test("FO4: a waiting follow of a topic that is told as gone goes out after the sign-in that was owed", () => {
  const sent = send(change(follows(["T", "U"], 20), [follow("f", "T")]));
  let state = signIn(sent.state, "start");
  state = takeAnswer(state, sent.call, changed(list(15, ["U"])), 0, () => 0);
  state = wholeListAfterMark(state, "not-known");
  expect(words(state)).toEqual([[[elsewhere("T")], [], []]]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [] });
  state = saved(answer(state, stored(list(15, ["U"]))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T"] });
});

test("rule 13: a topic that the host's list adds back after a lower list is told in takenOn alone", () => {
  const sent = send(change(follows(["T", "U"], 20), [follow("x", "X")]));
  let state = takeAnswer(sent.state, sent.call, changed(list(15, ["U"])), 0, () => 0);
  state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
  expect(words(state)).toEqual([[[], [elsewhere("T")], []]]);
});

test.each([
  ["a topic that the host has, taken off and followed again", ["T"], [], ["T"]],
  ["a topic that the host lacks, followed and taken off again", [], ["T"], []],
])(
  "FO21: two changes of another program under one slow save are both told: %s",
  (_name, before, between, after) => {
    const first = send(change(follows(before), [follow("x", "X")]));
    let state = takeAnswer(first.state, first.call, changed(list(12, between)), 0, () => 0);
    const second = send(state);
    state = takeAnswer(second.state, second.call, changed(list(13, after)), 0, () => 0);
    const lost = [[elsewhere("T")], [], []];
    const back = [[], [elsewhere("T")], []];
    expect(words(state)).toEqual(before.length > 0 ? [lost, back] : [back, lost]);
    expect(saved(state).savedList?.topics).toEqual(after);
  }
);

test.each([
  ["a follow that the host ended since", [], [follow("f", "T")], unfollow("e", "T"), ["T"]],
  ["an end that the host took back since", ["T"], [unfollow("e", "T")], follow("f", "T"), []],
] as const)(
  "rule 10: a stored answer to %s tells no change by another program",
  (_name, topics, words, newer, next) => {
    const { state, call } = send(change(follows(topics), words));
    const told = takeAnswer(change(state, [newer]), call, stored(list(12, next)), 0, () => 0);
    expect(told.news.flatMap(({ news }) => [...news.takenOn, ...news.takenOff])).toEqual([]);
    expect(told.news.flatMap(({ news }) => news.answered)).toEqual([words[0].id]);
  }
);
