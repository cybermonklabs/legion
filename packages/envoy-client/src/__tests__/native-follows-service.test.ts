import { describe, expect, test } from "bun:test";
import {
  answer,
  follow,
  knownMail,
  list,
  newFollows,
  nextList,
  saved,
  signed,
  stored,
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import { change, endSent, heartbeat, signIn } from "../native/follows";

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
