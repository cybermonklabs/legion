import type { Database } from "bun:sqlite";
import { openModel, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, surfaceGenerationRead, writeSurfaces } from "../../model/surface-steps";
import type { Params, StoreReader } from "../../sources/store";
import type { Experiment } from "./contract";
import { migrations } from "./index";
import { mergeFactsRefresh } from "./merge-facts";
import { readMerges } from "./merges";

export const at = (isoTime: string) => Date.parse(isoTime);
export const from = at("2026-12-25T00:00:00Z");
export const to = at("2026-12-27T00:00:00Z");
export const cut = {
  from: at("2026-12-24T00:20:00Z"),
  to: at("2026-12-27T06:00:00Z"),
  previous: null,
};
export const longCut = {
  from: at("2026-12-19T06:20:00Z"),
  to: at("2026-12-27T06:40:00Z"),
  previous: null,
};
export const project = "FIXTURE";
export const experiment = "exp-one";
export const runKey = "one-launch-1";
export const repo = "acme/linux-exp-one";
export const launched = '["experiment_path"]';
export const proofDrop = [
  {
    old_path: "Linux/A/Proof.lean",
    new_path: "Linux/A/Proof.lean",
    status: "modified",
    before_count: 1,
    after_count: 0,
    complete: 1,
    declarations: [
      { side: "before", kind: "theorem", name: "Sample.proof", count: 1 },
      { side: "after", kind: "theorem", name: "Sample.proof", count: 0 },
    ],
  },
] as const;

export type Raw = Record<string, unknown>;
export const coverage = (fields: Raw = {}): Raw => ({
  kind: "coverage",
  project,
  experimentId: experiment,
  runKey,
  measure: "proofs",
  registrationVersion: "1",
  repositoryId: 4001,
  repo,
  version: "v1",
  runAt: "2026-12-27 05:00:00.000",
  coveredFrom: "2026-12-19 00:00:00.000",
  coveredUntil: "2026-12-27 06:00:00.000",
  extendedAt: "2026-12-27 05:00:00.000",
  state: "complete",
  reason: null,
  sha: null,
  firstParent: null,
  pr: null,
  prState: null,
  mergedAt: null,
  committedAt: null,
  evidence: null,
  files: [],
  ...fields,
});
export const mergeRow = (
  sha: string,
  pr: number | null,
  mergedAt: string | null,
  fields: Raw = {}
) =>
  coverage({
    kind: "merge",
    coveredFrom: null,
    coveredUntil: null,
    extendedAt: null,
    state: null,
    sha,
    firstParent: `${sha}^`,
    pr,
    mergedAt,
    evidence: "declarations_complete",
    files: proofDrop,
    ...fields,
  });
export const commitRow = (sha: string, prState: string, committedAt: string | null) =>
  mergeRow(sha, null, null, { kind: "commit", prState, committedAt });

export function model(
  members: readonly (string | readonly [string, string])[] = [experiment],
  db = openModel(":memory:", migrations).db
) {
  for (const [index, entry] of members.entries()) {
    const [id, evidence] = typeof entry === "string" ? [entry, launched] : entry;
    db.run(
      "INSERT INTO experiment_memberships VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, ?)",
      [id, `s${index}`, from, evidence]
    );
  }
  return db;
}

export async function refreshed(
  db: Database,
  store: StoreReader,
  {
    scope = [experiment],
    over = cut,
    requestedProject = project,
  }: { scope?: readonly string[]; over?: typeof cut; requestedProject?: string } = {}
) {
  const prepared = await prepareSurfaces(
    db,
    surfaceGenerationRead(db, "experiment_memberships"),
    [mergeFactsRefresh(store, requestedProject)],
    { ...over, observedAt: over.to },
    new AbortController().signal,
    surfaceStepBudgetMs
  );
  writeSurfaces(db, prepared, "g1", over.to, surfaceStepBudgetMs);
  return readMerges(db, scope, from, to, "g1", requestedProject).delivered;
}

export function answering(answers: Record<string, Raw[]> | ((params: Params) => Raw[])) {
  const reads: { sql: string; params: Params }[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    reads.push({ sql, params });
    const rows =
      typeof answers === "function"
        ? answers(params)
        : (answers[String(params.experiment_id)] ?? []);
    for (const raw of rows) yield decode(raw);
  };
  return { reads, store };
}

export const counts = (delivered: Experiment["delivered"]) => ({
  merges: delivered.merges,
  proofs: delivered.proofs,
  unknown: delivered.unknown,
});
export const unknownCounts = { merges: null, proofs: null, unknown: null };
export const numbers = (delivered: Experiment["delivered"]) =>
  delivered.pulls.map((pull) => pull.number);
