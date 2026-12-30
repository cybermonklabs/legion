import { describe, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type ActOutcome,
  type ExploreRun,
  explore,
  judge,
  type Observation,
  type ScheduleEntry,
} from "./harness-invariants";
import type { Arrival, CallEnd } from "./listener-model";

const ROW = "ses_check";
const CHILD = "ses_check_child";
const AGENT = "notifications.agent.ses_check";
const T = "notifications.team.checked";
const ALPHA = "notifications.team.alpha";
const BRAVO = "notifications.team.bravo";
const QUALIFIED = "notifications.dispatch.issue.INFRA.INFRA-7";
const LEGACY = "notifications.dispatch.issue.INFRA-7";
const SHORT_KEY = "github.example-org.example-repo";
const FULL_KEY = "notifications.github.example-org.example-repo";

function call(
  index: number,
  process: string,
  op: "subscribe" | "unsubscribe",
  order: number,
  topics: readonly string[],
  answer: {
    readonly status?: number;
    readonly applied?: boolean;
    readonly stored?: number;
    readonly end?: CallEnd;
  } = {}
): Arrival {
  const status = answer.status ?? 200;
  return {
    index,
    process,
    route: `POST /v1/interests/${op}`,
    op,
    session: ROW,
    order,
    topics: [...topics],
    shortKeys: topics.filter((topic) => !topic.startsWith("notifications.")),
    applied: answer.applied ?? status === 200,
    status,
    body:
      answer.stored === undefined
        ? {}
        : { reason: "interest_order_superseded", stored_order: answer.stored },
    held: undefined,
    holdEnd: undefined,
    end: answer.end ?? "answered",
  };
}

function start(process: string, calls: number, visit = ROW): ScheduleEntry {
  return { kind: "start", process, visit, row: ROW, calls };
}

function crash(process: string, calls: number): ScheduleEntry {
  return { kind: "crash", process, calls };
}

function stop(process: string, calls: number): ScheduleEntry {
  return { kind: "stop", process, calls };
}

function act(
  kind: "follow" | "unfollow",
  process: string,
  calls: number,
  topics: readonly string[],
  options: { readonly outcome?: ActOutcome; readonly at?: number; readonly visit?: string } = {}
): ScheduleEntry {
  return {
    kind,
    process,
    visit: options.visit ?? ROW,
    row: ROW,
    topics,
    at: options.at ?? 0,
    calls,
    outcome: options.outcome ?? (kind === "follow" ? "followed" : "removed"),
  };
}

function row(topics: readonly string[]) {
  return { [ROW]: { order: 1, topics, shortKeys: [], writes: 1 } };
}

function observed(parts: Partial<Observation>): Observation {
  return {
    schedule: [],
    log: [],
    rows: {},
    hosts: [],
    durable: {},
    mail: { frames: [], cards: [] },
    quiet: true,
    drained: true,
    ...parts,
  };
}

function found(observation: Observation) {
  const { violations, undone } = judge(observation);
  return {
    violations: violations.map(({ invariant, row: session, topic }) => [invariant, session, topic]),
    undone: undone.map(({ invariant, row: session, topic }) => [invariant, session, topic]),
  };
}

const none = { violations: [], undone: [] };

describe("a topic followed after the last accepted removal stays followed across a crash and a restart", () => {
  const followedThenRestarted = (afterRestart: readonly Arrival[], rowTopics: readonly string[]) =>
    observed({
      schedule: [start("p1", 0), act("follow", "p1", 1, [T]), crash("p1", 2), start("p2", 2)],
      log: [
        call(0, "p1", "subscribe", 1, []),
        call(1, "p1", "subscribe", 2, [T]),
        call(2, "p2", "subscribe", 3, [T]),
        ...afterRestart,
      ],
      rows: row(rowTopics),
    });

  test("the restart keeps the topic in the listener row", () => {
    expect(found(followedThenRestarted([], [AGENT, T]))).toEqual(none);
  });

  test("the restart's own removal of the topic is a violation", () => {
    expect(found(followedThenRestarted([call(3, "p2", "unsubscribe", 4, [T])], [AGENT]))).toEqual({
      violations: [["followed-survives", ROW, T]],
      undone: [],
    });
  });

  test("a follow whose subscribe never reached the row is a violation", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0), act("follow", "p1", 1, [T])],
          log: [call(0, "p1", "subscribe", 1, [])],
          rows: row([AGENT]),
        })
      )
    ).toEqual({ violations: [["followed-survives", ROW, T]], undone: [] });
  });

  test("a legacy twin and a short registry key count as the topic they name", () => {
    const twins = (rowTopics: readonly string[]) =>
      observed({
        schedule: [start("p1", 0), act("follow", "p1", 1, [QUALIFIED, SHORT_KEY])],
        log: [call(0, "p1", "subscribe", 1, [QUALIFIED, SHORT_KEY])],
        rows: row(rowTopics),
      });
    expect({ kept: found(twins([LEGACY, FULL_KEY])), lost: found(twins([LEGACY])) }).toEqual({
      kept: none,
      lost: { violations: [["followed-survives", ROW, FULL_KEY]], undone: [] },
    });
  });

  test("a later Dispatch removal of the topic ends the obligation", () => {
    expect(
      found(
        observed({
          schedule: [
            start("p1", 0),
            act("follow", "p1", 1, [T]),
            {
              kind: "removal",
              cause: "dispatch",
              process: "p1",
              visit: ROW,
              row: ROW,
              topics: [T],
              at: 0,
              calls: 2,
            },
          ],
          log: [call(1, "p1", "subscribe", 2, [T]), call(2, "p1", "unsubscribe", 3, [T])],
          rows: row([AGENT]),
        })
      )
    ).toEqual(none);
  });

  test("a second live process that removes the topic undoes the follow, which is counted and allowed", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0), start("p2", 0), act("follow", "p1", 0, [T])],
          log: [call(0, "p1", "subscribe", 1, [T]), call(1, "p2", "unsubscribe", 2, [T])],
          rows: row([AGENT]),
        })
      )
    ).toEqual({ violations: [], undone: [["followed-survives", ROW, T]] });
  });

  test("it is judged only once the schedule has drained", () => {
    expect(
      found({
        ...followedThenRestarted([call(3, "p2", "unsubscribe", 4, [T])], [AGENT]),
        drained: false,
      })
    ).toEqual(none);
  });

  test("it is not judged while no process of the session runs, after a stop or a crash with no restart", () => {
    const ended = (end: ScheduleEntry) =>
      found(
        observed({
          schedule: [start("p1", 0), act("follow", "p1", 1, [T]), end],
          log: [call(0, "p1", "subscribe", 1, [])],
          rows: row([AGENT]),
        })
      );
    expect({ stopped: ended(stop("p1", 1)), crashed: ended(crash("p1", 1)) }).toEqual({
      stopped: none,
      crashed: none,
    });
  });
});

describe("a refused removal never takes effect later", () => {
  const refused = [
    start("p1", 0),
    act("follow", "p1", 0, [T]),
    act("unfollow", "p1", 1, [T], { outcome: "refused" }),
  ];
  const refusedLog = [
    call(0, "p1", "subscribe", 1, [T]),
    call(1, "p1", "unsubscribe", 2, [T], { status: 409, stored: 9_000 }),
  ];

  test("a refusal that nothing later applies, saved as refused, keeps its topic", () => {
    expect(
      found(
        observed({
          schedule: refused,
          log: refusedLog,
          rows: row([AGENT, T]),
          durable: { [ROW]: { state: { topics: [T], refusedRemovals: [T] } } },
        })
      )
    ).toEqual(none);
  });

  test("the restart applying the refused removal is a violation, judged at every step", () => {
    expect(
      found(
        observed({
          schedule: [...refused, crash("p1", 2), start("p2", 2)],
          log: [...refusedLog, call(2, "p2", "unsubscribe", 9_001, [T])],
          rows: row([AGENT]),
          quiet: false,
          drained: false,
        })
      )
    ).toEqual({ violations: [["refused-stays-refused", ROW, T]], undone: [] });
  });

  test("a saved debt for the refused topic, which a restart would send, is a violation", () => {
    expect(
      found(
        observed({
          schedule: refused,
          log: refusedLog,
          rows: row([AGENT, T]),
          durable: { [ROW]: { state: { topics: [], unfollowed: [T] } } },
          drained: false,
        })
      )
    ).toEqual({ violations: [["refused-stays-refused", ROW, T]], undone: [] });
  });

  test("a saved debt that a refused-removal record outranks is no violation", () => {
    expect(
      found(
        observed({
          schedule: refused,
          log: refusedLog,
          rows: row([AGENT, T]),
          durable: {
            [ROW]: { state: { topics: [], unfollowed: [T] }, refusedRecords: { topics: [T] } },
          },
          drained: false,
        })
      )
    ).toEqual(none);
  });

  test("a later unsubscribe by the user may remove the topic", () => {
    expect(
      found(
        observed({
          schedule: [...refused, act("unfollow", "p1", 2, [T])],
          log: [...refusedLog, call(2, "p1", "unsubscribe", 9_001, [T])],
          rows: row([AGENT]),
        })
      )
    ).toEqual(none);
  });

  test("a second live process applying the removal undoes the refusal, which is counted and allowed", () => {
    expect(
      found(
        observed({
          schedule: [...refused, start("p2", 2)],
          log: [...refusedLog, call(2, "p2", "unsubscribe", 9_001, [T])],
          rows: row([AGENT]),
          drained: false,
        })
      )
    ).toEqual({ violations: [], undone: [["refused-stays-refused", ROW, T]] });
  });
});

describe("no debt is lost", () => {
  test("an owed removal that a heartbeat sends again is applied", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0), act("unfollow", "p1", 1, [T], { outcome: "owed" })],
          log: [
            call(0, "p1", "subscribe", 1, [T]),
            call(1, "p1", "unsubscribe", 2, [T], { status: 503 }),
            call(2, "p1", "unsubscribe", 2, [T]),
          ],
          rows: row([AGENT]),
        })
      )
    ).toEqual(none);
  });

  test("an owed removal that the restart never sends is a violation", () => {
    expect(
      found(
        observed({
          schedule: [
            start("p1", 0),
            act("unfollow", "p1", 1, [T], { outcome: "owed" }),
            crash("p1", 2),
            start("p2", 2),
          ],
          log: [
            call(0, "p1", "subscribe", 1, [T]),
            call(1, "p1", "unsubscribe", 2, [T], { status: 503 }),
            call(2, "p2", "subscribe", 3, [T]),
          ],
          rows: row([AGENT, T]),
        })
      )
    ).toEqual({ violations: [["debt-applied", ROW, T]], undone: [] });
  });

  test("a removal applied and then added back by the same process is a violation", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0), act("unfollow", "p1", 1, [T])],
          log: [call(1, "p1", "unsubscribe", 2, [T]), call(2, "p1", "subscribe", 3, [T])],
          rows: row([AGENT, T]),
        })
      )
    ).toEqual({ violations: [["debt-applied", ROW, T]], undone: [] });
  });

  test("a subagent's removal held for its parent, which still follows the topic, is no debt", () => {
    const subagent = (parentFollows: boolean) =>
      observed({
        schedule: [
          start("p1", 0),
          start("p1", 0, CHILD),
          ...(parentFollows ? [act("follow", "p1", 0, [T])] : []),
          act("follow", "p1", 1, [T], { visit: CHILD }),
          act("unfollow", "p1", 2, [T], { visit: CHILD }),
        ],
        log: [call(0, "p1", "subscribe", 1, [T])],
        rows: row([AGENT, T]),
      });
    expect({ held: found(subagent(true)), owed: found(subagent(false)) }).toEqual({
      held: none,
      owed: { violations: [["debt-applied", ROW, T]], undone: [] },
    });
  });

  test("a later follow by the user supersedes the debt", () => {
    expect(
      found(
        observed({
          schedule: [
            start("p1", 0),
            act("unfollow", "p1", 1, [T], { outcome: "owed" }),
            act("follow", "p1", 2, [T]),
          ],
          log: [
            call(1, "p1", "unsubscribe", 2, [T], { status: 503 }),
            call(2, "p1", "subscribe", 3, [T]),
          ],
          rows: row([AGENT, T]),
        })
      )
    ).toEqual(none);
  });

  test("a removal the row no longer holds anything for needs no call of its own", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0), act("unfollow", "p1", 1, [T], { outcome: "owed" })],
          log: [call(0, "p1", "subscribe", 1, [])],
          rows: row([AGENT]),
        })
      )
    ).toEqual(none);
  });

  test("it is not judged while no process of the session runs to send the debt", () => {
    expect(
      found(
        observed({
          schedule: [
            start("p1", 0),
            act("unfollow", "p1", 1, [T], { outcome: "owed" }),
            crash("p1", 2),
          ],
          log: [
            call(0, "p1", "subscribe", 1, [T]),
            call(1, "p1", "unsubscribe", 2, [T], { status: 503 }),
          ],
          rows: row([AGENT, T]),
        })
      )
    ).toEqual(none);
  });
});

describe("mail starts no earlier than the latest follow after an accepted removal", () => {
  const refollowed = [
    start("p1", 0),
    act("follow", "p1", 1, [T], { at: 10_000 }),
    act("unfollow", "p1", 2, [T]),
    act("follow", "p1", 3, [T], { at: 20_000 }),
  ];
  const refollowedLog = [
    call(1, "p1", "subscribe", 2, [T]),
    call(2, "p1", "unsubscribe", 3, [T]),
    call(3, "p1", "subscribe", 4, [T]),
  ];
  const shown = (storedAt: number, after: number) =>
    found(
      observed({
        schedule: refollowed,
        log: refollowedLog,
        rows: row([AGENT, T]),
        mail: {
          frames: [{ eventID: "evt-1", row: ROW, topic: T, storedAt }],
          cards: [{ eventID: "evt-1", after }],
        },
      })
    );

  test("a card shown after the re-follow for mail stored more than the allowance before it is a violation", () => {
    expect({
      atTheAllowance: shown(18_000, 4),
      beyondIt: shown(17_999, 4),
      shownBeforeTheRefollow: shown(17_999, 3),
    }).toEqual({
      atTheAllowance: none,
      beyondIt: { violations: [["mail-starts-after-follow", ROW, T]], undone: [] },
      shownBeforeTheRefollow: none,
    });
  });

  test("a saved follow time older than the re-follow by more than the allowance is a violation", () => {
    const saved = (since: number) =>
      found(
        observed({
          schedule: refollowed,
          log: refollowedLog,
          rows: row([AGENT, T]),
          durable: { [ROW]: { consumer: { follows: { [T]: since } } } },
        })
      );
    expect({ refollowed: saved(20_000), stale: saved(10_000) }).toEqual({
      refollowed: none,
      stale: { violations: [["mail-starts-after-follow", ROW, T]], undone: [] },
    });
  });
});

describe("acts are ordered by the interest_order of their calls, not by when they were issued", () => {
  const overlapping = (rowTopics: readonly string[]) =>
    found(
      observed({
        schedule: [
          start("p1", 0),
          act("follow", "p1", 1, [T]),
          act("unfollow", "p1", 1, [T], { outcome: "owed" }),
        ],
        log: [
          call(0, "p1", "subscribe", 1, []),
          call(1, "p1", "unsubscribe", 5, [T], { status: 503 }),
          call(2, "p1", "unsubscribe", 5, [T], { status: 503 }),
          call(3, "p1", "subscribe", 6, [T]),
        ],
        rows: row(rowTopics),
        durable: { [ROW]: { state: { topics: [T], unfollowed: [] } } },
      })
    );

  test("a follow issued first but sent after the unfollow supersedes its debt", () => {
    expect(overlapping([AGENT, T])).toEqual(none);
  });

  test("a row that lost the topic the later-sent follow named is a violation", () => {
    expect(overlapping([AGENT])).toEqual({
      violations: [["followed-survives", ROW, T]],
      undone: [],
    });
  });
});

describe("settlement covers exactly the keys sent", () => {
  const settled = (unfollowed: readonly string[], quiet = true) =>
    found(
      observed({
        schedule: [
          start("p1", 0),
          act("unfollow", "p1", 1, [ALPHA], { outcome: "owed" }),
          act("unfollow", "p1", 2, [BRAVO]),
        ],
        log: [
          call(0, "p1", "subscribe", 1, [ALPHA, BRAVO]),
          call(1, "p1", "unsubscribe", 2, [ALPHA], { status: 503 }),
          call(2, "p1", "unsubscribe", 3, [BRAVO]),
        ],
        rows: row([AGENT, ALPHA]),
        durable: { [ROW]: { state: { topics: [], unfollowed: [...unfollowed] } } },
        quiet,
        drained: false,
      })
    );

  test("an answered removal clears its own key and leaves the unanswered one owed", () => {
    expect(settled([ALPHA])).toEqual(none);
  });

  test("a debt cleared with no removal of its key answered is a violation", () => {
    expect(settled([])).toEqual({
      violations: [["settles-what-was-sent", ROW, ALPHA]],
      undone: [],
    });
  });

  test("an answered removal whose key stays owed is a violation", () => {
    expect(settled([ALPHA, BRAVO])).toEqual({
      violations: [["settles-what-was-sent", ROW, BRAVO]],
      undone: [],
    });
  });

  test("it is judged only at quiescence", () => {
    expect(settled([], false)).toEqual(none);
  });
});

describe("after each restart the followed set matches the user's last action per topic", () => {
  const restarted = (followed: readonly string[], secondStart: ScheduleEntry[]) =>
    found(
      observed({
        schedule: [
          start("p1", 0),
          act("follow", "p1", 1, [ALPHA]),
          act("follow", "p1", 2, [BRAVO]),
          act("unfollow", "p1", 3, [BRAVO]),
          ...secondStart,
        ],
        log: [
          call(1, "p1", "subscribe", 2, [ALPHA]),
          call(2, "p1", "subscribe", 3, [ALPHA, BRAVO]),
          call(3, "p1", "unsubscribe", 4, [BRAVO]),
        ],
        rows: row([AGENT, ALPHA]),
        hosts: [{ process: "p2", visit: ROW, followed }],
        drained: false,
      })
    );
  const restart = [crash("p1", 4), start("p2", 4)];

  test("the restarted host follows what the user last followed and nothing they unfollowed", () => {
    expect(restarted([AGENT, ALPHA], restart)).toEqual(none);
  });

  test("a restarted host that lost a follow and kept an unfollowed topic is a violation for each", () => {
    expect(restarted([AGENT, BRAVO], restart)).toEqual({
      violations: [
        ["restart-follows-user", ROW, ALPHA],
        ["restart-follows-user", ROW, BRAVO],
      ],
      undone: [],
    });
  });

  test("a second process started while the first still runs is no restart", () => {
    expect(restarted([AGENT, BRAVO], [start("p2", 4)])).toEqual(none);
  });
});

describe("a refusal has a real cause: another writer, an earlier life or the stop's hand-back", () => {
  test("a refusal by an order no call in the log stored comes from an earlier life", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0)],
          log: [call(0, "p1", "unsubscribe", 1, [T], { status: 409, stored: 9_000 })],
          drained: false,
        })
      )
    ).toEqual(none);
  });

  test("a refusal by another process's write is counted as a cross-process undo", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0), start("p2", 0)],
          log: [
            call(0, "p2", "subscribe", 5, []),
            call(1, "p1", "unsubscribe", 3, [T], { status: 409, stored: 5 }),
          ],
          drained: false,
        })
      )
    ).toEqual({ violations: [], undone: [["refusal-has-cause", ROW, T]] });
  });

  test("a refusal by the process's own stop hand-back, which skips the queue, has a cause", () => {
    const handedBack = (stopped: readonly ScheduleEntry[]) =>
      found(
        observed({
          schedule: [start("p1", 0), ...stopped],
          log: [
            call(0, "p1", "subscribe", 1, [T]),
            call(1, "p1", "unsubscribe", 2, [T], { status: 409, stored: 3 }),
            call(2, "p1", "unsubscribe", 3, [ALPHA]),
          ],
          drained: false,
        })
      );
    expect({ atTheStop: handedBack([stop("p1", 2)]), noStop: handedBack([]) }).toEqual({
      atTheStop: none,
      noStop: { violations: [["refusal-has-cause", ROW, T]], undone: [] },
    });
  });

  test("a refusal by an earlier call of the same process means the order was not drawn from its scope", () => {
    expect(
      found(
        observed({
          schedule: [start("p1", 0)],
          log: [
            call(0, "p1", "subscribe", 5, []),
            call(1, "p1", "unsubscribe", 3, [T], { status: 409, stored: 5 }),
          ],
          drained: false,
        })
      )
    ).toEqual({ violations: [["refusal-has-cause", ROW, T]], undone: [] });
  });
});

describe("the explorer", () => {
  const toy = (): ExploreRun => {
    const log: Arrival[] = [];
    let raised = false;
    return {
      options: () => ["x", "y", "z"],
      play: async (id) => {
        if (id === "y") {
          raised = true;
          log.push(call(log.length, "p1", "subscribe", 5, []));
        }
        if (id === "x") {
          log.push(
            raised
              ? call(log.length, "p1", "unsubscribe", 3, [T], { status: 409, stored: 5 })
              : call(log.length, "p1", "unsubscribe", 1, [T])
          );
        }
      },
      observe: async (drained) =>
        observed({ schedule: [start("p1", 0)], log: [...log], quiet: drained, drained }),
      drain: async () => undefined,
      close: async () => undefined,
    };
  };

  test("walks every sequence to its depth, keeps the shortest violations and writes them as JSONL", async () => {
    const directory = mkdtempSync(join(tmpdir(), "harness-explore-"));
    const trace = join(directory, "violations.jsonl");
    try {
      const exploration = await explore({
        depth: 2,
        samples: 0,
        length: 0,
        seed: 1,
        trace,
        open: async () => toy(),
      });
      expect({
        played: exploration.played,
        found: Object.fromEntries(
          Object.entries(exploration.found).map(([invariant, { sequences, shortest }]) => [
            invariant,
            { sequences, shortest: shortest.map(({ sequence }) => sequence) },
          ])
        ),
        trace: readFileSync(trace, "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line).sequence),
      }).toEqual({
        played: 9,
        found: { "refusal-has-cause": { sequences: 1, shortest: [["y", "x"]] } },
        trace: [["y", "x"]],
      });
    } finally {
      rmSync(directory, { recursive: true, force: true });
    }
  });

  test("stops once a finding of the wanted class is kept", async () => {
    const exploration = await explore({
      depth: 2,
      samples: 50,
      length: 4,
      seed: 1,
      stopAt: ({ invariant }) => invariant === "refusal-has-cause",
      open: async () => toy(),
    });
    expect({ played: exploration.played, found: Object.keys(exploration.found) }).toEqual({
      played: 4,
      found: ["refusal-has-cause"],
    });
  });

  test("draws the same sampled sequences from the same seed, each at most its length long", async () => {
    const sampled = async () =>
      (await explore({ depth: 0, samples: 30, length: 3, seed: 7, open: async () => toy() })).found[
        "refusal-has-cause"
      ];
    const [first, second] = [await sampled(), await sampled()];
    expect({
      same: JSON.stringify(first) === JSON.stringify(second),
      kept: first?.shortest.length,
      longest: Math.max(...(first?.shortest ?? []).map(({ sequence }) => sequence.length)),
      sorted: (first?.shortest ?? []).every(
        ({ sequence }, index, all) =>
          index === 0 || all[index - 1].sequence.length <= sequence.length
      ),
    }).toEqual({ same: true, kept: 5, longest: 3, sorted: true });
  });
});
