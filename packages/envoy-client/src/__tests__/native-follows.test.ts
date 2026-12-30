import { describe, expect, test } from "bun:test";
import type { SessionListResult } from "@legion/contracts/envoy-native";
import {
  answer,
  changed,
  follow,
  forgotten,
  HIGH,
  hostList,
  knownMail,
  type ListAnswer,
  list,
  marks,
  pageEnded,
  remembered,
  restarted,
  saved,
  send,
  signed,
  stored,
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import {
  change,
  endSent,
  type Follows,
  heartbeat,
  isHostAsked,
  newFollows,
  nextList,
  reconnect,
  retryList,
  signIn,
} from "../native/follows";
import { takeAnswer } from "../native/list-answer";
import { askEndFailed, endAsk, pastGaps, saveNews } from "../native/list-save";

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
    expect(started.firstList).toEqual({ log_id: "l1", list_seq: 10n });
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
    let state = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
    expect(isHostAsked(state)).toBe(false);
    state = saved(state);
    expect(isHostAsked(state)).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
    state = wholeListAfterMark(state, "not-known");
    expect(state.news[0]?.news.followsGone).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
    state = saved(state);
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
    let state = answer(remembered(), { status: "no_list" });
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
      takeAnswer(open, call, { status: "no_list" }, 0, () => 0, saving);
    expect(marks(lost())).toEqual([]);
    expect(nextList(lost(), 0)).toMatchObject({ whole: true, add: ["T"] });
    const out = lost(end?.id);
    expect(marks(out)).toEqual(["end", "mark"]);
    expect(nextList(out, 0)).toBeUndefined();
    for (const state of [saved(out), askEndFailed(out, end?.id ?? 0)]) {
      expect(state.news).toEqual([]);
      expect(state.listWasAsked).toBe(true);
      expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["T"] });
    }
    expect(askEndFailed(ended, end?.id ?? 0)).toBe(ended);
  });
  test("FO5: a page that came before a newer no_list ends no mark", () => {
    const state = answer(pastGaps(remembered(hostList(), { listWasAsked: true })), {
      status: "no_list",
    });
    expect(endAsk(state)).toBe(state);
  });
  test("one call: the first definite answer retires its retry and preserves the host question", () => {
    const first = send(newFollows({ changes: [follow("a")], isNew: false }));
    const again = send(retryList(first.state));
    let state = takeAnswer(again.state, first.call, { status: "no_list" }, 0, () => 0);
    expect(state.open).toBeUndefined();
    state = wholeListAfterMark(state, [follow("x")]);
    expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["x", "a"] });
    expect(takeAnswer(state, again.call, { status: "no_list" }, 0, () => 0)).toBe(state);
    const whole = send(state);
    expect(takeAnswer(whole.state, again.call, stored(list(99)), 0, () => 0)).toBe(whole.state);
  });
  test("FO6: a competing whole list becomes ordinary local additions on the new base", () => {
    let state = wholeListAfterMark(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list" }),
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
    expect(takeAnswer(state, first.call, stored(), 0, () => 0)).toBe(state);
    state = signIn(state, "rights");
    expect(nextList(state, 0)).toMatchObject({ start: true, new_session: true });
    state = answer(state, { status: "no_list" });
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
    expect(state.firstList).toEqual({ log_id: "l2", list_seq: 4n });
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
    expect(state.firstList).toEqual({ log_id: "l1", list_seq: 10n });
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
    expect(nextList(current, 0)?.base).toEqual({ log_id: "l1", list_seq: 20n });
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
        { ...state, listAnswers: state.listAnswers - 1 },
        knownMail({
          log_id: "l1",
          list_seq: 10n,
          replaces_wanted: true,
        })
      )
    ).toBe(state);
  });
});

describe("a wish and its own answer", () => {
  test("FO2: receiving an answer keeps the change until the host saves exactly that news", () => {
    const state = answer(signed([follow("x")]), stored(list(11, ["x"])));
    expect(state.changes.get("x")?.id).toBe("x");
    expect(state.news[0]?.news.answered).toEqual(["x"]);
    expect(nextList(state, 0)).toBeUndefined();
    expect(saveNews(state, -1)).toBe(state);
    const done = saved(state);
    expect(done.changes.size).toBe(0);
    expect(nextList(done, 0)).toBeUndefined();
  });
  test("FO14: an older answer cannot end a newer unfollow or a same-word follow", () => {
    for (const newer of [unfollow("b", "X"), follow("b", "X")]) {
      const first = send(signed([follow("a", "X")]));
      let state = change(first.state, [newer]);
      state = saved(takeAnswer(state, first.call, stored(list(11, ["X"])), 0, () => 0));
      expect(state.changes.get("X")?.id).toBe("b");
      expect(nextList(state, 0)).toMatchObject(
        newer.kind === "follow" ? { add: ["X"] } : { remove: ["X"] }
      );
    }
  });
  test("FO14: the newest answer ends overtaken words, including an end that never went out", () => {
    let state = change(signed(), [follow("a", "X"), unfollow("b", "X"), follow("c", "X")]);
    state = answer(state, stored(list(11, ["X"])));
    expect(state.news[0]?.news.answered).toEqual(["a", "b", "c"]);
    state = saved(state);
    expect(state.changes.size).toBe(0);
  });
  test("FO14: a save delayed behind a newer word removes only its captured ids", () => {
    let state = answer(signed([follow("a", "X")]), stored(list(11, ["X"])));
    state = change(state, [unfollow("b", "X"), follow("c", "X")]);
    state = saved(state);
    expect(state.changes.get("X")?.before).toEqual([{ id: "b", kind: "unfollow" }]);
    expect(state.changes.get("X")?.id).toBe("c");
  });
  test("FO17: later waits for its own deadline and an unrelated topic goes immediately", () => {
    let state = signed([follow("a", "A"), follow("b", "B")]);
    state = answer(state, {
      status: "stored",
      list: list(11, ["B"]),
      refused: [],
      added: [],
      later: { topics: ["A"], retry_after_ms: 30000 },
    });
    expect(state.news[0]?.news.answered).toEqual(["b"]);
    expect(Object.hasOwn(state.news[0]?.news ?? {}, "later")).toBe(false);
    state = saved(state);
    expect(state.changes.get("A")?.until).toBe(30000);
    expect(nextList(state, 29999)).toBeUndefined();
    state = change(state, [follow("c", "C")]);
    expect(nextList(state, 1)?.add).toEqual(["C"]);
    state = saved(answer(state, stored(list(12, ["B", "C"])), 1));
    expect(nextList(state, 30000)?.add).toEqual(["A"]);
  });
  test("FO17: later on a whole list stays a durable unanswered change across restart", () => {
    let state = wholeListAfterMark(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list" }),
      [follow("a", "A"), follow("b", "B")]
    );
    state = answer(state, {
      status: "stored",
      list: list(11, ["B"]),
      refused: [],
      added: [],
      later: { topics: ["A"], retry_after_ms: 30000 },
    });
    expect(state.firstList).toEqual({ log_id: "l1", list_seq: 11n });
    expect(state.changes.get("A")?.id).toBe("a");
    const restart = newFollows({ changes: [follow("a", "A")], isNew: false });
    expect(nextList(restart, 0)).toMatchObject({ start: true, add: [] });
    expect(nextList(saved(answer(restart, stored())), 0)?.add).toEqual(["A"]);
  });
  test("FO17: later on an old call never delays a newer wish of that topic", () => {
    const first = send(signed([follow("a", "X")]));
    let state = change(first.state, [unfollow("b", "X")]);
    state = saved(
      takeAnswer(
        state,
        first.call,
        {
          status: "stored",
          list: list(11),
          refused: [],
          added: [],
          later: { topics: ["X"], retry_after_ms: 30000 },
        },
        0,
        () => 0
      )
    );
    expect(nextList(state, 0)?.remove).toEqual(["X"]);
  });
});

describe("service words and size", () => {
  test("FO7: a too-large call sends its ends, then follows singly in host order", () => {
    let state = signed([
      follow("a", "A"),
      unfollow("end", "old"),
      follow("b", "B"),
      follow("c", "C"),
    ]);
    state = answer(state, "list_too_large");
    expect(nextList(state, 0)).toMatchObject({ add: [], remove: ["old"] });
    state = saved(answer(state, stored(list(11))));
    expect(nextList(state, 0)?.add).toEqual(["A"]);
    state = saved(answer(state, stored(list(12, ["A"]))));
    expect(nextList(state, 0)?.add).toEqual(["B"]);
    state = answer(state, "list_too_large");
    expect(state.news[0]?.news.refused).toEqual([{ topic: "B", reason: "list_too_large" }]);
    expect(state.news[0]?.news.answered).toEqual(["b"]);
    state = saved(state);
    expect(nextList(state, 0)?.add).toEqual(["C"]);
    state = saved(answer(state, stored(list(13, ["A", "C"]))));
    expect(nextList(state, 0)).toBeUndefined();
  });
  test("FO11, FO19: refused, instead, unknown leaves-out words and partial whole acceptance reach the host unchanged", () => {
    let state = wholeListAfterMark(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list" }),
      [follow("a", "A"), follow("b", "B")]
    );
    const value = { ...list(11, ["A"]), leaves_out: [{ topic: "A", what: ["future_word"] }] };
    state = answer(state, {
      status: "stored",
      list: value,
      refused: [{ topic: "B", reason: "list_full", instead: "other" }],
      added: [],
    });
    expect(state.news[0]?.news).toMatchObject({
      answered: ["a", "b"],
      refused: [{ topic: "B", reason: "list_full", instead: "other" }],
      list: { topics: ["A"], leavesOut: [{ topic: "A", what: ["future_word"] }] },
    });
    expect(nextList(saved(state), 0)).toBeUndefined();
  });
  test("FO12: taken-off words are queued once and saved only after the host's save", () => {
    let state = signed();
    const word = knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["future_reason", ["A"]]]),
    });
    state = heartbeat(state, state, word);
    expect(state.news[0]?.news.takenOff).toEqual([{ topic: "A", reason: "future_reason" }]);
    expect(state.saved.size).toBe(0);
    state = heartbeat(state, state, word);
    expect(state.news).toHaveLength(1);
    state = saved(state);
    expect(nextList(state, 0)?.saved).toEqual(["A"]);
    state = change(state, [follow("b", "B")]);
    expect(nextList(state, 0)?.add).toEqual(["B"]);
    expect(heartbeat(state, state, word).news).toEqual([]);
  });
  test("rule 14, FO18: once the end is sent no rights, heartbeat or host wish sends a list", () => {
    let state = endSent(signed());
    state = change(signIn(state, "rights"), [follow("x")]);
    state = heartbeat(
      state,
      state,
      knownMail({
        log_id: "l2",
        list_seq: null,
        replaces_wanted: true,
      })
    );
    expect(nextList(state, 0)).toBeUndefined();
  });
});

test("FO12: an unsaved taken-off notice holds back no unrelated change", () => {
  let state = signed();
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["closed", ["A"]]]),
    })
  );
  state = change(state, [follow("b", "B")]);
  expect(nextList(state, 0)?.add).toEqual(["B"]);
});

test("FO9: a nameless heartbeat cannot abandon the sign-in already under way", () => {
  const first = send(newFollows({ changes: [], isNew: true }));
  const state = heartbeat(
    first.state,
    first.state,
    knownMail({
      log_id: "l1",
      list_seq: null,
    })
  );
  expect(takeAnswer(state, first.call, stored(), 0, () => 0).isNew).toBe(false);
});

test("rule 7: a slow definite answer retires newer tries and each wish is reported once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = takeAnswer(second.state, first.call, stored(list(11, ["a"])), 0, () => 0);
  expect(state.news[0]?.news.answered).toEqual(["a"]);
  state = saved(state);
  expect(takeAnswer(state, second.call, stored(list(12, ["a"])), 0, () => 0)).toBe(state);
  expect(state.base?.list_seq).toBe(11n);
  expect(state.news).toEqual([]);
});

test("FO5: the end of the mark is said once, and only where a mark stands", () => {
  const state = pageEnded(remembered(hostList(), { listWasAsked: true }));
  expect(pageEnded(state)).toBe(state);
  const unmarked = remembered();
  expect(pageEnded(unmarked)).toBe(unmarked);
});

test("rule 6: a same-rights sign-in keeps the first list and a rights-only list is no program start", () => {
  const state = signed();
  expect(signIn(state, "start").firstList).toEqual(state.firstList);
  expect(nextList(signIn(state, "rights"), 0)).toMatchObject({ start: false, add: [], remove: [] });
});

test("FO14: the host's whole-list changes retain the order and ids of overtaken wishes", () => {
  let state = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
  state = wholeListAfterMark(state, [follow("a", "X"), unfollow("b", "X"), follow("c", "X")]);
  state = answer(state, stored(list(11, ["X"])));
  expect(state.news[0]?.news.answered).toEqual(["a", "b", "c"]);
});

test("FO9: an ordinary change's answer does not settle a sign-in requested while it was open", () => {
  const pending = send(signed([follow("a")]));
  let state = heartbeat(
    pending.state,
    pending.state,
    knownMail({
      log_id: "l1",
      list_seq: 10n,
      replaces_wanted: true,
    })
  );
  state = saved(takeAnswer(state, pending.call, stored(list(11, ["a"])), 0, () => 0));
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
});

test("rule 6: another same-rights sign-in never raises the first-list threshold", () => {
  const state = saved(answer(signIn(signed(), "start"), stored(list(20))));
  expect(state.firstList).toEqual({ log_id: "l1", list_seq: 10n });
});

test("FO11: the refusal of a repeated request reaches the host only once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = saved(
    takeAnswer(
      second.state,
      first.call,
      {
        status: "stored",
        list: list(11),
        refused: [{ topic: "a", reason: "unknown_reason" }],
        added: [],
      },
      0,
      () => 0
    )
  );
  state = takeAnswer(
    state,
    second.call,
    {
      status: "stored",
      list: list(11),
      refused: [{ topic: "a", reason: "unknown_reason" }],
      added: [],
    },
    0,
    () => 0
  );
  expect(state.news).toEqual([]);
});

test("FO11: a refused follow is replayed after a crash before saving and never after saving", () => {
  const pending = follow("a", "A");
  let state = answer(signed([pending]), {
    status: "stored",
    list: list(11),
    refused: [{ topic: "A", reason: "future_refusal", instead: "B" }],
    added: [],
  });
  expect(state.news[0]?.news.refused).toEqual([
    { topic: "A", reason: "future_refusal", instead: "B" },
  ]);
  const beforeSave = signed([pending]);
  expect(nextList(beforeSave, 0)?.add).toEqual(["A"]);
  state = saved(state);
  const afterSave = signed([...state.changes.values()]);
  expect(nextList(afterSave, 0)).toBeUndefined();
});

test("FO4: not-known signs in empty even while this program has an unanswered follow", () => {
  let state = answer(newFollows({ changes: [follow("a")], isNew: false }), { status: "no_list" });
  state = saved(wholeListAfterMark(state, "not-known"));
  expect(nextList(state, 0)?.add).toEqual([]);
  state = saved(answer(state, stored()));
  expect(nextList(state, 0)?.add).toEqual(["a"]);
});

test("FO5: a second loss of the list after the mark's end gets a mark of its own", () => {
  let state = saved(pageEnded(newFollows({ changes: [], isNew: false, listWasAsked: true })));
  expect(state.listWasAsked).toBe(false);
  state = answer(state, { status: "no_list" });
  expect(marks(state)).toEqual(["mark"]);
  state = wholeListAfterMark(saved(state), [follow("a")]);
  expect(saved(answer(state, stored(list(11, ["a"])))).listWasAsked).toBe(true);
});

test("FO7: a repeated single-follow size refusal is reported only once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = saved(takeAnswer(second.state, first.call, "list_too_large", 0, () => 0));
  state = takeAnswer(state, second.call, "list_too_large", 0, () => 0);
  expect(state.news).toEqual([]);
});

test("FO5: a fresh durable whole-list wish survives saving an older answer", () => {
  const state = answer(signed([follow("a", "A")]), stored());
  const start = send(signIn(state, "log"));
  let next = wholeListAfterMark(
    takeAnswer(start.state, start.call, { status: "no_list" }, 0, () => 0),
    [follow("w", "A")]
  );
  next = saved(next);
  expect(nextList(next, 0)?.add).toEqual(["A"]);
});

test("rule 13: a start uses the host's saved list number without replacing the list", () => {
  const state = remembered(hostList(), { changes: [follow("u", "U")] });
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    start: true,
    whole: false,
    add: [],
    remove: [],
  });
  expect(nextList(newFollows({ changes: [], isNew: false }), 0)?.base).toBeNull();
});

test("rule 13: a lower heartbeat recovers a followed topic lost from both stores", () => {
  let state = saved(answer(newFollows({ changes: [], isNew: false }), stored(list(10, ["T"]))));
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 9n,
    })
  );
  expect(state.base?.list_seq).toBe(10n);
  expect(state.firstList?.list_seq).toBe(10n);
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    start: false,
    whole: false,
    add: [],
    remove: [],
  });
  state = forgotten(state);
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, add: ["T"] });
  state = saved(answer(state, stored(list(11, ["T"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: a lower heartbeat checks the own list number with only unanswered changes", () => {
  let state = change(signed(), [follow("u", "U")]);
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 7n,
    })
  );
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    start: false,
    whole: false,
    add: ["U"],
  });
  state = saved(answer(state, { status: "no_list" }));
  expect(nextList(state, 0)).toMatchObject({ base: { list_seq: 10n }, whole: true });
  state = saved(answer(state, stored(list(8))));
  expect(state.base?.list_seq).toBe(8n);
  expect(state.firstList?.list_seq).toBe(10n);
  expect(nextList(state, 0)?.add).toEqual(["U"]);
  state = saved(answer(state, stored(list(9, ["U"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: the host saves a list's number even when its topics did not change", () => {
  let state = signIn(signed(), "start");
  state = answer(state, stored(list(11)));
  expect(state.news[0]?.news.list).toMatchObject({
    topics: [],
    at: { logId: "l1", listSeq: 11n },
  });
});

test("FO4: whole-list recovery keeps its host question and each save gate separate", () => {
  let state = newFollows({ changes: [], isNew: false });
  expect(isHostAsked(state)).toBe(false);
  state = answer(state, { status: "no_list" });
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(isHostAsked(state)).toBe(true);
  state = wholeListAfterMark(state, "not-known");
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ whole: true, add: [] });
  state = saved(answer(state, stored()));
  expect(nextList(state, 0)).toBeUndefined();
  state = answer(signIn(state, "log"), { status: "no_list" });
  state = wholeListAfterMark(state, [follow("a")]);
  expect(nextList(state, 0)?.add).toEqual(["a"]);
  state = saved(answer(state, changed(list(11))));
  expect(isHostAsked(state)).toBe(false);
});

test("rule 13: a start after the session's own end names the list saved before it, and brings it back whole", () => {
  const ended = endSent(
    saved(answer(newFollows({ changes: [], isNew: true }), stored(list(12, ["T"]))))
  );
  expect(ended.news).toEqual([]);
  expect(ended.savedList).toMatchObject({ at: { logId: "l1", listSeq: 12n }, topics: ["T"] });
  const resumed = restarted(ended);
  const base = { log_id: "l1", list_seq: 12n };
  expect(nextList(resumed, 0)).toMatchObject({ start: true, whole: false, base });
  expect(nextList(forgotten(resumed), 0)).toMatchObject({ whole: true, add: ["T"], base });
});

test("rule 14: no late list answer counts after the end has gone out", () => {
  const pending = send(signed([follow("a")]));
  const state = endSent(pending.state);
  const answers: readonly ListAnswer[] = [
    stored(list(20, ["a"])),
    changed(list(21, ["other"])),
    { status: "no_list" },
    "list_too_large",
  ];
  for (const answer of answers) {
    expect(takeAnswer(state, pending.call, answer, 0, () => 0)).toBe(state);
    expect(nextList(state, 0)).toBeUndefined();
  }
});

test("rule 13: a size refusal does not answer the lower-heartbeat list check", () => {
  let state = heartbeat(
    change(signed(), [follow("a")]),
    signed(),
    knownMail({
      log_id: "l1",
      list_seq: 9n,
    })
  );
  state = saved(answer(state, "list_too_large"));
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    add: [],
    remove: [],
    whole: false,
  });
  state = saved(answer(state, changed(list(9))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: a higher heartbeat recovers a list missing from both stores", () => {
  let state = saved(answer(newFollows({ changes: [], isNew: false }), stored(list(10, ["T"]))));
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 20n,
    })
  );
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    start: false,
    whole: false,
    add: [],
  });
  state = forgotten(state);
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    start: true,
    whole: true,
    add: ["T"],
  });
  state = saved(answer(state, stored(list(21, ["T"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: a higher heartbeat adopts a standing list without losing another program's topics", () => {
  let state = change(signed(), [follow("u", "U")]);
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 20n,
    })
  );
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    add: ["U"],
    whole: false,
  });
  state = saved(answer(state, changed(list(20, ["remote"]))));
  expect(state.news).toEqual([]);
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 20n },
    add: ["U"],
    whole: false,
  });
  state = answer(state, stored(list(21, ["remote", "U"])));
  expect(state.news[0]?.news.list?.topics).toEqual(["remote", "U"]);
});

test("FO6: heartbeats during whole-list recovery neither restart it nor ask the host twice", () => {
  let state = forgotten(newFollows({ changes: [], isNew: false }));
  const fence = state;
  const during = knownMail({ log_id: "l1", list_seq: 20n, replaces_wanted: true });
  state = heartbeat(state, fence, during);
  expect(isHostAsked(state)).toBe(true);
  expect(state.debts.start).toBeDefined();
  state = wholeListAfterMark(state, [follow("t", "T")]);
  const whole = send(state);
  state = heartbeat(whole.state, fence, during);
  state = heartbeat(state, fence, { ...during, list_seq: null });
  expect(state.debts.start).toBeDefined();
  expect(state.open).toBe(whole.call);
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(takeAnswer(state, whole.call, changed(list(20, ["remote"])), 0, () => 0));
  state = saved(answer(state, stored(list(21, ["remote"]))));
  expect(nextList(state, 0)?.add).toEqual(["T"]);
  const after = heartbeat(state, fence, during);
  expect(after).toBe(state);
});

test("rule 10: external topic changes survive a failed save and a crash and are not named as saved", () => {
  const options = {
    changes: [],
    isNew: false,
    savedList: hostList(["T", "U"]),
  };
  const next = answer(newFollows(options), changed(list(20, ["U", "remote"])));
  const news = next.news[0];
  expect(news?.news.takenOff).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
  expect(news?.news.takenOn).toEqual([{ topic: "remote", reason: "changed_elsewhere" }]);
  expect(news?.news.list?.topics).toEqual(["U", "remote"]);
  expect(saveNews(next, -1)).toBe(next);
  expect(next.news[0]).toBe(news);
  const restarted = answer(newFollows(options), changed(list(20, ["U", "remote"])));
  expect(restarted.news[0]?.news).toEqual(news?.news);
  const repeated = answer(next, changed(list(20, ["U", "remote"])));
  expect(repeated.news.flatMap((entry) => entry.news.takenOff)).toEqual([
    { topic: "T", reason: "changed_elsewhere" },
  ]);
  expect(repeated.news.flatMap((entry) => entry.news.takenOn)).toEqual([
    { topic: "remote", reason: "changed_elsewhere" },
  ]);
  let state = saved(next);
  expect(state.saved.size).toBe(0);
  expect(nextList(state, 0)?.saved).toEqual([]);
  state = answer(state, stored(list(21, ["U", "remote"])));
  expect(state.news.flatMap((entry) => [...entry.news.takenOn, ...entry.news.takenOff])).toEqual(
    []
  );
  state = saved(state);
  state = answer(signIn(state, "start"), changed(list(22, ["U", "remote"])));
  expect(state.news.flatMap((entry) => [...entry.news.takenOn, ...entry.news.takenOff])).toEqual(
    []
  );
});

test("rule 10: our own added and removed topics are not changes made elsewhere", () => {
  const options = {
    changes: [],
    isNew: false,
    savedList: hostList(),
  };
  let state = saved(answer(newFollows(options), stored(list(11, ["T"]))));
  state = answer(
    change(state, [unfollow("end-t", "T"), follow("u", "U")]),
    stored(list(12, ["U"]))
  );
  expect(state.news[0]?.news.takenOff).toEqual([]);
  expect(state.news[0]?.news.takenOn).toEqual([]);
  state = saved(state);
  state = answer(signIn(state, "start"), changed(list(13, ["U"])));
  expect(state.news.flatMap((entry) => [...entry.news.takenOn, ...entry.news.takenOff])).toEqual(
    []
  );
});

test("FO8: only move additions are named as saved after the host saves their news", () => {
  let state = answer(remembered(hostList([], 9n)), {
    status: "stored",
    list: list(10, ["moved", "remote"]),
    refused: [],
    added: ["moved"],
  });
  expect(state.news[0]?.news.takenOn).toEqual([
    { topic: "moved", reason: "move" },
    { topic: "remote", reason: "changed_elsewhere" },
  ]);
  expect(state.saved.size).toBe(0);
  state = saved(state);
  expect(nextList(state, 0)?.saved).toEqual(["moved"]);
  state = saved(answer(state, stored(list(11, ["moved", "remote"]))));
  expect(state.news.flatMap((entry) => entry.news.takenOn)).toEqual([]);
  expect(state.saved.size).toBe(0);
});

test("rule 10: a follow whose answer was lost is not told as changed elsewhere", () => {
  const both = changed(list(11, ["T", "X"]));
  const restarted = answer(remembered(hostList(), { changes: [follow("x", "X")] }), both);
  expect(restarted.news[0]?.news.takenOn).toEqual([]);
  const overtaken = remembered(hostList(), { changes: [follow("x", "X"), unfollow("end-x", "X")] });
  expect(answer(overtaken, both).news[0]?.news.takenOn).toEqual([]);
});

test("FO12: a topic that the service took off is not told again as changed elsewhere", () => {
  let state = remembered(hostList(["T1", "T2"]));
  state = saved(answer(state, stored(list(10, ["T1", "T2"]))));
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["private_project", ["T1"]]]),
    })
  );
  const unsaved = answer(change(state, [follow("t3", "T3")]), stored(list(11, ["T2", "T3"])));
  expect(unsaved.news.flatMap((entry) => entry.news.takenOff)).toEqual([
    { topic: "T1", reason: "private_project" },
  ]);
  state = answer(change(saved(state), [follow("t3", "T3")]), stored(list(11, ["T2", "T3"])));
  expect(state.news.flatMap((entry) => entry.news.takenOff)).toEqual([]);
});

test("rule 13: no_list on a known base restores exactly that list before unanswered changes", () => {
  const initial = remembered(hostList(["T", "kept"]), {
    changes: [unfollow("end-t", "T"), follow("u", "U")],
  });
  let state = forgotten(initial);
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    start: true,
    whole: true,
    add: ["T", "kept"],
    remove: [],
    changes: [],
  });
  state = answer(state, stored(list(11, ["T", "kept"])));
  expect(state.news[0]?.news.answered).toEqual([]);
  state = saved(state);
  expect(state.changes.size).toBe(2);
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 11n },
    start: false,
    whole: false,
    add: ["U"],
    remove: ["T"],
  });
});

test("rule 13: a known-base whole answered changed adopts it without adding the old topics", () => {
  let state = forgotten(remembered(hostList(["T", "kept"]), { changes: [follow("u", "U")] }));
  state = answer(state, changed(list(20, ["kept", "remote"])));
  expect(state.news[0]?.news.takenOff).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
  expect(state.news[0]?.news.takenOn).toEqual([{ topic: "remote", reason: "changed_elsewhere" }]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({
    start: true,
    whole: false,
    base: { log_id: "l1", list_seq: 20n },
    add: [],
    remove: [],
  });
  state = saved(answer(state, stored(list(21, ["kept", "remote"]))));
  expect(state.firstList).toEqual({ log_id: "l1", list_seq: 21n });
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["U"] });
  state = saved(answer(state, stored(list(22, ["kept", "remote", "U"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

describe("after changed to the whole list the sign-in is still owed", () => {
  const other = changed(list(20, ["T"]));
  const signedIn = () =>
    saved(answer(newFollows({ changes: [], isNew: true }), stored(list(10, ["T"]))));
  const lost = () =>
    forgotten(heartbeat(signedIn(), signedIn(), knownMail({ log_id: "l1", list_seq: 9n })));
  const start = { start: true, whole: false, base: { log_id: "l1", list_seq: 20n }, add: [] };

  test.each([
    ["in a program that has long been signed in", lost],
    ["for new rights", () => forgotten(signIn(signedIn(), "rights"))],
    ["where the rights change while the whole one waits", () => signIn(lost(), "rights")],
    ["at a start", () => forgotten(remembered())],
  ])("%s", (_when, state) => {
    const next = saved(answer(state(), other));
    expect(nextList(next, 0)).toMatchObject(start);
    expect(nextList(saved(answer(next, stored(list(21, ["T"])))), 0)).toBeUndefined();
  });
});

test.each([
  { what: "an ordinary call", isWhole: false },
  { what: "a known-base whole", isWhole: true },
])("rule 13: a lower list under the same log asks the host anew after $what", ({ isWhole }) => {
  const known = remembered(hostList(["T", "U"], HIGH), { changes: [follow("v", "V")] });
  let state = answer(isWhole ? forgotten(known) : known, changed(list(12, ["U"], "l1")));
  expect(state.news).toEqual([]);
  expect(isHostAsked(state)).toBe(true);
  expect(nextList(state, 0)).toBeUndefined();
  state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({
    start: true,
    whole: false,
    base: { log_id: "l1", list_seq: 12n },
    add: [],
  });
  state = saved(answer(state, stored(list(13, ["U"], "l1"))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T", "U", "V"] });
});

test.each([
  { what: "a lower number", log: "l1" },
  { what: "another log", log: "l2" },
])("rule 13: a topic added again after $what is told as taken on, with the new list", ({ log }) => {
  let state = answer(
    forgotten(remembered(hostList(["T", "U"], HIGH), { changes: [follow("v", "V")] })),
    changed(list(12, ["U", "remote"], log))
  );
  expect(state.news).toEqual([]);
  state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
  expect(state.news).toHaveLength(1);
  expect(state.news[0]?.news).toMatchObject({
    list: { at: { logId: log, listSeq: 12n }, topics: ["U", "remote"] },
    takenOff: [],
  });
  expect(state.news[0]?.news.takenOn).toEqual([
    { topic: "remote", reason: "changed_elsewhere" },
    { topic: "T", reason: "changed_elsewhere" },
  ]);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, base: { log_id: log, list_seq: 12n } });
  state = answer(state, stored(list(13, ["U", "remote"], log)));
  expect(state.news.flatMap(({ news }) => [...news.takenOn, ...news.takenOff])).toEqual([]);
  state = saved(state);
  expect(nextList(state, 0)?.add).toEqual(["T", "U", "V"]);
  state = answer(state, stored(list(14, ["U", "remote", "T", "V"], log)));
  expect(state.news.flatMap(({ news }) => [...news.takenOn, ...news.takenOff])).toEqual([]);
});

test.each([
  { what: "before the host saved its topics", changes: [] },
  { what: "between those and the new list", changes: [follow("t", "T"), follow("u", "U")] },
])("rule 13: a program that stops $what recovers from another log again", ({ changes }) => {
  let state = newFollows({
    changes,
    isNew: false,
    savedList: hostList(["T", "U"]),
    listWasAsked: true,
  });
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { log_id: "l1" } });
  state = answer(state, changed(list(3, ["U"], "l2")));
  expect(isHostAsked(state)).toBe(true);
  expect(state.news).toEqual([]);
  state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
  expect(state.news.map(({ news }) => [news.takenOn, news.takenOff])).toEqual([
    [[{ topic: "T", reason: "changed_elsewhere" }], []],
  ]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { log_id: "l2" } });
  state = saved(answer(state, stored(list(4, ["U"], "l2"))));
  expect(nextList(state, 0)?.add).toEqual(["T", "U"]);
});

test("rule 13: a retired stored reply cannot cancel the host question or its wishes", () => {
  const first = send(forgotten(remembered(hostList(["T"], HIGH))));
  const again = send(retryList(first.state));
  let state = takeAnswer(again.state, first.call, changed(list(12)), 0, () => 0);
  expect(isHostAsked(state)).toBe(true);
  expect(takeAnswer(state, again.call, stored(list(13, ["T"])), 0, () => 0)).toBe(state);
  state = saved(wholeListAfterMark(state, [follow("t", "T")]));
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
  state = saved(answer(state, stored(list(14))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T"] });
  state = answer(state, stored(list(15, ["T"])));
  expect(state.news.flatMap(({ news }) => news.answered)).toEqual(["t"]);
});

test.each([
  { what: "its list", words: [follow("t", "T")] },
  { what: "that it does not know", words: "not-known" as const },
])("FO5: what the host names sets no mark, whatever it is asked after: $what", ({ words }) => {
  const lower = answer(remembered(hostList(["T"], HIGH)), changed(list(12, ["T"])));
  expect(isHostAsked(lower)).toBe(true);
  for (const state of [lower, signed()]) {
    const next = wholeListAfterMark(state, words);
    expect(next.listWasAsked).toBe(false);
    expect(marks(next).filter((word) => word !== undefined)).toEqual([]);
  }
});

test("rule 13: after changed to a whole list without a base the sign-in waits for the save of what is added again", () => {
  let state = saved(answer(remembered(hostList()), stored(list(11, ["T"]))));
  state = heartbeat(state, state, knownMail({ log_id: "l2", list_seq: null }));
  state = wholeListAfterMark(answer(state, { status: "no_list" }), [follow("t", "T")]);
  expect(nextList(state, 0)).toMatchObject({ whole: true, base: null, add: ["T"] });
  state = answer(state, changed(list(3, [], "l2")));
  expect(state.news.at(-1)?.news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 3n } });
});

test("rule 13: where nothing is added again after a lower number, the sign-in goes out before the save, and a second answer leaves it owed", () => {
  const first = send(forgotten(remembered(hostList(["T"], HIGH))));
  const again = send(retryList(first.state));
  const lower: ListAnswer = changed(list(12, ["T"]));
  let state = wholeListAfterMark(
    takeAnswer(again.state, first.call, lower, 0, () => 0),
    [follow("t", "T")]
  );
  expect(state.news.at(-1)?.news.takenOn).toEqual([]);
  const signIn = { start: true, whole: false, base: { list_seq: 12n } };
  expect(nextList(retryList(state), 0)).toMatchObject(signIn);
  state = takeAnswer(state, again.call, lower, 0, () => 0);
  expect(nextList(state, 0)).toMatchObject(signIn);
});

test("rule 13: a topic that the host has ended since is not told as added again", () => {
  let state = answer(
    remembered(hostList(["T", "U"], HIGH), { changes: [unfollow("end-t", "T")] }),
    changed(list(12))
  );
  state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
  expect(state.news.map(({ news }) => [news.takenOn, news.takenOff])).toEqual([
    [[{ topic: "U", reason: "changed_elsewhere" }], []],
  ]);
  state = saved(answer(saved(state), stored(list(13))));
  expect(nextList(state, 0)).toMatchObject({ add: ["U"], remove: ["T"] });
});

test("rule 13: a start on another log without the mark takes the list in and adds nothing", () => {
  let state = remembered(hostList(["T", "U"]));
  state = answer(state, changed(list(3, ["U"], "l2")));
  expect(isHostAsked(state)).toBe(false);
  expect(state.news.map(({ news }) => [news.takenOn, news.takenOff])).toEqual([
    [[], [{ topic: "T", reason: "changed_elsewhere" }]],
  ]);
  state = saved(state);
  expect(nextList(state, 0)?.add ?? []).toEqual([]);
});

test.each([
  { what: "a start", isWhole: false },
  { what: "a known-base whole", isWhole: true },
])(
  "rule 13: a second answer to $what leaves the sign-in owed and waiting for its save",
  ({ isWhole }) => {
    const known = remembered(hostList(["T", "U"], HIGH));
    const first = send(isWhole ? forgotten(known) : known);
    const again = send(retryList(first.state));
    const lower: ListAnswer = changed(list(12, ["U"]));
    let state = takeAnswer(again.state, first.call, lower, 0, () => 0);
    state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
    state = takeAnswer(state, again.call, lower, 0, () => 0);
    expect(isHostAsked(state)).toBe(false);
    expect(nextList(state, 0)).toBeUndefined();
    state = saved(state);
    expect(nextList(state, 0)).toMatchObject({
      start: true,
      whole: false,
      base: { list_seq: 12n },
    });
    expect(state.firstList).toBeUndefined();
    state = answer(state, stored(list(13, ["U"])));
    expect(state.firstList).toMatchObject({ list_seq: 13n });
  }
);

test("rule 13: a retired lower answer cannot replace an adopted list under a new log", () => {
  const first = send(remembered(hostList()));
  const again = send(retryList(first.state));
  const state = takeAnswer(again.state, first.call, changed(list(12, ["T"], "l2")), 0, () => 0);
  expect(isHostAsked(state)).toBe(false);
  expect(takeAnswer(state, again.call, changed(list(5, [], "l2")), 0, () => 0)).toBe(state);
  expect(state.base).toMatchObject({ log_id: "l2", list_seq: 12n });
});

test("rule 13: outside that recovery no save of a list holds up a sign-in", () => {
  let state = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
  state = wholeListAfterMark(state, [follow("t", "T")]);
  state = answer(state, changed(list(12, ["U"])));
  expect(state.news.at(-1)?.news.list?.topics).toEqual(["U"]);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 12n } });
  const other = remembered();
  const taken = answer(other, changed(list(12, ["U"])));
  expect(taken.news).toHaveLength(1);
  expect(nextList(taken, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 12n } });
});

test.each([
  { what: "a lower number", log: "l1" },
  { what: "another log", log: "l2" },
])("rule 13: a host that knows no list after $what keeps the service's", ({ log }) => {
  let state = answer(
    forgotten(remembered(hostList(["T", "U"], HIGH))),
    changed(list(12, ["U"], log))
  );
  state = wholeListAfterMark(state, "not-known");
  expect(state.news.map(({ news }) => [news.takenOn, news.takenOff, news.followsGone])).toEqual([
    [[], [{ topic: "T", reason: "changed_elsewhere" }], undefined],
  ]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, base: { log_id: log, list_seq: 12n } });
  state = saved(answer(state, stored(list(13, ["U"], log))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: a stored list with a lower number is taken as it is", () => {
  const known = remembered(hostList(["T"], HIGH), { changes: [follow("v", "V")] });
  const state = answer(known, stored(list(12, ["T", "V"], "l1")));
  expect(isHostAsked(state)).toBe(false);
  expect(state.base).toMatchObject({ log_id: "l1", list_seq: 12n });
});

test("rule 13: an empty known list needs no host whole-list answer", () => {
  let state = forgotten(remembered(hostList([])));
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 10n },
    whole: true,
    add: [],
  });
  state = saved(answer(state, changed(list(20, ["remote"]))));
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [] });
  state = saved(answer(state, stored(list(21, ["remote"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: a lost whole-list answer is repeated with the same base and snapshot", () => {
  let state = forgotten(remembered(hostList(), { changes: [follow("u", "U")] }));
  const first = send(state);
  state = change(reconnect(first.state), [unfollow("end-t", "T")]);
  expect(nextList(state, 0)).toMatchObject({
    base: first.call.base,
    whole: true,
    add: ["T"],
    remove: [],
    changes: [],
  });
  expect(takeAnswer(state, first.call, stored(list(11, ["T"])), 0, () => 0)).toBe(state);
});

test("rule 10: an unfollow alone cannot explain a topic newly present in another list", () => {
  const state = answer(
    remembered(hostList([]), { changes: [unfollow("end-x", "X")] }),
    changed(list(11, ["X"]))
  );
  expect(state.news[0]?.news.takenOn).toEqual([{ topic: "X", reason: "changed_elsewhere" }]);
});

test("rule 10: a topic that is gone is not told while a wish of the host on it is open, whichever it is", () => {
  const unanswered = answer(
    remembered(hostList(["X"]), { changes: [follow("follow-x", "X")] }),
    changed(list(11))
  );
  expect(unanswered.news[0]?.news.takenOff).toEqual([]);
  const explained = answer(
    remembered(hostList(["X"]), { changes: [unfollow("end-x", "X"), follow("follow-x", "X")] }),
    changed(list(11))
  );
  expect(explained.news[0]?.news.takenOff).toEqual([]);
});

test("rule 13: a known-base whole answered stored compares the service's merged list", () => {
  let state = forgotten(
    remembered(hostList(["T", "U"]), { changes: [unfollow("end-u", "U"), follow("v", "V")] })
  );
  state = answer(state, stored(list(20, ["U", "remote"])));
  expect(state.news[0]?.news.answered).toEqual([]);
  expect(state.news[0]?.news.takenOff).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
  expect(state.news[0]?.news.takenOn).toEqual([{ topic: "remote", reason: "changed_elsewhere" }]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({
    base: { log_id: "l1", list_seq: 20n },
    whole: false,
    add: ["V"],
    remove: ["U"],
  });
});

test.each(["l1", "l2"])(
  "rule 13: no heartbeat restarts a known-base recovery while its whole is open, on %s",
  (log_id) => {
    let state = forgotten(remembered());
    const whole = send(state);
    state = heartbeat(
      whole.state,
      whole.state,
      knownMail({
        log_id,
        list_seq: 20n,
        replaces_wanted: true,
      })
    );
    expect(state.open).toBe(whole.call);
    expect(state.otherList).toBeUndefined();
    state = saved(takeAnswer(state, whole.call, stored(list(21, ["T"], log_id)), 0, () => 0));
    expect(nextList(state, 0)).toBeUndefined();
  }
);

test("rule 13: a known-base whole changed in another log asks the host anew without adopting it", () => {
  let state = forgotten(remembered(hostList(["T", "U"]), { changes: [follow("v", "V")] }));
  const whole = send(state);
  state = takeAnswer(whole.state, whole.call, changed(list(3, ["U"], "l2")), 0, () => 0);
  expect(isHostAsked(state)).toBe(true);
  expect(state.base).toMatchObject({ log_id: "l1", list_seq: 10n });
  expect(state.news).toEqual([]);
  expect(nextList(state, 0)).toBeUndefined();
  state = wholeListAfterMark(state, [follow("t", "T"), follow("u", "U")]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, base: { log_id: "l2", list_seq: 3n } });
  state = saved(answer(state, stored(list(5, ["remote"], "l2"))));
  expect(nextList(state, 0)?.add).toEqual(["T", "U", "V"]);
});

test.each([
  { what: "under another log", listSeq: 10n, log: "l2" },
  { what: "under a base that was too high", listSeq: 9_000_000n, log: "l1" },
])(
  "rule 13: each later answer to another try of a stored whole list changes nothing, $what",
  ({ listSeq, log }) => {
    const savedList = { at: { logId: "l1", listSeq }, topics: ["T"] };
    const lost = forgotten(newFollows({ changes: [], isNew: false, savedList }));
    const first = send(lost);
    const again = send(retryList(first.state));
    const own = list(12, ["T"], log);
    const standing = saved(takeAnswer(again.state, first.call, stored(own), 0, () => 0));
    for (const late of [changed(own), changed(list(13, ["T", "U"], log))])
      expect(takeAnswer(standing, again.call, late, 0, () => 0)).toBe(standing);
    expect(isHostAsked(standing)).toBe(false);
    expect(nextList(standing, 0)).toBeUndefined();
  }
);

test("RI1: new-rights sign-in repeats on changed without a host change until stored", () => {
  let state = signIn(signed(), "rights");
  state = saved(answer(state, changed(list(20, ["remote"]))));
  expect(nextList(state, 0)).toMatchObject({
    signIn: true,
    start: false,
    whole: false,
    base: { log_id: "l1", list_seq: 20n },
    add: [],
    remove: [],
  });
  state = saved(answer(state, stored(list(21, ["remote"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 13: a sign-in for replaces_wanted takes the place of a list that is out, and what that list carried goes again", () => {
  const first = send(change(signed(), [follow("t", "T")]));
  const wanted = heartbeat(
    first.state,
    first.state,
    knownMail({ log_id: "l1", list_seq: 10n, replaces_wanted: true })
  );
  const until = takeAnswer(wanted, first.call, stored(list(11, ["T"])), 0, () => 0);
  expect(until.base?.list_seq).toBe(11n);

  const start = send(retryList(wanted));
  expect(start.call).toMatchObject({ start: true, add: [] });
  expect(takeAnswer(start.state, first.call, stored(list(11, ["T"])), 0, () => 0)).toBe(
    start.state
  );
  const again = send(retryList(start.state));
  const done = saved(takeAnswer(again.state, start.call, stored(list(12)), 0, () => 0));
  expect(nextList(done, 0)).toMatchObject({ start: false, add: ["T"] });
});

test("rule 13: a sign-in that goes for replaces_wanted answers the number of that heartbeat too, so a second number asks nothing more", () => {
  const moved = (state: Follows, list_seq: bigint, replaces_wanted = false) =>
    heartbeat(state, state, knownMail({ log_id: "l1", list_seq, replaces_wanted }));
  const start = send(moved(signed(), 8n, true));
  expect(start.call.start).toBe(true);
  const again = send(retryList(moved(start.state, 9n)));
  const done = saved(takeAnswer(again.state, start.call, stored(list(20)), 0, () => 0));
  expect(nextList(done, 0)).toBeUndefined();
});

test("rule 13: an answer of another log ends the question for a number of the old one, so a number of the new log asks anew", () => {
  const start = send(remembered(hostList()));
  const named = heartbeat(
    start.state,
    start.state,
    knownMail({ log_id: "l1", list_seq: (start.call.base?.list_seq ?? 0n) + 1n })
  );
  const moved = saved(takeAnswer(named, start.call, changed(list(8, [], "l2")), 0, () => 0));
  const again = send(moved);
  const newer = heartbeat(again.state, again.state, knownMail({ log_id: "l2", list_seq: 10n }));
  const done = saved(takeAnswer(newer, again.call, stored(list(9, [], "l2")), 0, () => 0));
  expect(nextList(done, 0)).toMatchObject({ base: { log_id: "l2", list_seq: 9n }, start: false });
});

test("rule 13: a second number that comes while the question for the first is out asks nothing more", () => {
  const beat = (state: Follows, list_seq: bigint | null) =>
    heartbeat(state, state, knownMail({ log_id: "l1", list_seq }));
  for (const second of [20n, null]) {
    const asked = send(beat(signed(), 12n));
    const next = beat(asked.state, second);
    const answered = saved(takeAnswer(next, asked.call, changed(list(16)), 0, () => 0));
    expect(answered.base?.list_seq).toBe(16n);
    expect(nextList(answered, 0)).toBeUndefined();
  }
});

test("FO9: a heartbeat-only list check ends at changed without a repeat", () => {
  let state = heartbeat(signed(), signed(), knownMail({ log_id: "l1", list_seq: 20n }));
  state = saved(answer(state, changed(list(20, ["remote"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 7: a word about the session's last move reaches the host without any other news", () => {
  const state = answer(signIn(signed(), "start"), {
    status: "stored",
    list: list(),
    refused: [],
    added: [],
    path_change_saved: "move-7",
  });
  expect(state.news.map(({ news }) => news.pathChangeSaved)).toEqual(["move-7"]);
});

test("FO17: a deferred topic restored from a known base becomes a durable change", () => {
  let state = forgotten(remembered());
  state = answer(
    state,
    {
      status: "stored",
      list: list(11),
      refused: [],
      added: [],
      later: { topics: ["T"], retry_after_ms: 30000 },
    },
    1000
  );
  const generated = { id: "list-11/T", topic: "T", kind: "follow" } as const;
  expect(state.news[0]?.news.changes).toEqual([generated]);
  expect(state.news[0]?.news.takenOff).toEqual([]);
  expect(nextList(state, 30999)).toBeUndefined();
  expect(nextList(state, 31000)?.add).toEqual(["T"]);
  const restart = saved(
    answer(remembered(hostList([], 11n), { changes: [generated] }), stored(list(11)))
  );
  expect(nextList(restart, 0)?.add).toEqual(["T"]);
  const next = saved(answer(state, stored(list(12, ["T"])), 31000));
  expect(next.changes.size).toBe(0);
});

test("FO14: a newer host wish stays above a generated deferred follow", () => {
  const restoring = forgotten(remembered());
  const whole = send(restoring);
  let state = change(whole.state, [unfollow("end-t", "T")]);
  state = takeAnswer(
    state,
    whole.call,
    {
      status: "stored",
      list: list(11),
      refused: [],
      added: [],
      later: { topics: ["T"], retry_after_ms: 30000 },
    },
    0,
    () => 0
  );
  expect(state.news[0]?.news.changes).toBeUndefined();
  expect(nextList(state, 0)?.remove).toEqual(["T"]);
  state = answer(state, stored(list(12)));
  expect(state.news.at(-1)?.news.answered).toEqual(["end-t"]);
});

test("FO15: a saved move word goes unchanged on each start and on no ordinary change", () => {
  let state = newFollows({ changes: [], isNew: false, pathChangeSaved: "move-7" });
  expect(nextList(state, 0)?.path_change_saved).toBe("move-7");
  const answered: SessionListResult = {
    status: "stored",
    list: list(),
    added: [],
    refused: [],
    path_change_saved: "move-8",
  };
  state = saved(answer(state, answered));
  expect(nextList(signIn(state, "start"), 0)?.path_change_saved).toBe("move-8");
  expect(nextList(change(state, [follow("a")]), 0)?.path_change_saved).toBeUndefined();
});

test("FO19: a known-base whole reports each topic that did not fit without replaying it", () => {
  let state = forgotten(remembered(hostList(["T", "U"])));
  const first = send(state);
  const second = send(retryList(first.state));
  const result: SessionListResult = {
    status: "stored",
    list: list(11, ["T"]),
    added: [],
    refused: [{ topic: "U", reason: "list_full" }],
  };
  state = takeAnswer(second.state, first.call, result, 0, () => 0);
  expect(state.news[0]?.news.refused).toEqual([{ topic: "U", reason: "list_full" }]);
  expect(state.news[0]?.news.takenOff).toEqual([]);
  state = saved(state);
  state = takeAnswer(state, second.call, result, 0, () => 0);
  expect(state.news).toEqual([]);
  expect(nextList(state, 0)).toBeUndefined();
});

test("FO17: a repeated restored-whole answer neither regenerates nor postpones its deferred topic", () => {
  const restoring = forgotten(remembered());
  const first = send(restoring);
  const second = send(retryList(first.state));
  const result: SessionListResult = {
    status: "stored",
    list: list(11),
    added: [],
    refused: [],
    later: { topics: ["T"], retry_after_ms: 30000 },
  };
  let state = saved(takeAnswer(second.state, first.call, result, 0, () => 0));
  state = takeAnswer(state, second.call, result, 10000, () => 0);
  expect(state.news).toEqual([]);
  expect(nextList(state, 30000)?.add).toEqual(["T"]);
});

test("FO1: a start without a change sends one sign-in and then nothing", () => {
  const state = newFollows({ changes: [], isNew: false });
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [], remove: [] });
  expect(nextList(saved(answer(state, stored())), 0)).toBeUndefined();
});

test("FO4: a host without its record gets the service's list, and no topic ends", () => {
  const state = answer(newFollows({ changes: [], isNew: false }), changed(list(20, ["remote"])));
  expect(state.news[0]?.news.list?.topics).toEqual(["remote"]);
  expect(nextList(saved(state), 0)).toMatchObject({ whole: false, add: [], remove: [] });
});

test("FO4: a crash before the host has saved followsGone leaves no empty list behind", () => {
  for (const _run of ["before the crash", "after the start"]) {
    const asked = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
    const told = wholeListAfterMark(asked, "not-known");
    expect(told.news.map(({ news }) => news.followsGone)).toEqual([true]);
    expect(nextList(told, 0)).toBeUndefined();
    expect(nextList(saved(told), 0)).toMatchObject({ whole: true, add: [] });
  }
});

test("FO4: with the word that its follows are gone the host's saved list is empty, so a start follows none of them again", () => {
  const savedList = hostList(["T"]);
  let state = answer(newFollows({ changes: [], isNew: false, savedList }), stored(list(11, ["T"])));
  state = heartbeat(saved(state), state, knownMail({ log_id: "l2", list_seq: null }));
  state = saved(wholeListAfterMark(answer(state, { status: "no_list" }), "not-known"));
  const { savedList: left } = state;
  expect(left).toMatchObject({ at: { logId: "l1", listSeq: 11n }, topics: [] });
  const again = saved(answer(restarted(state), { status: "no_list" }));
  expect(nextList(again, 0)).toMatchObject({ whole: true, add: [] });
  const back = answer(restarted(state), changed(list(20, ["T"])));
  expect(back.news[0]?.news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
});

for (const savedList of [hostList(["T"]), undefined])
  test(`FO4: a topic that the service has after all is told once the follows are gone, ${savedList === undefined ? "without" : "with"} a saved list`, () => {
    const start = newFollows({ changes: [], isNew: false, ...(savedList && { savedList }) });
    const early = send(savedList === undefined ? start : signIn(start, "log"));
    const lost = takeAnswer(early.state, early.call, { status: "no_list" }, 0, () => 0);
    const state = wholeListAfterMark(lost, "not-known");
    expect(state.news.at(-1)?.news.followsGone).toBe(true);
    const late = changed(list(3, ["T"], "l2"));
    expect(takeAnswer(state, early.call, late, 0, () => 0)).toBe(state);
    const empty = send(saved(state));
    expect(empty.call).toMatchObject({ whole: true, add: [] });
    const back = takeAnswer(empty.state, empty.call, late, 0, () => 0);
    expect(back.news.at(-1)?.news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    expect(saved(back).savedList).toMatchObject({ at: { logId: "l2" }, topics: ["T"] });
  });

test("FO7: a follow that is too long alone is told and stays away at the next start", () => {
  const state = answer(signed([follow("a", "A")]), "list_too_large");
  expect(state.news[0]?.news.refused).toEqual([{ topic: "A", reason: "list_too_large" }]);
  const kept = saved(state);
  expect(nextList(kept, 0)).toBeUndefined();
  expect(nextList(signed([...kept.changes.values()]), 0)).toBeUndefined();
});

test("FO17: a restored topic that has to wait stays a change, though an earlier follow of it whose answer waits for its save", () => {
  const changes = [follow("t", "T")];
  let state = remembered(hostList([]), { changes, listWasAsked: true });
  state = answer(saved(answer(state, stored(list(11)))), stored(list(12, ["T"])));
  expect(state.news.map(({ news }) => news.answered)).toEqual([["t"]]);
  state = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: null }));
  state = answer(state, { status: "no_list" });
  expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["T"] });
  const later = { topics: ["T"], retry_after_ms: 30_000 };
  state = answer(state, { status: "stored", list: list(13), added: [], refused: [], later });
  expect(state.news.at(-1)?.news.changes).toMatchObject([{ topic: "T", kind: "follow" }]);
  state = saved(state);
  expect(nextList(state, 29_000)).toBeUndefined();
  expect(nextList(state, 30_000)?.add).toEqual(["T"]);
});

test("rule 10: a topic that an open change of the host adds is not told as gone", () => {
  let state = remembered(hostList(["T", "U"]), { changes: [follow("t", "T")] });
  state = answer(state, changed(list(3, [], "l2")));
  expect(state.news.at(-1)?.news.takenOff).toEqual([{ topic: "U", reason: "changed_elsewhere" }]);
  state = saved(answer(saved(state), stored(list(4, [], "l2"))));
  expect(nextList(state, 0)?.add).toEqual(["T"]);
});

test("FO12: a word whose heartbeat answer was lost comes once with a later list", () => {
  const value = { ...list(11), taken_off: new Map([["closed", ["A"]]]) };
  let state = answer(change(signed(), [follow("b", "B")]), stored(value));
  expect(state.news[0]?.news.takenOff).toEqual([{ topic: "A", reason: "closed" }]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ add: [], saved: ["A"] });
  expect(saved(answer(state, stored(list(12)))).saved.size).toBe(0);
});

test("FO16: a loss of all stores after the first stored is no new session", () => {
  let state = signed([], true);
  state = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: null }));
  expect(nextList(state, 0)).toMatchObject({ start: false, new_session: false });
  state = forgotten(state);
  expect(nextList(state, 0)).toMatchObject({ whole: true, new_session: false });
});

test("FO17: a topic that is put off again goes out again after each wait", () => {
  let state = signed([follow("a", "A")]);
  for (const now of [0, 30000, 60000]) {
    expect(nextList(state, now)?.add).toEqual(["A"]);
    const later = { topics: ["A"], retry_after_ms: 30000 };
    state = saved(
      answer(state, { status: "stored", list: list(11), refused: [], added: [], later }, now)
    );
    expect(nextList(state, now + 29999)).toBeUndefined();
  }
});

test("LO2: where the restored service has no list either, the whole list goes out once", () => {
  let state = answer(signIn(signed(), "log"), { status: "no_list" });
  state = wholeListAfterMark(state, [follow("t", "T")]);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, base: null, add: ["T"] });
  state = saved(answer(state, stored(list(3, ["T"], "l2"))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("LO7: the first list stored in the restored log takes the place of a higher number", () => {
  const state = saved(answer(signIn(signed(), "log"), stored(list(3, [], "l2"))));
  expect(state.firstList).toEqual({ log_id: "l2", list_seq: 3n });
});

test("RI5: a list answer under the old rights changes nothing", () => {
  const old = send(signed([follow("a")]));
  const state = signIn(old.state, "rights");
  expect(takeAnswer(state, old.call, stored(list(20, ["a"])), 0, () => 0)).toBe(state);
});

test("EN3: the id by which the list ends is that of the newest sign-in", () => {
  const state = saved(answer(signIn(signed(), "start"), stored(list(11))));
  expect(state.newestList).toBe("list-11");
});

test("FO14: an end made while the generated follow is being saved stays the newer wish", () => {
  let state = forgotten(remembered());
  state = answer(state, {
    status: "stored",
    list: list(11),
    refused: [],
    added: [],
    later: { topics: ["T"], retry_after_ms: 30000 },
  });
  expect(state.news[0]?.news.changes).toEqual([{ id: "list-11/T", topic: "T", kind: "follow" }]);
  state = change(state, [unfollow("end-t", "T")]);
  state = saved(state);
  expect(nextList(state, 0)?.remove).toEqual(["T"]);
  state = answer(state, stored(list(12)));
  expect(state.news[0]?.news.answered).toEqual(["list-11/T", "end-t"]);
});
