-- A pull request's heads and the CI jobs and runs on them. The head is computed once
-- from the normalized GitHub delivery, just like the other pull_request_facts.
ALTER TABLE events.pull_request_facts ADD COLUMN IF NOT EXISTS head_sha String
    DEFAULT if(kind = 'pr' OR JSONExtractString(payload, 'parent_kind') = 'pr', JSONExtractString(payload, 'head_sha'), '');

CREATE TABLE IF NOT EXISTS events.pull_request_head_events (
    repository LowCardinality(String),
    number UInt64,
    fact_key String,
    head_sha String,
    received_at SimpleAggregateFunction(min, DateTime64(3, 'UTC'))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (repository, number, fact_key, head_sha)
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.pull_request_head_events_mv TO events.pull_request_head_events
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, number, fact_key, head_sha, min(received_at) AS received_at
FROM events.pull_request_facts
WHERE head_sha != ''
GROUP BY repository, number, fact_key, head_sha;

-- The first delivery of each head and the next head's delivery. A change back to
-- an earlier SHA is another span; a repeated delivery of the same SHA is not.
CREATE OR REPLACE VIEW events.pull_request_heads
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number, moves[k].2 AS head_sha, moves[k].1 AS from_at,
    if(k < length(moves), toNullable(moves[k + 1].1), NULL) AS to_at
FROM (
    SELECT project, issue_key, repo, number,
        arrayFilter((x, i) -> i = 1 OR x.2 != heads[i - 1].2, heads, arrayEnumerate(heads)) AS moves
    FROM (
        SELECT CAST({project:String} AS LowCardinality(String)) AS project, {issue_key:String} AS issue_key,
            d.repository AS repo, d.number AS number,
            arraySort(x -> (x.1, x.2), groupArray((d.received_at, d.head_sha))) AS heads
        FROM (
            SELECT repository, number, fact_key, head_sha, CAST(min(received_at) AS DateTime64(3, 'UTC')) AS received_at
            FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits
                WHERE project = {project:String} AND issue_key = {issue_key:String}
            )
            GROUP BY repository, number, fact_key, head_sha
        ) AS d
        GROUP BY repo, number
    )
)
ARRAY JOIN arrayEnumerate(moves) AS k;

-- Index the CI lane by head, so an issue read does not scan payloads. The
-- views below keep the latest action by rank without FINAL.
CREATE TABLE IF NOT EXISTS events.ci_jobs_by_head (
    repository LowCardinality(String),
    head_sha String,
    job_id UInt64,
    run_id UInt64,
    run_attempt UInt32,
    action_rank UInt8,
    status LowCardinality(String),
    conclusion LowCardinality(String),
    name String,
    runner_name String,
    created_at Nullable(DateTime64(3, 'UTC')),
    started_at Nullable(DateTime64(3, 'UTC')),
    completed_at Nullable(DateTime64(3, 'UTC')),
    received_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(action_rank)
ORDER BY (repository, head_sha, job_id)
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_jobs_by_head_ci_mv TO events.ci_jobs_by_head
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, head_sha, job_id, run_id, run_attempt, action_rank,
    status, conclusion, name, runner_name, created_at, started_at, completed_at, received_at
FROM events.ci_jobs
WHERE head_sha != '' AND job_id != 0;

-- The CI lane stores an attempt number GitHub omitted as 0. The key keeps such deliveries apart by
-- their start, so two unnumbered attempts of one run that the view below copies do not replace each
-- other. events.ci_runs, whose key has no start, can merge them, so a fill from it cannot restore them.
CREATE TABLE IF NOT EXISTS events.ci_runs_by_head (
    repository LowCardinality(String),
    head_sha String,
    run_id UInt64,
    run_attempt UInt32,
    action_rank UInt8,
    status LowCardinality(String),
    conclusion LowCardinality(String),
    name String,
    created_at Nullable(DateTime64(3, 'UTC')),
    run_started_at Nullable(DateTime64(3, 'UTC')),
    updated_at Nullable(DateTime64(3, 'UTC')),
    received_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(action_rank)
ORDER BY (repository, head_sha, run_id, run_attempt, ifNull(if(run_attempt = 0, run_started_at, NULL), toDateTime64(0, 3, 'UTC')))
SETTINGS index_granularity = 256, fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.ci_runs_by_head_mv TO events.ci_runs_by_head
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, head_sha, run_id, run_attempt, action_rank,
    status, conclusion, name, created_at, run_started_at, updated_at, received_at
FROM events.ci_runs WHERE head_sha != '' AND run_id != 0;

-- Each workflow run attempt on the issue's recorded heads. A delivery without an attempt number
-- belongs to the run's one numbered attempt with the same start. With no start, no numbered attempt
-- of that start, or two, it stays an attempt of unknown number: one for each start, and one for all
-- deliveries without a start. A start is evidence, not proof, that two deliveries are one attempt.
CREATE OR REPLACE VIEW events.issue_ci_run_attempts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repo, head_sha, run_id, run_attempt, best.1 AS name, best.2 AS status, best.3 AS conclusion,
    best.4 AS run_started_at, best.5 AS updated_at, best.6 AS created_at, best.7 AS received_at, best.8 AS action_rank
FROM (
    SELECT repo, head_sha, run_id, run_attempt, argMax(best, (best.8, best.7)) AS best
    FROM (
        SELECT repo, head_sha, run_id, unknown_start, best,
            if(attempt = 0 AND unknown_start IS NOT NULL AND length(matches) = 1, matches[1], attempt) AS run_attempt
        FROM (
            SELECT *, arrayMap(x -> x.1, arrayFilter(x -> has(x.2, unknown_start),
                groupArrayIf((attempt, starts), attempt != 0) OVER (PARTITION BY repo, head_sha, run_id))) AS matches
            FROM (
                SELECT repository AS repo, head_sha, run_id, run_attempt AS attempt,
                    if(run_attempt = 0, run_started_at, NULL) AS unknown_start,
                    groupUniqArray(run_started_at) AS starts,
                    argMax((name, status, conclusion, run_started_at, updated_at, created_at, received_at, action_rank),
                        (action_rank, received_at)) AS best
                FROM events.ci_runs_by_head
                WHERE (repository, head_sha) IN (
                    SELECT repo, head_sha
                    FROM events.pull_request_heads(project = {project:String}, issue_key = {issue_key:String})
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
);


-- A head can recur in a PR's history; its jobs must still appear once.
CREATE OR REPLACE VIEW events.issue_ci_jobs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of
SELECT project, issue_key, repo, number, g.head_sha AS head_sha, job_id, best.1 AS run_id,
    if(best.2 = 0, NULL, toNullable(best.2)) AS run_attempt,
    best.3 AS name, best.4 AS status, best.5 AS conclusion,
    best.6 AS queued_at, best.7 AS started_at, best.8 AS completed_at,
    toUInt8(ifNull(m.marker_order > (best.10, best.9) OR m.unknown_at > best.9, false)) AS superseded,
    toUInt8(NOT did_not_run AND (best.4 != 'completed' OR best.8 IS NULL)) AS is_open,
    -- GitHub gives a job cancelled in the queue, or failed before a runner took
    -- it, a start time equal to its creation time; only the absent runner shows
    -- that it never ran.
    toUInt8(ifNull(best.4 = 'completed' AND (best.5 = 'skipped'
        OR (best.5 IN ('cancelled', 'failure') AND best.11 = '')
        OR (best.5 = 'cancelled' AND (best.7 IS NULL OR best.8 < best.7))), false)) AS did_not_run,
    toUInt8(ifNull(NOT is_open AND NOT did_not_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 < best.7, false)) AS invalid_run,
    multiIf(is_open, NULL,
        did_not_run, if(best.5 != 'skipped' AND best.6 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.6,
            dateDiff('millisecond', best.6, best.8) / 1000, NULL),
        best.6 IS NOT NULL AND best.7 IS NOT NULL AND best.7 >= best.6,
            dateDiff('millisecond', best.6, best.7) / 1000, NULL) AS observed_queue_seconds,
    multiIf(did_not_run, toNullable(toFloat64(0)),
        NOT is_open AND NOT invalid_run AND best.7 IS NOT NULL AND best.8 IS NOT NULL AND best.8 >= best.7,
            toNullable(dateDiff('millisecond', best.7, best.8) / 1000), NULL) AS observed_run_seconds,
    if(is_open, if(best.4 IN ('queued', 'waiting', 'requested', 'pending'), best.6, ifNull(best.7, best.6)), NULL) AS open_start,
    multiIf(NOT is_open, '',
        best.4 = 'completed' OR m.marker_order.1 = 4 OR p.parent_status = 'completed'
            OR (best.1 != 0 AND open_start IS NOT NULL AND rm.completed_at >= open_start)
            OR (open_start IS NOT NULL AND as_of >= open_start + INTERVAL 6 HOUR), 'end_missing',
        superseded, 'unknown',
        p.parent_status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
        'unknown') AS open_state
FROM (
    SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
        h.head_sha AS head_sha, j.job_id AS job_id,
        argMax((j.run_id, j.run_attempt, j.name, j.status, j.conclusion, j.created_at, j.started_at, j.completed_at, j.received_at, j.action_rank, j.runner_name),
            (j.action_rank, j.received_at)) AS best
    FROM events.ci_jobs_by_head AS j
    INNER JOIN (
        SELECT DISTINCT project, issue_key, repo, number, head_sha
        FROM events.pull_request_heads(project = {project:String}, issue_key = {issue_key:String})
    ) AS h ON h.repo = j.repository AND h.head_sha = j.head_sha
    WHERE (j.repository, j.head_sha) IN (
        SELECT repo, head_sha
        FROM events.pull_request_heads(project = {project:String}, issue_key = {issue_key:String})
    )
    GROUP BY project, issue_key, repo, number, head_sha, job_id
) AS g
LEFT JOIN (
    SELECT repository, object_id,
        max((toUInt8(multiIf(action = 'queued', 1, action = 'waiting', 2, action = 'in_progress', 3, action = 'completed', 4, 0)), received_at)) AS marker_order,
        maxIf(received_at, action NOT IN ('queued', 'waiting', 'in_progress', 'completed')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE project = {project:String} AND issue_key = {issue_key:String}
    )
    GROUP BY repository, object_id
) AS m ON m.repository = g.repo AND m.object_id = g.job_id
-- A job's parent is its own numbered attempt: an absent number on either side matches none.
LEFT JOIN (
    SELECT repo AS repository, head_sha, run_id, run_attempt, status AS parent_status
    FROM events.issue_ci_run_attempts(project = {project:String}, issue_key = {issue_key:String})
    WHERE run_attempt != 0
) AS p ON p.repository = g.repo AND p.head_sha = g.head_sha AND p.run_id = best.1 AND p.run_attempt = best.2
LEFT JOIN (
    SELECT repository, object_id, maxIf(received_at, action = 'completed') AS completed_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE project = {project:String} AND issue_key = {issue_key:String}
    )
    GROUP BY repository, object_id
) AS rm ON rm.repository = g.repo AND rm.object_id = best.1;

CREATE OR REPLACE VIEW events.issue_ci_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT h.project AS project, h.issue_key AS issue_key, h.repo AS repo, h.number AS number,
    h.head_sha AS head_sha, a.run_id AS run_id,
    if(a.run_attempt = 0, NULL, toNullable(a.run_attempt)) AS run_attempt,
    a.name AS name, a.status AS status, a.conclusion AS conclusion,
    if(a.run_attempt = 1, a.created_at, NULL) AS queued_at, a.run_started_at AS started_at,
    if(a.status = 'completed', a.updated_at, NULL) AS completed_at,
    toUInt8(ifNull(
        (a.action_rank < 3 AND m.completed_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 3 AND m.completed_at > a.received_at)
        OR (a.action_rank < 2 AND m.in_progress_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 2 AND m.in_progress_at > a.received_at)
        OR (a.action_rank < 1 AND m.requested_at >= ifNull(a.run_started_at, a.received_at)) OR (a.action_rank = 1 AND m.requested_at > a.received_at)
        OR m.unknown_at > a.received_at, false)) AS superseded,
    if(a.status = 'completed' AND a.run_started_at IS NOT NULL AND a.updated_at IS NOT NULL AND a.updated_at >= a.run_started_at,
        dateDiff('millisecond', a.run_started_at, a.updated_at) / 1000, NULL) AS observed_elapsed_seconds
FROM events.issue_ci_run_attempts(project = {project:String}, issue_key = {issue_key:String}) AS a
INNER JOIN (
    SELECT DISTINCT project, issue_key, repo, number, head_sha
    FROM events.pull_request_heads(project = {project:String}, issue_key = {issue_key:String})
) AS h ON h.repo = a.repo AND h.head_sha = a.head_sha
LEFT JOIN (
    SELECT repository, object_id,
        maxIf(received_at, action = 'completed') AS completed_at,
        maxIf(received_at, action = 'in_progress') AS in_progress_at,
        maxIf(received_at, action = 'requested') AS requested_at,
        maxIf(received_at, action NOT IN ('completed', 'in_progress', 'requested')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE project = {project:String} AND issue_key = {issue_key:String}
    )
    GROUP BY repository, object_id
) AS m ON m.repository = a.repo AND m.object_id = a.run_id;

-- A jobless workflow contributes elapsed time as unsplit: its timestamps do
-- not distinguish runner queue from execution. Job execution takes precedence
-- over unsplit time, and unsplit time over a simultaneous job queue. A workflow
-- attempt is jobless only when no captured job of its run can belong to it: a
-- job with the same attempt number or with none can, and any job of the run
-- can belong to an attempt without a number. An attempt without a number is
-- identified by its start.
CREATE OR REPLACE VIEW events.issue_ci_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count
FROM (
    SELECT *,
        arraySort(x -> x.1, arrayConcat(
            arrayMap(x -> (x.1, toInt64(1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.2, toInt64(-1), toInt64(0), toInt64(0)), queues),
            arrayMap(x -> (x.1, toInt64(0), toInt64(1), toInt64(0)), runs),
            arrayMap(x -> (x.2, toInt64(0), toInt64(-1), toInt64(0)), runs),
            arrayMap(x -> (x.1, toInt64(0), toInt64(0), toInt64(1)), unsplit),
            arrayMap(x -> (x.2, toInt64(0), toInt64(0), toInt64(-1)), unsplit))) AS boundaries,
        arrayCumSum(arrayMap(x -> x.2, boundaries)) AS queue_depth,
        arrayCumSum(arrayMap(x -> x.3, boundaries)) AS run_depth,
        arrayCumSum(arrayMap(x -> x.4, boundaries)) AS unsplit_depth,
        arraySum(arrayMap(i -> if(queue_depth[i] > 0 AND run_depth[i] = 0 AND unsplit_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS queue_ms,
        arraySum(arrayMap(i -> if(run_depth[i] > 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS run_ms,
        arraySum(arrayMap(i -> if(unsplit_depth[i] > 0 AND run_depth[i] = 0,
            dateDiff('millisecond', boundaries[i].1, boundaries[i + 1].1), 0),
            arrayEnumerate(arrayPopBack(boundaries)))) AS unsplit_ms
    FROM (
        SELECT project, issue_key, repo, number,
            uniqExactIf((repo, object_id), observation = 'job') AS job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run') AS run_only_count,
            uniqExactIf((repo, object_id), observation = 'job' AND NOT is_open AND NOT did_not_run) AS closed_job_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND status = 'completed' AND completed_at IS NOT NULL) AS closed_run_only_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open) AS open_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'still_running') AS still_running_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'end_missing') AS end_missing_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), is_open AND open_state = 'unknown') AS unknown_open_count,
            uniqExactIf((repo, object_id), observation = 'job' AND did_not_run) AS did_not_run_count,
            uniqExactIf((repo, object_id), observation = 'job' AND invalid_run) AS invalid_run_count,
            if(countIf(is_open AND open_start IS NOT NULL) = 0, NULL,
                minIf(open_start, is_open AND open_start IS NOT NULL)) AS open_since,
            uniqExactIf(repo, repo IN (SELECT repository FROM events.private_repositories)) AS private_repo_count,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND (NOT did_not_run OR conclusion != 'skipped') AND NOT queue_valid)) AS queue_missing_count,
            countIf(observation = 'job' AND NOT is_open AND did_not_run AND conclusion != 'skipped' AND NOT queue_valid) AS no_run_queue_missing,
            uniqExactIf((repo, observation, object_id, attempt, unknown_start), (observation = 'run' AND NOT is_open) OR (observation = 'job' AND NOT is_open AND NOT did_not_run AND NOT invalid_run AND NOT run_valid)) AS run_missing_count,
            uniqExactIf((repo, object_id, attempt, unknown_start), observation = 'run' AND NOT is_open AND NOT unsplit_valid) AS unsplit_missing_count,
            groupArrayIf((assumeNotNull(queued_at), assumeNotNull(queue_end)), queue_valid) AS queues,
            groupArrayIf((assumeNotNull(started_at), assumeNotNull(run_end)), run_valid) AS runs,
            groupArrayIf((assumeNotNull(unsplit_start), assumeNotNull(unsplit_end)), unsplit_valid) AS unsplit
        FROM (
            SELECT *,
                ifNull(started_at, queued_at) AS unsplit_start,
                if(observation = 'job' AND NOT is_open, if(did_not_run, no_run_queue_end, started_at), NULL) AS queue_end,
                if(observation = 'job' AND NOT is_open AND NOT did_not_run, completed_at, NULL) AS run_end,
                if(observation = 'run' AND status = 'completed', completed_at, NULL) AS unsplit_end,
                ifNull(observation = 'job' AND queued_at IS NOT NULL AND queue_end IS NOT NULL AND queue_end >= queued_at, false) AS queue_valid,
                ifNull(observation = 'job' AND started_at IS NOT NULL AND run_end IS NOT NULL AND run_end >= started_at, false) AS run_valid,
                ifNull(observation = 'run' AND unsplit_start IS NOT NULL AND unsplit_end IS NOT NULL AND unsplit_end >= unsplit_start, false) AS unsplit_valid
            FROM (
                SELECT * EXCEPT (job_attempts) FROM (
                    SELECT *, groupUniqArrayIf(attempt, observation = 'job') OVER (
                        PARTITION BY project, issue_key, repo, number, run_id
                    ) AS job_attempts
                    FROM (
                        SELECT project, issue_key, repo, number, 'job' AS observation, job_id AS object_id, run_id,
                            ifNull(run_attempt, toUInt32(0)) AS attempt, status, queued_at, started_at, completed_at, superseded,
                            is_open, did_not_run, invalid_run, open_start, open_state, conclusion,
                            if(did_not_run AND conclusion != 'skipped', completed_at, NULL) AS no_run_queue_end,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS unknown_start
                        FROM events.issue_ci_jobs(project = {project:String}, issue_key = {issue_key:String})
                        UNION ALL
                        SELECT project, issue_key, repo, number, 'run', run_id, run_id,
                            ifNull(run_attempt, toUInt32(0)), status, queued_at, started_at, completed_at, superseded,
                            toUInt8(completed_at IS NULL) AS is_open, toUInt8(0), toUInt8(0),
                            if(is_open, ifNull(started_at, queued_at), NULL) AS open_start,
                            multiIf(NOT is_open, '',
                                status = 'completed' OR (open_start IS NOT NULL AND now64(3, 'UTC') >= open_start + INTERVAL 35 DAY), 'end_missing',
                                superseded, 'unknown',
                                status IN ('queued', 'waiting', 'requested', 'pending', 'in_progress'), 'still_running',
                                'unknown') AS open_state, conclusion,
                            CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                            if(run_attempt IS NULL, started_at, NULL)
                        FROM events.issue_ci_runs(project = {project:String}, issue_key = {issue_key:String})
                    )
                ) WHERE observation = 'job' OR empty(job_attempts)
                    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
            )
        )
        GROUP BY GROUPING SETS ((project, issue_key, repo, number), (project, issue_key))
    )
);

CREATE OR REPLACE VIEW events.issue_ci_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (private_repo_count) FROM events.issue_ci_summary(project = {project:String}, issue_key = {issue_key:String}) WHERE repo != '';

CREATE OR REPLACE VIEW events.issue_ci_totals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (repo, number, private_repo_count) FROM events.issue_ci_summary(project = {project:String}, issue_key = {issue_key:String}) WHERE repo = '';

CREATE OR REPLACE VIEW events.pull_request_heads_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.pull_request_heads(project = {project:String}, issue_key = {issue_key:String}) WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.issue_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_jobs(project = {project:String}, issue_key = {issue_key:String}) WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.issue_ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_runs(project = {project:String}, issue_key = {issue_key:String}) WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.issue_ci_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_waits(project = {project:String}, issue_key = {issue_key:String}) WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories);

-- Do not expose a total that includes a private repository's jobs or runs.
CREATE OR REPLACE VIEW events.issue_ci_totals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (repo, number, private_repo_count)
FROM events.issue_ci_summary(project = {project:String}, issue_key = {issue_key:String})
WHERE repo = '' AND private_repo_count = 0 AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;

GRANT ON CLUSTER events SELECT ON events.pull_request_head_events, SELECT ON events.ci_jobs_by_head,
    SELECT ON events.ci_runs_by_head, SELECT ON events.pull_request_heads, SELECT ON events.issue_ci_jobs,
    SELECT ON events.issue_ci_run_attempts, SELECT ON events.issue_ci_runs, SELECT ON events.issue_ci_summary,
    SELECT ON events.issue_ci_waits, SELECT ON events.issue_ci_totals TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.pull_request_heads_public, SELECT ON events.issue_ci_jobs_public,
    SELECT ON events.issue_ci_runs_public, SELECT ON events.issue_ci_waits_public,
    SELECT ON events.issue_ci_totals_public TO legion_reader, legion_dispatch_reader;
