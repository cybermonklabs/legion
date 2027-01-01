import { expect, test } from "bun:test";
import {
  answer,
  changed,
  follow,
  forgotten,
  hostList,
  knownMail,
  list,
  newFollows,
  nextList,
  remembered,
  saved,
  send,
  stored,
  takeAnswer,
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat, isHostAsked } from "../native/follows";

const elsewhere = (topic: string) => ({ topic, reason: "changed_elsewhere" as const });

test("rule 10: a topic that another program ends is told as gone, though an end and a follow of the agent wait for the save of their answer", () => {
  let state = change(saved(answer(remembered(), stored(list(11, ["T"])))), [
    unfollow("end-u", "U"),
    follow("u", "U"),
    unfollow("end-t", "T"),
  ]);
  state = answer(state, stored(list(12, ["U"])));
  expect(state.news.at(-1)?.news.answered).toEqual(["end-u", "u", "end-t"]);
  state = answer(change(state, [follow("x", "X")]), changed(list(13, [])));
  expect(state.news.at(-1)?.news.takenOff).toEqual([elsewhere("U")]);
  state = answer(state, changed(list(14, ["U"])));
  expect(state.news.at(-1)?.news.takenOn).toEqual([elsewhere("U")]);
});

test("rule 10: a topic that another program follows is told, though the agent's own end of it waits for the save of its answer", () => {
  let state = change(saved(answer(remembered(), stored(list(11, ["T"])))), [unfollow("end", "T")]);
  state = answer(state, stored(list(12)));
  expect(state.news.at(-1)?.news.answered).toEqual(["end"]);
  state = answer(change(state, [follow("x", "X")]), changed(list(13, ["T"])));
  expect(state.news.at(-1)?.news.takenOn).toEqual([elsewhere("T")]);
});

test.each([
  { what: "the host's", state: () => forgotten(newFollows({ changes: [], isNew: false })) },
  { what: "the remembered one", state: () => forgotten(remembered(hostList(["T"]))) },
])(
  "rule 7: no_list to the whole list itself, $what, sends the same list again and asks nobody anew",
  ({ state }) => {
    const lost = saved(wholeListAfterMark(state(), [follow("t", "T")]));
    const first = send(lost).call;
    const again = answer(lost, { status: "no_list", last_write: null });
    expect(again.news).toEqual([]);
    expect(isHostAsked(again)).toBe(false);
    expect(nextList(again, 0)).toEqual({ ...first, call: first.call + 1 });
  }
);

test("rule 7: replaces_wanted while the host is asked after a lower list owes a start once it has answered", () => {
  let state = saved(answer(remembered(), stored(list(11, ["T"]))));
  state = answer(change(state, [follow("x", "X")]), changed(list(9)));
  expect(isHostAsked(state)).toBe(true);
  const word = knownMail({ log_id: "l1", list_seq: 9n, replaces_wanted: true });
  state = heartbeat(state, state, word);
  expect(isHostAsked(state)).toBe(true);
  state = saved(wholeListAfterMark(state, "not-known"));
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, base: { list_seq: 9n } });
});

test.each([
  { what: "that list", named: 12n, isAskedAgain: false },
  { what: "one between the base and that list", named: 11n, isAskedAgain: false },
  { what: "a newer one", named: 13n, isAskedAgain: true },
  { what: "one below the base, so a loss", named: 9n, isAskedAgain: true },
])(
  "rule 13: a heartbeat that overtakes the answer to a list and names $what asks again: $isAskedAgain",
  ({ named, isAskedAgain }) => {
    const sent = send(remembered());
    const word = knownMail({ log_id: "l1", list_seq: named });
    const beaten = heartbeat(sent.state, sent.state, word);
    const state = saved(takeAnswer(beaten, sent.call, stored(list(12, ["T"])), 0, () => 0));
    expect(nextList(state, 0) !== undefined).toBe(isAskedAgain);
  }
);

test("rule 10: the answer to the agent's own follow says its refusal, by the whole list that named it, or by a call of its own where the follow came later", () => {
  const refused = [{ topic: "T", reason: "private_project" }];
  const isRefused = (seq: number) =>
    ({ status: "stored", list: list(seq), added: [], refused }) as const;
  for (const isLater of [false, true]) {
    const follows = [follow("t", "T")];
    const lost = forgotten(change(remembered(hostList(["T"])), isLater ? [] : follows));
    const sent = send(lost);
    let state = isLater ? change(sent.state, follows) : sent.state;
    state = takeAnswer(state, sent.call, isRefused(11), 0, () => 0);
    expect(nextList(state, 0)?.add).toEqual(isLater ? ["T"] : undefined);
    if (isLater) state = answer(state, isRefused(12));
    expect(
      state.news.filter(({ news }) => news.answered.includes("t")).map(({ news }) => news.refused)
    ).toEqual([refused]);
  }
});

test("rule 10: a whole list that is refused a topic again says so where a newer list had it, though the first refusal waits for its save", () => {
  const refused = [{ topic: "T", reason: "private_project" }];
  const isRefused = (state: Follows, seq: number): Follows =>
    answer(state, { status: "stored", list: list(seq), added: [], refused });
  let state = isRefused(forgotten(remembered(hostList(["T"]))), 11);
  state = answer(change(state, [follow("x", "X")]), changed(list(12, ["T"])));
  state = isRefused(answer(state, { status: "no_list", last_write: null }), 13);
  expect(state.news.map(({ news }) => [news.refused, news.takenOn])).toEqual([
    [refused, []],
    [[], [elsewhere("T")]],
    [refused, []],
  ]);
});
