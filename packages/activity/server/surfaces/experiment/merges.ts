import type { Database } from "bun:sqlite";
import { type Migration, surfacePreparation } from "../../model";
import { type Bindings, iso, keptRead, surfaceSource } from "../../selection";
import { mergeCoverage } from "../pulls/read";
import type { Experiment, ExperimentSource, MergeKind } from "./contract";

type Delivered = Experiment["delivered"];

/** The surface whose preparation records the last kept write of the merge facts tables. */
export const mergeFactsSurface = "experiment-merges";

/**
 * What the telemetry pipeline records of each merge commit of an experiment repository, as its
 * view keeps it: one row per (repo, merge SHA), the newest whole row of that merge commit.
 * `experiment_merge_facts` holds `repo` as `<owner>/<name>`, the exact merge commit `merge_sha`,
 * the pull request `number` the merge is attributed to (null when no pull request is, or a newer
 * row withdrew the attribution), and `merged_at` in Unix milliseconds (null when the view gives
 * none). `experiment_merge_files` holds one row for each file the merge commit changed: `status`
 * is GitHub's status of the file (`added`, `removed`, `modified`, `renamed`, `copied`,
 * `changed`, `unchanged`), `old_path` its path before the merge (null for an added file; a copy's
 * source) and `new_path` its path after it (null for a removed file). `sorry_before` and
 * `sorry_after` count the proof placeholders (`sorry` or `admit`, outside comments and strings)
 * in the file before and after the merge, at `old_path` and `new_path`. A side whose path is a
 * function proof file (whole name `Proof.lean`, not under `LinuxProof/`) is a proof side, and the
 * writer records its count; it may leave the count of any other side null. A copy has one side,
 * its new path, whatever its source. A writer keeps the newest whole row of each (repo, merge
 * SHA), nulls included: it replaces the row (INSERT OR REPLACE) and all of its file rows, so a
 * newer row with a null `number` leaves the merge attributed to no pull request. It records every
 * changed file of a merge commit. No refresh step fills these tables yet, so until a step of
 * surface `experiment-merges` keeps a write, every merge's kind is unknown.
 */
export const mergeMigrations: readonly Migration[] = [
  {
    id: "experiment.003",
    sql: `
      CREATE TABLE experiment_merge_facts (
        repo TEXT NOT NULL, merge_sha TEXT NOT NULL,
        number INTEGER, merged_at INTEGER,
        PRIMARY KEY (repo, merge_sha)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_merge_facts_pull ON experiment_merge_facts (repo, number);
      CREATE TABLE experiment_merge_files (
        repo TEXT NOT NULL, merge_sha TEXT NOT NULL,
        old_path TEXT, new_path TEXT, status TEXT NOT NULL,
        sorry_before INTEGER, sorry_after INTEGER
      ) STRICT;
      CREATE INDEX experiment_merge_files_merge ON experiment_merge_files (repo, merge_sha);
    `,
  },
];

const deliveredRule =
  "A delivered proof is a merged pull request of the experiment's repository that lowers the count of placeholders (`sorry` or `admit`, outside comments and strings) in a function's proof file (`Proof.lean`), or adds a proof file with none. It counts once, however many files it changes. A merge that changes a proof file and lowers no count changes a proof and is not a delivered proof. The counts are evidence of a proof, not proof of a net rise in verified functions; the CI grades, where they can be read, are the verification beside them. A merge whose evidence the store does not hold in full, or holds in conflict, is unknown, never counted as no proof.";

const repositoryExperiment = /^linux-exp-[a-z0-9-]+$/;
const proofFile = /(^|\/)Proof\.lean$/;
const proofPath = (path: string | null) =>
  path !== null && proofFile.test(path) && !path.startsWith("LinuxProof/");
const dayMs = 86_400_000;

/**
 * Whether experiment `id` names a repository of its own: a Linux experiment's repository is
 * named for it, `<owner>/linux-exp-…`.
 */
export const namesRepository = (id: string) => repositoryExperiment.test(id);

/**
 * The repositories that the experiments name, and why the experiments' merges and grades are
 * unknown when some experiment names none (`unnamed`, null when each names one).
 */
export function experimentRepositories(experiments: readonly string[]): {
  repositories: string[];
  unnamed: string | null;
} {
  const repositories = experiments.filter(namesRepository);
  const without = experiments.filter((id) => !namesRepository(id));
  const one = without.length === 1;
  return {
    repositories,
    unnamed:
      without.length > 0
        ? `${without.join(", ")} name${one ? "s" : ""} no repository of ${one ? "its" : "their"} own`
        : repositories.length === 0
          ? "no experiment names a repository"
          : null,
  };
}

interface MergeRow {
  repo: string;
  number: number;
  title: string | null;
  mergedAt: number;
}

interface FactRow {
  repo: string;
  number: number;
  sha: string;
  mergedAt: number | null;
}

interface FileRow {
  repo: string;
  sha: string;
  oldPath: string | null;
  newPath: string | null;
  status: string;
  before: number | null;
  after: number | null;
}

const keyOf = (repo: string, id: number | string) => `${repo}\u0000${id}`;
const mergeCount = (n: number) => `${n} merge${n === 1 ? "" : "s"}`;

/** The words of each way a merge's evidence is incomplete, for `n` merges. */
const gapWords = {
  facts: (n: number) => `the store holds no merge facts of ${mergeCount(n)}`,
  conflict: (n: number) =>
    `${mergeCount(n)} ${n === 1 ? "has" : "have"} facts of more than one merge commit`,
  time: (n: number) => `the facts of ${mergeCount(n)} give no merge time`,
  files: (n: number) => `the store does not hold the complete changed files of ${mergeCount(n)}`,
};
type Gap = keyof typeof gapWords;

function countsOf(kinds: readonly MergeKind[]) {
  const unknown = kinds.includes("unknown");
  return {
    merges: kinds.length,
    proofs: unknown ? null : kinds.filter((kind) => kind === "proof").length,
    proofChanges: unknown ? null : kinds.filter((kind) => kind === "proofChange").length,
  };
}

function kindOf(files: readonly FileRow[]): MergeKind {
  if (files.length === 0) return "unknown";
  let adds = false;
  let touches = false;
  for (const { status, oldPath, newPath, before, after } of files) {
    const oldSide = status !== "copied" && proofPath(oldPath);
    const newSide = proofPath(newPath);
    if (!oldSide && !newSide) continue;
    touches = true;
    if ((oldSide && before === null) || (newSide && after === null)) return "unknown";
    if (newSide && !oldSide) adds ||= after === 0;
    else if (oldSide && newSide && before !== null && after !== null) {
      if (status === "unchanged" && after !== before) return "unknown";
      adds ||= after < before;
    }
  }
  return adds ? "proof" : touches ? "proofChange" : "other";
}

/** The merges of a window as `readMerges` reads them. */
export interface MergesRead {
  delivered: Delivered;
  source: ExperimentSource;
  /** The time up to which the merges are complete; null while they are unknown. */
  coveredThrough: number | null;
}

/**
 * The merged pull requests of the experiments' repositories over the window [from, to), each by
 * the framework's rule, with the age of the data they come from. The merges are unknown, with
 * the reason, when an experiment names no repository or the Pulls surface never read them or
 * last read them at or before `from`; otherwise they are complete through that read
 * (`coveredThrough`). The credited pull requests whose merge the Pulls surface does not know yet
 * are counted apart (`mergeCoverage`). A merge's facts are the kept rows attributed to its pull
 * request; with none, with more than one merge commit, with no merge time, or without its changed
 * files in full, the merge is unknown and leaves every count it would be in unknown, and the
 * reason counts each of these.
 */
export function readMerges(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  generation: string
): MergesRead {
  const { repositories, unnamed } = experimentRepositories(experiments);
  const pullsCoverage = mergeCoverage(db, repositories, from, to);
  const facts = surfacePreparation(db, mergeFactsSurface);
  const pullsRead = pullsCoverage.readAt;
  const factsRead = keptRead(facts);
  const source = surfaceSource(
    factsRead !== null && factsRead < (pullsRead ?? -Infinity) ? facts : pullsCoverage.preparation,
    generation
  );
  const gap =
    unnamed ??
    (pullsRead === null
      ? pullsCoverage.preparation?.reason
        ? `the pull requests were never read: ${pullsCoverage.preparation.reason}`
        : "the pull requests were never read"
      : pullsRead <= from
        ? `the pull requests were last read at ${iso(pullsRead)}, before the window`
        : null);
  if (gap !== null)
    return {
      delivered: {
        rule: deliveredRule,
        repositories,
        merges: null,
        proofs: null,
        proofChanges: null,
        unknown: null,
        pending: null,
        reason: gap,
        days: [],
        pulls: [],
      },
      source,
      coveredThrough: null,
    };

  const merges = db
    .query<MergeRow, Bindings>(
      `SELECT repo, number, title, merged_at AS mergedAt FROM pulls_pull
       WHERE merged_at >= $from AND merged_at < $to
         AND substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($names))
       ORDER BY merged_at, repo, number`
    )
    .all({ from, to, names: JSON.stringify(repositories) });
  const factsByPull = new Map<string, FactRow[]>();
  if (factsRead !== null && merges.length > 0)
    for (const row of db
      .query<FactRow, Bindings>(
        `SELECT repo, number, merge_sha AS sha, merged_at AS mergedAt FROM experiment_merge_facts
         WHERE (repo, number) IN (SELECT value ->> 0, value ->> 1 FROM json_each($merges))`
      )
      .all({ merges: JSON.stringify(merges.map((merge) => [merge.repo, merge.number])) })) {
      const key = keyOf(row.repo, row.number);
      factsByPull.set(key, [...(factsByPull.get(key) ?? []), row]);
    }
  const single = [...factsByPull.values()].flatMap((rows) => (rows.length === 1 ? rows : []));
  const filesBySha = new Map<string, FileRow[]>();
  if (single.length > 0)
    for (const row of db
      .query<FileRow, Bindings>(
        `SELECT repo, merge_sha AS sha, old_path AS oldPath, new_path AS newPath, status,
           sorry_before AS before, sorry_after AS after
         FROM experiment_merge_files
         WHERE (repo, merge_sha) IN (SELECT value ->> 0, value ->> 1 FROM json_each($shas))
         ORDER BY coalesce(new_path, old_path)`
      )
      .all({ shas: JSON.stringify(single.map((fact) => [fact.repo, fact.sha])) })) {
      const key = keyOf(row.repo, row.sha);
      filesBySha.set(key, [...(filesBySha.get(key) ?? []), row]);
    }

  const gaps = new Map<Gap, number>();
  const pulls = merges.map((merge) => {
    const rows = factsByPull.get(keyOf(merge.repo, merge.number)) ?? [];
    const fact = rows.length === 1 ? rows[0] : undefined;
    const files = fact === undefined ? [] : (filesBySha.get(keyOf(fact.repo, fact.sha)) ?? []);
    const kind = fact === undefined || fact.mergedAt === null ? "unknown" : kindOf(files);
    const gap: Gap | null =
      rows.length === 0
        ? "facts"
        : fact === undefined
          ? "conflict"
          : fact.mergedAt === null
            ? "time"
            : kind === "unknown"
              ? "files"
              : null;
    if (gap !== null) gaps.set(gap, (gaps.get(gap) ?? 0) + 1);
    return {
      ...merge,
      mergedAt: iso(merge.mergedAt),
      kind,
      changedPaths:
        files.length === 0 ? null : files.flatMap((file) => file.newPath ?? file.oldPath ?? []),
    };
  });
  const byDay = new Map<number, MergeKind[]>();
  for (const pull of pulls) {
    const day = Math.floor(Date.parse(pull.mergedAt) / dayMs) * dayMs;
    const kinds = byDay.get(day) ?? [];
    kinds.push(pull.kind);
    byDay.set(day, kinds);
  }
  const unknown = pulls.filter((pull) => pull.kind === "unknown").length;
  const reason =
    unknown === 0
      ? null
      : factsRead === null
        ? "the store holds no changed files of a merge: the telemetry pipeline does not give them yet"
        : (Object.keys(gapWords) as Gap[])
            .flatMap((gap) => {
              const n = gaps.get(gap);
              return n === undefined ? [] : [gapWords[gap](n)];
            })
            .join("; ");
  return {
    delivered: {
      rule: deliveredRule,
      repositories,
      ...countsOf(pulls.map((pull) => pull.kind)),
      unknown,
      pending: pullsCoverage.pending,
      reason,
      days: [...byDay]
        .sort(([a], [b]) => a - b)
        .map(([day, kinds]) => ({ day: iso(day), ...countsOf(kinds) })),
      pulls,
    },
    source,
    coveredThrough: pullsRead,
  };
}

/**
 * The delivered proofs merged in [from, to), or why they are unknown: the merges are unknown or
 * complete only to before `to` (`coveredThrough`), a credited pull request that may have merged
 * in the span is pending (`mergeCoverage` over the span), or a merge in the span has kind
 * unknown.
 */
export function proofsMergedIn(
  db: Database,
  { delivered, coveredThrough }: MergesRead,
  from: number,
  to: number
): { proofs: number | null; reason: string | null } {
  if (coveredThrough === null)
    return { proofs: null, reason: delivered.reason ?? "the merges are unknown" };
  if (coveredThrough < to)
    return {
      proofs: null,
      reason: `the pull requests were last read at ${iso(coveredThrough)}, before ${iso(to)}`,
    };
  const pending = mergeCoverage(db, delivered.repositories, from, to).pending ?? 0;
  if (pending > 0)
    return {
      proofs: null,
      reason: `${pending} credited pull request${pending === 1 ? " that may have merged in these times is" : "s that may have merged in these times are"} not loaded yet or behind`,
    };
  const kinds = delivered.pulls
    .filter((pull) => {
      const mergedAt = Date.parse(pull.mergedAt);
      return mergedAt >= from && mergedAt < to;
    })
    .map((pull) => pull.kind);
  const unknown = kinds.filter((kind) => kind === "unknown").length;
  return unknown > 0
    ? {
        proofs: null,
        reason: `the store does not hold the complete evidence of ${mergeCount(unknown)} in these times`,
      }
    : { proofs: countsOf(kinds).proofs, reason: null };
}
