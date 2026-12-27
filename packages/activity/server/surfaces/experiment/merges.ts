import type { Database } from "bun:sqlite";
import { type Migration, type SurfacePreparation, surfacePreparation } from "../../model";
import { type Bindings, iso } from "../../selection";
import { pullsSurface } from "../pulls/schema";
import type { Experiment, MergeKind } from "./contract";

type Delivered = Experiment["delivered"];
type Source = Experiment["sources"]["merges"];
/** A source's time in milliseconds, before it is written as a timestamp. */
type Age = { observedAt: number | null; reason: string | null };

/** The name the core keeps the merges' changed files under. */
export const mergeFactsSurface = "experiment-merges";

/**
 * Per merged pull request of an experiment repository, its changed paths and whether it adds a
 * proof, as the telemetry pipeline gives them; `paths` is a JSON array of the changed paths. No
 * refresh step fills this table yet, so until a step of surface `experiment-merges` keeps a
 * write, every merge's kind is unknown.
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

export const deliveredRule =
  "A delivered proof is a merged pull request of the experiment's repository that raises the number of proved functions: it removes a `sorry` from a function's proof file (`Proof.lean`), or adds a proof file with no `sorry`. A merge counts once, however many functions it proves. A merge that changes a proof file and proves no new function, such as a proof redone after its contract changed, changes a proof and is not a delivered proof. Each merge's kind comes from its changed files as the telemetry pipeline records them; a merge with no record is unknown, never counted as no proof.";

/** A function's proof file: a whole file named `Proof.lean`. */
const proofFile = /(^|\/)Proof\.lean$/;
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

function ageOf(preparation: SurfacePreparation | null, generation: string): Age {
  const behind = preparation?.generation !== generation;
  return {
    observedAt: preparation?.observedAt ?? null,
    reason: behind ? (preparation?.reason ?? "the last refresh did not prepare it") : null,
  };
}

/**
 * When the store was read for what a source feeds, and why that data is older than the rest of
 * this data set, where it is.
 */
export function surfaceSource(preparation: SurfacePreparation | null, generation: string): Source {
  const age = ageOf(preparation, generation);
  return { observedAt: age.observedAt === null ? null : iso(age.observedAt), reason: age.reason };
}

/** The counts of one set of merges; a count is unknown while a merge of the set is. */
function countsOf(kinds: readonly MergeKind[]) {
  const unknown = kinds.includes("unknown");
  return {
    merges: kinds.length,
    proofs: unknown ? null : kinds.filter((kind) => kind === "proof").length,
    proofChanges: unknown ? null : kinds.filter((kind) => kind === "proofChange").length,
  };
}

/**
 * The merged pull requests of the experiments' repositories over the window [from, to), each by
 * the framework's rule, with the age of the data they come from. A merge whose changed files the
 * store does not hold is unknown, and leaves every count it would be in unknown.
 */
export function readMerges(
  db: Database,
  repositories: readonly string[],
  from: number,
  to: number,
  generation: string
): { delivered: Delivered; source: Source } {
  const merges = db
    .query<MergeRow, Bindings>(
      `SELECT repo, number, title, merged_at AS mergedAt FROM pulls_pull
       WHERE merged_at >= $from AND merged_at < $to
         AND substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($repositories))
       ORDER BY merged_at, repo, number`
    )
    .all({ from, to, repositories: JSON.stringify(repositories) });
  // The changed files are only as good as the last kept write of their own surface; before one,
  // the table is empty and every merge is unknown, not a merge that changed nothing.
  const facts = surfacePreparation(db, mergeFactsSurface);
  const changed = new Map<string, { addsProof: boolean; paths: string[] }>();
  if (facts?.generation != null && merges.length > 0)
    for (const row of db
      .query<FactRow, Bindings>(
        `SELECT repo, number, adds_proof AS addsProof, paths FROM experiment_merge_files
         WHERE (repo, number) IN (
           SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each($merges)
         )`
      )
      .all({ merges: JSON.stringify(merges.map((merge) => [merge.repo, merge.number])) }))
      changed.set(keyOf(row.repo, row.number), {
        addsProof: row.addsProof === 1,
        paths: JSON.parse(row.paths) as string[],
      });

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

  // The merges are as old as the older of the two reads they come from (a read never kept is the
  // oldest), so that read's reason is the one that explains the age shown. Before the changed
  // files' step keeps a write, the merges' kinds are unknown with their own reason, and their age
  // is the pull requests'.
  const pullsAge = ageOf(surfacePreparation(db, pullsSurface), generation);
  const factsAge = facts?.generation == null ? null : ageOf(facts, generation);
  const older =
    factsAge !== null && (factsAge.observedAt ?? -Infinity) < (pullsAge.observedAt ?? -Infinity)
      ? factsAge
      : pullsAge;
  const source: Source = {
    observedAt: older.observedAt === null ? null : iso(older.observedAt),
    reason: older.reason ?? pullsAge.reason ?? factsAge?.reason ?? null,
  };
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
  };
}
