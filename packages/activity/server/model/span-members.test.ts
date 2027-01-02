import { expect, test } from "bun:test";
import { spanMembershipSource } from "../../shared/contract";
import { createHandler } from "../http";
import { experimentScopeSql, iso, withSelection } from "../selection";
import type { ExperimentMembership } from "../sources/experiments";
import {
  defaultSpanView,
  missingSpanView,
  noCompletenessSource,
  readSpanExperimentMembers,
  spanReadDetail,
} from "../sources/spans";
import { type Params, type StoreReader, StoreResponseError } from "../sources/store";
import type { ReadCut, Sources } from "../sources/types";
import { readExperimentList } from "../surfaces/experiment/read";
import {
  migrations as timelineMigrations,
  refresh as timelineRefresh,
  routes as timelineRoutes,
} from "../surfaces/timeline";
import { type Model, openModel } from "./index";

const hour = 3_600_000;
const host = "linux-experiments";
const signal = () => new AbortController().signal;
const c0 = { from: 0, to: 10 * hour, observedAt: 10 * hour + 60_000 };
const c1 = { from: 2 * hour, to: 12 * hour, observedAt: 12 * hour + 60_000 };

type Transcript = { sessionId: string; experimentId: string; startedAt: number; endedAt: number };
type Span = Transcript & { arrivedAt: number };

/**
 * Sources whose transcript rule names `transcripts`, loaded before the first observation, with
 * their transcript spans, and whose span view holds `spans`, read by the span reader. While
 * `view.missing` is set, each span read answers as a missing view. `spanReads` holds the
 * parameters of each span read, answered or not.
 */
function store(transcripts: Transcript[], spans: Span[], missing = false) {
  const asked: (string[] | "every member")[] = [];
  const view = { missing };
  const spanReads: Params[] = [];
  // Sessions the store shows with a replaced batch, so a refresh holds them.
  const replaced = new Set<string>();
  // Issue members with transcripts outside the experiment paths, keyed by session.
  const links = new Map<string, { startedAt: number; endedAt: number }>();
  const spanStore: StoreReader = async function* <T>(
    _sql: string,
    params: Params,
    decode: (raw: unknown) => T
  ) {
    spanReads.push(params);
    if (view.missing) throw new StoreResponseError(404, 60);
    for (const span of spans)
      if (
        span.startedAt >= Number(params.from) &&
        span.startedAt < Number(params.to) &&
        span.arrivedAt < Number(params.observedAt) &&
        (params.createdFrom === undefined || span.arrivedAt >= Number(params.createdFrom))
      )
        yield decode({ ...span, startedAt: String(span.startedAt), endedAt: String(span.endedAt) });
  };
  const named = (cut: ReadCut, sessionId: string) =>
    !cut.sessions || cut.sessions.some((key) => key.sessionId === sessionId);
  const sources: Sources = {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships(cut: ReadCut) {
      for (const [sessionId, { startedAt, endedAt }] of links)
        if (named(cut, sessionId))
          yield {
            issueKey: "DEMO-1",
            host,
            sessionId,
            title: null,
            role: "worker",
            startedAt,
            endedAt,
            evidence: ["title"],
            claimPeriods: [{ from: startedAt, to: endedAt }],
          };
    },
    async *experiments(cut: ReadCut, readSignal, _onSessionRow, onSpanCoverage) {
      asked.push(cut.sessions?.map(({ sessionId }) => sessionId).sort() ?? "every member");
      const held = new Set<string>();
      for (const row of transcripts) {
        if (!named(cut, row.sessionId)) continue;
        if (row.startedAt >= cut.to || row.endedAt < cut.from) continue;
        held.add(row.sessionId);
        yield { ...row, host, title: null, role: null, evidence: "experiment_path" };
      }
      yield* readSpanExperimentMembers(
        spanStore,
        defaultSpanView,
        host,
        cut,
        held,
        readSignal,
        onSpanCoverage
      );
    },
    experimentHosts: { modern: host, legacy: null },
    experimentDefinition: "span-members",
    // The change read names each replaced session, as the store's names the replacing batch.
    async *changedSessions() {
      for (const sessionId of replaced) yield { host, sessionId };
    },
    // The store shows the sessions it holds transcripts of: a span member is none of them.
    async *visibleSessions(cut: ReadCut, _signal, onSessionRow) {
      for (const key of cut.sessions ?? [])
        if (replaced.has(key.sessionId)) onSessionRow?.({ ...key, state: "replaced" });
      for (const row of transcripts)
        if (named(cut, row.sessionId)) yield { host, sessionId: row.sessionId };
      for (const sessionId of links.keys()) if (named(cut, sessionId)) yield { host, sessionId };
    },
    async *transcriptSpans(cut: ReadCut) {
      for (const row of transcripts)
        if (named(cut, row.sessionId))
          yield { host, sessionId: row.sessionId, from: row.startedAt, to: row.endedAt };
      for (const [sessionId, { startedAt, endedAt }] of links)
        if (named(cut, sessionId)) yield { host, sessionId, from: startedAt, to: endedAt };
    },
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  return { sources, asked, view, replaced, links, spanReads };
}

const published = (model: Model) =>
  model.db
    .query<
      Pick<ExperimentMembership, "sessionId" | "experimentId" | "startedAt" | "endedAt"> & {
        evidence: string;
      },
      []
    >(
      `SELECT session_id AS sessionId, experiment_id AS experimentId, started_at AS startedAt,
        ended_at AS endedAt, evidence FROM experiment_memberships ORDER BY session_id, experiment_id`
    )
    .all();
const spanCoverage = (model: Model) =>
  model.db
    .query("SELECT host, state, detail FROM coverage WHERE source = ?")
    .all(spanMembershipSource);
const observedSpans = (model: Model) =>
  model.db
    .query(
      "SELECT session_id AS sessionId, from_at AS fromAt, to_at AS toAt FROM session_spans ORDER BY session_id"
    )
    .all();
const windowOf = (cut: { from: number; to: number }) => ({ from: iso(cut.from), to: iso(cut.to) });

/** The counts of `exp-1` in the window of `cut`: the Experiment list's, and the members of the
 * single-experiment scope. */
function counts(model: Model, cut: { from: number; to: number }) {
  const window = windowOf(cut);
  const list = withSelection(model, { scope: { kind: "all" }, window }, (read) =>
    readExperimentList(model.db, read, { limit: 50, offset: 0 })
  );
  const scope = { kind: "experiments" as const, ids: ["exp-1"] };
  const scoped = withSelection(model, { scope, window }, ({ from, to, receipt }) => {
    const { members, bindings } = experimentScopeSql(model.db, receipt.generation, scope, from, to);
    return model.db
      .query<{ sessionId: string }, typeof bindings>(
        `WITH ${members} SELECT DISTINCT session_id AS sessionId FROM scoped_experiment_members ORDER BY sessionId`
      )
      .all(bindings)
      .map(({ sessionId }) => sessionId);
  });
  return { list, scoped };
}

const transcriptRun = {
  sessionId: "t-run",
  experimentId: "exp-1",
  startedAt: 3 * hour,
  endedAt: 4 * hour,
};
const spanRun = {
  sessionId: "s-run",
  experimentId: "exp-1",
  startedAt: 5 * hour,
  endedAt: 5 * hour + 5,
  arrivedAt: 5 * hour + 9,
};

test("a member only the spans name is published beside the transcript members, and its coverage line says the count is partial", async () => {
  const model = openModel(":memory:");
  const { sources } = store(
    [transcriptRun],
    [
      {
        sessionId: "t-run",
        experimentId: "exp-2",
        startedAt: 3 * hour,
        endedAt: 3 * hour + 5,
        arrivedAt: 3 * hour + 9,
      },
      spanRun,
    ]
  );
  try {
    await model.refresh(sources, c0, signal());
    expect(published(model)).toEqual([
      {
        sessionId: "s-run",
        experimentId: "exp-1",
        startedAt: 5 * hour,
        endedAt: 5 * hour + 5,
        evidence: '["experiment_tag"]',
      },
      { ...transcriptRun, evidence: '["experiment_path"]' },
    ]);
    expect(spanCoverage(model)).toEqual([
      { host, state: "partial", detail: `Span membership has ${noCompletenessSource}.` },
    ]);
  } finally {
    model.close();
  }
});

// Fails if a label row staged before a span row keeps the span member out: a project's label is
// its own experiment, so the two rows name the same session from different rules, and the order
// the writer stages them in must not decide which is kept.
test("a label row staged before a span row keeps both rows for the same session", async () => {
  const model = openModel(":memory:");
  const { sources } = store([], [spanRun]);
  const spans = sources.experiments;
  const labelled = {
    experimentId: "DEMO/experiment:exp-1",
    host,
    sessionId: spanRun.sessionId,
    title: null,
    role: "worker",
    startedAt: spanRun.startedAt,
    endedAt: spanRun.endedAt,
    evidence: "issue_label" as const,
    ties: [
      {
        issueKey: "DEMO-1",
        role: "worker",
        startedAt: spanRun.startedAt,
        endedAt: spanRun.endedAt,
      },
    ],
  };
  try {
    await model.refresh(
      {
        ...sources,
        async *experiments(cut, readSignal, onSessionRow, onSpanCoverage) {
          yield labelled;
          yield* spans?.(cut, readSignal, onSessionRow, onSpanCoverage) ?? [];
        },
      },
      c0,
      signal()
    );
    expect(published(model)).toEqual([
      {
        sessionId: "s-run",
        experimentId: "DEMO/experiment:exp-1",
        startedAt: spanRun.startedAt,
        endedAt: spanRun.endedAt,
        evidence: '["issue_label"]',
      },
      {
        sessionId: "s-run",
        experimentId: "exp-1",
        startedAt: spanRun.startedAt,
        endedAt: spanRun.endedAt,
        evidence: '["experiment_tag"]',
      },
    ]);
  } finally {
    model.close();
  }
});

// Fails if a span member has no observed span: every experiment count reads members through
// their sessions' observed spans, and such a member has no transcript, activity or intervals.
test("a member only the spans name gets its calls' span as its observed span, so the Experiment list, the experiment scope and the Timeline count it", async () => {
  const model = openModel(":memory:", timelineMigrations);
  const { sources } = store([transcriptRun], [spanRun]);
  try {
    const generation = await model.refresh(sources, c0, signal(), timelineRefresh());
    // The transcript span ends at its last event, and the observed span includes that instant.
    expect(observedSpans(model)).toEqual([
      { sessionId: "s-run", fromAt: 5 * hour, toAt: 5 * hour + 6 },
      { sessionId: "t-run", fromAt: 3 * hour, toAt: 4 * hour + 1 },
    ]);
    const { list, scoped } = counts(model, c0);
    expect(list.items).toEqual([
      { label: "experiment:exp-1", experiment: "exp-1", sessions: 2, sessions_unknown: null },
    ]);
    expect(list.total).toBe(1);
    expect(list.sessions_partial).toBe(`Span membership has ${noCompletenessSource}.`);
    expect(scoped).toEqual(["s-run", "t-run"]);

    const handle = createHandler(timelineRoutes({ model, sources }));
    const window = new URLSearchParams(windowOf(c0));
    const get = async (path: string, params: string) => {
      const answer = await handle(
        new Request(`http://activity.test/api/${path}?${window}&${params}`, {
          headers: { "Tailscale-User-Login": "operator" },
        })
      );
      return { status: answer.status, body: await answer.json() };
    };
    const page = await get("timeline", "experiment=exp-1");
    expect(page.status).toBe(200);
    expect(page.body).toMatchObject({
      totals: { experiments: 1, sessions: 2 },
      experiments: { rows: [{ id: "exp-1", sessions: 2 }] },
    });
    expect(page.body.receipt.coverage).toContainEqual({
      source: spanMembershipSource,
      host,
      through: null,
      state: "partial",
      detail: `Span membership has ${noCompletenessSource}.`,
    });
    // Fails if the session list cannot parse the span member's stored evidence.
    const sessions = await get(
      "timeline/sessions",
      `experiment=exp-1&experimentId=exp-1&generation=${generation.id}&role=(not+recorded)`
    );
    expect(sessions.status).toBe(200);
    expect(
      sessions.body.sessions.rows.map(
        ({ sessionId, evidence }: { sessionId: string; evidence: string[] }) => [
          sessionId,
          evidence,
        ]
      )
    ).toEqual([
      ["t-run", ["experiment_path"]],
      ["s-run", ["experiment_tag"]],
    ]);
  } finally {
    model.close();
  }
});

test("a refresh that reads only what changed adds a new span member and widens a kept one", async () => {
  const model = openModel(":memory:");
  const { sources, asked } = store(
    [transcriptRun],
    [
      {
        sessionId: "s-run",
        experimentId: "exp-1",
        startedAt: 3 * hour,
        endedAt: 3 * hour + 10,
        arrivedAt: 3 * hour + 20,
      },
      {
        sessionId: "s-run",
        experimentId: "exp-1",
        startedAt: 11 * hour,
        endedAt: 11 * hour + 10,
        arrivedAt: 11 * hour + 20,
      },
      {
        sessionId: "s-new",
        experimentId: "exp-1",
        startedAt: 11.5 * hour,
        endedAt: 11.5 * hour + 5,
        arrivedAt: 11.5 * hour + 9,
      },
    ]
  );
  try {
    await model.refresh(sources, c0, signal());
    await model.refresh(sources, c1, signal());
    // The second refresh names no changed session, and still reads the span members.
    expect(asked).toEqual(["every member", []]);
    expect(published(model)).toEqual([
      {
        sessionId: "s-new",
        experimentId: "exp-1",
        startedAt: 11.5 * hour,
        endedAt: 11.5 * hour + 5,
        evidence: '["experiment_tag"]',
      },
      {
        sessionId: "s-run",
        experimentId: "exp-1",
        startedAt: 3 * hour,
        endedAt: 11 * hour + 10,
        evidence: '["experiment_tag"]',
      },
      { ...transcriptRun, evidence: '["experiment_path"]' },
    ]);
    // The kept member's observed span widens with its row, and every member counts.
    expect(observedSpans(model)).toEqual([
      { sessionId: "s-new", fromAt: 11.5 * hour, toAt: 11.5 * hour + 6 },
      { sessionId: "s-run", fromAt: 3 * hour, toAt: 11 * hour + 11 },
      { sessionId: "t-run", fromAt: 3 * hour, toAt: 4 * hour + 1 },
    ]);
    expect(counts(model, c1).scoped).toEqual(["s-new", "s-run", "t-run"]);
  } finally {
    model.close();
  }
});

// Fails if the span member's observed span replaces or ignores a held session's kept span: a held
// session keeps its last data, and the calls that the span view names in the same refresh only
// widen it. A full refresh (here one without a change read, as after a replica recovery) rebuilds
// every observed span from the staged ones.
test.each([
  ["a refresh that reads what changed", false],
  ["a full refresh", true],
])(
  "an issue member held in %s that the span view also names keeps its last observed span, widened by its calls",
  async (_name, full) => {
    const model = openModel(":memory:");
    const { sources, replaced, links } = store(
      [],
      [
        {
          sessionId: "i-run",
          experimentId: "exp-1",
          startedAt: 11 * hour,
          endedAt: 11 * hour + 10,
          arrivedAt: 11 * hour + 20,
        },
      ]
    );
    links.set("i-run", { startedAt: 3 * hour, endedAt: 4 * hour });
    try {
      await model.refresh(sources, c0, signal());
      expect(observedSpans(model)).toEqual([
        { sessionId: "i-run", fromAt: 3 * hour, toAt: 4 * hour + 1 },
      ]);
      // The link's batch is replaced: the refresh holds the session with its last span.
      links.clear();
      replaced.add("i-run");
      await model.refresh(
        full ? { ...sources, changedSessions: undefined } : sources,
        c1,
        signal()
      );
      expect(
        model.db.query("SELECT session_id AS sessionId, refreshes FROM held_sessions").all()
      ).toEqual([{ sessionId: "i-run", refreshes: 1 }]);
      expect(published(model)).toEqual([
        {
          sessionId: "i-run",
          experimentId: "exp-1",
          startedAt: 11 * hour,
          endedAt: 11 * hour + 10,
          evidence: '["experiment_tag"]',
        },
      ]);
      expect(observedSpans(model)).toEqual([
        { sessionId: "i-run", fromAt: 3 * hour, toAt: 11 * hour + 11 },
      ]);
    } finally {
      model.close();
    }
  }
);

test("a span row never joins a session whose transcript row a refresh keeps", async () => {
  const model = openModel(":memory:");
  const { sources, asked } = store(
    [transcriptRun],
    [
      {
        sessionId: "t-run",
        experimentId: "exp-2",
        startedAt: 11 * hour,
        endedAt: 11 * hour + 5,
        arrivedAt: 11 * hour + 9,
      },
    ]
  );
  try {
    await model.refresh(sources, c0, signal());
    await model.refresh(sources, c1, signal());
    expect(asked).toEqual(["every member", []]);
    expect(published(model)).toEqual([{ ...transcriptRun, evidence: '["experiment_path"]' }]);
  } finally {
    model.close();
  }
});

test("with the span view missing, the transcript members publish and the coverage line names the missing view", async () => {
  const model = openModel(":memory:");
  const { sources } = store([transcriptRun], [], true);
  try {
    await model.refresh(sources, c0, signal());
    expect(published(model)).toEqual([{ ...transcriptRun, evidence: '["experiment_path"]' }]);
    expect(spanCoverage(model)).toEqual([
      { host, state: "partial", detail: missingSpanView(defaultSpanView, false).detail },
    ]);
  } finally {
    model.close();
  }
});

test("when the span view goes missing, a refresh that reads what changed keeps the span members it counted, and a whole read leaves them out", async () => {
  const kept = openModel(":memory:");
  const whole = openModel(":memory:");
  try {
    const first = store([transcriptRun], [spanRun]);
    await kept.refresh(first.sources, c0, signal());
    first.view.missing = true;
    await kept.refresh(first.sources, c1, signal());
    expect(first.asked).toEqual(["every member", []]);
    expect(published(kept).map(({ sessionId }) => sessionId)).toEqual(["s-run", "t-run"]);
    expect(counts(kept, c1).scoped).toEqual(["s-run", "t-run"]);
    expect(spanCoverage(kept)).toEqual([
      { host, state: "partial", detail: missingSpanView(defaultSpanView, true).detail },
    ]);

    const second = store([transcriptRun], [spanRun]);
    await whole.refresh(second.sources, c0, signal());
    second.view.missing = true;
    // A new experiment definition makes the next refresh read every member again.
    await whole.refresh(
      { ...second.sources, experimentDefinition: "span-members-2" },
      c1,
      signal()
    );
    expect(second.asked).toEqual(["every member", "every member"]);
    expect(published(whole).map(({ sessionId }) => sessionId)).toEqual(["t-run"]);
    expect(counts(whole, c1).scoped).toEqual(["t-run"]);
    expect(spanCoverage(whole)).toEqual([
      { host, state: "partial", detail: missingSpanView(defaultSpanView, false).detail },
    ]);
  } finally {
    kept.close();
    whole.close();
  }
});

// Refreshes at 10:05 (a whole read), 10:40, 10:55, 11:05, 11:10 and 12:05 of the whole hour h10,
// each over the eight hours before it. The late span is a 37-minute call from 10:08 to 10:45: it
// reaches the view after 10:40 and started more than half an hour before 10:55, so only the sweep
// of the first refresh after 11:00, or a read of the whole window, finds it. The early span, a
// call from 09:00 to 09:05, is found by the first refresh; every later refresh must keep it, also
// a read of the whole window that finds the view missing.
const h10 = 110 * hour;
const minute = 60_000;
const lateRefreshes = [5, 40, 55, 65, 70, 125];
const lateSpan: Span = {
  sessionId: "s-late",
  experimentId: "exp-1",
  startedAt: h10 + 8 * minute,
  endedAt: h10 + 45 * minute,
  arrivedAt: h10 + 45 * minute + 1,
};
const earlySpan: Span = {
  sessionId: "s-early",
  experimentId: "exp-1",
  startedAt: h10 - hour,
  endedAt: h10 - hour + 5 * minute,
  arrivedAt: h10 - hour + 5 * minute + 1,
};

test.each<[string, number[], number]>([
  ["no refresh (control)", [], 65],
  ["the refresh at 10:55, inside the hour", [55], 65],
  ["the refresh at 11:05, which crosses the hour", [65], 70],
  ["the refreshes at 10:55 and 11:05", [55, 65], 70],
])(
  "with the span view missing in %s, a later span read still finds a late span and keeps an earlier one",
  async (_name, missing, foundAt) => {
    const model = openModel(":memory:");
    const { sources, asked, view, spanReads } = store([], [earlySpan, lateSpan]);
    const found: number[] = [];
    // The refreshes after which the early member is not published.
    const lost: number[] = [];
    // The coverage detail after each refresh.
    const details: string[] = [];
    // Whether each refresh's first span read starts at the window's start.
    const whole: boolean[] = [];
    try {
      for (const at of lateRefreshes) {
        view.missing = missing.includes(at);
        const t = h10 + at * minute;
        const first = spanReads.length;
        await model.refresh(sources, { from: t - 8 * hour, to: t, observedAt: t + 1 }, signal());
        whole.push(Number(spanReads[first]?.from) === t - 8 * hour);
        const sessions = published(model).map(({ sessionId }) => sessionId);
        if (sessions.includes("s-late")) found.push(at);
        if (!sessions.includes("s-early")) lost.push(at);
        const coverage = spanCoverage(model) as { detail: string }[];
        details.push(coverage.map(({ detail }) => detail).join("\n"));
      }
      // Every refresh after the first reads what changed, and its span read reads the whole
      // window only after a refresh that found the view missing.
      expect(asked).toEqual(["every member", [], [], [], [], []]);
      expect(whole).toEqual(
        lateRefreshes.map((_at, i) => i === 0 || missing.includes(lateRefreshes[i - 1] ?? -1))
      );
      expect(found).toEqual(lateRefreshes.filter((at) => at >= foundAt));
      expect(lost).toEqual([]);
      // A refresh that finds the view missing says that it kept the earlier span members.
      expect(details).toEqual(
        lateRefreshes.map((at) =>
          missing.includes(at) ? missingSpanView(defaultSpanView, true).detail : spanReadDetail
        )
      );
      expect(spanCoverage(model)).toEqual([{ host, state: "partial", detail: spanReadDetail }]);
    } finally {
      model.close();
    }
  }
);
