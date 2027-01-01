import { describe, expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import {
  answer,
  asStored,
  changed,
  follow,
  forgotten,
  hostList,
  type KnownMail,
  knownMail,
  list,
  newFollows,
  nextList,
  remembered,
  restarted,
  saved,
  send,
  stored,
  takeAnswer,
  unfollow,
  wholeListAfterMark,
  writeOf,
} from "../../test/native/follows-bench";
import { change, type Follows, heartbeat, reconnect, retryList } from "../native/follows";
import { saveNews } from "../native/list-save";
import type { TopicChange } from "../native/session-news";

const reason = "private_project";
const elsewhere = "changed_elsewhere";
const marked = (id = "t"): TopicChange => ({ ...follow(id, "T"), wasFollowed: true });
const off = (topics: readonly string[] = ["T"]) => ({ taken_off: new Map([[reason, topics]]) });
const without = (seq: number, topics: readonly string[] = []): SessionList => ({
  ...list(seq, topics),
  ...off(),
});
const beat = (
  state: Follows,
  seq: number,
  word: Partial<KnownMail> = {},
  sent: Follows = state
): Follows => heartbeat(state, sent, knownMail({ log_id: "l1", list_seq: BigInt(seq), ...word }));
const tell = (state: Follows, seq = 11): Follows => beat(state, seq, off());
const words = ({ news }: Follows) =>
  news.flatMap(({ news }) => [
    ...news.takenOff.map((word) => `${word.topic} off: ${word.reason}`),
    ...news.takenOn.map((word) => `${word.topic} on: ${word.reason}`),
  ]);
const ids = (state: Follows) =>
  [...state.changes.values()].flatMap(({ id, before }) => [...before.map((one) => one.id), id]);
const following = (topics: readonly string[] = ["T"]): Follows =>
  saved(answer(remembered(hostList(topics)), stored(list(10, topics))));
const goes = (state: Follows): readonly string[] => {
  const call = nextList(state, 0);
  return call === undefined
    ? []
    : [
        ...call.add.map((topic) => `+${topic}`),
        ...call.remove.map((topic) => `-${topic}`),
        ...call.saved.map((topic) => `saved ${topic}`),
      ];
};
const lost = (): Follows =>
  saved(answer(newFollows({ changes: [], isNew: false }), { status: "no_list", last_write: null }));
const OFF = `T off: ${reason}`;
const GONE = `T off: ${elsewhere}`;
const BACK = `T on: ${elsewhere}`;

describe("rule 10: the save that tells of a removal ends what waits for the topic", () => {
  test("a follow of what was followed until now ends there, by a heartbeat's notice too", () => {
    const state = tell(change(following(), [marked()]));
    expect(state.news.map(({ news }) => news)).toMatchObject([
      { answered: ["t"], takenOff: [{ topic: "T", reason }], takenOn: [] },
    ]);
    expect(goes(saved(state))).toEqual(["saved T"]);
  });

  test("a marked follow that the host hands on before its write ends with that write", () => {
    let state = change(tell(following()), [marked("late")]);
    expect(state.news[0]?.news.answered).toEqual([]);
    state = saved(state);
    expect(ids(state)).toEqual([]);
  });

  test("a new follow stays and goes out after it, and so does an end", () => {
    for (const [word, sent] of [
      [follow("new", "T"), "+T"],
      [unfollow("end", "T"), "-T"],
    ] as const)
      for (const hears of [tell, (state: Follows) => answer(state, changed(without(11)))]) {
        const state = hears(change(following(), [word]));
        expect(words(state)).toEqual([OFF]);
        expect(state.news[0]?.news.answered).toEqual([]);
        expect(goes(saved(state))).toEqual([sent, "saved T"]);
      }
  });

  test("of a follow, an end and a new follow only the first ends", () => {
    const chain = [marked("a"), unfollow("b", "T"), follow("c", "T")];
    const state = tell(change(following(), chain));
    expect(state.news[0]?.news.answered).toEqual(["a"]);
    expect(ids(saved(state))).toEqual(["b", "c"]);
    const older = tell(change(following(), [follow("a", "T"), marked("b")]));
    expect(older.news[0]?.news.answered).toEqual(["b"]);
    expect(ids(saved(older))).toEqual(["a"]);
    expect(goes(saved(older))).toEqual(["+T", "saved T"]);
  });

  test("a follow that is a new wish once the waiting notice of its topic's return is saved stays too", () => {
    for (const settles of [saved, (state: Follows) => state]) {
      const asked = answer(beat(following(), 9), changed(list(9)));
      const state = tell(settles(wholeListAfterMark(asked, [marked()])), 9);
      expect(state.news.at(-1)?.news).toMatchObject({ answered: [], takenOff: [{ topic: "T" }] });
      expect(goes(saved(state))).toEqual(["+T", "saved T"]);
    }
  });

  test("another program's end of the topic ends no follow and holds none back", () => {
    let state = answer(change(following(), [follow("x", "X")]), changed(list(12)));
    expect(words(state)).toEqual([GONE]);
    state = change(state, [marked()]);
    expect(goes(state)).toContain("+T");
    expect(ids(saved(state))).toEqual(["x", "t"]);
  });
});

test("rule 10: until that save has succeeded no follow of the topic goes as a change, and all else does", () => {
  for (const wish of [marked("w"), follow("w", "T")]) {
    const state = change(tell(following()), [wish, follow("x", "X"), unfollow("u", "U")]);
    expect(goes(state)).toEqual(["+X", "-U"]);
    expect(goes(saveNews(state, -1))).toEqual(["+X", "-U"]);
    expect(goes(reconnect(state))).toEqual(["+X", "-U"]);
    expect(goes(saved(state)).filter((one) => one !== "+T")).toEqual(["+X", "-U", "saved T"]);
    expect(goes(saved(state)).includes("+T")).toBe(wish.wasFollowed === undefined);
  }
  expect(goes(change(tell(following()), [unfollow("e", "T")]))).toEqual(["-T"]);
});

test("rule 10: a whole list after no_list leaves out the topic that the host heard was taken off, and what its answer says is told", () => {
  let state = answer(tell(following(["T", "U"])), { status: "no_list", last_write: null });
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ whole: true, base: { list_seq: 10n }, add: ["U"] });
  expect(words(answer(state, stored(list(12, ["T", "U"]))))).toEqual([BACK]);
  expect(words(answer(state, stored(without(12, ["U"]))))).toEqual([]);
});

test("rule 10: the host's whole list can hold the topic before the notice is saved too, and its answer is told", () => {
  let state = answer(newFollows({ changes: [], isNew: false }), {
    status: "no_list",
    last_write: null,
  });
  state = tell(saved(state));
  state = wholeListAfterMark(state, [marked(), { ...follow("u", "U"), wasFollowed: true }]);
  expect(goes(state)).toEqual(["+T", "+U"]);
  expect(goes(saved(state))).toEqual(["+U", "saved T"]);
  const { state: out, call } = send(state);
  const ended = saved(out);
  expect(ids(ended)).toEqual(["u"]);
  const next = takeAnswer(ended, call, stored(list(12, ["T", "U"])), 0, () => 0);
  expect(words(next)).toEqual([BACK]);
  const early = takeAnswer(out, call, stored(list(12, ["T", "U"])), 0, () => 0);
  expect(words(early)).toEqual([OFF, BACK]);
});

describe("rule 10: a heartbeat's removal counts for nothing while an open list adds the topic", () => {
  for (const wish of [marked(), follow("t", "T")]) {
    const kind = wish.wasFollowed ? "a marked follow" : "a new follow";
    const open = () => {
      const { state, call } = send(change(following([]), [wish]));
      const heard = tell(state);
      expect(heard.news).toEqual([]);
      return { state: heard, call };
    };

    test(`${kind}: changed that still names it tells the removal`, () => {
      const { state, call } = open();
      const told = takeAnswer(state, call, changed(without(11)), 0, () => 0);
      expect(words(told)).toEqual([OFF]);
      expect(goes(saved(told))).toEqual([...(wish.wasFollowed ? [] : ["+T"]), "saved T"]);
    });

    test(`${kind}: stored with the topic answers it, and a removal after that is told`, () => {
      const { state, call } = open();
      const told = takeAnswer(state, call, stored(list(12, ["T"])), 0, () => 0);
      expect(told.news.map(({ news }) => news)).toMatchObject([{ answered: ["t"], takenOff: [] }]);
      expect(words(tell(saved(told), 13))).toEqual([OFF]);
    });

    test(`${kind}: with the topic in later nothing is told yet, and the next heartbeat tells`, () => {
      const { state, call } = open();
      const later = { topics: ["T"], retry_after_ms: 1_000 };
      const word = { status: "stored" as const, list: list(12), refused: [], added: [], later };
      const waiting = saved(takeAnswer(state, call, word, 0, () => 0));
      expect(words(waiting)).toEqual([]);
      expect(ids(waiting)).toEqual(["t"]);
      expect(words(tell(waiting, 13))).toEqual([OFF]);
    });

    test(`${kind}: after a try without an answer the same call is open, and a break ends it`, () => {
      const { state } = open();
      const waiting = retryList(state);
      expect(tell(waiting).news).toEqual([]);
      const again = send(waiting);
      expect(tell(again.state).news).toEqual([]);
      expect(words(tell(reconnect(again.state)))).toEqual([OFF]);
    });
  }

  test("a whole list adds each topic that it holds, and other topics are told as always", () => {
    const { state } = send(forgotten(remembered(hostList(["T"]))));
    expect(words(beat(state, 11, off(["T", "U"])))).toEqual([`U off: ${reason}`]);
  });

  test("it does not make the list that named a waiting removal newer, so the answer that has the topic brings it back", () => {
    const asked = answer(newFollows({ changes: [], isNew: false }), {
      status: "no_list",
      last_write: null,
    });
    const waiting = tell(wholeListAfterMark(asked, [marked()]));
    const { state, call } = send(waiting);
    expect(call).toMatchObject({ whole: true, add: ["T"] });
    const next = takeAnswer(tell(state, 13), call, changed(list(12, ["T"])), 0, () => 0);
    expect(words(next)).toEqual([OFF, BACK]);
  });

  test("one that went out after the save and names the topic no more ends the word saved", () => {
    const asked = answer(newFollows({ changes: [], isNew: false }), {
      status: "no_list",
      last_write: null,
    });
    const { state } = send(tell(wholeListAfterMark(asked, [marked()])));
    for (const [isSavedFirst, topics] of [
      [true, []],
      [false, ["T"]],
    ] as const) {
      const sent = isSavedFirst ? saved(state) : state;
      const heard = beat(saved(state), 11, {}, sent);
      expect(nextList(retryList(heard), 0)?.saved).toEqual([...topics]);
    }
  });

  test("a list that is stored with the topic ends the word saved too, though that notice was saved after the call went out", () => {
    const asked = answer(newFollows({ changes: [], isNew: false }), {
      status: "no_list",
      last_write: null,
    });
    const { state, call } = send(tell(wholeListAfterMark(asked, [marked()])));
    const next = saved(takeAnswer(saved(state), call, stored(list(12, ["T"])), 0, () => 0));
    expect([next.told.size, next.saved.size]).toEqual([0, 0]);
  });

  test("the tries of one call count together, though the newest one adds the topic no more", () => {
    const first = send(change(following(), [follow("t", "T")]));
    const second = send(retryList(change(first.state, [unfollow("e", "T")])));
    expect(second.call.add).toEqual([]);
    expect(tell(second.state).news).toEqual([]);
    const settled = takeAnswer(second.state, first.call, changed(list(11)), 0, () => 0);
    expect(words(tell(settled))).toContain(OFF);
  });
});

describe("rule 10: a removal is told once", () => {
  const told = () => saved(tell(following()));

  test("while the answers name it", () => {
    let state = told();
    expect(tell(state).news).toEqual([]);
    expect(answer(state, changed(without(12))).news.flatMap(({ news }) => news.takenOff)).toEqual(
      []
    );
    state = saved(answer(state, stored(without(12))));
    expect(tell(state, 12).news).toEqual([]);
  });

  test("and a second one is told after a later answer without it, to a list or a heartbeat", () => {
    expect(words(tell(beat(told(), 12), 13))).toEqual([OFF]);
    expect(words(tell(saved(answer(told(), changed(list(12)))), 13))).toEqual([OFF]);
    expect(words(tell(saved(answer(told(), stored(list(12)))), 13))).toEqual([OFF]);
  });

  test("an answer without it to a heartbeat from before the notice was saved ends nothing", () => {
    const queued = tell(following());
    expect(tell(saved(beat(queued, 11, {}, queued))).news).toEqual([]);
    expect(tell(beat(saved(queued), 11, {}, queued)).news).toEqual([]);
  });

  test("a heartbeat that is older than the newest list answer tells none", () => {
    const sent = change(following(), [follow("x", "X")]);
    const next = saved(answer(sent, stored(list(12, ["T", "X"]))));
    expect(words(beat(next, 11, off(), sent))).toEqual([]);
    expect(words(beat(next, 13, off()))).toEqual([OFF]);
  });

  test("an older list to an earlier call ends nothing, tells nothing, and is not compared either", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    const queued = tell(state, 12);
    expect(words(queued)).toEqual([OFF]);
    let next = takeAnswer(saved(queued), call, stored(list(11, ["T", "X"])), 0, () => 0);
    expect(words(next)).toEqual([]);
    next = saved(next);
    expect(tell(next, 12).news).toEqual([]);
    expect(words(answer(next, changed(without(12, ["X"]))))).toEqual([]);
    expect(words(answer(beat(next, 12), changed(list(12, ["X"]))))).toEqual([]);
  });

  test("a list under another log name is no newer one", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    const next = takeAnswer(tell(state, 12), call, changed(list(20, ["T"], "l2")), 0, () => 0);
    expect(words(next)).toEqual([OFF]);
  });

  test("a newer list of another program that holds the topic again tells it, though the notice waits", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    const next = takeAnswer(tell(state, 12), call, changed(list(13, ["T"])), 0, () => 0);
    expect(words(next)).toEqual([OFF, BACK]);
    expect(goes(saved(next))).toEqual(["+X"]);

    const named = send(answer(change(following(), [follow("x", "X")]), changed(without(12))));
    const again = takeAnswer(named.state, named.call, changed(list(13, ["T"])), 0, () => 0);
    expect(words(again)).toEqual([OFF, BACK]);
    expect(words(tell(saved(again), 14))).toEqual([OFF]);
  });

  test("a follow that ends with the waiting notice explains no newer list, and a new follow does", () => {
    for (const [wish, told] of [
      [marked("late"), [OFF, BACK]],
      [follow("late", "T"), [OFF]],
    ] as const) {
      const { state, call } = send(change(following(), [follow("x", "X")]));
      const wished = change(tell(state, 12), [wish]);
      expect(words(takeAnswer(wished, call, changed(list(13, ["T"])), 0, () => 0))).toEqual([
        ...told,
      ]);
    }
  });

  test("a follow that a waiting notice makes a new wish explains a newer list, though the topic was taken off since", () => {
    for (const settles of [saved, (state: Follows) => state]) {
      const { state: out, call } = send(change(following([]), [follow("x", "X")]));
      const moved = { status: "stored", list: list(11, ["T", "X"]), refused: [], added: ["T"] };
      const back = takeAnswer(
        change(out, [marked()]),
        call,
        { ...moved, status: "stored" },
        0,
        () => 0
      );
      expect(words(back)).toEqual(["T on: move"]);
      const waiting = change(tell(settles(back)), [follow("y", "Y")]);
      const state = answer(waiting, changed(list(12, ["T", "X"])));
      expect(words(state).slice(words(waiting).length)).toEqual([]);
    }
  });

  test.each<{ when: string; settles: (state: Follows) => Follows; told: string[] }>([
    { when: "still waits", settles: (state) => state, told: [OFF] },
    { when: "has succeeded", settles: saved, told: [] },
  ])("a list with the topic in added says nothing of a newer removal whose save $when", (run) => {
    const { state: out, call } = send(change(following(), [follow("x", "X")]));
    const older = { ...asStored(12, ["T", "X"]), added: ["T"] };
    const next = takeAnswer(run.settles(tell(out, 13)), call, older, 0, () => 0);
    expect(words(next)).toEqual(run.told);
    expect(next.news.at(-1)?.news.list?.topics).toEqual(["X"]);
    expect(goes(saved(next))).toEqual(["saved T"]);
    expect(words(tell(saved(next), 13))).toEqual([]);
  });

  test("nor does it hide that another program ends the topic once more", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    let next = takeAnswer(tell(state, 12), call, changed(list(13, ["T"])), 0, () => 0);
    next = change(next, [marked("late")]);
    next = answer(beat(next, 14), changed(list(14)));
    expect(words(next)).toEqual([OFF, BACK, GONE]);
  });

  for (const word of [stored(list(13, ["T", "X"])), changed(list(13, ["T", "X"]))])
    test(`a newer list that holds it again is told too, and its notice is still named in saved where the call went out before that save: ${typeof word === "string" ? word : word.status}`, () => {
      const { state, call } = send(change(following(), [follow("x", "X")]));
      const next = takeAnswer(saved(tell(state, 12)), call, word, 0, () => 0);
      expect(words(next)).toEqual([BACK]);
      expect(nextList(saved(next), 0)?.saved).toEqual(["T"]);
      const later = answer(told(), changed(list(12, ["T"])));
      expect(nextList(saved(later), 0)?.saved ?? []).toEqual([]);
    });

  test("the saved list loses it with the notice, so a program that starts from it hears that it is back", () => {
    const state = saved(tell(following(["T", "U"])));
    expect(state.savedList).toMatchObject({
      at: { logId: "l1", listSeq: 10n, write: writeOf(10) },
      topics: ["U"],
    });
    expect(words(answer(restarted(state), changed(list(13, ["T", "U"]))))).toEqual([BACK]);
    expect(words(answer(state, changed(list(13, ["T", "U"]))))).toEqual([BACK]);
  });

  test("an end by another program leaves the saved list as that program's list has it", () => {
    const state = saved(answer(beat(following(["T", "U"]), 12), changed(list(12, ["U"]))));
    expect(state.savedList).toMatchObject({ at: { listSeq: 12n }, topics: ["U"] });
  });

  for (const isWaiting of [false, true])
    test(`an older list that comes ${isWaiting ? "while the notice waits" : "after the notice is saved"} is saved without it, and a newer one brings it back once`, () => {
      const { state, call } = send(change(following(), [follow("x", "X")]));
      const heard = isWaiting ? tell(state, 12) : saved(tell(state, 12));
      const slow = {
        ...list(11, ["T", "X"]),
        leaves_out: [
          { topic: "T", what: ["comments"] },
          { topic: "X", what: ["reviews"] },
        ],
      };
      let next = takeAnswer(heard, call, stored(slow), 0, () => 0);
      expect(words(next)).toEqual(isWaiting ? [OFF] : []);
      expect(next.news.at(-1)?.news.list).toEqual({
        at: { logId: "l1", listSeq: 11n, write: writeOf(11) },
        topics: ["X"],
        leavesOut: [{ topic: "X", what: ["reviews"] }],
      });
      next = saved(next);
      expect(words(answer(restarted(next), changed(list(13, ["T", "X"]))))).toEqual([BACK]);
      next = answer(beat(next, 13), changed(list(13, ["T", "X"])));
      expect(words(next)).toEqual([BACK]);
      expect(saved(next).savedList?.topics).toEqual(["T", "X"]);
    });

  test("a list of another log with it is saved without it too, and the answer to the next call brings it back", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    let next = saved(takeAnswer(tell(state, 12), call, changed(list(20, ["T"], "l2")), 0, () => 0));
    expect(next.savedList).toMatchObject({
      at: { logId: "l2", listSeq: 20n, write: writeOf(20, "l2") },
      topics: [],
    });
    next = answer(next, stored(list(21, ["T"], "l2")));
    expect(words(next)).toEqual([BACK]);
  });

  for (const [what, seq, log] of [
    ["from another log", 3, "l2"],
    ["with a lower number", 5, "l1"],
  ] as const)
    for (const isStored of [true, false])
      test(`the answer to a try that went out after it was heard brings the topic back, also ${what}, ${isStored ? "stored" : "changed"}`, () => {
        const { state, call } = send(change(tell(following(), 12), [follow("x", "X")]));
        expect(call.savedNews).toBeLessThan(state.newsCount);
        const word = list(seq, isStored ? ["T", "X"] : ["T"], log);
        const taken = takeAnswer(state, call, (isStored ? stored : changed)(word), 0, () => 0);
        const next = taken.hostQuestion === undefined ? taken : wholeListAfterMark(taken, []);
        expect(words(next).at(-1)).toEqual(BACK);
        expect(saved(next).savedList?.topics).toEqual(word.topics);
      });

  for (const [what, seq, log] of [
    ["from another log", 20, "l2"],
    ["with a lower number", 13, "l1"],
  ] as const)
    for (const isStored of [true, false])
      for (const isSaved of [true, false])
        test(`an answer to a try that went out before the last word on the removal leaves it off, ${what}, ${isStored ? "stored" : "changed"}, the notice saved before that try: ${isSaved}`, () => {
          const heard = tell(following(), 12);
          const { state, call } = send(change(isSaved ? saved(heard) : heard, [follow("x", "X")]));
          const again = tell(state, 14);
          expect(words(again)).toEqual(words(state));
          const word = list(seq, isStored ? ["T", "X"] : ["T"], log);
          const taken = takeAnswer(again, call, (isStored ? stored : changed)(word), 0, () => 0);
          const late = taken.hostQuestion === undefined ? taken : wholeListAfterMark(taken, []);
          expect(words(late)).toEqual(words(state));
          expect(saved(late).savedList?.topics).toEqual(isStored ? ["X"] : []);
          const { state: next, call: later } = send(change(saved(late), [follow("y", "Y")]));
          const back = takeAnswer(next, later, stored(list(15, ["T", "Y"], log)), 0, () => 0);
          expect(words(back).at(-1)).toEqual(BACK);
        });

  for (const isStored of [true, false])
    test(`a list whose answer is the first to name the removal is saved without the topic that it still has, and the next one brings it back: ${isStored ? "stored" : "changed"}`, () => {
      const word = without(12, isStored ? ["T", "X"] : ["T"]);
      const heard = answer(
        change(following(), [follow("x", "X")]),
        (isStored ? stored : changed)(word)
      );
      expect(words(heard)).toEqual([OFF]);
      expect(heard.news[0]?.news.list?.topics).toEqual(isStored ? ["X"] : []);
      const back = answer(change(saved(heard), [follow("y", "Y")]), changed(list(13, word.topics)));
      expect(words(back)).toEqual([BACK]);
      expect(saved(back).savedList?.topics).toEqual(word.topics);
    });

  test("an older stored list that names it again after a heartbeat without a list tells it once more", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    const quiet = beat(saved(tell(state, 12)), 12, { list_seq: null });
    const next = takeAnswer(quiet, call, stored(without(11, ["X"])), 0, () => 0);
    expect(words(next)).toEqual([OFF]);
    expect(saved(next).savedList?.topics).toEqual(["X"]);
  });

  test("a list that names the removal once more does not bring the topic back, whenever its try went out", () => {
    const { state, call } = send(change(tell(following(), 12), [follow("x", "X")]));
    const next = takeAnswer(state, call, stored(without(3, ["X"])), 0, () => 0);
    expect(words(next)).toEqual([OFF]);
    expect(saved(next).savedList?.topics).toEqual(["X"]);
  });

  test("a new follow of it stays a change over an older list that has it, and its own answer ends it", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    const heard = change(saved(tell(state, 12)), [follow("new", "T")]);
    let next = saved(takeAnswer(heard, call, stored(list(11, ["T", "X"])), 0, () => 0));
    expect(goes(next)).toEqual(["+T", "saved T"]);
    next = answer(next, stored(list(13, ["T", "X"])));
    expect(next.news.map(({ news }) => news)).toMatchObject([
      { answered: ["new"], takenOn: [], list: { topics: ["T", "X"] } },
    ]);
  });

  test("one stored list of another log has the topic that its try added, and the other that was taken off is on again", () => {
    const heard = beat(lost(), 11, off(["T", "U"]));
    const state = wholeListAfterMark(heard, [follow("new", "T")]);
    const next = answer(state, stored(list(3, ["T", "U"], "l2")));
    expect(words(next)).toEqual([OFF, `U off: ${reason}`, `U on: ${elsewhere}`]);
    expect(saved(next).savedList).toMatchObject({ at: { logId: "l2" }, topics: ["T", "U"] });
  });

  for (const isKnown of [false, true])
    test(`a whole list that is refused the topic says so, though the waiting notice ends the follow, known before it: ${isKnown}`, () => {
      const refusal = { topic: "T", reason: "list_full", instead: "V" };
      const heard = tell(isKnown ? change(lost(), [marked()]) : lost());
      const whole = send(wholeListAfterMark(heard, [marked()]));
      expect(whole.call).toMatchObject({ whole: true, add: ["T"] });
      const value = {
        status: "stored",
        list: list(12, []),
        refused: [refusal],
        added: [],
      } as const;
      const next = takeAnswer(whole.state, whole.call, value, 0, () => 0);
      expect(words(next)).toEqual([OFF]);
      expect(next.news.flatMap(({ news }) => news.refused)).toEqual([refusal]);
    });

  test("two tries of one call: a stored answer to the one from before the new follow is still an older list", () => {
    const { state, call } = send(change(following(), [follow("x", "X")]));
    const heard = change(saved(tell(state, 12)), [follow("new", "T")]);
    const second = send(retryList(heard));
    expect(second.call.add).toEqual(["X", "T"]);
    const next = takeAnswer(second.state, call, stored(list(11, ["T", "X"])), 0, () => 0);
    expect(words(next)).toEqual([]);
    expect(saved(next).savedList?.topics).toEqual(["X"]);
    expect(goes(saved(next))).toEqual(["+T", "saved T"]);
    const newer = takeAnswer(second.state, second.call, stored(list(11, ["T", "X"])), 0, () => 0);
    expect(saved(newer).savedList?.topics).toEqual(["T", "X"]);
    expect(goes(saved(newer))).toEqual([]);
  });

  test("a stored answer to a call that carried a new follow of it ends the removal, also with a lower number or under another log name", () => {
    const wish = follow("new", "T");
    const alone = change(saved(tell(following(["T", "U"]))), [wish]);
    const whole = wholeListAfterMark(tell(lost()), [wish]);
    for (const [state, log] of [
      [alone, "l1"],
      [alone, "l2"],
      [whole, "l1"],
      [whole, "l2"],
    ] as const) {
      expect(goes(state)).toContain("+T");
      const next = answer(state, stored(list(3, ["T"], log)));
      expect(next.news.at(-1)?.news).toMatchObject({ takenOn: [], list: { topics: ["T"] } });
      expect(next.news.at(-1)?.news.answered).toContain("new");
      const again = saved(
        answer(change(saved(next), [follow("x", "X")]), { status: "no_list", last_write: null })
      );
      expect(nextList(again, 0)).toMatchObject({ whole: true, add: ["T"] });
    }
  });

  for (const [place, word] of [
    ["refused", { refused: [{ topic: "T", reason: "list_full" }] }],
    ["later", { refused: [], later: { topics: ["T"], retry_after_ms: 1_000 } }],
  ] as const)
    test(`a stored answer with the topic in ${place} ends the removal too, so the next one and a list with it are told`, () => {
      const state = wholeListAfterMark(tell(lost()), [marked()]);
      expect(goes(state)).toEqual(["+T"]);
      const next = answer(state, {
        status: "stored",
        list: list(13),
        added: [],
        ...word,
      });
      expect(words(next)).toEqual([OFF]);
      expect(goes(saved(next))).toEqual([]);
      expect(words(tell(saved(next), 15))).toEqual([OFF]);

      const open = change(next, [follow("x", "X")]);
      expect(words(answer(open, changed(without(15))))).toEqual([OFF, OFF]);
      const back = answer(open, changed(list(9, ["T"], "l2")));
      expect(words(back)).toEqual([OFF, BACK]);
      expect(saved(back).savedList?.topics).toEqual(["T"]);
    });

  for (const isSaved of [false, true])
    test(`a newer list without the topic, to an earlier call, leaves it told, the notice saved before: ${isSaved}`, () => {
      const { state, call } = send(change(following(), [follow("x", "X")]));
      const heard = tell(state, 12);
      const next = takeAnswer(isSaved ? saved(heard) : heard, call, changed(list(13)), 0, () => 0);
      expect(words(next)).toEqual(isSaved ? [] : [OFF]);
      expect(words(tell(saved(next), 13))).toEqual([]);
    });

  test("the list that has it again is told by the comparison with what the host knows, unless an own wish explains it", () => {
    const quiet = beat(told(), 12);
    expect(words(answer(beat(quiet, 13), changed(list(13, ["T"]))))).toEqual([BACK]);
    const wished = change(quiet, [follow("t", "T")]);
    expect(words(answer(wished, changed(list(13, ["T"]))))).toEqual([]);
  });

  test("the word saved goes until it is stored, and not for a removal that is over", () => {
    expect(goes(told())).toEqual(["saved T"]);
    expect(goes(saved(answer(told(), changed(without(12)))))).toEqual(["saved T"]);
    expect(goes(saved(answer(told(), stored(list(12)))))).toEqual([]);
    expect(goes(beat(told(), 12))).toEqual([]);
  });

  test.each([
    { what: "from before the newest one that names the removal", older: list(13, ["T"]) },
    { what: "of another log", older: { ...list(14, ["T"]), log_id: "l2" } },
  ])("nor does it end by a list $what", ({ older }) => {
    const first = send(told());
    expect(first.call.saved).toEqual(["T"]);
    const named = beat(first.state, 14, off());
    const state = saved(takeAnswer(named, first.call, stored(older), 0, () => 0));
    expect(goes(state)).toEqual(["saved T"]);
    expect(goes(saved(answer(state, stored(without(15)))))).toEqual([]);
  });
});

function laterWith(word: TopicChange): Follows {
  let state = answer(forgotten(remembered(hostList())), changed(without(12)));
  state = answer(state, changed(list(13, ["T"])));
  expect(words(state)).toEqual([OFF, BACK]);
  state = change(answer(state, { status: "no_list", last_write: null }), [word]);
  const later = { topics: ["T"], retry_after_ms: 1_000 };
  return answer(state, { status: "stored", list: list(14), refused: [], added: [], later });
}

test("rule 7: a topic whose removal waits for its save is not brought back by the remembered list", () => {
  let state = answer(forgotten(remembered(hostList())), changed(without(12)));
  expect(words(state)).toEqual([OFF]);
  state = answer(state, { status: "no_list", last_write: null });
  const { state: out, call } = send(state);
  const later = { topics: call.add, retry_after_ms: 1_000 };
  const word = { status: "stored" as const, list: list(14), refused: [], added: [], later };
  const next = saved(takeAnswer(out, call, word, 0, () => 0));
  expect(ids(next)).toEqual([]);
  expect(nextList(next, 1_000)?.add ?? []).toEqual([]);
});

test("rule 7: a remembered topic in later goes again though the notice of its removal ends the host's marked follow of it", () => {
  const state = saved(laterWith(marked("w")));
  expect(ids(state)).toEqual(["list-14/T"]);
  const { state: out, call } = send(state, 1_000);
  expect(call.add).toEqual(["T"]);
  const done = saved(takeAnswer(out, call, stored(list(15, ["T"])), 1_000, () => 0));
  expect(ids(done)).toEqual([]);
  expect(nextList(done, 1_000)).toBeUndefined();
});

test("rule 7: a host's new follow of such a topic counts, so the library makes none beside it", () => {
  const waiting = laterWith(follow("w", "T"));
  expect(waiting.news.at(-1)?.news.changes ?? []).toEqual([]);
  const state = saved(waiting);
  expect(ids(state)).toEqual(["w"]);
  expect(nextList(state, 1_000)?.add).toEqual(["T"]);
});

test("rule 10: a topic added back is not one that the notice in the queue takes off", () => {
  const state = saved(answer(remembered(hostList(["T", "U"])), stored(list(20, ["T", "U"]))));
  for (const asked of [
    tell(answer(beat(state, 9), changed(list(9))), 9),
    answer(beat(state, 9), changed(without(9))),
  ]) {
    const next = wholeListAfterMark(asked, [marked(), { ...follow("u", "U"), wasFollowed: true }]);
    expect(words(next)).toEqual([OFF, `U on: ${elsewhere}`]);
    expect(goes(saved(next))).toEqual(["+U", "saved T"]);
  }
});

test("rule 10: a second end by another program is told, though the first waits for its save", () => {
  let state = following(["T", "X"]);
  for (const [seq, topics] of [
    [12, ["T"]],
    [13, ["T", "X"]],
    [14, ["T"]],
  ] as const)
    state = answer(beat(state, seq), changed(list(seq, topics)));
  expect(words(state)).toEqual([
    `X off: ${elsewhere}`,
    `X on: ${elsewhere}`,
    `X off: ${elsewhere}`,
  ]);
});

test("rule 10: after a stop before the word saved was stored the notice can come once more, and a new follow stays", () => {
  const disk = { changes: [follow("new", "T")], isNew: false, savedList: hostList(["T"]) };
  let state = answer(newFollows(disk), changed(without(11)));
  expect(words(state)).toEqual([OFF]);
  state = saved(answer(saved(state), stored(without(12))));
  expect(goes(state)).toEqual(["+T"]);
});

test("rule 10: what a list leaves out is saved once though the host has its number and its topics", () => {
  const known = { at: { logId: "l1", listSeq: 10n, write: writeOf(10) }, topics: ["T"] };
  for (const leavesOut of [[], [{ topic: "T", what: ["comments"] }]]) {
    const same = stored({ ...list(10, ["T"]), leaves_out: leavesOut });
    let state = answer(newFollows({ changes: [], isNew: false, savedList: known }), same);
    expect(state.news.map(({ news }) => news.list)).toEqual([{ ...known, leavesOut }]);
    state = answer(change(saved(state), [follow("t", "T")]), same);
    expect(state.news.map(({ news }) => news.list)).toEqual([undefined]);
  }
});
