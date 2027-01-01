import { describe, expect, test } from "bun:test";
import type { SessionCallRefusal, SessionListChange } from "@legion/contracts/envoy-native";
import { hexId } from "../../test/native/hex-id";
import {
  answerTo,
  beat,
  idle,
  known,
  list,
  type Rig,
  STORED,
  saveAll,
  withOptions,
} from "../../test/native/session-bench";

type Answer = (request: SessionListChange, nth: number) => object | SessionCallRefusal;

const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["A"] };
const listOf = (seq: number, change: object = {}) => ({
  ...list,
  list_seq: BigInt(seq),
  write: hexId("list", seq),
  list_id: `list-${seq}`,
  ...change,
});
const off = (...topics: readonly string[]) => ({ taken_off: new Map([["no_right", topics]]) });
const stored = (seq: number, change: object = {}, rest: object = {}) => ({
  ...STORED,
  list: listOf(seq, change),
  ...rest,
});
const changed = (seq: number, change: object = {}) => ({
  status: "changed",
  context_id: "c",
  list: listOf(seq, change),
});

function hostDoesAll(rig: Rig): void {
  saveAll(rig);
  while (rig.state.whole !== undefined) {
    const words = [{ id: "a", topic: "A", kind: "follow", wasFollowed: true }] as const;
    rig.event({ kind: "whole", words }).run();
    saveAll(rig);
  }
}

function rounds(rig: Rig, answer: Answer, until = 100_000, most = 40): number[] {
  const times: number[] = [];
  while (times.length < most) {
    const act = rig
      .calls("list")
      .find(({ call }) => rig.state.attempts.some((open) => open.call === call));
    if (act !== undefined) {
      times.push(rig.now / 1_000);
      const word = answer(act.request.request as SessionListChange, times.length);
      answerTo(
        rig,
        act,
        "code" in word ? { refusal: word as SessionCallRefusal } : { result: word }
      );
      hostDoesAll(rig);
    } else if (rig.at !== undefined && rig.at <= until) rig.advance(rig.at);
    else break;
  }
  return times;
}

const following = (): Rig => {
  const rig = idle();
  saveAll(rig);
  return rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
};
const starting = (): Rig =>
  withOptions({ changes: [], isNew: false, savedList }).event({ kind: "up" }).run();
const hearing = (): Rig => {
  const rig = idle();
  saveAll(rig);
  hostDoesAll(beat(rig, { ...known(), ...off("T") }));
  return rig;
};
const STARTS = [
  { start: "a follow", begin: following },
  { start: "a start", begin: starting },
  { start: "a removal by heartbeat", begin: hearing },
];

test("rule 11: a whole list that names a topic which has to wait again ends no row of no_list", () => {
  const changes = [
    { id: "t", topic: "T", kind: "follow", wasFollowed: true },
    { id: "u", topic: "U", kind: "follow" },
  ] as const;
  const rig = withOptions({ changes, isNew: false, savedList }).event({ kind: "up" }).run();
  const times = rounds(rig, ({ whole, start, add }, nth) => {
    if (!whole && (start || add.includes("U"))) return { status: "no_list", last_write: null };
    const later = { topics: ["T"], retry_after_ms: 30_000 };
    return stored(nth + 1, { topics: ["A"] }, { later });
  });
  expect(times.slice(0, 11)).toEqual([0, 0, 0, 0, 0, 5, 10, 20, 30, 50, 70]);
});

describe("rule 11: a list that goes only for newer removals waits longer each time", () => {
  const inTurn = (nth: number) => (nth % 2 === 0 ? "T" : "U");
  const steady = [5, 15, 35, 65, 95];
  const twice = steady.flatMap((time) => [time, time]);
  const ROUNDS: readonly {
    readonly what: string;
    readonly answer: Answer;
    readonly goesAt: readonly number[];
    readonly afterBeat?: readonly number[];
  }[] = [
    {
      what: "stored names two removals in turn",
      answer: (_, nth) => stored(nth + 1, off(inTurn(nth))),
      goesAt: steady,
    },
    {
      what: "stored names a new removal each time",
      answer: (_, nth) => stored(nth + 1, off(`T${nth}`)),
      goesAt: steady,
    },
    {
      what: "changed names two removals in turn",
      answer: (_, nth) => changed(nth + 1, off(inTurn(nth))),
      goesAt: steady,
    },
    {
      what: "changed of another log and stored with a removal come in turn",
      answer: (_, nth) =>
        nth % 2 === 0
          ? stored(nth + 1, { log_id: `l${nth}`, ...off("T") })
          : changed(nth + 1, { log_id: `l${nth + 1}` }),
      goesAt: twice,
    },
    {
      what: "a lower changed and stored with a removal come in turn",
      answer: (_, nth) =>
        nth % 2 === 0 ? stored(1_000 - nth, off("T")) : changed(1_000 - 2 * nth),
      goesAt: twice,
      afterBeat: [],
    },
    {
      what: "a new removal and ended come in turn",
      answer: (_, nth) => (nth % 2 === 0 ? { status: "ended" } : stored(nth + 1, off(`T${nth}`))),
      goesAt: [5, 10, 15, 25, 30, 50, 55, 85, 90],
      afterBeat: [5, 10, 20, 25, 45, 50, 80, 85],
    },
    {
      what: "a new removal and list_too_large come in turn",
      answer: (_, nth) =>
        nth % 2 === 0 ? { code: "list_too_large" } : stored(nth + 1, off(`T${nth}`)),
      goesAt: [5, 10, 15, 25, 30, 50, 55, 85, 90],
      afterBeat: [5, 10, 20, 25, 45, 50, 80, 85],
    },
  ];
  for (const { start, begin } of STARTS)
    for (const { what, answer, goesAt, afterBeat = goesAt } of ROUNDS)
      test(`FO35: after ${start}, where ${what}`, () => {
        const times = rounds(begin(), answer);
        const later = times.filter((time) => time > 0);
        expect(later).toEqual([...(begin === hearing ? afterBeat : goesAt)]);
        expect(times.length - later.length).toBeLessThanOrEqual(4);
      });

  test("FO35: the same removal once more, or a new topic in added, brings no further list", () => {
    for (const { begin } of STARTS) {
      const same = rounds(begin(), (_, nth) => stored(nth + 1, off("T")));
      expect(same.length).toBeLessThanOrEqual(2);
      const added = (nth: number) => [`X${nth}`];
      const come = rounds(begin(), (_, nth) =>
        stored(nth + 1, { topics: added(nth) }, { added: added(nth) })
      );
      expect(come).toEqual([0]);
    }
  });

  test.each([
    { what: "leaves nothing to save ends the row", added: [], times: [1] },
    { what: "names a topic for the host to save ends no row", added: ["Y"], times: [6] },
  ])("a stored that $what", ({ added, times }) => {
    const rig = hearing();
    expect(rounds(rig, () => stored(2, off("U")), 0)).toEqual([0]);
    rig.advance(1_000);
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    expect(rounds(rig, () => stored(3, { topics: ["X", ...added] }, { added }), 1_000)).toEqual([
      1,
    ]);
    const standing = { list_seq: 3n, list_write: hexId("list", 3) };
    hostDoesAll(beat(rig, { ...known(), ...standing, ...off("V") }));
    expect(rounds(rig, () => stored(4))).toEqual([...times]);
    expect(rig.last("list").request).toMatchObject({ request: { saved: ["V"] } });
  });

  test("the parts of a list that was too long go at once, and count as one call", () => {
    const rig = idle();
    saveAll(rig);
    const topics = ["T1", "T2", "T3", "T4", "T5", "T6"];
    hostDoesAll(beat(rig, { ...known(), ...off(...topics) }));
    const left = new Set(topics);
    const times = rounds(rig, ({ saved = [] }, nth) => {
      if (saved.length > 2) return { code: "list_too_large" };
      for (const topic of saved) left.delete(topic);
      return stored(nth + 1, off(...left, ...(left.size === 0 && nth < 6 ? ["U"] : [])));
    });
    expect(times).toEqual([0, 0, 0, 0, 0, 5]);
  });

  test("a change of the agent goes at once during that pause, and takes saved with it", () => {
    const rig = hearing();
    rounds(rig, (_, nth) => stored(nth + 1, off(`T${nth}`)), 0);
    const lists = rig.calls("list").length;
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    expect(rig.calls("list")).toHaveLength(lists + 1);
    expect(rig.last("list").request).toMatchObject({ request: { add: ["X"], saved: ["T1"] } });
  });
});

describe("rule 11: a removal of a newer list that each stored leaves standing", () => {
  const heardOf = (listSeq: bigint, hasChange: boolean, topics = ["T"]): Rig => {
    const rig = hasChange ? following() : idle();
    saveAll(rig);
    hostDoesAll(beat(rig, { ...known(), list_seq: listSeq, ...off(...topics) }));
    return rig;
  };
  test.each([true, false])(
    "the list waits longer each time, with a change out: %p",
    (hasChange) => {
      const times = rounds(heardOf(3n, hasChange), () => stored(2, off("T")));
      expect(times.filter((time) => time > 0)).toEqual([5, 15, 35, 65, 95]);
      expect(times.length).toBeLessThanOrEqual(7);
    }
  );

  test("also where the same save told another removal, which the first answer ends", () => {
    const times = rounds(heardOf(3n, false, ["T", "U"]), () => stored(2, off("T")));
    expect(times).toEqual([0, 0, 5, 15, 35, 65, 95]);
  });

  test("it ends with the first stored of the list that named the removal", () => {
    const said: (readonly string[])[] = [];
    const times = rounds(heardOf(3n, false), ({ saved }, nth) => {
      said.push(saved);
      return stored(nth < 3 ? 2 : 3, off("T"));
    });
    expect(said).toEqual([[], ["T"], ["T"]]);
    expect(times).toEqual([0, 0, 5]);
  });
});

test.each(["a heartbeat", "a list"])(
  "a removal that %s names again after the answer to its own saved has left it standing is called saved again",
  (by) => {
    const rig = hearing();
    const said: (readonly string[])[] = [];
    const leaves =
      (seq: number, ...topics: readonly string[]): Answer =>
      ({ saved }) => {
        said.push(saved);
        return stored(seq, { topics, ...off("T") });
      };
    expect(rounds(rig, leaves(2), 60_000)).toEqual([0]);
    expect(said.splice(0)).toEqual([["T"]]);
    rig.advance(60_000);
    if (by === "a heartbeat") {
      const standing = { list_seq: 2n, list_write: hexId("list", 2) };
      hostDoesAll(beat(rig, { ...known(), ...standing, ...off("T") }));
      expect(rounds(rig, leaves(2), 60_000)).toEqual([60]);
      expect(said).toEqual([["T"]]);
      return;
    }
    rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "follow" }] }).run();
    expect(rounds(rig, leaves(3, "X"), 60_000)).toEqual([60, 60]);
    expect(said).toEqual([[], ["T"]]);
  }
);

test("a part of a list that was too long takes saved with it, and waits for no newer removal", () => {
  const rig = idle();
  saveAll(rig);
  const changes = ["A", "B", "C"].map((topic) => ({ id: topic, topic, kind: "follow" as const }));
  rig.event({ kind: "changes", changes }).run();
  const added = new Map<string, number>();
  const times = rounds(rig, ({ add }, nth) => {
    if (nth === 1) return { code: "list_too_large" };
    for (const topic of add) added.set(topic, rig.now / 1_000);
    return stored(nth, { topics: [...added.keys()], ...off(`X${nth}`) });
  });
  expect([...added]).toEqual([
    ["A", 0],
    ["B", 0],
    ["C", 0],
  ]);
  expect(times.filter((time) => time === 0).length).toBeLessThanOrEqual(5);
});

test("after a list that was too long the end of a topic goes at once, also where a removal that still stands has to wait", () => {
  const rig = idle();
  saveAll(rig);
  hostDoesAll(beat(rig, { ...known(), list_seq: 30n, ...off("T") }));
  rounds(rig, (_, nth) => stored(nth + 1, off("T")), 0);
  rig.event({ kind: "changes", changes: [{ id: "x", topic: "X", kind: "unfollow" }] }).run();
  const ended: number[] = [];
  const times = rounds(
    rig,
    ({ remove, saved }, nth) => {
      if (remove.length + saved.length > 1) return { code: "list_too_large" };
      if (remove.length > 0) ended.push(rig.now / 1_000);
      return stored(nth + 4, off("T"));
    },
    100_000,
    12
  );
  expect(ended).toEqual([0]);
  expect(times.filter((time) => time === 0).length).toBeLessThanOrEqual(4);
});

test("a part that is too long together with saved goes alone, and no list goes without a pause", () => {
  const rig = idle();
  saveAll(rig);
  const changes = ["A", "B"].map((topic) => ({ id: topic, topic, kind: "follow" as const }));
  rig.event({ kind: "changes", changes }).run();
  const added: string[] = [];
  const times = rounds(rig, ({ add, saved }, nth) => {
    if (add.length + saved.length > 1) return { code: "list_too_large" };
    added.push(...add);
    return stored(nth, { topics: added, ...(nth < 8 ? off(`X${nth}`) : {}) });
  });
  expect(added).toEqual(["A", "B"]);
  expect(times.filter((time) => time === 0).length).toBeLessThanOrEqual(6);
});

test.each(STARTS)(
  "FO35 and rule 11: ended to each list, after $start, lets the next one wait longer each time",
  ({ begin }) => {
    expect(rounds(begin(), () => ({ status: "ended" }))).toEqual([0, 5, 15, 35, 65, 95]);
  }
);

test.each(STARTS)(
  "FO35 and rule 11: a refusal that no list gets, after $start, is one list until the next heartbeat",
  ({ begin }) => {
    for (const code of ["no_list", "other_mailbox", "too_large"])
      expect(rounds(begin(), () => ({ code }))).toEqual([0]);
  }
);
