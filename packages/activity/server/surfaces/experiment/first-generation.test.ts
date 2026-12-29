import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { replicaStatusUnavailable } from "../../../shared/contract";
import { callerHeader, createHandler } from "../../http";
import { openModel, surfacePreparation, unknownSessionsSource } from "../../model";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import { cutHostsSql } from "../../sources/cut-guard";
import type { ExperimentMembership } from "../../sources/experiments";
import { createReader, type Params, type StoreReader } from "../../sources/store";
import { replicaStatusRows, storeAnswer } from "../../sources/store.fixture";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations as pullsMigrations } from "../pulls/schema";
import { experimentSchema, toolCostCoverageSource } from "./contract";
import { gradeMigrations, gradesRefresh, gradesSql } from "./grades";
import { routes as experimentRoutes } from "./index";
import { readExperiment, readExperimentList } from "./read";
import { migrations, refresh } from "./storage";

const cut = {
  from: Date.parse("2026-12-27T06:00:00Z"),
  to: Date.parse("2026-12-27T07:00:00Z"),
  observedAt: Date.parse("2026-12-27T07:15:00Z"),
};
const call = { host: "experiment-host", sessionId: "session-a", hour: cut.from };
const cost = { ...call, usd: 2.75, unpriced: 0 };
const tool = { ...call, class: "git", ms: 1500, calls: 1 };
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

const directories = temporaryDirectories("experiment-first-generation");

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

function storeFor(reads: string[]): StoreReader {
  return async function* <T>(sql: string, params: Params, decode: (row: unknown) => T) {
    if (sql.startsWith("SELECT host, state, loads, top_batch AS batch")) {
      for (const host of params.hosts as string[])
        yield decode({ host, state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" });
      return;
    }
    reads.push(sql);
    const row = sql.startsWith("/* experiment:cost */")
      ? cost
      : sql.startsWith("/* experiment:tools */")
        ? tool
        : null;
    if (!row) throw new Error(`Unexpected first-generation Experiment read: ${sql}`);
    if (Array.isArray(params.hosts) && params.hosts.includes(row.host)) yield decode(row);
  };
}

async function firstGeneration(
  members: readonly ExperimentMembership[],
  {
    omitHosts = false,
    range = cut,
    transcriptSpans,
    linkedIssueHost,
    experimentStore,
    catalogState,
  }: {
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
  const model = openModel(":memory:", [...migrations, ...gradeMigrations, ...pullsMigrations]);
  const sources = sourcesFor(members, transcriptSpans);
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
        (selection) => readExperiment(model.db, selection)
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
        (selection) => readExperimentList(model.db, selection)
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
  expect({
    sessions: page.total.sessions,
    tools: page.tools?.classes.map(({ class: name, ms, calls }) => ({ name, ms, calls })),
    usd: page.cost?.usd,
  }).toEqual({
    sessions: 1,
    tools: [{ name: "git", ms: 1500, calls: 1 }],
    usd: 2.75,
  });
});

test.each([
  [true, true],
  [false, true],
  [true, false],
  [false, false],
])(
  "the Experiment API explains missing grades (replica unchecked: %s, saved grade: %s)",
  async (statusMissing, hasEarlierGrade) => {
    const experiment = "linux-exp-fixture";
    const gradeSource = "events.graded_runs";
    const pushedAt = cut.from - 3_600_000;
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const form = await request.formData();
        const sql = String(form.get("query")).replaceAll("\r\n", "\n");
        const headers = { "X-ClickHouse-Server-Display-Name": "fixture" };
        if (sql.includes("FROM system.replicas")) {
          const rows = replicaStatusRows(sql, (source) =>
            statusMissing && source === gradeSource ? null : {}
          );
          return storeAnswer(rows.map((row) => JSON.stringify(row)).join("\n"), { headers });
        }
        if (sql !== gradesSql) return new Response(null, { status: 422 });
        if (!hasEarlierGrade) return storeAnswer("", { headers });
        return storeAnswer(
          JSON.stringify({
            repo: `example/${experiment}`,
            ciRun: "grade-1",
            commit: "earlier",
            pushedAt,
            gradedAt: pushedAt + 1,
            functions: 3,
            proofs: 3,
            links: 3,
            points: null,
            verifiedBytes: null,
          }),
          { headers }
        );
      },
    });
    const model = openModel(":memory:", [...migrations, ...gradeMigrations, ...pullsMigrations]);
    try {
      const store = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: upstream.url.href });
      const sources = sourcesFor([{ ...member, experimentId: experiment }]);
      const signal = new AbortController().signal;
      await model.refresh(sources, cut, signal);
      await model.refresh(
        { ...sources, proveReplica: store.proveReplica },
        { ...cut, observedAt: cut.observedAt + 1 },
        signal,
        gradesRefresh(store)
      );
      const handle = createHandler(experimentRoutes({ model, store, sources }));
      const selection = new URLSearchParams({
        experiment,
        from: new Date(cut.from).toISOString(),
        to: new Date(cut.to).toISOString(),
      });
      const reply = await handle(
        new Request(`http://localhost/api/experiment?${selection}`, {
          headers: { [callerHeader]: "fixture@example.test" },
        })
      );
      expect(reply.status).toBe(200);
      const page = experimentSchema.parse(await reply.json());
      expect(page.graded.functionsAdded).toBeNull();
      expect(page.graded.repositories.map(({ before }) => before?.commit)).toEqual(
        hasEarlierGrade ? ["earlier"] : []
      );
      const replica = page.receipt.coverage.find(({ source }) => source === gradeSource);
      if (statusMissing) {
        expect(replica).toMatchObject({ state: "unknown", detail: replicaStatusUnavailable });
        expect(page.graded.reason).toContain(gradeSource);
      } else expect(replica?.state).not.toBe("unknown");
      expect(page.graded.reason).toEqual(expect.any(String));
      if (!hasEarlierGrade) expect(page.graded.reason).toContain(experiment);
    } finally {
      model.close();
      await upstream.stop(true);
    }
  }
);

test.each(["before", "after", "after, then committed"] as const)(
  "Experiment withholds a previously read tool and cost total if a host has an open load (%s)",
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
      } else if (sql.startsWith("/* experiment:tools */")) {
        toolReads += 1;
        yield decode(phase === "baseline" ? tool : { ...tool, ms: 3000 });
      } else if (sql.startsWith("/* experiment:cost */")) {
        yield decode(phase === "baseline" ? cost : { ...cost, usd: 5.5 });
      } else {
        throw new Error(`Unexpected Experiment read: ${sql}`);
      }
    };
    const sources = sourcesFor([member]);
    const model = openModel(":memory:", [...migrations, ...gradeMigrations, ...pullsMigrations]);
    const handle = createHandler(experimentRoutes({ model, store, sources }));
    const selection = new URLSearchParams({
      experiment: member.experimentId,
      from: new Date(cut.from).toISOString(),
      to: new Date(cut.to).toISOString(),
    });
    const read = async () => {
      const result = await handle(
        new Request(`http://localhost/api/experiment?${selection}`, {
          headers: { [callerHeader]: "fixture@example.test" },
        })
      );
      expect(result.status).toBe(200);
      return experimentSchema.parse(await result.json());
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
      const good = await read();
      expect(good.tools?.classes).toContainEqual({
        class: "git",
        ms: 1500,
        calls: 1,
        byRole: { unknown: 1500 },
      });
      expect(good.cost?.usd).toBe(2.75);
      const older = { ...cut, from: cut.from - 3_600_000, observedAt: cut.observedAt + 1 };
      phase = "open";
      await model.refresh(sources, older, signal, steps);
      expect(toolReads).toBe(fence === "before" ? 1 : 2);
      expect(warm()).toEqual({ tools: [{ ms: 1500 }], costs: [{ usd: 2.75 }] });
      expect(surfacePreparation(model.db, "experiment")?.generation).toBe(generation.id);
      const held = await read();
      expect(held.tools).toBeNull();
      expect(held.cost).toBeNull();
      expect(held.receipt.coverage).toContainEqual(
        expect.objectContaining({
          source: toolCostCoverageSource,
          state: "unknown",
          through: good.tools?.through,
          detail: expect.any(String),
        })
      );
      phase = "closed";
      await model.refresh(sources, { ...older, observedAt: older.observedAt + 1 }, signal, steps);
      const recovered = await read();
      expect(recovered.tools?.classes[0]?.ms).toBe(3000);
      expect(recovered.cost?.usd).toBe(5.5);
    } finally {
      model.close();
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
    async *experimentStore(_sql, _params, decode) {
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
  expect(list.experiments).toEqual([]);
  expect(list.receipt.coverage).toContainEqual(
    expect.objectContaining({
      source: "sessions unknown at the cut",
      host: member.host,
      state: "unknown",
      detail: expect.stringContaining("the store has only later session rows"),
    })
  );
  expect(page.tools).toBeNull();
  expect(page.cost).toBeNull();
});

test("the Experiment list warns about an unverified candidate even when it has an issue link", async () => {
  const { page, list, members } = await firstGeneration([], {
    linkedIssueHost: member.host,
    async *experimentStore(_sql, _params, decode) {
      yield decode({
        host: member.host,
        sessionId: "linked-session",
        experimentId: "",
        state: "replaced",
      });
    },
  });
  expect(members).toEqual([]);
  expect(list.experiments).toEqual([]);
  expect(page.receipt.coverage).toContainEqual(
    expect.objectContaining({
      state: "unknown",
      detail: expect.stringMatching(/issue link.*linked-session/),
    })
  );
  expect(list.receipt.coverage).toContainEqual(
    expect.objectContaining({
      host: member.host,
      state: "unknown",
      detail: expect.stringMatching(/later session rows.*linked-session/),
    })
  );
});

test("a missing transcript span on the Experiment host does not make membership unknown", async () => {
  const { page, list } = await firstGeneration([member], {
    transcriptSpans(_cut, _signal, onSessionRow) {
      onSessionRow?.({ host: member.host, sessionId: member.sessionId, state: "rowless" });
      return (async function* () {})();
    },
  });
  expect(page.receipt.coverage).toContainEqual(
    expect.objectContaining({
      state: "unknown",
      detail: expect.stringContaining(member.sessionId),
    })
  );
  expect(list.experiments).toEqual([{ id: member.experimentId, sessions: 1, repository: false }]);
  expect(list.receipt.coverage.map(({ state }) => state)).not.toContain("unknown");
});

test.each(["before migration", "rolled-back writer"] as const)(
  "the Experiment list preserves known choices and does not diagnose a legacy span refusal as a candidate (%s)",
  async (catalogState) => {
    const { page, list } = await firstGeneration([member], {
      catalogState,
      transcriptSpans(_cut, _signal, onSessionRow) {
        onSessionRow?.({ host: member.host, sessionId: member.sessionId, state: "rowless" });
        return (async function* () {})();
      },
    });
    expect(page.receipt.coverage).toContainEqual(
      expect.objectContaining({
        state: "unknown",
        detail: expect.stringContaining(member.sessionId),
      })
    );
    expect(list.experiments).toEqual([{ id: member.experimentId, sessions: 1, repository: false }]);
    expect(list.receipt.coverage).not.toContainEqual(
      expect.objectContaining({ source: unknownSessionsSource, host: member.host })
    );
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
    expect(list.experiments).toEqual([]);
    expect(list.receipt.coverage.map(({ source }) => source)).not.toContain(
      "sessions unknown at the cut"
    );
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

test.each(["lagging", "mixed", "queued usage", "queued reset", "hidden tool days"] as const)(
  "Experiment history handles %s replica status at the pinned cut",
  async (fault) => {
    const range = { ...cut, from: Date.parse("2026-12-25T12:00:00Z") };
    const firstCompleteHour = Date.parse("2026-12-26T00:00:00Z");
    const earlierHour = Date.parse("2026-12-25T18:00:00Z");
    let phase: "initial" | "fault" | "recovered" = "initial";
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
        if (sql.includes("FROM system.replicas")) {
          answer = replicaStatusRows(
            sql,
            (name) =>
              phase === "fault" && fault === "hidden tool days" && name === "events.tool_call_days"
                ? null
                : {
                    log_pointer: lagging && name === "transcripts.loads" ? "20" : "21",
                    queue_size: name === queuedTable ? "1" : "0",
                  },
            ["events.tool_call_days"]
          );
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
        } else {
          const row = sql.startsWith("/* experiment:tools */")
            ? tool
            : sql.startsWith("/* experiment:cost */")
              ? cost
              : null;
          if (row === null) throw new Error(`Unexpected Experiment history fixture read: ${sql}`);
          const from = Number(form.get("param_from"));
          const to = Number(form.get("param_to"));
          if (phase === "fault" && fault === "mixed") backend = "behind";
          const unavailable =
            backend === "behind" || (queuedTable === "transcripts.usage" && row === cost);
          const earlier =
            queuedTable === "transcripts.resets" && row === tool
              ? { ...tool, hour: earlierHour, calls: 2, ms: 2500 }
              : { ...row, hour: earlierHour };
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

      phase = "fault";
      await model.fillHistory(Date.now() + 5_000, signal);
      if (fault === "hidden tool days") {
        expect(preparation()).toEqual({ ...before, completeFrom: null });
        expect(tools()).toEqual([
          [earlierHour, 1500],
          [call.hour, 1500],
        ]);
        expect(
          model.db
            .query("SELECT state, detail FROM coverage WHERE source = ?")
            .get("events.tool_call_days")
        ).toEqual({
          state: "unknown",
          detail: replicaStatusUnavailable,
        });
        return;
      }
      expect(preparation()).toEqual({
        ...before,
        historyError: expect.stringMatching(/the replica check reported/),
      });
      expect(tools()).toEqual([[call.hour, 1500]]);
      expect(costs()).toEqual([[call.hour, 2.75]]);
      expect(
        model.db
          .query("SELECT failed_waits FROM surface_history_status WHERE surface = 'experiment'")
          .get()
      ).toEqual({ failed_waits: 1 });

      phase = "recovered";
      await model.fillHistory(Date.now() + 5_000, signal);
      expect(preparation()).toEqual({ ...before, completeFrom: null });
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
