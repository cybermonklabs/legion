import { expect, test } from "bun:test";
import { type Model, openModel } from "../../model";
import { belongingPeriods } from "../../model/session-spans";
import { readWork } from "../../model/work-sums";
import type { Evidence, Sources } from "../../sources/types";
import { migrations, refresh } from "./storage";
import { targetEdgeSql, targetWork } from "./target-work";

const H = 3_600_000;
const origin = Date.UTC(2026, 11, 16);
const span = { from: origin, to: origin + 48 * H, observedAt: origin + 48 * H };

// A membership whose only evidence is a claim lasts the claim; other evidence lasts the session.
type Tie = {
  issue: string;
  host: string;
  session: string;
  from: number;
  to: number | null;
  claim?: true;
  evidence?: Evidence[];
};
type Interval = { host: string; session: string; from: number; to: number; state: string };

function random(seed: number) {
  let state = seed >>> 0;
  return (lo: number, hi: number) => {
    state = (state + 0x6d2b79f5) >>> 0;
    let x = Math.imul(state ^ (state >>> 15), 1 | state);
    x = (x + Math.imul(x ^ (x >>> 7), 61 | x)) ^ x;
    return lo + Math.floor((((x ^ (x >>> 14)) >>> 0) / 4294967296) * (hi - lo));
  };
}

function sources(ties: Tie[], intervals: Interval[], experiments: Tie[] = []): Sources {
  const sessions = new Map<string, { host: string; sessionId: string }>();
  for (const { host, session } of [...ties, ...intervals, ...experiments])
    sessions.set(`${host}\u0000${session}`, { host, sessionId: session });
  return {
    async *issues() {
      for (const key of new Set(ties.map(({ issue }) => issue)))
        yield {
          key,
          project: key.split("-")[0] as string,
          title: null,
          status: null,
          ancestors: [],
        };
    },
    async *memberships() {
      for (const tie of ties)
        yield {
          issueKey: tie.issue,
          host: tie.host,
          sessionId: tie.session,
          title: null,
          role: null,
          startedAt: tie.from,
          endedAt: tie.to,
          evidence: tie.evidence ?? (tie.claim ? ["claim"] : ["title"]),
        };
    },
    async *experiments() {
      for (const tie of experiments)
        yield {
          experimentId: tie.issue,
          host: tie.host,
          sessionId: tie.session,
          title: null,
          role: null,
          startedAt: tie.from,
          endedAt: tie.to,
          evidence: tie.claim ? ("trial_folder" as const) : ("experiment_path" as const),
        };
    },
    async *activity() {
      for (const { host, sessionId } of sessions.values())
        yield { host, sessionId, at: origin + H, count: 1 };
    },
    async *intervals() {
      for (const { host, sessionId } of sessions.values()) {
        const own = intervals.filter((i) => i.host === host && i.session === sessionId);
        if (own.length === 0) continue;
        yield {
          host,
          sessionId,
          classified: {
            from: Math.min(...own.map((i) => i.from)),
            to: Math.max(...own.map((i) => i.to)),
          },
          intervals: own.map((i) => ({
            from: i.from,
            to: i.to,
            state: i.state,
            classifier: "c1",
            revision: "1",
          })),
        };
      }
    },
    async *intervalRevisions() {
      for (const { host, sessionId } of sessions.values())
        yield { host, sessionId, revision: "1", certified: true };
    },
    async *markers() {},
    async coverage() {
      return [...new Set([...sessions.values()].map(({ host }) => host))].map((host) => ({
        source: "transcripts",
        host,
        through: span.to,
        state: "complete" as const,
        detail: null,
      }));
    },
    async transcript() {
      return [];
    },
  };
}

async function publish(data: Sources) {
  const model = openModel(":memory:", migrations);
  const { id } = await model.refresh(data, span, new AbortController().signal, refresh());
  return { model, id };
}

// The same rule read at query time, with periods merged by SQL window functions instead of at publish.
function live(
  model: Model,
  members: string,
  from: number,
  to: number,
  kind: "issue" | "experiment" = "issue"
) {
  return readWork(
    model.db,
    `WITH RECURSIVE population AS (SELECT rowKey, host, session_id, from_at, to_at
      FROM (${belongingPeriods(model.db, model.current()?.id ?? "", members, kind)}))`,
    { from, to }
  );
}
const evidenceKinds: Evidence[][] = [["claim"], ["title"], ["title", "claim"], ["folder"]];

test("prepared target sums equal the query-time read for random memberships and windows", async () => {
  for (const seed of [1, 2, 3, 4]) {
    const draw = random(seed);
    const ties: Tie[] = [];
    const trials: Tie[] = [];
    const intervals: Interval[] = [];
    for (let s = 0; s < 14; s++) {
      const host = `host-${s % 3}`;
      const session = `session-${s}`;
      // Some intervals end exactly at the generation end, which is on an hour.
      for (let n = draw(1, 25); n > 0; n--) {
        const from = origin + draw(-2 * H, 46 * H);
        intervals.push({
          host,
          session,
          from,
          to: draw(0, 5) === 0 ? span.to : from + draw(1, 4 * H),
          state: ["model", "tool"][draw(0, 2)] as string,
        });
      }
      // A session links to one or two issues, sometimes two of one project with the same start.
      const start = origin + draw(-4 * H, 30 * H);
      const sameStart = draw(0, 3) === 0;
      for (const issue of draw(0, 3) === 0
        ? ["DEMO-1", "DEMO-2"]
        : [["DEMO-1", "DEMO-2", "OTHER-1"][draw(0, 3)] as string]) {
        const from = sameStart ? start : origin + draw(-4 * H, 30 * H);
        ties.push({
          issue,
          host,
          session,
          from,
          to: draw(0, 3) === 0 ? null : from + draw(1, 20 * H),
          evidence: evidenceKinds[draw(0, evidenceKinds.length)],
        });
      }
      // Some sessions are also trial runs; a legacy record has only a start.
      if (draw(0, 3) === 0) {
        const legacy = draw(0, 2) === 0;
        const from = origin + draw(-4 * H, 40 * H);
        trials.push({
          issue: ["trial-a", "trial-b"][draw(0, 2)] as string,
          host,
          session,
          from,
          to: legacy ? null : from + draw(1, 4 * H),
          ...(legacy && { claim: true as const }),
        });
      }
    }
    const { model, id } = await publish(sources(ties, intervals, trials));
    try {
      let compared = 0;
      for (let n = 0; n < 40; n++) {
        const from = draw(0, 4) === 0 ? origin + draw(0, 40) * H : origin + draw(0, 40 * H);
        const to =
          draw(0, 4) === 0
            ? Math.min(span.to, Math.ceil((from + 1) / H) * H + draw(0, 8) * H)
            : from + draw(1, 12 * H);
        const issues = targetWork(model.db, id, "issue", ["DEMO-1", "DEMO-2", "OTHER-1"], from, to);
        expect(issues).toEqual(
          live(model, "SELECT *, issue_key AS rowKey FROM memberships", from, to)
        );
        const experiments = targetWork(
          model.db,
          id,
          "experiment",
          ["trial-a", "trial-b"],
          from,
          to
        );
        expect(experiments).toEqual(
          live(
            model,
            "SELECT *, experiment_id AS rowKey FROM experiment_memberships",
            from,
            to,
            "experiment"
          )
        );
        for (const [kind, target, filter] of [
          ["project", "DEMO", "i.project = 'DEMO'"],
          ["all", "", "1"],
        ] as const) {
          const expected = live(
            model,
            `SELECT m.*, '${target}' AS rowKey FROM memberships m JOIN issues i USING (issue_key)
            WHERE ${filter}`,
            from,
            to
          );
          expect(targetWork(model.db, id, kind, [target], from, to)).toEqual(expected);
          compared += expected.length;
        }
        compared += (issues?.length ?? 0) + (experiments?.length ?? 0);
      }
      expect(compared).toBeGreaterThan(100);
    } finally {
      model.close();
    }
  }
});

// Fails if SQLite reads every tie of a kind before it filters by hour or by target.
test("the edge read seeks the hour's rows for a project and the targets' ties for issues", async () => {
  const { model } = await publish(sources([], []));
  try {
    const plan = (kind: "issue" | "project" | "all" | "experiment") =>
      model.db
        .query<{ detail: string }, [number, number, number, string, string]>(
          `EXPLAIN QUERY PLAN ${targetEdgeSql(kind)}`
        )
        .all(0, 1, 0, kind, "[]")
        .map(({ detail }) => detail);
    const retainedHistoryPlan = [
      expect.stringMatching(/^SEARCH h USING PRIMARY KEY \(host=\? AND session_id=\?\) LEFT-JOIN$/),
      expect.stringMatching(/^SCALAR SUBQUERY \d+$/),
      "SCAN generation",
    ];
    for (const kind of ["project", "all"] as const)
      expect(plan(kind)).toEqual([
        expect.stringMatching(/^SEARCH w USING INDEX work_hours_hour \(hour=\?\)$/),
        expect.stringMatching(
          /^SEARCH t USING INDEX timeline_ties_session \(kind=\? AND host=\? AND session_id=\?/
        ),
        ...retainedHistoryPlan,
      ]);
    for (const kind of ["issue", "experiment"] as const)
      expect(plan(kind)).toEqual([
        expect.stringMatching(/^SCAN k/),
        expect.stringMatching(/^SEARCH t USING PRIMARY KEY \(kind=\? AND target=\?/),
        ...retainedHistoryPlan,
        expect.stringMatching(/^SEARCH w USING .*\((?=.*hour=\?)(?=.*host=\?)(?=.*session_id=\?)/),
      ]);
  } finally {
    model.close();
  }
});

test("a session that joins an issue mid-window by claim counts only its member time", async () => {
  const host = "host-a";
  const intervals = [
    { host, session: "joiner", from: origin, to: origin + 10 * H, state: "model" },
    { host, session: "titled", from: origin, to: origin + 10 * H, state: "model" },
  ];
  const joinAt = origin + 3 * H + 17 * 60_000;
  const { model, id } = await publish(
    sources(
      [
        { issue: "DEMO-1", host, session: "joiner", from: joinAt, to: null, claim: true },
        // Title evidence lasts the session, so its recorded start does not clip it.
        { issue: "DEMO-2", host, session: "titled", from: joinAt, to: null },
      ],
      intervals
    )
  );
  try {
    expect(targetWork(model.db, id, "issue", ["DEMO-1", "DEMO-2"], origin, origin + 8 * H)).toEqual(
      [
        { rowKey: "DEMO-1", state: "model", classifier: "c1", ms: origin + 8 * H - joinAt },
        { rowKey: "DEMO-2", state: "model", classifier: "c1", ms: 8 * H },
      ]
    );
    // The claim began before this window, so the window bound clips the joiner instead.
    expect(targetWork(model.db, id, "all", [""], joinAt + 60_000, origin + 5 * H + 5)).toEqual([
      {
        rowKey: "",
        state: "model",
        classifier: "c1",
        ms: 2 * (origin + 5 * H + 5 - (joinAt + 60_000)),
      },
    ]);
  } finally {
    model.close();
  }
});

test("a tie that ends on an hour keeps its last whole hour", async () => {
  const host = "host-a";
  const claimEnd = origin + 46 * H;
  const { model, id } = await publish(
    sources(
      [
        { issue: "DEMO-1", host, session: "to-cut", from: origin, to: null },
        {
          issue: "DEMO-2",
          host,
          session: "claim",
          from: origin + 40 * H + 5 * 60_000,
          to: claimEnd,
          claim: true,
        },
      ],
      [
        { host, session: "to-cut", from: origin + 44 * H + 5, to: span.to, state: "model" },
        { host, session: "claim", from: origin + 38 * H, to: span.to, state: "tool" },
      ]
    )
  );
  try {
    for (const from of [origin + 40 * H, origin + 40 * H + 7]) {
      expect(targetWork(model.db, id, "issue", ["DEMO-1", "DEMO-2"], from, span.to)).toEqual([
        { rowKey: "DEMO-1", state: "model", classifier: "c1", ms: span.to - (origin + 44 * H + 5) },
        {
          rowKey: "DEMO-2",
          state: "tool",
          classifier: "c1",
          ms: claimEnd - Math.max(from, origin + 40 * H + 5 * 60_000),
        },
      ]);
    }
  } finally {
    model.close();
  }
});

test("title evidence counts the whole session, and experiments count too", async () => {
  const host = "host-a";
  const intervals = [
    { host, session: "whole", from: origin + 30 * 60_000, to: origin + 30 * H, state: "model" },
    { host, session: "trial", from: origin + H, to: origin + 2 * H + 5, state: "tool" },
  ];
  const { model, id } = await publish(
    sources([{ issue: "DEMO-1", host, session: "whole", from: origin - H, to: null }], intervals, [
      { issue: "trial-one", host, session: "trial", from: origin, to: null },
    ])
  );
  try {
    const from = origin + 7 * 60_000;
    const to = origin + 25 * H + 13;
    expect(targetWork(model.db, id, "issue", ["DEMO-1"], from, to)).toEqual([
      { rowKey: "DEMO-1", state: "model", classifier: "c1", ms: to - (origin + 30 * 60_000) },
    ]);
    expect(targetWork(model.db, id, "experiment", ["trial-one"], origin, origin + 3 * H)).toEqual([
      { rowKey: "trial-one", state: "tool", classifier: "c1", ms: H + 5 },
    ]);
    expect(
      targetWork(model.db, "another-generation", "issue", ["DEMO-1"], from, to)
    ).toBeUndefined();
  } finally {
    model.close();
  }
});
