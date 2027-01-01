import { expect, test } from "bun:test";
import {
  answer,
  asStored,
  changed,
  follow,
  forgotten,
  hostList,
  list,
  newFollows,
  nextList,
  remembered,
  SESSION,
  saved,
  signed,
  stored,
  wholeListAfterMark,
} from "../../test/native/follows-bench";
import { taskSubagentAddress } from "../task-subagent-address";

const child = taskSubagentAddress(SESSION, "child");
const names = [
  `notifications.agent.${SESSION}`,
  `notifications.agent.ACME.${SESSION}`,
  `notifications.agent.${child}`,
  `notifications.agent.ACME.${child}`,
  `notifications.dispatch.agent.ACME.${SESSION}`,
  `notifications.dispatch.agent.*.${SESSION}`,
  `notifications.envoy.notice._.${SESSION}`,
  `notifications.envoy.notice.*.${SESSION}`,
  `notifications.envoy.brokerwake.${SESSION}`,
  `notifications.github._._.merge_state.${SESSION}.acme.widgets.7`,
  `notifications.github._._.merge_state.${SESSION}.>`,
  `notifications.github._._.merge_state.${SESSION}.acme.>`,
  `notifications.github._._.merge_state.${SESSION}.*.widgets.7`,
];
const others = [
  "notifications.agent.other",
  `notifications.agent.${taskSubagentAddress("other", "child")}`,
  `notifications.github.acme.${SESSION}`,
  "notifications.dispatch.agent.ACME.other",
  "notifications.github._._.merge_state.other.acme.widgets.7",
];
const elsewhere = (topic: string) => ({ topic, reason: "changed_elsewhere" }) as const;

test.each(names)(
  "FO21: a follow of the own name %s is answered, and nothing else is told of it",
  (name) => {
    const [entry] = answer(
      signed([follow("own", name), follow("t", "T")]),
      stored(list(11, ["T"]))
    ).news;
    expect(entry?.news.answered).toEqual(["own", "t"]);
    expect(entry?.news.takenOff).toEqual([]);
    expect(entry?.news.takenOn).toEqual([]);
  }
);

test.each(names)("FO21: a saved list that has the own name %s loses it without a word", (name) => {
  for (const next of [stored(list(11, ["T"])), changed(list(11, ["T"]))]) {
    const state = answer(remembered(hostList(["T", name])), next);
    expect(state.news.map(({ news }) => news.list?.topics)).toEqual([["T"]]);
    expect(state.news.flatMap(({ news }) => [...news.takenOff, ...news.takenOn])).toEqual([]);
    expect(saved(state).savedList?.topics).toEqual(["T"]);
  }
});

test.each(names)("FO21: a list that has the own name %s brings it without a word", (name) => {
  const state = answer(remembered(hostList(["T"])), changed(list(11, ["T", name])));
  expect(state.news.flatMap(({ news }) => [...news.takenOff, ...news.takenOn])).toEqual([]);
  const moved = answer(remembered(hostList(["T"])), {
    ...asStored(11, ["T", name]),
    added: [name],
  });
  expect(moved.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
});

test.each(names)(
  "FO21: the own name %s of the host's whole list goes again without a word",
  (name) => {
    const marked = { ...follow("own", name), wasFollowed: true as const };
    const whole = wholeListAfterMark(forgotten(newFollows({ changes: [], isNew: false })), [
      marked,
    ]);
    let state = answer(whole, changed(list(12, ["U"])));
    expect(state.news.flatMap(({ news }) => [...news.takenOff, ...news.takenOn])).toEqual([]);
    state = saved(answer(saved(state), stored(list(12, ["U"]))));
    expect(nextList(state, 0)).toMatchObject({ add: [name] });
    state = answer(state, stored(list(13, ["U"])));
    expect(state.news.map(({ news }) => news.answered)).toEqual([["own"]]);
    expect(state.news.flatMap(({ news }) => [...news.takenOff, ...news.takenOn])).toEqual([]);
  }
);

test.each(others)("FO21: %s is no own name, so its loss and its return are told", (name) => {
  const lost = answer(remembered(hostList(["T", name])), stored(list(11, ["T"])));
  expect(lost.news.flatMap(({ news }) => news.takenOff)).toEqual([elsewhere(name)]);
  const back = answer(remembered(hostList(["T"])), changed(list(11, ["T", name])));
  expect(back.news.flatMap(({ news }) => news.takenOn)).toEqual([elsewhere(name)]);
});
