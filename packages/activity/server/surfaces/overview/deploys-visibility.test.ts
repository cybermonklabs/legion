import { Database } from "bun:sqlite";
import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Params, StoreReader } from "../../sources/store";
import type { ReadCut } from "../../sources/types";
import { visibleRepositoriesSql } from "../../sources/visibility";
import type { Git } from "../change-effect/mirror";
import {
  currentDeploysSql,
  deploysMigrations,
  deploysStep,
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

type Merge = { repo: string; number: number; commit: string; receivedAt: number };

/**
 * The store at one moment: every repository's deploys, workflow runs and merge deliveries, and the
 * repositories a project not marked public names, whose runs and deliveries no view shows.
 */
type World = { runs: string[]; merges: Merge[]; hidden: Set<string> };

const deploys = [widgets, hidden].map((repo) => ({
  repo,
  program: "app",
  commit: sha(9),
  deployedAt: String(at("09:00:00")),
}));

function storeOf(world: World, reads: { sql: string; params: Params }[]): StoreReader {
  return async function* read<T>(sql: string, params: Params, decode: (raw: unknown) => T) {
    reads.push({ sql, params });
    const asked = (params.repositories ?? []) as readonly string[];
    const shown = (repo: string) => asked.includes(repo) && !world.hidden.has(repo);
    const observedAt = Number(params.observedAt);
    const rows =
      sql === currentDeploysSql
        ? deploys
        : sql === visibleRepositoriesSql
          ? [...new Set(world.runs)].filter(shown).map((repository) => ({ repository }))
          : sql === mergeCommitsSql
            ? world.merges
                .filter(
                  (row) =>
                    shown(row.repo) &&
                    row.receivedAt >= Number(params.lower) &&
                    row.receivedAt < observedAt
                )
                .map((row) => ({ ...row, receivedAt: String(row.receivedAt) }))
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
  const reads: { sql: string; params: Params }[] = [];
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
  for (const row of world.merges)
    db.run("INSERT INTO pulls_credit VALUES (?, ?, ?, 'DEMO', 'merged', 0)", [
      row.repo,
      row.number,
      `DEMO-${row.number}`,
    ]);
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

/** The tables a refresh at `second` writes after one at `first`, and those a lone refresh at `second` writes. */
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
    .map(({ params }) => [params.repositories, params.lower === 0 ? "whole" : "since"])
    .sort();

test("a repository made private, with nothing else changing, loses its kept merges at the next refresh, as a full read has none", async () => {
  const { incremental, full, reads } = await twoRefreshes(
    { runs: everyRun, merges: quiet, hidden: new Set() },
    { runs: everyRun, merges: quiet, hidden: new Set([hidden]) }
  );
  expect(mergedKeys(full.merged)).toEqual([`${widgets}#1`]);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([
    [[hidden], "whole"],
    [[widgets], "since"],
  ]);
});

test("a repository made public, with nothing else changing, gains the merges it had before at the next refresh, as a full read has them", async () => {
  const { incremental, full, reads } = await twoRefreshes(
    { runs: everyRun, merges: quiet, hidden: new Set([hidden]) },
    { runs: everyRun, merges: quiet, hidden: new Set() }
  );
  expect(mergedKeys(full.merged)).toEqual([`${hidden}#11`, `${widgets}#1`]);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([
    [[hidden], "whole"],
    [[widgets], "since"],
  ]);
});

test("a merge written between two refreshes of shown repositories is read since the kept read, as a full read has it", async () => {
  const world = { runs: everyRun, merges, hidden: new Set<string>() };
  const { incremental, full, reads } = await twoRefreshes(world, world);
  expect(mergedKeys(full.merged)).toEqual([`${hidden}#11`, `${widgets}#1`, `${widgets}#2`]);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([[[hidden, widgets], "since"]]);
});

test("a repository with no workflow run, and so never shown visible, has its merges read whole at each refresh", async () => {
  const world = { runs: [widgets], merges, hidden: new Set<string>() };
  const { incremental, full, reads } = await twoRefreshes(world, world);
  expect(incremental).toEqual(full);
  expect(mergeReads(reads)).toEqual([
    [[hidden], "whole"],
    [[widgets], "since"],
  ]);
});
