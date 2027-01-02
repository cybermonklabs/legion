import type { Database } from "bun:sqlite";
import { openModel } from "../../model";
import { migrations } from "./index";
import { compactMergeAnswer, decodeMergeFactRow, mergeFactsWriter } from "./merge-facts";
import { project as fixtureProject, mergeRow, type Raw } from "./merge-facts.fixture";
import { mergeFactsSurface, readMerges } from "./merges";

export const at = (isoTime: string) => Date.parse(isoTime);
export const from = at("2026-12-25T00:00:00Z");
export const to = at("2026-12-27T00:00:00Z");
export const hour = 3_600_000;
export const generation = "g2";
export const repo = "acme/linux-exp-one";
export const experimentId = "linux-exp-one";
export const experiments = [experimentId];
export const runKey = "one-launch-1";
export const launched = '["experiment_path"]';
export const word = (value: number) => new RegExp(`\\b${value}\\b`);
export const standalone = (value: number) => new RegExp(`(?<![\\w.,:-])${value}(?![\\w.,:-])`);

export const prepared = (
  db: Database,
  prepareGeneration: string | null,
  observedAt: number | null,
  { reason = null, failedAt = null }: { reason?: string | null; failedAt?: number | null } = {}
) =>
  db.run("INSERT OR REPLACE INTO surface_preparations VALUES (?, ?, ?, NULL, ?, ?)", [
    mergeFactsSurface(fixtureProject),
    prepareGeneration,
    observedAt,
    failedAt,
    reason,
  ]);

export interface Coverage {
  experiment?: string;
  coverageRepo?: string;
  repositoryId?: number | null;
  since?: number;
  until?: number;
  consistent?: 0 | 1;
  row?: boolean;
  state?: string | null;
  coveredFrom?: number | null;
  coveredUntil?: number | null;
  reason?: string | null;
  key?: string;
  version?: string;
  runAt?: number;
}

export function covered(
  db: Database,
  {
    experiment = experimentId,
    coverageRepo = repo,
    repositoryId = 4001,
    since = from - 24 * hour,
    until = to + hour,
    consistent = 1,
    row = true,
    state = "complete",
    coveredFrom = from - 24 * hour,
    coveredUntil = to + hour,
    reason = null,
    key = runKey,
    version = "v1",
    runAt = to,
  }: Coverage = {}
) {
  db.run(
    `INSERT OR REPLACE INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at, project)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
    [
      experiment,
      since,
      until,
      consistent,
      consistent ? key : null,
      consistent ? version : null,
      consistent ? runAt : null,
      fixtureProject,
    ]
  );
  if (consistent && row)
    db.run(
      `INSERT OR REPLACE INTO experiment_merge_coverage
         (experiment_id, requested_since, segment, repository_id, repo, registration_version,
          measure, covered_from, covered_until, extended_at, state, reason)
       VALUES (?, ?, ?, ?, ?, '1', 'proofs', ?, ?, NULL, ?, ?)`,
      [
        experiment,
        since,
        JSON.stringify([repositoryId, coverageRepo, "1", "proofs"]),
        repositoryId,
        coverageRepo,
        coveredFrom,
        coveredUntil,
        state,
        reason,
      ]
    );
}

export const member = (db: Database, id: string, evidence = launched, session = id) =>
  db.run("INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, ?)", [
    id,
    session,
    from,
    evidence,
  ]);

export function model({ read = true, cover = true }: { read?: boolean; cover?: boolean } = {}) {
  const { db } = openModel(":memory:", migrations);
  member(db, "linux-exp-one");
  member(db, "spruce-two");
  if (read) prepared(db, generation, to);
  if (cover) covered(db);
  return db;
}

function seedFacts(db: Database, experiment: string, since: number, rows: readonly Raw[]) {
  const answer = compactMergeAnswer(
    fixtureProject,
    experiment,
    since,
    to + hour,
    rows.map(decodeMergeFactRow)
  );
  if (!answer.consistent) throw new Error("Expected consistent merge facts fixture rows.");
  mergeFactsWriter(db)(answer);
}

/** One merge of a pull request, as the scoped merge facts give it: its number, sha and merge time. */
export function merge(
  db: Database,
  number: number | null,
  mergedAt: string | number | null | readonly [string, string],
  {
    sha = `sha-${number}`,
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
  }: {
    sha?: string;
    experiment?: string;
    since?: number;
    factRepo?: string;
    repositoryId?: number;
  } = {}
) {
  const times = typeof mergedAt === "object" && mergedAt !== null ? mergedAt : [mergedAt];
  const rows = times.map((time) =>
    mergeRow(sha, number, typeof time === "number" ? new Date(time).toISOString() : time, {
      experimentId: experiment,
      repo: factRepo,
      repositoryId,
    })
  );
  seedFacts(db, experiment, since, rows);
}

export const read = (
  db: Database,
  names: readonly string[] = experiments,
  project: string | null = fixtureProject
) => readMerges(db, names, from, to, generation, project ?? undefined);

/** The window's merge count, null while it is unknown. */
export const merges = (db: Database, names?: readonly string[], project?: string | null) =>
  read(db, names, project).mergedPulls.merges;
