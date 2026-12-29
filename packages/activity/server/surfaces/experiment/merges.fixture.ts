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
export const proof = "orchard/lantern/Proof.lean";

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

interface Declaration {
  side: "before" | "after";
  kind: "theorem" | "def";
  name: string;
  count: number;
}

export interface File {
  oldPath: string | null;
  newPath: string | null;
  status: string;
  before: number | null;
  after: number | null;
  complete?: 0 | 1;
  declarationKind?: Declaration["kind"];
  declarations?: readonly Declaration[];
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

const evidenceFor = (files: readonly File[]) =>
  files.length === 0 ? "no_lean_or_rocq_file" : "declarations_complete";

function declarationsOf(file: File): readonly Declaration[] {
  if (file.declarations !== undefined) return file.declarations;
  const name = (file.oldPath ?? file.newPath ?? "sample").replace(/[^A-Za-z0-9_]/g, "_");
  const sides = [
    ["before", file.oldPath, file.before],
    ["after", file.newPath, file.after],
  ] as const;
  return sides.flatMap(([side, path, count]) =>
    count !== null && (path?.endsWith(".lean") || path?.endsWith(".v"))
      ? [{ side, kind: file.declarationKind ?? "theorem", name, count }]
      : []
  );
}

export function declarationFiles(list: readonly File[]) {
  return list.map((file) => ({
    old_path: file.oldPath ?? "",
    new_path: file.newPath ?? "",
    status: file.status,
    before_count: file.before,
    after_count: file.after,
    complete: file.complete ?? 1,
    declarations: declarationsOf(file),
  }));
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

export function merge(
  db: Database,
  number: number | null,
  mergedAt: string | number | null | readonly [string, string],
  list: readonly File[],
  {
    sha = `sha-${number}`,
    experiment = experimentId,
    since = from - 24 * hour,
    factRepo = repo,
    repositoryId = 4001,
    evidence = evidenceFor(list),
  }: {
    sha?: string;
    experiment?: string;
    since?: number;
    factRepo?: string;
    repositoryId?: number;
    evidence?: string;
  } = {}
) {
  const files = declarationFiles(list);
  const times = typeof mergedAt === "object" && mergedAt !== null ? mergedAt : [mergedAt];
  const rows = times.map((time) =>
    mergeRow(sha, number, typeof time === "number" ? new Date(time).toISOString() : time, {
      experimentId: experiment,
      repo: factRepo,
      repositoryId,
      evidence,
      files,
    })
  );
  seedFacts(db, experiment, since, rows);
}

export function commit(
  db: Database,
  sha: string,
  prState: string,
  committedAt: string | null,
  list: readonly File[],
  evidence: string = evidenceFor(list)
) {
  const row = mergeRow(sha, null, null, {
    kind: "commit",
    experimentId,
    repo,
    prState,
    committedAt,
    evidence,
    files: declarationFiles(list),
  });
  seedFacts(db, experimentId, from - 24 * hour, [row]);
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
