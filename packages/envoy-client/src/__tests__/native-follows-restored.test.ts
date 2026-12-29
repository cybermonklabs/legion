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
  stored,
  wholeList,
} from "../../test/native/follows-bench";
import {
  change,
  type Follows,
  heartbeat,
  newFollows,
  nextList,
  retryList,
  saveNews,
} from "../native/follows";
import { takeAnswer } from "../native/list-answer";
import type { TopicChange } from "../native/session-news";

const marked: TopicChange = { ...follow("t", "T"), wasFollowed: true };
const other = changed(list(12, ["U"]));
const restart = (listWasAsked = true): Follows =>
  newFollows({ changes: [marked], isNew: false, listWasAsked });
const whole = (): Follows =>
  wholeList(forgotten(newFollows({ changes: [], isNew: false })), [marked]);
const elsewhere = (topic: string) => ({ topic, reason: "changed_elsewhere" }) as const;
const told = ({ news }: Follows) => news.flatMap((entry) => entry.news.takenOn);

test("rules 7 and 10: a stop before the save repeats the notice of a restored topic, and the sign-in waits for it", () => {
  for (const start of [whole(), restart()]) {
    const state = answer(start, other);
    expect(told(state)).toEqual([elsewhere("T")]);
    expect(nextList(state, 0)).toBeUndefined();
    expect(nextList(saved(state), 0)).toMatchObject({ start: true, whole: false, add: [] });
  }
});

test("rule 10: a start that recovers nothing tells of no restored topic, and its sign-in does not wait", () => {
  const state = answer(restart(false), other);
  expect(told(state)).toEqual([]);
  expect(nextList(state, 0)).toMatchObject({ start: true });
});

test("rule 7: only the save that tells of the restored topic holds the sign-in back, and no later list's save", () => {
  let state = saved(answer(whole(), other));
  state = answer(state, changed(list(13, ["U", "V"])));
  expect(state.news).toHaveLength(1);
  expect(told(state)).toEqual([elsewhere("V")]);
  expect(nextList(state, 0)).toMatchObject({ start: true, base: { list_seq: 13n } });
});

test("rule 10: the answer to a repeat tells a restored topic once while its save is open, and a stop still tells it", () => {
  const first = send(whole());
  const again = send(retryList(first.state));
  let state = takeAnswer(again.state, first.call, other, 0, () => 0);
  state = takeAnswer(state, again.call, other, 0, () => 0);
  expect(told(state)).toEqual([elsewhere("T")]);
  expect(state.changes.get("T")).toMatchObject({ wasFollowed: true });
  expect(told(answer(restart(), other))).toEqual([elsewhere("T")]);
});

test("rule 10: the save takes the mark off every follow of the topic, and off no other topic", () => {
  let state = answer(whole(), other);
  state = change(state, [
    { ...marked, id: "t2" },
    { ...follow("w", "W"), wasFollowed: true },
  ]);
  const [entry] = state.news;
  state = saveNews(state, entry?.id ?? 0);
  expect([...state.changes.values()]).toEqual([
    { ...follow("t2", "T"), before: [{ id: "t", kind: "follow" }] },
    { ...follow("w", "W"), wasFollowed: true, before: [] },
  ]);
});

const lower = (): Follows => {
  const state = saved(answer(remembered(hostList()), stored(list(10, ["T"]))));
  return answer(
    heartbeat(state, state.listAnswers, knownMail({ log_id: "l1", list_seq: 9n })),
    changed(list(9, ["T"]))
  );
};

test("rules 2 and 13: a lower list of the service leaves the first list as it was, where no sign-in is owed", () => {
  const first = { log_id: "l1", list_seq: 10n };
  for (const words of ["not-known", [follow("t", "T")]] as const) {
    let state = saved(wholeList(lower(), words));
    expect(state.base).toMatchObject({ list_seq: 9n });
    expect(state.firstList).toEqual(first);
    state = saved(answer(change(state, [follow("v", "V")]), stored(list(11, ["T", "V"]))));
    expect(state.firstList).toEqual(first);
  }
});

test("rule 13: where a sign-in is owed, the first list is the one that it stores", () => {
  let state = answer(remembered(hostList(["T"], 9_000_000n)), changed(list(9, ["T"])));
  state = saved(wholeList(state, "not-known"));
  expect(state.firstList).toBeUndefined();
  expect(answer(state, stored(list(10, ["T"]))).firstList).toEqual({ log_id: "l1", list_seq: 10n });
});
