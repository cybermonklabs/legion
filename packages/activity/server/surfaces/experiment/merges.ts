import type { Database } from "bun:sqlite";
import { type Migration, type SurfacePreparation, surfacePreparation } from "../../model";
import { type Bindings, iso, keptRead, surfaceSource } from "../../selection";
import { pullsSurface } from "../pulls/schema";
import type { Experiment, ExperimentSource, MergeKind } from "./contract";

type Delivered = Experiment["delivered"];

/** The surface whose preparation records the last kept write of the merge facts tables. */
export const mergeFactsSurface = "experiment-merges";

/**
 * What the telemetry pipeline records of each merged pull request of an experiment repository.
 * `experiment_merge_facts` holds one row per merge: `repo` as `<owner>/<name>`, the pull
 * request's `number`, its exact merge commit `merge_sha`, and `merged_at` in Unix milliseconds.
 * `experiment_merge_files` holds one row for each file the merge changed: `status` is GitHub's
 * status of the file (`added`, `removed`, `modified`, `renamed`, `copied`, `changed`), `old_path`
 * its path before the merge (null for an added file) and `new_path` its path after it (null for a
 * removed file). `sorry_before` and `sorry_after` count the proof placeholders (`sorry` or
 * `admit`, outside comments and strings) in the file before and after the merge, at `old_path`
 * and `new_path`, each null where the file does not exist on that side. A writer records every
 * changed file of a merge, and both counts of each function proof file (`Proof.lean`) on each
 * side where it exists; it may leave other files' counts null. No refresh step fills these tables
 * yet, so until a step of surface `experiment-merges` keeps a write, every merge's kind is
 * unknown.
 */
export const mergeMigrations: readonly Migration[] = [
  {
    id: "experiment.003",
    sql: `
      CREATE TABLE experiment_merge_facts (
        repo TEXT NOT NULL, number INTEGER NOT NULL,
        merge_sha TEXT NOT NULL, merged_at INTEGER NOT NULL,
        PRIMARY KEY (repo, number)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_merge_files (
        repo TEXT NOT NULL, number INTEGER NOT NULL,
        old_path TEXT, new_path TEXT, status TEXT NOT NULL,
        sorry_before INTEGER, sorry_after INTEGER
      ) STRICT;
      CREATE INDEX experiment_merge_files_merge ON experiment_merge_files (repo, number);
    `,
  },
];

/**
 * Deletes the merge facts and changed files of every repository the store hides
 * (`hidden_repositories`, names as `<owner>/<repo>`, compared without case), synchronously, in
 * `experiment_merge_facts` and `experiment_merge_files` only. The step of surface
 * `experiment-merges` attaches it as its `dropHidden` once `RefreshStep` has that hook.
 */
export function dropHiddenMerges(db: Database): void {
  for (const table of ["experiment_merge_facts", "experiment_merge_files"])
    db.run(
      `DELETE FROM ${table} WHERE lower(repo) IN (SELECT lower(repository) FROM hidden_repositories)`
    );
}

const deliveredRule =
  "A delivered proof is a merged pull request of the experiment's repository that lowers the count of placeholders (`sorry` or `admit`, outside comments and strings) in a function's proof file (`Proof.lean`), or adds a proof file with none. It counts once, however many files it changes. A merge that changes a proof file and lowers no count changes a proof and is not a delivered proof. The counts are evidence of a proof, not proof of a net rise in verified functions; the CI grades, where they can be read, are the verification beside them. A merge whose evidence the store does not hold in full is unknown, never counted as no proof.";

const repositoryExperiment = /^linux-exp-[a-z0-9-]+$/;
const proofFile = /(^|\/)Proof\.lean$/;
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

interface FileRow {
  repo: string;
  number: number;
  oldPath: string | null;
  newPath: string | null;
  status: string | null;
  before: number | null;
  after: number | null;
}

const keyOf = (repo: string, number: number) => `${repo}\u0000${number}`;

function countsOf(kinds: readonly MergeKind[]) {
  const unknown = kinds.includes("unknown");
  return {
    merges: kinds.length,
    proofs: unknown ? null : kinds.filter((kind) => kind === "proof").length,
    proofChanges: unknown ? null : kinds.filter((kind) => kind === "proofChange").length,
  };
}

function kindOf(files: readonly FileRow[] | undefined): MergeKind {
  if (files === undefined || files.length === 0) return "unknown";
  const proofs = files.filter((file) => proofFile.test(file.newPath ?? file.oldPath ?? ""));
  if (
    proofs.some(
      (file) =>
        (file.newPath !== null && file.after === null) ||
        (file.oldPath !== null && file.before === null)
    )
  )
    return "unknown";
  if (
    proofs.some(
      (file) =>
        file.after !== null &&
        (file.before === null
          ? file.status === "added" && file.after === 0
          : file.after < file.before)
    )
  )
    return "proof";
  return proofs.length > 0 ? "proofChange" : "other";
}

function coverageGap(pulls: SurfacePreparation | null, from: number): string | null {
  const read = keptRead(pulls);
  if (read === null)
    return pulls?.reason
      ? `the pull requests were never read: ${pulls.reason}`
      : "the pull requests were never read";
  if (read <= from) return `the pull requests were last read at ${iso(read)}, before the window`;
  return null;
}

/** The merges of a window as `readMerges` reads them. */
export interface MergesRead {
  delivered: Delivered;
  source: ExperimentSource;
  /** When the pull requests were read; null while the merges are unknown. */
  readAt: number | null;
}

/**
 * The merged pull requests of the experiments' repositories over the window [from, to), each by
 * the framework's rule, with the age of the data they come from. The merges are unknown, with
 * the reason, when an experiment names no repository or the pull requests were never read or
 * last read at or before `from`. A credited pull request the Pulls surface has not loaded, and
 * whose merge time the store does not hold, is counted apart: a merge of it is in no count. A
 * merge whose evidence the store does not hold in full is unknown, and leaves every count it
 * would be in unknown.
 */
export function readMerges(
  db: Database,
  experiments: readonly string[],
  from: number,
  to: number,
  generation: string
): MergesRead {
  const { repositories, unnamed } = experimentRepositories(experiments);
  const pullsPreparation = surfacePreparation(db, pullsSurface);
  const facts = surfacePreparation(db, mergeFactsSurface);
  const pullsRead = keptRead(pullsPreparation);
  const factsRead = keptRead(facts);
  const source = surfaceSource(
    factsRead !== null && factsRead < (pullsRead ?? -Infinity) ? facts : pullsPreparation,
    generation
  );
  const gap = unnamed ?? coverageGap(pullsPreparation, from);
  if (gap !== null)
    return {
      delivered: {
        rule: deliveredRule,
        repositories,
        merges: null,
        proofs: null,
        proofChanges: null,
        unknown: null,
        notLoaded: null,
        reason: gap,
        days: [],
        pulls: [],
      },
      source,
      readAt: null,
    };

  const names = JSON.stringify(repositories);
  const ofRepositories =
    "substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($names))";
  const merges = db
    .query<MergeRow, Bindings>(
      `SELECT repo, number, title, merged_at AS mergedAt FROM pulls_pull
       WHERE merged_at >= $from AND merged_at < $to AND ${ofRepositories}
       ORDER BY merged_at, repo, number`
    )
    .all({ from, to, names });
  const notLoaded =
    db
      .query<{ n: number }, Bindings>(
        `SELECT count(*) AS n FROM pulls_pull
         WHERE loaded = 0 AND merged_at IS NULL AND ${ofRepositories}`
      )
      .get({ names })?.n ?? 0;
  const evidence = new Map<string, FileRow[]>();
  if (factsRead !== null && merges.length > 0)
    for (const row of db
      .query<FileRow, Bindings>(
        `SELECT f.repo, f.number, m.old_path AS oldPath, m.new_path AS newPath, m.status,
           m.sorry_before AS before, m.sorry_after AS after
         FROM experiment_merge_facts f
         LEFT JOIN experiment_merge_files m ON m.repo = f.repo AND m.number = f.number
         WHERE (f.repo, f.number) IN (SELECT value ->> 0, value ->> 1 FROM json_each($merges))
         ORDER BY coalesce(m.new_path, m.old_path)`
      )
      .all({ merges: JSON.stringify(merges.map((merge) => [merge.repo, merge.number])) })) {
      const key = keyOf(row.repo, row.number);
      const files = evidence.get(key) ?? [];
      if (row.status !== null) files.push(row);
      evidence.set(key, files);
    }

  const pulls = merges.map((merge) => {
    const files = evidence.get(keyOf(merge.repo, merge.number));
    return {
      ...merge,
      mergedAt: iso(merge.mergedAt),
      kind: kindOf(files),
      changedPaths:
        files === undefined || files.length === 0
          ? null
          : files.flatMap((file) => file.newPath ?? file.oldPath ?? []),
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
        : `the store does not hold the complete changed files of ${unknown} merge${unknown === 1 ? "" : "s"}`;
  return {
    delivered: {
      rule: deliveredRule,
      repositories,
      ...countsOf(pulls.map((pull) => pull.kind)),
      unknown,
      notLoaded,
      reason,
      days: [...byDay]
        .sort(([a], [b]) => a - b)
        .map(([day, kinds]) => ({ day: iso(day), ...countsOf(kinds) })),
      pulls,
    },
    source,
    readAt: pullsRead,
  };
}

/**
 * The delivered proofs merged in [from, to); null while the window's merges are unknown, the
 * pull requests were read before `to`, or a merge in that span has kind unknown.
 */
export function proofsMergedIn(
  { delivered, readAt }: Pick<MergesRead, "delivered" | "readAt">,
  from: number,
  to: number
): number | null {
  if (readAt === null || readAt < to) return null;
  return countsOf(
    delivered.pulls
      .filter((pull) => {
        const mergedAt = Date.parse(pull.mergedAt);
        return mergedAt >= from && mergedAt < to;
      })
      .map((pull) => pull.kind)
  ).proofs;
}
