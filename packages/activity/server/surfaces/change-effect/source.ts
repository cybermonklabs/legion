import { z } from "zod";
import type { Params, StoreReader } from "../../sources/store";
import {
  type Destination,
  type EffectInput,
  type EffectMerge,
  httpsLink,
  methodRules,
  parseDestination,
} from "./contract";
import type { EffectEvidence } from "./method";
import type { MirrorReader, MirrorView } from "./storage";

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
    argMax(JSONExtractString(payload, 'title'), (received_at, written_at, fact_key)) AS title,
    argMax(JSONExtractString(payload, 'body'), (received_at, written_at, fact_key)) AS body,
    argMax(JSONExtractString(payload, 'head_ref'), (received_at, written_at, fact_key)) AS branch,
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
            CAST(created_at AS Nullable(DateTime64(3, 'UTC'))) AS created, pull_requests AS pulls,
            head_sha AS head, received_at, written_at, delivery_id, 1 AS native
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
            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS created, CAST([] AS Array(UInt64)) AS pulls,
            JSONExtractString(payload, 'head_sha') AS head, received_at, written_at, delivery_id, 0 AS native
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
            min(received_at) AS first_received, max(written_at) AS observed,
            anyIf(head, head != '') AS head_revision, minOrNull(created) AS run_created,
            argMax(pulls, length(pulls)) AS pull_numbers
        FROM runs
        GROUP BY run_id, run_attempt
    ), clocks AS (
        SELECT *, observation.1 IN ('in_progress', 'completed') AND observation.3 <= observation.5 AS has_start,
            if(has_start, observation.3, requested) AS event_clock,
            has_start AND observation.1 = 'completed' AND observation.2 = 'completed' AS has_end,
            has_end AND observation.6 NOT IN ('', 'success', 'cancelled', 'skipped', 'stale') AS is_failed,
            if(has_end AND observation.6 = 'success'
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
    groupArrayIf(tuple(head_revision, duration_ms, is_failed, toUnixTimestamp64Milli(run_created), pull_numbers),
        run_id > 0 AND run_attempt > 0 AND identities = 1 AND isNotNull(event_clock)) AS attempts,
    groupUniqArrayIf(selected_workflow_id, selected_workflow_id > 0) AS workflow_ids,
    toUnixTimestamp64Milli(minIf(event_clock, isNotNull(event_clock))) AS first_ms,
    toUnixTimestamp64Milli(maxIf(event_clock, isNotNull(event_clock))) AS last_ms,
    toUnixTimestamp64Milli(max(observed)) AS through_ms,
    countIf(run_id = 0 OR run_attempt = 0 OR isNull(event_clock) OR identities != 1) AS unplaced
FROM assigned
WHERE cohort != ''
GROUP BY cohort
UNION ALL
SELECT 'unplaced' AS cohort, toUInt64(0) AS total,
    CAST([], 'Array(Tuple(String, Nullable(Int64), UInt8, Nullable(Int64), Array(UInt64)))') AS attempts,
    CAST([], 'Array(UInt64)') AS workflow_ids,
    CAST(NULL, 'Nullable(Int64)') AS first_ms, CAST(NULL, 'Nullable(Int64)') AS last_ms,
    toInt64(0) AS through_ms, uniqExact(delivery_id) AS unplaced
FROM events.ci_markers_public
WHERE repository = {repository:String} AND event = 'workflow_run'
    AND received_at >= baseline_from AND received_at <= cutoff AND written_at <= cutoff
HAVING unplaced > 0`;

// The store's GitHub capture began on a known day, its loads can lag, and a capture outage
// leaves a hole that looks like a quiet period. A window counts as captured only when the
// measured population's receipts (repository, workflow, trigger and head branch) reach both of
// its edges and no gap between them, edges included, is longer than the stated limit, all by
// the cutoff. Runs of another trigger or branch say nothing about gaps in this one.
const captureSql = `/* change-effect: capture */
WITH {baselineFrom:Int64} AS bf, {baselineTo:Int64} AS bt,
    {comparisonFrom:Int64} AS cf, {comparisonTo:Int64} AS ct
SELECT arrayMax(arrayFilter(x -> x < bf, r)) AS baseline_before,
    arrayMin(arrayFilter(x -> x >= bf AND x < bt, r)) AS baseline_first,
    arrayMax(arrayFilter(x -> x >= bf AND x < bt, r)) AS baseline_last,
    arrayMax(arrayDifference(arrayFilter(x -> x >= bf AND x < bt, r))) AS baseline_gap,
    arrayMin(arrayFilter(x -> x >= bt, r)) AS baseline_after,
    arrayMax(arrayFilter(x -> x < cf, r)) AS comparison_before,
    arrayMin(arrayFilter(x -> x >= cf AND x < ct, r)) AS comparison_first,
    arrayMax(arrayFilter(x -> x >= cf AND x < ct, r)) AS comparison_last,
    arrayMax(arrayDifference(arrayFilter(x -> x >= cf AND x < ct, r))) AS comparison_gap,
    arrayMin(arrayFilter(x -> x >= ct, r)) AS comparison_after
FROM (
    SELECT arraySort(groupArray(toUnixTimestamp64Milli(received_at))) AS r
    FROM events.ci_runs_public
    WHERE repository = {repository:String} AND path = {workflow:String}
        AND event = {workflowEvent:String}
        AND ({workflowBranch:String} = '' OR head_branch = {workflowBranch:String})
        AND received_at >= fromUnixTimestamp64Milli({baselineFrom:Int64} - {maxGapMs:Int64}, 'UTC')
        AND received_at <= fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC')
        AND written_at <= fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC')
)`;

// The store does not record the base a run was created against, only each delivery's base. A
// pull request whose deliveries name more than one base by the cutoff may have had another base
// when a run was created, so every base is read; a delivery without one reads as the empty base,
// which no branch matches. The pull requests are those that runs of the measured workflow name in
// the read span, a superset of the compared ones, so the read need not wait for the durations.
const pullBasesSql = `/* change-effect: pull-bases */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff
SELECT number, groupUniqArray(JSONExtractString(payload, 'base_ref')) AS bases
FROM events.github_deliveries_public
WHERE repository = {repository:String} AND kind = 'pr'
    AND number IN (
        SELECT arrayJoin(pull_requests)
        FROM events.ci_runs_public
        WHERE repository = {repository:String} AND path = {workflow:String}
            AND event = {workflowEvent:String}
            AND ({workflowBranch:String} = '' OR head_branch = {workflowBranch:String})
            AND received_at >= fromUnixTimestamp64Milli({baselineFrom:Int64}, 'UTC')
            AND received_at <= cutoff AND written_at <= cutoff
    )
    AND received_at <= cutoff AND written_at <= cutoff
GROUP BY number`;

// GitHub's push deliveries say a branch moved from one revision to another, and when it was
// pushed. Every delivery the store received by the cutoff is read, one row per delivery id,
// whatever the comparison window: a window chooses runs, never evidence. The read starts at the
// baseline so it stays bounded; a state that started before then is unknown. One without a push
// time is placed at its receipt and marked `untimed`. Copies of one delivery id that agree count
// once; copies that disagree on the branch, either revision or the push time are marked
// `conflict`, placed at their earliest time, and listed on every read branch any copy names. All
// the repository's pushes are grouped, so a copy that names another branch is seen too.
const branchPushesSql = `/* change-effect: branch-pushes */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff,
    fromUnixTimestamp64Milli({baselineFrom:Int64}, 'UTC') AS read_from
SELECT substring(ref, 12) AS branch, copies[1].2 AS before, copies[1].3 AS after,
    toUnixTimestamp64Milli(if(untimed, received, pushed)) AS at_ms, untimed,
    length(copies) > 1 AS conflict, id
FROM (
    SELECT delivery_id AS id,
        arraySort(groupUniqArray(tuple(JSONExtractString(payload, 'ref'),
            JSONExtractString(payload, 'before'), JSONExtractString(payload, 'after'),
            JSONExtractString(payload, 'pushed_at')))) AS copies,
        minOrNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'pushed_at'), 3, 'UTC')) AS pushed,
        countIf(isNull(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'pushed_at'), 3, 'UTC'))) > 0 AS untimed,
        min(received_at) AS received
    FROM events.github_deliveries_public
    WHERE repository = {repository:String} AND kind = 'push'
        AND received_at >= read_from AND received_at <= cutoff AND written_at <= cutoff
    GROUP BY delivery_id
    HAVING hasAny(copies.1, {refs:Array(String)})
)
ARRAY JOIN arrayDistinct(arrayFilter(r -> has({refs:Array(String)}, r), copies.1)) AS ref
ORDER BY branch, at_ms, received, id`;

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
const flag = z.union([z.literal(0), z.literal(1), z.boolean()]).transform(Boolean);
const changeRow = z.object({
  number: nonnegative,
  merge_ms: stamp.nullable(),
  revision,
  base: z.string(),
  latest_transition: z.string(),
  title: z.string(),
  body: z.string(),
  branch: z.string(),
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
  attempts: z.array(
    z
      .tuple([
        z.string(),
        nonnegative.nullable(),
        flag,
        nonnegative.nullable(),
        z.array(nonnegative),
      ])
      .transform(([head, duration, failed, created, pulls]) => ({
        head,
        duration,
        failed,
        created,
        pulls,
      }))
  ),
  workflow_ids: z.array(nativeId),
  first_ms: stamp.nullable(),
  last_ms: stamp.nullable(),
  through_ms: stamp,
  unplaced: nonnegative,
});
const pullBaseRow = z.object({ number: nonnegative, bases: z.array(z.string()) });
const branchPushRow = z
  .object({
    branch: z.string(),
    before: z.string(),
    after: z.string(),
    at_ms: nonnegative,
    untimed: flag.optional(),
    conflict: flag.optional(),
    id: z.string().optional(),
  })
  .transform(({ at_ms, ...push }) => ({ ...push, at: at_ms }));
const captureRow = z.object({
  baseline_before: nonnegative,
  baseline_first: nonnegative,
  baseline_last: nonnegative,
  baseline_gap: nonnegative,
  baseline_after: nonnegative,
  comparison_before: nonnegative,
  comparison_first: nonnegative,
  comparison_last: nonnegative,
  comparison_gap: nonnegative,
  comparison_after: nonnegative,
});
const mergeWorkflowRow = z.object({ path: z.string().min(1), id: nativeId, at_ms: stamp });
const cohorts = cohortSchema.options;

function rows<T>(
  store: StoreReader,
  sql: string,
  params: Params,
  schema: z.ZodType<T>,
  signal: AbortSignal
) {
  return Array.fromAsync(store(sql, params, (raw) => schema.parse(raw), signal));
}

type DestinationRow = z.output<typeof destinationRow>;
const destinationReads = {
  branch: {
    sql: pushDestinationSql,
    source: "GitHub Actions push workflow",
    missing: "No captured push workflow start matches the selected branch, workflow and revision.",
    observed: "The selected push workflow started on this revision and branch.",
    href: (repository: string, row: DestinationRow) =>
      `https://github.com/${repository}/actions/runs/${row.id}`,
  },
  program: {
    sql: programDestinationSql,
    source: "Dispatch program deployment",
    missing: "No captured Dispatch deploy matches the selected program and revision.",
    observed: "Dispatch recorded a deployment of this revision to the selected program.",
    href: (_repository: string, row: DestinationRow) => httpsLink.safeParse(row.url).data ?? null,
  },
  environment: {
    sql: deploymentDestinationSql,
    source: "GitHub deployment status",
    missing: "No captured GitHub success status matches the selected environment and revision.",
    observed:
      "GitHub recorded a successful deployment of this revision to the selected environment.",
    href: (repository: string, row: DestinationRow) =>
      `https://api.github.com/repos/${repository}/deployments/${row.id}`,
  },
} satisfies Record<Destination["kind"], unknown>;

async function readDestination(
  store: StoreReader,
  input: EffectInput,
  params: Params,
  destination: Destination,
  merge: z.output<typeof changeRow> | undefined,
  signal: AbortSignal
): Promise<{
  destination: EffectEvidence["destination"];
  receipt: EffectEvidence["coverage"][number];
}> {
  const linkedMerge =
    destination.kind === "branch" &&
    input.changeKind === "merge" &&
    merge?.base === destination.branch &&
    merge.merge_ms !== null
      ? merge.revision
      : null;
  const expected = linkedMerge ?? input.revision;
  const read = destinationReads[destination.kind];
  const [row] = await rows(
    store,
    read.sql,
    {
      ...params,
      revision: expected,
      workflow: input.destinationWorkflow ?? input.workflow ?? "",
      ...(destination.kind === "program" && { program: destination.program }),
    },
    destinationRow,
    signal
  );
  if (!row || row.revision !== expected) {
    return {
      destination: { state: "unknown", detail: read.missing, revision: null, at: null, href: null },
      receipt: { source: read.source, state: "unknown", through: null, detail: read.missing },
    };
  }
  const state = expected === input.revision ? "observed" : "mismatch";
  const detail =
    state === "mismatch"
      ? "The selected workflow ran on this pull request’s actual merge revision, not the revision entered."
      : read.observed;
  return {
    destination: {
      state,
      detail,
      revision: expected,
      at: row.at_ms,
      href: read.href(input.repository, row),
    },
    receipt: { source: read.source, state: "observed", through: row.through_ms, detail },
  };
}

function captureGap(row: z.output<typeof captureRow>, cohort: (typeof cohorts)[number]) {
  const before = row[`${cohort}_before`];
  const first = row[`${cohort}_first`];
  const after = row[`${cohort}_after`];
  if (!before || !after) return null;
  return first
    ? Math.max(first - before, row[`${cohort}_gap`], after - row[`${cohort}_last`])
    : after - before;
}

const hours = (ms: number) => `${Math.round(ms / 360_000) / 10} hours`;

export type Containment = "contains" | "lacks" | "unknown";
type Attempt = z.output<typeof workflowRow>["attempts"][number];
export type ChangePoint = {
  revision: string;
  /** The destination branch the reader selected, else the merge record's base. */
  branch: string;
  at: number;
  number: number | null;
  /** The base the change's merge record says it landed on at `at`; null without a record. */
  landed: string | null;
};

// GitHub runs a pull request workflow on a merge of the head with the base branch, made when
// the run is created; this margin allows for GitHub making that merge after the base moved.
export const mergeRefMarginMs = 5 * 60_000;

/** What the head alone says, whenever the run was created. */
export function placeHead(head: string, change: ChangePoint, view: MirrorView | null): Containment {
  if (head === change.revision) return "contains";
  const row = view?.heads.get(head);
  if (!view || !row) return "unknown";
  if (view.changeDepth !== null) {
    // A position stored against a default branch that was rewritten since names other commits.
    if (!row.current || row.contained === null) return "unknown";
    if (view.changeDepth <= row.contained) return "contains";
    return view.changeDepth <= row.checked ? "lacks" : "unknown";
  }
  if (row.holdsChange) return "contains";
  return view.changeChecked && row.present ? "lacks" : "unknown";
}

/** A push delivery: the branch moved from `before` to `after` at `at`; `untimed` when the store
 * has no push time, so `at` is its receipt; `conflict` when the store holds copies of the
 * delivery that disagree, so it says nothing about the branch. */
export type BranchPush = {
  branch: string;
  before: string;
  after: string;
  at: number;
  untimed?: boolean;
  conflict?: boolean;
  id?: string;
};
/** The times a branch is known to have held the change: sorted, disjoint, closed ranges in
 * milliseconds, `from[i]` to `to[i]`. */
export type BranchHistory = { from: number[]; to: number[] };

const open = Number.MAX_SAFE_INTEGER;
type Range = { from: number; to: number };

/** Sorts closed ranges and merges those that overlap or touch. */
function union(ranges: readonly Range[]) {
  const merged: Range[] = [];
  for (const range of ranges.toSorted((a, b) => a.from - b.from)) {
    const last = merged.at(-1);
    if (last && range.from <= last.to + 1) last.to = Math.max(last.to, range.to);
    else merged.push({ ...range });
  }
  return merged;
}

/** What each branch is known to have held. Each state is an interval: it starts at a delivery's
 * push time with that delivery's `after` revision, or at the merge time with the merged revision
 * on the branch the change merged into. An interval is known only when evidence closes it: the
 * next delivery for the branch moves it from that revision, or, for the last one, the mirror's
 * tip for the branch, from a fetch that began after the interval started and ended by the cutoff,
 * is that revision, which closes it when the fetch began. A delivery without a push time could
 * stand for a push at any moment before the store received it, so the branch is unknown from the
 * read start up to its receipt, and its own interval is unknown. A delivery whose copies disagree
 * closes nothing, and the branch is unknown from its time until a later state starts. Deliveries
 * before `since`, where the read starts, are left out, so a state that started before then is
 * unknown. Deliveries at the same moment keep their given order. */
export function branchStates(
  change: ChangePoint,
  pushes: readonly BranchPush[],
  view: MirrorView | null,
  { since, cutoff }: { since: number; cutoff: number }
): Map<string, BranchHistory> {
  type State = { at: number; revision: string; push?: BranchPush };
  const byBranch = new Map<string, State[]>();
  const add = (branch: string, state: State) => {
    const states = byBranch.get(branch) ?? [];
    states.push(state);
    byBranch.set(branch, states);
  };
  if (change.landed) add(change.landed, { at: change.at, revision: change.revision });
  for (const push of pushes) {
    if (push.at >= since) add(push.branch, { at: push.at, revision: push.after, push });
  }
  const tips = view?.tips;
  // A tip was read during a fetch, between its start (`tipsAt`) and its end (`fetchedAt`): it
  // shows the branch held its revision from the start, and counts only when the fetch ended by
  // the cutoff.
  const seen = view?.tipsAt ?? null;
  const fetched = view?.fetchedAt ?? null;
  const histories = new Map<string, BranchHistory>();
  for (const [branch, states] of byBranch) {
    const ordered = states.toSorted((a, b) => a.at - b.at);
    const held: Range[] = [];
    const unheld: Range[] = [];
    let following: State | undefined;
    let closer: BranchPush | undefined;
    let closedAt = open;
    for (let index = ordered.length - 1; index >= 0; index--) {
      const state = ordered[index];
      if (!state) continue;
      const byTip =
        !closer &&
        tips?.get(branch) === state.revision &&
        seen !== null &&
        fetched !== null &&
        seen >= state.at &&
        fetched <= cutoff;
      const closed =
        !state.push?.untimed &&
        !state.push?.conflict &&
        (closer ? !closer.untimed && !closer.conflict && closer.before === state.revision : byTip);
      // A closed interval runs to its closing evidence; one that no evidence closes is unknown
      // up to the next state that starts an interval.
      const range = closed
        ? { from: state.at, to: closer ? closedAt : (seen ?? open) }
        : { from: state.at, to: following?.at ?? open };
      if (closed && placeHead(state.revision, change, view) === "contains") held.push(range);
      else unheld.push(range);
      if (state.push?.untimed) unheld.push({ from: since, to: state.at });
      following = state;
      if (state.push) {
        closer = state.push;
        closedAt = state.at;
      }
    }
    const history: BranchHistory = { from: [], to: [] };
    const against = union(unheld);
    let at = 0;
    for (const range of union(held)) {
      let from = range.from;
      while (at < against.length && (against[at]?.to ?? 0) < from) at++;
      for (let bad = at; bad < against.length; bad++) {
        const cut = against[bad];
        if (!cut || cut.from > range.to) break;
        if (cut.from > from) {
          history.from.push(from);
          history.to.push(cut.from - 1);
        }
        from = Math.max(from, cut.to + 1);
      }
      if (from <= range.to) {
        history.from.push(from);
        history.to.push(range.to);
      }
    }
    histories.set(branch, history);
  }
  return histories;
}

/** Whether the branch is known to have held the change from a margin before `created` to
 * `created`: one binary search for the last known range that starts by then. */
export function heldThrough(history: BranchHistory | undefined, created: number) {
  if (!history) return false;
  const start = created - mergeRefMarginMs;
  let low = 0;
  let high = history.from.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if ((history.from[middle] ?? 0) > start) high = middle;
    else low = middle + 1;
  }
  return low > 0 && (history.to[low - 1] ?? -1) >= created;
}

export function classifyAttempt(
  attempt: Pick<Attempt, "head" | "created" | "pulls">,
  event: string | undefined,
  change: ChangePoint,
  view: MirrorView | null,
  bases: ReadonlyMap<number, readonly string[]>,
  states: ReadonlyMap<string, BranchHistory>
): Containment {
  const fromHead = placeHead(attempt.head, change, view);
  // Before the merge no branch held the change, so a run created then tested it only if its
  // head held it.
  if (
    fromHead === "contains" ||
    event !== "pull_request" ||
    attempt.created === null ||
    attempt.created < change.at
  ) {
    return fromHead;
  }
  // A pull request run tested its head merged with its base as the base was when the run was
  // created, so it tested the change when the base's state settled a margin before then, and
  // every later state up to the run, all held it: a push without the change or one the mirror
  // cannot place stops placement until a later push holds it, a branch never seen holding it
  // places nothing, and of states at the same moment none may lack it. The store keeps each
  // delivery's base but not the run's, so the rule holds only for a pull request whose every
  // delivery names the same one base; one that named another base at any time, or none, cannot
  // be placed by its base. A run of a head shared by more than one pull request tested one of
  // their bases, so it counts only when every one of them qualifies.
  const created = attempt.created;
  const placed =
    attempt.pulls.length > 0 &&
    attempt.pulls.every((number) => {
      const named = bases.get(number) ?? [];
      return named.length === 1 && heldThrough(states.get(named[0] ?? ""), created);
    });
  return placed ? "contains" : "unknown";
}

function mirrorCoverage(repository: string, view: MirrorView | null) {
  if (!view || view.fetchedAt === null || view.branch === null) {
    return {
      source: "Git mirror",
      state: "unknown" as const,
      through: null,
      detail: `The server holds no mirror of ${repository}${view?.error ? `: ${view.error}` : ""}. Only pull request runs created after the merge, and runs of the change revision itself, can count as containing the change.`,
    };
  }
  const size = `${Math.round((view.bytes ?? 0) / 1_048_576)} MiB`;
  const onChain =
    view.changeDepth !== null
      ? ` The change is commit ${view.changeDepth} of ${view.length} on ${view.branch}'s first-parent history.`
      : view.changeChecked
        ? ` The change is off ${view.branch}'s first-parent history; the latest refresh checked it against every head the mirror holds.`
        : ` The latest refresh did not check the change revision, so a run counts as containing it only as the revision itself or as a pull request run created after the merge.`;
  return {
    source: "Git mirror",
    state: view.error ? ("unknown" as const) : ("observed" as const),
    through: new Date(view.fetchedAt).toISOString(),
    detail: `A treeless mirror of ${repository} (${size}).${onChain}${view.error ? ` The last fetch failed: ${view.error}` : ""}`,
  };
}

async function readCohorts(
  store: StoreReader,
  mirror: MirrorReader,
  input: EffectInput,
  params: Params,
  pending: Promise<ChangePoint>,
  signal: AbortSignal
) {
  const baseline: EffectEvidence["baseline"] = { total: null, failed: null, samples: [] };
  const comparison: EffectEvidence["comparison"] = { total: null, failed: null, samples: [] };
  const coverage: EffectEvidence["coverage"] = [];
  const byCohort = { baseline, comparison };
  if (input.metric === "ci-wait") {
    const change = await pending;
    const records = change.branch
      ? await rows(
          store,
          mergedCountsSql,
          { ...params, branch: change.branch },
          mergedCountRow,
          signal
        )
      : [];
    for (const cohort of cohorts) {
      const record = records.find((row) => row.cohort === cohort);
      const detail = record
        ? `${record.total} merge receipts on the selected base. This source does not certify the full population.`
        : change.branch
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
    return { baseline, comparison, coverage, containment: null };
  }

  const maxGapMs = methodRules.maxCaptureGapHours * 3_600_000;
  // Only a pull request run is placed by its base, so only then are bases and pushes read. They
  // run with the durations: the bases of every pull request a run of the measured workflow names
  // in the read span, and the pushes to the destination branch, which is the base of most of
  // them. Pushes to any other base are read once the bases are known.
  const byBase = input.workflowEvent === "pull_request";
  const predicted = byBase && params.branch ? [params.branch] : [];
  const [records, [capture], baseRows, early, change] = await Promise.all([
    rows(store, workflowDurationSql, params, workflowRow, signal),
    rows(store, captureSql, { ...params, maxGapMs }, captureRow, signal),
    byBase ? rows(store, pullBasesSql, params, pullBaseRow, signal) : [],
    predicted.length
      ? rows(
          store,
          branchPushesSql,
          { ...params, refs: predicted.map((branch) => `refs/heads/${branch}`) },
          branchPushRow,
          signal
        )
      : [],
    pending,
  ]);
  const compared = records.find((row) => row.cohort === "comparison")?.attempts ?? [];
  const before = records.find((row) => row.cohort === "baseline")?.attempts ?? [];
  const numbers = new Set(compared.flatMap((attempt) => attempt.pulls));
  const bases = new Map(
    baseRows.filter((row) => numbers.has(row.number)).map((row) => [row.number, row.bases])
  );
  // Pushes to each single base a compared pull request names show what that base held, also
  // after the merge on the base the change landed on.
  const branches = [
    ...new Set([...bases.values()].flatMap((named) => (named.length === 1 ? named : []))),
  ].filter((branch) => branch !== "");
  const later = branches.filter((branch) => !predicted.includes(branch));
  const pushes = [
    ...early.filter((push) => branches.includes(push.branch)),
    ...(later.length
      ? await rows(
          store,
          branchPushesSql,
          { ...params, refs: later.map((branch) => `refs/heads/${branch}`) },
          branchPushRow,
          signal
        )
      : []),
  ];
  const view = mirror(
    input.repository,
    change.revision,
    [
      ...new Set([
        ...[...before, ...compared].map((attempt) => attempt.head),
        ...pushes.map((push) => push.after),
      ]),
    ],
    branches
  );
  const states = branchStates(change, pushes, view, {
    since: Date.parse(input.baseline.from),
    cutoff: Date.parse(input.cutoff),
  });
  coverage.push(mirrorCoverage(input.repository, view));
  const workflowIds = new Set(records.flatMap((row) => row.workflow_ids));
  const markers = records.some((row) => row.cohort === "unplaced");
  let containment: EffectEvidence["containment"] = null;
  for (const cohort of cohorts) {
    const record = records.find((row) => row.cohort === cohort);
    const sample = byCohort[cohort];
    const gap = capture ? captureGap(capture, cohort) : null;
    let detail: string;
    if (workflowIds.size > 1) {
      detail =
        "The path names more than one GitHub workflow across the windows. The samples are not comparable.";
    } else if (gap === null || gap > maxGapMs) {
      detail = `${
        gap === null
          ? "The store has no receipt for this workflow before this window or after it, by the cutoff."
          : `The longest gap between this workflow's captured runs, edges included, is ${hours(gap)}.`
      } A gap over ${methodRules.maxCaptureGapHours} hours means the store may have missed runs, so the size of the population is unknown.`;
    } else if (!record) {
      detail =
        "No captured attempts for this workflow and window. The size of the population is unknown.";
    } else {
      const span = `The first captured attempt started at ${record.first_ms ?? "an unknown time"} and the last at ${record.last_ms ?? "an unknown time"}. The longest gap between this workflow's captured runs, edges included, is ${hours(gap)}.`;
      let kept = record.attempts;
      let note = "";
      if (cohort === "baseline") {
        // A run that already held the change, such as the change's own pull request or a
        // merge-queue run of its revision, tested it, so it is not a run from before it.
        const own = change.number;
        const ownRuns = new Set(
          kept.filter((attempt) => own !== null && attempt.pulls.includes(own))
        );
        const held = new Set(
          kept.filter(
            (attempt) =>
              !ownRuns.has(attempt) && placeHead(attempt.head, change, view) === "contains"
          )
        );
        kept = kept.filter((attempt) => !ownRuns.has(attempt) && !held.has(attempt));
        if (ownRuns.size > 0) {
          note += ` ${ownRuns.size} attempts on pull request #${own} itself are left out, because they ran the change before it merged.`;
        }
        if (held.size > 0) {
          note += ` ${held.size} attempts whose revision already contains the change are left out, because they tested it.`;
        }
      }
      if (cohort === "comparison") {
        const classes = kept.map((attempt) =>
          classifyAttempt(attempt, input.workflowEvent, change, view, bases, states)
        );
        const count = (kind: Containment) => classes.filter((value) => value === kind).length;
        containment = {
          contains: count("contains"),
          lacks: count("lacks"),
          unknown: count("unknown"),
        };
        kept = kept.filter((_, index) => classes[index] === "contains");
        note = ` Of ${record.attempts.length} captured attempts, ${containment.contains} tested a revision that contains the change, ${containment.lacks} tested one without it and ${containment.unknown} cannot be placed; only the first group is measured.`;
      }
      sample.samples = kept.flatMap((attempt) =>
        attempt.duration === null ? [] : [attempt.duration]
      );
      sample.failed = kept.filter((attempt) => attempt.failed).length;
      if (markers || record.unplaced > 0) {
        detail = `${record.total} attempts with known keys and clocks. Missing run bodies or identities prevent a complete count. ${span}`;
      } else {
        sample.total = kept.length;
        detail = `${sample.total} attempts measured: ${sample.samples.length} succeeded with a start and an end, ${sample.failed} failed.${note} ${span}`;
      }
    }
    coverage.push({
      source: `GitHub Actions workflow attempts: ${cohort}`,
      state: sample.total === null ? "unknown" : "observed",
      through: record?.through_ms ?? null,
      detail,
    });
  }
  return { baseline, comparison, coverage, containment };
}

// Only the issue page and its spec, or the pull request or issue page itself, are a record;
// comments, artifacts and diffs below them are not. A query or fragment is allowed.
const dispatchKey = /^\/issues\/([A-Z][A-Z0-9]*-[1-9]\d*)(?:\/spec)?\/?$/;
const githubThread = /^\/([\w-]+)\/([\w.-]+)\/(?:pull|issues)\/([1-9]\d*)\/?$/;
// A link in a pull request body names a thread when it is a page of that thread, files and
// comments included.
const githubThreadPage = /^\/([\w-]+)\/([\w.-]+)\/(?:pull|issues)\/([1-9]\d*)(?:\/|$)/;
const linkInText = /https?:\/\/[^\s<>()[\]{}"'`|]+/g;

function namesThread(text: string, repository: string, number: number) {
  // "#19" names the thread; "x#19", "/#19", "&#19" and "#190" do not.
  if (new RegExp(`(?<![\\w/&#])#${number}(?![\\w])`).test(text)) return true;
  return (text.match(linkInText) ?? []).some((found) => {
    // A sentence can end right after a link.
    const link = found.replace(/[.,;:!?]+$/, "");
    if (!URL.canParse(link)) return false;
    const url = new URL(link);
    const page = url.hostname === "github.com" ? githubThreadPage.exec(url.pathname) : null;
    return (
      page !== null &&
      `${page[1]}/${page[2]}`.toLowerCase() === repository &&
      Number(page[3]) === number
    );
  });
}

// A key names the issue only as a whole token: DEMO-7 is not named by DEMO-7X, DEMO-70 or
// XDEMO-7.
function namesKey(text: string, key: string) {
  return new RegExp(`(?<![A-Za-z0-9])${key}(?![A-Za-z0-9])`).test(text);
}

// A criteria link earns "the change's record" only when it is one of the selected pull
// requests, a GitHub thread that one of them names, or a Dispatch issue or spec whose key one of
// them names in its title, its body or its branch. The store keeps the first 2,048 characters of
// a body, so a key past them is missed and the criteria then count as the reader's.
export function verifyCriteriaRecord(
  input: EffectInput,
  pulls: readonly { number: number; title: string; body: string; branch: string }[],
  dispatchOrigin: string | null
): EffectEvidence["criteriaRecord"] {
  const { sourceKind, source } = input.criteria;
  if (sourceKind !== "change-record" || source === null) {
    return { verified: false, detail: "The reader set these criteria." };
  }
  const url = new URL(source);
  const thread = url.origin === "https://github.com" ? githubThread.exec(url.pathname) : null;
  if (thread && `${thread[1]}/${thread[2]}`.toLowerCase() === input.repository) {
    const number = Number(thread[3]);
    if (pulls.some((pull) => pull.number === number)) {
      return { verified: true, detail: `The link is pull request #${number}, a selected change.` };
    }
    const naming = pulls.find(({ title, body }) =>
      namesThread(`${title}\n${body}`, input.repository, number)
    );
    if (naming) {
      return { verified: true, detail: `Pull request #${naming.number} names #${number}.` };
    }
  }
  const key =
    dispatchOrigin !== null &&
    URL.canParse(dispatchOrigin) &&
    url.origin === new URL(dispatchOrigin).origin
      ? dispatchKey.exec(url.pathname)?.[1]
      : undefined;
  const naming = key
    ? pulls.find(
        ({ title, body, branch }) =>
          namesKey(`${title}\n${body}`, key) || namesKey(branch.toUpperCase(), key)
      )
    : undefined;
  if (key && naming) {
    return { verified: true, detail: `Pull request #${naming.number} names ${key}.` };
  }
  return {
    verified: false,
    detail:
      "No selected pull request is this link or names it, so the criteria count as set by the reader.",
  };
}

export type EvidenceContext = {
  mirror: MirrorReader;
  dispatchOrigin: string | null;
  changeNumbers?: readonly number[];
};

export async function readEvidence(
  store: StoreReader,
  input: EffectInput,
  signal: AbortSignal,
  { mirror, dispatchOrigin, changeNumbers }: EvidenceContext
): Promise<EffectEvidence> {
  signal.throwIfAborted();
  const numbers = [...new Set(changeNumbers ?? (input.number === undefined ? [] : [input.number]))];
  const destination = parseDestination(input.destination);
  const branch = destination.kind === "branch" ? destination.branch : "";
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
  // The cohort reads need the change point only to place runs, so they start with the change
  // record's read instead of after it. When one read fails, the others are stopped.
  const failed = new AbortController();
  const reads = AbortSignal.any([signal, failed.signal]);
  const record = (async () => {
    const pullRows = numbers.length
      ? await rows(store, changesSql, { ...params, numbers }, changeRow, reads)
      : [];
    const pulls = new Map(pullRows.map((row) => [row.number, row]));
    const merge = input.number === undefined ? undefined : pulls.get(input.number);
    // For a merge whose record the store holds, runs are checked against the recorded merge
    // revision and time, so a wrong entered revision changes the destination verdict, not the
    // population.
    const recorded =
      input.changeKind === "merge" && merge?.merge_ms && merge.revision ? merge : null;
    const change: ChangePoint = {
      revision: recorded?.revision ?? input.revision,
      branch: branch || merge?.base || "",
      at: Date.parse(recorded?.merge_ms ?? input.changeAt),
      number: input.number ?? null,
      landed: recorded?.base || null,
    };
    return { pullRows, pulls, merge, change };
  })();
  const [{ pullRows, pulls }, target, result] = await Promise.all([
    record,
    record.then(({ merge }) => readDestination(store, input, params, destination, merge, reads)),
    readCohorts(
      store,
      mirror,
      input,
      params,
      record.then(({ change }) => change),
      reads
    ),
  ]).catch((cause: unknown) => {
    failed.abort(cause);
    throw cause;
  });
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
  return {
    ...result,
    changes,
    destination: target.destination,
    criteriaRecord: verifyCriteriaRecord(input, pullRows, dispatchOrigin),
  };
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
