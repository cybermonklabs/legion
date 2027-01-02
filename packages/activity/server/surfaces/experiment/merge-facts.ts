import type { Database } from "bun:sqlite";
import { z } from "zod";
import { nanosPerMs, utcNanos } from "../../../shared/experiment-window";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import { experimentIdsOf, generationMembers, mergeFactsSurface } from "./merges";
import { scopedHourPieces } from "./scoped-hours";

/**
 * The model's copy of the scoped merge facts read `v-experiment-merge-facts`, the view
 * `events.experiment_merge_facts_scoped`, one answer for each piece of the requested period and
 * each experiment ID the read takes (`experimentIdOf`), replaced whole at each refresh. Times are
 * Unix milliseconds; periods are half-open.
 *
 * `experiment_merge_reads` holds one row for each answer: the `project`, the `experiment_id`
 * and its requested bounds `requested_since` and `requested_until`. `consistent` is 0 when a
 * row names another project or experiment ID, or no positive repository ID, the rows name more
 * than one run key, publication or publication time, a run key or publication is empty, or a
 * segment has two coverage rows. The resolved `run_key`, publication `version` and its `run_at`
 * are null for an inconsistent or empty answer.
 * A read without a project predates `experiment.011` and cannot supply a window's facts.
 *
 * `experiment_merge_coverage` holds the coverage row of each segment of a consistent answer: the
 * `segment` key (a JSON array of `repository_id`, `repo`, `registration_version` and `measure`
 * in which a missing measure and the empty string share the unnamed key),
 * those four fields, the covered period `covered_from` to `covered_until`, `extended_at`,
 * `state` and `reason`. A consistent answer with no row at all names no source, and a merge of
 * a segment with no coverage row has no coverage recorded.
 *
 * `experiment_merge_facts` holds each merge of a consistent answer, keyed by its answer, segment
 * and exact `sha`: the segment's `repository_id` and `repo`, and the pull request `number` and
 * `merged_at` as `attribution` settles them. `attribution` is `matched` when the merge has one
 * positive pull request number and one exact merge time; `unattributed` when its rows give no
 * single positive number (none, two, or one and none) or no merge time; and `times` when they give
 * two merge times. The step writes no `shas`, which the column still admits: the read finds a pull
 * request that two merge commits name. `number` is null where the rows give no single positive
 * number, and `merged_at` is null where they give no single time. `candidate_numbers` holds all
 * distinct positive pull request numbers the rows name, even when `number` is null.
 *
 * Every row of `experiment_merge_coverage` and `experiment_merge_facts` names a positive
 * `repository_id`, and the `run_key` of its answer is not empty, though the columns admit null:
 * the step keeps the rows of a consistent answer only, and `answerOf` checks both. `readMerges`
 * checks repository IDs again so an older model's rows cannot reach the response without one.
 *
 * `experiment.003` keeps its fourth text, an earlier form of `experiment_merge_files`.
 * `experiment.005` drops each of the four tables that any text of `experiment.003` made and
 * creates them. `experiment.025` drops what only the merge-as-proof rule read: the file lists with
 * their placeholder and declaration counts (`experiment_merge_files`), the commits pushed outside
 * a pull request, and each merge's evidence, comparison and declaration verdict; it creates
 * `experiment_merge_facts` as above and empties the reads, so the merges read unknown until a
 * refresh writes all their rows again.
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
    id: "experiment.008",
    sql: "ALTER TABLE experiment_merge_files ADD COLUMN reason TEXT;",
  },
  {
    id: "experiment.010",
    sql: `
      ALTER TABLE experiment_merge_facts ADD COLUMN candidate_numbers TEXT
        CHECK (candidate_numbers IS NULL OR json_type(candidate_numbers) = 'array');
    `,
  },
  {
    id: "experiment.011",
    sql: "ALTER TABLE experiment_merge_reads ADD COLUMN project TEXT;",
  },
  {
    id: "experiment.015",
    sql: `
      ALTER TABLE experiment_merge_files ADD COLUMN has_proof_declaration INTEGER NOT NULL DEFAULT 0
        CHECK (has_proof_declaration IN (0, 1));
    `,
  },
  {
    id: "experiment.016",
    sql: `
      ALTER TABLE experiment_merge_facts ADD COLUMN declaration_kind TEXT;
      ALTER TABLE experiment_merge_facts ADD COLUMN declaration_gap TEXT;
      ALTER TABLE experiment_merge_facts ADD COLUMN conflicting_commit_times INTEGER
        CHECK (conflicting_commit_times IN (0, 1));
    `,
  },
  {
    id: "experiment.017",
    sql: "ALTER TABLE experiment_merge_facts ADD COLUMN comparison TEXT;",
  },
  {
    id: "experiment.018",
    sql: `
      CREATE TEMP TABLE merge_answers_with_unnamed_duplicates AS
        SELECT DISTINCT absent.experiment_id, absent.requested_since
        FROM experiment_merge_coverage AS absent
        JOIN experiment_merge_coverage AS empty USING (experiment_id, requested_since)
        WHERE json_type(absent.segment, '$[3]') = 'null'
          AND json_extract(empty.segment, '$[3]') = ''
          AND json_extract(absent.segment, '$[0]') = json_extract(empty.segment, '$[0]')
          AND json_extract(absent.segment, '$[1]') = json_extract(empty.segment, '$[1]')
          AND json_extract(absent.segment, '$[2]') IS json_extract(empty.segment, '$[2]');

      UPDATE experiment_merge_reads
        SET consistent = 0, run_key = NULL, version = NULL, run_at = NULL
        WHERE (experiment_id, requested_since) IN (SELECT * FROM merge_answers_with_unnamed_duplicates);
      DELETE FROM experiment_merge_coverage
        WHERE (experiment_id, requested_since) IN (SELECT * FROM merge_answers_with_unnamed_duplicates);
      DELETE FROM experiment_merge_facts
        WHERE (experiment_id, requested_since) IN (SELECT * FROM merge_answers_with_unnamed_duplicates);
      DELETE FROM experiment_merge_files
        WHERE (experiment_id, requested_since) IN (SELECT * FROM merge_answers_with_unnamed_duplicates);
      DROP TABLE temp.merge_answers_with_unnamed_duplicates;
    `,
  },
  {
    id: "experiment.025",
    sql: `
      DROP TABLE IF EXISTS experiment_merge_files;
      DROP TABLE IF EXISTS experiment_merge_facts;
      DELETE FROM experiment_merge_coverage;
      DELETE FROM experiment_merge_reads;
      CREATE TABLE experiment_merge_facts (
        experiment_id TEXT NOT NULL, requested_since INTEGER NOT NULL, segment TEXT NOT NULL,
        sha TEXT NOT NULL, repository_id INTEGER, repo TEXT NOT NULL, number INTEGER,
        merged_at INTEGER,
        attribution TEXT NOT NULL
          CHECK (attribution IN ('matched', 'unattributed', 'times', 'shas')),
        candidate_numbers TEXT
          CHECK (candidate_numbers IS NULL OR json_type(candidate_numbers) = 'array'),
        PRIMARY KEY (experiment_id, requested_since, segment, sha)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_merge_facts_merged ON experiment_merge_facts (merged_at);
    `,
  },
];

/**
 * The one statement of the step: the scoped merge facts read for one project and experiment ID
 * over [since, until), each bound a UTC time to the millisecond. The read resolves the run key and
 * the sources itself, takes the latest committed whole publication before it filters, and returns
 * one `coverage` row for each source segment it is authorized for, then that publication's
 * `merge` rows. The view's `commit` rows and file lists fed only the merge-as-proof rule, so the
 * statement reads neither.
 */
export const mergeFactsSql = `/* experiment:merge-facts */
  SELECT kind, project, experiment_id AS experimentId, run_key AS runKey, measure,
    registration_version AS registrationVersion, repository_id AS repositoryId, repo, version,
    run_at AS runAt, covered_from AS coveredFrom, covered_until AS coveredUntil,
    extended_at AS extendedAt, state, reason, sha, pr, merged_at AS mergedAt
  FROM events.experiment_merge_facts_scoped(project = {project:String},
    experiment_id = {experiment_id:String}, since = {since:DateTime64(3, 'UTC')},
    until = {until:DateTime64(3, 'UTC')})
  WHERE kind IN ('coverage', 'merge')`;

const executionSeconds = 30;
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
/**
 * A time of the store's answer, as epoch milliseconds or as its `DateTime64(3)` text. The text is
 * read by `utcNanos`, the routes' one parser, so a date or an hour that the calendar does not have
 * is a malformed answer rather than another day. The model keeps whole milliseconds, so a finer
 * time is malformed too rather than cut.
 */
const instant = z.union([
  whole,
  z
    .string()
    .regex(/^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(\.\d+)?Z?$/)
    .transform((text) => utcNanos(`${text.replace(" ", "T").replace(/Z$/, "")}Z`))
    .pipe(z.bigint().refine((ns) => ns % nanosPerMs === 0n))
    .transform((ns) => Number(ns / nanosPerMs)),
]);
const text = z.string().nullable().optional();

const factRow = z.object({
  kind: z.enum(["coverage", "merge"]),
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
  pr: whole.nullable().optional(),
  mergedAt: instant.nullable().optional(),
});
type FactRow = z.output<typeof factRow>;

function decode(raw: unknown): FactRow {
  const parsed = factRow.safeParse(raw);
  const row = parsed.success ? parsed.data : null;
  if (row === null || (row.kind !== "coverage" && !row.sha))
    throw new Error("The activity store returned an invalid Experiment merge facts row.");
  return row;
}

type Attribution = "matched" | "unattributed" | "times";

interface Fact {
  row: FactRow;
  segment: string;
  number: number | null;
  candidateNumbers: number[];
  mergedAt: number | null;
  attribution: Attribution;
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
  JSON.stringify([row.repositoryId, row.repo, row.registrationVersion, row.measure ?? ""]);

const byCommit = (rows: readonly FactRow[]) => {
  const commits = new Map<string, FactRow[]>();
  for (const row of rows) commits.set(row.sha ?? "", [...(commits.get(row.sha ?? "") ?? []), row]);
  return [...commits.values()] as [FactRow, ...FactRow[]][];
};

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
      candidateNumbers: [...pulls].filter((pull) => pull !== null),
    };
    if (number === null || (mergedAt === null && times.size === 0))
      return { ...merge, number, mergedAt, attribution: "unattributed" };
    if (times.size > 1) return { ...merge, number, mergedAt: null, attribution: "times" };
    return { ...merge, number, mergedAt, attribution: "matched" };
  });
}

export { answerOf as compactMergeAnswer, decode as decodeMergeFactRow };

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
    facts: consistent ? [...bySegment].flatMap(([segment, list]) => attribute(segment, list)) : [],
  };
}

function writeAnswers(db: Database, project: string, answers: readonly Answer[]) {
  db.run("DELETE FROM experiment_merge_facts");
  db.run("DELETE FROM experiment_merge_coverage");
  db.run("DELETE FROM experiment_merge_reads");
  db.run(
    "DELETE FROM surface_preparations WHERE surface = 'experiment-merges' OR (surface GLOB ? AND surface <> ?)",
    [`${mergeFactsSurface("")}*`, mergeFactsSurface(project)]
  );
  const read = db.query(
    `INSERT INTO experiment_merge_reads
       (experiment_id, requested_since, requested_until, consistent, run_key, version, run_at, project)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const coverage = db.query(
    `INSERT INTO experiment_merge_coverage
       (experiment_id, requested_since, segment, repository_id, repo, registration_version,
        measure, covered_from, covered_until, extended_at, state, reason)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const writeFacts = mergeFactsWriter(db);
  for (const answer of answers) {
    const { experimentId, since } = answer;
    read.run(
      experimentId,
      since,
      answer.until,
      answer.consistent ? 1 : 0,
      answer.runKey,
      answer.version,
      answer.runAt,
      project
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
    writeFacts(answer);
  }
}

export function mergeFactsWriter(db: Database) {
  const fact = db.query(
    `INSERT INTO experiment_merge_facts
       (experiment_id, requested_since, segment, sha, repository_id, repo, number, merged_at,
        attribution, candidate_numbers)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  return ({ experimentId, since, facts }: Answer) => {
    for (const each of facts)
      fact.run(
        experimentId,
        since,
        each.segment,
        each.row.sha ?? "",
        each.row.repositoryId,
        each.row.repo,
        each.number,
        each.mergedAt,
        each.attribution,
        JSON.stringify(each.candidateNumbers)
      );
  };
}

/**
 * Asks the scoped merge facts read (`mergeFactsSql`) for `project` and each experiment ID that
 * `experimentIdsOf` gives for it, and replaces the model's copy with the answers. Whole-hour
 * pieces of at most 168 hours cover the cut's exact window, with one request per piece and
 * experiment and at most four reads at once. A store refusal fails the step, so the surface keeps
 * its last good write and records the failure and its time.
 */
export function mergeFactsRefresh(store: StoreReader, project: string): RefreshStep {
  return {
    surface: mergeFactsSurface(project),
    async prepare(cut, signal, { db, generation }): Promise<WriteGeneration> {
      const ids = experimentIdsOf(db, project, generationMembers(generation));
      const pieces = [...scopedHourPieces(cut.from, cut.to)];
      const reads = ids.flatMap((experimentId) =>
        pieces.map((piece) => ({ experimentId, ...piece }))
      );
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
        writeAnswers(writer, project, answers);
        return undefined;
      };
    },
  };
}
