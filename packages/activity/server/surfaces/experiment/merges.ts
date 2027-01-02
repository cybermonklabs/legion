import type { Database } from "bun:sqlite";
import { Buffer } from "node:buffer";
import { experimentScopeOf } from "../../../shared/contract";
import { labelExperimentId } from "../../../shared/experiment-label";
import { floorMillis, utcNanos } from "../../../shared/experiment-window";
import { type SurfacePreparation, type SurfaceStepContext, surfacePreparation } from "../../model";
import { type ExperimentMembers, publishedExperimentMembers } from "../../model/surface-steps";
import { type Bindings, iso, keptRead, type SurfaceSource, surfaceSource } from "../../selection";
import type { Experiment, MergeKind } from "./contract";
import {
  type DeclarationGap,
  declarationConflictComparison,
  hasComparedFileList,
  isDeclarationEvidence,
} from "./proof-declarations";

type Delivered = Experiment["delivered"];

/** The refresh preparation key for one project's merge facts. */
export function mergeFactsSurface(project: string): string {
  return `experiment-merges:${project}`;
}

/**
 * The text of a repository and period whose merge coverage the scoped merge facts read does not
 * show as complete, where the read gives no reason of its own.
 */
export const coverageNotVerified = "Merge coverage for this repository and period is not verified.";

const deliveredRule =
  "A delivered proof is a merged pull request linked to the experiment's launch. A Lean or Rocq proof paired by name counts if it loses a placeholder. Unpaired declarations with the same last name form a group. The group counts if its total placeholder count falls or its new zero-placeholder declarations outnumber its deleted declarations. Each qualifying merge counts once, however many sources or experiments name it. A merge can change a proof without adding one. Direct pushes are shown separately and add nothing to the counts. The scoped merge facts must cover the full period. Missing, incomplete or contradictory declaration comparisons leave the proof count unknown. The grades beside the counts show what verification found when grades are available.";

const experimentIdRule = "^[a-z][a-z0-9-]{1,29}$";
const experimentIdForm = new RegExp(experimentIdRule);
const legacyProofFilename = (path: string | null) =>
  path !== null && /(^|\/)Proof\.lean$/.test(path) && !path.startsWith("LinuxProof/");
const dayMs = 86_400_000;
const clock = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});
/** A time as the page prints it, such as "27 Dec, 02:16 UTC". */
export const time = (ms: number) => `${clock.format(ms)} UTC`;

/** The ID the scoped merge facts read takes for an experiment, or why it takes none. */
export type ExperimentId =
  | { experimentId: string; reason: null }
  | { experimentId: null; reason: string };

/** The project and experiment ID of a project label's key (`experimentLabelKey`), or null. */
function labelKeyOf(id: string) {
  const scope = experimentScopeOf([id]);
  if (scope.kind !== "label") return null;
  const experimentId = labelExperimentId(scope.label);
  return experimentId === null ? null : { project: scope.project, experimentId };
}

/**
 * The experiment membership rows a refresh step reads at prepare time: the generation's own, so an
 * experiment new in this refresh is read in it, or the published rows where the caller gives none.
 */
export const generationMembers = (generation: SurfaceStepContext["generation"]) =>
  generation.experimentMemberships?.() ?? publishedExperimentMembers;

/**
 * The ID the scoped merge facts read is asked for, for an experiment of the read model: the one
 * place that chooses it. A launch gives its ID, unchanged, when every member session carries the
 * launcher's evidence, `experiment_path` or `experiment_tag`, and the ID matches the launcher's
 * rule `^[a-z][a-z0-9-]{1,29}$`. A project's label, keyed `<KEY>/experiment:<id>`
 * (`experimentLabelKey`), gives the label's ID when every member session carries the label's
 * evidence `issue_label`. Any other experiment, such as one named by a repository path, a trial
 * folder or mixed evidence, has none, and `reason` says why: it has no launcher or project label,
 * or its ID does not match the rule. The read resolves the run key; nothing here computes one.
 * `members` selects the membership rows it judges: the published ones unless a refresh step gives
 * the generation's own (`SurfaceStepContext.generation.experimentMemberships`).
 */
export function experimentIdOf(
  db: Database,
  id: string,
  members: ExperimentMembers = publishedExperimentMembers
): ExperimentId {
  const label = labelKeyOf(id);
  const sessions = db
    .query<{ sessions: number; labelled: number | null }, [string, string, string]>(
      `SELECT count(*) AS sessions,
         sum(CASE WHEN json_valid(evidence) THEN
           CASE WHEN json_array_length(evidence) > 0 AND NOT EXISTS (
             SELECT 1 FROM json_each(evidence) WHERE value IS NOT ?2 AND value IS NOT ?3
           ) THEN 1 ELSE 0 END
         ELSE 0 END) AS labelled
       FROM (${members}) WHERE experiment_id = ?1`
    )
    .get(
      id,
      label === null ? "experiment_path" : "issue_label",
      label === null ? "experiment_tag" : "issue_label"
    );
  if (!sessions || sessions.sessions === 0 || sessions.labelled !== sessions.sessions)
    return {
      experimentId: null,
      reason:
        label === null
          ? `${id} has no launcher label: not every member session carries the launcher's experiment_path or experiment_tag evidence`
          : `${id} has no project label: not every member session carries the label's issue_label evidence`,
    };
  if (label !== null) return { experimentId: label.experimentId, reason: null };
  if (!experimentIdForm.test(id))
    return {
      experimentId: null,
      reason: `${id} does not match the launcher's experiment ID rule ${experimentIdRule}`,
    };
  return { experimentId: id, reason: null };
}

/**
 * The experiment IDs that `project`'s scoped merge facts and grade reads are asked for, as
 * `experimentIdOf` gives them, each once: a launch and its project's label of the same ID are one
 * experiment, and each read keeps one answer for an ID and piece. Another project's label is not
 * read for `project`. `members` selects the membership rows, as for `experimentIdOf`.
 */
export function experimentIdsOf(
  db: Database,
  project: string,
  members: ExperimentMembers = publishedExperimentMembers
): string[] {
  const ids = new Set<string>();
  for (const { id } of db
    .query<{ id: string }, []>(`SELECT DISTINCT experiment_id AS id FROM (${members})`)
    .all()) {
    const label = labelKeyOf(id);
    if (label !== null && label.project !== project) continue;
    const { experimentId } = experimentIdOf(db, id, members);
    if (experimentId !== null) ids.add(experimentId);
  }
  return [...ids].sort();
}

interface ReadRow {
  since: number;
  until: number;
  consistent: number;
  runKey: string | null;
  version: string | null;
  runAt: number | null;
}

interface SourceRow {
  since: number;
  segment: string;
  repositoryId: number;
  repo: string;
  registration: string | null;
  recorded: number;
  state: string | null;
  coveredFrom: number | null;
  coveredUntil: number | null;
  reason: string | null;
}

interface FactRow {
  experimentId: string;
  since: number;
  segment: string;
  sha: string;
  kind: "merge" | "commit";
  repositoryId: number;
  repo: string;
  registration: string | null;
  runKey: string;
  number: number | null;
  candidateNumbers: string | null;
  mergedAt: number | null;
  attribution: string | null;
  prState: string | null;
  committedAt: number | null;
  conflictingCommitTimes: number | null;
  evidence: string;
  comparison: string | null;
  declarationKind: MergeKind | null;
  declarationGap: DeclarationGap | null;
}

interface FileRow {
  experimentId: string;
  since: number;
  segment: string;
  sha: string;
  kind: string;
  oldPath: string | null;
  newPath: string | null;
  status: string;
  complete: number;
  reason: string | null;
  hasProofDeclaration: number;
}

const factKey = (row: {
  experimentId: string;
  since: number;
  segment: string;
  sha: string;
  kind: string;
}) => JSON.stringify([row.experimentId, row.since, row.segment, row.sha, row.kind]);
const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
const mergeCount = (n: number) => plural(n, "merge", "merges");

const gapWords = {
  attribution: (n: number) => `the facts do not settle the pull request of ${mergeCount(n)}`,
  comparison_unavailable: (n: number) =>
    `the collector could not compare the files of ${mergeCount(n)} (comparison_unavailable)`,
  count: (n: number) => `a proof file or declaration of ${mergeCount(n)} has no count`,
  declarations: (n: number) => `the facts give ${mergeCount(n)} no declaration evidence`,
  name: (n: number) => `a proof declaration in ${mergeCount(n)} has no readable name`,
  files: (n: number) => `the facts do not say the file list of ${mergeCount(n)} is complete`,
  fit: (n: number) =>
    `the status, paths and evidence of the files of ${mergeCount(n)} do not fit together`,
  saved: (n: number) =>
    `a fresh read with declaration evidence is needed to verify the files of ${mergeCount(n)}`,
  unresolved: (n: number) =>
    `${plural(n, "commit", "commits")} whose pull request is not resolved touch${n === 1 ? "es" : ""} a proof file, or may`,
};
type Gap = keyof typeof gapWords;
type RevisionGap = Exclude<Gap, "unresolved">;
type MissingComparison = "saved" | "declarations" | "comparison_unavailable";

const hasLegacyProofFilename = (file: FileRow) =>
  (file.status !== "copied" && legacyProofFilename(file.oldPath)) ||
  legacyProofFilename(file.newPath);

type ComparedFact = FactRow & { comparison: string; declarationKind: MergeKind };

const isDeclarationConflict = (fact: FactRow) =>
  fact.evidence === "disagree" &&
  fact.declarationKind === "unknown" &&
  fact.declarationGap === "fit";

function recordsDeclarationFiles(comparison: string, evidence: string) {
  try {
    const parsed: unknown = JSON.parse(comparison);
    if (!Array.isArray(parsed)) return false;
    const [tag, files] = parsed;
    return (
      tag === evidence &&
      Array.isArray(files) &&
      hasComparedFileList(evidence, files.length) &&
      files.every((encoded: unknown) => {
        if (typeof encoded !== "string") return false;
        const file: unknown = JSON.parse(encoded);
        return (
          Array.isArray(file) &&
          file.length === 7 &&
          (file[5] === 0 || (file[5] === 1 && Array.isArray(file[6])))
        );
      })
    );
  } catch {
    return false;
  }
}

const hasDeclarationComparison = (fact: FactRow): fact is ComparedFact =>
  fact.comparison !== null &&
  fact.declarationKind !== null &&
  ((isDeclarationEvidence(fact.evidence) &&
    recordsDeclarationFiles(fact.comparison, fact.evidence)) ||
    (fact.comparison === declarationConflictComparison && isDeclarationConflict(fact)));

const usesDeclarationEvidence = (fact: FactRow) =>
  isDeclarationEvidence(fact.evidence) || isDeclarationConflict(fact);

function agreeingEvidence(group: readonly FactRow[]): {
  agreeing: readonly ComparedFact[];
  gap: "fit" | MissingComparison | null;
} {
  const compared: ComparedFact[] = [];
  let missing: MissingComparison | null = null;
  for (const fact of group) {
    if (hasDeclarationComparison(fact)) {
      compared.push(fact);
    } else if (fact.comparison === null && fact.declarationGap === "declarations") {
      if (missing !== "saved") missing = "declarations";
    } else if (fact.declarationGap === "comparison_unavailable") {
      missing ??= "comparison_unavailable";
    } else {
      missing = "saved";
    }
  }
  if (missing !== null) return { agreeing: [], gap: missing };

  const sources = new Map<string, ComparedFact[]>();
  for (const fact of compared) {
    const key = JSON.stringify([fact.repositoryId, fact.repo, fact.registration]);
    const observations = sources.get(key);
    if (observations === undefined) sources.set(key, [fact]);
    else observations.push(fact);
  }

  const agreeing: ComparedFact[] = [];
  let gap: "fit" | null = null;
  for (const observations of sources.values()) {
    const comparisons = new Set(observations.map((fact) => fact.comparison));
    if (comparisons.size > 1 || observations.some((fact) => fact.evidence === "disagree")) {
      gap = "fit";
      continue;
    }
    agreeing.push(...observations);
  }
  return { agreeing, gap };
}

function agreedKind(facts: readonly ComparedFact[]): { kind: MergeKind; gap: RevisionGap | null } {
  const [first] = facts;
  if (first === undefined || facts.some((fact) => fact.declarationKind !== first.declarationKind))
    return { kind: "unknown", gap: "fit" };
  return { kind: first.declarationKind, gap: first.declarationGap };
}

function countsOf(kinds: readonly MergeKind[], unresolved: boolean) {
  const unknown = unresolved || kinds.includes("unknown");
  return {
    merges: kinds.length,
    proofs: unknown ? null : kinds.filter((kind) => kind === "proof").length,
    proofChanges: unknown ? null : kinds.filter((kind) => kind === "proofChange").length,
  };
}

/**
 * The merge facts as a source of a page's numbers: `observedAt` and `reason` as `surfaceSource`
 * gives them for the last kept read, `version` the opaque identifier of the publication the kept
 * answers over the window come from, and `publishedAt` that publication's own time (`run_at`).
 * When those answers come from more than one publication, `version` is the newest one,
 * `publishedAt` the oldest one's time, and `reason` says so with both times. Both are null when
 * no read is kept or no kept answer over the window names a publication. In the second case
 * `reason` also says why: each experiment with no ID the read takes or no answer over the window,
 * and each answer over the window that does not agree with itself or holds no row.
 * `reason` also names gaps in coverage or merge times that prevent a count for the window.
 */
export interface MergesSource extends SurfaceSource {
  version: string | null;
  publishedAt: string | null;
}

interface RejectedPiece {
  experimentId: string;
  since: number;
  until: number;
  cause: "empty" | "inconsistent";
}

/** The merges of a window as `readMerges` reads them, with the age of the merge facts. */
export interface MergesRead {
  delivered: Delivered;
  source: MergesSource;
  gaps: Partial<Record<Gap, number>>;
  rejectedPieces: RejectedPiece[];
}

interface Publication {
  version: string;
  runAt: number;
}

function sourceOf(
  preparation: SurfacePreparation | null,
  generation: string,
  publications: readonly Publication[],
  unpublished: readonly string[],
  gap: string | null
): MergesSource {
  const kept = surfaceSource(preparation, generation);
  if (kept.observedAt === null)
    return {
      ...kept,
      reason: preparation === null ? gap : kept.reason,
      version: null,
      publishedAt: null,
    };
  const distinct = [
    ...new Map(publications.map((each) => [`${each.runAt} ${each.version}`, each])).values(),
  ].sort((a, b) => a.runAt - b.runAt || a.version.localeCompare(b.version));
  const oldest = distinct[0];
  const newest = distinct.at(-1);
  if (oldest === undefined || newest === undefined) {
    const why = unpublished.length === 0 ? "no answer over it was read" : unpublished.join("; ");
    const cause = `no publication of the merge facts is held for the window: ${why}`;
    return {
      observedAt: kept.observedAt,
      version: null,
      publishedAt: null,
      reason: [kept.reason, cause].filter((part) => part !== null).join("; "),
    };
  }
  const mixed =
    distinct.length > 1
      ? `the answers over the window name ${distinct.length} publications of the merge facts, published from ${iso(oldest.runAt)} to ${iso(newest.runAt)}: the time shown is the oldest one's, and the version is the newest one`
      : null;
  return {
    observedAt: kept.observedAt,
    version: newest.version,
    publishedAt: iso(oldest.runAt),
    reason:
      [kept.reason, gap, mixed, ...unpublished].filter((part) => part !== null).join("; ") || null,
  };
}

function mergePreparation(db: Database, project: string): SurfacePreparation | null {
  const current = surfacePreparation(db, mergeFactsSurface(project));
  if (keptRead(current) !== null) return current;
  const legacy = surfacePreparation(db, "experiment-merges");
  if (legacy?.generation == null || legacy.observedAt === null) return current;
  const ownsSavedRead = db
    .query<{ owned: number }, [string]>(
      `SELECT EXISTS (SELECT 1 FROM experiment_merge_reads WHERE project = ?1)
        AND NOT EXISTS (SELECT 1 FROM experiment_merge_reads WHERE project IS NOT ?1) AS owned`
    )
    .get(project);
  if (ownsSavedRead?.owned !== 1) return current;
  return {
    generation: legacy.generation,
    observedAt: legacy.observedAt,
    completeFrom: legacy.completeFrom,
    failedAt: current?.failedAt ?? null,
    reason: current?.reason ?? null,
  };
}

function readGap(
  db: Database,
  preparation: SurfacePreparation | null,
  project: string | undefined,
  window: Bindings
): string | null {
  if (project === undefined)
    return "ACTIVITY_EXPERIMENT_PROJECT names no project for the scoped merge facts read";
  if (keptRead(preparation) !== null) return null;
  if (preparation?.reason == null) {
    const unbound = db
      .query<{ present: number }, Bindings>(
        `SELECT 1 AS present FROM experiment_merge_reads
         WHERE project IS NULL AND experiment_id IN (SELECT value FROM json_each($ids))
           AND requested_since < $to AND requested_until > $from LIMIT 1`
      )
      .get(window);
    return unbound === null
      ? "the merge facts were never read"
      : "the saved merge facts for this window have no project and need a fresh read";
  }
  return preparation.failedAt === null
    ? `the merge facts were never read: ${preparation.reason}`
    : `the merge facts could not be read since ${time(preparation.failedAt)}: ${preparation.reason}`;
}

type Source = Delivered["repositories"][number];

function sourcesOf(sources: Iterable<Source>): Source[] {
  const unique = new Map<string, Source>();
  for (const { repo, repositoryId, runKey } of sources)
    unique.set(JSON.stringify([repo, repositoryId, runKey]), { repo, repositoryId, runKey });
  return [...unique.values()].sort(
    (a, b) =>
      a.repo.localeCompare(b.repo) ||
      a.repositoryId - b.repositoryId ||
      a.runKey.localeCompare(b.runKey)
  );
}

const rejectedMergePieceReason = {
  empty: "holds no row",
  inconsistent: "does not agree with itself",
} as const;

/**
 * Coverage compares publication identity (run key, version and instant) among the named,
 * overlapping answers of each experiment. Independently covered experiments can combine.
 */
function coverageOf(
  db: Database,
  ids: readonly string[],
  from: number,
  to: number,
  project: string | null
) {
  const reasons: string[] = [];
  const sources: Source[] = [];
  const publications: Publication[] = [];
  const unpublished: string[] = [];
  const rejectedPieces: RejectedPiece[] = [];
  const readsOf = db.query<ReadRow, [string, string | null]>(
    `SELECT requested_since AS since, requested_until AS until, consistent, run_key AS runKey,
       version, run_at AS runAt
     FROM experiment_merge_reads WHERE experiment_id = ?1 AND project = ?2 ORDER BY requested_since`
  );
  const sourcesOfAnswers = db.query<SourceRow, [string, string | null]>(
    `SELECT * FROM (
       SELECT s.requested_since AS since, s.segment,
         json_extract(s.segment, '$[0]') AS repositoryId, json_extract(s.segment, '$[1]') AS repo,
         json_extract(s.segment, '$[2]') AS registration, c.segment IS NOT NULL AS recorded,
         c.state, c.covered_from AS coveredFrom, c.covered_until AS coveredUntil, c.reason
       FROM (SELECT requested_since, segment FROM experiment_merge_coverage WHERE experiment_id = ?1
         UNION SELECT requested_since, segment FROM experiment_merge_facts WHERE experiment_id = ?1) s
       JOIN experiment_merge_reads r ON r.experiment_id = ?1
         AND r.requested_since = s.requested_since AND r.project = ?2
       LEFT JOIN experiment_merge_coverage c ON c.experiment_id = ?1
         AND c.requested_since = s.requested_since AND c.segment = s.segment)
     ORDER BY since, recorded, iif(recorded, NULL, repo), iif(recorded, NULL, repositoryId),
       iif(recorded, NULL, registration), segment`
  );
  for (const id of ids) {
    const reads = readsOf.all(id, project);
    const over = reads.filter((read) => read.since < to && read.until > from);
    for (const { since, until, consistent, version, runAt } of over) {
      if (consistent === 1 && version !== null && runAt !== null) {
        publications.push({ version, runAt });
      } else {
        const cause = consistent === 1 ? "empty" : "inconsistent";
        rejectedPieces.push({ experimentId: id, since, until, cause });
        unpublished.push(
          `the answer for ${id} over ${time(since)} to ${time(until)} ${rejectedMergePieceReason[cause]}`
        );
      }
    }
    if (over.length === 0) unpublished.push(`${id} has no answer over the window`);
    const first = reads[0];
    const last = reads.at(-1);
    if (first === undefined || last === undefined) {
      reasons.push(`the merge facts were not read for ${id}`);
      continue;
    }
    if (first.since > from || last.until < to) {
      reasons.push(
        `the merge facts of ${id} were read for ${time(first.since)} to ${time(last.until)}, which does not hold the window`
      );
      continue;
    }
    let through = from;
    for (const read of reads) {
      if (read.since > through || through >= to) break;
      through = Math.max(through, read.until);
    }
    if (through < to) {
      const resumed = reads.find((read) => read.since > through)?.since ?? to;
      reasons.push(
        `the merge facts of ${id} were not read for ${time(through)} to ${time(Math.min(resumed, to))}, inside the window`
      );
      continue;
    }
    if (over.some((read) => read.consistent === 0)) {
      reasons.push(`the rows of one answer of the merge facts of ${id} do not agree`);
      continue;
    }
    const named = over.filter((read) => read.consistent === 1 && read.version !== null);
    const identities = new Map(
      named.map((read) => [JSON.stringify([read.runKey, read.version, read.runAt]), read])
    );
    if (identities.size > 1) {
      const conflicting = [...identities.values()].map(
        ({ runKey, version, runAt }) =>
          `${version} (run key ${runKey}${runAt === null ? "" : `, published ${iso(runAt)}`})`
      );
      reasons.push(
        `the answers of the merge facts of ${id} over the window name conflicting publications or run keys: ${conflicting.join(", ")}`
      );
      continue;
    }
    const answers = sourcesOfAnswers.all(id, project);
    for (const read of over) {
      const own = answers.filter((source) => source.since === read.since);
      const { runKey } = read;
      const answer = `the merge facts read for ${id} over ${time(read.since)} to ${time(read.until)}`;
      if (own.length === 0 || runKey === null) {
        reasons.push(`${answer} names no source`);
        continue;
      }
      for (const source of own) {
        if (!Number.isSafeInteger(source.repositoryId) || source.repositoryId <= 0) {
          reasons.push(`${answer} names ${source.repo} with no positive repository ID`);
          continue;
        }
        sources.push({ repo: source.repo, repositoryId: source.repositoryId, runKey });
        if (source.recorded === 0) {
          const registration =
            source.registration === null
              ? "no registration version"
              : source.registration === ""
                ? "an empty registration version"
                : `registration version ${source.registration}`;
          reasons.push(
            `${answer} recorded no coverage for ${source.repo} (repository ${source.repositoryId}, ${registration})`
          );
          continue;
        }
        const covered =
          source.state === "complete" &&
          source.coveredFrom !== null &&
          source.coveredFrom <= Math.max(from, read.since) &&
          source.coveredUntil !== null &&
          source.coveredUntil >= Math.min(to, read.until);
        if (!covered) reasons.push(source.reason || coverageNotVerified);
      }
    }
  }
  return {
    reason: reasons.length === 0 ? null : [...new Set(reasons)].join("; "),
    repositories: sourcesOf(sources),
    publications,
    unpublished,
    rejectedPieces,
  };
}

function filesOf(db: Database, ids: string, project: string | null) {
  const files = new Map<string, FileRow[]>();
  for (const row of db
    .query<FileRow, Bindings>(
      `SELECT f.experiment_id AS experimentId, f.requested_since AS since, f.segment, f.sha, f.kind,
         f.old_path AS oldPath, f.new_path AS newPath, f.status,
         f.complete, f.reason, f.has_proof_declaration AS hasProofDeclaration
       FROM experiment_merge_files f
       JOIN experiment_merge_reads r USING (experiment_id, requested_since)
       WHERE f.experiment_id IN (SELECT value FROM json_each($ids)) AND r.project = $project
       ORDER BY coalesce(new_path, old_path)`
    )
    .all({ ids, project })) {
    const key = factKey(row);
    const saved = files.get(key);
    if (saved === undefined) files.set(key, [row]);
    else saved.push(row);
  }
  return files;
}

function compareBytes(left: string, right: string) {
  return Buffer.compare(Buffer.from(left), Buffer.from(right));
}

function changedPaths(
  group: readonly ComparedFact[],
  files: ReadonlyMap<string, FileRow[]>,
  gap: RevisionGap | null
) {
  const byPath = new Map<string, string>();
  const readPaths = new Set<string>();
  for (const fact of group) {
    for (const file of files.get(factKey(fact)) ?? []) {
      const { newPath, oldPath, complete, reason, hasProofDeclaration } = file;
      const path = newPath ?? oldPath;
      if (path === null) continue;
      if (complete === 1) {
        readPaths.add(path);
        if (hasProofDeclaration === 1) byPath.set(path, "");
        continue;
      }
      const saved = byPath.get(path);
      if (saved === undefined || (reason && (!saved || compareBytes(reason, saved) < 0)))
        byPath.set(path, reason ?? "");
    }
  }
  if (byPath.size === 0)
    return { changedPaths: null, changedPathsReason: gap ?? "no_proof_paths" } as const;
  return {
    changedPaths: [...byPath]
      .sort(([left], [right]) => compareBytes(left, right))
      .map(([path, reason]) => ({
        path,
        reason: readPaths.has(path)
          ? null
          : reason || "the merge facts give no reason for this file",
      })),
  };
}

function byRevision(facts: readonly FactRow[], kind: FactRow["kind"]) {
  const revisions = new Map<string, FactRow[]>();
  for (const fact of facts) {
    if (fact.kind !== kind) continue;
    const key = JSON.stringify([fact.repositoryId, fact.sha]);
    revisions.set(key, [...(revisions.get(key) ?? []), fact]);
  }
  const groups = [...revisions.values()] as [FactRow, ...FactRow[]][];
  return groups.map((group) => ({
    group,
    fact: group.reduce((minimum, row) => (row.repo < minimum.repo ? row : minimum)),
  }));
}

/**
 * The merged pull requests linked to the experiments over the window [from, to), from the scoped
 * merge facts read alone, each by the framework's rule, with the age of the facts (`MergesSource`).
 * The read is asked for each experiment's ID as `experimentIdOf` gives it, in `project`. A merge is
 * one merge revision, (`repository_id`, `sha`), counted once whatever sources or experiments name
 * it. The merges are unknown, with the reason, when an experiment has no ID the read takes, the
 * configuration names no project, the facts were never kept, or the read's answers do not cover
 * the window: an experiment was not read, its answers do not hold the window or leave a part of it
 * unread between them, an answer over the window does not agree with itself or names no source,
 * its answers over the window name two publications or run keys, an answer over the window names
 * a source with no positive repository ID (as an older step could keep), holds a merge or commit
 * of a segment (repository ID, repository, registration version and measure) without its own
 * coverage row, or has a source that does not cover that answer's part of the window. A merge
 * with no merge time, or two, leaves them unknown too, and so does a pull request that the facts
 * give two merge revisions, across every segment, piece and experiment, one of them in the
 * window, also where the facts give one of those revisions another pull request too: when it
 * merged is not known. A merge whose pull request the facts do not settle (one revision with two
 * pull requests or none) or whose files are incomplete or disagree is unknown. Every count that
 * would include that merge is unknown. A commit pushed outside a pull request is never counted.
 * A confirmed direct push that touches a proof file is listed in `commits` with its time where
 * the facts give one. A commit whose pull request is unresolved and that touches a proof file,
 * or may, leaves the proof counts of its day and of the window unknown.
 * A saved merge without either its candidates or a resolved pull request number leaves the
 * count unknown when it could share a pull request with another revision of its repository.
 * `repositories` lists each source of an answer over the window and the source of each listed
 * direct push. The run key of each kept answer is taken as given: the merge facts model
 * (`mergeFactsMigrations`) keeps only answers whose run key is not empty.
 */
export function readMerges(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  generation: string,
  project: string | undefined,
  firstPoint = from
): MergesRead {
  const chosen = experiments.map((id) => experimentIdOf(db, id));
  const ids = chosen.flatMap((choice) =>
    choice.experimentId === null ? [] : [choice.experimentId]
  );
  const idList = JSON.stringify(ids);
  const savedProject = project ?? null;
  const coverage = coverageOf(db, ids, from, to, savedProject);
  const noId = chosen.flatMap((choice) => (choice.experimentId === null ? [choice.reason] : []));
  const preparation = project === undefined ? null : mergePreparation(db, project);
  const gap = readGap(db, preparation, project, { ids: idList, from, to }) ?? coverage.reason;
  const source = sourceOf(
    preparation,
    generation,
    coverage.publications,
    [...noId, ...coverage.unpublished],
    gap
  );
  const gaps: MergesRead["gaps"] = { attribution: 0, count: 0, files: 0, fit: 0, unresolved: 0 };
  const unknownMerges = (reason: string, mergesSource = source): MergesRead => ({
    delivered: {
      rule: deliveredRule,
      repositories: coverage.repositories,
      merges: null,
      proofs: null,
      proofChanges: null,
      unknown: null,
      reason,
      days: [],
      pulls: [],
      commits: [],
    },
    source: mergesSource,
    gaps,
    rejectedPieces: coverage.rejectedPieces,
  });
  const reasons = [...noId, ...(gap === null ? [] : [gap])];
  if (reasons.length > 0) return unknownMerges(reasons.join("; "));

  const facts = db
    .query<FactRow, Bindings>(
      `SELECT f.experiment_id AS experimentId, f.requested_since AS since, f.segment, f.sha,
         f.kind, f.repository_id AS repositoryId, f.repo, r.run_key AS runKey, f.number,
         json_extract(f.segment, '$[2]') AS registration, f.comparison,
         f.merged_at AS mergedAt, f.attribution, f.pr_state AS prState,
         f.committed_at AS committedAt, f.conflicting_commit_times AS conflictingCommitTimes, f.evidence,
         f.declaration_kind AS declarationKind, f.declaration_gap AS declarationGap,
         coalesce(f.candidate_numbers, iif(f.number > 0, json_array(f.number), NULL))
           AS candidateNumbers
       FROM experiment_merge_facts f
       JOIN experiment_merge_reads r USING (experiment_id, requested_since)
       WHERE f.experiment_id IN (SELECT value FROM json_each($ids))
         AND r.project = $project
         AND coalesce(f.merged_at, f.committed_at, r.requested_since) >= r.requested_since
         AND coalesce(f.merged_at, f.committed_at, r.requested_since) < r.requested_until
       ORDER BY f.experiment_id, f.requested_since, f.segment, f.sha, f.kind`
    )
    .all({ ids: idList, project: savedProject });

  const files = filesOf(db, idList, savedProject);
  const revisions = byRevision(facts, "merge").map(({ group, fact }) => {
    const times = new Set(group.map((fact) => fact.mergedAt));
    const numbers = new Set(group.map((fact) => fact.number));
    const [number] = numbers.size === 1 ? [...numbers] : [null];
    const [mergedAt] = times.size === 1 ? [...times] : [null];
    return {
      group,
      fact,
      number: number ?? null,
      mergedAt: mergedAt ?? null,
      matched:
        numbers.size === 1 &&
        number !== null &&
        group.every((fact) => fact.attribution === "matched"),
    };
  });
  const undated = revisions.filter((revision) => revision.mergedAt === null).length;
  if (undated > 0) {
    const reason = `${plural(undated, "merge of the experiments has", "merges of the experiments have")} no merge time, or two different merge times, so the merges of no period can be counted`;
    return unknownMerges(reason, {
      ...source,
      reason: [reason, source.reason].filter((part) => part !== null).join("; "),
    });
  }
  const revisionsOfPull = new Map<string, { name: string; revisions: number; inWindow: boolean }>();
  const revisionsOfRepository = new Map<
    number,
    { revisions: number; inWindow: boolean; missingCandidates: string | null }
  >();
  for (const { group, fact, mergedAt } of revisions) {
    const { repositoryId, repo } = fact;
    const inWindow = mergedAt !== null && mergedAt >= firstPoint && mergedAt < to;
    const candidates = new Set(
      group.flatMap(({ candidateNumbers }) => JSON.parse(candidateNumbers ?? "[]") as number[])
    );
    const missing = group.find((fact) => fact.candidateNumbers === null);
    if (candidates.size > 0 || missing !== undefined) {
      const repository = revisionsOfRepository.get(repositoryId) ?? {
        revisions: 0,
        inWindow: false,
        missingCandidates: null,
      };
      repository.revisions += 1;
      repository.inWindow ||= inWindow;
      repository.missingCandidates ??= missing?.repo ?? null;
      revisionsOfRepository.set(repositoryId, repository);
    }
    for (const number of candidates) {
      const key = JSON.stringify([repositoryId, number]);
      const pull = revisionsOfPull.get(key) ?? {
        name: `${repo}#${number}`,
        revisions: 0,
        inWindow: false,
      };
      pull.revisions += 1;
      pull.inWindow ||= inWindow;
      revisionsOfPull.set(key, pull);
    }
  }
  const twice = [...revisionsOfPull.values()].filter((pull) => pull.revisions > 1 && pull.inWindow);
  if (twice.length > 0)
    return unknownMerges(
      `${plural(twice.length, "pull request has", "pull requests have")} more than one merge commit in the merge facts (${twice.map((pull) => pull.name).join(", ")}), so when ${twice.length === 1 ? "it" : "they"} merged is not known and the merges of the window cannot be counted`
    );
  const incomplete = [...revisionsOfRepository.values()].flatMap((repository) =>
    repository.revisions > 1 && repository.inWindow ? (repository.missingCandidates ?? []) : []
  );
  if (incomplete.length > 0)
    return unknownMerges(
      `The merge count for this window needs a fresh read for ${incomplete.join(", ")} because the saved pull request attribution is incomplete.`
    );

  const counted = (gap: Gap | null) => {
    if (gap !== null) gaps[gap] = (gaps[gap] ?? 0) + 1;
  };
  const pulls = revisions
    .filter(({ mergedAt }) => mergedAt !== null && mergedAt >= firstPoint && mergedAt < to)
    .map(({ group, fact, number, mergedAt, matched }) => {
      const { agreeing, gap: evidenceGap } = agreeingEvidence(group);
      const issue: RevisionGap | null = matched ? evidenceGap : "attribution";
      const { kind, gap } =
        issue === null ? agreedKind(agreeing) : { kind: "unknown" as const, gap: issue };
      counted(gap);
      return {
        repo: fact.repo,
        repositoryId: fact.repositoryId,
        runKey: fact.runKey,
        number,
        sha: fact.sha,
        mergedAt: iso(mergedAt ?? 0),
        kind,
        ...changedPaths(agreeing, files, evidenceGap ?? gap),
      };
    })
    .sort(
      (a, b) =>
        a.mergedAt.localeCompare(b.mergedAt) ||
        a.repo.localeCompare(b.repo) ||
        (a.number ?? 0) - (b.number ?? 0) ||
        a.sha.localeCompare(b.sha)
    );

  const direct: Delivered["commits"] = [];
  const unresolvedDays = new Set<number | null>();
  for (const { group, fact } of byRevision(facts, "commit")) {
    const declared = group.some(usesDeclarationEvidence);
    const times = new Set(
      group.map((each) => each.committedAt).filter((at) => !declared || at !== null)
    );
    const conflict =
      declared &&
      group.some(
        (each) =>
          each.conflictingCommitTimes === 1 ||
          (each.committedAt === null && each.conflictingCommitTimes === null)
      );
    const [at = null] = !conflict && times.size === 1 ? times : [];
    if (at !== null && (at < firstPoint || at >= to)) continue;
    const { agreeing, gap: evidenceGap } = agreeingEvidence(group);
    const { kind, gap } =
      evidenceGap === null ? agreedKind(agreeing) : { kind: "unknown" as const, gap: evidenceGap };
    if (kind === "other") continue;
    if (group.every((each) => each.prState === "direct")) {
      if (
        at === null &&
        (declared ||
          !group.some((each) => (files.get(factKey(each)) ?? []).some(hasLegacyProofFilename)))
      )
        continue;
      direct.push({
        repo: fact.repo,
        repositoryId: fact.repositoryId,
        runKey: fact.runKey,
        sha: fact.sha,
        committedAt: at === null ? null : iso(at),
        kind,
        ...changedPaths(agreeing, files, gap),
      });
    } else {
      counted("unresolved");
      unresolvedDays.add(at === null ? null : Math.floor(at / dayMs) * dayMs);
    }
  }
  direct.sort(
    (a, b) =>
      (a.committedAt ?? "").localeCompare(b.committedAt ?? "") ||
      a.repo.localeCompare(b.repo) ||
      a.sha.localeCompare(b.sha)
  );

  const byDay = new Map<number, MergeKind[]>();
  for (const pull of pulls) {
    const ns = utcNanos(pull.mergedAt);
    if (typeof ns === "string")
      throw new TypeError(`The merge time ${JSON.stringify(pull.mergedAt)} is not a time: ${ns}`);
    const day = Math.floor(Number(floorMillis(ns)) / dayMs) * dayMs;
    byDay.set(day, [...(byDay.get(day) ?? []), pull.kind]);
  }
  return {
    delivered: {
      rule: deliveredRule,
      repositories: sourcesOf([...coverage.repositories, ...direct]),
      ...countsOf(
        pulls.map((pull) => pull.kind),
        unresolvedDays.size > 0
      ),
      unknown: pulls.filter((pull) => pull.kind === "unknown").length,
      reason:
        (Object.keys(gapWords) as Gap[])
          .flatMap((gap) => {
            const count = gaps[gap] ?? 0;
            return count > 0 ? [gapWords[gap](count)] : [];
          })
          .join("; ") || null,
      days: [...byDay]
        .sort(([a], [b]) => a - b)
        .map(([day, kinds]) => ({
          day: iso(day),
          ...countsOf(kinds, unresolvedDays.has(day) || unresolvedDays.has(null)),
        })),
      pulls,
      commits: direct,
    },
    source,
    gaps,
    rejectedPieces: coverage.rejectedPieces,
  };
}
