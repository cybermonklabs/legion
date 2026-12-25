import { expect, test } from "bun:test";
import { rolesSchema, sessionsSchema, timelineSchema } from "../../../shared/timeline";
import { createHandler } from "../../http";
import { openModel } from "../../model";
import type { Evidence, Sources } from "../../sources/types";
import { migrations, refresh, routes } from "./index";
import { timelineBucketMs } from "./prepared-density";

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
const measured = ({ sessions, partialWorkSessions, timeByState, buckets }: Measures) => ({
  sessions,
  partialWorkSessions,
  timeByState: timeByState === null ? null : Object.fromEntries(Object.entries(timeByState).sort()),
  buckets,
});
function sum(rows: Measures[]): Measures {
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

async function published() {
  const model = openModel(":memory:", migrations);
  const generation = await model.refresh(fixture(), cut, new AbortController().signal, refresh());
  const handle = createHandler(routes({ model, sources: fixture() }));
  const get = async (path: string, query: string) => {
    const response = await handle(
      new Request(`http://localhost/api/${path}?${query}`, { headers: header })
    );
    expect(response.status).toBe(200);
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
            roles.map(async (role) => ({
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
