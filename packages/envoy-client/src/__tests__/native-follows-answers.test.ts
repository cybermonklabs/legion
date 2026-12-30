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
  unfollow,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import {
  change,
  type Follows,
  heartbeat,
  isHostAsked,
  newFollows,
  nextList,
} from "../native/follows";
import { takeAnswer } from "../native/list-answer";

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

test.each([
  { what: "the host's", state: () => forgotten(newFollows({ changes: [], isNew: false })) },
  { what: "the remembered one", state: () => forgotten(remembered(hostList(["T"]))) },
])(
  "rule 7: no_list to the whole list itself, $what, sends the same list again and asks nobody anew",
  ({ state }) => {
    const lost = saved(wholeListAfterMark(state(), [follow("t", "T")]));
    const first = send(lost).call;
    const again = answer(lost, { status: "no_list" });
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
  state = heartbeat(state, state.listAnswers, word);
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
    const beaten = heartbeat(sent.state, sent.state.listAnswers, word);
    const state = saved(takeAnswer(beaten, sent.call, stored(list(12, ["T"])), 0, () => 0));
    expect(nextList(state, 0) !== undefined).toBe(isAskedAgain);
  }
);

test("rule 10: the answer to the agent's own follow says its refusal, though the whole list was refused it too", () => {
  const refused = [{ topic: "T", reason: "private_project" }];
  const isRefused = (state: Follows, seq: number): Follows =>
    answer(state, { status: "stored", list: list(seq), added: [], refused });
  let state = forgotten(change(remembered(hostList(["T"])), [follow("t", "T")]));
  state = isRefused(isRefused(state, 11), 12);
  expect(
    state.news.filter(({ news }) => news.answered.includes("t")).map(({ news }) => news.refused)
  ).toEqual([refused]);
});

test.each([
  { what: "a follow of what was followed until now ends", wasFollowed: true as const, goes: [] },
  { what: "a new follow goes out", goes: ["T"] },
])("rule 10: with the save that first tells of a removal, $what", ({ wasFollowed, goes }) => {
  const reason = "private_project";
  const words = [
    follow("older", "T"),
    { ...follow("t", "T"), ...(wasFollowed && { wasFollowed }) },
  ];
  let state = answer(
    change(remembered(hostList(["T"])), words),
    changed({ ...list(12), taken_off: new Map([[reason, ["T"]]]) })
  );
  expect(state.news.map(({ news }) => news)).toMatchObject([
    {
      answered: wasFollowed ? ["older", "t"] : [],
      takenOff: [{ topic: "T", reason }],
      takenOn: [],
    },
  ]);
  state = saved(answer(saved(state), stored(list(13))));
  expect(nextList(state, 0)?.add ?? []).toEqual(goes);
});
