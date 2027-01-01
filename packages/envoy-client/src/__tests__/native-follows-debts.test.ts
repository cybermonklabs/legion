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
  unfollow,
  wholeListAfterMark,
  writeOf,
} from "../../test/native/follows-bench";
import {
  change,
  type Follows,
  heartbeat,
  isHostAsked,
  isRecoveryOpen,
  reconnect,
  retryList,
  signIn,
} from "../native/follows";
import { wholeList } from "../native/list-answer";
import { askEndFailed, endAsk, pastGaps, saveNews } from "../native/list-save";
import { queueNews } from "../native/session-news";

const marked = { ...follow("t", "T"), wasFollowed: true } as const;
const lower = () => {
  const state = saved(answer(remembered(hostList()), stored(list(10, ["T"]))));
  return answer(
    heartbeat(state, state, knownMail({ log_id: "l1", list_seq: 9n })),
    changed(list(9))
  );
};

test("start debt begins at start and ends only at stored start", () => {
  let state = newFollows({ changes: [follow("a")], isNew: false });
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
  state = saved(answer(state, changed(list(12))));
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
  state = saved(answer(state, stored(list(13))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["a"] });
});

test("an ordinary stored answer cannot pay a later start debt", () => {
  const first = send(signed([follow("a")]));
  const state = saved(
    takeAnswer(signIn(first.state, "start"), first.call, stored(list(11)), 0, () => 0)
  );
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
});

test("rights debt begins at new rights and ends only at stored sign-in", () => {
  let state = signIn(signed([follow("a")]), "rights");
  expect(nextList(state, 0)).toMatchObject({ start: false, add: [] });
  state = saved(answer(state, changed(list(12))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: [] });
  state = saved(answer(state, stored(list(13))));
  expect(nextList(state, 0)).toMatchObject({ add: ["a"] });
});

test("rights acquired during a host question survive its answer", () => {
  let state = signIn(lower(), "rights");
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(wholeListAfterMark(state, "not-known"));
  expect(nextList(state, 0)).toMatchObject({ start: false, whole: false, add: [] });
  expect(state.firstList).toBeUndefined();
});

test("lost payload begins at no_list and ends at the next adopted list", () => {
  let state = forgotten(remembered());
  expect(nextList(state, 0)).toMatchObject({ whole: true, start: true, add: ["T"] });
  state = answer(state, changed(list(12, ["U"])));
  expect(nextList(state, 0)).toMatchObject({ whole: false, start: true, add: [] });
  state = saved(answer(state, stored(list(13, ["U"]))));
  expect(nextList(state, 0)).toBeUndefined();
});

test("new rights preserve the lost payload and its saved base", () => {
  const state = signIn(forgotten(remembered()), "rights");
  expect(nextList(state, 0)).toMatchObject({ whole: true, base: { list_seq: 10n }, add: ["T"] });
});

test("a lower changed answer adopts nothing until the host answers", () => {
  let state = lower();
  expect(isHostAsked(state)).toBe(true);
  expect(state.base?.list_seq).toBe(10n);
  expect(state.news).toEqual([]);
  expect(state.firstList?.list_seq).toBe(10n);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(wholeListAfterMark(state, [marked]));
  expect(isHostAsked(state)).toBe(false);
  expect(state.base?.list_seq).toBe(9n);
  expect(nextList(state, 0)).toMatchObject({ start: false, whole: false, add: ["T"] });
});

test("a marked crash before host topics are durable asks again", () => {
  const disk = { changes: [], isNew: false, listWasAsked: true };
  const state = answer(newFollows(disk), changed(list(12, ["U"])));
  expect(isHostAsked(state)).toBe(true);
  expect(state.base).toBeUndefined();
  const recovered = wholeListAfterMark(state, [marked]);
  expect(recovered.news.flatMap(({ news }) => news.takenOn)).toEqual([
    { topic: "T", reason: "changed_elsewhere" },
  ]);
  expect(nextList(recovered, 0)).toBeUndefined();
  expect(nextList(saved(recovered), 0)).toMatchObject({ start: true, whole: false, add: [] });
});

test("a question survives retired stored answers and a rights fence", () => {
  const first = send(newFollows({ changes: [], isNew: false }));
  const second = send(retryList(first.state));
  let state = takeAnswer(
    second.state,
    first.call,
    { status: "no_list", last_write: null },
    0,
    () => 0
  );
  state = saved(state);
  state = takeAnswer(state, second.call, stored(list(12)), 0, () => 0);
  state = signIn(state, "rights");
  expect(isHostAsked(state)).toBe(true);
  expect(nextList(state, 0)).toBeUndefined();
  state = wholeListAfterMark(state, [marked]);
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toMatchObject({ whole: true, start: true, add: ["T"] });
});

test("the exact marker save gates list and host callback", () => {
  const state = answer(newFollows({ changes: [], isNew: false }), {
    status: "no_list",
    last_write: null,
  });
  expect(isHostAsked(state)).toBe(false);
  expect(nextList(state, 0)).toBeUndefined();
  expect(isHostAsked(saveNews(state, -1))).toBe(false);
  expect(isHostAsked(saved(state))).toBe(true);
});

test("the exact restoration save releases the gate despite a later unrelated save", () => {
  const asked = answer(
    newFollows({ changes: [], isNew: false, listWasAsked: true }),
    changed(list(12))
  );
  const restoring = wholeListAfterMark(asked, [marked]);
  const first = restoring.news[0];
  if (first === undefined) throw new Error("no restoration notice");
  const state = queueNews(restoring, {
    list: { at: { logId: "l1", listSeq: 13n, write: writeOf(13) }, topics: [], leavesOut: [] },
  });
  expect(nextList(state, 0)).toBeUndefined();
  expect(nextList(saveNews(state, -1), 0)).toBeUndefined();
  const next = saveNews(state, first.id);
  expect(next.news).toHaveLength(1);
  expect(nextList(next, 0)).toMatchObject({ start: true, whole: false });
});

test("rights and reconnect cannot release an unsaved empty-list gate", () => {
  const lost = forgotten(newFollows({ changes: [], isNew: false }));
  const state = signIn(reconnect(wholeListAfterMark(lost, "not-known")), "rights");
  expect(nextList(state, 0)).toBeUndefined();
  expect(nextList(saved(state), 0)).toMatchObject({ whole: true, add: [] });
});

test("the durable mark begins only at its save and ends only at completion save", () => {
  let state = answer(remembered(), { status: "no_list", last_write: null });
  expect(state.listWasAsked).toBe(false);
  state = saved(state);
  expect(state.listWasAsked).toBe(true);
  state = saved(answer(state, stored(list(11, ["T"]))));
  state = pageEnded(state);
  expect(state.listWasAsked).toBe(true);
  expect(pageEnded(state)).toBe(state);
  expect(saved(state).listWasAsked).toBe(false);
});

test("a queued completion is still a mark for a new start's changed answer", () => {
  let state = forgotten(remembered());
  state = saved(answer(state, stored(list(11, ["T"]))));
  state = pageEnded(state);
  state = heartbeat(
    state,
    state,
    knownMail({ log_id: "l1", list_seq: 11n, replaces_wanted: true })
  );
  state = answer(state, changed(list(3, [], "l2")));
  expect(isHostAsked(state)).toBe(true);
  expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual([]);
});

for (const wasSaved of [false, true]) {
  test(`this answer's removal reason excludes restoration even when previously saved: ${wasSaved}`, () => {
    let state = newFollows({ changes: [marked], isNew: false, listWasAsked: true });
    if (wasSaved)
      state = saved(
        heartbeat(
          state,
          state,
          knownMail({
            log_id: "l1",
            list_seq: null,
            taken_off: new Map([["private_project", ["T"]]]),
          })
        )
      );
    state = answer(
      state,
      changed({ ...list(12), taken_off: new Map([["private_project", ["T"]]]) })
    );
    state = wholeListAfterMark(state, [marked]);
    expect(state.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
    expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual(
      wasSaved ? [] : [{ topic: "T", reason: "private_project" }]
    );
    expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
    state = saved(answer(saved(state), stored(list(13))));
    expect(nextList(state, 0)?.add ?? []).toEqual(wasSaved ? ["T"] : []);
  });
}

test("the first definite answer retires every try but settles only its own wishes", () => {
  const first = send(signed([follow("a", "T")]));
  const second = send(retryList(change(first.state, [follow("b", "T")])));
  let state = takeAnswer(second.state, first.call, stored(list(11, ["T"])), 0, () => 0);
  expect(state.answeredCall).toBe(second.call.call);
  expect(state.open).toBeUndefined();
  expect(besidesId(takeAnswer(state, second.call, changed(list(99)), 0, () => 0))).toEqual(
    besidesId(state)
  );
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ add: ["T"], changes: [{ id: "b" }] });
});

test("a rights-only stored call ends no start requested while it was out", () => {
  const first = send(signIn(signed([marked]), "rights"));
  expect(first.call).toMatchObject({ start: false, add: [] });
  let state = signIn(first.state, "start");
  state = saved(takeAnswer(state, first.call, stored(list(11)), 0, () => 0));
  expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
  state = saved(answer(state, stored(list(12))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T"] });
});

test("a stored start pays only the generation its call carried", () => {
  const first = send(signIn(signed([marked]), "start"));
  const state = signIn(first.state, "start");
  const next = saved(takeAnswer(state, first.call, stored(list(11)), 0, () => 0));
  expect(nextList(next, 0)).toMatchObject({ start: true, add: [] });
});

test("a recovery is open before its mark save succeeds", () => {
  const state = answer(remembered(), { status: "no_list", last_write: null });
  expect(isRecoveryOpen(state)).toBe(true);
  expect(state.listWasAsked).toBe(false);
  expect(isRecoveryOpen(saved(state))).toBe(true);
});

test("an older completion save cannot close the newer recovery", () => {
  let state = forgotten(remembered());
  state = saved(answer(state, stored(list(11, ["T"]))));
  state = pageEnded(state);
  const completion = state.news[0];
  if (completion === undefined) throw new Error("no completion save");
  const first = send(change(state, [follow("v", "V")]));
  state = takeAnswer(
    first.state,
    first.call,
    { status: "no_list", last_write: null },
    0,
    () => 0,
    completion.id
  );
  state = saveNews(state, completion.id);
  expect(isRecoveryOpen(state)).toBe(true);
  expect(state.listWasAsked).toBe(false);
  expect(nextList(state, 0)).toBeUndefined();
  state = saved(state);
  expect(isRecoveryOpen(state)).toBe(true);
  expect(state.listWasAsked).toBe(true);
  expect(nextList(state, 0)).toMatchObject({ whole: true, start: true, add: ["T"] });
});

for (const request of ["wish", "query"] as const) {
  test(`changed under another log signs in before the ${request} without a heartbeat`, () => {
    let state = signed(request === "wish" ? [unfollow("end-t", "T")] : []);
    if (request === "query")
      state = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: 12n }));
    state = answer(state, changed(list(8, ["T"], "l2")));
    expect(state.firstList).toEqual({ log_id: "l1", list_seq: 10n, write: writeOf(10) });
    expect(nextList(state, 0)).toMatchObject({
      start: true,
      base: { log_id: "l2", list_seq: 8n },
      add: [],
      remove: [],
    });
    state = saved(answer(state, stored(list(9, ["T"], "l2"))));
    expect(state.firstList).toEqual({ log_id: "l2", list_seq: 9n, write: writeOf(9, "l2") });
    if (request === "wish")
      expect(nextList(state, 0)).toMatchObject({ start: false, remove: ["T"] });
    else expect(nextList(state, 0)).toBeUndefined();
  });
}

test("LO2: another log with the very number of the own list is another list, so the sign-in names no base", () => {
  const state = signed();
  const next = heartbeat(state, state, knownMail({ log_id: "l2", list_seq: 10n }));
  expect(nextList(next, 0)?.base).toBeNull();
  expect(nextList(next, 0)).toMatchObject({ start: true, whole: false, add: [] });
});

test("stored under another log sets the first list without another sign-in", () => {
  const state = saved(answer(change(signed(), [marked]), stored(list(9, ["T"], "l2"))));
  expect(state.firstList).toEqual({ log_id: "l2", list_seq: 9n, write: writeOf(9, "l2") });
  expect(nextList(state, 0)).toBeUndefined();
});

test("a second no_list keeps the host payload without another question or marker", () => {
  let state = forgotten(newFollows({ changes: [], isNew: false }));
  state = wholeListAfterMark(state, [marked]);
  state = answer(state, { status: "no_list", last_write: null });
  expect(isHostAsked(state)).toBe(false);
  expect(state.news).toEqual([]);
  expect(nextList(state, 0)).toMatchObject({
    start: true,
    whole: true,
    base: null,
    add: ["T"],
    changes: [{ id: "t" }],
  });
});

test("replaces_wanted during a callback-only question signs in before its pending wishes", () => {
  let state = lower();
  state = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: 9n, replaces_wanted: true }));
  expect(isHostAsked(state)).toBe(true);
  state = saved(wholeListAfterMark(state, [marked]));
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [] });
  state = saved(answer(state, stored(list(11))));
  expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T"] });
});

test("a settled unsaved follow does not hide an external removal", () => {
  let state = saved(answer(remembered(hostList(["U"])), stored(list(10, ["U"]))));
  state = change(state, [unfollow("end-u", "U"), follow("follow-u", "U")]);
  state = answer(state, stored(list(11, ["U"])));
  state = signIn(state, "start");
  state = answer(state, changed(list(12)));
  expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual([
    { topic: "U", reason: "changed_elsewhere" },
  ]);
});

const again = (state: Follows, seq: number): Follows =>
  heartbeat(state, state, knownMail({ log_id: "l1", list_seq: BigInt(seq) }));
const signedIn = (listSeq = 20n): Follows =>
  saved(answer(remembered(hostList([], listSeq)), stored(list(Number(listSeq) + 1))));

describe("rules 7 and 13: the host is asked for its list only once it has saved the answers to earlier lists", () => {
  test("after a lower list, so a topic that was just stored is added back and told once", () => {
    let state = answer(change(signedIn(), [follow("x1", "X")]), stored(list(22, ["X"])));
    state = answer(again(state, 9), changed(list(9)));
    expect(isHostAsked(state)).toBe(false);
    expect(nextList(state, 0)).toBeUndefined();
    state = saved(state);
    expect(isHostAsked(state)).toBe(true);
    state = wholeList(state, [{ ...follow("x2", "X"), wasFollowed: true }]);
    expect(state.news.map(({ news }) => [news.takenOff, news.takenOn])).toEqual([
      [[], [{ topic: "X", reason: "changed_elsewhere" }]],
    ]);
    expect(nextList(saved(state), 0)).toMatchObject({ add: ["X"], changes: [{ id: "x2" }] });
  });

  test("after no_list too, though the mark stands already", () => {
    let state = newFollows({ changes: [follow("x1", "X")], isNew: false, listWasAsked: true });
    state = saved(answer(state, stored(list(21))));
    state = answer(state, stored(list(22, ["X"])));
    state = answer(signIn(state, "log"), { status: "no_list", last_write: null });
    expect(state.news.map(({ news }) => news.answered)).toEqual([["x1"]]);
    expect(isHostAsked(state)).toBe(false);
    expect(isHostAsked(saved(state))).toBe(true);
  });

  test("and a changed is such an answer, whose topics the host's own list lacks until then", () => {
    let state = answer(again(signedIn(), 22), changed(list(22, ["X"])));
    expect(state.news.map(({ news }) => news.takenOn)).toEqual([
      [{ topic: "X", reason: "changed_elsewhere" }],
    ]);
    state = answer(again(state, 9), changed(list(9)));
    expect(isHostAsked(state)).toBe(false);
    expect(isHostAsked(saved(state))).toBe(true);
  });

  test("and a refusal is such an answer, but a notice of a heartbeat is none", () => {
    let state = answer(change(signedIn(), [follow("x1", "X")]), "list_too_large");
    expect(state.news.map(({ news }) => news.refused)).toEqual([
      [{ topic: "X", reason: "list_too_large" }],
    ]);
    state = answer(again(state, 9), changed(list(9)));
    expect(isHostAsked(state)).toBe(false);
    state = saved(state);
    const taken_off = new Map([["private_project", ["T"]]]);
    const word = knownMail({ log_id: "l1", list_seq: 9n, taken_off });
    state = heartbeat(state, state, word);
    expect(state.news).toHaveLength(1);
    expect(isHostAsked(state)).toBe(true);
  });
});

describe("rule 7: the mark stands until the list that waits for the host is saved", () => {
  const start = (): Follows => {
    let state = remembered(hostList(["T"]), { listWasAsked: true });
    state = saved(answer(state, stored(list(11, ["T"]))));
    return state;
  };
  const moved = (state: Follows): Follows =>
    heartbeat(state, state, knownMail({ log_id: "l2", list_seq: 5n }));
  const asks = (state: Follows, saving?: number): Follows => {
    const sent = send(state);
    return takeAnswer(sent.state, sent.call, changed(list(5, [], "l2")), 0, () => 0, saving);
  };
  const ends = ({ news }: Follows) => news.map((entry) => entry.news.listAskIsOver === true);

  test("another save ends the wait of the question and not the question", () => {
    let state = remembered(hostList(["T"]), { listWasAsked: true });
    state = asks(moved(answer(state, stored(list(11, ["T"])))));
    expect(isHostAsked(state)).toBe(false);
    state = saved(state);
    expect(isHostAsked(state)).toBe(true);
    expect(nextList(state, 0)).toBeUndefined();
  });

  test("an end of the mark that no write has begun waits behind that save", () => {
    let state = asks(moved(pageEnded(start())));
    expect(state.news).toEqual([]);
    expect(endAsk(state).news).toEqual([]);
    expect(isHostAsked(state)).toBe(true);
    state = endAsk(wholeList(state, [marked]));
    expect(ends(state)).toEqual([false, true]);
    expect(saved(state).listWasAsked).toBe(false);
  });

  test("a page that is past the gaps while the host is asked ends it behind that save too", () => {
    let state = pageEnded(asks(moved(start())));
    expect(state.news).toEqual([]);
    state = endAsk(wholeList(state, [marked]));
    expect(ends(state)).toEqual([false, true]);
  });

  test("an end that is being written decides: once it is saved the start counts as one without a mark", () => {
    const ending = pageEnded(start());
    const [end] = ending.news;
    if (end === undefined) throw new Error("no end of the mark");
    const state = asks(moved(ending), end.id);
    expect(ends(state)).toEqual([true]);
    expect(isHostAsked(state)).toBe(false);
    expect(nextList(state, 0)).toBeUndefined();
    const over = saveNews(state, end.id);
    expect(isHostAsked(over)).toBe(false);
    expect(over.news.map(({ news }) => [news.takenOff, news.takenOn])).toEqual([
      [[{ topic: "T", reason: "changed_elsewhere" }], []],
    ]);
    expect(nextList(over, 0)).toMatchObject({ start: true, base: { log_id: "l2" }, add: [] });
    const failed = askEndFailed(state);
    expect(failed.news).toEqual([]);
    expect(isHostAsked(failed)).toBe(true);
    expect(ends(endAsk(wholeList(failed, [marked])))).toEqual([false, true]);
  });
});

test("rule 7: list_too_large is no answer to take in for a call of one end alone, nor for the whole list", () => {
  const end = send(change(signedIn(), [unfollow("a", "A")]));
  expect(takeAnswer(end.state, end.call, "list_too_large", 0, () => 0)).toBe(end.state);
  const whole = send(forgotten(remembered(hostList(["T"]))));
  expect(takeAnswer(whole.state, whole.call, "list_too_large", 0, () => 0)).toBe(whole.state);
});

test("rule 10: a host that does not know its list hears once that its topics are gone", () => {
  let state = answer(signIn(remembered(), "log"), { status: "no_list", last_write: null });
  state = saved(wholeListAfterMark(state, "not-known"));
  state = answer(state, stored(list(12)));
  expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual([]);
});

test("FO5: no heartbeat sends a list past the question that a lower list opened, nor past the save of what it adds back", () => {
  let state = lower();
  const wanted = knownMail({ log_id: "l1", list_seq: 9n, replaces_wanted: true });
  state = heartbeat(state, state, wanted);
  expect(isHostAsked(state)).toBe(true);
  expect(nextList(state, 0)).toBeUndefined();
  state = wholeListAfterMark(state, [marked]);
  expect(nextList(heartbeat(state, state, wanted), 0)).toBeUndefined();
  expect(nextList(saved(state), 0)).toMatchObject({ start: true, whole: false, add: [] });
});

test("rule 9: a page past the gaps still ends the recovery after the saves that it had to wait for", () => {
  let state = answer(forgotten(remembered()), changed(list(20, [], "l2")));
  state = pastGaps(state);
  expect(marks(endAsk(state))).not.toContain("end");
  state = saved(wholeListAfterMark(state, [follow("t", "T")]));
  expect(marks(endAsk(state))).toEqual(["end"]);
});
