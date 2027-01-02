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
  mergedAt: integer.nullable(),
  receivedAt: integer,
});
const workflow = z.object({
  repo,
  id: nativeId,
  attempt: integer.refine((n) => n >= 0),
  ...fields,
  at: integer.nullable(),
  start: integer.nullable(),
  receivedAt: integer,
});
const run = workflow.extend({ pulls: z.array(positive), linkedAt: integer.nullable() });
const job = workflow.extend({ runId: nativeId });
const check = pull.extend({ id: nativeId, ...fields, receivedAt: integer });
const changed = z.discriminatedUnion("kind", [
  pull.extend({ kind: z.literal("pull") }),
  z.object({ kind: z.literal("attempt"), repo, id: nativeId, attempt: positive }),
]);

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
  changed: decoder("changed record", changed),
  newest: decoder("newest receipt", pull.extend({ newest: integer.nullable() })),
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
const previousStart = "fromUnixTimestamp64Milli({previousFrom:Int64}, 'UTC')";
const changedStart = `received_at >= least(${windowStart}, ${previousStart})
  AND received_at < greatest(${windowStart}, ${previousStart})`;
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
const checkId = "toUInt64OrZero(trim(BOTH '\"' FROM JSONExtractRaw(check, 'id')))";
const outcome = "coalesce(nullIf(toString(conclusion), ''), toString(status))";
const milli = (value: string) => `toUnixTimestamp64Milli(${value})`;

/** Pull request delivery actions that change the merge queue or auto-merge. */
export const queueActions = [
  "dequeued",
  "enqueued",
  "auto_merge_disabled",
  "auto_merge_enabled",
] as const;
const queueAction = `kind = 'pr' AND action IN (${queueActions.map((action) => `'${action}'`).join(", ")})`;

function names(table: string, range: string, repos = "(SELECT repo FROM pulls)") {
  return `repository IN (SELECT repository FROM ${table}
      WHERE ${range} AND lower(repository) IN ${repos} GROUP BY repository)`;
}

const checkDetail = {
  row: `, ${json("sha")} AS revision`,
  check: ", JSONExtractString(check, 'name'), lowerUTF8(JSONExtractString(check, 'conclusion'))",
};

const checkRows = (range = inWindow, columns = "", detail = { row: "", check: "" }) =>
  `SELECT repo, number, check.1 AS check_id${columns}
    FROM (
      SELECT lower(repository) AS repo, number, received_at, fact_key${detail.row},
        arrayMap(check -> tuple(${checkId}${detail.check}), JSONExtractArrayRaw(payload, 'check_runs'))
          AS checks
      FROM events.github_deliveries_public
      WHERE ${names("events.github_deliveries_public", range)}
        AND (lower(repository), number) IN ${selected} AND kind = 'checks' AND (${range})
    )
    ARRAY JOIN checks AS check
    WHERE check_id > 0`;

const selections = {
  partition: `pulls AS (${credited}
    AND cityHash64(lower(toString(repo)), number) % {parts:UInt64} = {part:UInt64}
  )`,
  listed: `pulls AS (
    SELECT pull.1 AS repo, pull.2 AS number
    FROM (SELECT arrayJoin(arrayZip({repos:Array(String)}, {numbers:Array(UInt64)})) AS pull)
  )`,
};

function newest(table: string, key: string, columns: string, where = "1") {
  return `SELECT ${key}, argMax(tuple(${columns}), tuple(action_rank, received_at)) AS kept
      FROM ${table}
      WHERE repository IN (SELECT repo FROM pulls) AND ${where}
      GROUP BY ${key}`;
}

/**
 * The newest receipt at the cutoff of each pull request of CTE `pulls`, from its GitHub
 * deliveries, its linked workflow attempts, and its jobs linked by attempt or by check ID.
 * Null for a pull request with no receipt.
 */
function newestReceipts(label: string, selection: string) {
  return `/* ${label} */
    WITH ${selection}, deliveries AS (
      SELECT lower(repository) AS repo, number, toNullable(max(received_at)) AS newest
      FROM events.github_deliveries_public
      WHERE ${names("events.github_deliveries_public", `received_at <= ${observed}`)}
        AND kind IN ('pr', 'review', 'checks') AND received_at <= ${observed}
        AND (lower(repository), number) IN ${selected}
      GROUP BY repo, number
    ), ${attemptScope(`received_at <= ${observed}`)}, attempts AS (
      ${linkedAttempts(
        newestAttempts({}, `received_at <= ${observed}`),
        "r.repo AS repo, r.run AS run_id, r.attempt AS run_attempt, r.received AS received"
      )}
    ), jobs AS (
      SELECT repository AS repo, run_id, run_attempt, toNullable(max(received_at)) AS newest
      FROM events.ci_jobs_public
      WHERE repository IN (SELECT repo FROM pulls) AND received_at <= ${observed}
        AND run_id > 0 AND job_id > 0
        AND (repository, run_id, run_attempt) IN (SELECT repo, run, attempt FROM scoped_attempts)
      GROUP BY repository, run_id, run_attempt
    ), check_links AS (
      SELECT DISTINCT repo, number, check_id FROM (${checkRows()})
    ), workflow AS (
      SELECT repo, number, toNullable(max(newest)) AS newest
      FROM (
        SELECT a.repo AS repo, number, greatest(a.received, ifNull(j.newest, a.received)) AS newest
        FROM attempts a LEFT JOIN jobs j ON j.repo = a.repo AND j.run_id = a.run_id
          AND j.run_attempt = a.run_attempt
        ARRAY JOIN a.pull_requests AS number
        UNION ALL
        SELECT c.repo AS repo, c.number AS number, j.received_at AS newest
        FROM (
          SELECT repository, job_id, received_at FROM events.ci_jobs_public
          WHERE repository IN (SELECT repo FROM pulls) AND run_id > 0 AND job_id > 0 AND ${inWindow}
        ) j INNER JOIN check_links c ON j.repository = c.repo AND j.job_id = c.check_id
      )
      GROUP BY repo, number
    )
    SELECT p.repo AS repo, p.number AS number,
      ${milli("greatest(ifNull(d.newest, w.newest), ifNull(w.newest, d.newest))")} AS newest
    FROM pulls p
    LEFT JOIN deliveries d ON d.repo = p.repo AND d.number = p.number
    LEFT JOIN workflow w ON w.repo = p.repo AND w.number = p.number`;
}

const headActions = "'opened', 'synchronize', 'reopened'";
const headDeliveries = `lower(repository) IN (SELECT repo FROM pulls)
        AND kind = 'pr' AND action IN (${headActions}) AND received_at <= ${observed} AND number > 0`;

function attemptScope(where: string) {
  return `selected_revisions AS (
      SELECT lower(repository) AS repo, ${json("head_sha")} AS revision
      FROM events.github_deliveries_public
      WHERE ${headDeliveries} AND (lower(repository), number) IN ${selected}
      GROUP BY repo, revision
    ), recorded_heads AS (
      SELECT repo, revision, groupArray((number, recorded, received)) AS recorded_by
      FROM (
        SELECT lower(repository) AS repo, ${json("head_sha")} AS revision, number,
          min(parseDateTime64BestEffortOrNull(${json("updated_at")}, 3, 'UTC')) AS recorded,
          min(received_at) AS received
        FROM events.github_deliveries_public
        WHERE ${headDeliveries}
          AND (repo, revision) IN (SELECT repo, revision FROM selected_revisions)
        GROUP BY repo, revision, number
      )
      GROUP BY repo, revision
    ), scoped_attempts AS (
      SELECT DISTINCT repository AS repo, run_id AS run, run_attempt AS attempt
      FROM events.ci_runs_public
      WHERE repository IN (SELECT repo FROM pulls) AND run_id > 0 AND run_attempt > 0 AND ${where}
        AND (arrayExists(number -> (repository, number) IN ${selected}, pull_requests)
          OR (repository, head_sha) IN (SELECT repo, revision FROM selected_revisions))
    )`;
}

function newestAttempts(extra: Record<string, string> = {}, where = "1") {
  const columns = {
    listed: "pull_requests",
    revision: "head_sha",
    event: "toString(event)",
    created: "created_at",
    received: "received_at",
    ...extra,
  };
  const kept = Object.keys(columns).map((name, index) => `kept.${index + 1} AS ${name}`);
  return `SELECT repo, run, attempt, ${kept.join(", ")}
      FROM (${newest(
        "events.ci_runs_public",
        "repository AS repo, run_id AS run, run_attempt AS attempt",
        Object.values(columns).join(", "),
        `run_id > 0 AND run_attempt > 0 AND ${where}
        AND (repository, run_id, run_attempt) IN (SELECT repo, run, attempt FROM scoped_attempts)`
      )})`;
}

function linkedAttempts(attempts: string, columns: string) {
  return `SELECT ${columns},
        arrayFilter(head -> head.2 <= r.created, h.recorded_by) AS heads,
        empty(r.listed) AND r.event = 'pull_request' AND length(heads) = 1 AS by_head,
        if(by_head, [heads[1].1], r.listed) AS pull_requests,
        if(by_head, heads[1].3, NULL) AS linked_at
      FROM (${attempts}) AS r
      LEFT JOIN recorded_heads AS h ON h.repo = r.repo AND h.revision = r.revision`;
}

function receipts(selection: string) {
  const keptRuns = `${attemptScope("1")}, kept_runs AS (
    SELECT * FROM (${linkedAttempts(
      `${newestAttempts({
        label: "coalesce(nullIf(name, ''), 'Workflow attempt')",
        outcome,
        native_at: "coalesce(run_started_at, if(run_attempt = 1, created_at, NULL))",
        start_at: "if(run_attempt = 1, created_at, run_started_at)",
      })}
      WHERE received >= ${windowStart}`,
      `r.repo AS repo, r.run AS run, r.attempt AS attempt, r.label AS label, r.revision AS revision,
        r.outcome AS outcome, r.native_at AS native_at, r.start_at AS start_at, r.received AS received`
    )})
    WHERE arrayExists(number -> (repo, number) IN ${selected}, pull_requests)
  )`;
  return {
    github: `/* pulls:github */
    WITH ${selection}
    SELECT repo, number, kind, id, action, label, outcome, revision, reason, at, mergedAt,
      receivedAt FROM (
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
          if(kind = 'pr', ${nativeTime(json("merged_at"))}, NULL) AS mergedAt,
          toUnixTimestamp64Milli(received_at) AS receivedAt
        FROM events.github_deliveries_public
        WHERE ${names("events.github_deliveries_public", `received_at <= ${observed}`)}
          AND (lower(repository), number) IN ${selected}
          AND kind IN ('pr', 'review') AND received_at <= ${observed}
      )
      WHERE kind = 'pr' OR match(id, '^[1-9][0-9]*$')
    )
    WHERE NOT earlier OR (kind = 'pr' AND latest = 1)
      OR (first = 1 AND outcome IN ('approved', 'changes_requested', 'dismissed'))
    ORDER BY repo, number, kind, receivedAt, id, action`,

    runs: `/* pulls:runs */
    WITH ${selection}, ${keptRuns}
    SELECT repo, toString(run) AS id, attempt,
      arrayFilter(number -> (repo, number) IN ${selected}, pull_requests) AS pulls,
      label, revision, outcome, ${milli("native_at")} AS at, ${milli("start_at")} AS start,
      ${milli("received")} AS receivedAt, ${milli("linked_at")} AS linkedAt
    FROM kept_runs`,

    checks: `/* pulls:checks */
    WITH ${selection}
    SELECT repo, number, toString(check_id) AS id, snapshot.1 AS label, snapshot.2 AS outcome,
      snapshot.3 AS revision, toUnixTimestamp64Milli(first_seen) AS receivedAt
    FROM (
      SELECT repo, number, check_id, min(received_at) AS first_seen,
        argMin(tuple(label, outcome, revision), tuple(received_at, fact_key)) AS snapshot
      FROM (${checkRows(
        inWindow,
        ", received_at, fact_key, check.2 AS label, check.3 AS outcome, revision",
        checkDetail
      )})
      GROUP BY repo, number, check_id
    )`,

    jobs: `/* pulls:jobs */
    WITH ${selection}, ${keptRuns}, check_ids AS (
      SELECT DISTINCT repo, check_id FROM (${checkRows()})
    )
    SELECT repo, toString(job) AS id, toString(run) AS runId, attempt, kept.1 AS label,
      kept.2 AS revision, kept.3 AS outcome, ${milli("kept.4")} AS at, ${milli("kept.5")} AS start,
      ${milli("kept.6")} AS receivedAt
    FROM (${newest(
      "events.ci_jobs_public",
      "repository AS repo, job_id AS job, run_id AS run, run_attempt AS attempt",
      `coalesce(nullIf(name, ''), 'Workflow job'), head_sha, ${outcome},
        coalesce(started_at, completed_at, created_at), coalesce(created_at, started_at), received_at`,
      `run_id > 0 AND job_id > 0
        AND ((repository, run_id, run_attempt) IN (SELECT repo, run, attempt FROM kept_runs)
          OR (repository, job_id) IN (SELECT * FROM check_ids))`
    )})
    WHERE kept.6 >= ${windowStart}`,
  };
}

function changedWorkflow(table: string, columns: string, ids: string) {
  const rows = `SELECT DISTINCT repository AS repo, ${columns} FROM ${table}
    WHERE repository IN (SELECT repo FROM pulls) AND ${ids}`;
  return `${rows} AND received_at <= ${observed} AND ${fresh}
    UNION DISTINCT ${rows} AND received_at <= ${observed} AND (${changedStart})
    UNION DISTINCT ${rows} AND received_at > ${observed} AND written_at > ${since}`;
}

export const queries = {
  credits: `/* pulls:credits */
    SELECT DISTINCT lower(toString(repo)) AS repo, number, issue_key AS issueKey, toString(project) AS project,
      multiIf(merged_at IS NOT NULL, 'merged', closed_at IS NOT NULL, 'closed', NULL) AS terminal,
      toUnixTimestamp64Milli(coalesce(merged_at, closed_at)) AS terminalAt
    FROM events.issue_pull_requests_public WHERE number > 0 AND repo != '' AND issue_key != ''`,

  /**
   * `newestReceipts` of the pull requests listed in `{repos}` and `{numbers}`: the refresh reads
   * every credited pull request in parts, and on a kept generation only those whose receipts
   * changed since the kept newest receipts' cutoff.
   */
  newestListed: newestReceipts("pulls:newest-listed", selections.listed),

  /**
   * Credited pull requests with a receipt written or received after `since`, those that a changed
   * workflow attempt or job names now through a run link or a check ID, those whose recorded head
   * is the commit of a changed `pull_request` attempt or of a changed head delivery (so every pull
   * request a head link of `runs` can add or drop), and each changed attempt: the refresh finds
   * the pull requests a changed attempt named before in what it published.
   */
  changed: `/* pulls:changed */
    WITH pulls AS (${credited}), fresh_runs AS (
      ${changedWorkflow("events.ci_runs_public", "run_id, run_attempt", "run_id > 0 AND run_attempt > 0")}
    ), fresh_jobs AS (
      ${changedWorkflow("events.ci_jobs_public", "run_id, run_attempt, job_id", "run_id > 0 AND job_id > 0")}
    ), attempts AS (
      SELECT repo, run_id, run_attempt FROM fresh_runs
      UNION DISTINCT SELECT repo, run_id, run_attempt FROM fresh_jobs
    ), run_pulls AS (
      SELECT DISTINCT repository AS repo, number FROM events.ci_runs_public
      ARRAY JOIN pull_requests AS number
      WHERE repository IN (SELECT repo FROM attempts)
        AND run_id > 0 AND run_attempt > 0
        AND (repository, run_id, run_attempt) IN (SELECT * FROM attempts)
    ), head_pulls AS (
      SELECT DISTINCT repo, number FROM (
        SELECT lower(repository) AS repo, ${json("head_sha")} AS revision,
          groupUniqArray(number) AS numbers, max(${fresh}) AS touched
        FROM events.github_deliveries_public
        WHERE lower(repository) IN (SELECT repo FROM pulls)
          AND kind = 'pr' AND action IN (${headActions}) AND received_at <= ${observed} AND number > 0
        GROUP BY repo, revision
        HAVING touched OR (repo, revision) IN (
          SELECT repository, head_sha FROM events.ci_runs_public
          WHERE repository IN (SELECT repo FROM attempts)
            AND event = 'pull_request' AND (repository, run_id, run_attempt) IN (SELECT * FROM attempts)
        )
      ) ARRAY JOIN numbers AS number
    ), check_pulls AS (
      SELECT DISTINCT repo, number
      FROM (${checkRows(
        `(${inWindow}) OR (received_at <= ${observed} AND (${changedStart}))`,
        ", received_at"
      )})
      WHERE (${changedStart}) OR (repo, check_id) IN (SELECT repo, job_id FROM fresh_jobs)
    ), github_pulls AS (
      SELECT lower(repository) AS repo, number FROM events.github_deliveries_public
      WHERE ${names("events.github_deliveries_public", `received_at <= ${observed} AND (${fresh} OR (${changedStart}))`)}
        AND kind IN ('pr', 'review', 'checks') AND received_at <= ${observed}
        AND (${fresh} OR (kind != 'checks' AND (${changedStart})))
      GROUP BY repo, number
    )
    SELECT * FROM (
      SELECT DISTINCT 'pull' AS kind, repo, number, '' AS id, toUInt32(0) AS attempt FROM (
        SELECT * FROM github_pulls UNION ALL SELECT * FROM run_pulls UNION ALL SELECT * FROM check_pulls
        UNION ALL SELECT * FROM head_pulls
      ) WHERE (repo, number) IN ${selected}
      UNION ALL
      SELECT 'attempt', repo, toUInt64(0), toString(run_id), run_attempt FROM attempts
    ) ORDER BY kind, repo, number, id, attempt`,

  /**
   * The receipts of the credited pull requests in one hash partition of `{parts}`:
   * - `github`: the pull request snapshots and reviews received in the window, plus, received
   *   before it, the latest snapshot, the latest queue action and the first record of each review
   *   disposition.
   * - `runs`: each workflow attempt in the window, from its newest row however late it came, with
   *   the selected pull requests it counts for. Those are the pull requests its row lists. When the
   *   row lists none and the attempt's event is `pull_request`, it counts for the one pull request
   *   whose opened, synchronize or reopened delivery recorded the attempt's commit as its head at
   *   or before the run's creation, from that record's receipt (`linkedAt`), and for none when two
   *   or more did.
   * - `checks`: each check run on a selected pull request at its first observation in the window.
   * - `jobs`: each job of those attempts, or whose ID a selected pull request lists as a check, from
   *   its newest row however late it came.
   */
  partition: receipts(selections.partition),
  /** The receipts of `partition` for the pull requests listed in `{repos}` and `{numbers}`. */
  listed: receipts(selections.listed),
} as const;
