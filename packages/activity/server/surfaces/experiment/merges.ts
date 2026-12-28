import type { Database } from "bun:sqlite";
import { surfacePreparation } from "../../model";
import { type Bindings, iso, keptRead, surfaceSource } from "../../selection";
import type { Experiment, ExperimentSource, MergeKind } from "./contract";

type Delivered = Experiment["delivered"];

/** The surface whose preparation records the last kept read of the merge facts. */
export const mergeFactsSurface = "experiment-merges";

/** The Experiment surface's settings, each from its own variable; an empty variable is unset. */
export interface ExperimentConfiguration {
  /** The owner of the experiments' repositories, `ACTIVITY_EXPERIMENT_REPOSITORY_OWNER`. */
  owner: string | undefined;
  /** The Dispatch project key that the scoped merge facts read is asked for, `ACTIVITY_EXPERIMENT_PROJECT`. */
  project: string | undefined;
}

/**
 * The text of a repository and period whose merge coverage the scoped merge facts read does not
 * show as complete, where the read gives no reason of its own.
 */
export const coverageNotVerified = "Merge coverage for this repository and period is not verified.";

const deliveredRule =
  "A delivered proof is a merged pull request of the experiment's repository that lowers the count of placeholders (`sorry` or `admit`, outside comments and strings) in a function's proof file (`Proof.lean`), or adds a proof file with none. It counts once, however many files it changes. A merge that changes a proof file and lowers no count changes a proof and is not a delivered proof. A commit pushed outside a pull request is not a merge and is not counted. The merges, their times and their files come from the scoped merge facts read of the repository alone, and they are known only for a period that read covers in full. The counts are evidence of a proof, not proof of a net rise in verified functions; the CI grades, where they can be read, are the verification beside them. A merge whose evidence is not complete, or does not agree with itself, is unknown, never counted as no proof.";

const repositoryExperiment = /^linux-exp-[a-z0-9-]+$/;
const proofFile = /(^|\/)Proof\.lean$/;
const proofPath = (path: string | null) =>
  path !== null && proofFile.test(path) && !path.startsWith("LinuxProof/");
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

/**
 * The repositories of the experiments, the one place that chooses them: a Linux experiment
 * `linux-exp-<id>` names the repository `<owner>/linux-exp-<id>`, with the owner from the
 * configuration. `named` lists the experiments that name a repository, `repositories` their full
 * names (none while the configuration names no owner), and `unnamed` says why the experiments'
 * merges and grades are unknown, where they are: no owner is configured, or an experiment names
 * no repository.
 */
export function experimentRepositories(
  experiments: readonly string[],
  owner: string | undefined
): { named: string[]; repositories: string[]; unnamed: string | null } {
  const named = experiments.filter((id) => repositoryExperiment.test(id));
  const without = experiments.filter((id) => !repositoryExperiment.test(id));
  const one = without.length === 1;
  let unnamed: string | null = null;
  if (owner === undefined)
    unnamed =
      "ACTIVITY_EXPERIMENT_REPOSITORY_OWNER names no owner of the experiments' repositories";
  else if (without.length > 0)
    unnamed = `${without.join(", ")} name${one ? "s" : ""} no repository of ${one ? "its" : "their"} own`;
  else if (named.length === 0) unnamed = "no experiment names a repository";
  return {
    named,
    repositories: owner === undefined ? [] : named.map((id) => `${owner}/${id}`),
    unnamed,
  };
}

interface FactRow {
  repo: string;
  sha: string;
  number: number | null;
  mergedAt: number;
  attribution: string;
  evidence: string;
}

interface CommitRow {
  repo: string;
  sha: string;
  prState: string;
  committedAt: number | null;
  evidence: string;
}

interface FileRow {
  repo: string;
  sha: string;
  kind: string;
  oldPath: string | null;
  newPath: string | null;
  status: string;
  before: number | null;
  after: number | null;
  complete: number;
}

interface CoverageRow {
  repo: string;
  since: number;
  until: number;
  consistent: number;
  state: string | null;
  coveredFrom: number | null;
  coveredUntil: number | null;
  reason: string | null;
}

const keyOf = (repo: string, sha: string, kind: string) => `${repo}\u0000${sha}\u0000${kind}`;
const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
const mergeCount = (n: number) => plural(n, "merge", "merges");

/** The words of each way a merge's evidence is not complete or does not agree with itself. */
const gapWords = {
  attribution: (n: number) =>
    `the facts give ${mergeCount(n)} no single pull request and merge time, or one pull request two merge commits`,
  count: (n: number) => `a proof file of ${mergeCount(n)} has no count`,
  files: (n: number) => `the facts do not say the file list of ${mergeCount(n)} is complete`,
  fit: (n: number) =>
    `the status, paths and evidence of the files of ${mergeCount(n)} do not fit together`,
  unresolved: (n: number) =>
    `${plural(n, "commit", "commits")} whose pull request is not resolved touch${n === 1 ? "es" : ""} a proof file, or may`,
};
type Gap = keyof typeof gapWords;

/** Whether a file's status agrees with its paths and counts. */
function fits({ status, oldPath, newPath, before, after }: FileRow) {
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

/** Whether a file has a proof side; a copy has one side, its new path. */
const touchesProof = (file: FileRow) =>
  (file.status !== "copied" && proofPath(file.oldPath)) || proofPath(file.newPath);

/**
 * A merge's or commit's kind by the framework's rule from its files and the facts' evidence of the
 * file list, or the gap that leaves it unknown. Each side of a file is judged by its own path; a
 * copy has one side, its new path.
 */
function kindOf(evidence: string, files: readonly FileRow[]): { kind: MergeKind; gap: Gap | null } {
  if (!files.every(fits)) return { kind: "unknown", gap: "fit" };
  let adds = false;
  let touches = false;
  let counted = true;
  for (const file of files) {
    const oldSide = file.status !== "copied" && proofPath(file.oldPath);
    const newSide = proofPath(file.newPath);
    if (!oldSide && !newSide) continue;
    touches = true;
    const { before, after } = file;
    if (file.complete === 0 || (oldSide && before === null) || (newSide && after === null))
      counted = false;
    else if (newSide && !oldSide) adds ||= after === 0;
    else if (oldSide && newSide && before !== null && after !== null) adds ||= after < before;
  }
  if (!counted) return { kind: "unknown", gap: "count" };
  if (evidence === "no_proof_path")
    return touches ? { kind: "unknown", gap: "fit" } : { kind: "other", gap: null };
  if (evidence !== "complete") return { kind: "unknown", gap: "files" };
  if (!touches) return { kind: "unknown", gap: "fit" };
  return { kind: adds ? "proof" : "proofChange", gap: null };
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

/**
 * Why the merges are unknown before any fact is read: the configuration names no project, or
 * the merge facts were never kept, with the failure and its time when the step failed. Null when
 * a read was kept.
 */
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

/**
 * Why the merges of the window [from, to) are unknown by the read's coverage: a repository the
 * read was not asked for, an answer whose rows name two publications, a window outside the period
 * the read asked for, or coverage that is not complete from `from` through `to`. Null when every
 * repository is covered.
 */
function coverageGap(
  db: Database,
  repositories: readonly string[],
  from: number,
  to: number
): string | null {
  const rows = new Map(
    db
      .query<CoverageRow, Bindings>(
        `SELECT repo, requested_since AS since, requested_until AS until, consistent, state,
           covered_from AS coveredFrom, covered_until AS coveredUntil, reason
         FROM experiment_merge_coverage WHERE repo IN (SELECT value FROM json_each($repositories))`
      )
      .all({ repositories: JSON.stringify(repositories) })
      .map((row) => [row.repo, row])
  );
  const reasons = repositories.flatMap((repo) => {
    const row = rows.get(repo);
    if (row === undefined) return [coverageNotVerified];
    if (row.consistent === 0)
      return [`the merge facts of ${repo} came from more than one publication in one answer`];
    if (row.since > from || row.until < to)
      return [
        `the merge facts of ${repo} were read for ${time(row.since)} to ${time(row.until)}, which does not hold the window`,
      ];
    const covered =
      row.state === "complete" &&
      row.coveredFrom !== null &&
      row.coveredFrom <= from &&
      row.coveredUntil !== null &&
      row.coveredUntil >= to;
    return covered ? [] : [row.reason || coverageNotVerified];
  });
  return reasons.length === 0 ? null : [...new Set(reasons)].join("; ");
}

/**
 * Why no period's merges can be counted: a merge of the repositories whose facts give no merge
 * time, or two, might have merged in any period. Null when every merge has one.
 */
function undatedGap(db: Database, repositories: string): string | null {
  const undated =
    db
      .query<{ n: number }, Bindings>(
        `SELECT count(*) AS n FROM experiment_merge_facts
         WHERE kind = 'merge' AND merged_at IS NULL
           AND repo IN (SELECT value FROM json_each($repositories))`
      )
      .get({ repositories })?.n ?? 0;
  return undated === 0
    ? null
    : `${plural(undated, "merge of the repositories has", "merges of the repositories have")} no merge time, or two different merge times, so the merges of no period can be counted`;
}

function filesOf(db: Database, keys: readonly (readonly [string, string])[]) {
  const files = new Map<string, FileRow[]>();
  if (keys.length === 0) return files;
  for (const row of db
    .query<FileRow, Bindings>(
      `SELECT repo, sha, kind, old_path AS oldPath, new_path AS newPath, status,
         sorry_before AS before, sorry_after AS after, complete
       FROM experiment_merge_files
       WHERE (repo, sha) IN (SELECT value ->> 0, value ->> 1 FROM json_each($keys))
       ORDER BY coalesce(new_path, old_path)`
    )
    .all({ keys: JSON.stringify(keys) })) {
    const key = keyOf(row.repo, row.sha, row.kind);
    files.set(key, [...(files.get(key) ?? []), row]);
  }
  return files;
}

const changedPaths = (files: readonly FileRow[]) =>
  files.length === 0 ? null : files.flatMap((file) => file.newPath ?? file.oldPath ?? []);

/**
 * The merged pull requests of the experiments' repositories over the window [from, to), from the
 * scoped merge facts read alone, each by the framework's rule, with the age of the facts. The
 * merges are unknown, with the reason, when the configuration names no owner or project, an
 * experiment names no repository, the facts were never kept, the read's coverage of a repository
 * does not hold the window, or a merge of the repositories has no merge time. A merge whose
 * attribution the facts do not settle, or whose files are not complete or do not agree with
 * themselves, is unknown and leaves every count it would be in unknown. A commit of the window
 * pushed outside a pull request is never counted: a confirmed direct push that touches a proof
 * file is listed in `commits`, and a commit whose pull request is not resolved and that touches a
 * proof file, or may, leaves the proof counts of its day and of the window unknown. The reason
 * counts each of these.
 */
export function readMerges(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  generation: string,
  configuration: ExperimentConfiguration
): MergesRead {
  const { repositories, unnamed } = experimentRepositories(experiments, configuration.owner);
  const source = surfaceSource(surfacePreparation(db, mergeFactsSurface), generation);
  const names = JSON.stringify(repositories);
  const gap =
    unnamed ??
    readGap(db, configuration.project) ??
    coverageGap(db, repositories, from, to) ??
    undatedGap(db, names);
  if (gap !== null)
    return {
      delivered: {
        rule: deliveredRule,
        repositories,
        merges: null,
        proofs: null,
        proofChanges: null,
        unknown: null,
        reason: gap,
        days: [],
        pulls: [],
        commits: [],
      },
      source,
    };

  const merges = db
    .query<FactRow, Bindings>(
      `SELECT repo, sha, number, merged_at AS mergedAt, attribution, evidence
       FROM experiment_merge_facts
       WHERE kind = 'merge' AND merged_at >= $from AND merged_at < $to
         AND repo IN (SELECT value FROM json_each($names))
       ORDER BY merged_at, repo, number, sha`
    )
    .all({ from, to, names });
  const commits = db
    .query<CommitRow, Bindings>(
      `SELECT repo, sha, pr_state AS prState, committed_at AS committedAt, evidence
       FROM experiment_merge_facts
       WHERE kind = 'commit' AND (committed_at IS NULL OR (committed_at >= $from AND committed_at < $to))
         AND repo IN (SELECT value FROM json_each($names))
       ORDER BY committed_at, repo, sha`
    )
    .all({ from, to, names });
  const files = filesOf(
    db,
    [...merges, ...commits].map((row) => [row.repo, row.sha] as const)
  );

  const gaps = new Map<Gap, number>();
  const counted = (gap: Gap | null) => {
    if (gap !== null) gaps.set(gap, (gaps.get(gap) ?? 0) + 1);
  };
  const pulls = merges.map((merge) => {
    const own = files.get(keyOf(merge.repo, merge.sha, "merge")) ?? [];
    const { kind, gap } =
      merge.attribution === "matched"
        ? kindOf(merge.evidence, own)
        : { kind: "unknown" as const, gap: "attribution" as const };
    counted(gap);
    return {
      repo: merge.repo,
      number: merge.number,
      sha: merge.sha,
      mergedAt: iso(merge.mergedAt),
      kind,
      changedPaths: changedPaths(own),
    };
  });
  const direct: Delivered["commits"] = [];
  const unresolvedDays = new Set<number | null>();
  for (const commit of commits) {
    const own = files.get(keyOf(commit.repo, commit.sha, "commit")) ?? [];
    const touches = own.some(touchesProof);
    if (commit.prState === "direct") {
      if (touches && commit.committedAt !== null)
        direct.push({
          repo: commit.repo,
          sha: commit.sha,
          committedAt: iso(commit.committedAt),
          kind: kindOf(commit.evidence, own).kind,
          changedPaths: changedPaths(own),
        });
    } else if (touches || commit.evidence !== "no_proof_path") {
      counted("unresolved");
      unresolvedDays.add(
        commit.committedAt === null ? null : Math.floor(commit.committedAt / dayMs) * dayMs
      );
    }
  }
  const byDay = new Map<number, MergeKind[]>();
  for (const pull of pulls) {
    const day = Math.floor(Date.parse(pull.mergedAt) / dayMs) * dayMs;
    byDay.set(day, [...(byDay.get(day) ?? []), pull.kind]);
  }
  const unknown = pulls.filter((pull) => pull.kind === "unknown").length;
  return {
    delivered: {
      rule: deliveredRule,
      repositories,
      ...countsOf(
        pulls.map((pull) => pull.kind),
        unresolvedDays.size > 0
      ),
      unknown,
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
