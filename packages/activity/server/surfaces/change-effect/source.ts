import { z } from "zod";
import type { Params, StoreReader } from "../../sources/store";
import type { EffectInput, EffectMerge } from "./contract";
import type { EffectEvidence } from "./method";

export type { EffectEvidence } from "./method";

const changesSql = `/* change-effect: changes */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC') AS merged_at,
    action = 'closed' AND JSONExtractString(payload, 'merged') = 'true'
        AND isNotNull(merged_at) AND merged_at <= received_at AS did_merge
SELECT number,
    toUnixTimestamp64Milli(maxOrNullIf(merged_at, did_merge)) AS merge_ms,
    argMaxIf(JSONExtractString(payload, 'merge_commit_sha'), (merged_at, written_at, fact_key), did_merge) AS revision,
    argMaxIf(JSONExtractString(payload, 'base_ref'), (merged_at, written_at, fact_key), did_merge) AS base,
    argMaxIf(action, (received_at, written_at, fact_key), action IN ('opened', 'reopened', 'closed')) AS latest_transition,
    toUnixTimestamp64Milli(max(written_at)) AS through_ms
FROM events.github_deliveries_public
WHERE repository = {repository:String} AND kind = 'pr' AND number IN {numbers:Array(UInt64)}
    AND received_at <= cutoff AND written_at <= cutoff
GROUP BY number
HAVING uniqExactIf(repository_id, repository_id > 0) <= 1
    AND uniqExactIf(tuple(merged_at, JSONExtractString(payload, 'merge_commit_sha'),
        JSONExtractString(payload, 'base_ref')), did_merge) <= 1`;

const mergedCountsSql = `/* change-effect: merged-counts */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({baselineFrom:Int64}, 'UTC') AS baseline_from,
    fromUnixTimestamp64Milli({baselineTo:Int64}, 'UTC') AS baseline_to,
    fromUnixTimestamp64Milli({comparisonFrom:Int64}, 'UTC') AS comparison_from,
    fromUnixTimestamp64Milli({comparisonTo:Int64}, 'UTC') AS comparison_to,
    parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC') AS merged_at,
    multiIf(merged_at >= baseline_from AND merged_at < baseline_to, 'baseline',
        merged_at >= comparison_from AND merged_at < comparison_to, 'comparison', '') AS cohort
SELECT cohort, uniqExact(number) AS total, toUnixTimestamp64Milli(max(written_at)) AS through_ms
FROM events.github_deliveries_public
WHERE repository = {repository:String} AND kind = 'pr' AND action = 'closed' AND number > 0
    AND JSONExtractString(payload, 'base_ref') = {branch:String}
    AND JSONExtractString(payload, 'merged') = 'true'
    AND received_at >= baseline_from AND received_at <= cutoff AND written_at <= cutoff
    AND merged_at <= received_at AND cohort != ''
GROUP BY cohort
HAVING uniqExactIf(repository_id, repository_id > 0) <= 1`;

const pushDestinationSql = `/* change-effect: push-destination */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({changeMs:Int64}, 'UTC') AS changed
SELECT toString(run_id) AS id, head_sha AS revision,
    toUnixTimestamp64Milli(run_started_at) AS at_ms, toUnixTimestamp64Milli(written_at) AS through_ms
FROM events.ci_runs_public
WHERE repository = {repository:String} AND path = {workflow:String} AND workflow_id > 0
    AND event = 'push' AND head_branch = {branch:String} AND head_sha = {revision:String}
    AND run_id > 0 AND run_attempt > 0 AND action IN ('in_progress', 'completed')
    AND created_at >= changed AND run_started_at >= created_at AND run_started_at <= received_at
    AND received_at >= changed AND received_at <= cutoff AND written_at <= cutoff
ORDER BY run_started_at, written_at, run_id, run_attempt, delivery_id
LIMIT 1`;

const deploymentDestinationSql = `/* change-effect: deployment-destination */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({changeMs:Int64}, 'UTC') AS changed,
    JSONExtractUInt(payload, 'deployment', 'id') AS deployment_id,
    JSONExtractUInt(payload, 'deployment_status', 'id') AS status_id,
    JSONExtractString(payload, 'deployment', 'sha') AS sha,
    parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'deployment_status', 'created_at'), 3, 'UTC') AS succeeded
SELECT concat(toString(deployment_id), '/statuses/', toString(status_id)) AS id, sha AS revision,
    toUnixTimestamp64Milli(succeeded) AS at_ms, toUnixTimestamp64Milli(written_at) AS through_ms
FROM events.github_deliveries_public
WHERE named_repository = {repository:String}
    AND (kind = 'deployment_status' OR endsWith(subject, '.deployment_status'))
    AND deployment_id > 0 AND status_id > 0 AND sha = {revision:String}
    AND JSONExtractString(payload, 'deployment', 'environment') = {destination:String}
    AND JSONExtractString(payload, 'deployment_status', 'environment') = {destination:String}
    AND JSONExtractString(payload, 'deployment_status', 'state') = 'success'
    AND succeeded >= changed AND succeeded <= received_at
    AND received_at >= changed AND received_at <= cutoff AND written_at <= cutoff
ORDER BY succeeded, written_at, deployment_id, status_id
LIMIT 1`;

const programDestinationSql = `/* change-effect: program-destination */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({changeMs:Int64}, 'UTC') AS changed
SELECT toString(deploy_id) AS id, commit_sha AS revision, url,
    toUnixTimestamp64Milli(deployed_at) AS at_ms, toUnixTimestamp64Milli(written_at) AS through_ms
FROM events.project_deploys_public
WHERE repo = {repository:String} AND program = {program:String}
    AND deploy_id > 0 AND commit_sha = {revision:String}
    AND source IN ('route', 'delivery_run')
    AND deployed_at >= changed AND deployed_at <= recorded_at
    AND recorded_at <= cutoff AND written_at <= cutoff
ORDER BY deployed_at, written_at, deploy_id
LIMIT 1`;

const mergeWorkflowsSql = `/* change-effect: merge-workflows */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({changeMs:Int64}, 'UTC') AS changed
SELECT path, toString(argMin(run_id, (run_started_at, run_id))) AS id,
    toUnixTimestamp64Milli(min(run_started_at)) AS at_ms
FROM events.ci_runs_public
WHERE repository = {repository:String} AND workflow_id > 0
    AND event = 'push' AND head_branch = {branch:String} AND head_sha = {revision:String}
    AND run_id > 0 AND run_attempt > 0 AND action IN ('in_progress', 'completed')
    AND created_at >= changed AND run_started_at >= created_at AND run_started_at <= received_at
    AND received_at >= changed AND received_at < changed + INTERVAL 1 DAY
    AND received_at <= cutoff AND written_at <= cutoff
GROUP BY path
ORDER BY at_ms, path
LIMIT 20`;

// The compact run table can replace an earlier action with one after the cutoff. The GitHub
// notifications retain observed actions for the runs they carry, so include those attempts too.
const workflowDurationSql = `/* change-effect: workflow-duration */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({baselineFrom:Int64}, 'UTC') AS baseline_from,
    fromUnixTimestamp64Milli({baselineTo:Int64}, 'UTC') AS baseline_to,
    fromUnixTimestamp64Milli({comparisonFrom:Int64}, 'UTC') AS comparison_from,
    fromUnixTimestamp64Milli({comparisonTo:Int64}, 'UTC') AS comparison_to,
    runs AS (
        SELECT run_id, run_attempt, workflow_id, action, action_rank, status, conclusion, run_started_at AS started,
            updated_at AS updated, if(run_attempt = 1, created_at, updated_at) AS request_clock,
            received_at, written_at, delivery_id, 1 AS native
        FROM events.ci_runs_public
        WHERE repository = {repository:String} AND path = {workflow:String}
            AND event = {workflowEvent:String}
            AND ({workflowBranch:String} = '' OR head_branch = {workflowBranch:String})
            AND received_at >= baseline_from AND received_at <= cutoff AND written_at <= cutoff
        UNION ALL
        SELECT toUInt64OrZero(JSONExtractString(payload, 'run_id')) AS run_id,
            toUInt32OrZero(JSONExtractString(payload, 'run_attempt')) AS run_attempt,
            toUInt64(0) AS workflow_id, action,
            toUInt8(multiIf(action = 'completed', 3, action = 'in_progress', 2, action = 'requested', 1, 0)) AS action_rank,
            JSONExtractString(payload, 'status') AS status,
            JSONExtractString(payload, 'conclusion') AS conclusion,
            parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'run_started_at'), 3, 'UTC') AS started,
            parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'updated_at'), 3, 'UTC') AS updated,
            if(action = 'requested', updated, NULL) AS request_clock,
            received_at, written_at, delivery_id, 0 AS native
        FROM events.github_deliveries_public
        WHERE repository = {repository:String} AND kind = 'workflow'
            AND JSONExtractString(payload, 'path') = {workflow:String}
            AND JSONExtractString(payload, 'event') = {workflowEvent:String}
            AND ({workflowBranch:String} = '' OR JSONExtractString(payload, 'head_branch') = {workflowBranch:String})
            AND received_at >= baseline_from AND received_at <= cutoff AND written_at <= cutoff
    ), attempts AS (
        SELECT run_id, run_attempt, max(workflow_id) AS selected_workflow_id,
            uniqExactIf(workflow_id, workflow_id > 0) AS identities,
            argMax(tuple(action, status, started, updated, received_at, conclusion),
                (action_rank, native, received_at, written_at, delivery_id)) AS observation,
            minOrNullIf(request_clock, request_clock <= received_at AND (run_attempt = 1 AND native = 1
                OR action = 'requested')) AS requested,
            min(received_at) AS first_received, max(written_at) AS observed
        FROM runs
        GROUP BY run_id, run_attempt
    ), clocks AS (
        SELECT *, observation.1 IN ('in_progress', 'completed') AND observation.3 <= observation.5 AS has_start,
            if(has_start, observation.3, requested) AS event_clock,
            if(has_start AND observation.1 = 'completed' AND observation.2 = 'completed'
                AND observation.6 NOT IN ('', 'cancelled', 'skipped', 'stale')
                AND observation.4 >= observation.3 AND observation.4 <= observation.5,
                dateDiff('millisecond', observation.3, observation.4), NULL) AS duration_ms
        FROM attempts
    ), assigned AS (
        SELECT *, multiIf(coalesce(event_clock, first_received) >= baseline_from
            AND coalesce(event_clock, first_received) < baseline_to, 'baseline',
            coalesce(event_clock, first_received) >= comparison_from
            AND coalesce(event_clock, first_received) < comparison_to, 'comparison', '') AS cohort
        FROM clocks
    )
SELECT cohort, countIf(run_id > 0 AND run_attempt > 0 AND isNotNull(event_clock)) AS total,
    groupArrayIf(duration_ms, run_id > 0 AND run_attempt > 0 AND identities = 1 AND isNotNull(event_clock)) AS samples,
    groupUniqArrayIf(selected_workflow_id, selected_workflow_id > 0) AS workflow_ids,
    toUnixTimestamp64Milli(max(observed)) AS through_ms,
    countIf(run_id = 0 OR run_attempt = 0 OR isNull(event_clock) OR identities != 1) AS unplaced
FROM assigned
WHERE cohort != ''
GROUP BY cohort
UNION ALL
SELECT 'unplaced' AS cohort, toUInt64(0) AS total, CAST([], 'Array(Int64)') AS samples,
    CAST([], 'Array(UInt64)') AS workflow_ids, toInt64(0) AS through_ms, uniqExact(delivery_id) AS unplaced
FROM events.ci_markers_public
WHERE repository = {repository:String} AND event = 'workflow_run'
    AND received_at >= baseline_from AND received_at <= cutoff AND written_at <= cutoff
HAVING unplaced > 0`;

const nonnegative = z
  .union([z.int().nonnegative(), z.string().regex(/^\d+$/).transform(Number)])
  .pipe(z.int().nonnegative());
const stamp = nonnegative.transform((ms, ctx) => {
  if (ms > 8_640_000_000_000_000) {
    ctx.issues.push({ code: "custom", message: "Invalid store timestamp", input: ms });
    return z.NEVER;
  }
  return new Date(ms).toISOString();
});
const revision = z
  .string()
  .transform((sha) => (/^[\da-f]{40}$/i.test(sha) ? sha.toLowerCase() : null));
const nativeId = z.union([z.string().regex(/^[1-9]\d*$/), z.int().positive().transform(String)]);
const changeRow = z.object({
  number: nonnegative,
  merge_ms: stamp.nullable(),
  revision,
  base: z.string(),
  latest_transition: z.string(),
  through_ms: stamp,
});
const destinationRow = z.object({
  id: z.string(),
  revision,
  at_ms: stamp,
  through_ms: stamp,
  url: z.string().optional(),
});
const cohortSchema = z.enum(["baseline", "comparison"]);
const mergedCountRow = z.object({ cohort: cohortSchema, total: nonnegative, through_ms: stamp });
const workflowRow = z.object({
  cohort: z.enum(["baseline", "comparison", "unplaced"]),
  total: nonnegative,
  samples: z.array(nonnegative),
  workflow_ids: z.array(nativeId),
  through_ms: stamp,
  unplaced: nonnegative,
});
const mergeWorkflowRow = z.object({ path: z.string().min(1), id: nativeId, at_ms: stamp });
const cohorts = cohortSchema.options;

async function rows<T>(
  store: StoreReader,
  sql: string,
  params: Params,
  schema: z.ZodType<T>,
  signal: AbortSignal
) {
  const values: T[] = [];
  for await (const row of store(sql, params, (raw) => schema.parse(raw), signal)) values.push(row);
  return values;
}

async function readDestination(
  store: StoreReader,
  input: EffectInput,
  params: Params,
  branch: string,
  merge: z.output<typeof changeRow> | undefined,
  signal: AbortSignal
): Promise<{
  destination: EffectEvidence["destination"];
  receipt: EffectEvidence["coverage"][number];
}> {
  const linkedMerge =
    branch &&
    input.changeKind === "merge" &&
    merge?.base === branch &&
    merge.merge_ms !== null &&
    Date.parse(merge.merge_ms) === params.changeMs
      ? merge.revision
      : null;
  const expected = linkedMerge ?? input.revision;
  const program = input.destination.startsWith("program:")
    ? input.destination.slice("program:".length).trim()
    : null;
  const source = branch
    ? "GitHub Actions push workflow"
    : program !== null
      ? "Dispatch program deployment"
      : "GitHub deployment status";
  const [row] = await rows(
    store,
    branch
      ? pushDestinationSql
      : program !== null
        ? programDestinationSql
        : deploymentDestinationSql,
    { ...params, revision: expected, ...(program !== null && { program }) },
    destinationRow,
    signal
  );
  if (!row || row.revision !== expected) {
    const detail = branch
      ? "No captured push workflow start matches the selected branch, workflow and revision."
      : program !== null
        ? "No captured Dispatch deploy matches the selected program and revision."
        : "No captured GitHub success status matches the selected environment and revision.";
    return {
      destination: { state: "unknown", detail, revision: null, at: null, href: null },
      receipt: { source, state: "unknown", through: null, detail },
    };
  }
  const state = expected === input.revision ? "observed" : "mismatch";
  const detail =
    state === "mismatch"
      ? "The selected workflow ran on this pull request’s actual merge revision, not the revision entered."
      : branch
        ? "The selected push workflow started on this revision and branch."
        : program !== null
          ? "Dispatch recorded a deployment of this revision to the selected program."
          : "GitHub recorded a successful deployment of this revision to the selected environment.";
  const href = branch
    ? `https://github.com/${input.repository}/actions/runs/${row.id}`
    : program !== null
      ? (z.url({ protocol: /^https$/ }).safeParse(row.url).data ?? null)
      : `https://api.github.com/repos/${input.repository}/deployments/${row.id}`;
  return {
    destination: { state, detail, revision: expected, at: row.at_ms, href },
    receipt: { source, state: "observed", through: row.through_ms, detail },
  };
}

async function readCohorts(
  store: StoreReader,
  input: EffectInput,
  params: Params,
  branch: string,
  signal: AbortSignal
) {
  const baseline: EffectEvidence["baseline"] = { total: null, samples: [] };
  const comparison: EffectEvidence["comparison"] = { total: null, samples: [] };
  const coverage: EffectEvidence["coverage"] = [];
  const byCohort = { baseline, comparison };
  if (input.metric === "ci-wait") {
    const records = branch
      ? await rows(store, mergedCountsSql, { ...params, branch }, mergedCountRow, signal)
      : [];
    for (const cohort of cohorts) {
      const record = records.find((row) => row.cohort === cohort);
      const detail = record
        ? `${record.total} merge receipts on the selected base. This source does not certify the full population.`
        : branch
          ? "No merge receipts on the selected base. The size of the population is unknown."
          : "The input and captured change do not identify the base branch for the merge population.";
      coverage.push({
        source: `Merged pull requests: ${cohort}`,
        state: "unknown",
        through: record?.through_ms ?? null,
        detail,
      });
    }
    coverage.push({
      source: "CI wait intervals",
      state: "unknown",
      through: null,
      detail:
        "The store cannot reconstruct the required checks and landing-route admission history for the exact merged head by this cutoff. Workflow duration is not CI wait.",
    });
    return { baseline, comparison, coverage };
  }

  const records = await rows(store, workflowDurationSql, params, workflowRow, signal);
  const workflowIds = new Set(records.flatMap((row) => row.workflow_ids));
  const markers = records.some((row) => row.cohort === "unplaced");
  for (const cohort of cohorts) {
    const record = records.find((row) => row.cohort === cohort);
    const sample = byCohort[cohort];
    let detail: string;
    if (workflowIds.size > 1) {
      detail =
        "The path names more than one GitHub workflow across the windows. The samples are not comparable.";
    } else if (!record) {
      detail =
        "No captured attempts for this workflow and window. The size of the population is unknown.";
    } else {
      sample.samples = record.samples;
      if (markers || record.unplaced > 0) {
        detail = `${record.total} attempts with known keys and clocks. Missing run bodies or identities prevent a complete count.`;
      } else {
        sample.total = record.total;
        detail = `${record.total} captured attempts. ${record.samples.length} have both a start and an end and did not cancel or skip.`;
      }
    }
    coverage.push({
      source: `GitHub Actions workflow attempts: ${cohort}`,
      state: sample.total === null ? "unknown" : "observed",
      through: record?.through_ms ?? null,
      detail,
    });
  }
  return { baseline, comparison, coverage };
}

export async function readEvidence(
  store: StoreReader,
  input: EffectInput,
  signal: AbortSignal,
  changeNumbers: readonly number[] = input.number === undefined ? [] : [input.number]
): Promise<EffectEvidence> {
  signal.throwIfAborted();
  const numbers = [...new Set(changeNumbers)];
  const branch = input.destination.startsWith("refs/heads/")
    ? input.destination.slice("refs/heads/".length)
    : "";
  const params = {
    repository: input.repository,
    branch,
    destination: input.destination,
    workflow: input.workflow ?? "",
    workflowEvent: input.workflowEvent ?? "",
    workflowBranch: input.workflowBranch ?? "",
    changeMs: Date.parse(input.changeAt),
    cutoffMs: Date.parse(input.cutoff),
    baselineFrom: Date.parse(input.baseline.from),
    baselineTo: Date.parse(input.baseline.to),
    comparisonFrom: Date.parse(input.comparison.from),
    comparisonTo: Date.parse(input.comparison.to),
  };
  const pullRows = numbers.length
    ? await rows(store, changesSql, { ...params, numbers }, changeRow, signal)
    : [];
  const pulls = new Map(pullRows.map((row) => [row.number, row]));
  const merge = input.number === undefined ? undefined : pulls.get(input.number);
  const changes: EffectEvidence["changes"] = numbers.map((number) => {
    const row = pulls.get(number);
    const state = row?.merge_ms
      ? "merged"
      : row?.latest_transition === "opened" || row?.latest_transition === "reopened"
        ? "open"
        : "unknown";
    return {
      number,
      state,
      at: row?.merge_ms ?? null,
      revision: row?.revision ?? null,
      href: `https://github.com/${input.repository}/pull/${number}`,
    };
  });
  const [target, result] = await Promise.all([
    readDestination(store, input, params, branch, merge, signal),
    readCohorts(store, input, params, branch || merge?.base || "", signal),
  ]);
  result.coverage.push(target.receipt);
  if (numbers.length) {
    const through =
      pullRows
        .map((row) => row.through_ms)
        .sort()
        .at(-1) ?? null;
    result.coverage.push({
      source: "Selected pull request receipts",
      state: pulls.size === numbers.length ? "observed" : "unknown",
      through,
      detail: `The store found ${pulls.size} of ${numbers.length} selected pull requests. A missing merge receipt does not prove a pull request was open.`,
    });
  }
  return { ...result, changes, destination: target.destination };
}

export async function readMerge(
  store: StoreReader,
  repository: string,
  number: number,
  cutoffMs: number,
  signal: AbortSignal
): Promise<EffectMerge | null> {
  const [merge] = await rows(
    store,
    changesSql,
    { repository, numbers: [number], cutoffMs },
    changeRow,
    signal
  );
  if (!merge?.merge_ms || !merge.revision || !merge.base) return null;
  const workflows = await rows(
    store,
    mergeWorkflowsSql,
    {
      repository,
      branch: merge.base,
      revision: merge.revision,
      changeMs: Date.parse(merge.merge_ms),
      cutoffMs,
    },
    mergeWorkflowRow,
    signal
  );
  return {
    number,
    revision: merge.revision,
    mergedAt: merge.merge_ms,
    base: merge.base,
    href: `https://github.com/${repository}/pull/${number}`,
    workflows: workflows.map((row) => ({
      path: row.path,
      at: row.at_ms,
      href: `https://github.com/${repository}/actions/runs/${row.id}`,
    })),
  };
}
