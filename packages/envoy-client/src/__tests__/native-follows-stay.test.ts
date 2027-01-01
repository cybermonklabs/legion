import { describe, expect, test } from "bun:test";
import type { SessionList } from "@legion/contracts/envoy-native";
import {
  answer,
  asked,
  changed,
  follow,
  hostList,
  knownMail,
  type ListAnswer,
  list,
  marks,
  newFollows,
  nextList,
  remembered,
  restarted,
  type SavedList,
  saved,
  stored,
  unfollow,
  wholeListAfterMark,
  writeOf,
} from "../../test/native/follows-bench";
import { hexId } from "../../test/native/hex-id";
import { change, type Follows, heartbeat, isHostAsked } from "../native/follows";
import { wholeList } from "../native/list-answer";
import type { TopicChange } from "../native/session-news";

type Stay = bigint | undefined;

const W1 = hexId("last write 1");
const W2 = hexId("last write 2");
const marked = { ...follow("t", "T"), wasFollowed: true } as const;

const inStay = (came_by: Stay, one: SessionList): SessionList =>
  came_by === undefined ? one : { ...one, came_by };
const noList = (came_by: Stay, last_write: string | null = W1): ListAnswer => ({
  status: "no_list",
  last_write,
  ...(came_by === undefined ? {} : { came_by }),
});
function hostIn(cameBy: Stay, topics: readonly string[] = ["T"]): SavedList {
  const { at } = hostList();
  return { at: cameBy === undefined ? at : { ...at, cameBy }, topics };
}
const news = ({ news: [first] }: Follows) => {
  if (first === undefined) throw new Error("no save waits");
  return first.news;
};
const isAsked = (state: Follows): boolean => isHostAsked(asked(state));

const UNEQUAL: readonly (readonly [Stay, Stay])[] = [
  [undefined, 7n],
  [5n, 7n],
  [7n, undefined],
];

describe("rule 7: a saved list is compared only within its stay", () => {
  for (const stay of [undefined, 7n])
    test(`MV3, FO28.1 and FO28.2: where both name ${stay} the remembered list goes, and the stay is saved and compared again`, () => {
      let state = saved(answer(remembered(hostIn(stay)), noList(stay)));
      expect(isHostAsked(state)).toBe(false);
      expect(nextList(state, 0)).toMatchObject({
        whole: true,
        start: true,
        add: ["T"],
        base: { log_id: "l1", list_seq: 10n, write: writeOf(10) },
        last_write: W1,
        came_by: stay ?? null,
      });
      state = saved(answer(state, stored(inStay(stay, list(11, ["T"])))));
      expect(state.savedList?.at).toEqual({
        logId: "l1",
        listSeq: 11n,
        write: writeOf(11),
        ...(stay === undefined ? {} : { cameBy: stay }),
      });
      const next = answer(restarted(state), changed(inStay(stay, list(12))));
      expect(news(next).takenOff).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    });

  for (const [before, after] of UNEQUAL)
    test(`MV3, FO28.3 to FO28.5: with ${before} saved and ${after} named, the host's topics go, and a marked one that the answer lacks is back`, () => {
      let state = answer(remembered(hostIn(before, ["T1"])), noList(after));
      expect(marks(state)).toEqual(["mark"]);
      expect(isHostAsked(state)).toBe(false);
      state = wholeListAfterMark(state, [marked]);
      expect(nextList(state, 0)).toMatchObject({
        whole: true,
        add: ["T"],
        base: { log_id: "l1", list_seq: 10n, write: writeOf(10) },
        last_write: W1,
        came_by: after ?? null,
      });
      state = answer(state, changed(inStay(after, list(12))));
      expect(isAsked(state)).toBe(false);
      expect(news(state)).toMatchObject({
        takenOn: [{ topic: "T", reason: "changed_elsewhere" }],
        takenOff: [],
      });
      expect(nextList(state, 0)).toBeUndefined();
      state = saved(state);
      expect(state.savedList?.at.cameBy).toBe(after);
      expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [] });
      state = saved(answer(state, stored(inStay(after, list(13)))));
      expect(nextList(state, 0)).toMatchObject({ start: false, add: ["T"] });
      expect(nextList(state, 0)?.changes.map(({ id }) => id)).toEqual(["t"]);
      expect(nextList(restarted(state, [marked]), 0)?.base).toEqual({
        log_id: "l1",
        list_seq: 13n,
        write: writeOf(13),
      });
    });

  for (const [before, after] of UNEQUAL)
    test(`FO28.9 to FO28.11: with ${before} saved and ${after} named, a follow without the mark brings no notice and holds no sign-in`, () => {
      for (const [topic, isNew] of [
        ["T", false],
        ["me.helper", false],
        ["T", true],
      ] as const) {
        const start = remembered(hostIn(before, ["T1"]), { isNew });
        let state = wholeListAfterMark(answer(start, noList(after)), [follow("t", topic)]);
        state = answer(state, changed(inStay(after, list(12))));
        expect(news(state)).toMatchObject({ takenOn: [], takenOff: [] });
        expect(nextList(state, 0)).toMatchObject({ start: true, add: [] });
        state = saved(answer(state, stored(inStay(after, list(13)))));
        expect(nextList(state, 0)).toMatchObject({ add: [topic] });
        state = saved(answer(state, stored(inStay(after, list(14, [topic])))));
        expect(state.changes.size).toBe(0);
      }
    });

  for (const reply of [stored, changed])
    for (const [before, after] of UNEQUAL)
      test(`FO28.6 to FO28.8: a list that is ${reply === stored ? "stored" : "changed"} with ${before} saved and ${after} named is taken in without a comparison or a question`, () => {
        const state = answer(
          remembered(hostIn(before, ["T1", "T"])),
          reply(inStay(after, list(12, ["V"])))
        );
        expect(isAsked(state)).toBe(false);
        expect(news(state)).toMatchObject({ takenOn: [], takenOff: [], list: { topics: ["V"] } });
        expect(saved(state).savedList?.at.cameBy).toBe(after);
        expect(nextList(saved(state), 0)?.add ?? []).toEqual([]);
      });

  test("a list of another stay that has no other word than its stay is saved for it", () => {
    const same = inStay(7n, list(10, ["T"]));
    expect(news(answer(remembered(), changed(same))).list?.at.cameBy).toBe(7n);
  });

  test("a changed of another stay to a start with the mark asks the host, also under the same log", () => {
    const state = answer(
      remembered(hostIn(5n), { listWasAsked: true }),
      changed(inStay(7n, list(12)))
    );
    expect(isHostAsked(state)).toBe(true);
    const next = wholeList(state, [marked]);
    expect(news(next)).toMatchObject({
      takenOn: [{ topic: "T", reason: "changed_elsewhere" }],
      takenOff: [],
    });
    const same = answer(
      remembered(hostIn(7n), { listWasAsked: true }),
      changed(inStay(7n, list(12)))
    );
    expect(isAsked(same)).toBe(false);
  });

  test("a changed of another stay to a remembered whole list asks the host", () => {
    const whole = saved(answer(remembered(hostIn(5n)), noList(5n)));
    const state = answer(whole, changed(inStay(7n, list(12))));
    expect(isHostAsked(state)).toBe(true);
    expect(news(wholeList(state, "not-known"))).toMatchObject({ takenOn: [], takenOff: [] });
  });

  test("what the host has given is not asked for again under a lower number, but it is for another stay", () => {
    const given = (): Follows =>
      wholeListAfterMark(answer(remembered(hostIn(5n)), noList(7n)), [marked]);
    const lower = answer(given(), changed(inStay(7n, list(3))));
    expect(isAsked(lower)).toBe(false);
    expect(news(lower).takenOn).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
    expect(isHostAsked(answer(given(), changed(inStay(8n, list(12)))))).toBe(true);
    const first = wholeListAfterMark(
      answer(newFollows({ changes: [], isNew: false }), noList(7n)),
      [marked]
    );
    expect(isHostAsked(answer(first, changed(inStay(8n, list(12)))))).toBe(true);
  });

  test("rule 10: the save of a removal ends a marked follow that comes after the topic was back and a list of another stay had lost it", () => {
    const removal = knownMail({
      log_id: "l1",
      list_seq: 11n,
      taken_off: new Map([["private_project", ["T"]]]),
    });
    let state = saved(answer(remembered(hostIn(undefined)), stored(list(10, ["T"]))));
    state = heartbeat(change(state, [follow("x", "X")]), state, removal);
    state = answer(state, changed(list(12, ["T"])));
    state = answer(state, changed(inStay(7n, list(13))));
    expect(state.news.map(({ news }) => [news.takenOff, news.takenOn])).toEqual([
      [[{ topic: "T", reason: "private_project" }], []],
      [[], [{ topic: "T", reason: "changed_elsewhere" }]],
      [[{ topic: "T", reason: "changed_elsewhere" }], []],
    ]);
    const slow = saved(change(state, [marked]));
    expect(slow.savedList).toMatchObject({ at: { cameBy: 7n }, topics: [] });
    expect([...slow.changes.keys()]).toEqual(["X"]);
    expect(nextList(slow, 0)?.add).toEqual(["X"]);
    expect(nextList(change(saved(state), [marked]), 0)?.add).toEqual(["X", "T"]);
  });

  test("FO4.10: after the word that the follows are gone, each topic of the service's list is told, though the saved list is of another stay", () => {
    const state = saved(
      wholeListAfterMark(answer(remembered(hostIn(5n)), noList(7n)), "not-known")
    );
    expect(state.savedList).toMatchObject({ at: { cameBy: 5n }, topics: [] });
    expect(nextList(state, 0)).toMatchObject({ whole: true, add: [], came_by: 7n });
    expect(news(answer(state, changed(inStay(7n, list(12, ["T"]))))).takenOn).toEqual([
      { topic: "T", reason: "changed_elsewhere" },
    ]);
  });
});

describe("rule 13: a further no_list to the whole list", () => {
  test.each([[W2], [null]])("replaces last_write alone, here by %p", (last_write) => {
    for (const start of [
      saved(answer(remembered(hostIn(7n)), noList(7n))),
      saved(wholeListAfterMark(answer(remembered(hostIn(5n)), noList(7n)), [marked])),
    ]) {
      const first = nextList(start, 0);
      const state = answer(start, noList(7n, last_write));
      expect(state.news).toEqual([]);
      expect(state.hostQuestion).toBeUndefined();
      const next = nextList(state, 0);
      expect(next).toMatchObject({ last_write, came_by: 7n, whole: true, start: true });
      expect(next?.base).toEqual(first?.base ?? null);
      expect(next?.add).toEqual(first?.add ?? []);
    }
  });

  test("FO5.37: one that names another stay asks the host once, for a remembered list and for one that it gave", () => {
    let state = saved(answer(remembered(hostIn(7n)), noList(7n)));
    for (const [stay, topic, add] of [
      [8n, "U", ["U"]],
      [undefined, "V", ["V"]],
    ] as const) {
      state = answer(state, noList(stay, W2));
      expect(state.news).toEqual([]);
      expect(isHostAsked(state)).toBe(true);
      state = wholeList(state, [follow(topic)]);
      expect(nextList(state, 0)).toMatchObject({
        whole: true,
        add,
        base: { list_seq: 10n },
        last_write: W2,
        came_by: stay ?? null,
      });
      state = answer(state, noList(stay, W1));
      expect(isAsked(state)).toBe(false);
    }
  });

  test("a word from another stay that the follows are gone counts no more", () => {
    const gone = saved(wholeListAfterMark(answer(remembered(hostIn(5n)), noList(7n)), "not-known"));
    const state = answer(gone, noList(8n));
    expect(isHostAsked(state)).toBe(true);
    const next = answer(wholeList(state, [follow("U")]), changed(inStay(8n, list(12, ["T", "U"]))));
    expect(news(next)).toMatchObject({ takenOn: [], takenOff: [] });
  });

  test("the two words go once a list is taken in, and a restart has none of them", () => {
    const whole = saved(answer(remembered(hostIn(7n)), noList(7n)));
    const again = restarted(whole);
    expect(nextList(again, 0)).toMatchObject({ start: true, whole: false });
    expect(nextList(again, 0)).not.toHaveProperty("last_write");
    expect(nextList(again, 0)).not.toHaveProperty("came_by");
    expect(JSON.stringify(saved(answer(whole, stored(inStay(7n, list(11))))), text)).not.toContain(
      W1
    );
  });
});

describe("rule 7: a topic that the host names for one stay and leaves out for the next", () => {
  const names = (state: Follows, stay: bigint, words: readonly TopicChange[]): Follows =>
    saved(wholeListAfterMark(answer(state, noList(stay)), words));
  const none = (): Follows => newFollows({ changes: [], isNew: false });
  const t1 = follow("t1", "T1");
  const t2 = follow("t2", "T2");
  const takes = (state: Follows, seq: number, topics: readonly string[]): Follows =>
    answer(state, stored(inStay(8n, list(seq, topics))));

  test("goes again once the host names it anew under its old id, and is answered once", () => {
    let state = names(names(none(), 5n, [t1, t2]), 7n, [t2]);
    expect(nextList(state, 0)?.add).toEqual(["T2"]);
    state = names(state, 8n, [t1, t2]);
    expect(nextList(state, 0)?.add).toEqual(["T1", "T2"]);
    state = saved(takes(state, 11, ["T1", "T2"]));
    state = takes(change(state, [unfollow("u1", "T1")]), 12, ["T2"]);
    expect(news(state).answered).toEqual(["u1"]);
  });

  test("is answered by its end, and by no word after it", () => {
    let state = names(names(none(), 5n, [t1, t2]), 8n, [t2]);
    state = saved(takes(change(state, [unfollow("u1", "T1")]), 11, ["T2"]));
    expect(nextList(state, 0)).toMatchObject({ add: [], remove: ["T1"] });
    state = takes(state, 12, ["T2"]);
    expect(news(state).answered).toEqual(["t1", "u1"]);
    state = takes(change(saved(state), [follow("f1", "T1")]), 13, ["T1", "T2"]);
    expect(news(state).answered).toEqual(["f1"]);
  });

  test("keeps an end of it that waits", () => {
    const asks = change(asked(answer(none(), noList(5n))), [unfollow("u1", "T1")]);
    const state = names(saved(wholeList(asks, [t1, t2])), 8n, [t2]);
    expect(nextList(state, 0)?.add).toEqual(["T2"]);
    expect(nextList(saved(takes(state, 11, ["T2"])), 0)?.remove).toEqual(["T1"]);
  });
});

test("LO15.2: an older base that is not proved keeps its three values and its list once the mark is saved", () => {
  const state = saved(answer(remembered(), noList(undefined, null)));
  expect(state.savedList).toEqual(hostList());
  expect(nextList(state, 0)).toMatchObject({
    whole: true,
    add: ["T"],
    base: { log_id: "l1", list_seq: 10n, write: writeOf(10) },
    last_write: null,
    came_by: null,
  });
});

test("FO21.3: another list with the number of the lost base is compared, and the own follow settles after it", () => {
  let state = change(remembered(), [unfollow("u", "U"), follow("v", "V")]);
  state = answer(state, changed({ ...list(10, ["U"]), write: hexId("another list") }));
  expect(news(state)).toMatchObject({
    takenOff: [{ topic: "T", reason: "changed_elsewhere" }],
    takenOn: [{ topic: "U", reason: "changed_elsewhere" }],
  });
  state = saved(answer(saved(state), stored(list(11, ["U"]))));
  expect(nextList(state, 0)).toMatchObject({ add: ["V"], remove: ["U"] });
  state = saved(answer(state, stored(list(12, ["V"]))));
  expect(state.changes.size).toBe(0);
});

const text = (_key: string, value: unknown): unknown =>
  typeof value === "bigint" ? `${value}` : value instanceof Map ? [...value] : value;
