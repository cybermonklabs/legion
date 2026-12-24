import { expect, test } from "bun:test";
import { openModel } from "../../model";
import { readWork } from "../../model/work-sums";
import type { Sources } from "../../sources/types";
import { migrations, refresh } from "./storage";
import { targetWork, tiedFrom, tiedTo } from "./target-work";

const H = 3_600_000;
const origin = Date.UTC(2026, 11, 16);
const span = { from: origin, to: origin + 48 * H, observedAt: origin + 48 * H };

// A tie from a claim alone lasts the claim; any other evidence ties the whole session.
type Tie = {
  issue: string;
  host: string;
  session: string;
  from: number;
  to: number | null;
  claim?: true;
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
          evidence: tie.claim ? ["claim"] : ["title"],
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
          evidence: "experiment_path" as const,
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

// The same rule read through each session's tied periods, an independent path.
function live(model: ReturnType<typeof openModel>, population: string, from: number, to: number) {
  return readWork(model.db, `WITH RECURSIVE population AS (${population})`, { from, to });
}

test("prepared target sums equal the tied-period read for random ties and windows", async () => {
  for (const seed of [1, 2, 3]) {
    const draw = random(seed);
    const ties: Tie[] = [];
    const intervals: Interval[] = [];
    for (let s = 0; s < 12; s++) {
      const host = `host-${s % 3}`;
      const session = `session-${s}`;
      for (let n = draw(1, 25); n > 0; n--) {
        const from = origin + draw(-2 * H, 46 * H);
        intervals.push({
          host,
          session,
          from,
          to: from + draw(1, 4 * H),
          state: ["model", "tool"][draw(0, 2)] as string,
        });
      }
      // A session ties to one or two issues, some for part of its life, some open-ended.
      for (const issue of draw(0, 3) === 0
        ? ["DEMO-1", "DEMO-2"]
        : [["DEMO-1", "DEMO-2", "OTHER-1"][draw(0, 3)] as string]) {
        const from = origin + draw(-4 * H, 30 * H);
        ties.push({
          issue,
          host,
          session,
          from,
          to: draw(0, 3) === 0 ? null : from + draw(1, 20 * H),
          ...(draw(0, 2) === 0 && { claim: true as const }),
        });
      }
    }
    const { model, id } = await publish(sources(ties, intervals));
    try {
      let compared = 0;
      for (let n = 0; n < 40; n++) {
        const from = draw(0, 4) === 0 ? origin + draw(0, 40) * H : origin + draw(0, 40 * H);
        const to =
          draw(0, 4) === 0
            ? Math.ceil((from + 1) / H) * H + draw(0, 8) * H
            : from + draw(1, 12 * H);
        const issues = targetWork(model.db, id, "issue", ["DEMO-1", "DEMO-2", "OTHER-1"], from, to);
        expect(issues).toEqual(
          live(
            model,
            `SELECT m.issue_key AS rowKey, m.host, m.session_id, ${tiedFrom("m")} AS from_at,
              ${tiedTo("m")} AS to_at FROM memberships m`,
            from,
            to
          )
        );
        for (const [kind, target, filter] of [
          ["project", "DEMO", "i.project = 'DEMO'"],
          ["all", "", "1"],
        ] as const) {
          const expected = live(
            model,
            `SELECT '${target}' AS rowKey, m.host, m.session_id, ${tiedFrom("m")} AS from_at,
              ${tiedTo("m")} AS to_at
            FROM memberships m JOIN issues i USING (issue_key) WHERE ${filter}`,
            from,
            to
          );
          expect(targetWork(model.db, id, kind, [target], from, to)).toEqual(expected);
          compared += expected.length;
        }
        compared += issues?.length ?? 0;
      }
      expect(compared).toBeGreaterThan(100);
    } finally {
      model.close();
    }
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
        // A title tie has no dated period, so its recorded start does not clip the session.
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

test("an undated tie that spans the session gives today's total, and experiments count too", async () => {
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
    expect(targetWork(model.db, id, "issue", ["DEMO-1"], from, to)).toEqual(
      live(
        model,
        "SELECT 'DEMO-1' AS rowKey, 'host-a' AS host, 'whole' AS session_id, NULL AS from_at, NULL AS to_at",
        from,
        to
      )
    );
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
