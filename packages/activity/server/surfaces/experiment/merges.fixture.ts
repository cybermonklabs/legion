import type { Database } from "bun:sqlite";
import { openModel } from "../../model";
import { migrations } from "./index";
import { project as fixtureProject } from "./merge-facts.fixture";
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
export const proof = "kernel/sched/Proof.lean";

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

const segmentOf = (name: string, repositoryId: number | null, registration = "1") =>
  JSON.stringify([repositoryId, name, registration]);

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
        segmentOf(coverageRepo, repositoryId),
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
  member(db, "linux-exp-two");
  if (read) prepared(db, generation, to);
  if (cover) covered(db);
  return db;
}

export interface File {
  oldPath: string | null;
  newPath: string | null;
  status: string;
  before: number | null;
  after: number | null;
  complete?: 0 | 1;
}
export const modified = (path: string, before: number | null, after: number | null): File => ({
  oldPath: path,
  newPath: path,
  status: "modified",
  before,
  after,
});
export const added = (path: string, after: number | null): File => ({
  oldPath: null,
  newPath: path,
  status: "added",
  before: null,
  after,
});
export const removed = (path: string, before: number | null): File => ({
  oldPath: path,
  newPath: null,
  status: "deleted",
  before,
  after: null,
});
export const moved =
  (status: string) =>
  (
    oldPath: string | null,
    newPath: string | null,
    before: number | null,
    after: number | null
  ) => ({
    oldPath,
    newPath,
    status,
    before,
    after,
  });
export const renamed = moved("renamed");
export const copied = moved("copied");

const hasProofSide = (files: readonly File[]) =>
  files.some((file) =>
    [file.oldPath, file.newPath].some(
      (path) => path?.split("/").at(-1) === "Proof.lean" && !path.startsWith("LinuxProof/")
    )
  );

interface Place {
  experiment?: string;
  since?: number;
  factRepo?: string;
  repositoryId?: number | null;
}

function files(
  db: Database,
  sha: string,
  kind: string,
  list: readonly File[],
  {
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
  }: Place = {}
) {
  for (const file of list)
    db.run(
      `INSERT INTO experiment_merge_files
         (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
          sorry_before, sorry_after, complete)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      [
        experiment,
        since,
        segmentOf(factRepo, repositoryId),
        sha,
        kind,
        file.oldPath,
        file.newPath,
        file.status,
        file.before,
        file.after,
        file.complete ?? 1,
      ]
    );
}

export function merge(
  db: Database,
  number: number | null,
  mergedAt: string | number | null,
  list: readonly File[],
  {
    sha = `sha-${number}`,
    attribution = "matched",
    evidence = hasProofSide(list) ? "complete" : "no_proof_path",
    ...place
  }: { sha?: string; attribution?: string; evidence?: string } & Place = {}
) {
  const {
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
  } = place;
  db.run(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
        merged_at, attribution, evidence, candidate_numbers)
     VALUES (?, ?, ?, ?, 'merge', ?, ?, ?, ?, ?, ?, ?)`,
    [
      experiment,
      since,
      segmentOf(factRepo, repositoryId),
      sha,
      repositoryId,
      factRepo,
      number,
      typeof mergedAt === "string" ? at(mergedAt) : mergedAt,
      attribution,
      evidence,
      JSON.stringify(number === null ? [] : [number]),
    ]
  );
  files(db, sha, "merge", list, place);
}

export function commit(
  db: Database,
  sha: string,
  prState: string,
  committedAt: string | null,
  list: readonly File[],
  evidence = hasProofSide(list) ? "complete" : "no_proof_path"
) {
  db.run(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, pr_state,
        committed_at, evidence)
     VALUES (?, ?, ?, ?, 'commit', 4001, ?, ?, ?, ?)`,
    [
      experimentId,
      from - 24 * hour,
      segmentOf(repo, 4001),
      sha,
      repo,
      prState,
      committedAt === null ? null : at(committedAt),
      evidence,
    ]
  );
  files(db, sha, "commit", list);
}

export const read = (
  db: Database,
  names: readonly string[] = experiments,
  project: string | null = fixtureProject
) => readMerges(db, names, from, to, generation, project ?? undefined);

export const counts = (db: Database, names?: readonly string[], project?: string | null) => {
  const { delivered } = read(db, names, project);
  return {
    merges: delivered.merges,
    proofs: delivered.proofs,
    proofChanges: delivered.proofChanges,
    unknown: delivered.unknown,
  };
};
export const unknownCounts = { merges: null, proofs: null, proofChanges: null, unknown: null };
