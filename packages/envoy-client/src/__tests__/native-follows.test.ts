import { describe, expect, test } from "bun:test";
import {
  change,
  endSent,
  type Follows,
  firstPage,
  gapSaved,
  heartbeat,
  type ListAnswer,
  type ListCall,
  newFollows,
  nextList,
  reconnect,
  retryList,
  type StoredList,
  saveNews,
  signIn,
  startList,
  type TopicChange,
  takeAnswer,
  wholeList,
} from "../native/follows";

const follow = (id: string, topic = id): TopicChange => ({ id, topic, kind: "follow" });
const unfollow = (id: string, topic = id): TopicChange => ({ id, topic, kind: "unfollow" });
const list = (seq = 10, topics: readonly string[] = [], log_id = "l1"): StoredList => ({
  log_id,
  list_seq: BigInt(seq),
  list_id: `list-${seq}`,
  topics,
  leaves_out: [],
  taken_off: [],
});
const stored = (value = list()): ListAnswer => ({ status: "stored", list: value, refused: [] });
function send(state: Follows, now = 0): { state: Follows; call: ListCall } {
  const sent = startList(state, now);
  if (sent === undefined) throw new Error("no list is due");
  return sent;
}
function answer(state: Follows, word: ListAnswer, now = 0): Follows {
  const sent = send(state, now);
  return takeAnswer(sent.state, sent.call, word, now);
}
function saved(state: Follows): Follows {
  const pending = state.news[0];
  if (pending === undefined) return state;
  return saved(saveNews(state, pending.id));
}
function signed(changes: readonly TopicChange[] = [], isNew = false): Follows {
  return saved(answer(newFollows({ changes, isNew }), stored()));
}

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
    let state = answer(newFollows({ changes: [follow("local")], isNew: false }), {
      status: "changed",
      list: list(20, ["remote"]),
    });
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
    expect(state.wholeRequested).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
    state = wholeList(state, "not-known");
    expect(state.news[0]?.news.followsGone).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
    state = saved(state);
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, add: [], base: null });
  });
  test("FO5: only no_list asks the host for a durable whole list", () => {
    let state = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
    state = wholeList(state, [follow("x"), follow("y")]);
    expect(state.listWasAsked).toBe(true);
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, add: ["x", "y"] });
    state = saved(answer(state, stored(list(20, ["x", "y"]))));
    expect(nextList(state, 0)).toBeUndefined();
    const restart = newFollows({ changes: [], isNew: false, listWasAsked: true });
    expect(firstPage(restart, true).followsSlept).toBe(true);
    expect(firstPage(restart, false).state.news[0]?.news.listAskIsOver).toBe(true);
    expect(saved(firstPage(restart, false).state).listWasAsked).toBe(false);
  });
  test("FO6: a competing whole list becomes ordinary local additions on the new base", () => {
    let state = wholeList(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list" }),
      [follow("x"), follow("y")]
    );
    state = saved(answer(state, { status: "changed", list: list(20, ["remote"]) }));
    expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [] });
    state = saved(answer(state, stored(list(21, ["remote"]))));
    expect(nextList(state, 0)).toMatchObject({ whole: false, add: ["x", "y"] });
  });
  test("FO15, FO16: reconnect and rights keep the first sign-in and new_session until stored", () => {
    let state = newFollows({ changes: [follow("x")], isNew: true });
    const first = send(state);
    state = reconnect(first.state);
    expect(nextList(state, 0)).toMatchObject({ start: true, new_session: true, add: [] });
    expect(takeAnswer(state, first.call, stored(), 0)).toBe(state);
    state = signIn(state, "rights");
    expect(nextList(state, 0)).toMatchObject({ start: true, new_session: true });
    state = answer(state, { status: "no_list" });
    state = wholeList(state, [follow("x")]);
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
    state = saved(answer(state, { status: "changed", list: list(3, ["other"], "l2") }));
    state = saved(answer(state, stored(list(4, ["other"], "l2"))));
    expect(nextList(state, 0)).toMatchObject({
      whole: false,
      start: false,
      add: ["U"],
      remove: [],
    });
    expect(state.firstList).toEqual({ log_id: "l2", list_seq: 4n });
    expect(state.wholeRequested).toBe(false);
  });
  test("LO10: the newest requested list answer can lower both the base and the first list", () => {
    let state = signed();
    state = change(state, [follow("a")]);
    const old = send(state);
    state = retryList(old.state);
    const newest = send(state);
    state = takeAnswer(newest.state, newest.call, stored(list(3)), 0);
    expect(state.base?.list_seq).toBe(3n);
    expect(state.firstList?.list_seq).toBe(3n);
    expect(takeAnswer(state, old.call, stored(list(99)), 0)).toBe(state);
    expect(takeAnswer(state, newest.call, stored(list(99)), 0)).toBe(state);
  });
  test("FO9, LO10: a heartbeat begun before a list answer cannot lower it or demand another sign-in", () => {
    let state = signed();
    const fence = state.listAnswers;
    state = change(state, [follow("a")]);
    state = saved(answer(state, stored(list(20, ["a"]))));
    expect(heartbeat(state, fence, { log_id: "l1", list_seq: null, taken_off: [] })).toBe(state);
    expect(heartbeat(state, fence, { log_id: "l1", list_seq: 2n, taken_off: [] })).toBe(state);
    expect(
      heartbeat(state, state.listAnswers, { log_id: "l1", list_seq: 2n, taken_off: [] }).firstList
        ?.list_seq
    ).toBe(2n);
  });
  test("LO9: a current replaces_wanted asks for one sign-in without a topic change", () => {
    let state = signed([follow("x")]);
    state = heartbeat(state, state.listAnswers, {
      log_id: "l1",
      list_seq: 10n,
      taken_off: [],
      replaces_wanted: true,
    });
    expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
    state = saved(answer(state, stored()));
    expect(
      heartbeat(state, state.listAnswers - 1, {
        log_id: "l1",
        list_seq: 10n,
        taken_off: [],
        replaces_wanted: true,
      })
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
      state = saved(takeAnswer(state, first.call, stored(list(11, ["X"])), 0));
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
    expect(state.changes.get("X")?.before).toEqual(["b"]);
    expect(state.changes.get("X")?.id).toBe("c");
  });
  test("FO17: later waits for its own deadline and an unrelated topic goes immediately", () => {
    let state = signed([follow("a", "A"), follow("b", "B")]);
    state = answer(state, {
      status: "stored",
      list: list(11, ["B"]),
      refused: [],
      later: { topics: ["A"], until: 30000 },
    });
    expect(state.news[0]?.news.answered).toEqual(["b"]);
    expect(state.news[0]?.news.later).toEqual([follow("a", "A")]);
    state = saved(state);
    expect(state.changes.get("A")?.until).toBe(30000);
    expect(nextList(state, 29999)).toBeUndefined();
    state = change(state, [follow("c", "C")]);
    expect(nextList(state, 1)?.add).toEqual(["C"]);
    state = saved(answer(state, stored(list(12, ["B", "C"])), 1));
    expect(nextList(state, 30000)?.add).toEqual(["A"]);
  });
  test("FO17: later on a whole list stays a durable unanswered change across restart", () => {
    let state = wholeList(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list" }),
      [follow("a", "A"), follow("b", "B")]
    );
    state = answer(state, {
      status: "stored",
      list: list(11, ["B"]),
      refused: [],
      later: { topics: ["A"], until: 30000 },
    });
    expect(state.firstList).toEqual({ log_id: "l1", list_seq: 11n });
    expect(state.news[0]?.news.later).toEqual([follow("a", "A")]);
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
        { status: "stored", list: list(11), refused: [], later: { topics: ["X"], until: 30000 } },
        0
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
    state = answer(state, { status: "list_too_large" });
    expect(nextList(state, 0)).toMatchObject({ add: [], remove: ["old"] });
    state = saved(answer(state, stored(list(11))));
    expect(nextList(state, 0)?.add).toEqual(["A"]);
    state = saved(answer(state, stored(list(12, ["A"]))));
    expect(nextList(state, 0)?.add).toEqual(["B"]);
    state = answer(state, { status: "list_too_large" });
    expect(state.news[0]?.news.refused).toEqual([{ topic: "B", reason: "list_too_large" }]);
    expect(state.news[0]?.news.answered).toEqual(["b"]);
    state = saved(state);
    expect(nextList(state, 0)?.add).toEqual(["C"]);
    state = saved(answer(state, stored(list(13, ["A", "C"]))));
    expect(nextList(state, 0)).toBeUndefined();
  });
  test("FO11, FO19: refused, instead, unknown leaves-out words and partial whole acceptance reach the host unchanged", () => {
    let state = wholeList(
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list" }),
      [follow("a", "A"), follow("b", "B")]
    );
    const value = { ...list(11, ["A"]), leaves_out: [{ topic: "A", what: ["future_word"] }] };
    state = answer(state, {
      status: "stored",
      list: value,
      refused: [{ topic: "B", reason: "list_full", instead: "other" }],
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
    const word = {
      log_id: "l1",
      list_seq: 10n,
      taken_off: [{ topic: "A", reason: "future_reason" }],
    };
    state = heartbeat(state, state.listAnswers, word);
    expect(state.news[0]?.news.takenOff).toEqual(word.taken_off);
    expect(state.saved.size).toBe(0);
    state = heartbeat(state, state.listAnswers, word);
    expect(state.news).toHaveLength(1);
    state = saved(state);
    expect(nextList(state, 0)?.saved).toEqual(["A"]);
    state = change(state, [follow("b", "B")]);
    expect(nextList(state, 0)?.add).toEqual(["B"]);
    expect(heartbeat(state, state.listAnswers, word).news).toEqual([]);
  });
  test("rule 14, FO18: once the end is sent no rights, heartbeat or host wish sends a list", () => {
    let state = endSent(signed());
    state = change(signIn(state, "rights"), [follow("x")]);
    state = heartbeat(state, state.listAnswers, {
      log_id: "l2",
      list_seq: null,
      taken_off: [],
      replaces_wanted: true,
    });
    expect(nextList(state, 0)).toBeUndefined();
  });
});

test("FO12: an unsaved taken-off notice holds back no unrelated change", () => {
  let state = signed();
  state = heartbeat(state, state.listAnswers, {
    log_id: "l1",
    list_seq: 10n,
    taken_off: [{ topic: "A", reason: "closed" }],
  });
  state = change(state, [follow("b", "B")]);
  expect(nextList(state, 0)?.add).toEqual(["B"]);
});

test("FO9: a nameless heartbeat cannot abandon the sign-in already under way", () => {
  const first = send(newFollows({ changes: [], isNew: true }));
  const state = heartbeat(first.state, first.state.listAnswers, {
    log_id: "l1",
    list_seq: null,
    taken_off: [],
  });
  expect(takeAnswer(state, first.call, stored(), 0).isNew).toBe(false);
});

test("rule 7: a slow answer counts before a newer answer and each wish is reported once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = takeAnswer(second.state, first.call, stored(list(11, ["a"])), 0);
  expect(state.news[0]?.news.answered).toEqual(["a"]);
  state = saved(state);
  state = takeAnswer(state, second.call, stored(list(12, ["a"])), 0);
  expect(state.base?.list_seq).toBe(12n);
  expect(state.news).toEqual([]);
});

test("FO5: an empty later page cannot end an unsaved slept-topics gap", () => {
  const restored = newFollows({ changes: [], isNew: false, listWasAsked: true });
  const first = firstPage(restored, true);
  expect(first.followsSlept).toBe(true);
  const later = firstPage(first.state, false);
  expect(later.state.news).toEqual([]);
  expect(firstPage(gapSaved(later.state), true).followsSlept).toBe(false);
});

test("rule 6: a same-rights sign-in keeps the first list and a rights-only list is no program start", () => {
  const state = signed();
  expect(signIn(state, "start").firstList).toEqual(state.firstList);
  expect(nextList(signIn(state, "rights"), 0)).toMatchObject({ start: false, add: [], remove: [] });
});

test("FO14: the host's whole-list changes retain the order and ids of overtaken wishes", () => {
  let state = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
  state = wholeList(state, [follow("a", "X"), unfollow("b", "X"), follow("c", "X")]);
  state = answer(state, stored(list(11, ["X"])));
  expect(state.news[0]?.news.answered).toEqual(["a", "b", "c"]);
});

test("FO9: an ordinary change's answer does not settle a sign-in requested while it was open", () => {
  const pending = send(signed([follow("a")]));
  let state = heartbeat(pending.state, pending.state.listAnswers, {
    log_id: "l1",
    list_seq: 10n,
    taken_off: [],
    replaces_wanted: true,
  });
  state = saved(takeAnswer(state, pending.call, stored(list(11, ["a"])), 0));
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
      },
      0
    )
  );
  state = takeAnswer(
    state,
    second.call,
    {
      status: "stored",
      list: list(11),
      refused: [{ topic: "a", reason: "unknown_reason" }],
    },
    0
  );
  expect(state.news).toEqual([]);
});

test("FO11: a refused follow is replayed after a crash before saving and never after saving", () => {
  const pending = follow("a", "A");
  let state = answer(signed([pending]), {
    status: "stored",
    list: list(11),
    refused: [{ topic: "A", reason: "future_refusal", instead: "B" }],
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
  state = saved(wholeList(state, "not-known"));
  expect(nextList(state, 0)?.add).toEqual([]);
  state = saved(answer(state, stored()));
  expect(nextList(state, 0)?.add).toEqual(["a"]);
});

test("FO5: a second whole-list request starts a new first-page decision", () => {
  let state = newFollows({ changes: [], isNew: false, listWasAsked: true });
  state = gapSaved(firstPage(state, true).state);
  state = wholeList(answer(state, { status: "no_list" }), [follow("a")]);
  state = saved(answer(state, stored(list(11, ["a"]))));
  expect(firstPage(state, true).followsSlept).toBe(true);
});

test("FO7: a repeated single-follow size refusal is reported only once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = saved(takeAnswer(second.state, first.call, { status: "list_too_large" }, 0));
  state = takeAnswer(state, second.call, { status: "list_too_large" }, 0);
  expect(state.news).toEqual([]);
});

test("FO5: a fresh durable whole-list wish survives saving an older answer", () => {
  const state = answer(signed([follow("a", "A")]), stored());
  const start = send(signIn(state, "log"));
  let next = wholeList(takeAnswer(start.state, start.call, { status: "no_list" }, 0), [
    follow("w", "A"),
  ]);
  next = saved(next);
  expect(nextList(next, 0)?.add).toEqual(["A"]);
});
