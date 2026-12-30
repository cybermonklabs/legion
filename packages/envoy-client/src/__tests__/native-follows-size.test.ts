import { expect, test } from "bun:test";
import {
  answer,
  follow,
  knownMail,
  list,
  nextList,
  saved,
  signed,
  stored,
  unfollow,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat } from "../native/follows";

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

test("rule 7: one end that is too long alone stays, and the call goes out again as it is", () => {
  const state = signed(ends.slice(0, 1));
  const again = answer(state, "list_too_large");
  expect(again.news).toEqual([]);
  expect(nextList(again, 0)).toMatchObject({ remove: ["A"] });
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
