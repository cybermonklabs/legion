import { Database } from "bun:sqlite";
import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { selectionFrom } from "../../../shared/contract";
import { openModel } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut, Sources } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import type { Git } from "../change-effect/mirror";
import { routes as pullsRoutes } from "../pulls";
import { pullsCoverageSources, pullsListSchema } from "../pulls/contract";
import { migrations as pullsMigrations } from "../pulls/schema";
import { type Credit, queries as pullsQueries } from "../pulls/source";
import { pullsStep } from "../pulls/storage";
import {
  currentDeploysSql,
  deploysMigrations,
  deploysStep,
  mergeCommitsByNumberSql,
  mergeCommitsSql,
  readProduction,
} from "./deploys";

const widgets = "example/widgets";
const hidden = "example/one-app";
const at = (clock: string) => Date.parse(`2026-12-20T${clock}Z`);
const first: ReadCut = {
  from: at("00:00:00"),
  to: at("23:00:00"),
  observedAt: at("23:30:00"),
  previous: null,
};
const second: ReadCut = { ...first, to: at("23:40:00"), observedAt: at("23:45:00") };
const sha = (n: number) => n.toString(16).padStart(40, "a");

type Merge = {
  repo: string;
  number: number;
  commit: string;
  receivedAt: number;
  writtenAt?: number;
};
type DeployRead = { sql: string; params: Params; returned?: string[] };

type World = { runs: string[]; merges: Merge[]; hidden: Set<string> };

const deploys = [widgets, hidden].map((repo) => ({
  repo,
  program: "app",
  commit: sha(9),
  deployedAt: String(at("09:00:00")),
}));

function storeOf(world: World, reads: DeployRead[], omittedDelivery?: Merge): StoreReader {
  return async function* read<T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    const receipt: DeployRead = { sql, params };
    reads.push(receipt);
    const { repository } = params;
    const asked = (params.repositories ??
      (typeof repository === "string" ? [repository] : [])) as readonly string[];
    const shown = (repo: string) => asked.includes(repo) && !world.hidden.has(repo);
    const numbers = params.numbers as readonly number[] | undefined;
    const observedAt = Number(params.observedAt);
    if (sql === mergeCommitsSql || sql === mergeCommitsByNumberSql) {
      const lower = Number(params.lower ?? 0);
      const deliveries = world.merges.filter((row) => {
        const writtenAt = row.writtenAt ?? row.receivedAt;
        return (
          row !== omittedDelivery &&
          shown(row.repo) &&
          (numbers === undefined || numbers.includes(row.number)) &&
          row.receivedAt < observedAt &&
          writtenAt >= lower &&
          writtenAt < observedAt
        );
      });
      receipt.returned = mergedKeys(deliveries);
      for (const { repo, number, commit, receivedAt } of deliveries)
        yield decode({ repo, number, commit, receivedAt: String(receivedAt) });
      return;
    }
    const rows =
      sql === currentDeploysSql
        ? deploys
        : sql === visibleRepositoriesSql
          ? [...new Set(world.runs)].filter(shown).map((repository) => ({ repository }))
          : [];
    for (const row of rows) yield decode(row);
  };
}

function model() {
  const db = new Database(":memory:");
  for (const migration of deploysMigrations) db.run(migration.sql);
  db.run(
    "CREATE TABLE pulls_credit (repo TEXT, number INTEGER, issue_key TEXT, project TEXT, terminal TEXT, terminal_at INTEGER)"
  );
  return db;
}

const noGit: Git = () => Promise.reject(new Error("no repository has a mirror here"));
const mirrors = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "deploys-visibility-"));
afterAll(() => rmSync(mirrors, { recursive: true, force: true }));

async function refresh(db: Database, world: World, cut: ReadCut, last: number | null) {
  const reads: DeployRead[] = [];
  const step = deploysStep({
    store: storeOf(world, reads),
    git: noGit,
    root: mirrors,
    repository: {
      programFolders: () => Promise.reject(new Error("no folder read without a mirror")),
      changedPaths: () => Promise.reject(new Error("no path read without a mirror")),
    },
  });
  db.run("DELETE FROM pulls_credit");
  const observedAt = cut.observedAt ?? cut.to;
  for (const row of world.merges) {
    if (world.hidden.has(row.repo) || row.receivedAt >= observedAt) continue;
    db.run("INSERT INTO pulls_credit VALUES (?, ?, ?, 'DEMO', 'merged', 0)", [
      row.repo,
      row.number,
      `DEMO-${row.number}`,
    ]);
  }
  const write = await step.prepare(cut, new AbortController().signal, {
    db,
    generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
    last:
      last === null
        ? null
        : {
            generation: "kept",
            observedAt: last,
            completeFrom: null,
            failedAt: null,
            reason: null,
          },
    budgetEndsAt: Date.now() + 60_000,
  });
  db.transaction(() => {
    if (typeof write === "function") write(db, "generation-1");
    else write.write(db, "generation-1");
  }).immediate();
  return reads;
}

const tables = (db: Database) => ({
  merged: db.query("SELECT * FROM overview_deploy_merged ORDER BY repo, number").all(),
  placed: db.query("SELECT * FROM overview_deploy_merge ORDER BY repo, number").all(),
  production: readProduction(db, [
    { repository: widgets, number: 1 },
    { repository: widgets, number: 2 },
    { repository: hidden, number: 11 },
  ])?.rows,
});

async function twoRefreshes(before: World, after: World) {
  const kept = model();
  const full = model();
  try {
    await refresh(kept, before, first, null);
    const reads = await refresh(kept, after, second, first.observedAt ?? first.to);
    await refresh(full, after, second, null);
    return { incremental: tables(kept), full: tables(full), reads };
  } finally {
    kept.close();
    full.close();
  }
}

const merges: Merge[] = [
  { repo: widgets, number: 1, commit: sha(1), receivedAt: at("08:00:00") },
  { repo: hidden, number: 11, commit: sha(11), receivedAt: at("08:00:00") },
  { repo: widgets, number: 2, commit: sha(2), receivedAt: at("23:35:00") },
];
const quiet = merges.filter(({ receivedAt }) => receivedAt < (first.observedAt ?? first.to));
const everyRun = [widgets, hidden];
const mergedKeys = (rows: unknown[]) =>
  rows.map((row) => {
    const { repo, number } = row as { repo: string; number: number };
    return `${repo}#${number}`;
  });
const mergeReads = (reads: { sql: string; params: Params }[]) =>
  reads
    .filter(({ sql }) => sql === mergeCommitsSql)
    .map(({ params }) => [params.repositories, params.lower])
    .sort();
const keyedReads = (reads: DeployRead[]) =>
  reads
    .filter(({ sql }) => sql === mergeCommitsByNumberSql)
    .map(({ params, returned }) => [params.repository, params.numbers, returned]);

test("a repository made private, with nothing else changing, loses its kept merges at the next refresh, as a full read has none", async () => {
  const { incremental, full, reads } = await twoRefreshes(
    { runs: everyRun, merges: quiet, hidden: new Set() },
    { runs: everyRun, merges: quiet, hidden: new Set([hidden]) }
  );
  expect(mergedKeys(full.merged)).toEqual([`${widgets}#1`]);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([
    [[hidden], at("23:30:00")],
    [[widgets], at("23:15:00")],
  ]);
  expect(keyedReads(reads)).toEqual([]);
});

test("a repository made public, with nothing else changing, gains the merges it had before at the next refresh, as a full read has them", async () => {
  const { incremental, full, reads } = await twoRefreshes(
    { runs: everyRun, merges: quiet, hidden: new Set([hidden]) },
    { runs: everyRun, merges: quiet, hidden: new Set() }
  );
  expect(mergedKeys(full.merged)).toEqual([`${hidden}#11`, `${widgets}#1`]);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([
    [[hidden], at("23:30:00")],
    [[widgets], at("23:15:00")],
  ]);
  expect(keyedReads(reads)).toEqual([[hidden, [11], [`${hidden}#11`]]]);
});

test("a merge written between two refreshes of shown repositories is read since the kept read, as a full read has it", async () => {
  const world = { runs: everyRun, merges, hidden: new Set<string>() };
  const { incremental, full, reads } = await twoRefreshes(world, world);
  expect(mergedKeys(full.merged)).toEqual([`${hidden}#11`, `${widgets}#1`, `${widgets}#2`]);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([[[hidden, widgets], at("23:15:00")]]);
});

test("a repository with no visibility hint reads only the missing credited numbers on refresh", async () => {
  const world = { runs: [widgets], merges, hidden: new Set<string>() };
  const { incremental, full, reads } = await twoRefreshes(world, world);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([
    [[hidden], at("23:30:00")],
    [[widgets], at("23:15:00")],
  ]);
  expect(keyedReads(reads)).toEqual([[hidden, [11], [`${hidden}#11`]]]);
});

async function publishCredits(
  db: Database,
  cut: ReadCut,
  generation: string,
  credit: number | null,
  {
    refusesCredits = false,
    omittedCredit,
    deliveries = merges,
    omittedDelivery,
    deployReads = [],
  }: {
    refusesCredits?: boolean;
    omittedCredit?: number;
    deliveries?: Merge[];
    omittedDelivery?: Merge;
    deployReads?: DeployRead[];
  } = {}
) {
  const world = { runs: everyRun, merges: deliveries, hidden: new Set<string>() };
  const row: Omit<Credit, "number"> = {
    repo: widgets,
    project: "DEMO",
    issueKey: "DEMO-1",
    terminal: "merged",
    terminalAt: at("08:00:00"),
  };
  const authoritativeCredits: Credit[] = [];
  if (credit === 2)
    authoritativeCredits.push({ ...row, number: 1, terminal: "closed" }, { ...row, number: 1 });
  if (credit !== null) authoritativeCredits.push({ ...row, number: credit });
  const visibleCredits = authoritativeCredits.filter(({ number }) => number !== omittedCredit);
  const creditedNumbers = new Set(visibleCredits.map(({ number }) => number));
  const pullStore: StoreReader = async function* (sql, params, decode) {
    if (sql === pullsQueries.credits) {
      if (refusesCredits) throw new Error("The fixture refused the credit read.");
      for (const credit of visibleCredits) yield decode(credit);
    } else if (sql === pullsQueries.newest || sql === pullsQueries.newestListed) {
      for (const number of creditedNumbers) {
        if (
          sql === pullsQueries.newestListed &&
          !(params.numbers as readonly number[]).includes(number)
        )
          continue;
        yield decode({ repo: widgets, number, newest: null });
      }
    }
  };
  const deployment = deploysStep({
    store: storeOf(world, deployReads, omittedDelivery),
    git: noGit,
    root: mirrors,
    repository: {
      programFolders: () => Promise.reject(new Error("no folder read without a mirror")),
      changedPaths: () => Promise.reject(new Error("no path read without a mirror")),
    },
  });
  const budget = 60_000;
  const steps = [deployment, pullsStep(pullStore)];
  const prepared = await prepareSurfaces(
    db,
    surfaceGenerationRead(db, "experiment_memberships"),
    steps,
    cut,
    new AbortController().signal,
    budget
  );
  return db
    .transaction(() => writeSurfaces(db, prepared, generation, cut.observedAt ?? cut.to, budget))
    .immediate();
}

const deployedMigrations = [...pullsMigrations, ...deploysMigrations];

test("Overview places the Pulls credits that publish at the same observation", async () => {
  const kept = openModel(":memory:", deployedMigrations);
  const cold = openModel(":memory:", deployedMigrations);
  try {
    expect(await publishCredits(kept.db, first, "first", 1)).toHaveLength(2);
    expect(mergedKeys(tables(kept.db).placed)).toEqual([`${widgets}#1`]);
    expect(await publishCredits(kept.db, second, "incremental", 2)).toHaveLength(2);
    expect(await publishCredits(cold.db, second, "cold", 2)).toHaveLength(2);
    const final = tables(kept.db);
    expect(mergedKeys(final.placed)).toEqual([`${widgets}#2`]);
    expect(final.production?.get(`${widgets}#1`)?.reason).toMatch(/could not verify deployment/);
    expect(final.production?.get(`${widgets}#2`)?.reason).toMatch(/mirror holds no copy/);
    const refreshed = tables(cold.db);
    expect(mergedKeys(final.merged)).toEqual([`${widgets}#1`, `${widgets}#2`]);
    expect(mergedKeys(refreshed.merged)).toEqual([`${widgets}#2`]);
    expect(final.placed).toEqual(refreshed.placed);
    expect(final.production).toEqual(refreshed.production);
  } finally {
    kept.close();
    cold.close();
  }
});

test("an omitted Pulls credit and delivery leave the saved Deploys bound available for retry", async () => {
  const model = openModel(":memory:", deployedMigrations);
  const { db } = model;
  const saved = at("23:30:00");
  const observedAt = at("23:45:00");
  const delivery = {
    repo: widgets,
    number: 2,
    commit: sha(2),
    receivedAt: at("23:24:00"),
    writtenAt: at("23:25:00"),
  };
  const deliveries = [...quiet, delivery];
  const savedRead = db.query("SELECT observed FROM overview_deploy_read");
  const pull = db.query(
    "SELECT repo, number, terminal FROM pulls_credit WHERE repo = ? AND number = ?"
  );
  const placedMerge = db.query("SELECT * FROM overview_deploy_merge WHERE repo = ? AND number = ?");
  try {
    expect(await publishCredits(db, first, "seed", 1, { deliveries: quiet })).toHaveLength(2);
    expect(mergedKeys(tables(db).placed)).toEqual([`${widgets}#1`]);
    db.run("DELETE FROM overview_deploy_read");
    db.run("INSERT INTO overview_deploy_read (observed, repositories) VALUES (?, ?)", [
      saved,
      JSON.stringify([widgets]),
    ]);

    expect(
      await publishCredits(db, second, "omitted", 2, {
        deliveries,
        omittedCredit: 2,
        omittedDelivery: delivery,
      })
    ).toHaveLength(2);
    expect(pull.get(widgets, 2)).toBeNull();
    expect(mergedKeys(tables(db).merged)).not.toContain(`${widgets}#2`);
    expect(placedMerge.get(widgets, 2)).toBeNull();
    const observedAfterOmission = savedRead.get();
    expect(observedAfterOmission).toEqual({ observed: saved });

    const overlapReads: DeployRead[] = [];
    const store = storeOf({ runs: everyRun, merges: deliveries, hidden: new Set() }, overlapReads);
    const signal = new AbortController().signal;
    for (const lower of [at("23:30:00"), at("23:15:00")]) {
      await Array.fromAsync(
        store(mergeCommitsSql, { repositories: [widgets], lower, observedAt }, (row) => row, signal)
      );
    }
    expect(overlapReads.map(({ returned }) => returned)).toEqual([[], [`${widgets}#2`]]);

    const deployReads: DeployRead[] = [];
    expect(await publishCredits(db, second, "retry", 2, { deliveries, deployReads })).toHaveLength(
      2
    );
    expect(deployReads.flatMap(({ returned }) => returned ?? [])).toContain(`${widgets}#2`);
    expect(pull.get(widgets, 2)).toEqual({ repo: widgets, number: 2, terminal: "merged" });
    expect(placedMerge.get(widgets, 2)).toEqual({
      repo: widgets,
      number: 2,
      commit_sha: delivery.commit,
      merged_at: at("23:24:00"),
      affected: null,
      deployed: null,
      reason: expect.stringMatching(/mirror holds no copy/),
    });
    expect(savedRead.get()).toEqual({ observed: saved });
  } finally {
    model.close();
  }
});

test.each(["read", "write"])(
  "Overview keeps its last publication when Pulls cannot %s",
  async (failure) => {
    const model = openModel(":memory:", deployedMigrations);
    try {
      expect(await publishCredits(model.db, first, "first", 1)).toHaveLength(2);
      const before = tables(model.db);
      if (failure === "write")
        model.db.run(`CREATE TRIGGER refuse_pull_publication BEFORE INSERT ON pulls_cut
          BEGIN SELECT RAISE(ABORT, 'The fixture refused the Pulls publication.'); END`);
      expect(
        await publishCredits(model.db, second, "failed", 2, { refusesCredits: failure === "read" })
      ).toEqual([]);
      expect(tables(model.db)).toEqual(before);
      expect(
        model.db.query("SELECT number FROM pulls_credit WHERE terminal = 'merged'").all()
      ).toEqual([{ number: 1 }]);
      expect(
        model.db
          .query(`SELECT surface, generation_id AS generation FROM surface_preparations
            WHERE failed_at = ? ORDER BY surface`)
          .all(second.observedAt ?? second.to)
      ).toEqual([
        { surface: "overview-deploys", generation: "first" },
        { surface: "pulls", generation: "first" },
      ]);
    } finally {
      model.close();
    }
  }
);

test("a missed Pulls credit leaves the list's coverage unknown", async () => {
  const sources: Sources = {
    async *issues() {},
    async *memberships() {},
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
  const url = new URL(
    "http://localhost/api/pulls?from=2026-12-20T00:00:00.000Z&to=2026-12-20T23:00:00.000Z"
  );
  const selection = selectionFrom(url.searchParams);

  async function readList(credit: number | null, omittedCredit?: number) {
    const model = openModel(":memory:", deployedMigrations);
    const request = new Request(url);
    try {
      const generation = await model.refresh(sources, first, request.signal);
      await publishCredits(model.db, first, generation.id, credit, { omittedCredit });
      const route = pullsRoutes({ model }).find(({ path }) => path === url.pathname);
      if (route === undefined) throw new Error("The Pulls list route was not registered.");
      const result = pullsListSchema.parse(
        await route.handle({
          url,
          request,
          signal: request.signal,
          caller: "fixture",
          selection,
          params: {},
        })
      );
      return {
        rows: result.rows,
        creditCoverage: result.receipt.coverage.find(
          ({ source }) => source === pullsCoverageSources.credit
        ),
      };
    } finally {
      model.close();
    }
  }

  const full = await readList(1);
  const omitted = await readList(1, 1);
  const empty = await readList(null);

  expect(full.rows.map(({ repo, number, issues }) => ({ repo, number, issues }))).toEqual([
    { repo: widgets, number: 1, issues: ["DEMO-1"] },
  ]);
  expect(omitted.rows).toEqual([]);
  expect(empty.rows).toEqual(omitted.rows);
  expect(empty.creditCoverage?.state).toBe(omitted.creditCoverage?.state);
  expect(omitted.creditCoverage).toMatchObject({
    state: "unknown",
    detail: expect.stringMatching(/\b(?:complete(?:ness)?|every|missing)\b/i),
  });
  expect(full.creditCoverage).toMatchObject({
    state: "partial",
    detail: expect.stringMatching(/\b(?:complete(?:ness)?|every|missing)\b/i),
  });
});
