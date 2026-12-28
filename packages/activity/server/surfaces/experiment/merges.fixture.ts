import type { Database } from "bun:sqlite";
import { openModel } from "../../model";
import { migrations } from "./index";
import { type MergeDeclaration, type MergeFile, mergeFactsSurface, readMerges } from "./merges";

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
export const proof = "kernel/sched/Proof.lean";

export const prepared = (
  db: Database,
  prepareGeneration: string | null,
  observedAt: number | null,
  { reason = null, failedAt = null }: { reason?: string | null; failedAt?: number | null } = {}
) =>
  db.run("INSERT OR REPLACE INTO surface_preparations VALUES (?, ?, ?, NULL, ?, ?)", [
    mergeFactsSurface,
    prepareGeneration,
    observedAt,
    failedAt,
    reason,
  ]);

export const segmentOf = (name: string, repositoryId: number, registration = "1") =>
  JSON.stringify([repositoryId, name, registration]);

export interface Coverage {
  experiment?: string;
  coverageRepo?: string;
  repositoryId?: number;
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
  }: Coverage = {}
) {
  db.run(
    `INSERT OR REPLACE INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
     VALUES (?, ?, ?, ?, ?, ?, ?)`,
    [
      experiment,
      since,
      until,
      consistent,
      consistent ? key : null,
      consistent ? version : null,
      consistent ? to : null,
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

export function fileWithProof(
  status: string,
  oldPath: string | null,
  newPath: string | null,
  before: number | null,
  after: number | null
): MergeFile {
  const name = (oldPath ?? newPath)?.replaceAll("/", ".") ?? null;
  const declarations: MergeDeclaration[] = [];
  if (before !== null) declarations.push({ side: "before", kind: "theorem", name, count: before });
  if (after !== null) declarations.push({ side: "after", kind: "theorem", name, count: after });
  return {
    old_path: oldPath,
    new_path: newPath,
    status,
    before_count: before,
    after_count: after,
    complete: 1,
    declarations,
  };
}

export const modified = (path: string, before: number | null, after: number | null) =>
  fileWithProof("modified", path, path, before, after);
export const added = (path: string, after: number | null) =>
  fileWithProof("added", null, path, null, after);

export interface Place {
  experiment?: string;
  since?: number;
  factRepo?: string;
  repositoryId?: number;
}

export function files(
  db: Database,
  sha: string,
  kind: string,
  list: readonly MergeFile[],
  {
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
  }: Place = {}
) {
  const segment = segmentOf(factRepo, repositoryId);
  for (const [position, file] of list.entries()) {
    db.run(
      `INSERT INTO experiment_merge_files
         (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
          sorry_before, sorry_after, complete, position, has_declarations, reason)
       VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
      [
        experiment,
        since,
        segment,
        sha,
        kind,
        file.old_path || null,
        file.new_path || null,
        file.status,
        file.before_count,
        file.after_count,
        file.complete,
        position,
        file.declarations === undefined ? 0 : 1,
        file.reason ?? null,
      ]
    );
    for (const [index, declaration] of (file.declarations ?? []).entries())
      db.run(
        `INSERT INTO experiment_merge_declarations
           (experiment_id, requested_since, segment, sha, kind, file_position, declaration_position,
            side, declaration_kind, name, count)
         VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
        [
          experiment,
          since,
          segment,
          sha,
          kind,
          position,
          index,
          declaration.side,
          declaration.kind,
          declaration.name,
          declaration.count,
        ]
      );
  }
}

export function merge(
  db: Database,
  number: number | null,
  mergedAt: string | number | null,
  list: readonly MergeFile[],
  {
    sha = `sha-${number}`,
    attribution = "matched",
    evidence = list.length === 0 ? "no_lean_or_rocq_file" : "declarations_complete",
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
        merged_at, attribution, evidence)
     VALUES (?, ?, ?, ?, 'merge', ?, ?, ?, ?, ?, ?)`,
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
    ]
  );
  files(db, sha, "merge", list, place);
}

export function commit(
  db: Database,
  sha: string,
  prState: string,
  committedAt: string | null,
  list: readonly MergeFile[],
  evidence = list.length === 0 ? "no_lean_or_rocq_file" : "declarations_complete"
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
  project: string | null = "LINUX"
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
