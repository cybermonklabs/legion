import { expect, test } from "bun:test";
import type { SessionList, SessionListResult } from "@legion/contracts/envoy-native";
import {
  answer,
  besidesId,
  changed,
  follow,
  forgotten,
  HIGH,
  hostList,
  knownMail,
  list,
  marks,
  newFollows,
  nextList,
  pageEnded,
  remembered,
  restarted,
  saved,
  send,
  signed,
  stored,
  takeAnswer,
  unfollow,
  wholeListAfterMark,
  writeOf,
} from "../../test/native/follows-bench";
import {
  change,
  endSent,
  heartbeat,
  isHostAsked,
  reconnect,
  retryList,
  signIn,
} from "../native/follows";

test("FO5: the end of the mark is said once, and only where a mark stands", () => {
  const state = pageEnded(remembered(hostList(), { listWasAsked: true }));
  expect(pageEnded(state)).toBe(state);
  const unmarked = remembered();
  expect(pageEnded(unmarked)).toBe(unmarked);
});

test("FO14: the host's whole-list changes retain the order and ids of overtaken wishes", () => {
  let state = answer(newFollows({ changes: [], isNew: false }), {
    status: "no_list",
    last_write: null,
  });
  state = wholeListAfterMark(state, [follow("a", "X"), unfollow("b", "X"), follow("c", "X")]);
  state = answer(state, stored(list(11, ["X"])));
  expect(state.news[0]?.news.answered).toEqual(["a", "b", "c"]);
});

test("FO4: not-known signs in empty even while this program has an unanswered follow", () => {
  let state = answer(newFollows({ changes: [follow("a")], isNew: false }), {
    status: "no_list",
    last_write: null,
  });
  state = saved(wholeListAfterMark(state, "not-known"));
  expect(nextList(state, 0)?.add).toEqual([]);
  state = saved(answer(state, stored()));
  expect(nextList(state, 0)?.add).toEqual(["a"]);
});

test("FO5: a second loss of the list after the mark's end gets a mark of its own", () => {
  let state = saved(pageEnded(newFollows({ changes: [], isNew: false, listWasAsked: true })));
  expect(state.listWasAsked).toBe(false);
  state = answer(state, { status: "no_list", last_write: null });
  expect(marks(state)).toEqual(["mark"]);
  state = wholeListAfterMark(saved(state), [follow("a")]);
  expect(saved(answer(state, stored(list(11, ["a"])))).listWasAsked).toBe(true);
});

test("FO5: a fresh durable whole-list wish survives saving an older answer", () => {
  const state = answer(signed([follow("a", "A")]), stored());
  const start = send(signIn(state, "log"));
  let next = wholeListAfterMark(
    takeAnswer(start.state, start.call, { status: "no_list", last_write: null }, 0, () => 0),
    [follow("w", "A")]
  );
  next = saved(next);
  expect(nextList(next, 0)?.add).toEqual(["A"]);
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

test("FO4: whole-list recovery keeps its host question and each save gate separate", () => {
  let state = newFollows({ changes: [], isNew: false });
  expect(isHostAsked(state)).toBe(false);
  state = answer(state, { status: "no_list", last_write: null });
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
  state = answer(signIn(state, "log"), { status: "no_list", last_write: null });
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
  expect(ended.savedList).toMatchObject({
    at: { logId: "l1", listSeq: 12n, write: writeOf(12) },
    topics: ["T"],
  });
  const resumed = restarted(ended);
  const base = { log_id: "l1", list_seq: 12n };
  expect(nextList(resumed, 0)).toMatchObject({ start: true, whole: false, base });
  expect(nextList(forgotten(resumed), 0)).toMatchObject({ whole: true, add: ["T"], base });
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
  expect(state.firstList).toEqual({ log_id: "l1", list_seq: 21n, write: writeOf(21) });
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["U"] });
  state = saved(answer(state, stored(list(22, ["kept", "remote", "U"]))));
  expect(nextList(state, 0)).toBeUndefined();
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
  state = wholeListAfterMark(answer(state, { status: "no_list", last_write: null }), [
    follow("t", "T"),
  ]);
  expect(nextList(state, 0)).toMatchObject({ whole: true, base: null, add: ["T"] });
  state = answer(state, changed(list(3, [], "l2")));
  expect(state.news.at(-1)?.news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 3n } });
});

test("rule 13: outside that recovery no save of a list holds up a sign-in", () => {
  let state = answer(newFollows({ changes: [], isNew: false }), {
    status: "no_list",
    last_write: null,
  });
  state = wholeListAfterMark(state, [follow("t", "T")]);
  state = answer(state, changed(list(12, ["U"])));
  expect(state.news.at(-1)?.news.list?.topics).toEqual(["U"]);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 12n } });
  const other = remembered();
  const taken = answer(other, changed(list(12, ["U"])));
  expect(taken.news).toHaveLength(1);
  expect(nextList(taken, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 12n } });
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
  expect(takeAnswer(state, first.call, stored(list(11, ["T"])), 0, () => 0)).toEqual({
    ...state,
    newestList: { id: "list-11", call: first.call.call },
  });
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
    const savedList = { at: { logId: "l1", listSeq, write: writeOf(listSeq) }, topics: ["T"] };
    const lost = forgotten(newFollows({ changes: [], isNew: false, savedList }));
    const first = send(lost);
    const again = send(retryList(first.state));
    const own = list(12, ["T"], log);
    const standing = saved(takeAnswer(again.state, first.call, stored(own), 0, () => 0));
    for (const late of [changed(own), changed(list(13, ["T", "U"], log))])
      expect(besidesId(takeAnswer(standing, again.call, late, 0, () => 0))).toEqual(
        besidesId(standing)
      );
    expect(isHostAsked(standing)).toBe(false);
    expect(nextList(standing, 0)).toBeUndefined();
  }
);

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

test("FO4: a host without its record gets the service's list, and no topic ends", () => {
  const state = answer(newFollows({ changes: [], isNew: false }), changed(list(20, ["remote"])));
  expect(state.news[0]?.news.list?.topics).toEqual(["remote"]);
  expect(nextList(saved(state), 0)).toMatchObject({ whole: false, add: [], remove: [] });
});

test("FO4: a crash before the host has saved followsGone leaves no empty list behind", () => {
  for (const _run of ["before the crash", "after the start"]) {
    const asked = answer(newFollows({ changes: [], isNew: false }), {
      status: "no_list",
      last_write: null,
    });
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
  state = saved(
    wholeListAfterMark(answer(state, { status: "no_list", last_write: null }), "not-known")
  );
  const { savedList: left } = state;
  expect(left).toMatchObject({ at: { logId: "l1", listSeq: 11n, write: writeOf(11) }, topics: [] });
  const again = saved(answer(restarted(state), { status: "no_list", last_write: null }));
  expect(nextList(again, 0)).toMatchObject({ whole: true, add: [] });
  const back = answer(restarted(state), changed(list(20, ["T"])));
  expect(back.news[0]?.news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
});

for (const savedList of [hostList(["T"]), undefined])
  test(`FO4: a topic that the service has after all is told once the follows are gone, ${savedList === undefined ? "without" : "with"} a saved list`, () => {
    const start = newFollows({ changes: [], isNew: false, ...(savedList && { savedList }) });
    const early = send(savedList === undefined ? start : signIn(start, "log"));
    const lost = takeAnswer(
      early.state,
      early.call,
      { status: "no_list", last_write: null },
      0,
      () => 0
    );
    const state = wholeListAfterMark(lost, "not-known");
    expect(state.news.at(-1)?.news.followsGone).toBe(true);
    const late = changed(list(3, ["T"], "l2"));
    expect(besidesId(takeAnswer(state, early.call, late, 0, () => 0))).toEqual(besidesId(state));
    const empty = send(saved(state));
    expect(empty.call).toMatchObject({ whole: true, add: [] });
    const back = takeAnswer(empty.state, empty.call, late, 0, () => 0);
    expect(back.news.at(-1)?.news.takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    expect(saved(back).savedList).toMatchObject({ at: { logId: "l2" }, topics: ["T"] });
  });

test("FO17: a restored topic that has to wait stays a change, though an earlier follow of it whose answer waits for its save", () => {
  const changes = [follow("t", "T")];
  let state = remembered(hostList([]), { changes, listWasAsked: true });
  state = answer(saved(answer(state, stored(list(11)))), stored(list(12, ["T"])));
  expect(state.news.map(({ news }) => news.answered)).toEqual([["t"]]);
  state = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: null }));
  state = answer(state, { status: "no_list", last_write: null });
  expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["T"] });
  const later = { topics: ["T"], retry_after_ms: 30_000 };
  state = answer(state, { status: "stored", list: list(13), added: [], refused: [], later });
  expect(state.news.at(-1)?.news.changes).toMatchObject([{ topic: "T", kind: "follow" }]);
  state = saved(state);
  expect(nextList(state, 29_000)).toBeUndefined();
  expect(nextList(state, 30_000)?.add).toEqual(["T"]);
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
  let state = answer(signIn(signed(), "log"), { status: "no_list", last_write: null });
  state = wholeListAfterMark(state, [follow("t", "T")]);
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: true, base: null, add: ["T"] });
  state = saved(answer(state, stored(list(3, ["T"], "l2"))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 7: a known-base whole that hears a newer list of the same log adds nothing back", () => {
  const again = { ...follow("t", "T"), wasFollowed: true as const };
  const lost = forgotten(remembered(hostList(["T", "U"]), { changes: [again] }));
  const state = answer(lost, changed(list(12, ["U"])));
  expect(state.news.map(({ news }) => [news.takenOff, news.takenOn])).toEqual([
    [[{ topic: "T", reason: "changed_elsewhere" }], []],
  ]);
  expect(isHostAsked(state)).toBe(false);
});

test("a word of the host that no question waits for changes no whole list", () => {
  const lost = forgotten(remembered());
  expect(wholeListAfterMark(lost, "not-known")).toBe(lost);
  const state = wholeListAfterMark(lost, [follow("v", "V")]);
  expect(nextList(state, 0)).toMatchObject({ whole: true, add: ["T"], changes: [] });
  expect(state.changes.get("V")).toMatchObject({ id: "v" });
});

const known = { ...list(11, ["A", "B"]), leaves_out: [{ topic: "A", what: ["x", "y"] }] };
test.each<[string, Partial<SessionList>, boolean]>([
  ["nothing", {}, false],
  ["its number", { list_seq: 12n }, true],
  ["its log", { log_id: "l2" }, true],
  ["a topic", { topics: ["A", "C"] }, true],
  ["how many topics it has", { topics: ["A", "B", "C"] }, true],
  ["the topic that leaves something out", { leaves_out: [{ topic: "B", what: ["x", "y"] }] }, true],
  ["what a topic leaves out", { leaves_out: [{ topic: "A", what: ["x", "z"] }] }, true],
  ["how much it leaves out", { leaves_out: [{ topic: "A", what: ["x"] }] }, true],
  ["that nothing is left out", { leaves_out: [] }, true],
])("a list goes to the host once more where it changes %s", (_name, part, isSaved) => {
  const state = saved(answer(signIn(signed(), "start"), stored(known)));
  const next = answer(signIn(state, "start"), stored({ ...known, ...part }));
  expect(next.news.some(({ news }) => news.list !== undefined)).toBe(isSaved);
});
