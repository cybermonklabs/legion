import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { replicaStatusUnavailable, spanMembershipSource } from "../../../shared/contract";
import { experimentItemSchema } from "../../../shared/experiment-api";
import { callerHeader, createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import { openModel, surfacePreparation } from "../../model";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import { cutHostsSql } from "../../sources/cut-guard";
import type { ExperimentMembership } from "../../sources/experiments";
import { defaultSpanView, noCompletenessSource } from "../../sources/spans";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import {
  readyReplicaProjection,
  replicaStatusRows,
  storeAnswer,
} from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations as pullsMigrations } from "../pulls/schema";
import { gradeBaselineMs, gradesRefresh } from "./grades";
import { migrations as experimentMigrations, routes as experimentRoutes } from "./index";
import { readExperiment, readExperimentList } from "./read";
import { fixtureProject } from "./read.fixture";
import { withSettings } from "./settings.fixture";
import { migrations, refresh } from "./storage";

const cut = {
  from: Date.parse("2026-12-27T06:00:00Z"),
  to: Date.parse("2026-12-27T07:00:00Z"),
  observedAt: Date.parse("2026-12-27T07:15:00Z"),
};
const call = { host: "experiment-host", sessionId: "session-a", hour: cut.from };
const cost = { ...call, usd: 2.75, unpriced: 0 };
const tool = { ...call, class: "git", ms: 1500, calls: 1 };
const gradeSource = "events.graded_runs";
const gradeView = "events.experiment_grade_facts_scoped";
const toolRow = (ms = tool.ms, calls: 1 | 2 = 1) => ({
  ...tool,
  ms,
  calls,
  slices:
    calls === 1
      ? [[0, ms, 1]]
      : [
          [0, 1000, 1],
          [1000, ms, 1],
        ],
});
const costRow = (usd = cost.usd) => ({ ...cost, usd, points: [[0, usd]] });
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

// The rows that use these directories migrate, publish and checkpoint SQLite files, so a busy
// shared disk would set their time.
const directories = temporaryDirectories("experiment-first-generation", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});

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

function storeFor(reads: string[]): StoreReader {
  return async function* <T>(sql: string, params: Params, decode: (row: unknown) => T) {
    reads.push(sql);
    if (sql === cutHostsSql) {
      for (const host of params.hosts as string[])
        yield decode({ host, state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" });
      return;
    }
    if (sql.startsWith("/* experiment:host-loads */")) {
      for (const host of params.hosts as string[])
        yield decode({ host, starts: "1", latest: "1", open: 0 });
      return;
    }
    if (sql.includes("FROM events.activity_replica_status_v1")) {
      yield decode(readyReplicaProjection);
      return;
    }
    if (sql.startsWith("/* experiment:tool-cut */")) {
      yield decode({ rows: 0 });
      return;
    }
    const row = sql.startsWith("/* experiment:cost */")
      ? costRow()
      : sql.startsWith("/* experiment:tools */")
        ? toolRow()
        : null;
    if (!row) throw new Error(`Unexpected first-generation Experiment read: ${sql}`);
    if (Array.isArray(params.hosts) && params.hosts.includes(row.host)) yield decode(row);
  };
}

async function firstGeneration(
  members: readonly ExperimentMembership[],
  {
    includeActivity = false,
    omitHosts = false,
    range = cut,
    transcriptSpans,
    linkedIssueHost,
    experimentStore,
    catalogState,
  }: {
    includeActivity?: boolean;
    omitHosts?: boolean;
    range?: typeof cut;
    transcriptSpans?: Sources["transcriptSpans"];
    linkedIssueHost?: string;
    experimentStore?: StoreReader;
    catalogState?: "before migration" | "rolled-back writer";
  } = {}
) {
  const reads: string[] = [];
  const [step] = refresh(storeFor(reads));
  if (!step) throw new Error("The Experiment surface has no refresh step.");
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
    const generation = await model.refresh(sources, range, new AbortController().signal, [
      omitHosts
        ? {
            ...step,
            prepare(cut, signal, context) {
              const brokenContext = {
                ...context,
                generation: { ...context.generation, experimentHosts: () => [] },
              };
              return step.prepare(cut, signal, brokenContext);
            },
          }
        : step,
    ]);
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
      generation: generation.id,
      reads,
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
      preparation: surfacePreparation(model.db, step.surface),
      members: model.db
        .query("SELECT host, session_id AS sessionId FROM experiment_memberships")
        .all(),
      hosts: model.db.query("SELECT host FROM experiment_read_hosts").all(),
      costs: model.db
        .query(
          "SELECT host, session_id AS sessionId, hour, usd, unpriced FROM experiment_cost_hours"
        )
        .all(),
      tools: model.db
        .query(
          "SELECT host, session_id AS sessionId, hour, class, ms, calls FROM experiment_tool_hours"
        )
        .all(),
    };
  } finally {
    model.close();
  }
}

test("the first generation reads Experiment hours for its new member host", async () => {
  const result = await firstGeneration([member]);
  expect(result.members).toEqual([{ host: member.host, sessionId: member.sessionId }]);
  expect(result.costs).toEqual([cost]);
  expect(result.tools).toEqual([tool]);
  expect(result.page.receipt.coverage).toContainEqual({
    source: "events.tool_call_days_scoped",
    host: null,
    through: "2026-12-27T07:00:00.000Z",
    state: "partial",
    detail: expect.stringContaining("Tool time may include writes after the cut."),
  });
  expect(result.hosts).toEqual([{ host: member.host }]);
  expect(result.preparation).toMatchObject({
    generation: result.generation,
    observedAt: cut.observedAt,
    completeFrom: null,
    failedAt: null,
    reason: null,
  });
});

test("the first Experiment page gives the tools and cost of its new member host", async () => {
  const { page } = await firstGeneration([member]);
  expect(page.total.sessions).toBe(1);
  expect(page.tools).toEqual({
    state: "costed",
    from: "2026-12-27T06:00:00.000Z",
    through: "2026-12-27T07:00:00.000Z",
    classes: [{ class: "git", ms: 1500, calls: 1, byRole: { unknown: 1500 } }],
  });
  expect(page.cost?.usd).toBe(2.75);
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
        createHandler(experimentRoutes({ model, store }))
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

test.each(["before", "after", "after, then committed"] as const)(
  "Experiment withholds a previously read tool and cost total if a host has an open load (%s), with membership proved",
  async (fence) => {
    let phase: "baseline" | "open" | "closed" = "baseline";
    let toolReads = 0;
    const store: StoreReader = async function* <T>(
      sql: string,
      params: Params,
      decode: (row: unknown) => T
    ) {
      if (sql === cutHostsSql) {
        expect(params.hosts).toContain(call.host);
        yield decode({
          host: call.host,
          state: "committed",
          loads: 1,
          batch: 1,
          at: 1,
          block: 1,
          hash: "1",
        });
        if (phase === "open" && (fence === "before" || toolReads > 1))
          yield decode({
            host: call.host,
            state: "open",
            loads: 1,
            batch: 2,
            at: 2,
            block: 0,
            hash: "",
          });
      } else if (sql.startsWith("/* experiment:host-loads */")) {
        expect(params.hosts).toContain(call.host);
        const open = phase === "open" && (fence === "before" || toolReads > 1);
        const latest = open || phase === "closed" ? "2" : "1";
        yield decode({ host: call.host, starts: latest, latest, open: open ? 1 : 0 });
      } else if (sql.startsWith("/* experiment:tools */")) {
        toolReads += 1;
        yield decode(toolRow(phase === "baseline" ? 1500 : 3000));
      } else if (sql.startsWith("/* experiment:cost */")) {
        yield decode(costRow(phase === "baseline" ? 2.75 : 5.5));
      } else if (sql.includes("FROM events.activity_replica_status_v1")) {
        yield decode(readyReplicaProjection);
      } else if (sql.startsWith("/* experiment:tool-cut */")) {
        yield decode({ rows: 0 });
      } else {
        throw new Error(`Unexpected Experiment read: ${sql}`);
      }
    };
    const sources = sourcesFor([member]);
    const model = openModel(":memory:", [...experimentMigrations, ...pullsMigrations]);
    const handle = withSettings({ ACTIVITY_EXPERIMENT_PROJECT: fixtureProject }, () =>
      createHandler(experimentRoutes({ model, store }))
    );
    // Each refresh writes the coverage again, so each read proves membership after it.
    const provedRead = () => {
      proveMembership(model);
      return readItem(handle, member.experimentId);
    };
    const steps = refresh(store, {
      openLoadWait:
        fence === "after, then committed"
          ? {
              waits: 1,
              intervalMs: 1000,
              cutAgeMs: 5000,
              now: () => cut.observedAt + 2,
              sleep: async () => {
                phase = "closed";
              },
              log: () => undefined,
            }
          : null,
    });
    const warm = () => ({
      tools: model.db.query("SELECT ms FROM experiment_tool_hours").all(),
      costs: model.db.query("SELECT usd FROM experiment_cost_hours").all(),
    });
    const signal = new AbortController().signal;
    try {
      const generation = await model.refresh(sources, cut, signal, steps);
      const good = await provedRead();
      expect(good.total).toMatchObject({
        tools: [{ class: "git", ms: 1500, work_ms: null, starts: 1 }],
        tools_unknown: null,
      });
      expect(good.cost).toMatchObject({ usd: 2.75, usd_unknown: null });
      const older = { ...cut, from: cut.from - 3_600_000, observedAt: cut.observedAt + 1 };
      phase = "open";
      await model.refresh(sources, older, signal, steps);
      expect(toolReads).toBe(fence === "before" ? 1 : 2);
      expect(warm()).toEqual({ tools: [{ ms: 1500 }], costs: [{ usd: 2.75 }] });
      expect(surfacePreparation(model.db, "experiment")?.generation).toBe(generation.id);
      const held = await provedRead();
      const withheld =
        "Tool time and model cost are unknown because a load has not committed or a load started during the read on experiment-host.";
      expect(held.total).toMatchObject({ tools: [], tools_unknown: withheld });
      expect(held.cost).toMatchObject({ usd: null, usd_unknown: withheld });
      phase = "closed";
      await model.refresh(sources, { ...older, observedAt: older.observedAt + 1 }, signal, steps);
      const recovered = await provedRead();
      expect(recovered.total).toMatchObject({
        tools: [{ class: "git", ms: 3000 }],
        tools_unknown: null,
      });
      expect(recovered.cost).toMatchObject({ usd: 5.5, usd_unknown: null });
    } finally {
      model.close();
    }
  }
);

test("the v2 item withholds saved tool slices and derived cost after a privacy fence", async () => {
  const model = openModel(":memory:", [...experimentMigrations, ...pullsMigrations]);
  const sources = sourcesFor([member]);
  const fixture = storeFor([]);
  const older = cut.observedAt - 1;
  const observedCuts: number[] = [];
  let fenced: number | null = null;
  let changeSavedCut = false;
  let advances = 0;
  let published = 0;
  let toolReads = 0;
  const upstream = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const form = await request.formData();
      const sql = String(form.get("query")).replaceAll("\r\n", "\n");
      const headers = { "X-ClickHouse-Server-Display-Name": "tool-fence-fixture" };
      if (sql.startsWith("/* experiment:tool-cut */")) {
        const observed = Number(form.get("param_observed"));
        expect(form.get("param_hosts")).toBe("['experiment-host']");
        observedCuts.push(observed);
        if (observed === fenced)
          return new Response("Code: 395. The tool observation is no longer visible.", {
            status: 500,
            headers: { ...headers, "X-ClickHouse-Exception-Code": "395" },
          });
        if (changeSavedCut) {
          changeSavedCut = false;
          model.db.run("UPDATE experiment_tool_hours SET observed_at = ?", [older]);
        }
        // A publication during the store's answer, once per check at its first observation: a
        // core refresh that leaves the Experiment surface's saved rows as they are.
        if (advances > 0 && observed === cut.observedAt) {
          advances -= 1;
          published += 1;
          await model.refresh(
            sources,
            { ...cut, observedAt: cut.observedAt + published },
            AbortSignal.timeout(5_000),
            []
          );
          proveMembership(model);
        }
        return storeAnswer('{"rows":0}', { headers });
      }
      if (sql.startsWith("/* experiment:tools */")) {
        toolReads++;
        expect(sql).toContain("FROM events.tool_call_days_at_cut_v1");
        expect(Number(form.get("param_observed"))).toBe(cut.observedAt);
      }
      const rows = await Array.fromAsync(
        fixture(sql, { hosts: [member.host] }, (row) => row, request.signal)
      );
      return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
    },
  });
  const store = createReader({ TRANSCRIPT_STORE_URL: upstream.url.href });
  const handle = createHandler(experimentRoutes({ model, store }));
  const request = (from: number, to: number) => {
    const window = new URLSearchParams({
      from: new Date(from).toISOString(),
      to: new Date(to).toISOString(),
    });
    return handle(
      new Request(`http://localhost/api/v2/activity/experiments/${member.experimentId}?${window}`, {
        headers: { [callerHeader]: "fixture@example.test" },
      })
    );
  };
  // Each refresh writes the coverage again, so each read proves membership after it.
  const read = async (from = cut.from, to = cut.to) => {
    proveMembership(model);
    const response = await request(from, to);
    expect(response.status).toBe(200);
    return experimentItemSchema.parse(await response.json());
  };
  try {
    await model.refresh(sources, cut, AbortSignal.timeout(5_000), refresh(store));
    const whole = await read();
    expect(whole.total).toMatchObject({
      tools: [{ class: "git", ms: 1500, starts: 1 }],
      tools_unknown: null,
    });
    expect(whole.roles).toMatchObject([{ tools: [{ class: "git", ms: 1500, starts: 1 }] }]);
    expect(whole.cost).toMatchObject({ usd: 2.75, usd_unknown: null });
    expect((await read(cut.from + 1000, cut.from + 1200)).total).toMatchObject({
      tools: [{ class: "git", ms: 200, starts: 0 }],
      tools_unknown: null,
    });
    expect((await read(cut.from + 1500, cut.from + 1501)).total).toMatchObject({
      tools: [],
      tools_unknown: null,
    });
    expect(toolReads).toBe(1);

    const unverified = expect.stringContaining("could not verify the saved tool observation");
    const hidden = async () => {
      const page = await read();
      expect(page.total).toMatchObject({ tools: [], tools_unknown: unverified });
      expect(page.cost).toMatchObject({ usd: null, usd_unknown: unverified });
      expect([page.per_proof.points.usd, page.per_proof.functions.usd]).toEqual([null, null]);
      expect(
        page.roles.flatMap(({ tools, top }) => [...tools, ...top.flatMap((row) => row.tools)])
      ).toEqual([]);
      expect(page.others).toMatchObject({ hosts: [], sessions: null, usd: null, tools: [] });
    };
    model.db.run("UPDATE experiment_read_window SET tool_cut = NULL");
    await hidden();
    model.db.run("UPDATE experiment_read_window SET tool_cut = ?", [cut.observedAt]);
    model.db.run("UPDATE experiment_tool_hours SET observed_at = NULL");
    await hidden();
    model.db.run("UPDATE experiment_tool_hours SET observed_at = ?", [cut.observedAt]);
    changeSavedCut = true;
    await hidden();

    observedCuts.length = 0;
    fenced = older;
    await hidden();
    expect(observedCuts).toEqual([cut.observedAt, older]);
    expect(
      model.db.query("SELECT class, ms, observed_at FROM experiment_tool_hours").all()
    ).toEqual([{ class: "git", ms: 1500, observed_at: older }]);
    fenced = null;
    observedCuts.length = 0;
    expect((await read()).total.tools).toEqual(whole.total.tools);
    expect(observedCuts).toEqual([cut.observedAt, older]);
    // The v2 routes take no generation pin, so none can answer STALE_GENERATION as the v1 route
    // did: a publication during the check makes the route check again once, and a second one
    // leaves the tool time and cost unknown with the check's reason.
    observedCuts.length = 0;
    advances = 1;
    expect((await read()).total.tools).toEqual(whole.total.tools);
    expect(observedCuts).toEqual([cut.observedAt, older, cut.observedAt, older]);
    observedCuts.length = 0;
    advances = 2;
    await hidden();
    expect(observedCuts).toEqual([cut.observedAt, older, cut.observedAt, older]);
  } finally {
    model.close();
    await upstream.stop(true);
  }
});

const nativeToolCut = process.env.ACTIVITY_NATIVE_TOOL_CUT;

test.skipIf(!nativeToolCut)(
  "suppresses stored tool time after a privacy fence",
  async () => {
    const target = new URL(nativeToolCut ?? "");
    const replay = process.env.ACTIVITY_NATIVE_TOOL_REPLAY;
    const evidence = process.env.ACTIVITY_NATIVE_TOOL_EVIDENCE;
    const observedAt = Number(process.env.ACTIVITY_NATIVE_TOOL_OBSERVED);
    if (
      target.protocol !== "http:" ||
      target.hostname !== "127.0.0.1" ||
      !replay ||
      !evidence ||
      !Number.isSafeInteger(observedAt)
    )
      throw new Error(
        "The native tool cut fixture needs a local URL, replay driver and observation."
      );
    const historyHour = Date.parse("2026-12-25T06:00:00Z");
    const range = { ...cut, from: historyHour - 86_400_000, observedAt };
    const sources = sourcesFor([member]);
    sources.intervalRevisions = async function* () {
      yield { host: member.host, sessionId: member.sessionId, revision: "1", certified: true };
    };
    sources.coverage = async (read) => [
      {
        source: "transcripts",
        host: member.host,
        through: read.to,
        state: "complete",
        detail: null,
      },
      { source: "intervals", host: member.host, through: read.to, state: "complete", detail: null },
    ];
    sources.intervals = async function* () {
      yield {
        host: member.host,
        sessionId: member.sessionId,
        classified: { from: cut.from, to: cut.to },
        intervals: [
          { from: cut.from, to: cut.to, state: "work", classifier: "fixture", revision: "1" },
        ],
      };
    };
    const runFixture = (...options: string[]) => {
      const run = Bun.spawnSync(["python3", "-u", replay, ...options], {
        stdout: "inherit",
        stderr: "inherit",
      });
      expect(run.exitCode).toBe(0);
    };
    let armFence = false;
    let deniedProof = false;
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const query = String((await request.clone().formData()).get("query"));
        const fence = armFence && query.startsWith("/* experiment:tool-cut */");
        if (fence) {
          armFence = false;
          runFixture("--mask-only", evidence, String(observedAt));
        }
        const url = new URL(target);
        url.search = new URL(request.url).search;
        const response = await fetch(url, {
          method: "POST",
          headers: {
            "Content-Type": request.headers.get("Content-Type") ?? "application/octet-stream",
            "X-ClickHouse-User": "ts_team",
            "X-ClickHouse-Key": "cut-local-team",
          },
          body: await request.arrayBuffer(),
        });
        const headers = new Headers(response.headers);
        headers.delete("content-length");
        headers.delete("content-encoding");
        if (fence) deniedProof = headers.get("X-ClickHouse-Exception-Code") === "395";
        return new Response(await response.text(), { status: response.status, headers });
      },
    });
    const store = createReader({ TRANSCRIPT_STORE_URL: upstream.url.href });
    const model = registerSurfaces(
      [{ migrations: [...experimentMigrations, ...pullsMigrations], refresh, routes: () => [] }],
      store
    ).openWriter(join(await directories(), "native-tool-fence.sqlite"));
    const handle = createHandler(experimentRoutes({ model, store }), {
      deadlineMs: 40_000,
    });
    // Each refresh writes the coverage again, so each read proves membership after it.
    const read = async (from = cut.from, to = cut.to) => {
      proveMembership(model);
      const window = new URLSearchParams({
        from: new Date(from).toISOString(),
        to: new Date(to).toISOString(),
      });
      const response = await handle(
        new Request(
          `http://localhost/api/v2/activity/experiments/${member.experimentId}?${window}`,
          { headers: { [callerHeader]: "fixture@example.test" } }
        )
      );
      expect(response.status).toBe(200);
      return experimentItemSchema.parse(await response.json());
    };
    const topTools = (page: { roles: { top: { tools: unknown[] }[] }[] }) =>
      page.roles.flatMap(({ top }) => top.flatMap(({ tools }) => tools));
    try {
      await model.refresh(sources, range, AbortSignal.timeout(15_000));
      const history = model.db.query("SELECT class, ms FROM experiment_tool_hours WHERE hour = ?");
      expect(history.all(historyHour)).toEqual([]);
      await model.fillHistory(Date.now() + 15_000, AbortSignal.timeout(15_000));
      expect(history.all(historyHour)).toContainEqual({ class: "github", ms: 1000 });
      const before = await read();
      expect(before.total).toMatchObject({
        tools: [{ class: "git", ms: 1500, starts: 1 }],
        tools_unknown: null,
      });
      expect(before.others.tools).toContainEqual(
        expect.objectContaining({ class: "lean build", ms: 2000 })
      );
      expect(topTools(before)).toContainEqual(expect.objectContaining({ class: "git", ms: 1500 }));
      const start = Date.parse("2026-12-27T06:12:00Z");
      const end = start + 1500;
      expect((await read(start - 1, start + 1)).total).toMatchObject({
        tools: [{ class: "git", ms: 1, starts: 1 }],
        tools_unknown: null,
      });
      expect((await read(end - 1, end + 1)).total).toMatchObject({
        tools: [{ class: "git", ms: 1, starts: 0 }],
        tools_unknown: null,
      });
      expect((await read(end, end + 1)).total).toMatchObject({ tools: [], tools_unknown: null });

      const next = { ...range, observedAt: observedAt + 1 };
      runFixture("--lag-only", "start");
      try {
        await model.refresh(sources, next, AbortSignal.timeout(15_000));
        expect(surfacePreparation(model.db, "experiment")).toMatchObject({
          observedAt,
          reason: expect.stringContaining("replication is behind for experiment_tool_days_at_cut"),
        });
        expect((await read()).total.tools).toEqual(before.total.tools);
      } finally {
        runFixture("--lag-only", "stop");
      }
      armFence = true;
      const unverified = expect.stringContaining("could not verify the saved tool observation");
      expect((await read(start - 1, start + 1)).total).toMatchObject({
        tools: [],
        tools_unknown: unverified,
      });
      expect(deniedProof).toBe(true);
      const page = await read();
      expect(page.total).toMatchObject({ tools: [], tools_unknown: unverified });
      expect(page.cost).toMatchObject({ usd: null, usd_unknown: unverified });
      expect(page.others).toMatchObject({ hosts: [], sessions: null, usd: null, tools: [] });
      expect(topTools(page)).toEqual([]);
      expect(history.all(call.hour)).toContainEqual({ class: "git", ms: 1500 });
      await model.refresh(sources, next, AbortSignal.timeout(15_000));
      expect(surfacePreparation(model.db, "experiment")?.observedAt).toBe(observedAt);
    } finally {
      model.close();
      await upstream.stop(true);
    }
  },
  80_000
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
  expect(page.tools).toMatchObject({ state: "notRead", hosts: [] });
  expect(page.cost).toBeNull();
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

test("a generation with members records an Experiment failure if the membership host read is empty", async () => {
  const result = await firstGeneration([member], { omitHosts: true });
  expect(result.members).toEqual([{ host: member.host, sessionId: member.sessionId }]);
  expect(result.preparation).toMatchObject({
    generation: null,
    observedAt: null,
    failedAt: cut.observedAt,
    reason: expect.any(String),
  });
  expect(result.reads).toEqual([]);
  expect(result.costs).toEqual([]);
  expect(result.tools).toEqual([]);
});

test.each([
  { label: "a one-hour window", from: cut.from },
  { label: "an eight-day window", from: cut.to - 8 * 24 * 3_600_000 },
])("no experiment members means no hours or store queries for $label", async ({ from }) => {
  const result = await firstGeneration([], { range: { ...cut, from } });
  expect(result.members).toEqual([]);
  expect(result.preparation).toMatchObject({
    generation: result.generation,
    observedAt: cut.observedAt,
    completeFrom: null,
    failedAt: null,
    reason: null,
  });
  expect(result.reads).toEqual([]);
  expect(result.costs).toEqual([]);
  expect(result.tools).toEqual([]);
});

test("Experiment history keeps its checkpoint when the published members have no kept hosts", async () => {
  const reads: string[] = [];
  const model = registerSurfaces(
    [{ migrations, refresh, routes: () => [] }],
    storeFor(reads)
  ).openWriter(join(await directories(), "model.sqlite"));
  try {
    const signal = new AbortController().signal;
    const from = cut.from - 3 * 24 * 3_600_000;
    const generation = await model.refresh(sourcesFor([member]), { ...cut, from }, signal);
    const before = surfacePreparation(model.db, "experiment");
    expect(before).toMatchObject({ generation: generation.id, completeFrom: expect.any(Number) });
    expect(model.db.query("SELECT host FROM experiment_read_hosts").all()).toEqual([
      { host: member.host },
    ]);
    expect(reads).toContain(cutHostsSql);
    model.db.run("DELETE FROM experiment_read_hosts");
    const readCount = reads.length;

    await model.fillHistory(Date.now() + 5000, signal);

    expect(surfacePreparation(model.db, "experiment")).toEqual(before);
    const status = model.db
      .query("SELECT failed_waits, reason FROM surface_history_status WHERE surface = 'experiment'")
      .get();
    expect(status).toMatchObject({ failed_waits: 1, reason: expect.any(String) });
    expect(reads).toHaveLength(readCount);
  } finally {
    model.close();
  }
});

test.each([
  ["lagging", "replication is behind for transcripts.loads"],
  ["mixed", "the backend changed"],
  ["queued usage", "replication is behind for transcripts.usage"],
  ["queued reset", "replication is behind for transcripts.resets"],
  ["hidden tool days", null],
  [
    "denied replica status view",
    "replica status is unavailable for the Experiment tool observation",
  ],
] as const)(
  "Experiment history handles %s replica status at the pinned cut",
  async (fault, expectedRefusal) => {
    const range = { ...cut, from: Date.parse("2026-12-25T12:00:00Z") };
    const firstCompleteHour = Date.parse("2026-12-26T00:00:00Z");
    const earlierHour = Date.parse("2026-12-25T18:00:00Z");
    let phase: "initial" | "fault" | "recovered" = "initial";
    let denied = 0;
    const historyObservations: number[] = [];
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const lagging = phase === "fault" && fault === "lagging";
        const queuedTable =
          phase === "fault"
            ? fault === "queued usage"
              ? "transcripts.usage"
              : fault === "queued reset"
                ? "transcripts.resets"
                : null
            : null;
        const healthyBackend = phase === "recovered" ? "restored" : "current";
        let backend = lagging ? "behind" : healthyBackend;
        let answer: readonly object[];
        if (sql.includes("FROM events.activity_replica_status_v1")) {
          const projectedDenial =
            phase === "fault" &&
            fault === "denied replica status view" &&
            sql.includes("experiment_tool_days_at_cut");
          if (projectedDenial) {
            denied++;
            return new Response("Code: 497. ACCESS_DENIED", {
              status: 403,
              headers: {
                "X-ClickHouse-Exception-Code": "497",
                "X-ClickHouse-Server-Display-Name": backend,
              },
            });
          }
          answer = [
            {
              ...readyReplicaProjection,
              experiment_tool_days:
                phase === "fault" && fault === "hidden tool days" ? "unknown" : "ready",
            },
          ];
        } else if (sql.includes("FROM system.replicas")) {
          answer = replicaStatusRows(sql, (name) => ({
            log_pointer: lagging && name === "transcripts.loads" ? "20" : "21",
            queue_size: name === queuedTable ? "1" : "0",
          }));
        } else if (sql === cutHostsSql) {
          const batch = lagging ? 1 : 2;
          answer = [
            {
              host: call.host,
              state: "committed",
              loads: batch,
              batch,
              at: lagging ? cut.to : cut.to + 300_000,
              block: batch,
              hash: String(batch),
            },
          ];
        } else if (sql.startsWith("/* experiment:host-loads */")) {
          const batch = lagging ? "1" : "2";
          answer = [{ host: call.host, starts: batch, latest: batch, open: 0 }];
        } else {
          const row = sql.startsWith("/* experiment:tools */")
            ? toolRow()
            : sql.startsWith("/* experiment:cost */")
              ? costRow()
              : null;
          if (row === null) throw new Error(`Unexpected Experiment history fixture read: ${sql}`);
          const from = Number(form.get("param_from"));
          const to = Number(form.get("param_to"));
          if ("slices" in row && from <= earlierHour && earlierHour < to)
            historyObservations.push(Number(form.get("param_observed")));
          if (phase === "fault" && fault === "mixed") backend = "behind";
          const unavailable =
            backend === "behind" || (queuedTable === "transcripts.usage" && "points" in row);
          const earlier = {
            ...(queuedTable === "transcripts.resets" && "slices" in row ? toolRow(2500, 2) : row),
            hour: earlierHour,
          };
          const available = unavailable ? [row] : [row, earlier];
          answer = available.filter(({ hour }) => from <= hour && hour < to);
        }
        return storeAnswer(answer.map((row) => JSON.stringify(row)).join("\n"), {
          headers: { "X-ClickHouse-Server-Display-Name": backend },
        });
      },
    });
    const store = createReader({ TRANSCRIPT_STORE_URL: upstream.url.href });
    const model = registerSurfaces([{ migrations, refresh, routes: () => [] }], store).openWriter(
      join(await directories(), "replica.sqlite")
    );
    const preparation = () => surfacePreparation(model.db, "experiment");
    const tools = () =>
      model.db.query("SELECT hour, ms FROM experiment_tool_hours ORDER BY hour").values();
    const costs = () =>
      model.db.query("SELECT hour, usd FROM experiment_cost_hours ORDER BY hour").values();
    const toolReplicaCoverage = model.db.query(
      "SELECT state, detail FROM coverage WHERE source = 'events.tool_call_days'"
    );
    try {
      const signal = new AbortController().signal;
      const generation = await model.refresh(
        {
          ...sourcesFor([{ ...member, startedAt: range.from }]),
          proveReplica: store.proveReplica,
        },
        range,
        signal
      );
      const before = preparation();
      if (before === null) throw new Error("The initial Experiment preparation was not saved.");
      expect(before).toMatchObject({
        generation: generation.id,
        observedAt: cut.observedAt,
        completeFrom: firstCompleteHour,
      });
      expect(tools()).toEqual([[call.hour, 1500]]);
      expect(costs()).toEqual([[call.hour, 2.75]]);
      expect(toolReplicaCoverage.get()).toBeNull();

      phase = "fault";
      await model.fillHistory(Date.now() + 5_000, signal);
      const reason =
        expectedRefusal === null
          ? replicaStatusUnavailable
          : `the replica check reported ${expectedRefusal}`;
      expect(preparation()).toEqual(
        expectedRefusal === null ? before : { ...before, historyError: reason }
      );
      if (expectedRefusal === null) {
        expect(toolReplicaCoverage.get()).toEqual({
          state: "unknown",
          detail: replicaStatusUnavailable,
        });
        expect(historyObservations).toEqual([cut.observedAt]);
      }
      expect(tools()).toEqual([[call.hour, 1500]]);
      expect(costs()).toEqual([[call.hour, 2.75]]);
      expect(
        model.db
          .query(
            "SELECT failed_waits, reason FROM surface_history_status WHERE surface = 'experiment'"
          )
          .get()
      ).toEqual({ failed_waits: 1, reason });
      if (fault === "denied replica status view") {
        expect(denied).toBeGreaterThan(0);
        expect(historyObservations).toEqual([]);
      }

      phase = "recovered";
      await model.fillHistory(Date.now() + 5_000, signal);
      expect(preparation()).toEqual({ ...before, completeFrom: null });
      if (fault === "denied replica status view")
        expect(historyObservations).toEqual([cut.observedAt]);
      if (expectedRefusal === null)
        expect(historyObservations).toEqual([cut.observedAt, cut.observedAt]);
      expect(tools()).toEqual([
        [earlierHour, 1500],
        [call.hour, 1500],
      ]);
      expect(costs()).toEqual([
        [earlierHour, 2.75],
        [call.hour, 2.75],
      ]);
    } finally {
      model.close();
      await upstream.stop(true);
    }
  }
);
