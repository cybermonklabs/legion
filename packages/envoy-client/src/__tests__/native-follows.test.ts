import { describe, expect, test } from "bun:test";
import {
  answer,
  besidesId,
  changed,
  follow,
  forgotten,
  hostList,
  knownMail,
  list,
  marks,
  newFollows,
  nextList,
  pageEnded,
  remembered,
  saved,
  send,
  signed,
  stored,
  takeAnswer,
  wholeListAfterMark,
  writeOf,
} from "../../test/native/follows-bench";
import {
  change,
  heartbeat,
  isHostAsked,
  isRecoveryOpen,
  reconnect,
  retryList,
  signIn,
} from "../native/follows";
import { askEndFailed, endAsk, pastGaps } from "../native/list-save";

describe("sign-in and recovery", () => {
  test("FO1, FO2: the sign-in has no changes and unanswered local words follow stored", () => {
    const state = newFollows({ changes: [follow("a")], isNew: false });
    expect(nextList(state, 0)).toMatchObject({
      start: true,
      whole: false,
      base: null,
      add: [],
      remove: [],
    });
    const started = saved(answer(state, stored(list(10, ["other"]))));
    expect(nextList(started, 0)).toMatchObject({
      start: false,
      whole: false,
      add: ["a"],
      remove: [],
    });
    expect(started.firstList).toEqual({ log_id: "l1", list_seq: 10n, write: writeOf(10) });
  });
  test("FO3, FO4: changed adopts the service list, not the host's old conversation", () => {
    let state = answer(
      newFollows({ changes: [follow("local")], isNew: false }),
      changed(list(20, ["remote"]))
    );
    state = saved(state);
    expect(nextList(state, 0)).toMatchObject({
      start: true,
      add: [],
      remove: [],
      base: { log_id: "l1", list_seq: 20n },
    });
    expect(state.news).toEqual([]);
    state = saved(answer(state, stored(list(21, ["remote"]))));
    expect(nextList(state, 0)?.add).toEqual(["local"]);
  });
  test("FO4: not-known waits for the host to save followsGone before the empty whole list", () => {
    let state = answer(newFollows({ changes: [], isNew: false }), {
      status: "no_list",
      last_write: null,
    });
    expect(isHostAsked(state)).toBe(false);
    state = saved(state);
    expect(isHostAsked(state)).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
    state = wholeListAfterMark(state, "not-known");
    expect(state.news[0]?.news.followsGone).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
    state = saved(state);
    expect(state.listWasAsked).toBe(true);
    expect(isRecoveryOpen(state)).toBe(true);
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, add: [], base: null });
  });
  test("FO5: only no_list asks the host for a durable whole list", () => {
    let state = forgotten(newFollows({ changes: [], isNew: false }));
    state = wholeListAfterMark(state, [follow("x"), follow("y")]);
    expect(state.listWasAsked).toBe(true);
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, add: ["x", "y"] });
    state = saved(answer(state, stored(list(20, ["x", "y"]))));
    expect(nextList(state, 0)).toBeUndefined();
    state = pageEnded(state);
    expect(marks(state)).toEqual(["end"]);
    expect(state.listWasAsked).toBe(true);
    expect(saved(state).listWasAsked).toBe(false);
  });
  test("FO5: a remembered list goes out once the host has saved that it was asked", () => {
    let state = answer(remembered(), { status: "no_list", last_write: null });
    expect(nextList(state, 0)).toBeUndefined();
    expect(marks(state)).toEqual(["mark"]);
    state = saved(state);
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, add: ["T"] });
    state = saved(answer(state, stored(list(20, ["T"]))));
    expect(state.listWasAsked).toBe(true);
    const restart = remembered(hostList(), { listWasAsked: true });
    expect(saved(answer(restart, stored(list(21)))).listWasAsked).toBe(true);
  });
  test("FO5: a second loss of the list asks for no second mark, and an older end of it changes nothing", () => {
    const ended = pageEnded(remembered(hostList(), { listWasAsked: true }));
    const [end] = ended.news;
    const { state: open, call } = send(ended);
    const lost = (saving?: number) =>
      takeAnswer(open, call, { status: "no_list", last_write: null }, 0, () => 0, saving);
    expect(marks(lost())).toEqual([]);
    expect(nextList(lost(), 0)).toMatchObject({ whole: true, add: ["T"] });
    const out = lost(end?.id);
    expect(marks(out)).toEqual(["end", "mark"]);
    expect(nextList(out, 0)).toBeUndefined();
    for (const state of [saved(out), askEndFailed(out)]) {
      expect(state.news).toEqual([]);
      expect(state.listWasAsked).toBe(true);
      expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["T"] });
    }
    expect(askEndFailed(ended)).toBe(ended);
  });
  test("FO5: a page that came before a newer no_list ends no mark", () => {
    const state = answer(pastGaps(remembered(hostList(), { listWasAsked: true })), {
      status: "no_list",
      last_write: null,
    });
    expect(endAsk(state)).toBe(state);
  });
  test("one call: the first definite answer retires its retry and preserves the host question", () => {
    const first = send(newFollows({ changes: [follow("a")], isNew: false }));
    const again = send(retryList(first.state));
    let state = takeAnswer(
      again.state,
      first.call,
      { status: "no_list", last_write: null },
      0,
      () => 0
    );
    expect(state.open).toBeUndefined();
    state = wholeListAfterMark(state, [follow("x")]);
    expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["x", "a"] });
    expect(takeAnswer(state, again.call, { status: "no_list", last_write: null }, 0, () => 0)).toBe(
      state
    );
    const whole = send(state);
    expect(besidesId(takeAnswer(whole.state, again.call, stored(list(99)), 0, () => 0))).toEqual(
      besidesId(whole.state)
    );
  });
  test("FO6: a competing whole list becomes ordinary local additions on the new base", () => {
    let state = wholeListAfterMark(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list", last_write: null }),
      [follow("x"), follow("y")]
    );
    state = saved(answer(state, changed(list(20, ["remote"]))));
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [] });
    state = saved(answer(state, stored(list(21, ["remote"]))));
    expect(nextList(state, 0)).toMatchObject({ whole: false, add: ["x", "y"] });
  });
  test("FO15, FO16: reconnect and rights keep the first sign-in and new_session until stored", () => {
    let state = newFollows({ changes: [follow("x")], isNew: true });
    const first = send(state);
    state = reconnect(first.state);
    expect(nextList(state, 0)).toMatchObject({ start: true, new_session: true, add: [] });
    expect(takeAnswer(state, first.call, stored(), 0, () => 0)).toEqual({
      ...state,
      newestList: { id: "list-10", call: first.call.call },
    });
    state = signIn(state, "rights");
    expect(nextList(state, 0)).toMatchObject({ start: true, new_session: true });
    state = answer(state, { status: "no_list", last_write: null });
    state = wholeListAfterMark(state, [follow("x")]);
    expect(nextList(state, 0)?.new_session).toBe(true);
    state = saved(answer(state, stored()));
    expect(state.isNew).toBe(false);
    state = signIn(state, "log");
    expect(nextList(state, 0)?.new_session).toBe(false);
  });
  test("LO2: a log restore replays only unanswered local changes and never resurrects an ended topic", () => {
    let state = signed([follow("u", "U")]);
    state = signIn(state, "log");
    expect(nextList(state, 0)).toMatchObject({ base: null, whole: false, start: true, add: [] });
    state = saved(answer(state, changed(list(3, ["other"], "l2"))));
    state = saved(answer(state, stored(list(4, ["other"], "l2"))));
    expect(nextList(state, 0)).toMatchObject({
      whole: false,
      start: false,
      add: ["U"],
      remove: [],
    });
    expect(state.firstList).toEqual({ log_id: "l2", list_seq: 4n, write: writeOf(4, "l2") });
    expect(isHostAsked(state)).toBe(false);
  });
  test("rule 13: an own stored list with a lower number lowers the base and never the first list", () => {
    let state = signed();
    state = change(state, [follow("a")]);
    const old = send(state);
    state = retryList(old.state);
    const newest = send(state);
    state = takeAnswer(newest.state, newest.call, stored(list(3)), 0, () => 0);
    expect(state.base?.list_seq).toBe(3n);
    expect(state.firstList).toEqual({ log_id: "l1", list_seq: 10n, write: writeOf(10) });
    expect(takeAnswer(state, old.call, stored(list(99)), 0, () => 0)).toBe(state);
    expect(takeAnswer(state, newest.call, stored(list(99)), 0, () => 0)).toBe(state);
  });
  test("FO9, LO10: a heartbeat begun before a list answer cannot lower it or demand another sign-in", () => {
    let state = signed();
    const fence = state;
    state = change(state, [follow("a")]);
    state = saved(answer(state, stored(list(20, ["a"]))));
    expect(heartbeat(state, fence, knownMail({ log_id: "l1", list_seq: null }))).toBe(state);
    expect(heartbeat(state, fence, knownMail({ log_id: "l1", list_seq: 2n }))).toBe(state);
    const current = heartbeat(
      state,
      state,
      knownMail({
        log_id: "l1",
        list_seq: 2n,
      })
    );
    expect(current.firstList?.list_seq).toBe(10n);
    expect(nextList(current, 0)?.base).toEqual({ log_id: "l1", list_seq: 20n, write: writeOf(20) });
  });
  test("LO9: a current replaces_wanted asks for one sign-in without a topic change", () => {
    let state = signed([follow("x")]);
    state = heartbeat(
      state,
      state,
      knownMail({
        log_id: "l1",
        list_seq: 10n,
        replaces_wanted: true,
      })
    );
    expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
    state = saved(answer(state, stored()));
    expect(
      heartbeat(
        state,
        { ...state, answeredCall: state.answeredCall - 1 },
        knownMail({
          log_id: "l1",
          list_seq: 10n,
          replaces_wanted: true,
        })
      )
    ).toBe(state);
  });
});
