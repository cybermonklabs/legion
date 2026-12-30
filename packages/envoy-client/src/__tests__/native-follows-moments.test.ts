import { expect, test } from "bun:test";
import {
  answer,
  changed,
  follow,
  forgotten,
  hostList,
  knownMail,
  list,
  remembered,
  saved,
  send,
  signed,
  stored,
  unfollow,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat, nextList } from "../native/follows";
import { takeAnswer } from "../native/list-answer";

const off = (...topics: readonly string[]) => new Map([["private_project", topics]]);
const beat = (state: Follows, seq: number, taken = off(), log_id = "l1"): Follows =>
  heartbeat(state, state, knownMail({ log_id, list_seq: BigInt(seq), taken_off: taken }));
const moved = (): Follows =>
  saved(answer(signed([follow("a", "A")]), { ...asStored(11, ["A", "T"]), added: ["T"] }));
function asStored(seq: number, topics: readonly string[]) {
  return { status: "stored" as const, list: list(seq, topics), refused: [], added: [] };
}
const words = (state: Follows) =>
  state.news.map(({ news }) => [news.takenOff.map(({ topic }) => topic), news.answered]);

test("rule 10: a saved move is not acknowledged while a newer removal of the topic waits for its save", () => {
  let state = moved();
  expect(nextList(state, 0)?.saved).toEqual(["T"]);
  state = answer(state, changed({ ...list(12, ["A"]), taken_off: off("T") }));
  expect(words(state)).toEqual([[["T"], []]]);
  expect(nextList(state, 0)).toBeUndefined();
  state = change(state, [follow("b", "B")]);
  expect(nextList(state, 0)).toMatchObject({ add: ["B"], saved: [] });
  expect(nextList(saved(state), 0)?.saved).toEqual(["T"]);
});

test("rule 10: the answer to a call that acknowledged a move ends no removal that was saved since", () => {
  const sent = send(moved());
  expect(sent.call.saved).toEqual(["T"]);
  let state = saved(beat(sent.state, 11, off("T")));
  state = saved(
    takeAnswer(sent.state === state ? state : state, sent.call, stored({ ...list(12, ["A"]), taken_off: off("T") }), 0, () => 0)
  );
  const next = send(state);
  expect(next.call.saved).toEqual(["T"]);
  state = saved(takeAnswer(next.state, next.call, stored(list(13, ["A"])), 0, () => 0));
  expect(nextList(state, 0)).toBeUndefined();
});

test("rule 10: the answer to a call that acknowledged one removal ends no later one of the topic", () => {
  let state = saved(answer(signed([follow("t", "T")]), stored(list(11, ["T"]))));
  state = saved(beat(state, 11, off("T")));
  const sent = send(state);
  expect(sent.call.saved).toEqual(["T"]);
  state = saved(beat(beat(sent.state, 11), 11, off("T")));
  state = saved(takeAnswer(state, sent.call, stored({ ...list(12), taken_off: off("T") }), 0, () => 0));
  expect(nextList(state, 0)?.saved).toEqual(["T"]);
});

const LATER = { topics: ["T"], retry_after_ms: 30_000 };
const deferred = (newer: Parameters<typeof change>[1] = [], waiting = follow("f", "T")): Follows => {
  let state = saved(answer(remembered(hostList(["T"], 11n)), stored(list(12, ["T"]))));
  state = forgotten(change(state, [waiting]));
  const sent = send(state);
  expect(sent.call).toMatchObject({ whole: true, add: ["T"] });
  state = change(sent.state, newer);
  return saved(takeAnswer(state, sent.call, { ...asStored(13, []), later: LATER }, 0, () => 0));
};

test("rule 7: a follow that waited when the whole list went out waits for the time that later names", () => {
  const state = deferred();
  expect([...state.changes.values()].map(({ id }) => id)).toEqual(["f"]);
  expect(nextList(state, 29_999)).toBeUndefined();
  expect(nextList(state, 30_000)).toMatchObject({ add: ["T"], changes: [{ id: "f" }] });
});

test("rule 7: a wish that came after the whole list went out goes at once, and so does a waiting end", () => {
  expect(nextList(deferred([follow("g", "T")]), 0)).toMatchObject({ changes: [{ id: "g" }] });
  expect(nextList(deferred([], unfollow("e", "T")), 0)).toMatchObject({ remove: ["T"] });
});

test("rule 13: another log that a heartbeat names leaves the first list of this one", () => {
  let state = saved(answer(remembered(), stored(list(5_000_000))));
  state = beat(state, 3, off(), "l2");
  expect(nextList(state, 0)).toMatchObject({ start: true, base: null });
  state = saved(answer(state, stored(list(90_211))));
  expect(state.firstList?.list_seq).toBe(5_000_000n);
  state = saved(answer(beat(state, 4, off(), "l2"), stored(list(5, [], "l2"))));
  expect(state.firstList).toMatchObject({ log_id: "l2", list_seq: 5n });
});

test("rule 7: a follow that was too long alone, or whose topic the service removed, is not kept apart any more", () => {
  const words2 = [follow("a", "A"), { ...follow("t", "T"), wasFollowed: true as const }];
  let state = answer(signed(words2), "list_too_large");
  expect(state.split).toEqual(["a", "t"]);
  state = saved(answer(state, "list_too_large"));
  expect(state.split).toEqual(["t"]);
  state = saved(beat(state, 11, off("T")));
  expect(state.changes.size).toBe(0);
  expect(state.split).toEqual([]);
});
