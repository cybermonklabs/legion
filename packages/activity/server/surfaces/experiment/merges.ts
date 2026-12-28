import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model";
import { type Bindings, iso, keptRead, surfaceSource } from "../../selection";
import type { Experiment, ExperimentSource, MergeKind } from "./contract";

type Delivered = Experiment["delivered"];

/** The surface whose preparation records the last kept read of the merge facts. */
export const mergeFactsSurface = "experiment-merges";

/**
 * The text of a repository and period whose merge coverage the scoped merge facts read does not
 * show as complete, where the read gives no reason of its own.
 */
export const coverageNotVerified = "Merge coverage for this repository and period is not verified.";

const deliveredRule =
  "A delivered proof is a merged pull request linked to the experiment's launch that lowers the placeholder count of a Lean or Rocq proof declaration paired by full name across changed files or adds a proof declaration with no placeholders outside a move group. " +
  "After pairing by full name, deleted and added names that share the same last part form a move group, which adds a proof if its total placeholder count falls or it has more added names with no placeholders than deleted names. " +
  "The counts cover `sorry` and `admit` in Lean and `admit` and `Admitted` in Rocq, outside comments and strings. " +
  "It counts once, however many files it changes, and once however many of the read's sources or the scope's experiments name it. " +
  "A merge changes a proof when some changed file holds a proof declaration on either side and the merge adds no proof. " +
  "A commit pushed outside a pull request is not a merge and is not counted. The merges, their times and their files come from the scoped merge facts read of the experiment alone, and they are known only for a period that read covers in full. The counts are evidence of a proof, not proof of a net rise in verified functions; the CI grades, where they can be read, are the verification beside them. A merge with incomplete, unrecognized or inconsistent declaration evidence is unknown.";

const experimentIdRule = "^[a-z][a-z0-9-]{1,29}$";
const experimentIdForm = new RegExp(experimentIdRule);
const proofKinds: Record<string, true> = {
  theorem: true,
  lemma: true,
  Theorem: true,
  Lemma: true,
  Fact: true,
  Remark: true,
  Corollary: true,
  Proposition: true,
  Property: true,
};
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

/**
 * The ID the scoped merge facts read is asked for, for an experiment of the read model: the one
 * place that chooses it. It is the experiment's ID, unchanged, when every member session of the
 * experiment carries the launcher's evidence `experiment_path` and the ID matches the launcher's
 * rule `^[a-z][a-z0-9-]{1,29}$`. Any other experiment, such as one named by a repository path, a
 * trial folder or mixed evidence, has none, and `reason` says why: it has no launcher label, or
 * its ID does not match the rule. The read resolves the run key; nothing here computes one.
 */
export function experimentIdOf(db: Database, id: string): ExperimentId {
  const sessions = db
    .query<{ sessions: number; launched: number | null }, [string]>(
      `SELECT count(*) AS sessions,
         sum(CASE WHEN json_valid(evidence) THEN
           CASE WHEN json_array_length(evidence) > 0 AND NOT EXISTS (
             SELECT 1 FROM json_each(evidence) WHERE value IS NOT 'experiment_path'
           ) THEN 1 ELSE 0 END
         ELSE 0 END) AS launched
       FROM experiment_memberships WHERE experiment_id = ?`
    )
    .get(id);
  if (!sessions || sessions.sessions === 0 || sessions.launched !== sessions.sessions)
    return {
      experimentId: null,
      reason: `${id} has no launcher label: not every member session carries the launcher's experiment_path evidence`,
    };
  if (!experimentIdForm.test(id))
    return {
      experimentId: null,
      reason: `${id} does not match the launcher's experiment ID rule ${experimentIdRule}`,
    };
  return { experimentId: id, reason: null };
}

interface ReadRow {
  since: number;
  until: number;
  consistent: number;
  runKey: string | null;
  version: string | null;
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
  runKey: string;
  number: number | null;
  mergedAt: number | null;
  attribution: string | null;
  prState: string | null;
  committedAt: number | null;
  evidence: string;
}

/** Declaration evidence from the first parent or the commit being classified. */
export interface MergeDeclaration {
  side: "before" | "after";
  kind: string;
  name: string | null;
  count: number;
}

/** The collector's evidence for one changed Lean or Rocq file. */
export interface MergeFile {
  old_path: string | null;
  new_path: string | null;
  status: string;
  before_count: number | null;
  after_count: number | null;
  complete: number;
  declarations?: readonly MergeDeclaration[];
  reason?: string | null;
}

interface FileRow extends Omit<MergeFile, "declarations"> {
  experimentId: string;
  since: number;
  segment: string;
  sha: string;
  kind: string;
  declarations: string | null;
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
  attribution: (n: number) =>
    `the facts give ${mergeCount(n)} no single pull request and merge time, or one pull request two merge commits`,
  comparison_unavailable: (n: number) =>
    `the collector could not compare the files of ${mergeCount(n)} (comparison_unavailable)`,
  count: (n: number) => `a Lean or Rocq file in ${mergeCount(n)} has no certain count`,
  declarations: (n: number) => `the facts give ${mergeCount(n)} no declaration evidence`,
  evidence: (n: number) => `the facts give ${mergeCount(n)} unrecognized proof evidence`,
  name: (n: number) => `a proof declaration in ${mergeCount(n)} has no readable name`,
  files: (n: number) => `the facts do not say the file list of ${mergeCount(n)} is complete`,
  fit: (n: number) =>
    `the file status, paths, or declaration counts of ${mergeCount(n)} do not agree`,
  unresolved: (n: number) =>
    `${plural(n, "commit may touch a proof declaration and has", "commits may touch a proof declaration and have")} no resolved pull request`,
};
type Gap = keyof typeof gapWords;

/** The evidence values written by the declaration-based merge facts collector. */
export function mergeEvidence(value: string | null | undefined) {
  switch (value) {
    case "declarations_complete":
    case "declarations_incomplete":
    case "no_lean_or_rocq_file":
      return value;
    default:
      return null;
  }
}

function fits({ status, old_path, new_path, before_count: before, after_count: after }: MergeFile) {
  const oldPath = old_path || null;
  const newPath = new_path || null;
  switch (status) {
    case "added":
      return oldPath === null && before === null && newPath !== null;
    case "removed":
    case "deleted":
      return newPath === null && after === null && oldPath !== null;
    case "renamed":
    case "copied":
      return oldPath !== null && newPath !== null;
    case "modified":
    case "changed":
      return oldPath !== null && oldPath === newPath;
    case "unchanged":
      return (
        oldPath !== null &&
        oldPath === newPath &&
        (before === null || after === null || before === after)
      );
    default:
      return false;
  }
}

// A rename across file types has a count only for its Lean or Rocq side.
const sourceExtensions = [".lean", ".v"];

function lastNamePart(name: string) {
  let escaped = false;
  let start = 0;
  for (let i = 0; i < name.length; i++) {
    const character = name[i];
    if (character === "«") escaped = true;
    else if (character === "»") escaped = false;
    else if (character === "." && !escaped) start = i + 1;
  }
  return name.slice(start);
}

/** Classifies a merge by the proof declarations its changed Lean and Rocq files contain. */
export function classifyMerge(
  evidence: string,
  files: readonly MergeFile[]
): { kind: MergeKind; gap: Gap | null } {
  const format = mergeEvidence(evidence);
  if (format === null) return { kind: "unknown", gap: "evidence" };
  for (const file of files) {
    const readsBefore = sourceExtensions.some((extension) => file.old_path?.endsWith(extension));
    const readsAfter = sourceExtensions.some((extension) => file.new_path?.endsWith(extension));
    if (!fits(file) || (!readsBefore && !readsAfter)) return { kind: "unknown", gap: "fit" };
    const remaining = {
      before: readsBefore ? file.before_count : null,
      after: readsAfter ? file.after_count : null,
    };
    for (const { side, count } of file.declarations ?? []) {
      const available = remaining[side];
      if (available === null || count > available) return { kind: "unknown", gap: "fit" };
      remaining[side] = available - count;
    }
    if (
      file.complete === 0 ||
      (readsBefore && file.before_count === null) ||
      (readsAfter && file.after_count === null)
    )
      return { kind: "unknown", gap: "count" };
  }
  if (files.some((file) => file.declarations === undefined))
    return { kind: "unknown", gap: "declarations" };
  if (format === "no_lean_or_rocq_file")
    return files.length === 0 ? { kind: "other", gap: null } : { kind: "unknown", gap: "fit" };
  if (format === "declarations_incomplete")
    return { kind: "unknown", gap: files.length === 0 ? "comparison_unavailable" : "files" };
  if (files.length === 0) return { kind: "unknown", gap: "fit" };

  const counts = new Map<string, { before?: number; after?: number }>();
  for (const file of files) {
    for (const { side, kind, name, count } of file.declarations ?? []) {
      if (!Object.hasOwn(proofKinds, kind)) continue;
      if (!name) return { kind: "unknown", gap: "name" };
      const totals = counts.get(name) ?? {};
      totals[side] = (totals[side] ?? 0) + count;
      counts.set(name, totals);
    }
  }
  const unpairedByLastName = new Map<
    string,
    { before?: number; after?: number; deletedNames: number; addedWithoutPlaceholders: number }
  >();
  for (const [name, { before, after }] of counts) {
    if (before !== undefined && after !== undefined) {
      if (after < before) return { kind: "proof", gap: null };
      continue;
    }
    const lastName = lastNamePart(name);
    const group = unpairedByLastName.get(lastName) ?? {
      deletedNames: 0,
      addedWithoutPlaceholders: 0,
    };
    if (before !== undefined) {
      group.before = (group.before ?? 0) + before;
      group.deletedNames++;
    }
    if (after !== undefined) {
      group.after = (group.after ?? 0) + after;
      if (after === 0) group.addedWithoutPlaceholders++;
    }
    unpairedByLastName.set(lastName, group);
  }
  for (const {
    before,
    after,
    deletedNames,
    addedWithoutPlaceholders,
  } of unpairedByLastName.values()) {
    if (
      after !== undefined &&
      ((before !== undefined && after < before) || addedWithoutPlaceholders > deletedNames)
    )
      return { kind: "proof", gap: null };
  }
  return { kind: counts.size > 0 ? "proofChange" : "other", gap: null };
}

function agreedKind(
  facts: readonly FactRow[],
  files: Map<string, MergeFile[]>
): { kind: MergeKind; gap: Gap | null } {
  const kinds = facts.map((fact) =>
    fact.evidence === "disagree"
      ? { kind: "unknown" as const, gap: "fit" as const }
      : classifyMerge(fact.evidence, files.get(factKey(fact)) ?? [])
  );
  const [first] = kinds as [{ kind: MergeKind; gap: Gap | null }];
  return kinds.every((kind) => kind.kind === first.kind) ? first : { kind: "unknown", gap: "fit" };
}

function countsOf(kinds: readonly MergeKind[], unresolved: boolean) {
  const unknown = unresolved || kinds.includes("unknown");
  return {
    merges: kinds.length,
    proofs: unknown ? null : kinds.filter((kind) => kind === "proof").length,
    proofChanges: unknown ? null : kinds.filter((kind) => kind === "proofChange").length,
  };
}

/** The merges of a window as `readMerges` reads them, with the age of the merge facts. */
export interface MergesRead {
  delivered: Delivered;
  source: ExperimentSource;
}

function readGap(db: Database, project: string | undefined): string | null {
  if (project === undefined)
    return "ACTIVITY_EXPERIMENT_PROJECT names no project for the scoped merge facts read";
  const preparation = surfacePreparation(db, mergeFactsSurface);
  if (keptRead(preparation) !== null) return null;
  if (preparation?.reason == null) return "the merge facts were never read";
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

function coverageOf(db: Database, ids: readonly string[], from: number, to: number) {
  const reasons: string[] = [];
  const sources: Source[] = [];
  const readsOf = db.query<ReadRow, [string]>(
    `SELECT requested_since AS since, requested_until AS until, consistent, run_key AS runKey, version
     FROM experiment_merge_reads WHERE experiment_id = ? ORDER BY requested_since`
  );
  const sourcesOfAnswers = db.query<SourceRow, [string]>(
    `SELECT * FROM (
       SELECT s.requested_since AS since, s.segment,
         json_extract(s.segment, '$[0]') AS repositoryId, json_extract(s.segment, '$[1]') AS repo,
         json_extract(s.segment, '$[2]') AS registration, c.segment IS NOT NULL AS recorded,
         c.state, c.covered_from AS coveredFrom, c.covered_until AS coveredUntil, c.reason
       FROM (SELECT requested_since, segment FROM experiment_merge_coverage WHERE experiment_id = ?1
         UNION SELECT requested_since, segment FROM experiment_merge_facts WHERE experiment_id = ?1) s
       LEFT JOIN experiment_merge_coverage c ON c.experiment_id = ?1
         AND c.requested_since = s.requested_since AND c.segment = s.segment)
     ORDER BY since, recorded, iif(recorded, NULL, repo), iif(recorded, NULL, repositoryId),
       iif(recorded, NULL, registration), segment`
  );
  for (const id of ids) {
    const reads = readsOf.all(id);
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
    const over = reads.filter((read) => read.since < to && read.until > from);
    if (over.some((read) => read.consistent === 0)) {
      reasons.push(`the rows of one answer of the merge facts of ${id} do not agree`);
      continue;
    }
    const named = reads.filter((read) => read.consistent === 1 && read.version !== null);
    if (
      new Set(named.map((read) => read.version)).size > 1 ||
      new Set(named.map((read) => read.runKey)).size > 1
    ) {
      reasons.push(
        `the answers of the merge facts of ${id} name more than one publication or run key`
      );
      continue;
    }
    const answers = sourcesOfAnswers.all(id);
    for (const read of over) {
      const own = answers.filter((source) => source.since === read.since);
      const { runKey } = read;
      const answer = `the merge facts read for ${id} over ${time(read.since)} to ${time(read.until)}`;
      if (own.length === 0 || runKey === null) {
        reasons.push(`${answer} names no source`);
        continue;
      }
      for (const source of own) {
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
  };
}

function filesOf(db: Database, ids: string) {
  const files = new Map<string, MergeFile[]>();
  for (const row of db
    .query<FileRow, Bindings>(
      `SELECT experiment_id AS experimentId, requested_since AS since, segment, sha, kind,
         old_path, new_path, status, sorry_before AS before_count, sorry_after AS after_count,
         complete, reason, CASE WHEN has_declarations = 1 THEN (
           SELECT json_group_array(json_object('side', d.side, 'kind', d.declaration_kind,
             'name', d.name, 'count', d.count))
           FROM experiment_merge_declarations AS d
           WHERE (d.experiment_id, d.requested_since, d.segment, d.sha, d.kind, d.file_position)
               = (f.experiment_id, f.requested_since, f.segment, f.sha, f.kind, f.position)
         ) END AS declarations
       FROM experiment_merge_files AS f
       WHERE experiment_id IN (SELECT value FROM json_each($ids))
       ORDER BY coalesce(new_path, old_path)`
    )
    .all({ ids })) {
    const key = factKey(row);
    const list = files.get(key) ?? [];
    list.push({
      ...row,
      declarations:
        row.declarations === null
          ? undefined
          : (JSON.parse(row.declarations) as MergeDeclaration[]),
    });
    files.set(key, list);
  }
  return files;
}

function changedPaths(files: readonly MergeFile[]) {
  const paths: { path: string; reason: string | null }[] = [];
  for (const file of files) {
    const path = file.new_path || file.old_path;
    if (!path) continue;
    const holdsProof = file.declarations?.some(({ kind }) => Object.hasOwn(proofKinds, kind));
    if (file.complete !== 0 && !holdsProof) continue;
    const reason =
      file.complete === 1 ? null : file.reason || "the merge facts give no reason for this file";
    paths.push({ path, reason });
  }
  return paths.length === 0 ? null : paths;
}

function byRevision(facts: readonly FactRow[], kind: FactRow["kind"]) {
  const revisions = new Map<string, FactRow[]>();
  for (const fact of facts) {
    if (fact.kind !== kind) continue;
    const key = JSON.stringify([fact.repositoryId, fact.sha]);
    revisions.set(key, [...(revisions.get(key) ?? []), fact]);
  }
  return [...revisions.values()] as [FactRow, ...FactRow[]][];
}

/**
 * The merged pull requests linked to the experiments over the window [from, to), from the scoped
 * merge facts read alone, each by the framework's rule, with the age of the facts. The read is
 * asked for each experiment's ID as `experimentIdOf` gives it, in `project`. A merge is one merge
 * revision, (`repository_id`, `sha`), counted once whatever sources or experiments name it. The
 * merges are unknown, with the reason, when an experiment has no ID the read takes, the
 * configuration names no project, the facts were never kept, or the read's answers do not cover
 * the window: an experiment was not read, its answers do not hold the window, an answer over the
 * window does not agree with itself or names no source, its answers name two publications or two
 * run keys, an answer over the window holds a merge or commit of a segment (repository ID,
 * repository and registration version) it recorded no coverage for, or a source of an answer over
 * the window is not complete over that answer's part of the window. A merge with no merge time,
 * or two, leaves them unknown too. A merge whose attribution the facts do not settle (one revision
 * with two pull requests or two times, or one pull request with two revisions, across every
 * segment, piece and experiment), or whose files are not complete or do not agree, is unknown and
 * leaves every count it would be in unknown. A commit of the window pushed outside a pull request
 * is never counted. A confirmed direct push that has or may have a proof declaration on either
 * side of a changed file is listed. If its pull request is unresolved and some changed file has
 * or may have a proof declaration, the proof counts for its day and the window are unknown.
 * `repositories` lists each source of an answer over the window and the source of each listed
 * direct push. Each kept row's repository ID and run key are taken as given: the merge facts
 * model (`mergeFactsMigrations`) keeps only rows that name a positive repository ID under an
 * answer whose run key is not empty.
 */
export function readMerges(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  generation: string,
  project: string | undefined
): MergesRead {
  const source = surfaceSource(surfacePreparation(db, mergeFactsSurface), generation);
  const chosen = experiments.map((id) => experimentIdOf(db, id));
  const ids = chosen.flatMap((choice) =>
    choice.experimentId === null ? [] : [choice.experimentId]
  );
  const coverage = coverageOf(db, ids, from, to);
  const unknownMerges = (reason: string): MergesRead => ({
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
    source,
  });
  const noId = chosen.flatMap((choice) => (choice.experimentId === null ? [choice.reason] : []));
  const gap = readGap(db, project) ?? coverage.reason;
  const reasons = [...noId, ...(gap === null ? [] : [gap])];
  if (reasons.length > 0) return unknownMerges(reasons.join("; "));

  const idList = JSON.stringify(ids);
  const facts = db
    .query<FactRow, Bindings>(
      `SELECT f.experiment_id AS experimentId, f.requested_since AS since, f.segment, f.sha,
         f.kind, f.repository_id AS repositoryId, f.repo, r.run_key AS runKey, f.number,
         f.merged_at AS mergedAt, f.attribution, f.pr_state AS prState,
         f.committed_at AS committedAt, f.evidence
       FROM experiment_merge_facts f
       JOIN experiment_merge_reads r USING (experiment_id, requested_since)
       WHERE f.experiment_id IN (SELECT value FROM json_each($ids))
         AND coalesce(f.merged_at, f.committed_at, r.requested_since) >= r.requested_since
         AND coalesce(f.merged_at, f.committed_at, r.requested_since) < r.requested_until
       ORDER BY f.experiment_id, f.requested_since, f.segment, f.sha, f.kind`
    )
    .all({ ids: idList });

  const files = filesOf(db, idList);
  const revisions = byRevision(facts, "merge").map((group) => {
    const times = new Set(group.map((fact) => fact.mergedAt));
    const numbers = new Set(group.map((fact) => fact.number));
    const [number] = numbers.size === 1 ? [...numbers] : [null];
    const [mergedAt] = times.size === 1 ? [...times] : [null];
    return {
      group,
      number: number ?? null,
      mergedAt: mergedAt ?? null,
      matched:
        numbers.size === 1 &&
        number !== null &&
        group.every((fact) => fact.attribution === "matched"),
    };
  });
  const undated = revisions.filter((revision) => revision.mergedAt === null).length;
  if (undated > 0)
    return unknownMerges(
      `${plural(undated, "merge of the experiments has", "merges of the experiments have")} no merge time, or two different merge times, so the merges of no period can be counted`
    );
  const revisionsOfPull = new Map<string, number>();
  for (const { group, number } of revisions)
    if (number !== null) {
      const key = JSON.stringify([group[0].repositoryId, number]);
      revisionsOfPull.set(key, (revisionsOfPull.get(key) ?? 0) + 1);
    }

  const gaps = new Map<Gap, number>();
  const counted = (gap: Gap | null) => {
    if (gap !== null) gaps.set(gap, (gaps.get(gap) ?? 0) + 1);
  };
  const pulls = revisions
    .filter(({ mergedAt }) => mergedAt !== null && mergedAt >= from && mergedAt < to)
    .map(({ group, number, mergedAt, matched }) => {
      const [fact] = group;
      const single =
        matched && (revisionsOfPull.get(JSON.stringify([fact.repositoryId, number])) ?? 0) === 1;
      const { kind, gap } = single
        ? agreedKind(group, files)
        : { kind: "unknown" as const, gap: "attribution" as const };
      counted(gap);
      return {
        repo: fact.repo,
        repositoryId: fact.repositoryId,
        runKey: fact.runKey,
        number,
        sha: fact.sha,
        mergedAt: iso(mergedAt ?? 0),
        kind,
        changedPaths: changedPaths(files.get(factKey(fact)) ?? []),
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
  for (const group of byRevision(facts, "commit")) {
    const [fact] = group;
    const times = new Set(group.map((each) => each.committedAt));
    const [committedAt] = times.size === 1 ? [...times] : [null];
    const at = committedAt ?? null;
    if (at !== null && (at < from || at >= to)) continue;
    const { kind } = agreedKind(group, files);
    if (group.every((each) => each.prState === "direct")) {
      if (kind !== "other")
        direct.push({
          repo: fact.repo,
          repositoryId: fact.repositoryId,
          runKey: fact.runKey,
          sha: fact.sha,
          committedAt: at === null ? null : iso(at),
          kind,
          changedPaths: changedPaths(files.get(factKey(fact)) ?? []),
        });
    } else if (kind !== "other") {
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
    const day = Math.floor(Date.parse(pull.mergedAt) / dayMs) * dayMs;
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
        gaps.size === 0
          ? null
          : (Object.keys(gapWords) as Gap[])
              .flatMap((gap) => {
                const n = gaps.get(gap);
                return n === undefined ? [] : [gapWords[gap](n)];
              })
              .join("; "),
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
  };
}
