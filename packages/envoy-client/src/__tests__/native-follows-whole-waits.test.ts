import { expect, test } from "bun:test";
import type { SessionListResult } from "@legion/contracts/envoy-native";
import {
  answer,
  asStored,
  changed,
  follow,
  forgotten,
  hostList,
  knownMail,
  list,
  nextList,
  remembered,
  restarted,
  saved,
  send,
  stored,
  takeAnswer,
  unfollow,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat, retryList, signIn } from "../native/follows";

const marked = { ...follow("h", "T"), wasFollowed: true } as const;
const again = (state: Follows): Follows => forgotten(signIn(state, "start"));
const putOff = (seq: number, topics: readonly string[]): SessionListResult => ({
  ...asStored(seq, topics),
  later: { topics: ["T"], retry_after_ms: 30_000 },
});
const goes = (state: Follows, now = 0) => {
  const { whole, add, changes } = nextList(state, now) ?? {};
  return { whole, add, changes: changes?.map(({ id }) => id) };
};

const waiting = (): Follows =>
  saved(answer(forgotten(remembered(hostList(["A", "T"]))), putOff(11, ["A"])));

test.each([
  { what: "before its wait is over", now: 0 },
  { what: "after its wait", now: 60_000 },
])(
  "rule 7: the next whole list names a topic that the last one had to leave waiting, $what",
  ({ now }) => {
    const state = again(waiting());
    expect(nextList(state, now)?.base).toMatchObject({ log_id: "l1", list_seq: 11n });
    expect(goes(state, now)).toEqual({ whole: true, add: ["A", "T"], changes: ["list-11/T"] });
    const next = answer(state, stored(list(12, ["A", "T"])), now);
    expect(next.news[0]?.news).toMatchObject({
      answered: ["list-11/T"],
      takenOn: [],
      takenOff: [],
    });
    expect(saved(next).changes.size).toBe(0);
  }
);

test("FO34 and rule 7: a follow that the library made is known for its own after a start too", () => {
  const state = waiting();
  const words = [...state.changes.values()].map(({ id, topic, kind }) => ({ id, topic, kind }));
  expect(goes(forgotten(restarted(state, words)))).toEqual({
    whole: true,
    add: ["A", "T"],
    changes: ["list-11/T"],
  });
});

test("rule 7: a whole list names the topic of a marked follow that waits, behind the saved ones", () => {
  const changes = [marked, follow("u", "U")];
  const state = forgotten(remembered(hostList(["A"]), { changes }));
  expect(goes(state)).toEqual({ whole: true, add: ["A", "T"], changes: ["h"] });
  const next = answer(state, stored(list(11, ["A", "T"])));
  expect(next.news[0]?.news.answered).toEqual(["h"]);
  expect(goes(saved(next))).toEqual({ whole: false, add: ["U"], changes: ["u"] });
});

test("rule 7: a topic that a whole list has named and that has to wait again goes on waiting", () => {
  const state = answer(again(waiting()), putOff(12, ["A"]), 10_000);
  expect(state.news[0]?.news).toMatchObject({ answered: [], takenOff: [] });
  expect(state.news[0]?.news.changes).toBeUndefined();
  expect(nextList(saved(state), 39_999)).toBeUndefined();
  expect(goes(saved(state), 40_000)).toEqual({ whole: false, add: ["T"], changes: ["list-11/T"] });
});

test("rule 10: the refusal of such a topic is told and ends its follow", () => {
  const refused = [{ topic: "T", reason: "no_right" }];
  const state = answer(again(waiting()), { ...asStored(12, ["A"]), refused });
  expect(state.news[0]?.news).toMatchObject({ answered: ["list-11/T"], refused });
});

test("rule 7: a changed to such a whole list leaves the follow waiting", () => {
  const state = saved(answer(again(waiting()), changed(list(12, ["A"]))));
  expect([...state.changes.keys()]).toEqual(["T"]);
  expect(goes(state)).toEqual({ whole: false, add: [], changes: [] });
});

test("rule 7: an answer to an older try of such a whole list settles nothing twice", () => {
  const first = send(again(waiting()));
  const second = send(retryList(first.state));
  const result = stored(list(12, ["A", "T"]));
  const state = saved(takeAnswer(second.state, second.call, result, 0, () => 0));
  expect(takeAnswer(state, first.call, result, 0, () => 0).news).toEqual([]);
});

test.each([
  { what: "has no mark", words: [follow("h", "T")] },
  { what: "is followed by an end", words: [marked, unfollow("e", "T")] },
  {
    what: "is a new one after an end",
    words: [marked, unfollow("e", "T"), follow("n", "T")],
  },
])("rule 7: a topic stays out of a whole list where its follow $what", ({ words }) => {
  const state = forgotten(remembered(hostList(["A"]), { changes: words }));
  expect(goes(state)).toEqual({ whole: true, add: ["A"], changes: [] });
});

test.each([
  { what: "marked", word: marked },
  { what: "made by the library", word: follow("list-9/T", "T") },
])(
  "rule 7: a topic stays out of a whole list while the save of its removal waits, its follow $what",
  ({ word }) => {
    const start = saved(answer(remembered(hostList(["A"])), stored(list(10, ["A"]))));
    const off = knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["no_right", ["T"]]]),
    });
    const told = heartbeat(change(start, [word]), start, off);
    expect(told.news.map(({ news }) => news.takenOff.length)).toEqual([1]);
    const state = answer(signIn(told, "start"), { status: "no_list", last_write: null });
    const marking = { ...state, news: state.news.filter(({ holds }) => holds !== "list") };
    expect(goes(marking)).toEqual({ whole: true, add: ["A"], changes: [] });
  }
);

test("rule 7: a topic that the saved list has and whose follow waits is named once", () => {
  const state = forgotten(remembered(hostList(["A", "T"]), { changes: [marked] }));
  expect(goes(state)).toEqual({ whole: true, add: ["A", "T"], changes: ["h"] });
});

test("rule 7: the stored of a remembered list settles the follow of a topic that the saved list has, and no end", () => {
  const changes = [unfollow("e", "A"), follow("n", "T"), follow("f", "B"), unfollow("g", "B")];
  const state = forgotten(remembered(hostList(["A", "T", "B"]), { changes }));
  const next = answer(state, stored(list(11, ["A", "T", "B"])));
  expect(next.news[0]?.news).toMatchObject({ answered: ["n", "f"], takenOn: [], takenOff: [] });
  expect(nextList(saved(next), 0)).toMatchObject({ whole: false, add: [], remove: ["A", "B"] });
});
