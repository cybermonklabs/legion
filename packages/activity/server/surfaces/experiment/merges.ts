import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Migration, type SurfacePreparation, surfacePreparation } from "../../model";
import { type Bindings, iso } from "../../selection";
import { pullsSurface } from "../pulls/schema";
import type { Experiment, ExperimentSource, MergeKind } from "./contract";
import { surfaceSource } from "./sources";

type Delivered = Experiment["delivered"];

/** The surface whose preparation records the last kept write of `experiment_merge_files`. */
export const mergeFactsSurface = "experiment-merges";

/**
 * Per merged pull request of an experiment repository, what the telemetry pipeline records of
 * its changed files. A writer stores `paths` as a JSON array of the changed paths, each a
 * non-empty string, and `adds_proof` as 1 when the merge raises the number of proved functions,
 * else 0. A row whose `paths` is not such an array is no record of its merge, whose kind then is
 * unknown. No refresh step fills this table yet, so until a step of surface `experiment-merges`
 * keeps a write, every merge's kind is unknown.
 */
export const mergeMigrations: readonly Migration[] = [
  {
    id: "experiment.003",
    sql: `
      CREATE TABLE experiment_merge_files (
        repo TEXT NOT NULL, number INTEGER NOT NULL,
        adds_proof INTEGER NOT NULL CHECK (adds_proof IN (0, 1)),
        paths TEXT NOT NULL,
        PRIMARY KEY (repo, number)
      ) WITHOUT ROWID, STRICT;
    `,
  },
];

const deliveredRule =
  "A delivered proof is a merged pull request of the experiment's repository that raises the number of proved functions: it removes the last `sorry` from a function's proof file (`Proof.lean`), or adds a proof file with no `sorry`. A merge counts once, however many functions it proves. A merge that changes a proof file and proves no new function, such as a proof redone after its contract changed, changes a proof and is not a delivered proof. Each merge's kind comes from its changed files as the telemetry pipeline records them; a merge with no record is unknown, never counted as no proof.";

const proofFile = /(^|\/)Proof\.lean$/;
const changedPathsSchema = z.array(z.string().min(1));
const dayMs = 86_400_000;

interface MergeRow {
  repo: string;
  number: number;
  title: string | null;
  mergedAt: number;
}

interface FactRow {
  repo: string;
  number: number;
  addsProof: number;
  paths: string;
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

function coverageGap(
  db: Database,
  repositories: readonly string[],
  pulls: SurfacePreparation | null,
  from: number,
  to: number
): string | null {
  if (repositories.length === 0) return "the experiment names no repository of its own";
  if (pulls?.generation == null || pulls.observedAt === null)
    return pulls?.reason
      ? `the pull requests were never read: ${pulls.reason}`
      : "the pull requests were never read";
  if (pulls.observedAt <= from)
    return `the pull requests were last read at ${iso(pulls.observedAt)}, before the window`;
  const notLoaded =
    db
      .query<{ n: number }, Bindings>(
        `SELECT count(DISTINCT p.repo || char(0) || p.number) AS n
         FROM pulls_pull p JOIN pulls_credit c ON c.repo = p.repo AND c.number = p.number
         WHERE p.loaded = 0 AND c.terminal = 'merged'
           AND (c.terminal_at IS NULL OR (c.terminal_at >= $from AND c.terminal_at < $to))
           AND substr(p.repo, instr(p.repo, '/') + 1) IN (SELECT value FROM json_each($repositories))`
      )
      .get({ repositories: JSON.stringify(repositories), from, to })?.n ?? 0;
  if (notLoaded > 0)
    return `${notLoaded} merged pull request${notLoaded === 1 ? "" : "s"} that may fall in the window ${notLoaded === 1 ? "is" : "are"} not loaded yet, so the merges are not all known`;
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
 * the reason, when no repository is named or the pull requests' data does not cover the window:
 * never kept, read at or before `from`, or a pull request of the repository not loaded yet whose
 * credit says it merged in the window or at an unknown time (the Pulls surface writes a row for
 * every credited pull request before it reads its records, so such a row has no merge time). A
 * merge whose changed files the store does not hold is unknown, and leaves every count it would
 * be in unknown.
 */
export function readMerges(
  db: Database,
  repositories: readonly string[],
  from: number,
  to: number,
  generation: string
): MergesRead {
  const pullsPreparation = surfacePreparation(db, pullsSurface);
  const facts = surfacePreparation(db, mergeFactsSurface);
  const older =
    facts?.generation != null &&
    (facts.observedAt ?? -Infinity) < (pullsPreparation?.observedAt ?? -Infinity)
      ? facts
      : pullsPreparation;
  const source = surfaceSource(older, generation);
  const gap = coverageGap(db, repositories, pullsPreparation, from, to);
  if (gap !== null)
    return {
      delivered: {
        rule: deliveredRule,
        repositories: [...repositories],
        merges: null,
        proofs: null,
        proofChanges: null,
        unknown: 0,
        reason: gap,
        days: [],
        pulls: [],
      },
      source,
      readAt: null,
    };

  const merges = db
    .query<MergeRow, Bindings>(
      `SELECT repo, number, title, merged_at AS mergedAt FROM pulls_pull
       WHERE merged_at >= $from AND merged_at < $to
         AND substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($repositories))
       ORDER BY merged_at, repo, number`
    )
    .all({ from, to, repositories: JSON.stringify(repositories) });
  const changed = new Map<string, { addsProof: boolean; paths: string[] }>();
  if (facts?.generation != null && merges.length > 0)
    for (const row of db
      .query<FactRow, Bindings>(
        `SELECT repo, number, adds_proof AS addsProof, paths FROM experiment_merge_files
         WHERE json_valid(paths) AND (repo, number) IN (
           SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each($merges)
         )`
      )
      .all({ merges: JSON.stringify(merges.map((merge) => [merge.repo, merge.number])) })) {
      const paths = changedPathsSchema.safeParse(JSON.parse(row.paths));
      if (paths.success)
        changed.set(keyOf(row.repo, row.number), {
          addsProof: row.addsProof === 1,
          paths: paths.data,
        });
    }

  const pulls = merges.map((merge) => {
    const fact = changed.get(keyOf(merge.repo, merge.number));
    const kind: MergeKind =
      fact === undefined
        ? "unknown"
        : fact.addsProof
          ? "proof"
          : fact.paths.some((path) => proofFile.test(path))
            ? "proofChange"
            : "other";
    return { ...merge, mergedAt: iso(merge.mergedAt), kind, changedPaths: fact?.paths ?? null };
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
      : facts?.generation == null
        ? "the store holds no changed files of a merge: the telemetry pipeline does not give them yet"
        : `the telemetry pipeline holds no changed files of ${unknown} merge${unknown === 1 ? "" : "s"} yet`;
  return {
    delivered: {
      rule: deliveredRule,
      repositories: [...repositories],
      ...countsOf(pulls.map((pull) => pull.kind)),
      unknown,
      reason,
      days: [...byDay]
        .sort(([a], [b]) => a - b)
        .map(([day, kinds]) => ({ day: iso(day), ...countsOf(kinds) })),
      pulls,
    },
    source,
    readAt: pullsPreparation?.observedAt ?? null,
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
