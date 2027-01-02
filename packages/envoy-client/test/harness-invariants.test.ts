import { describe, expect, test } from "bun:test";
import type { LedgerState } from "../src/delivery-ledger";
import {
  type ActOutcome,
  type ExploreRun,
  explore,
  judge,
  LATE_CALL_STAYS,
  type Observation,
  OTHER_ASK_UNREAD,
  OTHER_END_UNSEEN,
  playSteps,
  removable,
  type ScheduleEntry,
  type StepOutcome,
  topicIdentity,
} from "./harness-invariants";
import type { Arrival } from "./listener-model";

const SESSION = "ses_check";
const AGENT = "notifications.agent.ses_check";
const T = "notifications.team.checked";
const ALPHA = "notifications.team.alpha";
const BRAVO = "notifications.team.bravo";
const QUALIFIED = "notifications.dispatch.issue.INFRA.INFRA-7";
const LEGACY = "notifications.dispatch.issue.INFRA-7";
const ALLOWANCE_MS = 2_000;
const SHORT_KEY = "github.example-org.example-repo";
const FULL_KEY = "notifications.github.example-org.example-repo";

function call(
  index: number,
  process: string,
  op: "subscribe" | "unsubscribe",
  topics: readonly string[],
  answer: {
    readonly status?: number;
    readonly appliedAt?: number;
    readonly session?: string;
  } = {}
): Arrival {
  const status = answer.status ?? 200;
  return {
    index,
    process,
    route: `POST /v1/interests/${op}`,
    op,
    session: answer.session ?? SESSION,
    topics: [...topics],
    appliedAt: answer.appliedAt ?? (status === 200 ? index + 1 : undefined),
    status,
    body: {},
    held: undefined,
    holdEnd: undefined,
    end: "answered",
  };
}

function start(process: string, outcome: StepOutcome = "done", saved?: LedgerState): ScheduleEntry {
  return { kind: "start", process, outcome, saved };
}

function crash(process: string, saved?: LedgerState): ScheduleEntry {
  return { kind: "crash", process, saved };
}

function stop(
  process: string,
  options: { readonly outcome?: StepOutcome; readonly saved?: LedgerState } = {}
): ScheduleEntry {
  return { kind: "stop", process, outcome: options.outcome ?? "done", saved: options.saved };
}

function act(
  kind: "follow" | "unfollow",
  process: string,
  calls: number,
  topics: readonly string[],
  options: {
    readonly outcome?: ActOutcome;
    readonly at?: number;
    readonly session?: string;
    readonly saves?: number;
    readonly named?: readonly string[];
    readonly entriesAtEnd?: number;
    readonly taken?: readonly string[];
  } = {}
): ScheduleEntry {
  return {
    kind,
    process,
    ...(options.session === undefined ? {} : { session: options.session }),
    ...(options.saves === undefined ? {} : { saves: options.saves }),
    ...(options.named === undefined ? {} : { named: options.named }),
    ...(options.entriesAtEnd === undefined ? {} : { entriesAtEnd: options.entriesAtEnd }),
    ...(options.taken === undefined ? {} : { taken: options.taken }),
    topics,
    at: options.at ?? 0,
    calls,
    outcome: options.outcome ?? (kind === "follow" ? "followed" : "removed"),
  };
}

function observed(parts: Partial<Observation>): Observation {
  return {
    session: SESSION,
    schedule: [],
    log: [],
    row: undefined,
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

describe("a topic followed after the last accepted removal stays followed across a crash and a restart", () => {
  const followedThenRestarted = (
    afterRestart: readonly Arrival[],
    topics: readonly string[]
  ): Partial<Observation> => ({
    schedule: [start("p1"), act("follow", "p1", 1, [T]), crash("p1"), start("p2")],
    log: [
      call(0, "p1", "subscribe", []),
      call(1, "p1", "subscribe", [T]),
      call(2, "p2", "subscribe", [T]),
      ...afterRestart,
    ],
    row: { topics },
  });

  test("the restart keeps the topic in the listener row", () => {
    expect(found(followedThenRestarted([], [AGENT, T]))).toEqual([]);
  });

  test("the restart's own removal of the topic is a violation", () => {
    expect(found(followedThenRestarted([call(3, "p2", "unsubscribe", [T])], [AGENT]))).toEqual([
      ["followed-survives", T],
    ]);
  });

  test("a follow whose subscribe never reached the row is a violation, whatever another session's calls did", () => {
    expect(
      judge(
        observed({
          schedule: [start("p1"), act("follow", "p1", 1, [T])],
          log: [
            call(0, "p1", "subscribe", []),
            call(1, "p1", "unsubscribe", [T], { session: "ses_other" }),
          ],
          row: { topics: [AGENT] },
        })
      )
    ).toEqual([
      {
        invariant: "followed-survives",
        topic: T,
        read: "p1's follow never reached the listener row",
      },
    ]);
  });

  test("an older removal that the listener applies after the newer follow is a violation that names the removal", () => {
    expect(
      judge(
        observed({
          schedule: [
            start("p1"),
            act("follow", "p1", 0, [T]),
            act("unfollow", "p1", 1, [T], { outcome: "owed" }),
            act("follow", "p1", 2, [T]),
          ],
          log: [
            call(0, "p1", "subscribe", [T]),
            call(1, "p1", "unsubscribe", [T], { appliedAt: 3 }),
            call(2, "p1", "subscribe", [T], { appliedAt: 2 }),
          ],
          row: { topics: [AGENT] },
        })
      )
    ).toEqual([
      {
        invariant: "followed-survives",
        topic: T,
        read: "p1's unsubscribe removed it after p1's follow",
      },
    ]);
  });

  test("a legacy twin and a short registry key count as the topic they name", () => {
    const twins = (topics: readonly string[]) =>
      found({
        schedule: [start("p1"), act("follow", "p1", 1, [QUALIFIED, SHORT_KEY])],
        log: [call(0, "p1", "subscribe", [QUALIFIED, SHORT_KEY])],
        row: { topics },
      });
    expect({ kept: twins([LEGACY, FULL_KEY]), lost: twins([LEGACY]) }).toEqual({
      kept: [],
      lost: [["followed-survives", FULL_KEY]],
    });
  });

  test("a later Dispatch removal of the topic ends the obligation", () => {
    expect(
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          { kind: "removal", process: "p1", topics: [T], at: 0, calls: 1 },
        ],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p1", "unsubscribe", [T])],
        row: { topics: [AGENT] },
      })
    ).toEqual([]);
  });

  test("a second live process that removes the topic undoes the follow, which is allowed", () => {
    expect(
      found({
        schedule: [
          start("p1"),
          start("p2"),
          act("follow", "p1", 0, [T]),
          act("unfollow", "p2", 1, [T]),
        ],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p2", "unsubscribe", [T])],
        row: { topics: [AGENT] },
      })
    ).toEqual([]);
  });

  test("it is judged only once the schedule has drained", () => {
    expect(
      found({
        ...followedThenRestarted([call(3, "p2", "unsubscribe", [T])], [AGENT]),
        drained: false,
      })
    ).toEqual([]);
  });

  test("it is not judged while no process of the session runs, after a stop or a crash with no restart", () => {
    const after = (ended: ScheduleEntry) =>
      found({
        schedule: [start("p1"), act("follow", "p1", 1, [T]), ended],
        log: [call(0, "p1", "subscribe", [])],
        row: { topics: [AGENT] },
      });
    expect({ stopped: after(stop("p1")), crashed: after(crash("p1")) }).toEqual({
      stopped: [],
      crashed: [],
    });
  });
});

describe("an unfollow in another live process excuses a lost follow only where it was not answered before the follow was asked for", () => {
  const ENTRIES_BEFORE_THE_FOLLOW = 3;
  const twoLive = [start("p1"), start("p2")];
  const unfollowThenFollow = (entriesAtEnd: number) => [
    ...twoLive,
    act("unfollow", "p1", 1, [T], { entriesAtEnd }),
    act("follow", "p2", 2, [T]),
  ];

  test("a follow asked for after the answer is lost when a third process takes the topic off", () => {
    const read = (entriesAtEnd: number) =>
      judge(
        observed({
          schedule: [...unfollowThenFollow(entriesAtEnd), stop("p1"), start("p3"), crash("p2")],
          log: [
            call(0, "p1", "subscribe", [T]),
            call(1, "p1", "unsubscribe", [T]),
            call(2, "p2", "subscribe", [T]),
            call(3, "p3", "unsubscribe", [T]),
          ],
          row: { topics: [AGENT] },
        })
      );
    expect({
      answeredBefore: read(ENTRIES_BEFORE_THE_FOLLOW),
      openAtTheSameTime: read(ENTRIES_BEFORE_THE_FOLLOW + 1),
    }).toEqual({
      answeredBefore: [
        {
          invariant: "followed-survives",
          topic: T,
          read: "p3's unsubscribe removed it after p2's follow",
        },
      ],
      openAtTheSameTime: [],
    });
  });

  test("an unfollow asked for after the follow excuses it, also where its process was told that it failed", () => {
    const lost = (later: readonly ScheduleEntry[]) =>
      found({
        schedule: [...twoLive, act("follow", "p2", 1, [T]), ...later],
        log: [
          call(0, "p1", "subscribe", [T]),
          call(1, "p2", "subscribe", [T]),
          call(2, "p1", "unsubscribe", [T], { status: 503, appliedAt: 3 }),
        ],
        row: { topics: [AGENT] },
      });
    const failedIn = (process: string) =>
      act("unfollow", process, 2, [T], { outcome: "failed", entriesAtEnd: 4 });
    expect({
      inTheOther: lost([failedIn("p1")]),
      inItsOwn: lost([failedIn("p2")]),
      inNone: lost([]),
    }).toEqual({
      inTheOther: [],
      inItsOwn: [["followed-survives", T]],
      inNone: [["followed-survives", T]],
    });
  });

  test("a restarted host that does not follow the topic has lost it, though the listener's row still holds it", () => {
    const restarted = (entriesAtEnd: number) =>
      found({
        schedule: [...unfollowThenFollow(entriesAtEnd), stop("p1"), stop("p2"), start("p3")],
        log: [
          call(0, "p1", "subscribe", [T]),
          call(1, "p1", "unsubscribe", [T]),
          call(2, "p2", "subscribe", [T]),
        ],
        row: { topics: [AGENT, T] },
        hosts: [{ process: "p3", followed: [AGENT] }],
      });
    expect({
      answeredBefore: restarted(ENTRIES_BEFORE_THE_FOLLOW),
      openAtTheSameTime: restarted(ENTRIES_BEFORE_THE_FOLLOW + 1),
    }).toEqual({ answeredBefore: [["restart-follows-user", T]], openAtTheSameTime: [] });
  });
});

describe("what a Dispatch removal may end", () => {
  const FOLLOWED_AT = 10_000;
  const follow = act("follow", "p1", 0, [LEGACY], { at: FOLLOWED_AT });

  test("it ends a follow made up to the clock allowance after the removal was stored, and no later one", () => {
    const ended = (storedAt: number) => removable([start("p1"), follow], [LEGACY], storedAt);
    expect({
      within: ended(FOLLOWED_AT - ALLOWANCE_MS),
      beyond: ended(FOLLOWED_AT - ALLOWANCE_MS - 1),
    }).toEqual({ within: [LEGACY], beyond: [] });
  });

  test("an act that failed leaves the follow before it to be ended, and an unfollow that succeeded does not", () => {
    const endedAfter = (kind: "follow" | "unfollow", outcome: ActOutcome) =>
      removable(
        [start("p1"), follow, act(kind, "p1", 1, [QUALIFIED], { at: FOLLOWED_AT, outcome })],
        [LEGACY],
        FOLLOWED_AT
      );
    expect({
      failedFollow: endedAfter("follow", "failed"),
      failedUnfollow: endedAfter("unfollow", "failed"),
      unfollow: endedAfter("unfollow", "removed"),
    }).toEqual({ failedFollow: [LEGACY], failedUnfollow: [LEGACY], unfollow: [] });
  });
});

describe("a follow made while the message of an older removal still waits", () => {
  const STORED_AT = 10_000;
  const played = (
    parts: {
      readonly followedAt?: number;
      readonly names?: readonly string[];
      readonly arrival?: number;
      readonly session?: string;
      readonly again?: number;
      readonly restarted?: boolean;
    } = {}
  ) => {
    const { followedAt = STORED_AT + ALLOWANCE_MS, arrival = 2, again, restarted } = parts;
    const unfollow = call(arrival, "p1", "unsubscribe", [T]);
    const follow = call(arrival === 2 ? 1 : 2, "p1", "subscribe", [T], {
      status: arrival === 2 ? 200 : 503,
    });
    return found({
      schedule: [
        start("p1"),
        {
          kind: "removal",
          process: "p1",
          session: parts.session ?? SESSION,
          topics: [],
          message: { eventId: "removal-1", topics: parts.names ?? [T], storedAt: STORED_AT },
          at: STORED_AT,
          calls: 1,
        },
        act("follow", "p1", arrival === 2 ? 1 : 2, [T], { at: followedAt }),
        ...(again === undefined ? [] : [act("follow", "p1", 2, [T], { at: again })]),
        ...(restarted === true ? [crash("p1"), start("p2")] : []),
      ],
      log: [call(0, "p1", "subscribe", []), follow, unfollow].sort((a, b) => a.index - b.index),
      row: { topics: [AGENT] },
      hosts: restarted === true ? [{ process: "p2", followed: [AGENT] }] : [],
    });
  };
  const LOST = [["followed-survives", T]];

  test("may be ended by it up to the allowance after the removal was stored, also as a restarted host shows it", () => {
    expect({ live: played(), restarted: played({ restarted: true }) }).toEqual({
      live: [],
      restarted: [],
    });
  });

  test("is a violation where the host had taken the message before the follow, though it sent the removal's call again after it", () => {
    const ended = (taken: readonly string[]) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          {
            kind: "removal",
            process: "p1",
            session: SESSION,
            topics: [T],
            message: { eventId: "removal-1", topics: [T], storedAt: STORED_AT },
            at: STORED_AT,
            calls: 1,
          },
          act("follow", "p1", 2, [T], { at: STORED_AT, taken }),
        ],
        log: [
          call(0, "p1", "subscribe", [T]),
          call(1, "p1", "unsubscribe", [T]),
          call(2, "p1", "subscribe", [T]),
          call(3, "p1", "unsubscribe", [T]),
        ],
        row: { topics: [AGENT] },
      });
    expect({ taken: ended(["removal-1"]), other: ended(["removal-0"]) }).toEqual({
      taken: LOST,
      other: [],
    });
  });

  test("may be ended where only the next process took the message and sent the call, also as that process shows it", () => {
    const restarted = (taken: readonly string[]) =>
      found({
        schedule: [
          start("p1"),
          {
            kind: "removal",
            process: "p1",
            session: SESSION,
            topics: [],
            message: { eventId: "removal-1", topics: [T], storedAt: STORED_AT },
            at: STORED_AT,
            calls: 0,
          },
          act("follow", "p1", 0, [T], { at: STORED_AT, taken }),
          crash("p1", { topics: [T] }),
          start("p2", "done", { topics: [T] }),
        ],
        log: [
          call(0, "p1", "subscribe", [T]),
          call(1, "p2", "subscribe", [T]),
          call(2, "p2", "unsubscribe", [T]),
        ],
        row: { topics: [AGENT] },
        hosts: [{ process: "p2", followed: [AGENT] }],
      });
    expect({ waiting: restarted([]), taken: restarted(["removal-1"]) }).toEqual({
      waiting: [],
      taken: [["restart-follows-user", T], ...LOST],
    });
  });

  test("is a violation past the allowance, and where a later follow was made past it", () => {
    const late = STORED_AT + ALLOWANCE_MS + 1;
    expect({ late: played({ followedAt: late }), again: played({ again: late }) }).toEqual({
      late: LOST,
      again: LOST,
    });
  });

  test("is a violation where the removal's call came before the follow, or the message names another topic or is another session's", () => {
    expect({
      before: played({ arrival: 1 }),
      other: played({ names: [ALPHA] }),
      elsewhere: played({ session: "ses_else" }),
    }).toEqual({ before: LOST, other: LOST, elsewhere: LOST });
  });
});

describe("an act counts for the session it was made in", () => {
  const OTHER = "ses_other";

  test("a follow made in another session is not owed to this one, and one made in this session is", () => {
    const lost = (session: string) =>
      found({
        schedule: [start("p1"), act("follow", "p1", 1, [T], { session })],
        log: [
          call(0, "p1", "subscribe", [], { session: SESSION }),
          call(1, "p1", "subscribe", [T], { session: OTHER }),
        ],
        row: { topics: [AGENT] },
      });
    expect({ other: lost(OTHER), own: lost(SESSION) }).toEqual({
      other: [],
      own: [["followed-survives", T]],
    });
  });

  test("a Dispatch removal ends the follow of its own session, whatever another session unfollowed since", () => {
    const schedule = [
      act("follow", "p1", 0, [T], { session: SESSION }),
      act("unfollow", "p1", 1, [T], { session: OTHER }),
    ];
    expect([removable(schedule, [T], 0, SESSION), removable(schedule, [T], 0, OTHER)]).toEqual([
      [T],
      [],
    ]);
  });

  test("a follow that was left out is excused by a later unfollow of its own session only", () => {
    const leftOut = (session: string) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T], { outcome: "left-out", session: OTHER }),
          act("unfollow", "p1", 0, [T], { session }),
        ],
        log: [],
      });
    expect({ own: leftOut(OTHER), other: leftOut(SESSION) }).toEqual({
      own: [],
      other: [["follow-counts", T]],
    });
  });

  test("an act of another session that never ends is still a violation", () => {
    expect(
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T], { outcome: "pending", session: OTHER }),
        ],
      })
    ).toEqual([["acts-settle", T]]);
  });
});

describe("an act a crash or a hang leaves pending is judged", () => {
  test("a restart after a crash or a stop inside an unfollow is judged by what was saved at that end, whatever the restarted process saved", () => {
    const following = (resaved: LedgerState, ...ended: readonly ScheduleEntry[]) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          act("unfollow", "p1", 1, [T], { outcome: "pending" }),
          ...ended,
          start("p2"),
        ],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p2", "subscribe", [T])],
        row: { topics: [AGENT, T] },
        hosts: [{ process: "p2", followed: [T] }],
        durable: { state: resaved },
        drained: false,
      });
    const debtSaved = { topics: [], unfollowed: [T] };
    const followSaved = { topics: [T], unfollowed: [] };
    const cutOffStop = stop("p1", { outcome: "pending", saved: followSaved });
    expect({
      debtSavedAtTheCrash: following(followSaved, crash("p1", debtSaved)),
      debtSavedAtTheStop: following(followSaved, stop("p1", { saved: debtSaved })),
      debtSavedAtACrashInTheStop: following(followSaved, cutOffStop, crash("p1", debtSaved)),
      followSavedAtTheCrash: following(debtSaved, crash("p1", followSaved)),
    }).toEqual({
      debtSavedAtTheCrash: [["restart-follows-user", T]],
      debtSavedAtTheStop: [["restart-follows-user", T]],
      debtSavedAtACrashInTheStop: [["restart-follows-user", T]],
      followSavedAtTheCrash: [],
    });
  });

  test("a stop that ends only after the next process started is judged by what was saved at that start, also when a crash cuts it off", () => {
    const debtSaved = { topics: [], unfollowed: [T] };
    const resaved = { topics: [T], unfollowed: [] };
    const following = (stopped: ScheduleEntry, ...later: readonly ScheduleEntry[]) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          act("unfollow", "p1", 1, [T], { outcome: "pending" }),
          stopped,
          start("p2", "done", debtSaved),
          ...later,
        ],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p2", "subscribe", [T])],
        row: { topics: [AGENT, T] },
        hosts: [{ process: "p2", followed: [T] }],
        durable: { state: resaved },
        drained: false,
      });
    expect({
      endedLate: following(stop("p1", { saved: resaved })),
      killedLate: following(
        stop("p1", { outcome: "pending", saved: debtSaved }),
        crash("p1", resaved)
      ),
    }).toEqual({
      endedLate: [["restart-follows-user", T]],
      killedLate: [["restart-follows-user", T]],
    });
  });

  test("a follow that a crash cut off and that was saved is lost when an older unfollow reaches the listener after the restart", () => {
    const lost = (saved: LedgerState) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          act("unfollow", "p1", 1, [T], { outcome: "pending" }),
          act("follow", "p1", 2, [T], { outcome: "pending" }),
          crash("p1", saved),
          start("p2"),
        ],
        log: [
          call(0, "p1", "subscribe", [T]),
          call(1, "p1", "unsubscribe", [T], { appliedAt: 3 }),
          call(2, "p2", "subscribe", [T], { appliedAt: 2 }),
        ],
        row: { topics: [AGENT] },
      });
    expect({
      saved: lost({ topics: [T], unfollowed: [] }),
      notSaved: lost({ topics: [], unfollowed: [T] }),
    }).toEqual({ saved: [["followed-survives", T]], notSaved: [] });
  });

  test("an unfollow that a crash cut off and that was saved is due at the restart, and a follow after it that was not saved does not end it", () => {
    const kept = (saved: LedgerState, ...later: readonly ScheduleEntry[]) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          act("unfollow", "p1", 1, [T], { outcome: "pending" }),
          ...later,
          crash("p1", saved),
          start("p2"),
        ],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p2", "subscribe", [])],
        row: { topics: [AGENT, T] },
      });
    const debtSaved = { topics: [], unfollowed: [T] };
    const followedAgain = act("follow", "p1", 1, [T], { outcome: "pending" });
    expect({
      debtSaved: kept(debtSaved),
      followNotSaved: kept(debtSaved, followedAgain),
      followSaved: kept({ topics: [T], unfollowed: [] }, followedAgain),
    }).toEqual({
      debtSaved: [["debt-applied", T]],
      followNotSaved: [["debt-applied", T]],
      followSaved: [],
    });
  });

  test("an act of a live process still pending once the schedule has drained is a violation", () => {
    expect(
      found({
        schedule: [start("p1"), act("unfollow", "p1", 1, [T], { outcome: "pending" })],
        log: [call(0, "p1", "subscribe", [T])],
        row: { topics: [AGENT, T] },
        quiet: false,
      })
    ).toEqual([["acts-settle", T]]);
  });
});

describe("a removal of a wide form beside a topic that was asked for by its own name", () => {
  const WIDE = `${T}.>`;
  const wideFollow = act("follow", "p1", 0, [T, WIDE], { named: [WIDE] });
  const ownFollow = act("follow", "p1", 1, [T], { named: [T] });
  const wideUnfollow = act("unfollow", "p1", 2, [T, WIDE], { named: [WIDE] });
  const calls = [
    call(0, "p1", "subscribe", [T, WIDE]),
    call(1, "p1", "subscribe", [T, WIDE]),
    call(2, "p1", "unsubscribe", [WIDE]),
  ];
  const kept = { topics: [AGENT, T] };
  const lost = { topics: [AGENT] };
  const seen = (row: { topics: string[] }, ...acts: readonly ScheduleEntry[]) =>
    found({ schedule: [start("p1"), ...acts], log: calls, row });

  test("leaves the topic: its place on the row is no debt, and its loss is a violation", () => {
    const removal: ScheduleEntry = {
      kind: "removal",
      process: "p1",
      topics: [T, WIDE],
      named: [WIDE],
      at: 0,
      calls: 2,
    };
    for (const wide of [wideUnfollow, removal]) {
      expect({
        kept: seen(kept, wideFollow, ownFollow, wide),
        lost: seen(lost, wideFollow, ownFollow, wide),
      }).toEqual({ kept: [], lost: [["followed-survives", T]] });
    }
  });

  test("ends a topic that nobody asked for by its own name, or whose own follow has ended or failed", () => {
    const ownUnfollow = act("unfollow", "p1", 1, [T], { named: [T] });
    const failed = act("follow", "p1", 1, [T], { named: [T], outcome: "failed" });
    const follows = [[], [failed], [ownFollow, ownUnfollow, wideFollow]];
    expect(follows.map((each) => seen(kept, wideFollow, ...each, wideUnfollow))).toEqual(
      follows.map(() => [["debt-applied", T]])
    );
  });

  test("goes by the saved names where a crash cut the topic's own follow off", () => {
    const cutOff = act("follow", "p1", 1, [T], { named: [T], outcome: "pending" });
    const judged = (asked: string[]) =>
      found({
        schedule: [
          start("p1"),
          wideFollow,
          cutOff,
          crash("p1", { topics: [T, WIDE], asked }),
          start("p2", "done", { topics: [T, WIDE], asked }),
          act("unfollow", "p2", 2, [T, WIDE], { named: [WIDE] }),
        ],
        log: [...calls.slice(0, 2), call(2, "p2", "unsubscribe", [WIDE])],
        row: kept,
      });
    expect({ saved: judged([T, WIDE]), notSaved: judged([WIDE]) }).toEqual({
      saved: [],
      notSaved: [["debt-applied", T]],
    });
  });
});

describe("a follow that the host left out without an error", () => {
  const followed = act("follow", "p1", 1, [T]);
  const removed: ScheduleEntry = { kind: "removal", process: "p1", topics: [T], at: 0, calls: 2 };
  const leftOut = act("follow", "p1", 2, [T], { outcome: "left-out" });
  const row = { topics: [AGENT] };

  test("is a violation where the last removal of its topic was asked for before it", () => {
    expect(found({ schedule: [start("p1"), followed, removed, leftOut], row })).toEqual([
      ["follow-counts", T],
    ]);
  });

  test("is allowed where a removal or an unfollow of its topic was asked for after it", () => {
    for (const later of [removed, act("unfollow", "p1", 3, [T])]) {
      expect(found({ schedule: [start("p1"), followed, leftOut, later], row })).toEqual([]);
    }
  });

  test("is allowed where a person's removal from less than two seconds before it can have ended it, and not from longer before or once carried out", () => {
    const removal: ScheduleEntry = {
      ...removed,
      message: { eventId: "removal-1", topics: [T], storedAt: 0 },
    };
    const after = (at: number, taken: readonly string[] = []) =>
      found({
        schedule: [
          start("p1"),
          followed,
          removal,
          act("follow", "p1", 2, [T], { outcome: "left-out", at, taken }),
        ],
        row,
      });
    expect({
      within: after(2_000),
      beyond: after(2_001),
      carriedOut: after(0, ["removal-1"]),
    }).toEqual({
      within: [],
      beyond: [["follow-counts", T]],
      carriedOut: [["follow-counts", T]],
    });
  });

  test("is a violation where only another topic was removed after it", () => {
    const other = act("unfollow", "p1", 3, [ALPHA]);
    expect(found({ schedule: [start("p1"), leftOut, other], row })).toEqual([["follow-counts", T]]);
  });

  test("follows nothing that a Dispatch removal could end", () => {
    expect(removable([act("unfollow", "p1", 1, [T]), leftOut], [T], 0)).toEqual([]);
    expect(removable([followed, leftOut], [T], 0)).toEqual([T]);
  });
});

describe("a start, a visit and a stop come to a good end", () => {
  const reads = (schedule: readonly ScheduleEntry[], drained = true) =>
    judge(observed({ schedule, quiet: false, drained })).map(({ invariant, read }) => [
      invariant,
      read,
    ]);
  const visit = (outcome: StepOutcome): ScheduleEntry => ({
    kind: "visit",
    process: "p1",
    outcome,
  });

  test("one still pending once the schedule has drained is a violation, unless its process ended first", () => {
    const pending = "has not ended although the schedule drained";
    expect({
      start: reads([start("p1", "pending")]),
      visit: reads([start("p1"), visit("pending")]),
      stop: reads([start("p1"), stop("p1", { outcome: "pending" })]),
      notDrained: reads([start("p1", "pending")], false),
      visitCutOffByAStop: reads([start("p1"), visit("pending"), stop("p1")]),
      stopCutOffByACrash: reads([start("p1"), stop("p1", { outcome: "pending" }), crash("p1")]),
    }).toEqual({
      start: [["acts-settle", `p1's start ${pending}`]],
      visit: [["acts-settle", `p1's visit ${pending}`]],
      stop: [["acts-settle", `p1's stop ${pending}`]],
      notDrained: [],
      visitCutOffByAStop: [],
      stopCutOffByACrash: [],
    });
  });

  test("one that threw is a violation that says what was thrown", () => {
    const threw = { threw: "Error: no store" };
    expect({
      start: reads([start("p1", threw)]),
      visit: reads([start("p1"), visit(threw)]),
      stop: reads([start("p1"), stop("p1", { outcome: threw })]),
    }).toEqual({
      start: [["steps-succeed", "p1's start threw Error: no store"]],
      visit: [["steps-succeed", "p1's visit threw Error: no store"]],
      stop: [["steps-succeed", "p1's stop threw Error: no store"]],
    });
  });
});

describe("no debt is lost", () => {
  const OWED = { outcome: "owed" } as const;
  const sentAndFailed = [
    call(0, "p1", "subscribe", [T]),
    call(1, "p1", "unsubscribe", [T], { status: 503 }),
  ];

  test("an owed removal that a heartbeat sends again is applied", () => {
    expect(
      found({
        schedule: [start("p1"), act("unfollow", "p1", 1, [T], OWED)],
        log: [...sentAndFailed, call(2, "p1", "unsubscribe", [T])],
        row: { topics: [AGENT] },
      })
    ).toEqual([]);
  });

  test("an owed removal is due at the next restart, not at the next heartbeat", () => {
    const owed = (restarted: boolean) =>
      found({
        schedule: [
          start("p1"),
          act("unfollow", "p1", 1, [T], OWED),
          ...(restarted ? [crash("p1"), start("p2")] : []),
        ],
        log: [...sentAndFailed, call(2, restarted ? "p2" : "p1", "subscribe", [])],
        row: { topics: [AGENT, T] },
        durable: { state: { topics: [], unfollowed: [T] } },
      });
    expect({ beforeARestart: owed(false), afterOne: owed(true) }).toEqual({
      beforeARestart: [],
      afterOne: [["debt-applied", T]],
    });
  });

  test("a removal applied and then added back by the same process is a violation", () => {
    expect(
      found({
        schedule: [start("p1"), act("unfollow", "p1", 1, [T])],
        log: [call(1, "p1", "unsubscribe", [T]), call(2, "p1", "subscribe", [T])],
        row: { topics: [AGENT, T] },
      })
    ).toEqual([["debt-applied", T]]);
  });

  test("an older follow that the listener applies after the newer unfollow is a violation that names the follow's process", () => {
    expect(
      judge(
        observed({
          schedule: [start("p1"), act("follow", "p1", 0, [T]), act("unfollow", "p1", 1, [T])],
          log: [
            call(0, "p1", "subscribe", [T], { appliedAt: 2 }),
            call(1, "p1", "unsubscribe", [T], { appliedAt: 1 }),
          ],
          row: { topics: [AGENT, T] },
        })
      )
    ).toEqual([
      {
        invariant: "debt-applied",
        topic: T,
        read: "p1's removal was applied, then p1 put it back",
      },
    ]);
  });

  test("a later follow by the user supersedes the debt", () => {
    expect(
      found({
        schedule: [
          start("p1"),
          act("unfollow", "p1", 1, [T], OWED),
          act("follow", "p1", 2, [T]),
          crash("p1"),
          start("p2"),
        ],
        log: [...sentAndFailed, call(2, "p1", "subscribe", [T])],
        row: { topics: [AGENT, T] },
      })
    ).toEqual([]);
  });

  test("a removal the row no longer holds anything for needs no call of its own", () => {
    expect(
      found({
        schedule: [start("p1"), act("unfollow", "p1", 1, [T], OWED), crash("p1"), start("p2")],
        log: [call(0, "p1", "subscribe", [])],
        row: { topics: [AGENT] },
      })
    ).toEqual([]);
  });

  test("it is not judged while no process of the session runs to send the debt", () => {
    expect(
      found({
        schedule: [start("p1"), act("unfollow", "p1", 1, [T]), crash("p1")],
        log: sentAndFailed,
        row: { topics: [AGENT, T] },
      })
    ).toEqual([]);
  });
});

describe("a limit that a guide names", () => {
  const DEBT = [["debt-applied", T]];

  test.each([LATE_CALL_STAYS, OTHER_END_UNSEEN])(
    "stands in its guide: $sentence",
    async ({ guide, sentence }) => {
      const text = await Bun.file(new URL(`../../../${guide}`, import.meta.url)).text();
      expect(text).toContain(sentence);
    }
  );

  test("a topic that a late call of an ended process puts back stays until the next start, and not where the host looks for such a call", () => {
    const late = (
      parts: {
        readonly limits?: Observation["limits"];
        readonly middle?: readonly ScheduleEntry[];
        readonly second?: Arrival;
        readonly back?: string;
        readonly next?: number;
      } = {}
    ) =>
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [T]),
          ...(parts.middle ?? [crash("p1"), start("p2"), act("unfollow", "p2", 3, [T])]),
          ...(parts.next === undefined ? [] : [start("p3")]),
        ],
        log: [
          call(0, "p1", "subscribe", [T]),
          call(1, parts.back ?? "p1", "subscribe", [T], { appliedAt: 6 }),
          parts.second ?? call(2, "p2", "subscribe", [T]),
          call(3, "p2", "unsubscribe", [T]),
          ...(parts.next === undefined
            ? []
            : [call(4, "p3", "subscribe", [], { appliedAt: parts.next })]),
        ],
        row: { topics: [AGENT, T] },
        limits: parts.limits ?? [LATE_CALL_STAYS],
      });
    expect({
      late: late(),
      startedBeforeItCame: late({ next: 5 }),
      hostWithoutTheLimit: late({ limits: [] }),
      nextStart: late({ next: 7 }),
      leftByTheEndedProcess: late({
        middle: [act("unfollow", "p1", 2, [T], { outcome: "owed" }), crash("p1"), start("p2")],
      }),
      takenOffByTheStart: late({ second: call(2, "p2", "unsubscribe", [T]) }),
      ownCallUnanswered: late({ second: call(2, "p2", "subscribe", [T], { status: 503 }) }),
      putBackByTheSameProcess: late({ back: "p2" }),
      putBackByTheNextProcess: late({
        middle: [crash("p1"), start("p2"), act("unfollow", "p2", 3, [T]), crash("p2")],
        back: "p3",
        next: 7,
      }),
    }).toEqual({
      late: [],
      startedBeforeItCame: [],
      hostWithoutTheLimit: DEBT,
      nextStart: DEBT,
      leftByTheEndedProcess: DEBT,
      takenOffByTheStart: DEBT,
      ownCallUnanswered: DEBT,
      putBackByTheSameProcess: DEBT,
      putBackByTheNextProcess: DEBT,
    });
  });

  test("an unfollow of a wide form ends the topic that another process was asked for by name, until this one reads the saved list", () => {
    const [BASE, WIDE] = [LEGACY, `${LEGACY}.>`];
    const both = { named: [WIDE] };
    const named = act("follow", "p1", 2, [BASE], { named: [BASE] });
    const ended = (
      parts: {
        readonly limits?: Observation["limits"];
        readonly acts?: readonly ScheduleEntry[];
        readonly beat?: boolean;
        readonly hosts?: Observation["hosts"];
        readonly sent?: readonly Arrival[];
        readonly askedAppliedAt?: number;
      } = {}
    ) => {
      const { acts = [start("p2"), named], askedAppliedAt: appliedAt, beat = false } = parts;
      const calls = beat ? 4 : 3;
      return found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [BASE, WIDE], both),
          ...acts,
          act("unfollow", "p2", calls, [BASE, WIDE], both),
          ...(parts.hosts === undefined ? [] : [crash("p1"), crash("p2"), start("p3")]),
        ],
        log: [
          call(0, "p1", "subscribe", [BASE, WIDE]),
          call(1, "p2", "subscribe", [BASE, WIDE]),
          call(2, "p1", "subscribe", [BASE], appliedAt === undefined ? {} : { appliedAt }),
          ...(beat ? [call(3, "p2", "subscribe", [BASE, WIDE])] : []),
          call(calls, "p2", "unsubscribe", [BASE, WIDE]),
          ...(parts.sent ?? []),
        ],
        row: { topics: [AGENT, BRAVO] },
        hosts: parts.hosts ?? [],
        limits: parts.limits ?? [OTHER_ASK_UNREAD],
      });
    };
    const LOST = [["followed-survives", topicIdentity(BASE)]];
    const restarted = [{ process: "p3", followed: [AGENT] }];
    expect({
      unread: ended(),
      unreadAndRestarted: ended({ hosts: restarted }),
      hostWithoutTheLimit: ended({ limits: [], hosts: restarted }),
      startedAfterTheAsk: ended({ acts: [named, start("p2")] }),
      followedSince: ended({
        acts: [start("p2"), named, act("follow", "p2", 3, [BRAVO], { named: [BRAVO] })],
      }),
      registeredSince: ended({ beat: true }),
      leftByTheAskedOneToo: ended({
        hosts: restarted,
        sent: [call(4, "p1", "subscribe", [AGENT]), call(5, "p1", "unsubscribe", [BASE, WIDE])],
      }),
      leftByTheAskedOneAfterItsLateCall: ended({
        askedAppliedAt: 5,
        sent: [call(4, "p1", "unsubscribe", [BASE, WIDE], { appliedAt: 6 })],
      }),
      putBackAndThenLeft: ended({
        sent: [call(4, "p1", "subscribe", [BASE]), call(5, "p1", "unsubscribe", [BASE, WIDE])],
      }),
    }).toEqual({
      unread: [],
      unreadAndRestarted: [],
      hostWithoutTheLimit: [["restart-follows-user", topicIdentity(BASE)], ...LOST],
      startedAfterTheAsk: LOST,
      followedSince: LOST,
      registeredSince: LOST,
      leftByTheAskedOneToo: [],
      leftByTheAskedOneAfterItsLateCall: [],
      putBackAndThenLeft: LOST,
    });
  });

  test("an unfollow of a wide form from before the other process's ask covers no loss of it", () => {
    const [BASE, WIDE] = [LEGACY, `${LEGACY}.>`];
    expect(
      found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [BASE, WIDE], { named: [WIDE] }),
          start("p2"),
          act("unfollow", "p2", 1, [BASE, WIDE], { named: [WIDE], entriesAtEnd: 4 }),
          act("follow", "p1", 1, [BASE], { named: [BASE] }),
        ],
        log: [
          call(0, "p1", "subscribe", [BASE, WIDE]),
          call(1, "p1", "subscribe", [BASE]),
          call(2, "p2", "unsubscribe", [BASE, WIDE]),
        ],
        row: { topics: [AGENT] },
        limits: [OTHER_ASK_UNREAD],
      })
    ).toEqual([["followed-survives", topicIdentity(BASE)]]);
  });

  test("a topic stays where another process left it by its own name and this one has not come back to the session since", () => {
    const [BASE, WIDE] = [LEGACY, `${LEGACY}.>`];
    const both = { named: [WIDE] };
    const back: ScheduleEntry = { kind: "visit", process: "p2", outcome: "done" };
    const left = (
      parts: {
        readonly limits?: Observation["limits"];
        readonly leaver?: string;
        readonly between?: readonly ScheduleEntry[];
        readonly asked?: readonly ScheduleEntry[];
        readonly sent?: readonly Arrival[];
      } = {}
    ) => {
      const { leaver = "p1" } = parts;
      return found({
        schedule: [
          start("p1"),
          act("follow", "p1", 0, [BASE, WIDE], both),
          ...(parts.asked ?? [act("follow", "p1", 1, [BASE], { named: [BASE] }), start("p2")]),
          act("unfollow", leaver, 2, [BASE], { named: [BASE] }),
          ...(parts.between ?? []),
          act("unfollow", "p2", 4, [BASE, WIDE], both),
        ],
        log: [
          call(0, "p1", "subscribe", [BASE, WIDE]),
          call(1, "p1", "subscribe", [BASE]),
          call(2, leaver, "unsubscribe", [BASE]),
          call(3, leaver === "p1" ? "p2" : "p1", "subscribe", [BASE, WIDE]),
          call(4, "p2", "unsubscribe", [WIDE]),
          ...(parts.sent ?? []),
        ],
        row: { topics: [AGENT, BASE] },
        limits: parts.limits ?? [OTHER_END_UNSEEN],
      });
    };
    const KEPT = [["debt-applied", topicIdentity(BASE)]];
    expect({
      unseen: left(),
      hostWithoutTheLimit: left({ limits: [] }),
      leftByTheSameProcess: left({ leaver: "p2" }),
      cameBack: left({ between: [back] }),
      askNotSeenEither: left({
        asked: [start("p2"), act("follow", "p1", 1, [BASE], { named: [BASE] })],
      }),
      sentAndStillThere: left({ sent: [call(5, "p2", "unsubscribe", [BASE], { status: 503 })] }),
    }).toEqual({
      unseen: [],
      hostWithoutTheLimit: KEPT,
      leftByTheSameProcess: KEPT,
      cameBack: KEPT,
      askNotSeenEither: KEPT,
      sentAndStillThere: KEPT,
    });
  });
});

describe("mail starts no earlier than the latest follow after an accepted removal", () => {
  const refollowed: Partial<Observation> = {
    schedule: [
      start("p1"),
      act("follow", "p1", 0, [T], { at: 10_000 }),
      act("unfollow", "p1", 1, [T]),
      act("follow", "p1", 2, [T], { at: 20_000 }),
    ],
    log: [
      call(0, "p1", "subscribe", [T]),
      call(1, "p1", "unsubscribe", [T]),
      call(2, "p1", "subscribe", [T]),
    ],
    row: { topics: [AGENT, T] },
  };

  test("a card shown after the re-follow for mail stored more than the allowance before it is a violation", () => {
    const shown = (storedAt: number, after: number) =>
      found({
        ...refollowed,
        mail: {
          frames: [{ eventID: "evt-1", topic: T, storedAt }],
          cards: [{ eventID: "evt-1", after }],
        },
      });
    expect({
      atTheAllowance: shown(18_000, 4),
      beyondIt: shown(17_999, 4),
      shownBeforeTheRefollow: shown(17_999, 3),
    }).toEqual({
      atTheAllowance: [],
      beyondIt: [["mail-starts-after-follow", T]],
      shownBeforeTheRefollow: [],
    });
  });

  test("a saved follow time older than the re-follow by more than the allowance is a violation", () => {
    const saved = (since: number) =>
      found({ ...refollowed, durable: { consumer: { follows: { [T]: since } } } });
    expect({ refollowed: saved(20_000), stale: saved(10_000) }).toEqual({
      refollowed: [],
      stale: [["mail-starts-after-follow", T]],
    });
  });

  test("a saved follow time later than the first follow that still stands by more than the allowance is a violation", () => {
    const saved = (since: number, between: readonly ScheduleEntry[] = [], before = 1_000) =>
      found({
        schedule: [
          start("p1"),
          start("p2"),
          act("follow", "p1", 1, [ALPHA], { at: before }),
          act("follow", "p1", 2, [T], { at: 10_000 }),
          ...between,
          act("follow", "p1", 3, [T], { at: 20_000 }),
        ],
        log: [
          call(0, "p1", "subscribe", []),
          call(1, "p1", "subscribe", [ALPHA]),
          call(2, "p1", "subscribe", [T]),
        ],
        row: { topics: [AGENT, ALPHA, T] },
        durable: { consumer: { follows: { [T]: since } } },
      });
    const left = (process: string, outcome: ActOutcome) => [
      act("unfollow", process, 3, [T], { at: 15_000, outcome }),
    ];
    expect({
      first: saved(10_000),
      atTheAllowance: saved(12_000),
      beyondIt: saved(12_001),
      leftBetween: saved(20_000, left("p1", "removed")),
      askedOffByAnother: saved(20_000, left("p2", "failed")),
      clockSetBack: saved(20_000, [], 12_001),
      leftWithoutAnEnd: saved(20_000, left("p1", "pending")),
      leftInVain: saved(20_000, left("p1", "failed")),
      askedOffByAPerson: saved(20_000, [
        act("follow", "p2", 3, [T], { at: 16_500 }),
        {
          kind: "removal",
          process: "p1",
          session: SESSION,
          topics: [T],
          message: { eventId: "removal-1", topics: [T], storedAt: 15_000 },
          at: 15_000,
          calls: 3,
        },
      ]),
    }).toEqual({
      first: [],
      atTheAllowance: [],
      beyondIt: [["follow-keeps-its-time", T]],
      leftBetween: [],
      askedOffByAnother: [],
      clockSetBack: [],
      leftWithoutAnEnd: [["acts-settle", T]],
      leftInVain: [["follow-keeps-its-time", T]],
      askedOffByAPerson: [],
    });
  });
});

describe("settlement covers exactly the keys sent", () => {
  const settled = (unfollowed: readonly string[], quiet = true) =>
    found({
      schedule: [
        start("p1"),
        act("unfollow", "p1", 1, [ALPHA], { outcome: "owed" }),
        act("unfollow", "p1", 2, [BRAVO]),
      ],
      log: [
        call(0, "p1", "subscribe", [ALPHA, BRAVO]),
        call(1, "p1", "unsubscribe", [ALPHA], { status: 503 }),
        call(2, "p1", "unsubscribe", [BRAVO]),
      ],
      row: { topics: [AGENT, ALPHA] },
      durable: { state: { topics: [], unfollowed: [...unfollowed] } },
      quiet,
      drained: false,
    });

  test("an answered removal clears its own key and leaves the unanswered one owed", () => {
    expect(settled([ALPHA])).toEqual([]);
  });

  test("a debt cleared with no removal of its key answered is a violation", () => {
    expect(settled([])).toEqual([["settles-what-was-sent", ALPHA]]);
  });

  test("an answered removal whose key stays owed is a violation", () => {
    expect(settled([ALPHA, BRAVO])).toEqual([["settles-what-was-sent", BRAVO]]);
  });

  test("a debt that stays after an answer is no violation where a later removal's message names its key, though the session did not follow it then", () => {
    const stays = (named: readonly string[]) =>
      found({
        schedule: [
          start("p1"),
          act("unfollow", "p1", 1, [T]),
          {
            kind: "removal",
            process: "p1",
            topics: [],
            at: 0,
            calls: 2,
            message: { eventId: "removal-1", topics: named, storedAt: 0 },
          },
        ],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p1", "unsubscribe", [T])],
        row: { topics: [AGENT] },
        durable: { state: { topics: [], unfollowed: [T] } },
        drained: false,
      });
    expect([stays([T]), stays([ALPHA])]).toEqual([[], [["settles-what-was-sent", T]]]);
  });

  test("it is judged only at quiescence", () => {
    expect(settled([], false)).toEqual([]);
  });

  test("a topic that an answered removal took off before owes nothing, and each other topic of the act does", () => {
    const owedAfter = (
      first: { readonly outcome: ActOutcome; readonly status: number },
      between: readonly Arrival[] = []
    ) =>
      found({
        schedule: [
          start("p1"),
          act("unfollow", "p1", 1, [ALPHA], { outcome: first.outcome }),
          act("unfollow", "p1", 2 + between.length, [ALPHA, BRAVO], { outcome: "owed" }),
        ],
        log: [
          call(0, "p1", "subscribe", [ALPHA, BRAVO]),
          call(1, "p1", "unsubscribe", [ALPHA], { status: first.status }),
          ...between,
          call(2 + between.length, "p1", "unsubscribe", [ALPHA, BRAVO], { status: 503 }),
        ],
        row: { topics: [AGENT, BRAVO] },
        durable: { state: { topics: [] } },
        drained: false,
      });
    expect({
      answered: owedAfter({ outcome: "removed", status: 200 }),
      unanswered: owedAfter({ outcome: "owed", status: 503 }),
      putBack: owedAfter({ outcome: "removed", status: 200 }, [
        call(2, "p1", "subscribe", [ALPHA, BRAVO]),
      ]),
    }).toEqual({
      answered: [["settles-what-was-sent", BRAVO]],
      unanswered: [
        ["settles-what-was-sent", ALPHA],
        ["settles-what-was-sent", BRAVO],
      ],
      putBack: [
        ["settles-what-was-sent", ALPHA],
        ["settles-what-was-sent", BRAVO],
      ],
    });
  });

  test("the finding says whether a list saved after the act ever held the debt", () => {
    const debt = { topics: [], unfollowed: [T] };
    const none = { topics: [] };
    const read = (saves: readonly LedgerState[]) =>
      judge(
        observed({
          schedule: [start("p1"), act("unfollow", "p1", 0, [T], { outcome: "owed", saves: 2 })],
          log: [call(0, "p1", "unsubscribe", [T], { status: 503 })],
          row: { topics: [AGENT, T] },
          durable: { state: none, saves },
          drained: false,
        })
      ).map((finding) => finding.read);
    expect({
      wentAway: read([none, none, debt, none]),
      savedBefore: read([debt, none, none]),
      noLaterSave: read([none, none]),
    }).toEqual({
      wentAway: [
        "no call answered p1's owed removal, and its debt was saved but is no longer on the saved list",
      ],
      savedBefore: [
        "no call answered p1's owed removal, and no list saved after it ever held its debt",
      ],
      noLaterSave: [
        "no call answered p1's owed removal, and no list saved after it ever held its debt",
      ],
    });
  });

  test("a Dispatch removal is owed once a process has saved it or answered its message, and else once a process runs that was given it", () => {
    const owed = (
      next: readonly ScheduleEntry[],
      taken: { readonly removals?: readonly string[]; readonly answered?: readonly string[] } = {},
      beside: readonly ScheduleEntry[] = []
    ) =>
      found({
        schedule: [
          start("p1"),
          ...beside,
          act("follow", "p1", 0, [T]),
          {
            kind: "removal",
            process: "p1",
            topics: [T],
            at: 0,
            calls: 1,
            message: { eventId: "removal-1", topics: [T], storedAt: 0 },
          },
          ...next,
        ],
        log: [call(0, "p1", "subscribe", [T])],
        row: { topics: [AGENT, T] },
        durable: { state: { topics: [T] }, removals: taken.removals ?? [] },
        mail: { frames: [], cards: [], answered: taken.answered ?? [] },
        drained: false,
      });
    const OWED = [["settles-what-was-sent", T]];
    const ended = [crash("p1")];
    expect({
      waits: owed(ended),
      nextOneEndedToo: owed([...ended, start("p2"), crash("p2")]),
      besideOneThatWasNotGivenIt: owed(ended, {}, [start("p2")]),
      running: owed([]),
      saved: owed(ended, { removals: ["removal-1"] }),
      answered: owed(ended, { answered: ["removal-1"] }),
      anotherAnswered: owed(ended, { removals: ["removal-0"], answered: ["removal-2"] }),
      passedOverByTheNextStart: owed([...ended, start("p2")]),
    }).toEqual({
      waits: [],
      nextOneEndedToo: [],
      besideOneThatWasNotGivenIt: [],
      running: OWED,
      saved: OWED,
      answered: OWED,
      anotherAnswered: [],
      passedOverByTheNextStart: OWED,
    });
  });

  test("a second live process excuses only a topic it acted on", () => {
    const lost = (other: string) =>
      found({
        schedule: [
          start("p1"),
          start("p2"),
          act("unfollow", "p1", 0, [T], { outcome: "owed" }),
          act("unfollow", "p2", 1, [other]),
        ],
        log: [
          call(0, "p1", "unsubscribe", [T], { status: 503 }),
          call(1, "p2", "unsubscribe", [other], { status: 503 }),
        ],
        row: { topics: [AGENT, T] },
        durable: { state: { topics: [] } },
        drained: false,
      });
    expect({ sameTopic: lost(T), anotherTopic: lost(ALPHA) }).toEqual({
      sameTopic: [],
      anotherTopic: [["settles-what-was-sent", T]],
    });
  });
});

describe("after each restart the followed set matches the user's last action per topic", () => {
  const restarted = (followed: readonly string[], secondStart: readonly ScheduleEntry[]) =>
    found({
      schedule: [
        start("p1"),
        act("follow", "p1", 0, [ALPHA]),
        act("follow", "p1", 1, [BRAVO]),
        act("unfollow", "p1", 2, [BRAVO]),
        ...secondStart,
      ],
      log: [
        call(0, "p1", "subscribe", [ALPHA]),
        call(1, "p1", "subscribe", [ALPHA, BRAVO]),
        call(2, "p1", "unsubscribe", [BRAVO]),
      ],
      row: { topics: [AGENT, ALPHA] },
      hosts: [{ process: "p2", followed }],
      drained: false,
    });
  const restart = [crash("p1"), start("p2")];

  test("the restarted host follows what the user last followed and nothing they unfollowed", () => {
    expect(restarted([AGENT, ALPHA], restart)).toEqual([]);
  });

  test("a restarted host that lost a follow and kept an unfollowed topic is a violation for each", () => {
    expect(restarted([AGENT, BRAVO], restart)).toEqual([
      ["restart-follows-user", ALPHA],
      ["restart-follows-user", BRAVO],
    ]);
  });

  test("a second process started while the first still runs is no restart", () => {
    expect(restarted([AGENT, BRAVO], [start("p2")])).toEqual([]);
  });
});

describe("one step beside a follow that was left out", () => {
  const leftOut = act("follow", "p1", 0, [T], { outcome: "left-out" });

  test("a second follow does not excuse it", () => {
    const again = act("follow", "p1", 1, [T], { outcome: "left-out" });
    expect(found({ schedule: [start("p1"), leftOut, again] })).toEqual([
      ["follow-counts", T],
      ["follow-counts", T],
    ]);
  });

  test("an unfollow asked for after its answer does not hide it, since the judge looks after each step", async () => {
    const acts = { follow: leftOut, unfollow: act("unfollow", "p1", 1, [T]) };
    const schedule = [start("p1")];
    const run: ExploreRun = {
      options: () => Object.keys(acts),
      play: async (id) => {
        schedule.push(id === "follow" ? acts.follow : acts.unfollow);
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
    const pending = act("follow", "p1", 0, [T], { at: 600_000, outcome: "pending" });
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
  const twice = [
    start("p1"),
    act("unfollow", "p1", 1, [T]),
    act("unfollow", "p1", 2, [T], { outcome: "owed" }),
  ];
  const sent = [call(0, "p1", "subscribe", [T]), call(1, "p1", "unsubscribe", [T])];
  const unanswered = (index: number) => call(index, "p1", "unsubscribe", [T], { status: 503 });
  const judged = (schedule: readonly ScheduleEntry[], log: readonly Arrival[]) =>
    found({ schedule, log, row: { topics: [AGENT, T] }, durable: { state: { topics: [] } } });

  test("a subscribe that was sent before the second unfollow and applied after it is reported", () => {
    const late = call(2, "p1", "subscribe", [T], { appliedAt: 90 });
    const schedule = [...twice.slice(0, 2), act("unfollow", "p1", 3, [T], { outcome: "owed" })];
    expect(judged(schedule, [...sent, late, unanswered(3)])).toContainEqual([
      "settles-what-was-sent",
      T,
    ]);
  });

  test("a subscribe of the same process that was sent after the second unfollow is reported", () => {
    const after = call(3, "p1", "subscribe", [T]);
    expect(judged(twice, [...sent, unanswered(2), after])).not.toEqual([]);
  });

  test("a subscribe of a later process is reported", () => {
    const after = call(3, "p2", "subscribe", [T]);
    const schedule = [...twice, crash("p1", { topics: [] }), start("p2")];
    expect(judged(schedule, [...sent, unanswered(2), after])).not.toEqual([]);
  });
});

describe("one step beside the act of another session", () => {
  test("an act that names no session counts for the judged one", () => {
    expect(
      found({
        schedule: [start("p1"), act("follow", "p1", 0, [T])],
        log: [call(0, "p1", "subscribe", [T], { status: 503 })],
        row: { topics: [AGENT] },
      })
    ).toEqual([["followed-survives", T]]);
  });

  test("a move away and back does not excuse a loss of what was followed before it", () => {
    const own = act("follow", "p1", 0, [T], { session: SESSION });
    const other = act("unfollow", "p1", 1, [T], { session: "ses_else" });
    expect(
      found({
        schedule: [start("p1"), own, other],
        log: [call(0, "p1", "subscribe", [T]), call(1, "p1", "unsubscribe", [T])],
        row: { topics: [AGENT] },
      })
    ).toEqual([["followed-survives", T]]);
  });
});

describe("one step beside a follow within 2 s of a Dispatch removal", () => {
  const LOST = [["followed-survives", T]];
  const removal = (process: string): ScheduleEntry => ({
    kind: "removal",
    process,
    topics: [T],
    message: { eventId: "removal-1", topics: [T], storedAt: 0 },
    at: 0,
    calls: 1,
  });
  const lost = (schedule: readonly ScheduleEntry[], log: readonly Arrival[]) =>
    found({ schedule, log, row: { topics: [AGENT] } });
  const followed = act("follow", "p1", 0, [T]);

  test("the removal that is carried out only after the follow may end it", () => {
    expect(
      lost(
        [start("p1"), followed, removal("p1"), act("follow", "p1", 1, [T], { taken: [] })],
        [
          call(0, "p1", "subscribe", [T]),
          call(1, "p1", "subscribe", [T]),
          call(2, "p1", "unsubscribe", [T]),
        ]
      )
    ).toEqual([]);
  });

  test.each(["p1", "p2"])(
    "a second unsubscribe of %s, which had carried the removal out before the follow, is reported",
    (remover) => {
      const again = act("follow", "p1", 2, [T], { taken: ["removal-1"] });
      expect(
        lost(
          [start("p1"), start("p2"), followed, removal(remover), again],
          [
            call(0, "p1", "subscribe", [T]),
            call(1, remover, "unsubscribe", [T]),
            call(2, "p1", "subscribe", [T]),
            call(3, remover, "unsubscribe", [T]),
          ]
        )
      ).toEqual(LOST);
    }
  );
});

describe("the explorer", () => {
  const toy = (drainEnds = true): ExploreRun => {
    const schedule: ScheduleEntry[] = [start("p1")];
    const log: Arrival[] = [];
    let unfollowed: string[] = [];
    return {
      options: () => ["answer", "owe", "nothing"],
      play: async (id) => {
        if (id === "answer") log.push(call(log.length, "p1", "unsubscribe", [T]));
        if (id === "owe") {
          schedule.push(act("unfollow", "p1", log.length, [T], { outcome: "owed" }));
          unfollowed = [T];
        }
      },
      observe: async (drained) =>
        observed({
          schedule: [...schedule],
          log: [...log],
          durable: { state: { topics: [], unfollowed } },
          drained,
        }),
      drain: async () => drainEnds,
      close: async () => undefined,
    };
  };

  test("walks every sequence to its depth and keeps the ones that end in a violation", async () => {
    const { played, found: kept } = await explore({
      depth: 2,
      samples: 0,
      length: 0,
      seed: 1,
      open: async () => toy(),
    });
    expect({
      played,
      found: Object.entries(kept).map(([invariant, each]) => [
        invariant,
        each.map(({ sequence }) => sequence),
      ]),
    }).toEqual({ played: 9, found: [["settles-what-was-sent", [["owe", "answer"]]]] });
  });

  test("stops once a finding that the caller waits for is kept", async () => {
    const { played, found: kept } = await explore({
      depth: 2,
      samples: 50,
      length: 4,
      seed: 1,
      stopAt: ({ invariant }) => invariant === "settles-what-was-sent",
      open: async () => toy(),
    });
    expect({ played, found: Object.keys(kept) }).toEqual({
      played: 4,
      found: ["settles-what-was-sent"],
    });
  });

  test("a drain that did not come to its end is a finding of its schedule", async () => {
    const { found: kept } = await explore({
      depth: 1,
      samples: 0,
      length: 0,
      seed: 1,
      open: async () => toy(false),
    });
    expect(kept["drain-ends"]?.map(({ sequence }) => sequence)).toEqual([
      ["answer"],
      ["owe"],
      ["nothing"],
    ]);
  });

  test("draws the same sampled sequences from the same seed, and keeps the five shortest in order", async () => {
    const sampled = async () => {
      const { found: kept } = await explore({
        depth: 0,
        samples: 30,
        length: 4,
        seed: 7,
        open: async () => toy(),
      });
      return (kept["settles-what-was-sent"] ?? []).map(({ sequence }) => sequence);
    };
    const [first, second] = [await sampled(), await sampled()];
    expect(second).toEqual(first);
    expect(first).toHaveLength(5);
    expect(first.map(({ length }) => length)).toEqual(
      first.map(({ length }) => length).sort((one, other) => one - other)
    );
  });
});
