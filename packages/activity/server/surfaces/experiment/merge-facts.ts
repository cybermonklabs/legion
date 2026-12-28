import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import { experimentIdOf, mergeEvidence, mergeFactsSurface } from "./merges";
import { hourMs } from "./storage";

/**
 * The model's copy of the scoped merge facts read `v-experiment-merge-facts`, the view
 * `events.experiment_merge_facts_scoped`, one answer for each piece of the requested period and
 * each experiment ID the read takes (`experimentIdOf`), replaced whole at each refresh. Times are
 * Unix milliseconds; periods are half-open.
 *
 * `experiment_merge_reads` holds one row for each answer: the `experiment_id` and the piece
 * `requested_since` to `requested_until` it was asked for; `consistent` (0 when its rows do not
 * agree: a row names another project or experiment ID, or no positive repository ID, the rows name
 * more than one run key, publication or publication time, a run key or publication is empty, or a
 * segment has two coverage rows); and the `run_key` the read resolved, the publication `version`
 * and its `run_at`, null for an inconsistent or empty answer.
 *
 * `experiment_merge_coverage` holds the coverage row of each segment of a consistent answer: the
 * `segment` key (the JSON array of `repository_id`, `repo` and `registration_version`), those
 * three fields, `measure`, the covered period `covered_from` to `covered_until`, `extended_at`,
 * `state` and `reason`. A consistent answer with no row at all names no source, and a merge or
 * commit of a segment with no coverage row has no coverage recorded.
 *
 * `experiment_merge_facts` holds each merge (`kind` `merge`) and each commit pushed outside a
 * known pull request (`kind` `commit`) of a consistent answer, keyed by its answer, segment, exact
 * `sha` and kind: the segment's `repository_id` and `repo`, the pull request `number` and
 * `merged_at` of a merge as `attribution` settles them, a commit's `pr_state` (`direct` only when
 * every row of the commit says so) and `committed_at` (null where its rows give no single time),
 * and the evidence of the file list. The store can report `declarations_complete`,
 * `declarations_incomplete`, or `no_lean_or_rocq_file`. Unrecognized store values are kept as
 * `unknown` because older tuples can read back with an empty declaration array. `disagree`
 * means the rows of one commit give different evidence or files. `attribution` is `matched`
 * when the merge has one positive pull request number and one exact merge time, `unattributed`
 * when its rows give no single positive number or no merge time, and `times` when they give two
 * merge times. The column admits `shas` for older reads. The current read finds pull requests
 * named by two merge commits across answers. A single positive pull request number is kept
 * even when the merge time is missing.
 *
 * Every row of `experiment_merge_coverage` and `experiment_merge_facts` names a positive
 * `repository_id`, and the `run_key` of its answer is not empty, though the columns admit null:
 * the step keeps the rows of a consistent answer only, and `answerOf` is the one place that
 * checks both. The read (`readMerges`) relies on this and checks neither again.
 *
 * `experiment_merge_files` holds the read's entries of each merge's or commit's files: `old_path`
 * and `new_path` (null for a side that does not exist), `status`, the placeholder counts
 * `sorry_before` and `sorry_after` (null where the file does not exist on that side or the read
 * could not count it), and `complete` (0 where the read could not read or count the file with
 * certainty). `has_declarations` distinguishes a missing list from an empty one.
 * `experiment_merge_declarations` holds the declaration kind, full name (null for unnamed
 * declarations), and placeholder count for each side of a file, by its position in the list.
 *
 * The rebuild in `experiment.005` discards cached answers because upgraded models can have
 * incompatible merge keys. Merges read unknown until a refresh fills the tables.
 */
export const mergeFactsMigrations: readonly Migration[] = [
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
  {
    id: "experiment.005",
    sql: `
      DROP TABLE IF EXISTS experiment_merge_reads;
      DROP TABLE IF EXISTS experiment_merge_coverage;
      DROP TABLE IF EXISTS experiment_merge_facts;
      DROP TABLE IF EXISTS experiment_merge_files;
      CREATE TABLE experiment_merge_reads (
        experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL,
        requested_until INTEGER NOT NULL,
        consistent INTEGER NOT NULL CHECK (consistent IN (0, 1)),
        run_key TEXT, version TEXT, run_at INTEGER,
        PRIMARY KEY (experiment_id, requested_since)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_merge_coverage (
        experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
        repository_id INTEGER, repo TEXT NOT NULL, registration_version TEXT, measure TEXT,
        covered_from INTEGER, covered_until INTEGER, extended_at INTEGER, state TEXT, reason TEXT,
        PRIMARY KEY (experiment_id, requested_since, segment)
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_merge_facts (
        experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
        sha TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('merge', 'commit')),
        repository_id INTEGER, repo TEXT NOT NULL, number INTEGER, merged_at INTEGER,
        attribution TEXT
          CHECK (attribution IN ('matched', 'unattributed', 'times', 'shas')),
        pr_state TEXT, committed_at INTEGER, evidence TEXT NOT NULL,
        CHECK ((kind = 'merge') = (attribution IS NOT NULL AND pr_state IS NULL)),
        PRIMARY KEY (experiment_id, requested_since, segment, sha, kind)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_merge_facts_merged ON experiment_merge_facts (merged_at);
      CREATE TABLE experiment_merge_files (
        experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
        sha TEXT NOT NULL, kind TEXT NOT NULL,
        old_path TEXT, new_path TEXT, status TEXT NOT NULL,
        sorry_before INTEGER, sorry_after INTEGER,
        complete INTEGER NOT NULL CHECK (complete IN (0, 1))
      ) STRICT;
      CREATE INDEX experiment_merge_files_commit
        ON experiment_merge_files (experiment_id, requested_since, segment, sha, kind);
    `,
  },
  {
    id: "experiment.007",
    sql: `
      ALTER TABLE experiment_merge_files ADD COLUMN position INTEGER;
      ALTER TABLE experiment_merge_files ADD COLUMN has_declarations INTEGER NOT NULL DEFAULT 0
        CHECK (has_declarations IN (0, 1));
      CREATE UNIQUE INDEX experiment_merge_files_position
        ON experiment_merge_files (experiment_id, requested_since, segment, sha, kind, position);
      CREATE TABLE experiment_merge_declarations (
        experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
        sha TEXT NOT NULL, kind TEXT NOT NULL,
        file_position INTEGER NOT NULL, declaration_position INTEGER NOT NULL,
        side TEXT NOT NULL CHECK (side IN ('before', 'after')),
        declaration_kind TEXT NOT NULL, name TEXT, count INTEGER NOT NULL CHECK (count >= 0),
        PRIMARY KEY (experiment_id, requested_since, segment, sha, kind, file_position,
          declaration_position),
        FOREIGN KEY (experiment_id, requested_since, segment, sha, kind, file_position)
          REFERENCES experiment_merge_files (
            experiment_id, requested_since, segment, sha, kind, position
          ) ON DELETE CASCADE
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "experiment.008",
    sql: `ALTER TABLE experiment_merge_files ADD COLUMN reason TEXT;`,
  },
];

/**
 * The one statement of the step: the scoped merge facts read for one project and experiment ID
 * over [since, until), each bound a UTC time to the millisecond. The read resolves the run key and
 * the sources itself, takes the latest committed whole publication before it filters, and returns
 * one `coverage` row for each source segment it is authorized for, then that publication's
 * `merge` and `commit` rows.
 */
export const mergeFactsSql = `/* experiment:merge-facts */
  SELECT kind, project, experiment_id AS experimentId, run_key AS runKey, measure,
    registration_version AS registrationVersion, repository_id AS repositoryId, repo, version,
    run_at AS runAt, covered_from AS coveredFrom, covered_until AS coveredUntil,
    extended_at AS extendedAt, state, reason, sha, first_parent AS firstParent, pr,
    pr_state AS prState, merged_at AS mergedAt, committed_at AS committedAt, evidence, files
  FROM events.experiment_merge_facts_scoped(project = {project:String},
    experiment_id = {experiment_id:String}, since = {since:DateTime64(3, 'UTC')},
    until = {until:DateTime64(3, 'UTC')})`;

const executionSeconds = 30;
const pieceMs = 168 * hourMs;
const readsAtOnce = 4;

const whole = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const instant = z.union([
  whole,
  z
    .string()
    .regex(/^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(\.\d+)?Z?$/)
    .transform((text) => Date.parse(`${text.replace(" ", "T").replace(/Z$/, "")}Z`))
    .pipe(z.int()),
]);
const text = z.string().nullable().optional();
const factRow = z.object({
  kind: z.enum(["coverage", "merge", "commit"]),
  project: z.string(),
  experimentId: z.string(),
  runKey: z.string(),
  measure: text,
  registrationVersion: z
    .union([z.string(), z.number()])
    .nullable()
    .optional()
    .transform((value) => (value == null ? null : String(value))),
  repositoryId: whole.nullable(),
  repo: z.string().min(1),
  version: z.string(),
  runAt: instant,
  coveredFrom: instant.nullable().optional(),
  coveredUntil: instant.nullable().optional(),
  extendedAt: instant.nullable().optional(),
  state: text,
  reason: text,
  sha: text,
  firstParent: text,
  pr: whole.nullable().optional(),
  prState: text,
  mergedAt: instant.nullable().optional(),
  committedAt: instant.nullable().optional(),
  evidence: text,
  files: z
    .array(
      z.object({
        old_path: z.string(),
        new_path: z.string(),
        status: z.string().min(1),
        before_count: whole.pipe(z.int().nonnegative()).nullable(),
        after_count: whole.pipe(z.int().nonnegative()).nullable(),
        complete: whole.pipe(z.union([z.literal(0), z.literal(1)])),
        declarations: z
          .array(
            z.object({
              side: z.enum(["before", "after"]),
              kind: z.string().min(1),
              name: z.string().nullable(),
              count: whole.pipe(z.int().nonnegative()),
            })
          )
          .optional(),
        reason: z.string().optional(),
      })
    )
    .nullable()
    .optional(),
});
type FactRow = z.output<typeof factRow>;

function decode(raw: unknown): FactRow {
  const parsed = factRow.safeParse(raw);
  const row = parsed.success ? parsed.data : null;
  if (
    row === null ||
    (row.kind !== "coverage" && (!row.sha || row.evidence == null)) ||
    (row.kind === "commit" && !row.prState)
  )
    throw new Error("The activity store returned an invalid Experiment merge facts row.");
  return row;
}

type Attribution = "matched" | "unattributed" | "times";

interface Fact {
  row: FactRow;
  segment: string;
  kind: "merge" | "commit";
  number: number | null;
  mergedAt: number | null;
  attribution: Attribution | null;
  prState: string | null;
  committedAt: number | null;
  evidence: string;
  files: NonNullable<FactRow["files"]>;
}

interface Answer {
  experimentId: string;
  since: number;
  until: number;
  consistent: boolean;
  runKey: string | null;
  version: string | null;
  runAt: number | null;
  coverage: { segment: string; row: FactRow }[];
  facts: Fact[];
}

const segmentOf = (row: FactRow) =>
  JSON.stringify([row.repositoryId, row.repo, row.registrationVersion]);

const byCommit = (rows: readonly FactRow[]) => {
  const commits = new Map<string, FactRow[]>();
  for (const row of rows) commits.set(row.sha ?? "", [...(commits.get(row.sha ?? "") ?? []), row]);
  return [...commits.values()] as [FactRow, ...FactRow[]][];
};

function evidenceOf(group: readonly [FactRow, ...FactRow[]]) {
  const sorted = (row: FactRow) =>
    JSON.stringify(
      (row.files ?? [])
        .map(({ reason: _reason, ...file }) => file)
        .sort((a, b) =>
          `${a.old_path}\u0000${a.new_path}`.localeCompare(`${b.old_path}\u0000${b.new_path}`)
        )
    );
  const [first] = group;
  return group.every((row) => row.evidence === first.evidence && sorted(row) === sorted(first))
    ? { evidence: mergeEvidence(first.evidence) ?? "unknown", files: first.files ?? [] }
    : { evidence: "disagree", files: [] };
}

function attribute(segment: string, rows: readonly FactRow[]): Fact[] {
  return byCommit(rows).map((group): Fact => {
    const [row] = group;
    const pulls = new Set(group.map((fact) => (fact.pr != null && fact.pr > 0 ? fact.pr : null)));
    const number = pulls.size === 1 ? ([...pulls][0] ?? null) : null;
    const times = new Set(group.flatMap((fact) => (fact.mergedAt == null ? [] : [fact.mergedAt])));
    const mergedAt = times.size === 1 ? ([...times][0] ?? null) : null;
    const merge = {
      row,
      segment,
      kind: "merge" as const,
      prState: null,
      committedAt: null,
      ...evidenceOf(group),
    };
    if (number === null || (mergedAt === null && times.size === 0))
      return { ...merge, number, mergedAt, attribution: "unattributed" };
    if (times.size > 1) return { ...merge, number, mergedAt: null, attribution: "times" };
    return { ...merge, number, mergedAt, attribution: "matched" };
  });
}

function commitsOf(segment: string, rows: readonly FactRow[]): Fact[] {
  return byCommit(rows).map((group) => {
    const [row] = group;
    const times = new Set(
      group.flatMap((fact) => (fact.committedAt == null ? [] : [fact.committedAt]))
    );
    return {
      row,
      segment,
      kind: "commit",
      number: null,
      mergedAt: null,
      attribution: null,
      prState: group.find((fact) => fact.prState !== "direct")?.prState ?? "direct",
      committedAt: times.size === 1 ? ([...times][0] ?? null) : null,
      ...evidenceOf(group),
    };
  });
}

function answerOf(
  project: string,
  experimentId: string,
  since: number,
  until: number,
  rows: readonly FactRow[]
): Answer {
  const [first] = rows;
  const coverage = new Map<string, FactRow>();
  let consistent = rows.every(
    (row) =>
      row.project === project &&
      row.experimentId === experimentId &&
      row.repositoryId !== null &&
      row.repositoryId > 0 &&
      row.runKey !== "" &&
      row.runKey === first?.runKey &&
      row.version !== "" &&
      row.version === first?.version &&
      row.runAt === first?.runAt
  );
  for (const row of rows) {
    if (row.kind !== "coverage") continue;
    if (coverage.has(segmentOf(row))) consistent = false;
    coverage.set(segmentOf(row), row);
  }
  const bySegment = new Map<string, FactRow[]>();
  for (const row of rows) {
    if (row.kind === "coverage") continue;
    bySegment.set(segmentOf(row), [...(bySegment.get(segmentOf(row)) ?? []), row]);
  }
  return {
    experimentId,
    since,
    until,
    consistent,
    runKey: consistent ? (first?.runKey ?? null) : null,
    version: consistent ? (first?.version ?? null) : null,
    runAt: consistent ? (first?.runAt ?? null) : null,
    coverage: consistent ? [...coverage].map(([segment, row]) => ({ segment, row })) : [],
    facts: consistent
      ? [...bySegment].flatMap(([segment, list]) => [
          ...attribute(
            segment,
            list.filter((row) => row.kind === "merge")
          ),
          ...commitsOf(
            segment,
            list.filter((row) => row.kind === "commit")
          ),
        ])
      : [],
  };
}

function writeAnswers(db: Database, answers: readonly Answer[]) {
  db.run("DELETE FROM experiment_merge_files");
  db.run("DELETE FROM experiment_merge_facts");
  db.run("DELETE FROM experiment_merge_coverage");
  db.run("DELETE FROM experiment_merge_reads");
  const read = db.query(
    `INSERT INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at)
     VALUES (?, ?, ?, ?, ?, ?, ?)`
  );
  const coverage = db.query(
    `INSERT INTO experiment_merge_coverage
       (experiment_id, requested_since, segment, repository_id, repo, registration_version,
        measure, covered_from, covered_until, extended_at, state, reason)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const fact = db.query(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, kind, repository_id, repo, number,
        merged_at, attribution, pr_state, committed_at, evidence)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const file = db.query(
    `INSERT INTO experiment_merge_files
       (experiment_id, requested_since, segment, sha, kind, old_path, new_path, status,
        sorry_before, sorry_after, complete, position, has_declarations, reason)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const declaration = db.query(
    `INSERT INTO experiment_merge_declarations
       (experiment_id, requested_since, segment, sha, kind, file_position, declaration_position,
        side, declaration_kind, name, count)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  for (const answer of answers) {
    const { experimentId, since } = answer;
    read.run(
      experimentId,
      since,
      answer.until,
      answer.consistent ? 1 : 0,
      answer.runKey,
      answer.version,
      answer.runAt
    );
    for (const { segment, row } of answer.coverage)
      coverage.run(
        experimentId,
        since,
        segment,
        row.repositoryId,
        row.repo,
        row.registrationVersion,
        row.measure ?? null,
        row.coveredFrom ?? null,
        row.coveredUntil ?? null,
        row.extendedAt ?? null,
        row.state ?? null,
        row.reason ?? null
      );
    for (const each of answer.facts) {
      const sha = each.row.sha ?? "";
      fact.run(
        experimentId,
        since,
        each.segment,
        sha,
        each.kind,
        each.row.repositoryId,
        each.row.repo,
        each.number,
        each.mergedAt,
        each.attribution,
        each.prState,
        each.committedAt,
        each.evidence
      );
      for (const [position, entry] of each.files.entries()) {
        file.run(
          experimentId,
          since,
          each.segment,
          sha,
          each.kind,
          entry.old_path === "" ? null : entry.old_path,
          entry.new_path === "" ? null : entry.new_path,
          entry.status,
          entry.before_count,
          entry.after_count,
          entry.complete,
          position,
          entry.declarations === undefined ? 0 : 1,
          entry.reason ?? null
        );
        for (const [index, { side, kind, name, count }] of (entry.declarations ?? []).entries())
          declaration.run(
            experimentId,
            since,
            each.segment,
            sha,
            each.kind,
            position,
            index,
            side,
            kind,
            name,
            count
          );
      }
    }
  }
}

/**
 * Asks the scoped merge facts read (`mergeFactsSql`) for `project` and each experiment of the read
 * model that has an ID the read takes, as `experimentIdOf` gives it, and replaces the model's copy
 * with the answers. The cut's period, from its first whole hour to its last, is read in
 * consecutive pieces of at most 168 whole hours, each piece for each experiment, with at most four
 * reads at once. A read the store refuses, such as one of an object it does not have, fails the
 * step, so the surface keeps its last kept write and records the failure and its time.
 */
export function mergeFactsRefresh(store: StoreReader, project: string): RefreshStep {
  return {
    surface: mergeFactsSurface,
    async prepare(cut, signal, { db }): Promise<WriteGeneration> {
      const ids = db
        .query<{ id: string }, []>(
          "SELECT DISTINCT experiment_id AS id FROM experiment_memberships ORDER BY id"
        )
        .all()
        .flatMap(({ id }) => experimentIdOf(db, id).experimentId ?? []);
      const since = Math.floor(cut.from / hourMs) * hourMs;
      const until = Math.floor(cut.to / hourMs) * hourMs;
      const reads: { experimentId: string; since: number; until: number }[] = [];
      for (const experimentId of ids)
        for (let start = since; start < until; start += pieceMs)
          reads.push({ experimentId, since: start, until: Math.min(start + pieceMs, until) });
      const answers: Answer[] = [];
      const stop = new AbortController();
      const readSignal = AbortSignal.any([signal, stop.signal]);
      const utc = (ms: number) => new Date(ms).toISOString().replace("T", " ").replace("Z", "");
      let next = 0;
      await Promise.all(
        Array.from({ length: Math.min(readsAtOnce, reads.length) }, async () => {
          while (next < reads.length && !readSignal.aborted) {
            const index = next++;
            const piece = reads[index] as (typeof reads)[number];
            const rows: FactRow[] = [];
            try {
              for await (const row of store(
                mergeFactsSql,
                {
                  project,
                  experiment_id: piece.experimentId,
                  since: utc(piece.since),
                  until: utc(piece.until),
                },
                decode,
                readSignal,
                executionSeconds
              ))
                rows.push(row);
            } catch (error) {
              stop.abort(error);
              throw error;
            }
            answers[index] = answerOf(project, piece.experimentId, piece.since, piece.until, rows);
          }
        })
      );
      return (writer) => {
        writeAnswers(writer, answers);
        return undefined;
      };
    },
  };
}
