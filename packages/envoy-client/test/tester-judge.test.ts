import { describe, expect, test } from "bun:test";
import {
  type ActOutcome,
  type ExploreRun,
  judge,
  type Observation,
  playSteps,
  removable,
  type ScheduleEntry,
} from "./harness-invariants";
import type { Arrival } from "./listener-model";

const SESSION = "ses_beside";
const AGENT = "notifications.agent.ses_beside";
const T = "notifications.team.beside";
const NONE = { state: { topics: [] } };

function call(
  index: number,
  process: string,
  op: "subscribe" | "unsubscribe",
  topics: readonly string[],
  answer: { readonly status?: number; readonly appliedAt?: number } = {}
): Arrival {
  const status = answer.status ?? 200;
  return {
    index,
    process,
    route: `POST /v1/interests/${op}`,
    op,
    session: SESSION,
    topics: [...topics],
    appliedAt: answer.appliedAt ?? (status === 200 ? index + 1 : undefined),
    status,
    body: {},
    held: undefined,
    holdEnd: undefined,
    end: "answered",
  };
}

function start(process: string): ScheduleEntry {
  return { kind: "start", process, outcome: "done", saved: undefined };
}

function act(
  kind: "follow" | "unfollow",
  process: string,
  calls: number,
  outcome: ActOutcome
): ScheduleEntry {
  return { kind, process, topics: [T], at: 0, calls, outcome };
}

function observed(parts: Partial<Observation>): Observation {
  return {
    session: SESSION,
    schedule: [],
    log: [],
    row: { topics: [AGENT] },
    hosts: [],
    durable: {},
    mail: { frames: [], cards: [] },
    quiet: true,
    drained: true,
    ...parts,
  };
}

function found(parts: Partial<Observation>) {
  return judge(observed(parts)).map(({ invariant, topic }) => [invariant, topic]);
}

describe("one step beside a follow that was left out", () => {
  const leftOut = act("follow", "p1", 0, "left-out");

  test("a second follow does not excuse it", () => {
    expect(
      found({ schedule: [start("p1"), leftOut, act("follow", "p1", 1, "left-out")] })
    ).toEqual([
      ["follow-counts", T],
      ["follow-counts", T],
    ]);
  });

  test("an unfollow asked for after its answer does not hide it, since the judge looks after each step", async () => {
    const acts: Readonly<Record<string, ScheduleEntry>> = {
      follow: leftOut,
      unfollow: act("unfollow", "p1", 1, "removed"),
    };
    const schedule = [start("p1")];
    const run: ExploreRun = {
      options: () => Object.keys(acts),
      play: async (id) => {
        schedule.push(...[acts[id]].filter((entry) => entry !== undefined));
      },
      observe: async (drained) => observed({ schedule: [...schedule], drained }),
      drain: async () => true,
      close: async () => undefined,
    };
    const kept = await playSteps(run, ["follow", "unfollow"]);
    expect(kept.map(({ invariant, sequence }) => [invariant, sequence])).toEqual([
      ["follow-counts", ["follow"]],
    ]);
  });

  test("a removal that was stored before the follow does not excuse it", () => {
    const pending: ScheduleEntry = {
      kind: "follow",
      process: "p1",
      topics: [T],
      at: 600_000,
      calls: 0,
      outcome: "pending",
    };
    const stale: ScheduleEntry = {
      kind: "removal",
      process: "p1",
      topics: removable([pending], [T], 0),
      at: 600_000,
      calls: 1,
    };
    expect(found({ schedule: [start("p1"), leftOut, stale] })).toEqual([["follow-counts", T]]);
  });
});

describe("one step beside a topic that an answered removal took off before", () => {
  const owedAfter = (
    parts: { readonly before?: readonly Arrival[]; readonly after?: readonly Arrival[] },
    row: readonly string[]
  ) => {
    const { before = [], after = [] } = parts;
    const calls = 2 + before.length;
    return found({
      schedule: [
        start("p1"),
        act("unfollow", "p1", 1, "removed"),
        act("unfollow", "p1", calls, "owed"),
      ],
      log: [
        call(0, "p1", "subscribe", [T]),
        call(1, "p1", "unsubscribe", [T]),
        ...before,
        call(calls, "p1", "unsubscribe", [T], { status: 503 }),
        ...after,
      ],
      row: { topics: [AGENT, ...row] },
      durable: NONE,
    });
  };

  test("nothing is owed where nothing put it back", () => {
    expect(owedAfter({}, [])).toEqual([]);
  });

  test("a subscribe that was sent before the second unfollow and applied after it is reported", () => {
    const late = call(2, "p1", "subscribe", [T], { appliedAt: 90 });
    expect(owedAfter({ before: [late] }, [T])).toContainEqual(["settles-what-was-sent", T]);
  });

  test("a subscribe of the same process that was sent after the second unfollow is reported", () => {
    expect(owedAfter({ after: [call(3, "p1", "subscribe", [T])] }, [T])).not.toEqual([]);
  });

  test("a subscribe of a later process is reported", () => {
    const log = [
      call(0, "p1", "subscribe", [T]),
      call(1, "p1", "unsubscribe", [T]),
      call(2, "p1", "unsubscribe", [T], { status: 503 }),
      call(3, "p2", "subscribe", [T]),
    ];
    const schedule: ScheduleEntry[] = [
      start("p1"),
      act("unfollow", "p1", 1, "removed"),
      act("unfollow", "p1", 2, "owed"),
      { kind: "crash", process: "p1", saved: { topics: [] } },
      start("p2"),
    ];
    expect(found({ schedule, log, row: { topics: [AGENT, T] }, durable: NONE })).not.toEqual([]);
  });
});

describe("one step beside the act of another session", () => {
  test("an act that names no session counts for the judged one", () => {
    expect(
      found({
        schedule: [start("p1"), act("follow", "p1", 0, "followed")],
        log: [call(0, "p1", "subscribe", [T], { status: 503 })],
      })
    ).toEqual([["followed-survives", T]]);
  });

  test("a move away and back does not excuse a loss of what was followed before it", () => {
    const own = { ...act("follow", "p1", 0, "followed"), session: SESSION } as ScheduleEntry;
    const other = { ...act("unfollow", "p1", 1, "removed"), session: "ses_else" } as ScheduleEntry;
    expect(
      found({
        schedule: [start("p1"), own, other],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p1", "unsubscribe", [T])],
      })
    ).toEqual([["followed-survives", T]]);
  });
});

describe("what a Dispatch removal may end", () => {
  const follow = act("follow", "p1", 0, "followed");

  test("a follow stays removable after an unfollow that took nothing off", () => {
    expect(removable([follow, act("unfollow", "p1", 1, "failed")], [T], 0)).toEqual([T]);
  });

  test("a second follow after the removal was stored keeps the topic", () => {
    const again: ScheduleEntry = {
      kind: "follow",
      process: "p1",
      topics: [T],
      at: 180_000,
      calls: 1,
      outcome: "followed",
    };
    expect(removable([follow, again], [T], 120_000)).toEqual([]);
  });
});
