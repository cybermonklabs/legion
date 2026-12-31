import { expect, test } from "bun:test";
import {
  answer,
  asStored,
  changed,
  follow,
  forgotten,
  hostList,
  knownMail,
  list,
  newFollows,
  nextList,
  remembered,
  saved,
  send,
  signed,
  stored,
  takeAnswer,
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import {
  change,
  type Follows,
  heartbeat,
  isHostAsked,
  type ListCall,
  retryList,
  signIn,
  underLog,
} from "../native/follows";

const off = (...topics: readonly string[]) => new Map([["private_project", topics]]);
const beat = (state: Follows, seq: number, taken = off(), log_id = "l1"): Follows =>
  heartbeat(state, state, knownMail({ log_id, list_seq: BigInt(seq), taken_off: taken }));
const moved = (): Follows =>
  saved(answer(signed([follow("a", "A")]), { ...asStored(11, ["A", "T"]), added: ["T"] }));
const words = (state: Follows) =>
  state.news.map(({ news }) => [news.takenOff.map(({ topic }) => topic), news.answered]);

test("rules 10 and 25: a topic that a move brought is never named in saved, and a later removal of it is once it is saved", () => {
  let state = moved();
  expect(nextList(state, 0)).toBeUndefined();
  state = change(state, [follow("b", "B")]);
  expect(nextList(state, 0)).toMatchObject({ add: ["B"], saved: [] });
  state = answer(state, changed({ ...list(12, ["A"]), taken_off: off("T") }));
  expect(words(state)).toEqual([[["T"], []]]);
  expect(nextList(state, 0)).toMatchObject({ add: ["B"], saved: [] });
  expect(nextList(saved(state), 0)?.saved).toEqual(["T"]);
});

test("rule 10: the answer to a call from before a removal was saved leaves its topic for the next call to name", () => {
  const sent = send(change(moved(), [follow("b", "B")]));
  expect(sent.call.saved).toEqual([]);
  let state = saved(beat(sent.state, 11, off("T")));
  state = saved(
    takeAnswer(state, sent.call, stored({ ...list(12, ["A"]), taken_off: off("T") }), 0, () => 0)
  );
  expect(nextList(state, 0)?.saved).toEqual(["T"]);
  const next = send(state);
  state = saved(takeAnswer(next.state, next.call, stored(list(13, ["A"])), 0, () => 0));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 10: the answer to a call that acknowledged one removal ends no later one of the topic", () => {
  let state = saved(answer(signed([follow("t", "T")]), stored(list(11, ["T"]))));
  state = saved(beat(state, 11, off("T")));
  const sent = send(state);
  expect(sent.call.saved).toEqual(["T"]);
  state = saved(beat(beat(sent.state, 11), 11, off("T")));
  state = saved(
    takeAnswer(state, sent.call, stored({ ...list(12), taken_off: off("T") }), 0, () => 0)
  );
  expect(nextList(state, 0)?.saved).toEqual(["T"]);
});

const LATER = { topics: ["T"], retry_after_ms: 30_000 };
const deferred = (
  newer: Parameters<typeof change>[1] = [],
  waiting = follow("f", "T")
): Follows => {
  let state = saved(answer(remembered(hostList(["T"], 11n)), stored(list(12, ["T"]))));
  state = forgotten(change(state, [waiting]));
  const sent = send(state);
  expect(sent.call).toMatchObject({ whole: true, add: ["T"] });
  state = change(sent.state, newer);
  return saved(takeAnswer(state, sent.call, { ...asStored(13, []), later: LATER }, 0, () => 0));
};

test("rule 7: a follow that waited when the whole list went out waits for the time that later names", () => {
  const state = deferred();
  expect([...state.changes.values()].map(({ id }) => id)).toEqual(["f"]);
  expect(nextList(state, 29_999)).toBeUndefined();
  expect(nextList(state, 30_000)).toMatchObject({ add: ["T"], changes: [{ id: "f" }] });
});

test("rule 11: a newer follow of a topic in later waits until the same time, whether it came before the answer or after it", () => {
  const sent = send(signed([follow("a", "T")]));
  const later = { ...asStored(11, []), later: LATER };
  const meanwhile = takeAnswer(
    change(sent.state, [follow("g", "T")]),
    sent.call,
    later,
    0,
    () => 0
  );
  const after = change(
    takeAnswer(sent.state, sent.call, later, 0, () => 0),
    [follow("g", "T")]
  );
  for (const state of [saved(meanwhile), saved(after), deferred([follow("g", "T")])]) {
    expect(nextList(state, 29_999)).toBeUndefined();
    expect(nextList(state, 30_000)).toMatchObject({ add: ["T"], changes: [{ id: "g" }] });
    expect(nextList(change(state, [unfollow("e", "T")]), 0)).toMatchObject({ remove: ["T"] });
    const again = change(state, [unfollow("e", "T"), follow("h", "T")]);
    expect(nextList(again, 0)).toMatchObject({ add: ["T"], changes: [{ id: "h" }] });
  }
  const over = change(
    takeAnswer(sent.state, sent.call, later, 0, () => 0),
    [unfollow("e", "T")]
  );
  expect(nextList(saved(answer(over, stored(list(12)))), Infinity)).toBeUndefined();
  const ended = change(sent.state, [unfollow("e", "T")]);
  expect(
    nextList(
      takeAnswer(ended, sent.call, later, 0, () => 0),
      0
    )
  ).toMatchObject({
    remove: ["T"],
  });
  expect(nextList(deferred([], unfollow("e", "T")), 0)).toMatchObject({ remove: ["T"] });
  expect(nextList(deferred([unfollow("e", "T")]), 0)).toMatchObject({ remove: ["T"] });
});

test("rule 11: a second word in later does not shorten the first", () => {
  const known = saved(answer(remembered(hostList(["T"], 11n)), stored(list(12, ["T"]))));
  const first = { ...asStored(13, ["T"]), later: LATER };
  const waiting = saved(answer(change(known, [follow("f", "T")]), first));
  const later = { topics: ["T"], retry_after_ms: 1_000 };
  const state = saved(answer(forgotten(beat(waiting, 14)), { ...asStored(14, []), later }));
  expect(nextList(state, 29_999)).toBeUndefined();
  expect(nextList(state, 30_000)).toMatchObject({ add: ["T"], changes: [{ id: "f" }] });
});

test("rule 11: a follow from the host's whole list keeps the wait of a topic in later", () => {
  const marked = { ...follow("a", "T"), wasFollowed: true as const };
  let state = answer(signed([marked]), { ...asStored(11, []), later: LATER });
  state = beat(saved(state), 11, off("T"));
  expect(words(state)).toEqual([[["T"], ["a"]]]);
  state = saved(wholeListAfterMark(state, [follow("n", "T")]));
  expect(nextList(state, 29_999)?.add ?? []).toEqual([]);
  expect(nextList(state, 30_000)).toMatchObject({ add: ["T"], changes: [{ id: "n" }] });
});

test("rule 13: another log that a heartbeat names leaves the first list of this one", () => {
  let state = saved(answer(remembered(), stored(list(5_000_000))));
  state = beat(state, 3, off(), "l2");
  expect(nextList(state, 0)).toMatchObject({ start: true, base: null });
  state = saved(answer(state, stored(list(90_211))));
  expect(state.firstList?.list_seq).toBe(5_000_000n);
  state = saved(answer(beat(state, 4, off(), "l2"), stored(list(5, [], "l2"))));
  expect(state.firstList).toMatchObject({ log_id: "l2", list_seq: 5n });
});

test("rule 7: a follow that was too long alone, or whose topic the service removed, is not kept apart any more", () => {
  const words2 = [follow("a", "A"), { ...follow("t", "T"), wasFollowed: true as const }];
  let state = answer(signed(words2), "list_too_large");
  expect(state.split.map(({ ids }) => ids)).toEqual([["a"], ["t"]]);
  state = saved(answer(state, "list_too_large"));
  expect(state.split.map(({ ids }) => ids)).toEqual([["t"]]);
  state = saved(beat(state, 11, off("T")));
  expect(state.changes.size).toBe(0);
  expect(state.split.map(({ ids }) => ids)).toEqual([]);
});

test("rule 13: each copy and heartbeat of another log asks for one sign-in together, until that is stored", () => {
  const state = saved(answer(remembered(), stored(list(11))));
  const asked = underLog(state, "l2");
  expect(asked.debtCount).toBe(state.debtCount + 1);
  const sent = send(asked);
  expect(sent.call).toMatchObject({ start: true, whole: false, base: null });
  expect(beat(underLog(sent.state, "l2"), 3, off(), "l2")).toEqual(sent.state);
  const done = saved(takeAnswer(sent.state, sent.call, stored(list(3, [], "l2")), 0, () => 0));
  expect(underLog(done, "l2")).toBe(done);
  expect(nextList(done, 0)).toBeUndefined();
  expect(nextList(underLog(done, "l1"), 0)).toMatchObject({ start: true, base: null });
});

test("rule 7: before the first answer another log changes nothing, so the saved base goes out", () => {
  const state = remembered(hostList(["T"], 10n));
  const heard = underLog(beat(state, 3, off(), "l2"), "l2");
  expect(nextList(heard, 0)).toMatchObject({ start: true, base: { log_id: "l1", list_seq: 10n } });
  const lost = answer(heard, { status: "no_list", last_write: null });
  expect(isHostAsked(saved(lost))).toBe(false);
  expect(nextList(saved(lost), 0)).toMatchObject({ whole: true, add: ["T"] });
});

test("rule 13: a heartbeat of another log during the first sign-in asks for no list, and the next one signs in", () => {
  const { state, call } = send(remembered(hostList(["T"], 10n)));
  const heard = beat(state, 3, new Map(), "l2");
  const signed = saved(takeAnswer(heard, call, stored(list(11, ["T"])), 0, () => 0));
  expect(nextList(signed, 0)).toBeUndefined();
  expect(nextList(beat(signed, 3, new Map(), "l2"), 0)).toMatchObject({
    start: true,
    whole: false,
    base: null,
  });
});

test("LO16: a live copy of another log begins the sign-in also while the host is asked, and a heartbeat does not", () => {
  let state = saved(answer(remembered(hostList(["T"], 11n)), stored(list(12, ["T"]))));
  state = answer(change(state, [follow("a", "A")]), changed(list(8)));
  expect(isHostAsked(state)).toBe(true);
  expect(beat(state, 3, off(), "l2")).toEqual(state);
  const named = underLog(state, "l2");
  expect(named.debts.start).toBeDefined();
  const next = nextList(saved(wholeListAfterMark(named, [follow("t", "T")])), 0);
  expect(next).toMatchObject({ start: true, base: { log_id: "l1", list_seq: 8n } });
});

test("MV2: a topic of the old path in later is followed too, where a whole list was answered", () => {
  const state = forgotten(
    signIn(answer(remembered(hostList(["T"], 11n)), stored(list(12, ["T"]))), "start")
  );
  const later = { topics: ["T", "X"], retry_after_ms: 30_000 };
  const next = answer(state, { ...asStored(13, []), later });
  expect([...next.changes.keys()]).toEqual(["T", "X"]);
});

test("rule 10: a removal that is over before its save is not named in saved, also of a topic that a move brought", () => {
  const wish = follow("b", "B");
  let state = answer(change(moved(), [wish]), changed({ ...list(12, ["A"]), taken_off: off("T") }));
  state = answer(state, changed(list(13, ["A", "T"])));
  expect(words(state)).toEqual([
    [["T"], []],
    [[], []],
  ]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ add: ["B"], saved: [] });
});

test("rule 10: a topic that the service adds after its saved removal comes with the service's own reason", () => {
  let state = saved(answer(signed([follow("t", "T")]), stored(list(11, ["T"]))));
  state = saved(beat(state, 11, off("T")));
  const back = answer(state, { ...asStored(12, ["T"]), added: ["T"] });
  expect(back.news.flatMap(({ news }) => news.takenOn)).toEqual([{ topic: "T", reason: "move" }]);
});

test("rule 13: while the whole list is owed, another log gives up no list that is out", () => {
  const state = saved(answer(remembered(hostList(["T"], 11n)), stored(list(12, ["T"]))));
  const whole = send(forgotten(change(state, [follow("a", "A")])));
  expect(whole.call.whole).toBe(true);
  expect(underLog(whole.state, "l2")).toBe(whole.state);
  expect(beat(whole.state, 3, off(), "l2")).toEqual(whole.state);
});

const toldAndNamedAgain = (log: string, seq: number): { state: Follows; call: ListCall } => {
  let state = saved(answer(signed([follow("t", "T")]), stored(list(11, ["T"]))));
  state = change(state, [follow("a", "A")]);
  const sent = send(state);
  return { state: beat(beat(sent.state, 12, off("T")), seq, off("T"), log), call: sent.call };
};

test("rule 10: a list between two that named the removal brings no topic back", () => {
  const { state, call } = toldAndNamedAgain("l1", 14);
  expect(words(state)).toEqual([[["T"], []]]);
  const between = takeAnswer(state, call, changed(list(13, ["T"])), 0, () => 0);
  expect(between.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
  expect(saved(between).savedList?.topics).toEqual([]);
  const newer = takeAnswer(state, call, changed(list(15, ["T"])), 0, () => 0);
  expect(newer.news.flatMap(({ news }) => news.takenOn)).toEqual([
    { topic: "T", reason: "changed_elsewhere" },
  ]);
});

test("rule 10: an older heartbeat that names the removal leaves the newest list that named it", () => {
  const { state, call } = toldAndNamedAgain("l1", 14);
  const late = beat(state, 12, off("T"));
  const between = takeAnswer(late, call, changed(list(13, ["T"])), 0, () => 0);
  expect(between.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
});

test("rule 10: a heartbeat without a list number cannot erase the newest numbered removal", () => {
  const { state, call } = toldAndNamedAgain("l1", 14);
  const late = heartbeat(
    state,
    state,
    knownMail({ log_id: "l1", list_seq: null, taken_off: off("T") })
  );
  const newer = takeAnswer(late, call, changed(list(15, ["T"])), 0, () => 0);
  expect(newer.news.flatMap(({ news }) => news.takenOn)).toEqual([
    { topic: "T", reason: "changed_elsewhere" },
  ]);
});

test("rule 14: the end names the list of an answer that a sign-in for another log has overtaken", () => {
  const first = send(change(signed(), [follow("a", "A")]));
  const second = send(retryList(first.state));
  const state = underLog(second.state, "l2");
  const named = takeAnswer(state, second.call, stored(list(12, ["A"])), 0, () => 0);
  expect(named).toEqual({ ...state, newestList: { id: "list-12", call: second.call.call } });
  expect(takeAnswer(named, first.call, changed(list(11)), 0, () => 0)).toEqual(named);
  for (const word of ["list_too_large", { status: "no_list", last_write: null }] as const)
    expect(takeAnswer(state, second.call, word, 0, () => 0)).toEqual(state);
});

test("rule 14: the end names the list of an older try that is answered after a no_list", () => {
  const first = send(newFollows({ changes: [], isNew: false }));
  const second = send(retryList(first.state));
  const asked = takeAnswer(
    second.state,
    second.call,
    { status: "no_list", last_write: null },
    0,
    () => 0
  );
  const late = takeAnswer(asked, first.call, stored(list(11)), 0, () => 0);
  expect(late).toEqual({ ...asked, newestList: { id: "list-11", call: first.call.call } });
});
