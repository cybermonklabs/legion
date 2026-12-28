import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { Migration, RefreshStep, WriteGeneration } from "../../model";
import type { StoreReader } from "../../sources/store";
import { experimentRepositories, mergeFactsSurface } from "./merges";
import { hourMs } from "./storage";

/**
 * The model's copy of the scoped merge facts read `v-experiment-merge-facts`, the view
 * `events.experiment_merge_facts_scoped`, one answer for each experiment repository, replaced
 * whole at each refresh. `experiment_merge_coverage` holds one row
 * for each repository the read was asked for: `repo` as `<owner>/<name>`, the period
 * `requested_since` to `requested_until` (Unix milliseconds, half-open) it was asked for,
 * `consistent` (0 when the answer's rows name more than one repository ID, name or publication, or
 * hold more than one coverage row), and the answer's coverage row: `repository_id`, `version` (the
 * publication), the walk's bounds `walk_from_exclusive` and `tip_inclusive` (commit IDs), the
 * covered period `covered_from` to `covered_until` and `extended_at` (Unix milliseconds of GitHub
 * merge times, null where the read gives none), `run_at`, `state` and `reason`; all null when the
 * answer holds no coverage row. `experiment_merge_facts` holds each merge (`kind` `merge`) and each
 * commit pushed outside a known pull request (`kind` `commit`) of a consistent answer: the exact
 * `sha`, the `repository_id` the read resolved, the pull request `number` and `merged_at` of a
 * merge as `attribution` settles them, a commit's `pr_state` and `committed_at`, and the evidence
 * of the file list (`complete`, `incomplete`, or `no_proof_path` for a complete diff that changes
 * no proof file). `attribution` is `matched` when the merge has one positive pull request number
 * and one exact merge time; `unattributed` when its rows give no single positive number (none,
 * two, or one and none) or no merge time; `times` when they give two merge times; and `shas`
 * when its pull request names two merge commits. `number` is null for `unattributed`, and
 * `merged_at` is null where the rows give no single time.
 * `experiment_merge_files` holds the read's entries of each merge's or commit's files: `old_path`
 * and `new_path` (null for a side that does not exist), `status`, the placeholder counts
 * `sorry_before` and `sorry_after` (null where the file does not exist on that side or the read
 * could not count it), and `complete` (0 where the read could not read or count the file with
 * certainty). The read lists only entries with a proof side.
 */
export const mergeFactsMigrations: readonly Migration[] = [
  {
    id: "experiment.003",
    sql: `
      CREATE TABLE experiment_merge_coverage (
        repo TEXT PRIMARY KEY, requested_since INTEGER NOT NULL, requested_until INTEGER NOT NULL,
        consistent INTEGER NOT NULL CHECK (consistent IN (0, 1)),
        repository_id INTEGER, version TEXT, walk_from_exclusive TEXT, tip_inclusive TEXT,
        covered_from INTEGER, covered_until INTEGER, extended_at INTEGER, run_at INTEGER,
        state TEXT, reason TEXT
      ) WITHOUT ROWID, STRICT;
      CREATE TABLE experiment_merge_facts (
        repo TEXT NOT NULL, sha TEXT NOT NULL,
        kind TEXT NOT NULL CHECK (kind IN ('merge', 'commit')),
        repository_id INTEGER, number INTEGER, merged_at INTEGER,
        attribution TEXT
          CHECK (attribution IN ('matched', 'unattributed', 'times', 'shas')),
        pr_state TEXT, committed_at INTEGER, evidence TEXT NOT NULL,
        CHECK ((kind = 'merge') = (attribution IS NOT NULL AND pr_state IS NULL)),
        PRIMARY KEY (repo, sha, kind)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_merge_facts_merged ON experiment_merge_facts (merged_at);
      CREATE TABLE experiment_merge_files (
        repo TEXT NOT NULL, sha TEXT NOT NULL, kind TEXT NOT NULL,
        old_path TEXT, new_path TEXT, status TEXT NOT NULL,
        sorry_before INTEGER, sorry_after INTEGER,
        complete INTEGER NOT NULL CHECK (complete IN (0, 1))
      ) STRICT;
      CREATE INDEX experiment_merge_files_commit ON experiment_merge_files (repo, sha, kind);
    `,
  },
];

/**
 * The one statement of the step: the scoped merge facts read for one project and repository over
 * [since, until) in Unix milliseconds. The read itself takes the latest committed whole
 * publication before it filters, and returns one `coverage` row, then that publication's `merge`
 * and `commit` rows.
 */
export const mergeFactsSql = `/* experiment:merge-facts */
  SELECT kind, repository_id AS repositoryId, repo, version, run_at AS runAt,
    walk_from_exclusive AS walkFromExclusive, tip_inclusive AS tipInclusive,
    covered_from AS coveredFrom, covered_until AS coveredUntil, extended_at AS extendedAt,
    state, reason, sha, first_parent AS firstParent, pr, pr_state AS prState,
    merged_at AS mergedAt, committed_at AS committedAt, evidence, files
  FROM events.experiment_merge_facts_scoped(project = {project:String}, repo = {repo:String},
    since = {since:Int64}, until = {until:Int64})`;

const executionSeconds = 30;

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
  repositoryId: whole.nullable(),
  repo: z.string().min(1),
  version: z.string(),
  runAt: instant,
  walkFromExclusive: text,
  tipInclusive: text,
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

type Attribution = "matched" | "unattributed" | "times" | "shas";

interface Fact {
  row: FactRow;
  kind: "merge" | "commit";
  number: number | null;
  mergedAt: number | null;
  attribution: Attribution | null;
  prState: string | null;
  committedAt: number | null;
}

/** The repository's answer as the model keeps it. */
interface Answer {
  repo: string;
  since: number;
  until: number;
  consistent: boolean;
  coverage: FactRow | null;
  facts: Fact[];
}

/**
 * One merge for each merge commit of one publication's rows, by the contract's attribution rules:
 * an attributed merge has one positive pull request number and one exact merge time; rows of the
 * commit that name two pull requests, or one and none, or give two non-null merge times leave it
 * unknown; a missing time is filled only from a row of the same pull request and commit; and a pull
 * request that two merge commits name leaves each of them unknown.
 */
function attribute(rows: readonly FactRow[]): Fact[] {
  const commits = new Map<string, FactRow[]>();
  for (const row of rows) commits.set(row.sha ?? "", [...(commits.get(row.sha ?? "") ?? []), row]);
  const merges = [...commits.values()].map((group): Fact => {
    const [row] = group as [FactRow, ...FactRow[]];
    const pulls = new Set(group.map((fact) => (fact.pr != null && fact.pr > 0 ? fact.pr : null)));
    const number = pulls.size === 1 ? ([...pulls][0] ?? null) : null;
    const times = new Set(group.flatMap((fact) => (fact.mergedAt == null ? [] : [fact.mergedAt])));
    const mergedAt = times.size === 1 ? ([...times][0] ?? null) : null;
    const merge = { row, kind: "merge" as const, prState: null, committedAt: null };
    if (number === null || (mergedAt === null && times.size === 0))
      return { ...merge, number, mergedAt, attribution: "unattributed" };
    if (times.size > 1) return { ...merge, number, mergedAt: null, attribution: "times" };
    return { ...merge, number, mergedAt, attribution: "matched" };
  });
  const commitsOfPull = new Map<number, number>();
  for (const merge of merges)
    if (merge.number !== null)
      commitsOfPull.set(merge.number, (commitsOfPull.get(merge.number) ?? 0) + 1);
  return merges.map((merge) =>
    merge.number !== null && (commitsOfPull.get(merge.number) ?? 0) > 1
      ? { ...merge, attribution: "shas" }
      : merge
  );
}

/**
 * One fact for each commit pushed outside a known pull request: direct only when every row of the
 * commit says so, with the commit time its rows agree on.
 */
function commitsOf(rows: readonly FactRow[]): Fact[] {
  const commits = new Map<string, FactRow[]>();
  for (const row of rows) commits.set(row.sha ?? "", [...(commits.get(row.sha ?? "") ?? []), row]);
  return [...commits.values()].map((group) => {
    const [row] = group as [FactRow, ...FactRow[]];
    const times = new Set(
      group.flatMap((fact) => (fact.committedAt == null ? [] : [fact.committedAt]))
    );
    return {
      row,
      kind: "commit",
      number: null,
      mergedAt: null,
      attribution: null,
      prState: group.find((fact) => fact.prState !== "direct")?.prState ?? "direct",
      committedAt: times.size === 1 ? ([...times][0] ?? null) : null,
    };
  });
}

/**
 * The model's answer for one repository from the read's rows: consistent when every row names the
 * requested repository, one repository ID, one nonempty publication and one publication time, and
 * the answer holds at most one coverage row. An inconsistent answer keeps no fact.
 */
function answerOf(repo: string, since: number, until: number, rows: readonly FactRow[]): Answer {
  const coverages = rows.filter((row) => row.kind === "coverage");
  const consistent =
    coverages.length <= 1 &&
    rows.every(
      (row) =>
        row.repo === repo &&
        row.version !== "" &&
        row.version === rows[0]?.version &&
        row.repositoryId === rows[0]?.repositoryId &&
        row.runAt === rows[0]?.runAt
    );
  const coverage = consistent ? (coverages[0] ?? null) : null;
  return {
    repo,
    since,
    until,
    consistent,
    coverage,
    facts:
      consistent && coverage !== null
        ? [
            ...attribute(rows.filter((row) => row.kind === "merge")),
            ...commitsOf(rows.filter((row) => row.kind === "commit")),
          ]
        : [],
  };
}

function writeAnswers(db: Database, answers: readonly Answer[]) {
  db.run("DELETE FROM experiment_merge_files");
  db.run("DELETE FROM experiment_merge_facts");
  db.run("DELETE FROM experiment_merge_coverage");
  const coverage = db.query(
    `INSERT INTO experiment_merge_coverage
       (repo, requested_since, requested_until, consistent, repository_id, version,
        walk_from_exclusive, tip_inclusive, covered_from, covered_until, extended_at, run_at,
        state, reason)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const fact = db.query(
    `INSERT INTO experiment_merge_facts
       (repo, sha, kind, repository_id, number, merged_at, attribution, pr_state, committed_at,
        evidence)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  const file = db.query(
    `INSERT INTO experiment_merge_files
       (repo, sha, kind, old_path, new_path, status, sorry_before, sorry_after, complete)
     VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
  );
  for (const answer of answers) {
    const row = answer.coverage;
    coverage.run(
      answer.repo,
      answer.since,
      answer.until,
      answer.consistent ? 1 : 0,
      row?.repositoryId ?? null,
      row?.version ?? null,
      row?.walkFromExclusive ?? null,
      row?.tipInclusive ?? null,
      row?.coveredFrom ?? null,
      row?.coveredUntil ?? null,
      row?.extendedAt ?? null,
      row?.runAt ?? null,
      row?.state ?? null,
      row?.reason ?? null
    );
    for (const {
      row: facts,
      kind,
      number,
      mergedAt,
      attribution,
      prState,
      committedAt,
    } of answer.facts) {
      const sha = facts.sha ?? "";
      fact.run(
        answer.repo,
        sha,
        kind,
        facts.repositoryId,
        number,
        mergedAt,
        attribution,
        prState,
        committedAt,
        facts.evidence ?? ""
      );
      for (const entry of facts.files ?? [])
        file.run(
          answer.repo,
          sha,
          kind,
          entry.old_path === "" ? null : entry.old_path,
          entry.new_path === "" ? null : entry.new_path,
          entry.status,
          entry.before_count,
          entry.after_count,
          entry.complete
        );
    }
  }
}

/**
 * Asks the scoped merge facts read (`mergeFactsSql`) for each repository of the experiments in the
 * read model, as `experimentRepositories` names it with `owner`, for `project` over the cut's
 * period from its first whole hour, and replaces the model's copy with the answers. A read the
 * store refuses, such as one of an object it does not have, fails the step, so the surface keeps
 * its last kept write and records the failure and its time.
 */
export function mergeFactsRefresh(store: StoreReader, owner: string, project: string): RefreshStep {
  return {
    surface: mergeFactsSurface,
    async prepare(cut, signal, { db }): Promise<WriteGeneration> {
      const experiments = db
        .query<{ id: string }, []>(
          "SELECT DISTINCT experiment_id AS id FROM experiment_memberships ORDER BY id"
        )
        .all()
        .map(({ id }) => id);
      const since = Math.floor(cut.from / hourMs) * hourMs;
      const until = cut.to;
      const answers: Answer[] = [];
      for (const repo of experimentRepositories(experiments, owner).repositories) {
        const rows: FactRow[] = [];
        for await (const row of store(
          mergeFactsSql,
          { project, repo, since, until },
          decode,
          signal,
          executionSeconds
        ))
          rows.push(row);
        answers.push(answerOf(repo, since, until, rows));
      }
      return (writer) => {
        writeAnswers(writer, answers);
        return undefined;
      };
    },
  };
}
