import { expect, test } from "bun:test";
import {
  rolesSchema,
  sessionsSchema,
  summarySchema,
  timelineSchema,
  workTimeClassification,
} from "../../../shared/timeline";
import { createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import { type Model, migrate, openModel } from "../../model";
import { createSources } from "../../sources";
import { queries } from "../../sources/queries";
import { storeAnswer } from "../../sources/store.fixture";
import type { Evidence, ReadCut, Sources } from "../../sources/types";
import { migrations, refresh, routes } from "./index";
import { timelineBucketMs } from "./prepared-density";
import { preparedTargets } from "./target-work";

const H = 3_600_000;
const M = 60_000;
const t0 = Date.UTC(2026, 11, 20);
// Start of the rolling day that ends at the cut.
const W = t0 + 24 * H;
const cut = { from: t0, to: t0 + 48 * H, observedAt: t0 + 48 * H };
const host = "h";

type Link = {
  issue: string;
  evidence: Evidence[];
  role: string | null;
  startedAt: number;
  endedAt: number | null;
  // The store's claim periods. Its root claim row keeps the session's span
  // in `startedAt` and `endedAt`.
  claimPeriods?: [number, number | null][];
};
type Session = {
  id: string;
  links?: Link[];
  experiment?: {
    id: string;
    evidence: "experiment_path" | "trial_folder";
    startedAt: number;
    endedAt: number | null;
  };
  span: [number, number];
  activity: number[];
  intervals: { from: number; to: number; state: string }[];
  certified: boolean;
};

// The intervals of each certified session cover its transcript span, so no time is outside the
// classifier. Each stored membership span is the copy the store keeps, not when the session ran.
const sessions: Session[] = [
  {
    id: "stale",
    links: [
      { issue: "DEMO-1", evidence: ["title"], role: "lead", startedAt: t0, endedAt: t0 + 2 * H },
    ],
    span: [t0, W + 10 * H],
    activity: [W + H, W + 5 * H],
    intervals: [{ from: t0, to: W + 10 * H, state: "model" }],
    certified: true,
  },
  {
    id: "claimer",
    links: [
      {
        issue: "DEMO-1",
        evidence: ["claim"],
        role: "worker",
        startedAt: W + 2 * H + 17 * M,
        endedAt: W + 6 * H,
      },
    ],
    span: [t0, W + 20 * H],
    activity: [W + H, W + 3 * H, W + 7 * H],
    intervals: [{ from: t0, to: W + 20 * H, state: "tool" }],
    certified: true,
  },
  {
    id: "mixed",
    links: [
      {
        issue: "DEMO-2",
        evidence: ["title", "claim"],
        role: "worker",
        startedAt: W + 10 * H,
        endedAt: W + 11 * H,
      },
    ],
    span: [W + 4 * H, W + 14 * H],
    activity: [W + 4 * H + M, W + 12 * H],
    intervals: [{ from: W + 4 * H, to: W + 14 * H, state: "model" }],
    certified: true,
  },
  {
    // One session in two issues of one project, with the same recorded start.
    id: "shared",
    links: [
      { issue: "DEMO-1", evidence: ["title"], role: "lead", startedAt: W + H, endedAt: null },
      { issue: "DEMO-2", evidence: ["parent"], role: "reviewer", startedAt: W + H, endedAt: null },
    ],
    span: [W + H, W + 8 * H + 30 * M],
    activity: [W + H + 5 * M, W + 8 * H],
    intervals: [
      { from: W + H, to: W + 8 * H, state: "model" },
      { from: W + 8 * H, to: W + 8 * H + 30 * M, state: "stalled" },
    ],
    certified: true,
  },
  {
    // Two separate claims in two issues of one project; its two points share a 9-minute bucket.
    id: "two-claims",
    links: [
      {
        issue: "DEMO-2",
        evidence: ["claim"],
        role: "worker",
        startedAt: W + 14 * H,
        endedAt: W + 14 * H + 2 * M,
      },
      {
        issue: "DEMO-3",
        evidence: ["claim"],
        role: "worker",
        startedAt: W + 14 * H + 4 * M,
        endedAt: W + 14 * H + 6 * M,
      },
    ],
    span: [W + 13 * H, W + 16 * H],
    activity: [W + 14 * H + M, W + 14 * H + 5 * M],
    intervals: [{ from: W + 13 * H, to: W + 16 * H, state: "tool" }],
    certified: true,
  },
  {
    // Not certified. Its activity continues after its transcript span.
    id: "waiting",
    links: [
      { issue: "DEMO-3", evidence: ["title"], role: "worker", startedAt: t0, endedAt: t0 + H },
    ],
    span: [t0, W + H],
    activity: [W + 2 * H],
    intervals: [{ from: t0, to: W + H, state: "model" }],
    certified: false,
  },
  {
    // Not certified, and no activity point: the host receipt still counts it.
    id: "silent",
    links: [
      { issue: "DEMO-3", evidence: ["title"], role: "worker", startedAt: t0, endedAt: t0 + H },
    ],
    span: [W + H, W + 4 * H],
    activity: [],
    intervals: [],
    certified: false,
  },
  {
    // A claim with no release lasts to the end of the session.
    id: "open-claim",
    links: [
      { issue: "DEMO-3", evidence: ["claim"], role: "worker", startedAt: W + 5 * H, endedAt: null },
    ],
    span: [t0, W + 12 * H],
    activity: [W + 3 * H, W + 6 * H],
    intervals: [{ from: t0, to: W + 12 * H, state: "tool" }],
    certified: true,
  },
  {
    // Folder evidence with a claim lasts the whole session, not the claim.
    id: "folder-claim",
    links: [
      {
        issue: "DEMO-1",
        evidence: ["folder", "claim"],
        role: "reviewer",
        startedAt: W + H,
        endedAt: W + 2 * H,
      },
    ],
    span: [W, W + 9 * H],
    activity: [W + 30 * M, W + 8 * H],
    intervals: [{ from: W, to: W + 9 * H, state: "model" }],
    certified: true,
  },
  {
    // A root claim row in the store's shape: the session's span in startedAt and endedAt, and
    // three claims, two of which start at the same time and overlap.
    id: "store-claims",
    links: [
      {
        issue: "DEMO-2",
        evidence: ["claim"],
        role: "worker",
        startedAt: W + H,
        endedAt: W + 9 * H,
        claimPeriods: [
          [W + 2 * H, W + 3 * H],
          [W + 2 * H, W + 4 * H],
          [W + 6 * H, null],
        ],
      },
    ],
    span: [W + H, W + 9 * H],
    activity: [W + H + M, W + 2 * H + M, W + 5 * H, W + 7 * H],
    intervals: [{ from: W + H, to: W + 9 * H, state: "model" }],
    certified: true,
  },
  {
    id: "other",
    links: [
      {
        issue: "OTHER-1",
        evidence: ["folder"],
        role: null,
        startedAt: W + 20 * H,
        endedAt: W + 22 * H,
      },
    ],
    span: [W + 20 * H, W + 22 * H],
    activity: [W + 20 * H + M],
    intervals: [{ from: W + 20 * H, to: W + 22 * H, state: "model" }],
    certified: true,
  },
  {
    // A legacy trial record has only a start, before the window.
    id: "legacy",
    experiment: {
      id: "trial-legacy",
      evidence: "trial_folder",
      startedAt: W - 10 * H,
      endedAt: null,
    },
    span: [W - 10 * H, W + 5 * H],
    activity: [W + H],
    intervals: [{ from: W - 10 * H, to: W + 5 * H, state: "tool" }],
    certified: true,
  },
  {
    id: "modern",
    experiment: {
      id: "trial-modern",
      evidence: "experiment_path",
      startedAt: W + H,
      endedAt: W + 2 * H,
    },
    span: [W + H, W + 6 * H],
    activity: [W + 3 * H],
    intervals: [{ from: W + H, to: W + 6 * H, state: "model" }],
    certified: true,
  },
];
const issues = [
  ["DEMO-1", "DEMO"],
  ["DEMO-2", "DEMO"],
  ["DEMO-3", "DEMO"],
  ["OTHER-1", "OTHER"],
] as const;

function fixture(): Sources {
  return {
    async *issues() {
      for (const [key, project] of issues)
        yield { key, project, title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const session of sessions)
        for (const link of session.links ?? [])
          yield {
            issueKey: link.issue,
            host,
            sessionId: session.id,
            title: null,
            role: link.role,
            startedAt: link.startedAt,
            endedAt: link.endedAt,
            evidence: link.evidence,
            claimPeriods: link.claimPeriods?.map(([from, to]) => ({ from, to })),
          };
    },
    async *experiments() {
      for (const { id, experiment } of sessions)
        if (experiment)
          yield {
            experimentId: experiment.id,
            host,
            sessionId: id,
            title: null,
            role: null,
            startedAt: experiment.startedAt,
            endedAt: experiment.endedAt,
            evidence: experiment.evidence,
          };
    },
    async *activity() {
      for (const session of sessions)
        for (const at of session.activity) yield { host, sessionId: session.id, at, count: 1 };
    },
    async *transcriptSpans() {
      for (const session of sessions)
        yield { host, sessionId: session.id, from: session.span[0], to: session.span[1] };
    },
    async *intervalRevisions() {
      for (const session of sessions)
        yield { host, sessionId: session.id, revision: "1", certified: session.certified };
    },
    async *intervals() {
      for (const session of sessions)
        yield {
          host,
          sessionId: session.id,
          classified: { from: session.span[0], to: session.span[1] },
          intervals: session.intervals.map((i) => ({ ...i, classifier: "c1", revision: "1" })),
        };
    },
    async *markers() {},
    async coverage() {
      return ["transcripts", "intervals"].map((source) => ({
        source,
        host,
        through: cut.to,
        state: "complete" as const,
        detail: null,
      }));
    },
    async transcript() {
      return [];
    },
  };
}

// The rule, written again from its statement, as the oracle.
type Period = [number, number];
function observed(session: Session): Period | null {
  // A transcript span ends at its last event, so the session is seen until just after it.
  let [lo, hi] = [session.span[0], session.span[1] + 1];
  for (const at of session.activity) [lo, hi] = [Math.min(lo, at), Math.max(hi, at + 1)];
  if (session.certified)
    for (const i of session.intervals) [lo, hi] = [Math.min(lo, i.from), Math.max(hi, i.to)];
  [lo, hi] = [Math.max(lo, cut.from), Math.min(hi, cut.to)];
  return hi > lo ? [lo, hi] : null;
}
function belongs(
  session: Session,
  link: Pick<Link, "evidence" | "startedAt" | "endedAt" | "claimPeriods">
): Period[] {
  const span = observed(session);
  if (!span) return [];
  if (link.evidence.length !== 1 || link.evidence[0] !== "claim") return [span];
  const claims = link.claimPeriods ?? [[link.startedAt, link.endedAt]];
  return union(
    claims.map(
      ([from, to]): Period => [
        Math.max(span[0], from),
        Math.min(span[1], to ?? Number.POSITIVE_INFINITY),
      ]
    )
  ).filter(([a, b]) => b > a);
}
function union(periods: Period[]): Period[] {
  const merged: Period[] = [];
  for (const [a, b] of [...periods].sort((x, y) => x[0] - y[0])) {
    const last = merged.at(-1);
    if (last && a <= last[1]) last[1] = Math.max(last[1], b);
    else merged.push([a, b]);
  }
  return merged;
}
type Row = Map<Session, Period[]>;
function row(pick: (session: Session, link: Link) => boolean): Row {
  const result: Row = new Map();
  for (const session of sessions)
    for (const link of session.links ?? []) {
      const periods = pick(session, link) ? belongs(session, link) : [];
      if (periods.length > 0) result.set(session, [...(result.get(session) ?? []), ...periods]);
    }
  return result;
}
function experimentRow(ids: string[]): Row {
  const result: Row = new Map();
  for (const session of sessions) {
    const periods =
      session.experiment && ids.includes(session.experiment.id)
        ? belongs(session, {
            evidence: [session.experiment.evidence as Evidence],
            startedAt: session.experiment.startedAt,
            endedAt: session.experiment.endedAt,
          })
        : [];
    if (periods.length > 0) result.set(session, periods);
  }
  return result;
}
type Window = { from: number; to: number };
function clipped(periods: Period[], { from, to }: Window): Period[] {
  return union(periods)
    .map(([a, b]): Period => [Math.max(a, from), Math.min(b, to)])
    .filter(([a, b]) => b > a);
}
function work(session: Session, periods: Period[], window: Window) {
  const ms = new Map<string, number>();
  if (!session.certified) return ms;
  for (const [a, b] of clipped(periods, window))
    for (const i of session.intervals) {
      const overlap = Math.min(b, i.to) - Math.max(a, i.from);
      if (overlap > 0) ms.set(i.state, (ms.get(i.state) ?? 0) + overlap);
    }
  return ms;
}
function expected(target: Row, window: Window) {
  const bucket = timelineBucketMs(window.from, window.to);
  const buckets = Array<number>(Math.ceil((window.to - window.from) / bucket)).fill(0);
  const time = new Map<string, number>();
  let count = 0;
  let partial = 0;
  for (const [session, periods] of target) {
    const inside = clipped(periods, window);
    if (inside.length === 0) continue;
    count++;
    if (!session.certified) partial++;
    for (const [state, ms] of work(session, periods, window))
      time.set(state, (time.get(state) ?? 0) + ms);
    const seen = new Set<number>();
    for (const at of session.activity)
      if (inside.some(([a, b]) => at >= a && at < b))
        seen.add(Math.floor((at - window.from) / bucket));
    for (const index of seen) buckets[index] = (buckets[index] ?? 0) + 1;
  }
  return {
    sessions: count,
    partialWorkSessions: partial,
    timeByState: time.size === 0 ? null : Object.fromEntries([...time].sort()),
    buckets,
  };
}
// Work and sessions that a total counts once but its issue rows count once per issue.
function overlap(rows: Row[], window: Window) {
  const time = new Map<string, number>();
  let count = 0;
  for (const session of sessions) {
    const own = rows.map((r) => r.get(session) ?? []).filter((p) => clipped(p, window).length > 0);
    if (own.length < 2) continue;
    count += own.length - 1;
    for (const periods of own)
      for (const [state, ms] of work(session, periods, window))
        time.set(state, (time.get(state) ?? 0) + ms);
    for (const [state, ms] of work(session, own.flat(), window))
      time.set(state, (time.get(state) ?? 0) - ms);
  }
  return { sessions: count, time };
}

type Measures = {
  sessions: number;
  partialWorkSessions: number;
  timeByState: Record<string, number> | null;
  buckets: number[];
};
type WireMeasures = Omit<Measures, "sessions" | "partialWorkSessions"> & {
  sessions: number | null;
  partialWorkSessions: number | null;
};
const measured = ({ sessions, partialWorkSessions, timeByState, buckets }: WireMeasures) => ({
  sessions: sessions ?? expect.unreachable("The fixture must prove its membership count."),
  partialWorkSessions:
    partialWorkSessions ?? expect.unreachable("The fixture must prove its work cohort."),
  timeByState: timeByState === null ? null : Object.fromEntries(Object.entries(timeByState).sort()),
  buckets,
});
function sum(reported: WireMeasures[]): Measures {
  const rows = reported.map(measured);
  const time = new Map<string, number>();
  for (const { timeByState } of rows)
    for (const [state, ms] of Object.entries(timeByState ?? {}))
      time.set(state, (time.get(state) ?? 0) + ms);
  return {
    sessions: rows.reduce((total, r) => total + r.sessions, 0),
    partialWorkSessions: rows.reduce((total, r) => total + r.partialWorkSessions, 0),
    timeByState: time.size === 0 ? null : Object.fromEntries(time),
    buckets: (rows[0]?.buckets ?? []).map((_, i) =>
      rows.reduce((total, r) => total + (r.buckets[i] ?? 0), 0)
    ),
  };
}

const header = { "Tailscale-User-Login": "operator@example.com" };
const day = { query: "hours=24", window: { from: W, to: cut.to } };
const shifted = {
  query: `from=${new Date(W + 37 * M + 13_000).toISOString()}&to=${new Date(W + 23 * H + 5 * M).toISOString()}`,
  window: { from: W + 37 * M + 13_000, to: W + 23 * H + 5 * M },
};

async function published(sources = fixture()) {
  const model = openModel(":memory:", migrations);
  const generation = await model.refresh(sources, cut, new AbortController().signal, refresh());
  // These arithmetic comparisons use a proved issue and experiment cohort.
  proveMembership(model, cut.to);
  const handle = createHandler(routes({ model, sources }));
  const get = async (path: string, query: string, status = 200) => {
    const response = await handle(
      new Request(`http://localhost/api/${path}?${query}`, { headers: header })
    );
    expect(response.status).toBe(status);
    return response.json();
  };
  // Each row of the Timeline with its roles, and each role with its sessions.
  async function read(scope: string, window: string) {
    const timeline = timelineSchema.parse(await get("timeline", `${scope}&${window}`));
    const experiments = scope.startsWith("experiment=");
    const rows = await Promise.all(
      [
        ...timeline.issues.rows.map((r) => r.key),
        ...(timeline.experiments?.rows ?? []).map((r) => r.id),
      ].map(async (key) => {
        const detail = `${scope}&${window}&${experiments ? "experimentId" : "issue"}=${key}&generation=${generation.id}`;
        const { roles, receipt } = rolesSchema.parse(await get("timeline/roles", detail));
        return {
          key,
          receipt,
          roles: await Promise.all(
            roles.rows.map(async (role) => ({
              role,
              sessions: sessionsSchema.parse(
                await get("timeline/sessions", `${detail}&role=${encodeURIComponent(role.role)}`)
              ).sessions.rows,
            }))
          ),
        };
      })
    );
    return { timeline, rows };
  }
  return { model, read, get };
}

const project = (name: string) => (_: Session, link: Link) => link.issue.startsWith(`${name}-`);
const issue = (key: string) => (_: Session, link: Link) => link.issue === key;

test.each([day, shifted])(
  "an issue row equals the sum of its roles and of its sessions, and the rule, in $query",
  async ({ query, window }) => {
    const { model, read } = await published();
    try {
      const { timeline, rows } = await read("project=DEMO", query);
      expect(timeline.issues.rows.map(({ key }) => key).sort()).toEqual([
        "DEMO-1",
        "DEMO-2",
        "DEMO-3",
      ]);
      for (const issueRow of timeline.issues.rows) {
        const detail = rows.find(({ key }) => key === issueRow.key);
        expect(measured(issueRow)).toEqual(expected(row(issue(issueRow.key)), window));
        expect(measured(sum(detail?.roles.map(({ role }) => role) ?? []))).toEqual(
          measured(issueRow)
        );
        for (const { role, sessions: rowsOfRole } of detail?.roles ?? [])
          expect(measured(sum(rowsOfRole.map((s) => ({ ...s, sessions: 1 }))))).toEqual(
            measured(role)
          );
      }
    } finally {
      model.close();
    }
  }
);

test.each([day, shifted])(
  "a total equals its issue rows minus the work of sessions in more than one, in $query",
  async ({ query, window }) => {
    const { model, read } = await published();
    try {
      for (const [scope, keys, target] of [
        ["project=DEMO", ["DEMO-1", "DEMO-2", "DEMO-3"], row(project("DEMO"))],
        [
          "root=DEMO-1&related=DEMO-2",
          ["DEMO-1", "DEMO-2"],
          row((_, link) => ["DEMO-1", "DEMO-2"].includes(link.issue)),
        ],
        ["scope=all", ["DEMO-1", "DEMO-2", "DEMO-3", "OTHER-1"], row(() => true)],
      ] as const) {
        const { timeline } = await read(scope, query);
        const { totals, density } = timeline;
        const issueRows = keys.map((key) => {
          const found = timeline.issues.rows.find((r) => r.key === key);
          if (!found) throw new Error(`No row for ${key}`);
          return found;
        });
        const shared = overlap(
          keys.map((key) => row(issue(key))),
          window
        );
        const sumOfRows = sum(issueRows);
        const time = new Map(Object.entries(sumOfRows.timeByState ?? {}));
        for (const [state, ms] of shared.time) time.set(state, (time.get(state) ?? 0) - ms);
        expect(totals.sessions).toBe(sumOfRows.sessions - shared.sessions);
        expect(Object.fromEntries([...time].filter(([, ms]) => ms !== 0).sort())).toEqual(
          Object.fromEntries(Object.entries(totals.timeByState ?? {}).sort())
        );
        expect(measured({ ...totals, buckets: density })).toEqual(expected(target, window));
      }
      expect(
        overlap([row(issue("DEMO-1")), row(issue("DEMO-2")), row(issue("DEMO-3"))], window).sessions
      ).toBe(2);
    } finally {
      model.close();
    }
  }
);

// Fails if a session row shows the stored membership start or end, which can end before the
// session's recorded activity.
test("each session row shows the session's recorded span in the generation", async () => {
  const { model, read } = await published();
  try {
    const { rows } = await read("project=DEMO", day.query);
    const shown = rows.flatMap(({ roles }) =>
      roles.flatMap(({ sessions: listed }) =>
        listed.map(({ sessionId, startedAt, endedAt }) => [sessionId, startedAt, endedAt])
      )
    );
    expect(shown.length).toBeGreaterThan(5);
    for (const [sessionId, startedAt, endedAt] of shown) {
      const span = observed(sessions.find(({ id }) => id === sessionId) as Session);
      expect([sessionId, startedAt, endedAt]).toEqual([
        sessionId,
        new Date(span?.[0] ?? 0).toISOString(),
        new Date(span?.[1] ?? 0).toISOString(),
      ]);
    }
  } finally {
    model.close();
  }
});

test("a session whose stored span ended before its activity counts that activity everywhere", async () => {
  const { model, read } = await published();
  try {
    const { timeline, rows } = await read("root=DEMO-1&related=DEMO-3", day.query);
    const demo1 = timeline.issues.rows.find(({ key }) => key === "DEMO-1");
    expect(demo1?.sessions).toBe(4);
    expect(demo1?.timeByState?.model).toBeGreaterThanOrEqual(10 * H);
    const lead = rows
      .find(({ key }) => key === "DEMO-1")
      ?.roles.find(({ role }) => role.role === "lead");
    expect(lead?.sessions.map(({ sessionId }) => sessionId).sort()).toEqual(["shared", "stale"]);
    // The uncertified sessions count in the host receipt of their issue and their scope, also the
    // one with no activity point in the window.
    const waiting = "2 sessions waiting for the classifier.";
    const intervalsOf = (
      coverage: { source: string; host: string | null; detail: string | null }[]
    ) =>
      coverage.find(({ source, host: on }) => source === "intervals" && on === host)?.detail ?? "";
    expect(intervalsOf(timeline.receipt.coverage)).toContain(waiting);
    expect(intervalsOf(rows.find(({ key }) => key === "DEMO-3")?.receipt.coverage ?? [])).toContain(
      waiting
    );
  } finally {
    model.close();
  }
});

test.each([day, shifted])(
  "experiment rows and their total follow the rule, legacy trials included, in $query",
  async ({ query, window }) => {
    const { model, read } = await published();
    try {
      const { timeline, rows } = await read(
        "experiment=trial-legacy&experiment=trial-modern",
        query
      );
      const experimentRows = timeline.experiments?.rows ?? [];
      expect(experimentRows.map(({ id }) => id)).toEqual(["trial-legacy", "trial-modern"]);
      for (const item of experimentRows) {
        expect(measured(item)).toEqual(expected(experimentRow([item.id]), window));
        const roles = rows.find(({ key }) => key === item.id)?.roles.map(({ role }) => role) ?? [];
        expect(measured(sum(roles))).toEqual(measured(item));
      }
      expect(measured({ ...timeline.totals, buckets: timeline.density })).toEqual(
        expected(experimentRow(["trial-legacy", "trial-modern"]), window)
      );
    } finally {
      model.close();
    }
  }
);

test("the read without prepared rows gives the prepared numbers", async () => {
  const { model, read } = await published();
  try {
    for (const scope of [
      "project=DEMO",
      "scope=all",
      "experiment=trial-legacy&experiment=trial-modern",
    ]) {
      const prepared = (await read(scope, day.query)).timeline;
      model.db.run("UPDATE timeline_work_generation SET generation_id = 'another'");
      model.db.run("UPDATE timeline_density_windows SET generation_id = 'another'");
      const live = (await read(scope, day.query)).timeline;
      const generation = model.current()?.id ?? "";
      model.db.run("UPDATE timeline_work_generation SET generation_id = ?", [generation]);
      model.db.run("UPDATE timeline_density_windows SET generation_id = ?", [generation]);
      expect({ ...live, receipt: null }).toEqual({ ...prepared, receipt: null });
    }
  } finally {
    model.close();
  }
});

test("after an older writer's generation, the next publish prepares the numbers a live read gives", async () => {
  const model = openModel(":memory:", migrations);
  try {
    await model.refresh(fixture(), cut, new AbortController().signal, refresh());
    // An older writer publishes: it stamps its work sums and spans, not the claims.
    model.db.run(
      "UPDATE generation SET id = 'older', work_sums_generation_id = 'older', session_spans_generation_id = 'older'"
    );
    await model.refresh(fixture(), cut, new AbortController().signal, refresh());
    proveMembership(model, cut.to, ["memberships"]);
    const handle = createHandler(routes({ model, sources: fixture() }));
    const timeline = async (scope: string) => {
      const response = await handle(
        new Request(`http://localhost/api/timeline?${scope}&${day.query}`, { headers: header })
      );
      expect(response.status).toBe(200);
      return timelineSchema.parse(await response.json());
    };
    for (const scope of ["project=DEMO", "scope=all"]) {
      const prepared = await timeline(scope);
      model.db.run("UPDATE timeline_work_generation SET generation_id = 'another'");
      model.db.run("UPDATE timeline_density_windows SET generation_id = 'another'");
      const live = await timeline(scope);
      const generation = model.current()?.id ?? "";
      model.db.run("UPDATE timeline_work_generation SET generation_id = ?", [generation]);
      model.db.run("UPDATE timeline_density_windows SET generation_id = ?", [generation]);
      expect({ ...live, receipt: null }).toEqual({ ...prepared, receipt: null });
    }
  } finally {
    model.close();
  }
});

// Fails if a Timeline read counts from session spans that a rolled-back writer left from another
// generation, with prepared rows (all projects, a project, an issue's markers) or without them (a
// root set, experiments, roles, sessions, a transcript), or if the refusal changes its answer or
// comes after the scope check.
test("each Timeline read of a generation whose session spans are stale answers 503", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const { id } = await model.refresh(fixture(), cut, new AbortController().signal, refresh());
    const handle = createHandler(routes({ model, sources: fixture() }));
    const detail = `project=DEMO&${day.query}&generation=${id}`;
    const reads: [string, string, number][] = [
      ["timeline", `scope=all&${day.query}`, 200],
      ["timeline", `project=DEMO&${day.query}`, 200],
      ["timeline", `root=DEMO-1&related=DEMO-2&${day.query}`, 200],
      ["timeline", `experiment=trial-legacy&experiment=trial-modern&${day.query}`, 200],
      ["timeline/summary", `scope=all&${day.query}`, 200],
      ["timeline/roles", `${detail}&issue=DEMO-1`, 200],
      ["timeline/roles", `${detail}&issue=OTHER-1`, 404],
      ["timeline/sessions", `${detail}&issue=DEMO-1&role=lead`, 200],
      ["timeline/markers", `${detail}&issue=DEMO-1`, 200],
      ["timeline/transcript", `${detail}&issue=DEMO-1&host=${host}&session=stale`, 200],
    ];
    const answer = async (path: string, query: string) => {
      const response = await handle(
        new Request(`http://localhost/api/${path}?${query}`, { headers: header })
      );
      return { path, query, status: response.status, body: await response.json() };
    };
    // While the spans describe the generation, each read answers as usual.
    for (const [path, query, status] of reads)
      expect(await answer(path, query)).toMatchObject({ path, query, status });
    model.db.run("UPDATE generation SET session_spans_generation_id = 'older-generation'");
    for (const [path, query] of reads)
      expect(await answer(path, query)).toEqual({
        path,
        query,
        status: 503,
        body: {
          error: {
            code: "model_unavailable",
            message: "The Timeline needs the next refresh before it can count sessions.",
          },
        },
      });
  } finally {
    model.close();
  }
});

type WorkSession = {
  id: string;
  host?: string;
  links: string[];
  work: [from: number, to: number, state: "model" | "tool_work"][];
  certified: boolean;
  revision: string;
  intervalRevision?: string;
  span?: [from: number, to: number];
  claims?: [from: number, to: number];
  resetAt?: number;
};

function workSource(sessions: WorkSession[], through: number, incremental = true): Sources {
  const selected = (cut: ReadCut, s: WorkSession) =>
    cut.sessions === undefined ||
    cut.sessions.some((key) => key.host === (s.host ?? host) && key.sessionId === s.id);
  return {
    ...fixture(),
    experiments: undefined,
    changedSessions: incremental
      ? async function* () {
          for (const s of sessions) yield { host: s.host ?? host, sessionId: s.id };
        }
      : undefined,
    async *memberships() {
      for (const s of sessions)
        for (const issueKey of s.links)
          yield {
            issueKey,
            host: s.host ?? host,
            sessionId: s.id,
            title: null,
            role: "worker",
            startedAt: s.claims?.[0] ?? t0,
            endedAt: s.claims?.[1] ?? null,
            evidence: [s.claims ? "claim" : "title"],
          };
    },
    async *intervalRevisions() {
      for (const s of sessions)
        yield {
          host: s.host ?? host,
          sessionId: s.id,
          revision: s.revision,
          certified: s.certified,
        };
    },
    async *workReplacements(cut, candidates) {
      for (const s of sessions)
        if (
          s.resetAt !== undefined &&
          cut.previous !== null &&
          s.resetAt >= cut.previous &&
          s.resetAt < (cut.observedAt ?? cut.to) &&
          candidates.some(
            ({ host: candidateHost, sessionId }) =>
              candidateHost === (s.host ?? host) && sessionId === s.id
          )
        )
          yield { host: s.host ?? host, sessionId: s.id };
    },
    async *intervals(cut) {
      for (const s of sessions) {
        if (!selected(cut, s)) continue;
        const intervals = s.work.map(([from, to, state]) => ({
          from,
          to,
          state,
          classifier: workTimeClassification.classifierVersion,
          revision: s.intervalRevision ?? s.revision,
        }));
        const start = intervals[0];
        const end = intervals.at(-1);
        if (start && end && end.to > cut.from && start.from < cut.to)
          yield {
            host: s.host ?? host,
            sessionId: s.id,
            classified: { from: start.from, to: end.to },
            intervals: intervals.filter(({ from, to }) => to > cut.from && from < cut.to),
          };
      }
    },
    async *activity() {},
    async *transcriptSpans(cut) {
      for (const s of sessions)
        if (s.span && selected(cut, s) && s.span[1] > cut.from && s.span[0] < cut.to)
          yield { host: s.host ?? host, sessionId: s.id, from: s.span[0], to: s.span[1] };
    },
    async coverage({ to }) {
      const hostCoverage = [...new Set(sessions.map((s) => s.host ?? host))].flatMap((host) =>
        ["transcripts", "intervals"].map((source) => ({
          source,
          host,
          through,
          state: "complete" as const,
          detail: null,
        }))
      );
      return [
        { source: "memberships", host: null, through: to, state: "complete", detail: null },
        ...hostCoverage,
      ];
    },
  };
}

test.each([
  { scope: "project=DEMO", keys: ["DEMO-1", "DEMO-2"], count: 1, hours: 1, olderWriter: false },
  {
    scope: "scope=all",
    keys: ["DEMO-1", "DEMO-2", "OTHER-1"],
    count: 2,
    hours: 3,
    olderWriter: false,
  },
  { scope: "root=DEMO-1", keys: ["DEMO-1", "DEMO-2"], count: 1, hours: 1, olderWriter: false },
  {
    scope: "scope=all",
    keys: ["DEMO-1", "DEMO-2", "OTHER-1"],
    count: 2,
    hours: 3,
    olderWriter: true,
  },
  {
    scope: "scope=all",
    keys: ["DEMO-1", "DEMO-2", "OTHER-1"],
    count: 2,
    hours: 3,
    olderWriter: "capped",
  },
  { scope: "project=DEMO", keys: ["DEMO-1", "DEMO-2"], count: 1, hours: 1, olderWriter: "capped" },
])(
  "Timeline excludes a retained denied membership in $scope (older writer: $olderWriter)",
  async ({ scope, keys, count, hours, olderWriter }) => {
    const sources = workSource(
      [
        {
          id: "allowed",
          links: ["DEMO-2", "DEMO-3"],
          work: [[W + H, W + 2 * H, "model"]],
          certified: true,
          revision: "1",
        },
        {
          id: "denied",
          links: ["DEMO-3"],
          work: [[W + 3 * H, W + 7 * H, "model"]],
          certified: true,
          revision: "1",
        },
        {
          id: "other-project",
          links: ["OTHER-1"],
          work: [[W + 8 * H, W + 10 * H, "model"]],
          certified: true,
          revision: "1",
        },
      ],
      cut.to
    );
    sources.issueTree = async ({ to, observedAt }) => ({
      state: "complete",
      checkpoint: { to, observedAt, cursor: to, visibilityEpoch: "example" },
      base: null,
      issues: [
        { key: "DEMO-1", project: "DEMO", parent: null, title: null, status: null },
        { key: "DEMO-2", project: "DEMO", parent: "DEMO-1", title: null, status: null },
        { key: "OTHER-1", project: "OTHER", parent: null, title: null, status: null },
      ],
      removed: olderWriter ? [] : ["DEMO-3"],
    });
    const { model, get, read } = await published(sources);
    try {
      if (olderWriter === "capped")
        model.db.run("UPDATE issue_tree_read SET state = 'partial', reason = 'limit'");
      else if (olderWriter) model.db.run("INSERT INTO issue_tree_exclusions VALUES ('DEMO-3')");
      const generation = model.current()?.id ?? "";
      expect(preparedTargets(model.db, generation, W)).toBe(true);
      expect(
        model.db
          .query(`SELECT 1 FROM memberships JOIN issues USING (issue_key)
          WHERE issue_key = 'DEMO-3' AND session_id = 'denied'`)
          .get()
      ).not.toBeNull();
      const query = `${scope}&${day.query}`;
      for (const prepared of [true, false]) {
        if (!prepared) model.db.run("DELETE FROM timeline_work_generation");
        const summary = summarySchema.parse(await get("timeline/summary", query));
        const { timeline, rows } = await read(scope, day.query);
        for (const totals of [summary.totals, timeline.totals])
          expect(totals).toMatchObject({
            issues: keys.length,
            sessions: count,
            timeByState: { model: hours * H },
          });
        expect<readonly string[]>(timeline.issues.rows.map(({ key }) => key).sort()).toEqual(keys);
        for (const { coverage } of [summary.receipt, timeline.receipt]) {
          const tree = coverage.find(({ source }) => source === "issue tree");
          if (olderWriter === "capped")
            expect(tree).toMatchObject({ state: "partial", detail: expect.any(String) });
          else if (!scope.startsWith("root=")) expect(tree).toBeUndefined();
        }
        const detail = `${query}&generation=${generation}&issue=DEMO-2`;
        const { issueHours } = rolesSchema.parse(await get("timeline/roles", detail));
        expect(issueHours).toEqual({
          own: { activeMs: H, sessions: 1 },
          subagents: { activeMs: 0, sessions: 0 },
          sharedSessionMs: 0,
        });
        const allowed = rows.find(({ key }) => key === "DEMO-2");
        expect(allowed?.roles).toMatchObject([
          {
            role: { role: "worker", sessions: 1, timeByState: { model: H } },
            sessions: [{ sessionId: "allowed", timeByState: { model: H } }],
          },
        ]);
        const denied = `${query}&generation=${generation}&issue=DEMO-3`;
        for (const [path, request] of [
          ["timeline/roles", denied],
          ["timeline/sessions", `${denied}&role=worker`],
        ] as const)
          expect(await get(path, request, 404)).toMatchObject({
            error: { code: "issue_not_in_scope" },
          });
      }
      expect(
        model.db
          .query("SELECT 1 FROM timeline_ties WHERE kind = 'issue' AND target = 'DEMO-3' LIMIT 1")
          .get() !== null
      ).toBe(Boolean(olderWriter));
    } finally {
      model.close();
    }
  }
);

// The guards that keep the Timeline on the fresh census when the snapshots disagree with it: the
// census-parent closure, a node table that holds only the census, and a tree read that is never
// read as an older file. In each case the snapshots name an ancestry the census does not hold: the
// same records without the census place it in `issue_ancestors`, and with the census they do not.
type CensusNode = { key: string; project: string; parent: string | null };

/**
 * A published Timeline whose current tree read holds `census` and excludes `removed`, while the
 * Dispatch snapshots give each of `snapshots` its own ancestor chain (null: no snapshot chain).
 * Each `work` session gives its one issue that many hours of model time.
 */
async function publishedCensus({
  census,
  removed = [],
  state = "complete",
  snapshots,
  work,
}: {
  census: CensusNode[];
  removed?: string[];
  state?: "complete" | "partial";
  snapshots: [key: string, project: string, ancestors: string[] | null][];
  work: [id: string, issue: string, hours: number][];
}) {
  let at = W;
  const sessions = work.map(([id, issue, hours]): WorkSession => {
    const start = at;
    at += hours * H;
    return { id, links: [issue], work: [[start, at, "model"]], certified: true, revision: "1" };
  });
  const snapshotSources = () => {
    const sources = workSource(sessions, cut.to);
    sources.issues = async function* () {
      for (const [key, project, ancestors] of snapshots)
        yield { key, project, title: null, status: null, ancestors };
    };
    return sources;
  };
  const sources = snapshotSources();
  sources.issueTree = async ({ to, observedAt }) => ({
    state,
    ...(state === "partial" ? { reason: "limit" as const } : {}),
    checkpoint: { to, observedAt, cursor: to, visibilityEpoch: "example" },
    base: null,
    issues: census.map((node) => ({ ...node, title: null, status: null })),
    removed,
  });
  const { model, get } = await published(sources);
  // The issue keys, totals and issue tree coverage of one scope over the rolling day.
  const scope = async (query: string) => {
    const timeline = timelineSchema.parse(await get("timeline", `${query}&${day.query}`));
    const { issues, sessions, timeByState } = timeline.totals;
    return {
      keys: timeline.issues.rows.map(({ key }) => key).sort(),
      totals: { issues, sessions, model: timeByState?.model ?? null },
      tree: timeline.receipt.coverage.find(({ source }) => source === "issue tree") ?? null,
    };
  };
  // The links of a read model's one issue tree, as `ancestor>issue`.
  const links = (db: typeof model.db) =>
    db
      .query<{ link: string }, []>(
        "SELECT ancestor || '>' || issue_key AS link FROM issue_ancestors ORDER BY 1"
      )
      .all()
      .map(({ link }) => link);
  const chains = () => links(model.db);
  // The control: the same records without the census, where the snapshots alone place issues.
  const snapshotChains = async () => {
    const control = await published(snapshotSources());
    try {
      return links(control.model.db);
    } finally {
      control.model.close();
    }
  };
  return { model, scope, chains, snapshotChains };
}

// DEMO-3 is excluded, and DEMO-5's own snapshot chain still runs through it.
const excludedAncestor = {
  census: [
    { key: "DEMO-1", project: "DEMO", parent: null },
    { key: "DEMO-2", project: "DEMO", parent: "DEMO-1" },
    { key: "DEMO-4", project: "DEMO", parent: "DEMO-3" },
    { key: "DEMO-5", project: "DEMO", parent: "DEMO-4" },
    { key: "OTHER-1", project: "OTHER", parent: null },
  ],
  removed: ["DEMO-3"],
  snapshots: [
    ["DEMO-1", "DEMO", []],
    ["DEMO-2", "DEMO", ["DEMO-1"]],
    ["DEMO-3", "DEMO", []],
    ["DEMO-4", "DEMO", ["DEMO-3"]],
    ["DEMO-5", "DEMO", ["DEMO-4", "DEMO-3"]],
    ["OTHER-1", "OTHER", []],
  ],
  work: [
    ["w2", "DEMO-2", 1],
    ["w3", "DEMO-3", 2],
    ["w5", "DEMO-5", 4],
  ],
} satisfies Parameters<typeof publishedCensus>[0];

test("an excluded root has an empty tree and no hours, though a snapshot chain runs through it", async () => {
  const { model, scope, chains, snapshotChains } = await publishedCensus(excludedAncestor);
  try {
    expect(await snapshotChains()).toContain("DEMO-3>DEMO-5");
    expect(chains()).not.toContain("DEMO-3>DEMO-5");
    expect(await scope("root=DEMO-3")).toMatchObject({
      keys: [],
      totals: { issues: 0, sessions: 0, model: null },
    });
    expect(await scope("root=DEMO-4")).toMatchObject({
      keys: ["DEMO-4", "DEMO-5"],
      totals: { issues: 2, sessions: 1, model: 4 * H },
    });
  } finally {
    model.close();
  }
});

test.each([
  { name: "is missing", chain: null },
  { name: "names another root", chain: ["DEMO-6"] },
])("the census parent places a child whose own snapshot chain $name", async ({ chain }) => {
  const { model, scope, chains, snapshotChains } = await publishedCensus({
    census: [
      { key: "DEMO-1", project: "DEMO", parent: null },
      { key: "DEMO-4", project: "DEMO", parent: "DEMO-3" },
      { key: "DEMO-5", project: "DEMO", parent: "DEMO-4" },
      { key: "DEMO-6", project: "DEMO", parent: null },
    ],
    removed: ["DEMO-3"],
    snapshots: [
      ["DEMO-1", "DEMO", []],
      ["DEMO-3", "DEMO", []],
      ["DEMO-4", "DEMO", ["DEMO-3"]],
      ["DEMO-5", "DEMO", chain && [...chain]],
      ["DEMO-6", "DEMO", []],
    ],
    work: [["w5", "DEMO-5", 4]],
  });
  try {
    expect(await snapshotChains()).not.toContain("DEMO-4>DEMO-5");
    expect(chains()).toContain("DEMO-4>DEMO-5");
    expect(await scope("root=DEMO-4")).toMatchObject({
      keys: ["DEMO-4", "DEMO-5"],
      totals: { issues: 2, sessions: 1, model: 4 * H },
    });
    expect(await scope("root=DEMO-6")).toMatchObject({
      keys: ["DEMO-6"],
      totals: { issues: 1, sessions: 0, model: null },
    });
  } finally {
    model.close();
  }
});

test("a key only in a snapshot is in no scope while the census is partial", async () => {
  const { model, scope, chains, snapshotChains } = await publishedCensus({
    census: [
      { key: "DEMO-1", project: "DEMO", parent: null },
      { key: "DEMO-2", project: "DEMO", parent: "DEMO-1" },
    ],
    state: "partial",
    snapshots: [
      ["DEMO-1", "DEMO", []],
      ["DEMO-2", "DEMO", ["DEMO-1"]],
      ["DEMO-7", "DEMO", ["DEMO-1"]],
    ],
    work: [
      ["w2", "DEMO-2", 1],
      ["w7", "DEMO-7", 2],
    ],
  });
  try {
    expect(await snapshotChains()).toContain("DEMO-1>DEMO-7");
    expect(chains()).not.toContain("DEMO-1>DEMO-7");
    for (const query of ["project=DEMO", "scope=all", "root=DEMO-1"])
      expect(await scope(query)).toMatchObject({
        keys: ["DEMO-1", "DEMO-2"],
        totals: { issues: 2, sessions: 1, model: H },
      });
  } finally {
    model.close();
  }
});

// A key that only a session link names has no snapshot and no census node. Under a census only the
// census places keys, so such a key stays out of every scope, and no selection takes it as a root.
test("a key that only a session link names is in no project or all-projects scope while the census is partial", async () => {
  const { model, scope } = await publishedCensus({
    census: [
      { key: "DEMO-1", project: "DEMO", parent: null },
      { key: "DEMO-2", project: "DEMO", parent: "DEMO-1" },
    ],
    state: "partial",
    snapshots: [
      ["DEMO-1", "DEMO", []],
      ["DEMO-2", "DEMO", ["DEMO-1"]],
    ],
    work: [
      ["w2", "DEMO-2", 1],
      ["w8", "DEMO-8", 2],
    ],
  });
  try {
    expect(
      model.db.query("SELECT 1 FROM memberships WHERE issue_key = 'DEMO-8'").get()
    ).not.toBeNull();
    for (const query of ["project=DEMO", "scope=all"])
      expect(await scope(query)).toMatchObject({
        keys: ["DEMO-1", "DEMO-2"],
        totals: { issues: 2, sessions: 1, model: H },
      });
  } finally {
    model.close();
  }
});

test("a key that only a session link names is no root of its own selection under a complete census", async () => {
  const { model, scope } = await publishedCensus({
    census: [{ key: "DEMO-1", project: "DEMO", parent: null }],
    snapshots: [["DEMO-1", "DEMO", []]],
    work: [["w8", "DEMO-8", 2]],
  });
  try {
    expect(
      model.db.query("SELECT 1 FROM memberships WHERE issue_key = 'DEMO-8'").get()
    ).not.toBeNull();
    expect(await scope("root=DEMO-8")).toMatchObject({
      keys: [],
      totals: { issues: 0, sessions: 0, model: null },
    });
  } finally {
    model.close();
  }
});

test("a read model with a tree read never reads as an older file without one", async () => {
  const { model, scope } = await publishedCensus(excludedAncestor);
  try {
    expect(await scope("project=DEMO")).toMatchObject({
      keys: ["DEMO-1", "DEMO-2", "DEMO-4", "DEMO-5"],
      totals: { issues: 4, sessions: 2, model: 5 * H },
    });
    expect((await scope("scope=all")).keys).toEqual([
      "DEMO-1",
      "DEMO-2",
      "DEMO-4",
      "DEMO-5",
      "OTHER-1",
    ]);
    // A requested root that the census excludes is not a row of its own selection.
    expect((await scope("root=DEMO-3")).keys).not.toContain("DEMO-3");
    // The root's coverage comes from the tree read, which has a time; retained snapshots have none.
    expect((await scope("root=DEMO-4")).tree).toMatchObject({ through: expect.any(String) });
  } finally {
    model.close();
  }
});

const firstWorkCut = { from: W, to: cut.to, observedAt: cut.to };
const nextWorkCut = { from: W, to: cut.to + 2 * H, observedAt: cut.to + 2 * H };
const priorWork: WorkSession = {
  id: "kept",
  links: ["DEMO-1"],
  work: [[W + 15 * M, W + 6 * H, "model"]],
  certified: true,
  revision: "10",
};

async function refreshWork(model: Model, sources: Sources, cut: typeof firstWorkCut) {
  return model.refresh(sources, cut, new AbortController().signal, refresh());
}

async function readWorkTimeline(
  model: Model,
  sources: Sources,
  scope: string,
  from: number,
  to: number
) {
  const search = new URLSearchParams({
    from: new Date(from).toISOString(),
    to: new Date(to).toISOString(),
  });
  const response = await createHandler(routes({ model, sources }))(
    new Request(`http://localhost/api/timeline?${scope}&${search}`, { headers: header })
  );
  expect(response.status).toBe(200);
  return timelineSchema.parse(await response.json());
}

async function readWorkSession(model: Model, sources: Sources, from: number, to: number) {
  const search = new URLSearchParams({
    project: "DEMO",
    issue: "DEMO-1",
    role: "worker",
    generation: model.current()?.id ?? "",
    from: new Date(from).toISOString(),
    to: new Date(to).toISOString(),
  });
  const response = await createHandler(routes({ model, sources }))(
    new Request(`http://localhost/api/timeline/sessions?${search}`, { headers: header })
  );
  expect(response.status).toBe(200);
  const { sessions } = sessionsSchema.parse(await response.json());
  expect(sessions.rows).toHaveLength(1);
  return sessions.rows[0];
}

test.each([true, false])(
  "T15 append retains work and the old frontier (incremental = %s)",
  async (incremental) => {
    const model = openModel(":memory:", migrations);
    try {
      const oldThrough = W + 5 * H + 30 * M;
      await refreshWork(model, workSource([priorWork], oldThrough), firstWorkCut);
      const next = workSource(
        [
          {
            ...priorWork,
            work: [[W + 2 * H, W + 12 * H, "tool_work"]],
            span: [W + 8 * H, cut.to + H],
            certified: false,
            revision: "11",
          },
        ],
        nextWorkCut.to,
        incremental
      );
      const nextCut = { ...nextWorkCut, from: W + 45 * M };
      await refreshWork(model, next, nextCut);
      const response = await readWorkTimeline(
        model,
        next,
        "project=DEMO",
        nextCut.from,
        nextCut.to
      );
      expect(response.totals.timeByState?.model).toBe(4 * H + 45 * M);
      expect(response.totals.timeByState?.tool_work).toBeUndefined();
      expect(response.totals.partialWorkSessions).toBe(1);
      expect(
        response.receipt.coverage.some(({ source }) => source === "work being measured again")
      ).toBe(false);
      const session = await readWorkSession(model, next, nextCut.from, nextCut.to);
      expect(session).not.toHaveProperty("workBeingMeasuredAgain");
      expect(model.db.query("SELECT complete_through FROM session_work_coverage").all()).toEqual([
        { complete_through: oldThrough },
      ]);
      expect(model.db.query("SELECT from_at, to_at FROM session_spans").all()).toEqual([
        { from_at: nextCut.from, to_at: cut.to + H + 1 },
      ]);
      const widerCut = { ...nextWorkCut, from: W, observedAt: nextWorkCut.observedAt + M };
      await refreshWork(model, next, widerCut);
      const wider = await readWorkTimeline(model, next, "project=DEMO", W, widerCut.to);
      expect(wider.totals.timeByState?.model).toBe(4 * H + 45 * M);
      model.db.run("UPDATE timeline_work_generation SET generation_id = 'older'");
      const fallback = await readWorkTimeline(model, next, "project=DEMO", W, widerCut.to);
      expect(fallback.totals.timeByState?.model).toBe(4 * H + 45 * M);

      const resumeCut = { ...nextWorkCut, to: nextWorkCut.to + H, observedAt: nextWorkCut.to + H };
      const resumed = workSource(
        [{ ...priorWork, work: [[W + 2 * H, W + 12 * H, "tool_work"]], revision: "11" }],
        resumeCut.to
      );
      await refreshWork(model, resumed, resumeCut);
      const updated = await readWorkTimeline(model, resumed, "project=DEMO", W, resumeCut.to);
      expect(updated.totals.timeByState?.tool_work).toBe(10 * H);
      expect(updated.totals.timeByState?.model).toBeUndefined();
    } finally {
      model.close();
    }
  }
);

test("T15 reset keeps old work and reports its amount only in affected receipts", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const unaffected = { ...priorWork, id: "other", links: ["OTHER-1"] };
    await refreshWork(model, workSource([priorWork, unaffected], cut.to), firstWorkCut);
    const pending = { ...priorWork, work: [], certified: false, revision: "11" };
    const reset = workSource([{ ...pending, resetAt: cut.to + H }, unaffected], nextWorkCut.to);
    await refreshWork(model, reset, nextWorkCut);
    const checking = workSource([pending, unaffected], nextWorkCut.to);
    await refreshWork(model, checking, { ...nextWorkCut, observedAt: nextWorkCut.observedAt + H });
    const scoped = await readWorkTimeline(model, checking, "project=DEMO", W + 30 * M, W + 3 * H);
    expect(scoped.totals.timeByState?.model).toBe(2 * H + 30 * M);
    expect(scoped.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "work being measured again",
        detail:
          "1 session is being measured again. The total includes 2.5 hours from its earlier measurement. Those hours can still change.",
      })
    );
    const session = await readWorkSession(model, checking, W + 30 * M, W + 3 * H);
    expect(session).toMatchObject({ sessionId: "kept", workBeingMeasuredAgain: true });
    const other = await readWorkTimeline(model, checking, "project=OTHER", W, cut.to);
    expect(other.receipt.coverage.map(({ source }) => source)).not.toContain(
      "work being measured again"
    );

    const certified = workSource(
      [{ ...pending, certified: true, work: [[W + H, W + 2 * H, "tool_work"]] }, unaffected],
      nextWorkCut.to
    );
    certified.changedSessions = async function* () {};
    await refreshWork(model, certified, {
      ...nextWorkCut,
      observedAt: nextWorkCut.observedAt + 2 * H,
    });
    const updated = await readWorkTimeline(model, certified, "project=DEMO", W, cut.to);
    const certifiedSession = await readWorkSession(model, certified, W, cut.to);
    expect(certifiedSession).not.toHaveProperty("workBeingMeasuredAgain");
    expect(updated.totals.timeByState?.tool_work).toBe(H);
    expect(updated.totals.timeByState?.model).toBeUndefined();
    expect(updated.receipt.coverage.map(({ source }) => source)).not.toContain(
      "work being measured again"
    );
  } finally {
    model.close();
  }
});

test("T15 never-certified control stays uncounted after a load and reset", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const pending = {
      ...priorWork,
      certified: false,
      span: [W + H, W + 2 * H] as [number, number],
    };
    const other = { ...pending, id: "outside-project", links: ["OTHER-1"] };
    const sibling = { ...pending, id: "waiting-too", host: "second-host" };
    const measured = { ...priorWork, id: "measured-then-pending" };
    await refreshWork(model, workSource([pending, other, sibling, measured], cut.to), firstWorkCut);
    const next = workSource(
      [
        { ...pending, revision: "11", resetAt: cut.to + H },
        other,
        sibling,
        { ...measured, certified: false, revision: "11", work: [] },
      ],
      nextWorkCut.to
    );
    await refreshWork(model, next, nextWorkCut);
    const response = await readWorkTimeline(model, next, "project=DEMO", W, cut.to);
    expect(response.totals.sessions).toBe(3);
    expect(response.totals.partialWorkSessions).toBe(2);
    expect(response.totals.timeByState?.model).toBe(5 * H + 45 * M);
    expect(response.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "intervals",
        detail: expect.stringContaining("1 session waiting for the classifier."),
      })
    );
    expect(response.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "work not measured yet",
        detail: "2 sessions are not measured yet and not counted.",
      })
    );
    const outside = await readWorkTimeline(model, next, "project=OTHER", W, cut.to);
    expect(outside.totals.timeByState).toBeNull();
    expect(outside.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "work not measured yet",
        detail: "1 session is not measured yet and not counted.",
      })
    );
    expect(response.receipt.coverage.map(({ source }) => source)).not.toContain(
      "work being measured again"
    );
  } finally {
    model.close();
  }
});

test.each([
  "fall",
  "day lost",
  "at threshold",
  "above threshold",
  "below threshold",
  "no fall",
  "removed session",
  "moved project",
  "day outside overlap",
  "stale previous spans",
] as const)("T15 closed UTC day comparison publishes with %s", async (scenario) => {
  const model = openModel(":memory:", migrations);
  try {
    const shared: WorkSession = {
      id: "shared",
      links: ["DEMO-1", "DEMO-2"],
      work: [
        [W, W + 12 * H, "model"],
        [W + 12 * H, W + 24 * H, "tool_work"],
      ],
      claims: [W + 30 * M, W + 23 * H + 30 * M],
      certified: true,
      revision: "21",
    };
    const peer: WorkSession = {
      ...shared,
      host: "other-host",
      work: [[W + 30 * M, W + H, "tool_work"]],
      claims: undefined,
    };
    const initial = workSource([shared, peer], cut.to);
    const before = await refreshWork(model, initial, firstWorkCut);
    const initialView = await readWorkTimeline(model, initial, "project=DEMO", W, cut.to);
    expect(initialView.receipt.coverage.map(({ source }) => source)).not.toContain(
      "work comparison"
    );
    if (scenario === "stale previous spans")
      model.db.run("UPDATE generation SET session_spans_generation_id = 'older'");
    const changed: WorkSession = {
      ...shared,
      work: [[W + 30 * M, W + H, "tool_work"]],
      revision: "22",
    };
    if (scenario === "day lost") {
      changed.claims = undefined;
      changed.work = [[cut.to, nextWorkCut.to, "tool_work"]];
    }
    if (scenario === "moved project") changed.links = ["OTHER-1"];
    if (
      scenario === "at threshold" ||
      scenario === "above threshold" ||
      scenario === "below threshold"
    ) {
      const loss =
        scenario === "above threshold" ? 84_601 : scenario === "below threshold" ? 84_599 : 84_600;
      changed.work = [
        [W, W + 12 * H, "model"],
        [W + 12 * H, W + 23 * H + 30 * M - loss, "tool_work"],
      ];
    }
    const following = workSource(
      scenario === "removed session" ? [peer] : [scenario === "no fall" ? shared : changed, peer],
      nextWorkCut.to
    );
    const followingCut =
      scenario === "day outside overlap" ? { ...nextWorkCut, from: W + M } : nextWorkCut;
    const after = await refreshWork(model, following, followingCut);
    const response = await readWorkTimeline(
      model,
      following,
      "project=DEMO",
      followingCut.from,
      cut.to
    );
    expect(after.id).not.toBe(before.id);
    expect(response.receipt.generation).toBe(after.id);
    const warning = response.receipt.coverage.find(({ source }) => source === "work comparison");
    if (scenario === "fall") {
      expect(response.totals.timeByState?.tool_work).toBe(H);
      expect(warning?.detail).toContain(
        "Working hours in DEMO for 21 December (UTC) fell by 22.5 hours since the last update."
      );
      expect(
        model.db
          .query("SELECT host, session_id, previous_ms, current_ms FROM project_work_day_losses")
          .all()
      ).toEqual([{ host, session_id: "shared", previous_ms: 23 * H, current_ms: 30 * M }]);
      const otherDay = await readWorkTimeline(
        model,
        following,
        "project=DEMO",
        cut.to,
        nextWorkCut.to
      );
      expect(otherDay.receipt.coverage.map(({ source }) => source)).not.toContain(
        "work comparison"
      );
    } else if (scenario === "day lost") {
      expect(response.totals.timeByState?.tool_work).toBe(30 * M);
      expect(warning?.detail ?? "").toMatch(/23 hours/);
      expect(
        model.db
          .query("SELECT host, session_id, previous_ms, current_ms FROM project_work_day_losses")
          .all()
      ).toEqual([{ host, session_id: "shared", previous_ms: 23 * H, current_ms: null }]);
    } else if (scenario === "above threshold") {
      expect(warning?.detail ?? "").toContain("fell by");
    } else {
      expect(warning).toBeUndefined();
    }
  } finally {
    model.close();
  }
});

test.each([false, true])(
  "T15 reports a complete day loss below the threshold (offset: %s)",
  async (offset) => {
    const model = openModel(":memory:", migrations);
    try {
      const steady: WorkSession = {
        ...priorWork,
        id: "steady",
        work: [[W, W + 23 * H, "model"]],
      };
      const missing: WorkSession = {
        ...priorWork,
        id: "missing",
        links: ["DEMO-1", "DEMO-2"],
        work: [[W + M, W + 2 * M, "tool_work"]],
      };
      const before = await refreshWork(model, workSource([steady, missing], cut.to), firstWorkCut);
      const next = workSource(
        [
          { ...steady, work: [[W, W + 23 * H + (offset ? M : 0), "model"]], revision: "11" },
          { ...missing, work: [[cut.to, cut.to + H, "tool_work"]], revision: "11" },
        ],
        nextWorkCut.to
      );
      const published = await refreshWork(model, next, nextWorkCut);
      const result = await readWorkTimeline(model, next, "project=DEMO", W, cut.to);
      expect(published.id).not.toBe(before.id);
      expect(result.receipt.generation).toBe(published.id);
      expect(result.totals.timeByPart?.work).toBe(23 * H + (offset ? M : 0));
      const warning = result.receipt.coverage.find(({ source }) => source === "work comparison");
      expect(warning?.detail).toContain("0.02 hours");
      expect(warning?.detail).toContain("1 session");
      if (offset) {
        expect(warning?.detail).toContain("missing");
        expect(warning?.detail).not.toContain("fell");
      } else {
        expect(warning?.detail).toContain("fell");
        expect(warning?.detail).toContain("lost all recorded hours");
      }
      expect(
        model.db
          .query("SELECT host, session_id, previous_ms, current_ms FROM project_work_day_losses")
          .all()
      ).toEqual([{ host, session_id: "missing", previous_ms: M, current_ms: null }]);
    } finally {
      model.close();
    }
  }
);

test.each([false, true])(
  "T15 reports the earlier hours of waiting sessions separately from other losses (dropped saved work: %s)",
  async (dropSavedWork) => {
    const model = openModel(":memory:", migrations);
    try {
      const waiting: WorkSession = {
        ...priorWork,
        id: "waiting",
        work: [[W, W + 2 * H, "model"]],
      };
      const corrected: WorkSession = {
        ...priorWork,
        id: "corrected",
        work: [[W, W + 3 * H, "model"]],
      };
      const increased: WorkSession = {
        ...priorWork,
        id: "increased",
        work: [[W, W + 4 * H, "model"]],
      };
      const initial = workSource([waiting, corrected, increased], cut.to);
      await refreshWork(model, initial, firstWorkCut);
      const before = await readWorkTimeline(model, initial, "project=DEMO", W, cut.to);
      expect(before.totals.timeByPart?.work).toBe(9 * H);

      if (dropSavedWork)
        model.db.run(`
          CREATE TEMP TRIGGER drop_waiting_work BEFORE INSERT ON stage_session_work_history
          WHEN NEW.session_id = 'waiting' BEGIN SELECT RAISE(IGNORE); END
        `);
      const next = workSource(
        [
          { ...waiting, certified: false, work: [], revision: "11" },
          { ...corrected, work: [[cut.to, cut.to + H, "model"]], revision: "11" },
          { ...increased, work: [[W, W + 10 * H, "model"]], revision: "11" },
        ],
        nextWorkCut.to
      );
      const published = await refreshWork(model, next, nextWorkCut);
      const result = await readWorkTimeline(model, next, "project=DEMO", W, cut.to);
      expect(result.receipt.generation).toBe(published.id);
      expect(result.totals.timeByPart?.work).toBe((dropSavedWork ? 10 : 12) * H);
      const warning =
        result.receipt.coverage.find(({ source }) => source === "work comparison")?.detail ?? "";
      expect(warning).not.toContain("fell");
      if (dropSavedWork) {
        expect(warning).toMatch(/missing 5 hours from 2 sessions/);
        expect(warning).toMatch(/waiting for a new measurement.*previous update included 2 hours/i);
      } else {
        expect(warning).toMatch(/missing 3 hours from 1 session/);
        expect(warning).not.toContain("waiting for a new measurement");
      }
    } finally {
      model.close();
    }
  }
);

test.each(["failed", "empty", "retry"] as const)(
  "T15 exact recovery publishes saved hours after a %s read",
  async (outcome) => {
    const model = openModel(":memory:", migrations);
    let historicalReads = 0;
    using store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        if (sql === queries.intervalSizes)
          return storeAnswer(JSON.stringify({ host, sessionId: "kept", intervals: "0" }));
        expect(sql).toBe(queries.previousIntervals);
        historicalReads++;
        if (outcome === "empty") return storeAnswer("");
        if (historicalReads === 1)
          return new Response(null, {
            status: 500,
            headers: { "X-ClickHouse-Exception-Code": "241" },
          });
        return storeAnswer(
          JSON.stringify({
            host,
            sessionId: "kept",
            from: W + 15 * M,
            to: W + 6 * H,
            state: "model",
            classifier: workTimeClassification.classifierVersion,
            revision: "10",
            classifiedFrom: W + 15 * M,
            classifiedTo: W + 6 * H,
          })
        );
      },
    });
    try {
      const before = await refreshWork(model, workSource([priorWork], cut.to), firstWorkCut);
      const pending = workSource(
        [{ ...priorWork, certified: false, revision: "11", work: [] }],
        cut.to
      );
      pending.previousIntervals = createSources({
        ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      }).previousIntervals;
      const wider = { ...nextWorkCut, from: W - H, to: cut.to };
      const published = await refreshWork(model, pending, wider);
      expect(published.id).not.toBe(before.id);
      expect(historicalReads).toBe(1);
      const held = await readWorkTimeline(model, pending, "project=DEMO", W, cut.to);
      const receipt = held.receipt.coverage.find(({ source }) => source === "intervals");
      expect(held.totals.timeByPart?.work).toBe(5 * H + 45 * M);
      expect(held.totals.partialWorkSessions).toBe(outcome === "empty" ? 0 : 1);
      expect(receipt?.detail?.includes("failed work recovery read") ?? false).toBe(
        outcome !== "empty"
      );
      expect(held.receipt.coverage.map(({ source }) => source)).not.toContain(
        "work not measured yet"
      );
      expect(held.receipt.coverage.map(({ source }) => source)).not.toContain(
        "work being measured again"
      );

      if (outcome === "retry") {
        await refreshWork(model, pending, { ...wider, observedAt: wider.observedAt + M });
        const retried = await readWorkTimeline(model, pending, "project=DEMO", W, cut.to);
        expect(historicalReads).toBe(2);
        expect(retried.totals.timeByPart?.work).toBe(5 * H + 45 * M);
        expect(retried.totals.partialWorkSessions).toBe(0);
      }

      const fresh = workSource(
        [
          {
            ...priorWork,
            revision: "11",
            work: [[W + H, W + 2 * H, "tool_work"]],
          },
        ],
        cut.to
      );
      await refreshWork(model, fresh, { ...wider, observedAt: wider.observedAt + H });
      const result = await readWorkTimeline(model, fresh, "project=DEMO", W, cut.to);
      expect(result.totals.timeByPart?.work).toBe(H);
      expect(result.totals.partialWorkSessions).toBe(0);
      expect(model.db.query("SELECT cause FROM uncounted_work").all()).toEqual([]);
    } finally {
      model.close();
    }
  }
);

test.each(["visible", "retained raw", "wrong revision"] as const)(
  "T15 expanding the window reads certified history only when its prior revision matches (%s)",
  async (scenario) => {
    const model = openModel(":memory:", migrations);
    try {
      const original: WorkSession = {
        ...priorWork,
        span: [W - 3 * H, W + 3 * H],
        work: [
          [W - 2 * H, W + H, "model"],
          [W + 2 * H, W + 3 * H, "model"],
        ],
      };
      const frontier = W + 2 * H + 30 * M;
      await refreshWork(model, workSource([original], frontier), firstWorkCut);
      const pending = { ...original, revision: "11", certified: false };
      const oldWindow = workSource([pending], nextWorkCut.to);
      await refreshWork(model, oldWindow, nextWorkCut);
      const widerCut = { ...nextWorkCut, from: W - 3 * H, observedAt: nextWorkCut.observedAt + H };
      const current = workSource(
        [
          {
            ...pending,
            intervalRevision: scenario === "visible" ? original.revision : pending.revision,
          },
        ],
        widerCut.to
      );
      if (scenario !== "visible") {
        const older = workSource(
          [{ ...original, revision: scenario === "retained raw" ? original.revision : "12" }],
          widerCut.to
        );
        current.previousIntervals = (cut, revisions, signal) => {
          expect(revisions).toEqual([{ host, sessionId: "kept", revision: "10" }]);
          return older.intervals({ ...cut, sessions: revisions }, signal);
        };
      }
      await refreshWork(model, current, widerCut);
      const result = await readWorkTimeline(model, current, "project=DEMO", widerCut.from, cut.to);
      expect(result.totals.timeByState).toEqual({
        model: scenario === "wrong revision" ? H + 30 * M : 3 * H + 30 * M,
        residual_gap: H,
        ...(scenario === "wrong revision" ? {} : { outside_classifier: H }),
      });
      expect(model.db.query("SELECT complete_through FROM session_work_coverage").all()).toEqual([
        { complete_through: frontier },
      ]);
    } finally {
      model.close();
    }
  }
);

test("T15 restores the classifier gap across the previous end of a rolling window", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const original: WorkSession = {
      ...priorWork,
      revision: "7",
      span: [W + 60_000, W + 200_000],
      work: [
        [W + 60_000, W + 100_000, "model"],
        [W + 180_000, W + 200_000, "model"],
      ],
    };
    const frontier = W + 240_000;
    const first = { from: W, to: W + 150_000, observedAt: W + 250_000 };
    const certified = workSource([original], frontier);
    await refreshWork(model, certified, first);
    const prior = await readWorkTimeline(model, certified, "project=DEMO", W, first.to);
    expect(prior.totals.timeByState).toEqual({ model: 40_000, residual_gap: 50_000 });

    const wider = { from: W, to: W + 300_000, observedAt: W + 300_000 };
    const pending = workSource(
      [{ ...original, revision: "8", certified: false, work: [] }],
      wider.to
    );
    pending.previousIntervals = (cut, revisions, signal) =>
      certified.intervals({ ...cut, sessions: revisions }, signal);
    await refreshWork(model, pending, wider);
    const expanded = await readWorkTimeline(model, pending, "project=DEMO", W, frontier);
    expect(expanded.totals.timeByState).toEqual({ model: 60_000, residual_gap: 80_000 });
    expect(expanded.totals.partialWorkSessions).toBe(0);
  } finally {
    model.close();
  }
});

test("T15 project warning sums its fallen days without adding another project's shared work", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const before = [
      { ...priorWork, links: ["DEMO-1", "OTHER-1"], work: [[W, W + 4 * H, "model"]] },
      { ...priorWork, id: "another", work: [[t0, t0 + 5 * H, "model"]] },
    ] satisfies [WorkSession, WorkSession];
    await refreshWork(model, workSource(before, cut.to), cut);
    const after = workSource(
      [
        { ...before[0], work: [[W, W + H, "model"]], revision: "11" },
        { ...before[1], work: [[t0, t0 + H, "model"]], revision: "11" },
      ],
      nextWorkCut.to
    );
    await refreshWork(model, after, { ...nextWorkCut, from: t0 });
    for (const scope of ["project=DEMO", "scope=all"]) {
      const response = await readWorkTimeline(model, after, scope, t0, cut.to);
      const warnings = response.receipt.coverage.filter(
        ({ source }) => source === "work comparison"
      );
      expect(warnings).toHaveLength(1);
      expect(warnings[0]?.detail).toContain(
        "Working hours in DEMO fell by 7 hours across 2 closed UTC days since the last update."
      );
    }
  } finally {
    model.close();
  }
});

test("T15 migration keeps a saved proof and a rollback stamp hides an earlier reset notice", async () => {
  const model = openModel(":memory:", migrations);
  try {
    const prior = workSource([priorWork], cut.to);
    const saved = await refreshWork(model, prior, firstWorkCut);
    model.db.exec(`DROP TABLE project_work_day_losses; DROP TABLE project_work_day_falls;
      DROP TABLE session_work_history; DELETE FROM schema_migrations WHERE id = 'core.019'`);
    migrate(model.db, migrations);
    const older = await readWorkTimeline(model, prior, "project=DEMO", W, cut.to);
    expect(older.receipt.generation).toBe(saved.id);
    expect(older.totals.timeByState?.model).toBe(5 * H + 45 * M);

    const next = workSource(
      [{ ...priorWork, revision: "11", certified: false, resetAt: cut.to + H }],
      nextWorkCut.to
    );
    await refreshWork(model, next, nextWorkCut);
    const reset = await readWorkTimeline(model, next, "project=DEMO", W, cut.to);
    expect(reset.receipt.coverage.map(({ source }) => source)).toContain(
      "work being measured again"
    );
    model.db.run(`UPDATE generation SET id = 'rollback',
      work_sums_generation_id = 'rollback', session_spans_generation_id = 'rollback',
      membership_claims_generation_id = 'rollback'`);
    const rollback = await readWorkTimeline(model, next, "project=DEMO", W, cut.to);
    expect(rollback.receipt.generation).toBe("rollback");
    expect(rollback.receipt.coverage.map(({ source }) => source)).not.toContain(
      "work being measured again"
    );
  } finally {
    model.close();
  }
});

test("T15 recovery anchors the effective revision through missing raw work and remeasurement", async () => {
  const model = openModel(":memory:", migrations);
  const frontier = W + 5 * H + 30 * M;
  const saved = { ...priorWork, revision: "7" };
  const pending: WorkSession = {
    ...priorWork,
    revision: "9",
    certified: false,
    work: [],
    span: [W + 15 * M, W + 8 * H],
  };
  const sources = workSource([pending], nextWorkCut.to);
  const recovered = workSource([saved], frontier);
  const exact: string[] = [];
  const scans: number[] = [];
  let payloads = 0;
  let available = true;
  sources.changedSessions = async function* () {};
  sources.recoverableWorkProofs = async function* () {
    if (available) yield { host, sessionId: pending.id, revision: "7", completeThrough: frontier };
  };
  sources.recoverableWork = async function* (request, signal) {
    payloads++;
    expect(request.sessions.map(({ revision }) => revision)).toEqual(["7"]);
    for await (const group of recovered.intervals(request, signal))
      yield { ...group, completeThrough: frontier };
  };
  sources.previousIntervals = async function* (_cut, revisions) {
    exact.push(...revisions.map(({ revision }) => revision));
  };
  const readReplacements = sources.workReplacements;
  sources.workReplacements = (request, candidates, signal) => {
    scans.push(request.previous ?? 0);
    return readReplacements?.(request, candidates, signal) ?? (async function* () {})();
  };
  const priorRevision = () =>
    model.db
      .query("SELECT revision FROM interval_revisions WHERE host = ? AND session_id = ?")
      .get(host, pending.id);
  const history = () =>
    model.db
      .query(
        "SELECT revision, observed_revision, from_at, measuring_again FROM session_work_history WHERE host = ? AND session_id = ?"
      )
      .get(host, pending.id);
  try {
    await refreshWork(model, sources, firstWorkCut);
    expect(priorRevision()).toEqual({ revision: "7" });
    expect(history()).toEqual({
      revision: "7",
      observed_revision: "9",
      from_at: W,
      measuring_again: 0,
    });
    expect(scans).toEqual([frontier + 1]);

    await refreshWork(model, sources, nextWorkCut);
    expect(payloads).toBe(1);
    expect(exact).toEqual([]);
    expect(history()).toEqual({
      revision: "7",
      observed_revision: "9",
      from_at: W,
      measuring_again: 0,
    });

    available = false;
    pending.revision = "10";
    pending.resetAt = nextWorkCut.observedAt + M;
    const expanded = { ...nextWorkCut, from: W - H, observedAt: nextWorkCut.observedAt + H };
    await refreshWork(model, sources, expanded);
    const held = await readWorkTimeline(model, sources, "project=DEMO", expanded.from, expanded.to);
    expect(exact).toEqual(["7"]);
    expect(payloads).toBe(1);
    expect(priorRevision()).toEqual({ revision: "7" });
    expect(history()).toEqual({
      revision: "7",
      observed_revision: "10",
      from_at: W,
      measuring_again: 1,
    });
    expect(model.db.query("SELECT complete_through FROM session_work_coverage").all()).toEqual([
      { complete_through: frontier },
    ]);
    expect(held.totals.timeByState?.model).toBe(5 * H + 15 * M);
    expect(held.totals.partialWorkSessions).toBe(1);
    expect(held.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "work being measured again",
        detail: expect.stringMatching(/1 session.*5\.25 hours/),
      })
    );
    await refreshWork(model, sources, { ...expanded, observedAt: expanded.observedAt + M });
    expect(exact).toEqual(["7"]);
    expect(history()).toEqual({
      revision: "7",
      observed_revision: "10",
      from_at: W,
      measuring_again: 1,
    });

    pending.certified = true;
    pending.work = [[W + H, W + 4 * H, "tool_work"]];
    await refreshWork(model, sources, { ...expanded, observedAt: expanded.observedAt + H });
    const fresh = await readWorkTimeline(
      model,
      sources,
      "project=DEMO",
      expanded.from,
      expanded.to
    );
    expect(priorRevision()).toEqual({ revision: "10" });
    expect(history()).toBeNull();
    expect(fresh.totals.timeByState?.model).toBeUndefined();
    expect(fresh.totals.timeByState?.tool_work).toBe(3 * H);
    expect(fresh.totals.partialWorkSessions).toBe(0);
    expect(fresh.receipt.coverage.map(({ source }) => source)).not.toContain(
      "work being measured again"
    );
  } finally {
    model.close();
  }
});

test.each(["revision", "frontier"] as const)(
  "T15 keeps the saved frontier when the latest certified %s retreats",
  async (retreat) => {
    const model = openModel(":memory:", migrations);
    try {
      const earlier = { ...priorWork, revision: "7" };
      await refreshWork(model, workSource([earlier], cut.to), firstWorkCut);
      const older = workSource(
        [
          retreat === "revision"
            ? { ...earlier, revision: "6", work: [[W + H, W + 2 * H, "tool_work"]] }
            : earlier,
        ],
        retreat === "revision" ? nextWorkCut.to : cut.to - H
      );
      if (retreat === "revision") {
        older.recoverableWorkProofs = async function* () {};
        older.recoverableWork = async function* () {};
      }
      await refreshWork(model, older, nextWorkCut);
      const result = await readWorkTimeline(model, older, "project=DEMO", W, cut.to);
      expect(result.totals.timeByState?.model).toBe(5 * H + 45 * M);
      expect(result.totals.timeByState?.tool_work).toBeUndefined();
      expect(
        model.db
          .query(`SELECT r.revision, w.complete_through
      FROM interval_revisions r JOIN session_work_coverage w USING (host, session_id)`)
          .get()
      ).toEqual({ revision: "7", complete_through: cut.to });
    } finally {
      model.close();
    }
  }
);

test("T15 does not substitute a 180-second proof for the saved 240-second frontier of a 150-second window", async () => {
  const model = openModel(":memory:", migrations);
  const previousCut = { from: W, to: W + 150_000, observedAt: W + 250_000 };
  const first = {
    ...priorWork,
    revision: "7",
    work: [[W + 60_000, W + 200_000, "model"]],
  } satisfies WorkSession;
  let payloads = 0;
  const pending = { ...first, revision: "8", certified: false, work: [] };
  const next = workSource([pending], W + 240_000);
  next.recoverableWorkProofs = async function* () {
    yield { host, sessionId: pending.id, revision: "8", completeThrough: W + 180_000 };
  };
  next.recoverableWork = async function* (request, signal) {
    payloads++;
    const source = workSource([{ ...first, revision: "8" }], W + 180_000);
    for await (const group of source.intervals(request, signal))
      yield { ...group, completeThrough: W + 180_000 };
  };
  try {
    await refreshWork(model, workSource([first], W + 240_000), previousCut);
    await refreshWork(model, next, { ...previousCut, observedAt: previousCut.observedAt + 1 });
    expect(payloads).toBe(0);
    expect(model.db.query("SELECT complete_through FROM session_work_coverage").get()).toEqual({
      complete_through: W + 240_000,
    });
    expect(
      model.db.query("SELECT revision, observed_revision, to_at FROM session_work_history").get()
    ).toEqual({ revision: "7", observed_revision: "8", to_at: W + 150_000 });
    const result = await readWorkTimeline(model, next, "project=DEMO", W, previousCut.to);
    expect(result.totals.timeByPart?.work).toBe(90_000);
  } finally {
    model.close();
  }
});
