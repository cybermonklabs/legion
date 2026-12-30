import { expect, test } from "bun:test";
import {
  answer,
  asStored,
  follow,
  forgotten,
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
import { change, type Follows, heartbeat, signIn } from "../native/follows";

const ends = ["a", "b", "c", "d"].map((name) => unfollow(name, name.toUpperCase()));

test("rule 7: ends that are too long together go out in several calls, and each of them once", () => {
  let state = change(signed(ends), [follow("f", "F")]);
  state = answer(state, "list_too_large");
  expect(nextList(state, 0)).toMatchObject({ add: [], remove: ["A", "B", "C", "D"] });
  state = answer(state, "list_too_large");
  expect(nextList(state, 0)).toMatchObject({ add: [], remove: ["A", "B"] });
  state = answer(state, "list_too_large");
  const calls: string[][] = [];
  for (let seq = 11; nextList(state, 0) !== undefined; seq += 1) {
    const { add = [], remove = [] } = nextList(state, 0) ?? {};
    calls.push([...remove, ...add]);
    state = saved(answer(state, stored(list(seq, seq > 13 ? ["F"] : []))));
  }
  expect(calls).toEqual([["A"], ["B"], ["C", "D"], ["F"]]);
  expect(state.changes.size).toBe(0);
});

const withNotice = (...words: Parameters<typeof signed>[0] & {}): Follows => {
  const state = signed();
  const taken_off = new Map([["private_project", ["T"]]]);
  const told = heartbeat(state, state, knownMail({ log_id: "l1", list_seq: 10n, taken_off }));
  return change(saved(told), words);
};

test("rule 7: a change that is too long only beside a saved notice is not dropped, and the notice goes first", () => {
  for (const word of [follow("a", "A"), unfollow("a", "A")]) {
    let state = withNotice(word);
    expect(nextList(state, 0)).toMatchObject({ changes: [{ id: "a" }], saved: ["T"] });
    state = answer(state, "list_too_large");
    expect(state.news).toEqual([]);
    expect(nextList(state, 0)).toMatchObject({ changes: [], saved: ["T"] });
    state = saved(answer(state, stored(list(11))));
    expect(nextList(state, 0)).toMatchObject({ changes: [{ id: "a" }], saved: [] });
  }
});

test("rule 7: beside a saved notice the ends of a list that is too long go out in one call after it", () => {
  let state = answer(withNotice(...ends), "list_too_large");
  expect(nextList(state, 0)).toMatchObject({ changes: [], saved: ["T"] });
  state = saved(answer(state, stored(list(11))));
  expect(nextList(state, 0)).toMatchObject({ remove: ["A", "B", "C", "D"], saved: [] });
});

test("rule 7: a part that waits for its time in later holds up no other part", () => {
  let state = answer(signed([follow("a", "A"), follow("b", "B")]), "list_too_large");
  const later = { topics: ["A"], retry_after_ms: 30_000 };
  state = saved(answer(state, { ...asStored(11, []), later }));
  expect(nextList(state, 0)?.add).toEqual(["B"]);
});

test("a list without a change, or a whole one, that is said to be too long changes nothing", () => {
  const none = answer(newFollows({ changes: [], isNew: false }), { status: "no_list" });
  for (const state of [
    signIn(signed(), "start"),
    change(forgotten(remembered()), [follow("a")]),
    wholeListAfterMark(none, [follow("a")]),
  ]) {
    const sent = send(state);
    expect(takeAnswer(sent.state, sent.call, "list_too_large", 0, () => 0)).toBe(sent.state);
  }
});
