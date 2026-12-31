import { describe, expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import {
  answer,
  changed,
  follow,
  knownMail,
  list,
  nextList,
  remembered,
  saved,
  stored,
  unfollow,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat } from "../native/follows";
import { saveNews } from "../native/list-save";

const GONE = { topic: "T", reason: "changed_elsewhere" };
const inStay = (came_by: bigint, one: SessionList): SessionList => ({ ...one, came_by });
const told = ({ news }: Follows) =>
  news.map(({ news: { takenOn, takenOff } }) => [
    takenOn.map(({ topic }) => `+${topic}`).join(),
    takenOff.map(({ topic, reason }) => `-${topic} ${reason}`).join(),
  ]);

/** @internal Two saves wait: the service took T off, and T is on again. */
function backAgain(stay = 1n): Follows {
  let state = saved(answer(remembered(), stored(inStay(stay, list(11, ["T"])))));
  state = change(state, [follow("x", "X")]);
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 12n,
      taken_off: new Map([["no_right", ["T"]]]),
    })
  );
  state = answer(state, changed(inStay(stay, list(13, ["T"]))));
  expect(told(state)).toEqual([
    ["", "-T no_right"],
    ["+T", ""],
  ]);
  return state;
}

describe("rule 10: a topic that a waiting save tells as on again, and that a later list lacks", () => {
  for (const stay of [1n, 2n]) {
    test(`is told as gone, by a list of ${stay === 1n ? "the same" : "another"} stay`, () => {
      const state = answer(backAgain(), changed(inStay(stay, list(14))));
      expect(told(state).at(-1)).toEqual(["", "-T changed_elsewhere"]);
      const next = saved(state);
      expect(next.savedList?.topics).toEqual([]);
      expect(nextList(next, 0)?.saved ?? []).toEqual([]);
    });

    test(`is told as gone also where the host follows it, by a list of ${stay === 1n ? "the same" : "another"} stay`, () => {
      const wish = { ...follow("f", "T"), wasFollowed: true } as const;
      const state = answer(change(backAgain(), [wish]), changed(inStay(stay, list(14))));
      expect(state.news.at(-1)?.news.takenOff).toEqual([GONE]);
      expect([...saved(state).changes.keys()]).toEqual(["X"]);
    });
  }

  test("is told by one word alone where that list names a reason of the service", () => {
    const off = { ...list(14), taken_off: new Map([["project_closed", ["T"]]]) };
    const state = answer(backAgain(), changed(inStay(2n, off)));
    expect(told(state).at(-1)).toEqual(["", "-T project_closed"]);
  });

  test("needs no word where the host ends it", () => {
    const state = change(backAgain(), [unfollow("e", "T")]);
    const next = answer(state, changed(inStay(2n, list(14))));
    expect(told(next).slice(2)).toEqual([["", ""]]);
  });

  test("needs no word more where a list behind that save lacks it already", () => {
    const state = answer(backAgain(), changed(inStay(2n, list(14))));
    const next = answer(state, changed(inStay(3n, list(15))));
    expect(told(next).slice(3)).toEqual([["", ""]]);
  });

  test("is no longer compared with a list of another stay once that save is made", () => {
    let state = backAgain();
    for (const { id } of state.news) state = saveNews(state, id);
    const next = answer(state, changed(inStay(2n, list(14))));
    expect(told(next)).toEqual([["", ""]]);
  });
});
