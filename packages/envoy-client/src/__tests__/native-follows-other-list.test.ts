import { describe, expect, test } from "bun:test";
import {
  answer,
  besidesId,
  changed,
  follow,
  forgotten,
  HIGH,
  hostList,
  knownMail,
  type ListAnswer,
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
  writeOf,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat, isHostAsked, retryList, signIn } from "../native/follows";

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
  state = saved(answer(state, { status: "no_list", last_write: null }));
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
    at: { logId: "l1", listSeq: 11n, write: writeOf(11) },
  });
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
    list: { at: { logId: log, listSeq: 12n, write: writeOf(12, log) }, topics: ["U", "remote"] },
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

test("rule 13: a retired stored reply cannot cancel the host question or its wishes", () => {
  const first = send(forgotten(remembered(hostList(["T"], HIGH))));
  const again = send(retryList(first.state));
  let state = takeAnswer(again.state, first.call, changed(list(12)), 0, () => 0);
  expect(isHostAsked(state)).toBe(true);
  expect(besidesId(takeAnswer(state, again.call, stored(list(13, ["T"])), 0, () => 0))).toEqual(
    besidesId(state)
  );
  state = saved(wholeListAfterMark(state, [follow("t", "T")]));
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
  state = saved(answer(state, stored(list(14))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T"] });
  state = answer(state, stored(list(15, ["T"])));
  expect(state.news.flatMap(({ news }) => news.answered)).toEqual(["t"]);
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
    remembered(hostList(["T", "U"], HIGH), {
      changes: [follow("again-t", "T"), unfollow("end-t", "T")],
    }),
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
  expect(besidesId(takeAnswer(state, again.call, changed(list(5, [], "l2")), 0, () => 0))).toEqual(
    besidesId(state)
  );
  expect(state.base).toMatchObject({ log_id: "l2", list_seq: 12n });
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

test("RI1: new-rights sign-in repeats on changed without a host change until stored", () => {
  let state = signIn(signed(), "rights");
  state = saved(answer(state, changed(list(20, ["remote"]))));
  expect(nextList(state, 0)).toMatchObject({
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
  expect(takeAnswer(start.state, first.call, stored(list(11, ["T"])), 0, () => 0)).toEqual({
    ...start.state,
    newestList: { id: "list-11", call: first.call.call },
  });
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

for (const [how, word] of [
  ["stored under the same number", stored(list(10, ["T"]))],
  ["stored under a higher one", stored(list(12, ["T"]))],
  ["changed by another program", changed(list(12, ["T"]))],
] as const)
  test(`rule 13: a list that is taken in settles a heartbeat that said there is none: ${how}`, () => {
    const known = saved(answer(remembered(hostList()), stored(list(10, ["T"]))));
    const { state, call } = send(change(known, [follow("u", "U")]));
    const heard = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: null }));
    const settled = saved(takeAnswer(heard, call, word, 0, () => 0));
    expect(settled.otherList).toBeUndefined();
    const { changes: _, ...rest } = settled;
    expect(nextList({ ...rest, changes: new Map() }, 0)).toBeUndefined();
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

test("LO7: the first list stored in the restored log takes the place of a higher number", () => {
  const state = saved(answer(signIn(signed(), "log"), stored(list(3, [], "l2"))));
  expect(state.firstList).toEqual({ log_id: "l2", list_seq: 3n, write: writeOf(3, "l2") });
});

test("RI5: a list answer under the old rights leaves only its list for the end", () => {
  const old = send(signed([follow("a")]));
  const state = signIn(old.state, "rights");
  expect(takeAnswer(state, old.call, stored(list(20, ["a"])), 0, () => 0)).toEqual({
    ...state,
    newestList: { id: "list-20", call: old.call.call },
  });
});
