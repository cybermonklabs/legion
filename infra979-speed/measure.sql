-- INFRA-979 speed bar: measurement statements for the events lead's views, run as ts_team.
--
-- The bar (the operator, 2026-12-23 04:07Z, dispatch://LINUX-2194/comment/355386d7-a675-4e96-937e-097799727568):
-- one issue reads in under 100 ms; one project, or any dashboard panel over all projects, reads
-- in under 1 s; measured on production as the reader login ts_team.
--
-- HOW TO RUN
--   * POST each statement alone to https://transcripts.internal.theorem.dev/v2/ with
--     `Authorization: Bearer <Google identity token of a theorem.dev person>` (that reads as ts_team).
--   * A statement runs from its `/* infra979-speed:` line to the line before the next line that
--     holds only `;`. Send that text alone: not the `;` line, and not the `--` lines above the tag.
--   * Run the statements in file order. The `:cold` statement and the `:warm` statement of a pair
--     have the same text. Run the warm one at once after the cold one.
--   * From each answer, keep: the tag (the leading comment), FORMAT JSON's `rows` and its
--     `statistics` (`elapsed` in seconds, `rows_read`, `bytes_read`), and the response header
--     X-ClickHouse-Summary (read_rows, read_bytes, elapsed_ns, memory_usage). Also keep the
--     wall time and any error text.
--
-- WHY A LEADING COMMENT AND NOT `SETTINGS log_comment`
--   ts_team's profile is readonly 1 (theorem-labs/agent-infra origin/main 1e1b23086e,
--   transcript-store-infra/user_team.go:166). Its log_comment is set to ts_reader (user_team.go:182).
--   Only the settings that user_team.go:273-284 mark changeable_in_readonly can change:
--   max_execution_time, max_memory_usage, do_not_merge_across_partitions_select_final,
--   join_use_nulls, max_query_size, max_bytes_to_read and max_rows_to_read. So
--   `SETTINGS log_comment = ...` would be refused. Each statement starts with the comment
--   /* infra979-speed:<view>:<shape>:<cold|warm> */ instead. system.query_log keeps the comment
--   in `query`, so an admin can find the statements later with query LIKE '%/* infra979-speed:%'.
--   The heavy live reads of a whole project carry SETTINGS max_execution_time = 120. ts_team may
--   set it (1 to 900, user_team.go:274). It keeps such a read from loading production for more
--   than 2 minutes. A read stopped at 120 s (code 159, TIMEOUT_EXCEEDED) is a miss: record it.
--
-- KEYS TO REPLACE AFTER THE FINDERS ANSWER
--   The first five statements (`finder`) choose the keys. Run them first. Then replace each
--   literal that a marker comment follows:
--     'LINUX' /*@ISSUE_PROJECT*/ and 'LINUX-3996' /*@ISSUE*/  the largest issue that ts_team can read.
--         LINUX-3996 is the largest known issue (7,825 claim changes). If LINUX is not in the
--         finders' answers (it is not public, or it has no rows), use the top row of
--         finder:issues-by-state-events, then of finder:issues-by-dispatch-events.
--     'INFRA' /*@PROJECT*/  the largest project by issues in finder:projects-by-stored-issues
--         (INFRA had 82,393 timeline rows over 780 issues at 2026-12-22 21:02Z).
--   'VLX-4118' (the 2026-12-22 21:02Z baseline) and 'VLX' in the Grafana panels stay as they are.
--   A one-issue or one-project statement that answers 0 rows measured nothing: the project is not
--   public to ts_team. Replace the key and run the statement again.
--
-- The Grafana panels are from theorem-labs/agent-infra origin/main 1e1b23086e,
-- spend/grafana/linux-workflow/issue-stages.json (default range now-14d, refresh 5m). Their macros
-- are replaced by literals: the time range by now-14d..now, and ${issue_type:sqlstring} with
-- "All" selected by no issue_type filter.


-- ===========================================================================================
-- FINDERS: run once each, first. They read narrow key columns of ts_team's public views.
-- ===========================================================================================

/* infra979-speed:finder:issues-by-dispatch-events:once */
SELECT project, issue_key, count() AS dispatch_events
FROM events.dispatch_events_public
WHERE issue_key != ''
GROUP BY project, issue_key
ORDER BY dispatch_events DESC
LIMIT 10
FORMAT JSON
;

/* infra979-speed:finder:issues-by-state-events:once */
-- Drives issue_state_spans, the claim states in stage_visits and issue_intervals.
SELECT project, issue_key, count() AS state_change_events
FROM events.legion_state_events_public
WHERE kind = 'change' AND issue_key != ''
GROUP BY project, issue_key
ORDER BY state_change_events DESC
LIMIT 10
FORMAT JSON
;

/* infra979-speed:finder:issues-by-stored-segments:once */
SELECT project, issue_key, count() AS segments, max(computed_at) AS computed_at
FROM events.issue_timeline_public
GROUP BY project, issue_key
ORDER BY segments DESC
LIMIT 10
FORMAT JSON
;

/* infra979-speed:finder:projects-by-stored-issues:once */
SELECT project, uniqExact(issue_key) AS issues, count() AS segments
FROM events.issue_timeline_public
GROUP BY project
ORDER BY issues DESC
FORMAT JSON
;

/* infra979-speed:finder:projects-by-state-events:once */
SELECT project, uniqExact(issue_key) AS issues, count() AS state_change_events
FROM events.legion_state_events_public
WHERE kind = 'change' AND issue_key != ''
GROUP BY project
ORDER BY state_change_events DESC
FORMAT JSON
;


-- ===========================================================================================
-- events.issue_timeline_public: stored segments (events.issue_timeline_rows), one row per issue.
-- ===========================================================================================

/* infra979-speed:issue_timeline_public:one-issue:cold */
SELECT *
FROM events.issue_timeline_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-issue:warm */
SELECT *
FROM events.issue_timeline_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-issue-typical:cold */
SELECT *
FROM events.issue_timeline_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-issue-typical:warm */
SELECT *
FROM events.issue_timeline_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-project-figures:cold */
-- Dispatch's board figures (events.issue_segment_figures, #12195's 20261222150030) for every issue of a project.
SELECT issue_key, issue_type, kind, segment, count() AS segments, sum(minutes) AS minutes, max(open) AS open,
    max(computed_at) AS computed_at
FROM events.issue_timeline_public
WHERE project = 'INFRA' /*@PROJECT*/
GROUP BY issue_key, issue_type, kind, segment
ORDER BY issue_key, kind, segment
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-project-figures:warm */
-- Dispatch's board figures (events.issue_segment_figures, #12195's 20261222150030) for every issue of a project.
SELECT issue_key, issue_type, kind, segment, count() AS segments, sum(minutes) AS minutes, max(open) AS open,
    max(computed_at) AS computed_at
FROM events.issue_timeline_public
WHERE project = 'INFRA' /*@PROJECT*/
GROUP BY issue_key, issue_type, kind, segment
ORDER BY issue_key, kind, segment
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-project-rows:cold */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.issue_timeline_public WHERE project = 'INFRA' /*@PROJECT*/)
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:one-project-rows:warm */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.issue_timeline_public WHERE project = 'INFRA' /*@PROJECT*/)
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:all-projects-figures:cold */
-- No panel reads this today: the stored segments of every public project, by kind and segment.
SELECT project, kind, segment, count() AS segments, sum(minutes) AS minutes, countIf(open) AS open_segments
FROM events.issue_timeline_public
GROUP BY project, kind, segment
ORDER BY project, kind, segment
FORMAT JSON
;

/* infra979-speed:issue_timeline_public:all-projects-figures:warm */
-- No panel reads this today: the stored segments of every public project, by kind and segment.
SELECT project, kind, segment, count() AS segments, sum(minutes) AS minutes, countIf(open) AS open_segments
FROM events.issue_timeline_public
GROUP BY project, kind, segment
ORDER BY project, kind, segment
FORMAT JSON
;


-- ===========================================================================================
-- Readers of events.issue_timeline_rows over a project: Grafana issue-stages.json panels (VLX).
-- ===========================================================================================

/* infra979-speed:stage_stats_public:panel-9-time-in-each-stage:cold */
SELECT issue_type AS `Type`, kind AS `Kind`, segment AS `Stage or wait`, ended AS `Count`, p50_minutes AS `Median min`,
    p90_minutes AS `p90 min`, hours AS `Hours`, share AS `Share`
FROM events.stage_stats_public(issues = 'VLX-%', since = now64(3, 'UTC') - INTERVAL 14 DAY, until = now64(3, 'UTC'))
ORDER BY `Type`, `Hours` DESC
FORMAT JSON
;

/* infra979-speed:stage_stats_public:panel-9-time-in-each-stage:warm */
SELECT issue_type AS `Type`, kind AS `Kind`, segment AS `Stage or wait`, ended AS `Count`, p50_minutes AS `Median min`,
    p90_minutes AS `p90 min`, hours AS `Hours`, share AS `Share`
FROM events.stage_stats_public(issues = 'VLX-%', since = now64(3, 'UTC') - INTERVAL 14 DAY, until = now64(3, 'UTC'))
ORDER BY `Type`, `Hours` DESC
FORMAT JSON
;

/* infra979-speed:issues_finished_public:panel-8-finished-per-day:cold */
SELECT toDateTime(period_start) AS time, issue_type, finished
FROM events.issues_finished_public(issues = 'VLX-%', since = toDateTime64(toStartOfDay(now64(3, 'UTC') - INTERVAL 14 DAY), 3, 'UTC'),
    until = now64(3, 'UTC'))
WHERE period = 'day'
ORDER BY time
FORMAT JSON
;

/* infra979-speed:issues_finished_public:panel-8-finished-per-day:warm */
SELECT toDateTime(period_start) AS time, issue_type, finished
FROM events.issues_finished_public(issues = 'VLX-%', since = toDateTime64(toStartOfDay(now64(3, 'UTC') - INTERVAL 14 DAY), 3, 'UTC'),
    until = now64(3, 'UTC'))
WHERE period = 'day'
ORDER BY time
FORMAT JSON
;


-- ===========================================================================================
-- events.stage_visits_public: live, every read recomputes each issue it names.
-- ===========================================================================================

/* infra979-speed:stage_visits_public:one-issue:cold */
SELECT *
FROM events.stage_visits_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY started_at, vid
FORMAT JSON
;

/* infra979-speed:stage_visits_public:one-issue:warm */
SELECT *
FROM events.stage_visits_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY started_at, vid
FORMAT JSON
;

/* infra979-speed:stage_visits_public:one-issue-typical:cold */
SELECT *
FROM events.stage_visits_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY started_at, vid
FORMAT JSON
;

/* infra979-speed:stage_visits_public:one-issue-typical:warm */
SELECT *
FROM events.stage_visits_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY started_at, vid
FORMAT JSON
;

/* infra979-speed:stage_visits_public:one-project-rows:cold */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.stage_visits_public WHERE project = 'INFRA' /*@PROJECT*/)
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:stage_visits_public:one-project-rows:warm */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.stage_visits_public WHERE project = 'INFRA' /*@PROJECT*/)
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:stage_visits_public:panel-14-returns-by-row:cold */
SELECT return_row AS `Row`, stage AS `From stage`, count() AS `Returns`, any(return_reason) AS `Example reason`
FROM events.stage_visits_public
WHERE project = 'VLX' AND return_row != '' AND coalesce(return_at, ended_at) >= now64(3, 'UTC') - INTERVAL 14 DAY
    AND coalesce(return_at, ended_at) < now64(3, 'UTC')
GROUP BY `Row`, `From stage`
ORDER BY `Returns` DESC
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:stage_visits_public:panel-14-returns-by-row:warm */
SELECT return_row AS `Row`, stage AS `From stage`, count() AS `Returns`, any(return_reason) AS `Example reason`
FROM events.stage_visits_public
WHERE project = 'VLX' AND return_row != '' AND coalesce(return_at, ended_at) >= now64(3, 'UTC') - INTERVAL 14 DAY
    AND coalesce(return_at, ended_at) < now64(3, 'UTC')
GROUP BY `Row`, `From stage`
ORDER BY `Returns` DESC
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:stage_visits_public:all-projects-figures:cold */
-- No panel reads this today. TLINE's read of stage_visits_public as ts_team returned 5,633 rows at 2026-12-22 21:02Z.
SELECT project, count() AS visits, countIf(open) AS open_visits, sum(minutes) AS minutes
FROM events.stage_visits_public
GROUP BY project
ORDER BY project
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:stage_visits_public:all-projects-figures:warm */
-- No panel reads this today. TLINE's read of stage_visits_public as ts_team returned 5,633 rows at 2026-12-22 21:02Z.
SELECT project, count() AS visits, countIf(open) AS open_visits, sum(minutes) AS minutes
FROM events.stage_visits_public
GROUP BY project
ORDER BY project
SETTINGS max_execution_time = 120
FORMAT JSON
;


-- ===========================================================================================
-- events.issue_state_spans_public: live, every read parses the issue's state lane again.
-- ===========================================================================================

/* infra979-speed:issue_state_spans_public:one-issue:cold */
SELECT *
FROM events.issue_state_spans_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY started_at, field, role, step
FORMAT JSON
;

/* infra979-speed:issue_state_spans_public:one-issue:warm */
SELECT *
FROM events.issue_state_spans_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY started_at, field, role, step
FORMAT JSON
;

/* infra979-speed:issue_state_spans_public:one-issue-typical:cold */
SELECT *
FROM events.issue_state_spans_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY started_at, field, role, step
FORMAT JSON
;

/* infra979-speed:issue_state_spans_public:one-issue-typical:warm */
SELECT *
FROM events.issue_state_spans_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY started_at, field, role, step
FORMAT JSON
;

/* infra979-speed:issue_state_spans_public:one-project-rows:cold */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.issue_state_spans_public WHERE project = 'INFRA' /*@PROJECT*/)
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_state_spans_public:one-project-rows:warm */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.issue_state_spans_public WHERE project = 'INFRA' /*@PROJECT*/)
SETTINGS max_execution_time = 120
FORMAT JSON
;


-- ===========================================================================================
-- events.issue_intervals_public: live, every read recomputes the issue's visits, spans, waits and
-- pull requests (LINUX-3996 as admin: 1,170 rows, 718 ms, 144 MiB at 2026-12-22 20:57Z).
-- ===========================================================================================

/* infra979-speed:issue_intervals_public:one-issue:cold */
SELECT *
FROM events.issue_intervals_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_intervals_public:one-issue:warm */
SELECT *
FROM events.issue_intervals_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_intervals_public:one-issue-typical:cold */
SELECT *
FROM events.issue_intervals_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_intervals_public:one-issue-typical:warm */
SELECT *
FROM events.issue_intervals_public
WHERE project = 'VLX' AND issue_key = 'VLX-4118'
ORDER BY position
FORMAT JSON
;

/* infra979-speed:issue_intervals_public:one-project-rows:cold */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.issue_intervals_public WHERE project = 'INFRA' /*@PROJECT*/)
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_intervals_public:one-project-rows:warm */
SELECT count() AS rows, sum(cityHash64(toString(tuple(*)))) AS digest
FROM (SELECT * FROM events.issue_intervals_public WHERE project = 'INFRA' /*@PROJECT*/)
SETTINGS max_execution_time = 120
FORMAT JSON
;


-- ===========================================================================================
-- Live sources that the views above read, from the same migration, and the panels that read them.
-- They show where a live read's time goes.
-- ===========================================================================================

/* infra979-speed:person_waits_public:one-issue:cold */
SELECT *
FROM events.person_waits_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY from_at, ask_id
FORMAT JSON
;

/* infra979-speed:person_waits_public:one-issue:warm */
SELECT *
FROM events.person_waits_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY from_at, ask_id
FORMAT JSON
;

/* infra979-speed:issue_pull_requests_public:one-issue:cold */
SELECT *
FROM events.issue_pull_requests_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY repo, number
FORMAT JSON
;

/* infra979-speed:issue_pull_requests_public:one-issue:warm */
SELECT *
FROM events.issue_pull_requests_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
ORDER BY repo, number
FORMAT JSON
;

/* infra979-speed:issue_lives_public:one-issue:cold */
SELECT *
FROM events.issue_lives_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
FORMAT JSON
;

/* infra979-speed:issue_lives_public:one-issue:warm */
SELECT *
FROM events.issue_lives_public
WHERE project = 'LINUX' /*@ISSUE_PROJECT*/ AND issue_key = 'LINUX-3996' /*@ISSUE*/
FORMAT JSON
;

/* infra979-speed:issue_lives_public:panel-variable-issue-type:cold */
-- The issue_type variable of issue-stages.json and flow.json: runs at every dashboard load.
SELECT issue_type
FROM events.issue_lives_public
WHERE project = 'VLX'
GROUP BY issue_type
ORDER BY count() DESC, issue_type
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_lives_public:panel-variable-issue-type:warm */
-- The issue_type variable of issue-stages.json and flow.json: runs at every dashboard load.
SELECT issue_type
FROM events.issue_lives_public
WHERE project = 'VLX'
GROUP BY issue_type
ORDER BY count() DESC, issue_type
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_lives_public:panel-3-median-to-done:cold */
SELECT quantileExactInclusive(0.5)(dateDiff('millisecond', filed_at, assumeNotNull(done_at)) / 3600000) AS hours
FROM events.issue_lives_public
WHERE project = 'VLX' AND done_at >= now64(3, 'UTC') - INTERVAL 14 DAY AND done_at < now64(3, 'UTC')
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_lives_public:panel-3-median-to-done:warm */
SELECT quantileExactInclusive(0.5)(dateDiff('millisecond', filed_at, assumeNotNull(done_at)) / 3600000) AS hours
FROM events.issue_lives_public
WHERE project = 'VLX' AND done_at >= now64(3, 'UTC') - INTERVAL 14 DAY AND done_at < now64(3, 'UTC')
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_pull_requests_public:panel-17-merge-queue-by-repository:cold */
SELECT repo AS `Repository`, countIf(merged) AS `Merged`, sum(length(stays)) AS `Stays`,
    quantileExactInclusiveArrayOrNull(0.5)(stays) AS `Median min`, quantileExactInclusiveArrayOrNull(0.9)(stays) AS `p90 min`,
    sumArray(stays) / 60 AS `Hours`, countIf(merged AND NOT queued) AS `Missing`
FROM (
    SELECT repo, number, max(merged_at IS NOT NULL) AS merged, max(queued_at IS NOT NULL) AS queued,
        arrayMap(s -> dateDiff('millisecond', s.1, assumeNotNull(s.2)) / 60000, arrayFilter(s -> s.2 IS NOT NULL, any(queue_stays))) AS stays
    FROM events.issue_pull_requests_public
    WHERE project = 'VLX'
    GROUP BY repo, number
)
GROUP BY repo
ORDER BY `Merged` DESC
SETTINGS max_execution_time = 120
FORMAT JSON
;

/* infra979-speed:issue_pull_requests_public:panel-17-merge-queue-by-repository:warm */
SELECT repo AS `Repository`, countIf(merged) AS `Merged`, sum(length(stays)) AS `Stays`,
    quantileExactInclusiveArrayOrNull(0.5)(stays) AS `Median min`, quantileExactInclusiveArrayOrNull(0.9)(stays) AS `p90 min`,
    sumArray(stays) / 60 AS `Hours`, countIf(merged AND NOT queued) AS `Missing`
FROM (
    SELECT repo, number, max(merged_at IS NOT NULL) AS merged, max(queued_at IS NOT NULL) AS queued,
        arrayMap(s -> dateDiff('millisecond', s.1, assumeNotNull(s.2)) / 60000, arrayFilter(s -> s.2 IS NOT NULL, any(queue_stays))) AS stays
    FROM events.issue_pull_requests_public
    WHERE project = 'VLX'
    GROUP BY repo, number
)
GROUP BY repo
ORDER BY `Merged` DESC
SETTINGS max_execution_time = 120
FORMAT JSON
;
