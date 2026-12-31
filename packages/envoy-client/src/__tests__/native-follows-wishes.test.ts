import { describe, expect, test } from "bun:test";
import {
  answer,
  follow,
  list,
  newFollows,
  nextList,
  saved,
  send,
  signed,
  stored,
  takeAnswer,
  unfollow,
  wholeListAfterMark,
  writeOf,
} from "../../test/native/follows-bench";
import { change } from "../native/follows";
import { saveNews } from "../native/list-save";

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
      answer(newFollows({ changes: [], isNew: false }), { status: "no_list", last_write: null }),
      [follow("a", "A"), follow("b", "B")]
    );
    state = answer(state, {
      status: "stored",
      list: list(11, ["B"]),
      refused: [],
      added: [],
      later: { topics: ["A"], retry_after_ms: 30000 },
    });
    expect(state.firstList).toEqual({ log_id: "l1", list_seq: 11n, write: writeOf(11) });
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
