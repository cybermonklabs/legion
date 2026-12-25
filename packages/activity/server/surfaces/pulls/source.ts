import { z } from "zod";
import { issueKeySchema, projectKeySchema } from "../../../shared/contract";
import { pullRepoSchema } from "./contract";

const integer = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const positive = integer.refine((n) => n > 0);
const nativeId = z.string().regex(/^[1-9]\d*$/);
const repo = pullRepoSchema.transform((name) => name.toLowerCase());
const fields = { label: z.string(), outcome: z.string(), revision: z.string() };
const pull = z.object({ repo, number: positive });
const credit = pull.extend({
  issueKey: issueKeySchema,
  project: projectKeySchema,
  terminal: z.enum(["merged", "closed"]).nullable(),
  terminalAt: integer.nullable(),
});
const github = pull.extend({
  kind: z.enum(["pr", "review"]),
  id: z.string().min(1),
  action: z.string(),
  ...fields,
  reason: z.string(),
  at: integer.nullable(),
  receivedAt: integer,
});
const workflow = z.object({
  repo,
  id: nativeId,
  attempt: integer.refine((n) => n >= 0),
  version: z.string().min(1),
  ...fields,
  at: integer.nullable(),
  receivedAt: integer,
});
const run = workflow.extend({ pulls: z.array(positive) });
const job = workflow.extend({ runId: nativeId });
const check = pull.extend({ id: nativeId, ...fields, receivedAt: integer });

function decoder<S extends z.ZodType>(name: string, schema: S) {
  return (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error(`The activity store returned an invalid Pulls ${name} row.`);
    return parsed.data;
  };
}

export const decode = {
  credits: decoder("credit", credit),
  changed: decoder("changed pull request", pull),
  github: decoder("GitHub", github),
  runs: decoder("workflow attempt", run),
  checks: decoder("check", check),
  jobs: decoder("workflow job", job),
};

export type Credit = z.infer<typeof credit>;
export type GithubReceipt = z.infer<typeof github>;
export type CheckObservation = z.infer<typeof check>;
export type WorkflowRun = z.infer<typeof run>;
export type WorkflowJob = z.infer<typeof job>;

const observed = "fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')";
const windowStart = "fromUnixTimestamp64Milli({from:Int64}, 'UTC')";
const since = "fromUnixTimestamp64Milli({since:Int64}, 'UTC')";
const inWindow = `received_at >= ${windowStart} AND received_at <= ${observed}`;
const fresh = `(written_at > ${since} OR received_at > ${since})`;
const credited = `SELECT DISTINCT lower(toString(repo)) AS repo, number FROM events.issue_pull_requests_public
    WHERE number > 0 AND repo != '' AND issue_key != ''`;
const selected = "(SELECT repo, number FROM pulls)";
const json = (field: string) => `JSONExtractString(payload, '${field}')`;
const nativeTime = (field: string) =>
  `toUnixTimestamp64Milli(parseDateTime64BestEffortOrNull(${field}, 3, 'UTC'))`;
const githubState = `multiIf(${json("merged")} = 'true', 'merged',
  lowerUTF8(${json("state")}) = 'closed', 'closed',
  lowerUTF8(${json("state")}) != 'open', 'unknown',
  ${json("draft")} = 'true', 'draft', 'open')`;
const reviewId = "trim(BOTH '\"' FROM JSONExtractRaw(payload, 'review_id'))";
const version = "concat(toString(action_rank), ':', delivery_id)";
const checkId = "toUInt64OrZero(trim(BOTH '\"' FROM JSONExtractRaw(check, 'id')))";

/** Pull request delivery actions that change the merge queue or auto-merge. */
export const queueActions = [
  "dequeued",
  "enqueued",
  "auto_merge_disabled",
  "auto_merge_enabled",
] as const;
const queueAction = `kind = 'pr' AND action IN (${queueActions.map((action) => `'${action}'`).join(", ")})`;

/**
 * The primary key of each receipt table starts with the raw repository name, so each query
 * first selects the raw names whose lowercase form it needs: the key still applies, and a
 * repository stored in mixed case still matches.
 */
function names(table: string, range: string, repos = "(SELECT repo FROM pulls)") {
  return `repository IN (SELECT DISTINCT repository FROM ${table}
      WHERE ${range} AND lower(repository) IN ${repos})`;
}

const checkRuns = `SELECT lower(repository) AS repo, number, received_at, fact_key, payload
      FROM events.github_deliveries_public
      WHERE ${names("events.github_deliveries_public", inWindow)}
        AND (lower(repository), number) IN ${selected} AND kind = 'checks' AND ${inWindow}`;

/** The selected pull requests as `pulls(repo, number)`, with the repository lowercased. */
const selections = {
  partition: `pulls AS (${credited}
    AND cityHash64(lower(toString(repo)), number) % {parts:UInt64} = {part:UInt64}
  )`,
  listed: `pulls AS (
    SELECT pull.1 AS repo, pull.2 AS number
    FROM (SELECT arrayJoin(arrayZip({repos:Array(String)}, {numbers:Array(UInt64)})) AS pull)
  )`,
};

function receipts(selection: string) {
  const runRange = `${inWindow} AND run_id > 0 AND run_attempt > 0`;
  const linkedRuns = `linked_runs AS (
    SELECT DISTINCT lower(repository) AS repo, run_id, run_attempt FROM events.ci_runs_public
    WHERE ${names("events.ci_runs_public", runRange)} AND ${runRange}
      AND arrayExists(number -> (lower(repository), number) IN ${selected}, pull_requests)
  )`;
  return {
    /**
     * Pull request snapshots and reviews received in the window, plus, received before it, the
     * latest snapshot, the latest queue action and the first record of each review disposition.
     */
    github: `/* pulls:github */
    WITH ${selection}
    SELECT repo, number, kind, id, action, label, outcome, revision, reason, at, receivedAt FROM (
      SELECT *,
        row_number() OVER (PARTITION BY repo, number, kind, queue, earlier
          ORDER BY at DESC NULLS LAST, receivedAt DESC, fact_key DESC) AS latest,
        row_number() OVER (PARTITION BY repo, number, kind, id, outcome, earlier
          ORDER BY receivedAt, fact_key) AS first
      FROM (
        SELECT lower(repository) AS repo, number, toString(kind) AS kind, toString(action) AS action,
          fact_key, received_at < ${windowStart} AS earlier, ${queueAction} AS queue,
          if(kind = 'pr', fact_key, ${reviewId}) AS id,
          if(kind = 'pr', ${json("title")}, ${json("author")}) AS label,
          if(kind = 'pr', ${githubState}, lowerUTF8(${json("state")})) AS outcome,
          if(kind = 'pr', ${json("head_sha")}, ${json("commit_id")}) AS revision,
          if(queue, ${json("reason")}, '') AS reason,
          ${nativeTime(`if(kind = 'pr', ${json("updated_at")}, ${json("submitted_at")})`)} AS at,
          toUnixTimestamp64Milli(received_at) AS receivedAt
        FROM events.github_deliveries_public
        WHERE ${names("events.github_deliveries_public", `received_at <= ${observed}`)}
          AND (lower(repository), number) IN ${selected}
          AND kind IN ('pr', 'review') AND received_at <= ${observed}
      )
      WHERE kind = 'pr' OR match(id, '^[1-9][0-9]*$')
    )
    WHERE NOT earlier OR (kind = 'pr' AND latest = 1)
      OR (first = 1 AND outcome IN ('approved', 'changes_requested', 'dismissed'))`,

    runs: `/* pulls:runs */
    WITH ${selection}, ${linkedRuns}
    SELECT lower(repository) AS repo, toString(run_id) AS id, run_attempt AS attempt,
      arrayFilter(number -> (lower(repository), number) IN ${selected}, pull_requests) AS pulls,
      coalesce(nullIf(name, ''), 'Workflow attempt') AS label,
      head_sha AS revision, coalesce(nullIf(toString(conclusion), ''), toString(status)) AS outcome,
      toUnixTimestamp64Milli(coalesce(run_started_at, if(run_attempt = 1, created_at, NULL))) AS at,
      toUnixTimestamp64Milli(received_at) AS receivedAt, ${version} AS version
    FROM events.ci_runs_public
    WHERE ${names("events.ci_runs_public", runRange)} AND ${runRange}
      AND (lower(repository), run_id, run_attempt) IN (SELECT * FROM linked_runs)`,

    /** Each check run on a selected pull request at its first observation in the window. */
    checks: `/* pulls:checks */
    WITH ${selection}
    SELECT repo, number, toString(check_id) AS id, snapshot.1 AS label, snapshot.2 AS outcome,
      snapshot.3 AS revision, toUnixTimestamp64Milli(first_seen) AS receivedAt
    FROM (
      SELECT repo, number, ${checkId} AS check_id, min(received_at) AS first_seen,
        argMin(tuple(JSONExtractString(check, 'name'), lowerUTF8(JSONExtractString(check, 'conclusion')),
          ${json("sha")}), tuple(received_at, fact_key)) AS snapshot
      FROM (${checkRuns}) ARRAY JOIN JSONExtractArrayRaw(payload, 'check_runs') AS check
      WHERE check_id > 0 GROUP BY repo, number, check_id
    )`,

    /** Jobs of a linked workflow attempt, or whose ID a selected pull request lists as a check. */
    jobs: `/* pulls:jobs */
    WITH ${selection}, ${linkedRuns}, check_ids AS (
      SELECT DISTINCT repo, ${checkId} AS check_id
      FROM (${checkRuns}) ARRAY JOIN JSONExtractArrayRaw(payload, 'check_runs') AS check
    )
    SELECT lower(repository) AS repo, toString(job_id) AS id, toString(run_id) AS runId,
      run_attempt AS attempt, coalesce(nullIf(name, ''), 'Workflow job') AS label,
      head_sha AS revision, coalesce(nullIf(toString(conclusion), ''), toString(status)) AS outcome,
      toUnixTimestamp64Milli(coalesce(started_at, completed_at, created_at)) AS at,
      toUnixTimestamp64Milli(received_at) AS receivedAt, ${version} AS version
    FROM events.ci_jobs_public
    WHERE ${names("events.ci_jobs_public", inWindow)} AND ${inWindow} AND run_id > 0 AND job_id > 0
      AND ((lower(repository), run_id, run_attempt) IN (SELECT * FROM linked_runs)
        OR (lower(repository), job_id) IN (SELECT * FROM check_ids))`,
  };
}

const freshRuns = `fresh_runs AS (
    SELECT DISTINCT lower(repository) AS repo, run_id, run_attempt FROM events.ci_runs_public
    WHERE ${names("events.ci_runs_public", inWindow)} AND ${inWindow} AND ${fresh}
      AND run_id > 0 AND run_attempt > 0
  )`;
const freshJobs = `fresh_jobs AS (
    SELECT DISTINCT lower(repository) AS repo, run_id, run_attempt, job_id FROM events.ci_jobs_public
    WHERE ${names("events.ci_jobs_public", inWindow)} AND ${inWindow} AND ${fresh}
      AND run_id > 0 AND job_id > 0
  )`;

export const queries = {
  credits: `/* pulls:credits */
    SELECT DISTINCT lower(toString(repo)) AS repo, number, issue_key AS issueKey, toString(project) AS project,
      multiIf(merged_at IS NOT NULL, 'merged', closed_at IS NOT NULL, 'closed', NULL) AS terminal,
      toUnixTimestamp64Milli(coalesce(merged_at, closed_at)) AS terminalAt
    FROM events.issue_pull_requests_public WHERE number > 0 AND repo != '' AND issue_key != ''`,

  /**
   * Credited pull requests with a receipt written or received after `since`, and those linked
   * to a changed workflow attempt or job through a run link or a check ID.
   */
  changed: `/* pulls:changed */
    WITH pulls AS (${credited}), ${freshRuns}, ${freshJobs}, attempts AS (
      SELECT repo, run_id, run_attempt FROM fresh_runs
      UNION DISTINCT SELECT repo, run_id, run_attempt FROM fresh_jobs
    ), run_pulls AS (
      SELECT DISTINCT lower(repository) AS repo, number FROM events.ci_runs_public
      ARRAY JOIN pull_requests AS number
      WHERE ${names("events.ci_runs_public", inWindow, "(SELECT repo FROM attempts)")}
        AND ${inWindow} AND run_id > 0 AND run_attempt > 0
        AND (lower(repository), run_id, run_attempt) IN (SELECT * FROM attempts)
    ), check_pulls AS (
      SELECT DISTINCT repo, number FROM (${checkRuns})
      ARRAY JOIN JSONExtractArrayRaw(payload, 'check_runs') AS check
      WHERE (repo, ${checkId}) IN (SELECT repo, job_id FROM fresh_jobs)
    ), github_pulls AS (
      SELECT DISTINCT lower(repository) AS repo, number FROM events.github_deliveries_public
      WHERE ${names("events.github_deliveries_public", `received_at <= ${observed}`)}
        AND kind IN ('pr', 'review', 'checks') AND received_at <= ${observed} AND ${fresh}
    )
    SELECT DISTINCT repo, number FROM (
      SELECT * FROM github_pulls UNION ALL SELECT * FROM run_pulls UNION ALL SELECT * FROM check_pulls
    ) WHERE (repo, number) IN ${selected}`,

  partition: receipts(selections.partition),
  listed: receipts(selections.listed),
} as const;
