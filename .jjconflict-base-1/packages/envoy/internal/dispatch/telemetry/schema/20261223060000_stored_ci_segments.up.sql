-- replaces: 20261223060000_stored_ci_segments.up.sql sha256:9847def14836780f71a13fbb3300e55eea97b1faec6a975c31624025cb60620d

-- CI time and each stage visit's segments are read from the stored rows of
-- events.issue_timeline_rows too, as 20261223050000_stored_timeline_readers made legion_reader's
-- other per-issue views read them (INFRA-979, the speed bar of 2026-12-23 04:07Z: one issue in under
-- 100 ms, one project or any panel over all projects in under 1 s). events.issue_ci_waits_public,
-- events.issue_ci_totals_public and events.stage_visit_segments_public were parameterized views over
-- the live CI views, a window function and three LEFT JOINs at each read: ClickHouse took 1.0 to 1.8 s
-- to analyse and plan one issue's read on empty tables, and they had no read of a project at all.
--
-- A sibling of events.issue_timeline_rows, events.issue_ci_rows, stores each issue's CI: each credited
-- pull request's CI (ci_waits), the issue's CI total (ci_total), the time its stored CI next changes
-- by the clock alone (ci_due) and the CI intervals that cut a stage visit's time (ci_claims). Its own
-- refresh computes them, every 30 seconds, for at most 250 stale issues, from set forms of the CI views
-- that take the batch (issues, an array of (project, issue_key)) where the one-issue views take one
-- issue. It reads the same log of changes (events.timeline_changes) as the timeline's refresh, from a
-- mark of its own. The CI is its own refresh because it is the heaviest part: in the timeline's
-- refresh, on a local store at the volume test's scale, it took a batch of 2,000 issues from 44-46 s
-- and 1.4 GB to 100-105 s and 2.9-3.3 GB, past the definer's 2,000,000,000 bytes; in a refresh of its
-- own, a batch of 250 took 9-10 s and 0.27-0.30 GB. The timeline's row gains segment_claims, the
-- claims on a stage visit's time that its refresh already reads (a stay in the merge queue, a closed
-- design gate, the root waiting on a person's review of a spec version), so a segment read joins the
-- issue's two stored rows by key and recomputes no rule. The three public views become plain filtered
-- reads of the stored rows, with each view's columns, types and order and its privacy rules, which
-- apply at the read; events.stage_visit_segments_public reads the issue's two rows, its timeline row
-- and its CI row, by key. Their project and issue_key parameters go: no reader but the tests and
-- REFERENCE.md named them, so a reader names the issue in its WHERE, as for the other per-issue views.
--
-- Each one-issue CI view (events.pull_request_heads, events.issue_ci_run_attempts,
-- events.issue_ci_jobs, events.issue_ci_runs, events.issue_ci_summary) reads its set form of one
-- issue, so the rules are written once; events.stage_visit_segments, which already read the stored
-- visits, reads the stored claims too. Their names, columns and grants do not change.
--
-- An insert into events.ci_jobs_by_head, events.ci_runs_by_head or events.ci_markers marks changed
-- each issue that a pull request whose head the inserted rows name is credited to, as a pull request
-- delivery already does (events.timeline_changes_github_mv). A marker that names no head marks no
-- issue. The insert reads events.pull_request_head_events by head through the projection by_head,
-- and the credits of those pull requests alone. An open CI job counts as end_missing 6 hours after
-- its open start, and an open run 35 days after, with no new event; every minute
-- events.timeline_changes_ci_due marks changed each issue whose stored ci_due has passed, so the
-- CI refresh computes it again.
--
-- An issue with no CI row yet, and a timeline row stored before this migration, give the three views
-- nothing of that issue until the refreshes compute it: REFERENCE.md gives the one-time statements
-- (the projection's build for the older parts of events.pull_request_head_events, and the mark of
-- every stored issue).
--
-- Every statement can run again over what it made: MODIFY SETTING to the value it has, ADD ...
-- IF NOT EXISTS, a MODIFY QUERY to the text it already has, CREATE ... IF NOT EXISTS, CREATE OR
-- REPLACE VIEW and a GRANT.

-- The heads by head SHA, for the inserts' marks below. An AggregatingMergeTree takes a projection
-- only with deduplicate_merge_projection_mode set; 'rebuild' builds a merged part's projection again
-- from the rows the merge keeps.
ALTER TABLE events.pull_request_head_events MODIFY SETTING deduplicate_merge_projection_mode = 'rebuild';

ALTER TABLE events.pull_request_head_events ADD PROJECTION IF NOT EXISTS by_head (SELECT * ORDER BY (repository, head_sha));

-- The CI lane's jobs and runs by their object ids, for the marks of a marker that names no head
-- (a headless marker): the views apply a marker by its repository and object id, a job's id for a
-- workflow_job marker and a run's id for a workflow_run marker, whose jobs it applies to as well.
-- Each holds the key and the head alone.
ALTER TABLE events.ci_jobs_by_head MODIFY SETTING deduplicate_merge_projection_mode = 'rebuild';

ALTER TABLE events.ci_jobs_by_head ADD PROJECTION IF NOT EXISTS by_job (SELECT repository, job_id, head_sha ORDER BY (repository, job_id));

ALTER TABLE events.ci_jobs_by_head ADD PROJECTION IF NOT EXISTS by_run (SELECT repository, run_id, head_sha ORDER BY (repository, run_id));

ALTER TABLE events.ci_runs_by_head MODIFY SETTING deduplicate_merge_projection_mode = 'rebuild';

ALTER TABLE events.ci_runs_by_head ADD PROJECTION IF NOT EXISTS by_run (SELECT repository, run_id, head_sha ORDER BY (repository, run_id));

-- The set forms. Each is its one-issue view of 20261222150033_issue_ci_wait with the issue replaced
-- by the issues of the parameter issues: the heads of each issue's credited pull requests, and the CI
-- jobs and runs on them, so a pull request credited in two of the issues counts under each.

CREATE OR REPLACE VIEW events.pull_request_heads_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number, moves[k].2 AS head_sha, moves[k].1 AS from_at,
    if(k < length(moves), toNullable(moves[k + 1].1), NULL) AS to_at
FROM (
    SELECT project, issue_key, repo, number,
        arrayFilter((x, i) -> i = 1 OR x.2 != heads[i - 1].2, heads, arrayEnumerate(heads)) AS moves
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, d.repository AS repo, d.number AS number,
            arraySort(x -> (x.1, x.2), groupArray((d.received_at, d.head_sha))) AS heads
        FROM (
            SELECT repository, number, fact_key, head_sha, CAST(min(received_at) AS DateTime64(3, 'UTC')) AS received_at
            FROM events.pull_request_head_events
            WHERE head_sha != '' AND (repository, number) IN (
                SELECT repo, number FROM events.pull_request_credits
                WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
            )
            GROUP BY repository, number, fact_key, head_sha
        ) AS d
        INNER JOIN (
            SELECT project, issue_key, repo, number FROM events.pull_request_credits
            WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
        ) AS c ON c.repo = d.repository AND c.number = d.number
        GROUP BY project, issue_key, repo, number
    )
)
ARRAY JOIN arrayEnumerate(moves) AS k;

CREATE OR REPLACE VIEW events.issue_ci_run_attempts_of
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
                    FROM events.pull_request_heads_of(issues = {issues:Array(Tuple(String, String))})
                )
                GROUP BY repository, head_sha, run_id, run_attempt, unknown_start
            )
        )
    )
    GROUP BY repo, head_sha, run_id, run_attempt, if(run_attempt = 0, unknown_start, NULL)
);

CREATE OR REPLACE VIEW events.issue_ci_jobs_of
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
        FROM events.pull_request_heads_of(issues = {issues:Array(Tuple(String, String))})
    ) AS h ON h.repo = j.repository AND h.head_sha = j.head_sha
    WHERE (j.repository, j.head_sha) IN (
        SELECT repo, head_sha
        FROM events.pull_request_heads_of(issues = {issues:Array(Tuple(String, String))})
    )
    GROUP BY project, issue_key, repo, number, head_sha, job_id
) AS g
LEFT JOIN (
    SELECT repository, object_id,
        max((toUInt8(multiIf(action = 'queued', 1, action = 'waiting', 2, action = 'in_progress', 3, action = 'completed', 4, 0)), received_at)) AS marker_order,
        maxIf(received_at, action NOT IN ('queued', 'waiting', 'in_progress', 'completed')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_job' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    )
    GROUP BY repository, object_id
) AS m ON m.repository = g.repo AND m.object_id = g.job_id
-- A job's parent is its own numbered attempt: an absent number on either side matches none.
LEFT JOIN (
    SELECT repo AS repository, head_sha, run_id, run_attempt, status AS parent_status
    FROM events.issue_ci_run_attempts_of(issues = {issues:Array(Tuple(String, String))})
    WHERE run_attempt != 0
) AS p ON p.repository = g.repo AND p.head_sha = g.head_sha AND p.run_id = best.1 AND p.run_attempt = best.2
LEFT JOIN (
    SELECT repository, object_id, maxIf(received_at, action = 'completed') AS completed_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    )
    GROUP BY repository, object_id
) AS rm ON rm.repository = g.repo AND rm.object_id = best.1;

CREATE OR REPLACE VIEW events.issue_ci_runs_of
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
FROM events.issue_ci_run_attempts_of(issues = {issues:Array(Tuple(String, String))}) AS a
INNER JOIN (
    SELECT DISTINCT project, issue_key, repo, number, head_sha
    FROM events.pull_request_heads_of(issues = {issues:Array(Tuple(String, String))})
) AS h ON h.repo = a.repo AND h.head_sha = a.head_sha
LEFT JOIN (
    SELECT repository, object_id,
        maxIf(received_at, action = 'completed') AS completed_at,
        maxIf(received_at, action = 'in_progress') AS in_progress_at,
        maxIf(received_at, action = 'requested') AS requested_at,
        maxIf(received_at, action NOT IN ('completed', 'in_progress', 'requested')) AS unknown_at
    FROM events.ci_markers WHERE event = 'workflow_run' AND repository IN (
        SELECT repo FROM events.pull_request_credits
        WHERE (project, issue_key) IN {issues:Array(Tuple(String, String))}
    )
    GROUP BY repository, object_id
) AS m ON m.repository = a.repo AND m.object_id = a.run_id;

-- Beside events.issue_ci_summary's columns: ci_due, the earliest moment an open job or run of the
-- group moves to end_missing by the clock alone, NULL where none does; and ci_claims, the intervals
-- the summary unions (a closed job's queue and execution, a completed jobless workflow attempt), which
-- cut a stage visit's time (events.stage_visit_segments).
CREATE OR REPLACE VIEW events.issue_ci_summary_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, repo, number, job_count, run_only_count, private_repo_count,
    open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count, invalid_run_count,
    if(empty(queues), if(no_run_queue_missing = 0 AND closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(queue_ms / 1000)) AS observed_queue_seconds,
    if(empty(runs), if(closed_job_count = 0 AND closed_run_only_count = 0, toNullable(toFloat64(0)), NULL), toNullable(run_ms / 1000)) AS observed_run_seconds,
    if(run_only_count = 0 OR closed_run_only_count = 0, toNullable(toFloat64(0)), if(empty(unsplit), NULL, toNullable(unsplit_ms / 1000))) AS observed_unsplit_seconds,
    if(unsplit_missing_count > 0 OR queue_ms + run_ms + unsplit_ms = 0, NULL,
        toNullable(unsplit_ms / (queue_ms + run_ms + unsplit_ms))) AS unsplit_share,
    queue_missing_count, run_missing_count, unsplit_missing_count,
    ci_due, arrayConcat(queues, runs, unsplit) AS ci_claims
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
            if(countIf(due IS NOT NULL) = 0, NULL, minIf(due, due IS NOT NULL)) AS ci_due,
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
                -- When an open observation's state moves to end_missing by the clock alone (a job 6 hours
                -- after its open start, a run 35 days after), as events.issue_ci_jobs and the run part below
                -- read now; NULL where nothing moves by the clock.
                if(is_open AND open_state != 'end_missing' AND open_start IS NOT NULL,
                    toNullable(if(observation = 'job', assumeNotNull(open_start) + INTERVAL 6 HOUR, assumeNotNull(open_start) + INTERVAL 35 DAY)), NULL) AS due,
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
                        FROM events.issue_ci_jobs_of(issues = {issues:Array(Tuple(String, String))})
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
                        FROM events.issue_ci_runs_of(issues = {issues:Array(Tuple(String, String))})
                    )
                ) WHERE observation = 'job' OR empty(job_attempts)
                    OR (attempt != 0 AND NOT has(job_attempts, attempt) AND NOT has(job_attempts, 0))
            )
        )
        GROUP BY GROUPING SETS ((project, issue_key, repo, number), (project, issue_key))
    )
);

-- Each issue's closed design gates as claims on its time, read from the state lane itself as
-- 20261222163556_stage_visit_segments read them for one issue (its comment says why), each a
-- (from, to) of the gate's hold; an issue with no designGate change has no row.
CREATE OR REPLACE VIEW events.issue_design_gate_holds_of
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end
SELECT project, issue_key,
    arrayConcat(
        arrayMap(i -> (g[i].1,
                if(arrayExists((x, j) -> j > i AND (x.5 = g[i].5 OR x.5 = ''), g, arrayEnumerate(g)),
                    arrayFirst((x, j) -> j > i AND (x.5 = g[i].5 OR x.5 = ''), g, arrayEnumerate(g)).1, no_end)),
            arrayFilter(i -> g[i].5 != '' AND g[i].6 = 'closed', arrayEnumerate(g))),
        arrayMap(i -> (g[i].1,
                if(arrayExists((x, j) -> j > i AND x.5 = '' AND x.6 != 'closed', g, arrayEnumerate(g)),
                    arrayFirst((x, j) -> j > i AND x.5 = '' AND x.6 != 'closed', g, arrayEnumerate(g)).1, no_end)),
            arrayFilter(i -> g[i].5 = '' AND g[i].6 = 'closed', arrayEnumerate(g)))) AS holds
FROM (
    SELECT project, issue_key, arraySort(x -> (x.1, x.2, x.3, x.4), groupArray((at, state_id, seq, place, step, new_text))) AS g
    FROM (
        SELECT project, issue_key, at, state_id, seq, place, JSONExtractString(change, 'step') AS step,
            if(JSONType(change, 'new') = 'String', JSONExtractString(change, 'new'), '') AS new_text
        FROM events.legion_state_events FINAL
        ARRAY JOIN JSONExtractArrayRaw(event, 'changes') AS change, arrayEnumerate(JSONExtractArrayRaw(event, 'changes')) AS place
        WHERE kind = 'change' AND (project, issue_key) IN {issues:Array(Tuple(String, String))}
            AND JSONExtractString(change, 'field') = 'designGate'
    )
    GROUP BY project, issue_key
);

-- The one-issue views, each its set form of the one issue its parameters name.
CREATE OR REPLACE VIEW events.pull_request_heads
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.pull_request_heads_of(issues = [({project:String}, {issue_key:String})]);

CREATE OR REPLACE VIEW events.issue_ci_run_attempts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_run_attempts_of(issues = [({project:String}, {issue_key:String})]);

CREATE OR REPLACE VIEW events.issue_ci_jobs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_jobs_of(issues = [({project:String}, {issue_key:String})]);

CREATE OR REPLACE VIEW events.issue_ci_runs
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_runs_of(issues = [({project:String}, {issue_key:String})]);

CREATE OR REPLACE VIEW events.issue_ci_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (ci_due, ci_claims) FROM events.issue_ci_summary_of(issues = [({project:String}, {issue_key:String})]);

-- The timeline row's claims on its stage visits' time that its refresh already reads: a claim is
-- (from, to, rank), rank 2 a stay in the merge queue, 3 a closed design gate or the root's wait on a
-- person's review of a spec version, each open one to 2200-01-01. CI's claims, rank 1, are the CI
-- row's (events.issue_ci_rows' ci_claims).
ALTER TABLE events.issue_timeline_rows
    ADD COLUMN IF NOT EXISTS segment_claims Array(Tuple(from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC'), rank UInt8)) AFTER pull_requests;

-- The refresh of 20261223050000_stored_timeline_readers with the claims: those of the spans' and the
-- pull requests' parts, which those parts already read, and one more part, the closed design gates,
-- read for the batch's issues alone. Its period and batch do not change.
ALTER TABLE events.issue_timeline_rows_refresh MODIFY QUERY
WITH
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    (SELECT max(through) FROM events.issue_timeline_rows) AS mark,
    (SELECT groupArray((p, k, first)) FROM (
        SELECT c.project AS p, c.issue_key AS k, min((c.changed_at, toString(c.project), c.issue_key)) AS first
        FROM events.timeline_changes AS c
        LEFT JOIN (
            SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_timeline_rows
            WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.timeline_changes
                WHERE changed_at >= mark.1 AND (changed_at, toString(project), issue_key) >= mark)
            GROUP BY project, issue_key
        ) AS s ON s.project = c.project AND s.issue_key = c.issue_key
        WHERE c.changed_at >= mark.1 AND (c.changed_at, toString(c.project), c.issue_key) >= mark
            AND c.changed_at > s.computed_at - INTERVAL 10 SECOND
        GROUP BY p, k
        ORDER BY first
        LIMIT 2001)
    ) AS stale,
    arraySlice(stale, 1, 2000) AS batch,
    -- The batch as the set forms' parameter takes it. A parameterized view's argument is a literal or
    -- a scalar subquery, not an expression (UNKNOWN_QUERY_PARAMETER), so this is a scalar subquery
    -- of the batch, computed once.
    (SELECT arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), batch)) AS batch_issues,
    if(length(stale) > 2000, stale[2001].3, (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
SELECT project, issue_key, groupArrayArray(visit_rows) AS visits, arraySort(x -> x.2, groupArrayArray(segment_rows)) AS segments,
    groupArrayArray(lives)[1] AS life, groupArrayArray(span_rows) AS spans, groupArrayArray(pull_request_rows) AS pull_requests,
    groupArrayArray(claim_rows) AS segment_claims, through, now64(3, 'UTC') AS computed_at
FROM (
    SELECT project, issue_key, groupArray(tuple(* EXCEPT (project, issue_key))) AS visit_rows, [] AS segment_rows, [] AS lives,
        [] AS span_rows, [] AS pull_request_rows, [] AS claim_rows
    FROM events.stage_visits
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], groupArray(tuple(* EXCEPT (project, issue_key))), [], [], [], []
    FROM events.issue_intervals
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [(issue_type, filed_at, done_at)], [], [], []
    FROM events.issue_lives
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    UNION ALL
    -- The spans, and the root's waits on a person's review of a spec version as claims (rank 3).
    SELECT project, issue_key, [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))), [],
        groupArrayIf((started_at, ifNull(ended_at, no_end), toUInt8(3)), field = 'waitingOn' AND value = 'gate')
    FROM events.issue_state_spans
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    -- The pull requests, and their stays in the merge queue as claims (rank 2).
    SELECT project, issue_key, [], [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))),
        arrayFlatten(groupArray(arrayMap(s -> (s.1, ifNull(s.2, no_end), toUInt8(2)), queue_stays)))
    FROM events.issue_pull_requests
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    -- Closed design gates as claims (rank 3).
    SELECT project, issue_key, [], [], [], [], [], arrayMap(h -> (h.1, h.2, toUInt8(3)), holds)
    FROM events.issue_design_gate_holds_of(issues = batch_issues)
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], [], [], [], [] FROM (SELECT arrayJoin(batch) AS x)
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0;

-- Each issue's CI, stored one row per issue as events.issue_timeline_rows stores its timeline (its
-- comment says why a row of arrays, why FINAL, and how the refresh's mark works). Each tuple holds its
-- view's columns but project and issue_key, in the view's order: ci_waits events.issue_ci_waits'
-- rows, ci_total events.issue_ci_totals' row (none where the issue has no CI). ci_due is when an open
-- job or run of the issue moves to end_missing by the clock alone, NULL where none does; ci_claims
-- the intervals events.issue_ci_summary unions, each a claim of rank 1 on a stage visit's time.
CREATE TABLE IF NOT EXISTS events.issue_ci_rows (
    project LowCardinality(String),
    issue_key String,
    ci_waits Array(Tuple(repo String, number UInt64, job_count UInt64, run_only_count UInt64, open_count UInt64,
        still_running_count UInt64, end_missing_count UInt64, unknown_open_count UInt64,
        open_since Nullable(DateTime64(3, 'UTC')), did_not_run_count UInt64, invalid_run_count UInt64,
        observed_queue_seconds Nullable(Float64), observed_run_seconds Nullable(Float64),
        observed_unsplit_seconds Nullable(Float64), unsplit_share Nullable(Float64),
        queue_missing_count UInt64, run_missing_count UInt64, unsplit_missing_count UInt64)),
    ci_total Array(Tuple(job_count UInt64, run_only_count UInt64, open_count UInt64, still_running_count UInt64,
        end_missing_count UInt64, unknown_open_count UInt64, open_since Nullable(DateTime64(3, 'UTC')),
        did_not_run_count UInt64, invalid_run_count UInt64, observed_queue_seconds Nullable(Float64),
        observed_run_seconds Nullable(Float64), observed_unsplit_seconds Nullable(Float64),
        unsplit_share Nullable(Float64), queue_missing_count UInt64, run_missing_count UInt64,
        unsplit_missing_count UInt64)),
    ci_due Nullable(DateTime64(3, 'UTC')),
    ci_claims Array(Tuple(from_at DateTime64(3, 'UTC'), to_at DateTime64(3, 'UTC'))),
    through Tuple(changed_at DateTime64(3, 'UTC'), project String, issue_key String),
    computed_at DateTime64(3, 'UTC'),
    PROJECTION through_max (SELECT max(through))
) ENGINE = ReplicatedReplacingMergeTree(computed_at)
ORDER BY (project, issue_key)
SETTINGS index_granularity = 256, deduplicate_merge_projection_mode = 'rebuild',
    fsync_after_insert = 1, fsync_part_directory = 1, replicated_deduplication_window = 0;

-- Every 30 seconds, the CI refresh computes again the issues whose CI row is stale, at most 250, and
-- replaces their rows, with the timeline refresh's rule and mark (20261222030000_issue_timeline) over
-- events.issue_ci_rows: a change of the log from its mark on later than 10 seconds before the issue's
-- CI row was computed, or no CI row. 250 issues keep a refresh well under its period and half its
-- definer's limit (REFERENCE.md gives the figures); about 3,400 issues take 14 refreshes, 7 minutes.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_ci_rows_refresh
REFRESH EVERY 30 SECOND APPEND TO events.issue_ci_rows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT max(through) FROM events.issue_ci_rows) AS mark,
    (SELECT groupArray((p, k, first)) FROM (
        SELECT c.project AS p, c.issue_key AS k, min((c.changed_at, toString(c.project), c.issue_key)) AS first
        FROM events.timeline_changes AS c
        LEFT JOIN (
            SELECT project, issue_key, max(computed_at) AS computed_at FROM events.issue_ci_rows
            WHERE (project, issue_key) IN (SELECT project, issue_key FROM events.timeline_changes
                WHERE changed_at >= mark.1 AND (changed_at, toString(project), issue_key) >= mark)
            GROUP BY project, issue_key
        ) AS s ON s.project = c.project AND s.issue_key = c.issue_key
        WHERE c.changed_at >= mark.1 AND (c.changed_at, toString(c.project), c.issue_key) >= mark
            AND c.changed_at > s.computed_at - INTERVAL 10 SECOND
        GROUP BY p, k
        ORDER BY first
        LIMIT 251)
    ) AS stale,
    arraySlice(stale, 1, 250) AS batch,
    (SELECT arrayMap(x -> (toString(tupleElement(x, 1)), tupleElement(x, 2)), batch)) AS batch_issues,
    if(length(stale) > 250, stale[251].3, (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
SELECT project, issue_key, groupArrayArray(wait_rows) AS ci_waits, groupArrayArray(total_rows) AS ci_total, min(due) AS ci_due,
    groupArrayArray(claim_rows) AS ci_claims, through, now64(3, 'UTC') AS computed_at
FROM (
    SELECT project, issue_key,
        groupArrayIf(tuple(repo, number, job_count, run_only_count, open_count, still_running_count, end_missing_count, unknown_open_count, open_since,
            did_not_run_count, invalid_run_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, unsplit_share, queue_missing_count, run_missing_count, unsplit_missing_count), repo != '') AS wait_rows,
        groupArrayIf(tuple(job_count, run_only_count, open_count, still_running_count, end_missing_count, unknown_open_count, open_since, did_not_run_count,
            invalid_run_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, unsplit_share, queue_missing_count, run_missing_count, unsplit_missing_count), repo = '') AS total_rows,
        minIf(ci_due, repo = '') AS due, groupArrayArrayIf(ci_claims, repo = '') AS claim_rows
    FROM events.issue_ci_summary_of(issues = batch_issues)
    GROUP BY project, issue_key
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], NULL, [] FROM (SELECT arrayJoin(batch) AS x)
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0;

-- An insert of CI jobs, runs or markers marks the issues of the pull requests whose heads it names.
-- Each reference to the view's own table is the inserted block; events.pull_request_head_events is
-- read by head through its projection by_head, and events.pull_request_credits by pull request
-- (its projection by_pull_request), so an insert reads by key alone, as the copier's inserts need.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_ci_jobs_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT c.project AS project, c.issue_key AS issue_key
FROM events.ci_jobs_by_head AS j
INNER JOIN (
    SELECT DISTINCT repository, head_sha, number FROM events.pull_request_head_events
    WHERE (repository, head_sha) IN (SELECT repository, head_sha FROM events.ci_jobs_by_head WHERE head_sha != '')
) AS h ON h.repository = j.repository AND h.head_sha = j.head_sha
INNER JOIN (
    SELECT project, repo, number, issue_key FROM events.pull_request_credits
    WHERE (repo, number) IN (SELECT repository, number FROM events.pull_request_head_events
        WHERE (repository, head_sha) IN (SELECT repository, head_sha FROM events.ci_jobs_by_head WHERE head_sha != ''))
) AS c ON c.repo = h.repository AND c.number = h.number;

CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_ci_runs_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT c.project AS project, c.issue_key AS issue_key
FROM events.ci_runs_by_head AS j
INNER JOIN (
    SELECT DISTINCT repository, head_sha, number FROM events.pull_request_head_events
    WHERE (repository, head_sha) IN (SELECT repository, head_sha FROM events.ci_runs_by_head WHERE head_sha != '')
) AS h ON h.repository = j.repository AND h.head_sha = j.head_sha
INNER JOIN (
    SELECT project, repo, number, issue_key FROM events.pull_request_credits
    WHERE (repo, number) IN (SELECT repository, number FROM events.pull_request_head_events
        WHERE (repository, head_sha) IN (SELECT repository, head_sha FROM events.ci_runs_by_head WHERE head_sha != ''))
) AS c ON c.repo = h.repository AND c.number = h.number;

-- A marker's heads: its own where it names one; else, by its object id, the head of the job a
-- workflow_job marker names, or the heads of the run a workflow_run marker names and of that run's
-- jobs. Each is read by key through the projections above; a headless marker of a job or run the
-- lane has not captured marks no issue, and that job's or run's own insert marks it later.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_ci_markers_mv TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT c.project AS project, c.issue_key AS issue_key
FROM events.ci_markers AS j
INNER JOIN events.pull_request_credits AS c ON c.repo = j.repository
WHERE (c.repo, c.number) IN (
    SELECT repository, number FROM events.pull_request_head_events
    WHERE (repository, head_sha) IN (
        SELECT repository, head_sha FROM events.ci_markers WHERE head_sha != ''
        UNION ALL
        SELECT repository, head_sha FROM events.ci_jobs_by_head
        WHERE (repository, job_id) IN (SELECT repository, object_id FROM events.ci_markers WHERE head_sha = '' AND event = 'workflow_job')
        UNION ALL
        SELECT repository, head_sha FROM events.ci_jobs_by_head
        WHERE (repository, run_id) IN (SELECT repository, object_id FROM events.ci_markers WHERE head_sha = '' AND event = 'workflow_run')
        UNION ALL
        SELECT repository, head_sha FROM events.ci_runs_by_head
        WHERE (repository, run_id) IN (SELECT repository, object_id FROM events.ci_markers WHERE head_sha = '' AND event = 'workflow_run')
    )
);

-- Every minute, each issue whose stored CI has passed its ci_due is marked changed, so the next CI
-- refresh computes it again: an open job or run counts as end_missing once its time has passed, with
-- no new event. A row the refresh has not yet computed again is marked again a minute later.
CREATE MATERIALIZED VIEW IF NOT EXISTS events.timeline_changes_ci_due
REFRESH EVERY 1 MINUTE APPEND TO events.timeline_changes
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key FROM events.issue_ci_rows FINAL WHERE ci_due <= now64(3, 'UTC');

-- Each stage visit's segments, as 20261222163556_stage_visit_segments cuts them, from the issue's
-- stored rows alone, read by key: its visits and claims from its timeline row and its CI's claims
-- from its CI row, each as its refresh last computed them. An open visit runs to now at the read, as
-- before. private_repo_count is the repositories, of a project not marked public, of the issue's
-- credited pull requests now (events.pull_request_credits, read at the read, as before) and of
-- those its two stored rows hold (the timeline row's pull requests and the CI row's), so no
-- ordering of the two refreshes shows a private repository's CI or queue time. The credits now are
-- read once for the read, those of private repositories alone (private_credits); as a join of
-- every issue's credits, they took ClickHouse about 60 ms more to plan for one issue. Each array of
-- the sweep is computed a level below what reads it, so ClickHouse analyses each once: written as
-- one level of aliases, a read of one issue took about 500 ms to plan.
CREATE OR REPLACE VIEW events.stored_visit_segments
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH ['ci', 'merge_queue', 'spec_lock', 'other'] AS kinds,
    (SELECT groupArray(repository) FROM events.private_repositories) AS private_repos,
    (SELECT groupArray((toString(project), issue_key, toString(repo))) FROM events.pull_request_credits
        WHERE repo IN (SELECT repository FROM events.private_repositories)) AS private_credits
SELECT project, issue_key, stage, visit, vid, started_at, ended_at, open, sessions, computed_at,
    kinds[k] AS segment,
    arraySum(arrayMap(r -> dateDiff('millisecond', r.1, r.2), arrayFilter(r -> r.3 = k, runs))) / 1000 AS seconds,
    dateDiff('millisecond', t0, t1) / 1000 AS visit_seconds,
    CAST(arrayMap(r -> (r.1, r.2), arrayFilter(r -> r.3 = k, runs)), 'Array(Tuple(DateTime64(3, \'UTC\'), DateTime64(3, \'UTC\')))') AS spans,
    private_repo_count
FROM (
    -- Neighbouring pieces of one rank are one run: (from, to, rank). The pieces are contiguous, so a
    -- run ends where the next run's first piece starts.
    SELECT * EXCEPT (pieces, firsts),
        arrayMap(n -> (pieces[firsts[n]].1, if(n = length(firsts), pieces[length(pieces)].2, pieces[firsts[n + 1]].1), pieces[firsts[n]].3),
            arrayEnumerate(firsts)) AS runs
    FROM (
        SELECT *, arrayFilter(j -> j = 1 OR pieces[j].3 != pieces[j - 1].3, arrayEnumerate(pieces)) AS firsts
        FROM (
            -- The pieces between neighbouring ends, each of the first rank open after its start (4,
            -- other, where none is); a piece between two ends at one instant has no length and goes.
            SELECT * EXCEPT (ends, open_ci, open_queue, open_lock),
                arrayFilter(p -> p.2 > p.1, arrayMap(i -> (ends[i].1, ends[i + 1].1,
                        toUInt8(multiIf(open_ci[i] > 0, 1, open_queue[i] > 0, 2, open_lock[i] > 0, 3, 4))),
                    range(1, length(ends)))) AS pieces
            FROM (
                SELECT *, arrayCumSum(arrayMap(b -> b.2, ends)) AS open_ci, arrayCumSum(arrayMap(b -> b.3, ends)) AS open_queue,
                    arrayCumSum(arrayMap(b -> b.4, ends)) AS open_lock
                FROM (
                    -- Each end of a claim inside the visit, with what it adds to the open claims of
                    -- ranks 1, 2 and 3, and the visit's own ends, sorted by time.
                    SELECT * EXCEPT (inside),
                        arraySort(b -> b.1, arrayConcat([(t0, toInt64(0), toInt64(0), toInt64(0)), (t1, toInt64(0), toInt64(0), toInt64(0))],
                            arrayMap(x -> (greatest(x.1, t0), toInt64(x.3 = 1), toInt64(x.3 = 2), toInt64(x.3 = 3)), inside),
                            arrayMap(x -> (least(x.2, t1), -toInt64(x.3 = 1), -toInt64(x.3 = 2), -toInt64(x.3 = 3)), inside))) AS ends
                    FROM (
                        -- Each claim inside the visit, (from, to, rank): the CI row's intervals, rank
                        -- 1, and the timeline row's claims.
                        SELECT * EXCEPT (claims), arrayFilter(x -> x.1 < t1 AND x.2 > t0, claims) AS inside
                        FROM (
                            SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at,
                                v.ended_at AS ended_at, v.open AS open, v.sessions AS sessions, computed_at, private_repo_count,
                                assumeNotNull(v.started_at) AS t0,
                                greatest(t0, ifNull(v.ended_at, now64(3, 'UTC'))) AS t1,
                                arrayConcat(arrayMap(c -> (c.from_at, c.to_at, toUInt8(1)), ci_claims), segment_claims) AS claims
                            FROM (
                                SELECT t.project AS project, t.issue_key AS issue_key, t.visits AS visits, t.segment_claims AS segment_claims,
                                    t.computed_at AS computed_at, c.ci_claims AS ci_claims,
                                    toUInt64(length(arrayDistinct(arrayConcat(
                                        arrayMap(x -> x.3, arrayFilter(x -> x.1 = t.project AND x.2 = t.issue_key, private_credits)),
                                        arrayFilter(r -> has(private_repos, r), arrayConcat(arrayMap(p -> p.repo, t.pull_requests), c.ci_repos)))))) AS private_repo_count
                                FROM events.issue_timeline_rows AS t FINAL
                                LEFT JOIN (SELECT project, issue_key, ci_claims, arrayMap(w -> w.repo, ci_waits) AS ci_repos FROM events.issue_ci_rows FINAL) AS c
                                    ON c.project = t.project AND c.issue_key = t.issue_key
                            )
                            ARRAY JOIN visits AS v
                            WHERE v.started_at IS NOT NULL
                        )
                    )
                )
            )
        )
    )
)
ARRAY JOIN arrayEnumerate(kinds) AS k;

-- Legion's own read of one issue's segments, legion_dispatch_reader's, keeps its parameters.
CREATE OR REPLACE VIEW events.stage_visit_segments
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.stored_visit_segments WHERE project = {project:String} AND issue_key = {issue_key:String};

-- legion_reader's views: plain filtered reads of the stored row, with the rules of their
-- 20261222150033_issue_ci_wait and 20261222163556_stage_visit_segments forms at the read: a public
-- project's rows once Dispatch's first visibility snapshot says which repositories are private; no
-- pull request of a private repository; no total, and no visit segments, of an issue with one.
CREATE OR REPLACE VIEW events.stage_visit_segments_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (private_repo_count)
FROM events.stored_visit_segments
WHERE private_repo_count = 0 AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;

CREATE OR REPLACE VIEW events.issue_ci_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, toLowCardinality(w.repo) AS repo, w.number AS number, w.job_count AS job_count, w.run_only_count AS run_only_count, w.open_count AS open_count,
    w.still_running_count AS still_running_count, w.end_missing_count AS end_missing_count, w.unknown_open_count AS unknown_open_count, w.open_since AS open_since,
    w.did_not_run_count AS did_not_run_count, w.invalid_run_count AS invalid_run_count, w.observed_queue_seconds AS observed_queue_seconds, w.observed_run_seconds AS observed_run_seconds,
    w.observed_unsplit_seconds AS observed_unsplit_seconds, w.unsplit_share AS unsplit_share, w.queue_missing_count AS queue_missing_count, w.run_missing_count AS run_missing_count, w.unsplit_missing_count AS unsplit_missing_count
FROM events.issue_ci_rows FINAL
ARRAY JOIN ci_waits AS w
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND w.repo NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.issue_ci_totals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH (SELECT groupArray(repository) FROM events.private_repositories) AS private_repos
SELECT project, issue_key, t.job_count AS job_count, t.run_only_count AS run_only_count, t.open_count AS open_count, t.still_running_count AS still_running_count,
    t.end_missing_count AS end_missing_count, t.unknown_open_count AS unknown_open_count, t.open_since AS open_since, t.did_not_run_count AS did_not_run_count,
    t.invalid_run_count AS invalid_run_count, t.observed_queue_seconds AS observed_queue_seconds, t.observed_run_seconds AS observed_run_seconds, t.observed_unsplit_seconds AS observed_unsplit_seconds,
    t.unsplit_share AS unsplit_share, t.queue_missing_count AS queue_missing_count, t.run_missing_count AS run_missing_count, t.unsplit_missing_count AS unsplit_missing_count
FROM events.issue_ci_rows FINAL
ARRAY JOIN ci_total AS t
WHERE NOT hasAny(arrayMap(w -> w.repo, ci_waits), private_repos)
    AND project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0;

-- legion_dispatch_reader reads the new views, as it reads every view of the timeline; legion_reader
-- reads none of them, and the three public views above keep their grants by name.
GRANT ON CLUSTER events SELECT ON events.pull_request_heads_of, SELECT ON events.issue_ci_run_attempts_of,
    SELECT ON events.issue_ci_jobs_of, SELECT ON events.issue_ci_runs_of, SELECT ON events.issue_ci_summary_of,
    SELECT ON events.issue_design_gate_holds_of, SELECT ON events.stored_visit_segments, SELECT ON events.issue_ci_rows
    TO legion_dispatch_reader;
