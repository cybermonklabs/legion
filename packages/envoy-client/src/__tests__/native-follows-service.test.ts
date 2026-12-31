import { describe, expect, test } from "bun:test";
import {
  answer,
  asStored,
  changed,
  follow,
  hostList,
  knownMail,
  type ListAnswer,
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
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import { change, endSent, type Follows, heartbeat, reconnect, signIn } from "../native/follows";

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
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list", last_write: null }),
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
        taken_off: new Map([["future_reason", ["A"]]]),
      })
    );
    expect(nextList(state, 0)).toBeUndefined();
    expect(state.news).toEqual([]);
  });
  test("a session that has ended elsewhere leaves the list as it was", () => {
    const sent = send(signed([follow("a")]));
    expect(takeAnswer(sent.state, sent.call, { status: "ended" }, 0, () => 0)).toBe(sent.state);
  });
});

for (const isSaved of [false, true])
  test(`one refusal is told once, also ${isSaved ? "after its save" : "while it waits"}, and each other reason or topic beside it`, () => {
    const word = (refused: { topic: string; reason: string; instead?: string }[]) => ({
      ...asStored(11, []),
      refused,
    });
    const told: unknown[] = [];
    const first = { topic: "A", reason: "list_full" };
    const hears = (state: Follows): Follows => {
      if (!isSaved) told.length = 0;
      told.push(...state.news.flatMap(({ news }) => news.refused));
      return isSaved ? saved(state) : state;
    };
    let state = answer(signed([follow("a", "A")]), word([first]));
    for (const other of [
      first,
      { topic: "A", reason: "forbidden" },
      { topic: "B", reason: "list_full" },
      { topic: "A", reason: "list_full", instead: "C" },
    ])
      state = answer(signIn(hears(state), "start"), word([other]));
    hears(state);
    expect(told).toEqual([
      first,
      { topic: "A", reason: "forbidden" },
      { topic: "B", reason: "list_full" },
      { topic: "A", reason: "list_full", instead: "C" },
    ]);
  });

test("a change that the host hands on twice is one change", () => {
  const state = answer(
    change(signed([follow("a", "A")]), [follow("a", "A")]),
    stored(list(11, ["A"]))
  );
  expect(state.news.map(({ news }) => news.answered)).toEqual([["a"]]);
});

test("a saved removal is not named in saved while the word that a move brought its topic back waits", () => {
  const off = knownMail({
    log_id: "l1",
    list_seq: 10n,
    taken_off: new Map([["future_reason", ["A"]]]),
  });
  let state = signed();
  state = saved(heartbeat(state, state, off));
  state = answer(signIn(state, "start"), { ...asStored(11, ["A"]), added: ["A"] });
  expect(nextList(change(state, [follow("b", "B")]), 0)?.saved).toEqual([]);
});

describe("the first list after a move names what the old path followed", () => {
  type Stored = Extract<ListAnswer, { readonly status: "stored" }>;
  const moved = (word: Partial<Stored>): ListAnswer => ({
    ...asStored(11, ["T"]),
    added: ["T"],
    path_change_saved: "p",
    ...word,
  });
  test("a topic that is refused now is told once, also where the answer comes again before the save", () => {
    const refused = [{ topic: "OLD", reason: "forbidden" }];
    let state = answer(remembered(hostList([])), moved({ refused }));
    expect(state.news.map(({ news }) => news.refused)).toEqual([refused]);
    const late = send(signIn(reconnect(state), "start"));
    expect(late.call).not.toHaveProperty("path_change_saved");
    const again = moved({ refused, list: list(12, ["T"]) });
    expect(
      takeAnswer(late.state, late.call, again, 0, () => 0).news.flatMap(({ news }) => news.refused)
    ).toEqual(refused);
    state = takeAnswer(saved(late.state), late.call, again, 0, () => 0);
    expect(state.news.flatMap(({ news }) => news.refused)).toEqual([]);
    expect(nextList(saved(state), 0)).toBeUndefined();
  });
  const refused = [{ topic: "OLD", reason: "not_taken_over" }];
  const later = { topics: ["OLD"], retry_after_ms: 30_000 };
  const signsIn = (state: Follows, word: ListAnswer): Follows =>
    saved(answer(signIn(state, "start"), word));
  test.each<readonly [string, (state: Follows) => Follows]>([
    ["a stored list had it", (state) => signsIn(state, stored(list(12, ["T", "OLD"])))],
    ["a changed list had it", (state) => signsIn(state, changed(list(12, ["T", "OLD"])))],
    ["the service had added it", (state) => signsIn(state, moved({ added: ["OLD"] }))],
    ["it had to wait", (state) => signsIn(state, moved({ later }))],
    ["the host has ended it", (state) => change(state, [unfollow("o", "OLD")])],
  ])("the same refusal of a topic is told again once %s", (_name, happens) => {
    const told = saved(answer(remembered(hostList([])), moved({ refused })));
    const state = answer(signIn(happens(told), "start"), moved({ refused, list: list(13, ["T"]) }));
    expect(state.news.flatMap(({ news }) => news.refused)).toEqual(refused);
  });
  test("the refusal of an own follow is told, also where the topic was refused with the same words before", () => {
    let state = change(remembered(hostList([])), [follow("o", "OLD")]);
    state = saved(answer(state, moved({ refused })));
    state = answer(state, { ...asStored(12, ["T"]), refused });
    expect(state.news.map(({ news }) => [news.answered, news.refused])).toEqual([[["o"], refused]]);
  });
  test("a topic that the service adds is not named in saved, though its removal was saved before", () => {
    const off = knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["private_project", ["T"]]]),
    });
    for (const isSavedFirst of [true, false]) {
      const standing = saved(answer(remembered(), stored(list(10, ["T"]))));
      const sent = send(signIn(standing, "start"));
      const told = heartbeat(sent.state, sent.state, off);
      let state = isSavedFirst ? saved(told) : told;
      state = takeAnswer(state, sent.call, moved({}), 0, () => 0);
      expect(state.news.flatMap(({ news }) => news.takenOn)).toEqual([
        { topic: "T", reason: "move" },
      ]);
      state = saved(state);
      expect(nextList(state, 0)).toBeUndefined();
      expect(state.savedList?.topics).toEqual(["T"]);
    }
  });
  test("a topic that the session follows already is not told as moved", () => {
    for (const stay of [{}, { came_by: 7n }]) {
      const word = moved({ added: ["OLD", "T"], list: { ...list(11, ["OLD", "T"]), ...stay } });
      const state = answer(remembered(hostList(["OLD"])), word);
      expect(state.news.flatMap(({ news }) => news.takenOn)).toEqual([
        { topic: "T", reason: "move" },
      ]);
      expect(nextList(saved(state), 0)).toBeUndefined();
    }
  });
  test("a topic that cannot be judged now is saved as a follow without an answer, and goes out after its time", () => {
    const later = { topics: ["OLD"], retry_after_ms: 30_000 };
    let state = answer(remembered(hostList([])), moved({ later }));
    const made = state.news.flatMap(({ news }) => news.changes ?? []);
    expect(made).toMatchObject([{ topic: "OLD", kind: "follow" }]);
    expect(state.news.flatMap(({ news }) => news.takenOff)).toEqual([]);
    state = saved(state);
    expect(nextList(state, 29_999)?.add ?? []).toEqual([]);
    expect(nextList(state, 30_000)?.add).toEqual(["OLD"]);
    const next = answer(restarted(state, made), stored(list(12, ["T"])));
    expect(nextList(saved(next), 0)?.add).toEqual(["OLD"]);
  });
});
