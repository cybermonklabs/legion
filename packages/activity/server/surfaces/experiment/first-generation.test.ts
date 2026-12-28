import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { openModel, surfacePreparation } from "../../model";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { ExperimentMembership } from "../../sources/experiments";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { registerSurfaces } from "../../surface-registry";
import { migrations as pullsMigrations } from "../pulls/schema";
import { gradeMigrations } from "./grades";
import { readExperiment } from "./read";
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
    experimentStore,
  }: {
    omitHosts?: boolean;
    range?: typeof cut;
    transcriptSpans?: Sources["transcriptSpans"];
    experimentStore?: StoreReader;
  } = {}
) {
  const reads: string[] = [];
  const [step] = refresh(storeFor(reads));
  if (!step) throw new Error("The Experiment surface has no refresh step.");
  const model = openModel(":memory:", [...migrations, ...gradeMigrations, ...pullsMigrations]);
  const sources = sourcesFor(members, transcriptSpans);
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
  const { page, members } = await firstGeneration([], {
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
  expect(page.tools).toBeNull();
  expect(page.cost).toBeNull();
});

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
