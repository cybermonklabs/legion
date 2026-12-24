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
// selected workflow's receipts reach both of its edges and no gap between them, edges
// included, is longer than the stated limit, all by the cutoff.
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
        AND received_at >= fromUnixTimestamp64Milli({baselineFrom:Int64} - {maxGapMs:Int64}, 'UTC')
        AND received_at <= fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC')
        AND written_at <= fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC')
)`;

const pullBasesSql = `/* change-effect: pull-bases */
WITH fromUnixTimestamp64Milli({cutoffMs:Int64}, 'UTC') AS cutoff
SELECT number, argMax(JSONExtractString(payload, 'base_ref'), (received_at, written_at, fact_key)) AS base
FROM events.github_deliveries_public
WHERE repository = {repository:String} AND kind = 'pr' AND number IN {numbers:Array(UInt64)}
    AND received_at <= cutoff AND written_at <= cutoff
GROUP BY number`;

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
const pullBaseRow = z.object({ number: nonnegative, base: z.string() });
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
export type ChangePoint = { revision: string; branch: string; at: number; number: number | null };

// GitHub runs a pull request workflow on a merge of the head with the base branch, made when
// the run is created; this margin allows for GitHub making that merge after the base moved.
export const mergeRefMarginMs = 5 * 60_000;

export function classifyAttempt(
  attempt: Pick<Attempt, "head" | "created" | "pulls">,
  event: string | undefined,
  change: ChangePoint,
  view: MirrorView | null,
  bases: ReadonlyMap<number, string>
): Containment {
  const row = view?.heads.get(attempt.head);
  const depth = view?.changeDepth ?? null;
  const fromHead: Containment =
    depth === null || !row || row.contained === null
      ? "unknown"
      : depth <= row.contained
        ? "contains"
        : depth <= row.checked
          ? "lacks"
          : "unknown";
  // Before the merge no branch held the change, so a run created then tested it only if its
  // head held it. A run created after the merge tested its head merged with a base: when that
  // base is not the change's branch, or the store does not name it, the head alone cannot place
  // the run.
  if (
    fromHead === "contains" ||
    event !== "pull_request" ||
    attempt.created === null ||
    attempt.created < change.at
  ) {
    return fromHead;
  }
  if (!attempt.pulls.some((number) => bases.get(number) === change.branch)) return "unknown";
  return attempt.created >= change.at + mergeRefMarginMs ? "contains" : "unknown";
}

function mirrorCoverage(repository: string, view: MirrorView | null) {
  if (!view || view.fetchedAt === null || view.branch === null) {
    return {
      source: "Git mirror",
      state: "unknown" as const,
      through: null,
      detail: `The server holds no mirror of ${repository}${view?.error ? `: ${view.error}` : ""}. Only pull request runs created after the merge can count as containing the change.`,
    };
  }
  const size = `${Math.round((view.bytes ?? 0) / 1_048_576)} MiB`;
  const onChain =
    view.changeDepth === null
      ? ` The change revision is not on ${view.branch}'s first-parent history in the mirror, so a run counts as containing it only as a pull request run created after the merge.`
      : ` The change is commit ${view.changeDepth} of ${view.length} on ${view.branch}'s first-parent history.`;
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
  change: ChangePoint,
  signal: AbortSignal
) {
  const baseline: EffectEvidence["baseline"] = { total: null, failed: null, samples: [] };
  const comparison: EffectEvidence["comparison"] = { total: null, failed: null, samples: [] };
  const coverage: EffectEvidence["coverage"] = [];
  const byCohort = { baseline, comparison };
  if (input.metric === "ci-wait") {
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
  const [records, [capture]] = await Promise.all([
    rows(store, workflowDurationSql, params, workflowRow, signal),
    rows(store, captureSql, { ...params, maxGapMs }, captureRow, signal),
  ]);
  const compared = records.find((row) => row.cohort === "comparison")?.attempts ?? [];
  const numbers = [...new Set(compared.flatMap((attempt) => attempt.pulls))];
  const bases = new Map(
    (numbers.length
      ? await rows(store, pullBasesSql, { ...params, numbers }, pullBaseRow, signal)
      : []
    ).map((row) => [row.number, row.base])
  );
  const view = mirror(input.repository, change.revision, [
    ...new Set(compared.map((attempt) => attempt.head)),
  ]);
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
      if (cohort === "baseline" && change.number !== null) {
        const own = change.number;
        kept = kept.filter((attempt) => !attempt.pulls.includes(own));
        const dropped = record.attempts.length - kept.length;
        if (dropped > 0) {
          note = ` ${dropped} attempts on pull request #${own} itself are left out, because they ran the change before it merged.`;
        }
      }
      if (cohort === "comparison") {
        const classes = kept.map((attempt) =>
          classifyAttempt(attempt, input.workflowEvent, change, view, bases)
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
    const reference = new RegExp(
      `(?:^|[^\\w/&])#${number}\\b|github\\.com/${input.repository.replaceAll(".", "\\.")}/(?:pull|issues)/${number}\\b`,
      "i"
    );
    const naming = pulls.find(({ title, body }) => reference.test(`${title}\n${body}`));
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
  const mention = key ? new RegExp(`(?:^|[^\\w-])${key}(?!\\d)`) : null;
  const naming = mention
    ? pulls.find(
        ({ title, body, branch }) =>
          mention.test(`${title}\n${body}`) || mention.test(branch.toUpperCase())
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
  // For a merge whose record the store holds, runs are checked against the recorded merge
  // revision and time, so a wrong entered revision changes the destination verdict, not the
  // population.
  const recorded = input.changeKind === "merge" && merge?.merge_ms && merge.revision ? merge : null;
  const change: ChangePoint = {
    revision: recorded?.revision ?? input.revision,
    branch: branch || merge?.base || "",
    at: Date.parse(recorded?.merge_ms ?? input.changeAt),
    number: input.number ?? null,
  };
  const [target, result] = await Promise.all([
    readDestination(store, input, params, destination, merge, signal),
    readCohorts(store, mirror, input, params, change, signal),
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
