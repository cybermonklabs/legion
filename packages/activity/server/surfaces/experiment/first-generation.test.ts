import { expect, test } from "bun:test";
import { spanMembershipSource } from "../../../shared/contract";
import { experimentItemSchema } from "../../../shared/experiment-api";
import { callerHeader, createHandler } from "../../http";
import { openModel } from "../../model";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { ExperimentMembership } from "../../sources/experiments";
import { defaultSpanView, noCompletenessSource } from "../../sources/spans";
import { createReader, type StoreReader } from "../../sources/store";
import { replicaStatusRows, storeAnswer } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { migrations as pullsMigrations } from "../pulls/schema";
import { modelCostUnverified, noToolHistory } from "./contract";
import { gradeBaselineMs, gradesRefresh } from "./grades";
import { migrations as experimentMigrations, routes as experimentRoutes } from "./index";
import { readExperiment, readExperimentList } from "./read";
import { fixtureProject } from "./read.fixture";
import { withSettings } from "./settings.fixture";

const cut = {
  from: Date.parse("2026-12-27T06:00:00Z"),
  to: Date.parse("2026-12-27T07:00:00Z"),
  observedAt: Date.parse("2026-12-27T07:15:00Z"),
};
const call = { host: "experiment-host", sessionId: "session-a", hour: cut.from };
const gradeSource = "events.graded_runs";
const gradeView = "events.experiment_grade_facts_scoped";
const member: ExperimentMembership = {
  host: call.host,
  sessionId: call.sessionId,
  experimentId: "trial-a",
  title: null,
  role: null,
  startedAt: cut.from,
  endedAt: cut.to,
  evidence: "experiment_path",
};

function sourcesFor(
  members: readonly ExperimentMembership[],
  transcriptSpans: Sources["transcriptSpans"] = async function* () {
    for (const { host, sessionId, startedAt, endedAt } of members)
      if (endedAt !== null) yield { host, sessionId, from: startedAt, to: endedAt };
  }
): Sources {
  return {
    async *issues() {},
    async *memberships() {},
    async *experiments() {
      yield* members;
    },
    transcriptSpans,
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
}

// The top-level item takes the launch's own ID, so it holds this file's launcher rows.
async function readItem(handle: (request: Request) => Promise<Response>, experiment: string) {
  const window = new URLSearchParams({
    from: new Date(cut.from).toISOString(),
    to: new Date(cut.to).toISOString(),
  });
  const reply = await withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
    handle(
      new Request(
        `http://localhost/api/v2/activity/experiments/${encodeURIComponent(experiment)}?${window}`,
        { headers: { [callerHeader]: "fixture@example.test" } }
      )
    )
  );
  expect(reply.status).toBe(200);
  return experimentItemSchema.parse(await reply.json());
}

async function firstGeneration(
  members: readonly ExperimentMembership[],
  {
    includeActivity = false,
    range = cut,
    transcriptSpans,
    linkedIssueHost,
    experimentStore,
    catalogState,
  }: {
    includeActivity?: boolean;
    range?: typeof cut;
    transcriptSpans?: Sources["transcriptSpans"];
    linkedIssueHost?: string;
    experimentStore?: StoreReader;
    catalogState?: "before migration" | "rolled-back writer";
  } = {}
) {
  const model = openModel(":memory:", [...experimentMigrations, ...pullsMigrations]);
  const sources = sourcesFor(members, transcriptSpans);
  if (includeActivity) {
    sources.activity = async function* () {
      yield { host: member.host, sessionId: member.sessionId, at: range.from + 1, count: 1 };
    };
  }
  sources.experimentHosts = { modern: member.host, legacy: null };
  if (linkedIssueHost) {
    sources.issues = async function* () {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    };
    sources.memberships = async function* () {
      yield {
        issueKey: "DEMO-1",
        host: linkedIssueHost,
        sessionId: "linked-session",
        title: null,
        role: null,
        startedAt: range.from,
        endedAt: null,
        evidence: ["title"],
        sessionRowState: "rowless",
      };
    };
  }
  if (experimentStore) sources.experiments = createSources({}, experimentStore).experiments;
  try {
    await model.refresh(sources, range, new AbortController().signal);
    if (catalogState === "before migration") {
      model.db.run("DROP TABLE experiment_cut_notes");
      model.db.run("ALTER TABLE generation DROP COLUMN experiment_cut_notes_generation_id");
      model.db.run("DELETE FROM schema_migrations WHERE id = 'core.033'");
    } else if (catalogState === "rolled-back writer") {
      model.db.run(
        "INSERT INTO experiment_cut_notes VALUES (?, 'stale-candidate', 'unknown_membership')",
        [member.host]
      );
      model.db.run("UPDATE generation SET experiment_cut_notes_generation_id = 'prior-writer'");
    }
    return {
      page: withSelection(
        model,
        {
          scope: { kind: "experiments", ids: [member.experimentId] },
          window: {
            from: new Date(range.from).toISOString(),
            to: new Date(range.to).toISOString(),
          },
        },
        (selection) => readExperiment(model.db, selection, { project: fixtureProject })
      ),
      list: withSelection(
        model,
        {
          scope: { kind: "all" },
          window: {
            from: new Date(range.from).toISOString(),
            to: new Date(range.to).toISOString(),
          },
        },
        (selection) => readExperimentList(model.db, selection, { limit: 50, offset: 0 })
      ),
      members: model.db
        .query("SELECT host, session_id AS sessionId FROM experiment_memberships")
        .all(),
    };
  } finally {
    model.close();
  }
}

test("the first Experiment page keeps its new member and sends tool time and model cost as unknown", async () => {
  const { page, members } = await firstGeneration([member]);
  expect(members).toEqual([{ host: member.host, sessionId: member.sessionId }]);
  expect(page.total.sessions).toBe(1);
  expect(page.tools).toEqual({ state: "notRead", hosts: [], reason: noToolHistory });
  expect(page.cost).toEqual({
    usd: null,
    usdReason: modelCostUnverified,
    unpriced: null,
    uncosted: null,
  });
  expect(page.sources.calls).toEqual({ observedAt: null, reason: null });
  expect(page.receipt.coverage.map(({ source }) => source)).not.toContainEqual(
    expect.stringContaining("tool")
  );
});

const replicaUnchecked =
  "the grade read for exp-a may be incomplete: replica status is unavailable for events.graded_runs";
test.each([
  [true, true, replicaUnchecked],
  [false, true, null],
  [true, false, `the scoped grade read lists no measure for exp-a. ${replicaUnchecked}`],
  [false, false, "the scoped grade read lists no measure for exp-a"],
])(
  "the Experiment API explains missing grades (replica unchecked: %s, saved grade: %s)",
  async (statusMissing, hasEarlierGrade, reason) => {
    const experiment = "exp-a";
    const scopedReads: { project: string; experiment: string; since: number; until: number }[] = [];
    const gradeReplicaProbes: string[] = [];
    let failGrades: number | undefined;
    const pushedAt = cut.from - 3_600_000;
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const headers = { "X-ClickHouse-Server-Display-Name": "fixture" };
        if (sql.includes("FROM system.replicas")) {
          if (sql.includes("('events', 'graded_runs')")) gradeReplicaProbes.push(sql);
          const rows = replicaStatusRows(sql, (source) =>
            statusMissing && source === gradeSource ? null : {}
          );
          return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
        }
        if (!sql.includes(`FROM ${gradeView}`)) return new Response(null, { status: 422 });
        const scope = {
          project: String(form.get("param_project")),
          experiment: String(form.get("param_experiment_id")),
          since: Number(form.get("param_since")),
          until: Number(form.get("param_until")),
        };
        scopedReads.push(scope);
        if (scope.project !== fixtureProject || scope.experiment !== experiment)
          return new Response(null, { status: 403 });
        if (failGrades !== undefined) return new Response(null, { status: failGrades });
        const attribution = {
          project: scope.project,
          experiment_id: scope.experiment,
          measure: "fixtures",
          run_key: "launch-1",
          reason: null,
        };
        const answer = [];
        if (hasEarlierGrade) {
          answer.push({
            ...attribution,
            kind: "coverage",
            state: "complete",
            covered_from: scope.since,
            covered_until: scope.until,
            listed_at: cut.observedAt,
          });
          if (pushedAt >= scope.since && pushedAt < scope.until)
            answer.push({
              ...attribution,
              kind: "grade",
              state: "graded",
              repository_id: 401,
              repo: `example/${experiment}`,
              branch: "fixture",
              commit: "earlier",
              release_slug: null,
              release_commit: null,
              run_id: "1",
              run_attempt: 1,
              result_count: 1,
              pushed_at: pushedAt,
              graded_at: pushedAt + 1,
              loaded_at: pushedAt + 2,
              decision_url: null,
              grade_failed: 0,
              checked: { "built.functions": 3, "built.proofs": 3, "built.links": 3 },
              totals: {},
              evidence: { build: "ok", collector: "ok" },
            });
        }
        return storeAnswer(answer.map((row) => JSON.stringify(row)).join("\n"), { headers });
      },
    });
    const model = openModel(":memory:", [...experimentMigrations, ...pullsMigrations]);
    try {
      const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
      const sources = sourcesFor([{ ...member, experimentId: experiment }]);
      const signal = new AbortController().signal;
      await model.refresh(sources, cut, signal);
      await model.refresh(
        { ...sources, proveReplica: store.proveReplica },
        { ...cut, observedAt: cut.observedAt + 1 },
        signal,
        [gradesRefresh(store, fixtureProject)]
      );
      expect(gradeReplicaProbes).toEqual([
        expect.stringContaining("log_max_index"),
        expect.stringContaining("queue_size"),
        expect.stringContaining("log_max_index"),
        expect.stringContaining("queue_size"),
      ]);
      expect(scopedReads.toSorted((a, b) => a.since - b.since)).toEqual([
        { project: fixtureProject, experiment, since: cut.from - gradeBaselineMs, until: cut.from },
        { project: fixtureProject, experiment, since: cut.from, until: cut.to },
      ]);
      const handle = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
        createHandler(experimentRoutes({ model }))
      );
      const readPage = () => readItem(handle, experiment);
      const page = await readPage();
      expect(page.grades.measures.map(({ before }) => before?.commit)).toEqual(
        hasEarlierGrade ? ["earlier"] : []
      );
      expect(page.grades.reason).toBe(reason);
      if (hasEarlierGrade) {
        expect(page.grades.measures[0]).toMatchObject({
          measure: "fixtures",
          before: { commit: "earlier", build_functions: 3, build_proofs: 3, build_links: 3 },
          runs: statusMissing ? null : [],
          added: null,
        });
        const failedRefresh = async (status: number, observedAt: number) => {
          failGrades = status;
          await model.refresh(
            { ...sources, proveReplica: store.proveReplica },
            { ...cut, observedAt },
            signal,
            [gradesRefresh(store, fixtureProject)]
          );
          return readPage();
        };
        const held = await failedRefresh(504, cut.observedAt + 2);
        expect(held.grades.measures).toEqual(page.grades.measures);
        expect(held.sources.grades).toMatchObject({
          observed_at: page.sources.grades.observed_at,
          version: "2026-12-27T07:15:00.000Z",
        });
        const timedOut = "the scoped grade read timed out (HTTP 504)";
        expect(held.grades.reason).toBe(reason === null ? timedOut : `${timedOut}. ${reason}`);
        // A refusal may mean the caller lost access, so nothing kept is served.
        const refused = await failedRefresh(403, cut.observedAt + 3);
        const refusal = "the store refused the scoped grade read (HTTP 403)";
        expect(refused.grades).toEqual({ measures: [], reason: refusal });
        expect(refused.sources.grades).toMatchObject({ observed_at: null, reason: refusal });
      }
    } finally {
      model.close();
      await upstream.stop(true);
    }
  }
);

test("the first Experiment response names the host when its member's committed rows are gone", async () => {
  const { page } = await firstGeneration([member], {
    transcriptSpans({ sessions }, _signal, onSessionRow) {
      for (const key of sessions ?? []) {
        if (key.host === member.host && key.sessionId === member.sessionId)
          onSessionRow?.({ ...key, state: "replaced" });
      }
      return (async function* () {})();
    },
  });
  expect(page.receipt.coverage).toContainEqual({
    source: "sessions unknown at the cut",
    host: null,
    through: null,
    state: "unknown",
    detail:
      "On experiment-host, the store has only later session rows for 1 session named by a committed batch, so its span at the cut is unknown: session-a.",
  });
});

test("a first-generation candidate without committed membership gives unknown coverage, tools and cost", async () => {
  const { page, list, members } = await firstGeneration([], {
    async *experimentStore(sql, params, decode) {
      // The experiment source also reads issue labels, which binds the issue keys, and the span
      // view; this fixture answers the membership read alone, and the span read names no member.
      if ("issueKeys" in params || sql.includes(defaultSpanView)) return;
      yield decode({
        host: member.host,
        sessionId: member.sessionId,
        experimentId: "",
        state: "replaced",
      });
    },
  });
  expect(members).toEqual([]);
  expect(page.receipt.coverage).toContainEqual(
    expect.objectContaining({
      source: "sessions unknown at the cut",
      state: "unknown",
      detail: expect.stringContaining("On experiment-host, the store has only later session rows"),
    })
  );
  expect(list.items).toEqual([]);
  expect(list.total).toBeNull();
  expect(list.total_unknown).toEqual({
    reason: "unverified_candidate",
    detail: expect.stringContaining("On experiment-host, the store has only later session rows"),
  });
  expect(page.tools).toEqual({ state: "notRead", hosts: [], reason: noToolHistory });
  expect(page.cost).toMatchObject({ usd: null, usdReason: modelCostUnverified });
});

// Fails if a member that only the span view names has no observed span: the page's total and the
// list's count read members through their sessions' observed spans.
test("the Experiment page and list count a member that only the span view names, and mark the counts partial", async () => {
  const { page, list, members } = await firstGeneration([member], {
    async *experimentStore(sql, _params, decode) {
      // The project's label ties are read on their own; this fixture answers the transcript and
      // span reads, and no row of the label read.
      if (sql.includes("'issue_label' AS evidence")) return;
      if (sql.includes(defaultSpanView)) {
        yield decode({
          sessionId: "one-call-run",
          experimentId: member.experimentId,
          startedAt: String(cut.from + 60_000),
          endedAt: String(cut.from + 61_000),
        });
        return;
      }
      yield decode({ ...member, state: "exact" });
    },
  });
  expect(members).toHaveLength(2);
  expect(members).toContainEqual({ host: "linux-experiments", sessionId: "one-call-run" });
  expect(members).toContainEqual({ host: member.host, sessionId: member.sessionId });
  expect(page.total.sessions).toBe(2);
  expect(page.receipt.coverage).toContainEqual({
    source: spanMembershipSource,
    host: member.host,
    through: null,
    state: "partial",
    detail: `Span membership has ${noCompletenessSource}.`,
  });
  expect(list.items).toEqual([
    { label: "experiment:trial-a", experiment: "trial-a", sessions: 2, sessions_unknown: null },
  ]);
  expect(list.total).toBe(1);
  expect(list.sessions_partial).toBe(`Span membership has ${noCompletenessSource}.`);
});

test.each([undefined, "before migration", "rolled-back writer"] as const)(
  "the Experiment list warns about an unverified candidate with an issue link (%s)",
  async (catalogState) => {
    const { page, list, members } = await firstGeneration([], {
      catalogState,
      linkedIssueHost: member.host,
      async *experimentStore(sql, params, decode) {
        if ("issueKeys" in params || sql.includes(defaultSpanView)) return;
        yield decode({
          host: member.host,
          sessionId: "linked-session",
          experimentId: "",
          state: "replaced",
        });
      },
    });
    expect(members).toEqual([]);
    expect(list.items).toEqual([]);
    expect(list.total).toBeNull();
    expect(page.receipt.coverage).toContainEqual(
      expect.objectContaining({
        state: "unknown",
        detail: expect.stringMatching(/issue link.*linked-session/),
      })
    );
    expect(list.total_unknown).toEqual({
      reason: "unverified_candidate",
      detail: expect.stringMatching(
        catalogState === undefined
          ? /On experiment-host, the store has only later session rows.*linked-session/
          : /On experiment-host.*could not establish experiment membership.*linked-session/
      ),
    });
  }
);

test.each([false, true])(
  "a confirmed Experiment membership remains selectable with a rowless note (surviving activity: %s)",
  async (includeActivity) => {
    const { page, list, members } = await firstGeneration([member], {
      includeActivity,
      transcriptSpans(_cut, _signal, onSessionRow) {
        onSessionRow?.({ host: member.host, sessionId: member.sessionId, state: "rowless" });
        return (async function* () {})();
      },
    });
    expect(members).toEqual([{ host: member.host, sessionId: member.sessionId }]);
    expect(page.total.sessions).toBe(includeActivity ? 1 : 0);
    expect(page.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "sessions unknown at the cut",
        state: "unknown",
        detail: expect.stringContaining(member.sessionId),
      })
    );
    expect(list.items).toEqual([
      {
        label: "experiment:trial-a",
        experiment: "trial-a",
        sessions: null,
        sessions_unknown:
          "On experiment-host, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: session-a.",
      },
    ]);
    expect(list.total).toBe(1);
    expect(list.total_unknown).toBeNull();
  }
);

test.each(["before migration", "rolled-back writer"] as const)(
  "the Experiment list preserves known choices and does not diagnose a legacy span refusal as a candidate (%s)",
  async (catalogState) => {
    const observed = { ...member, sessionId: "session-observed" };
    const { page, list, members } = await firstGeneration([member, observed], {
      catalogState,
      async *transcriptSpans(_cut, _signal, onSessionRow) {
        onSessionRow?.({ host: member.host, sessionId: member.sessionId, state: "rowless" });
        yield { host: observed.host, sessionId: observed.sessionId, from: cut.from, to: cut.to };
      },
    });
    expect(members).toHaveLength(2);
    expect(members).toContainEqual({ host: member.host, sessionId: member.sessionId });
    expect(page.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "sessions unknown at the cut",
        state: "unknown",
        detail: expect.stringContaining(member.sessionId),
      })
    );
    expect(list.items).toEqual([
      {
        label: "experiment:trial-a",
        experiment: "trial-a",
        sessions: null,
        sessions_unknown: expect.stringMatching(/holds no session row.*session-a/),
      },
    ]);
    expect(list.total).toBe(1);
    expect(list.total_unknown).toBeNull();
  }
);

test.each(["dispatch-host", member.host])(
  "the Experiment list has no membership warning for a link-only session on %s",
  async (host) => {
    const { page, list } = await firstGeneration([], { linkedIssueHost: host });
    expect(page.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "sessions unknown at the cut",
        state: "unknown",
        detail: expect.stringContaining(`On ${host}, 1 session has an issue link`),
      })
    );
    expect(list.items).toEqual([]);
    expect(list.total).toBe(0);
    expect(list.total_unknown).toBeNull();
  }
);
