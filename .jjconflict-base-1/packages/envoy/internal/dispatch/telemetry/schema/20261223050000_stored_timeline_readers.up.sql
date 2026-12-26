-- legion_reader's per-issue views read the stored rows of events.issue_timeline_rows, as
-- events.issue_timeline_public does, rather than the live rules (INFRA-979, the speed bar of
-- 2026-12-23 04:07Z: one issue in under 100 ms, one project or any panel over all projects in under
-- 1 s, as ts_team reads them). Measured on production as ts_team at 04:43-04:46Z, the live views
-- missed it at every shape: events.issue_intervals_public took 909 to 1,085 ms for one issue
-- (LINUX-3996, 102,585 rows read) and 1,742 to 1,804 ms for project INFRA (5.49 million rows);
-- events.stage_visits_public 685 to 949 ms for one issue and 1,329 to 1,517 ms for INFRA;
-- events.issue_pull_requests_public 239 to 255 ms for one issue. events.issue_timeline_public,
-- which reads the stored rows, took 29 to 39 ms for one issue and 50 to 121 ms for one project.
-- Most of a live read's time is ClickHouse's analysis and planning of the rules, about 1 to 2 s
-- of it on empty tables, which no filter reduces.
--
-- The refresh already computes events.stage_visits and events.issue_intervals for each stale
-- issue. It now also stores the issue's events.issue_state_spans and events.issue_pull_requests
-- rows, in the new columns spans and pull_requests, in the same row, so each issue's visits,
-- segments, spans and pull requests are as of one refresh. Its period (30 s) and batch (2,000
-- issues) do not change. Four public views become plain filtered reads of that row, with each
-- view's columns, types and order and its privacy rules as before, applied at the read:
--   - events.issue_intervals_public: the stored segments, as events.issue_timeline_public gives
--     them (an open segment runs to the read; a wait on a private repository's pull request keeps
--     no ref);
--   - events.issue_state_spans_public: the stored spans;
--   - events.stage_visits_public: the stored visits, an open visit's age run to the read, and the
--     check rule of 20261222150341_check_attempts (a check result of a project not marked public
--     left out of checks, a check run of such results left out whole, and next_check the next
--     comparable attempt among the public projects' results), each read at the read;
--   - events.issue_pull_requests_public: the stored pull requests, less a private repository's,
--     and none until Dispatch's first visibility snapshot.
-- So a public row is as far behind the issue's newest change as events.issue_timeline is: up to
-- 30 seconds and a refresh, longer during a burst (REFERENCE.md, "Each issue's timeline"). An open
-- visit's working, idle and starting minutes stop at the refresh's computed_at, until the issue's
-- next change. events.project_lead_times_public (20261222150030_dispatch_reads) reads
-- events.issue_pull_requests_public, so it reads the stored pull requests too. The live views stay
-- as they are: the refresh reads them, and legion_dispatch_reader may. The views keep their names,
-- so the grants of 20261222030000_issue_timeline still hold.
--
-- A row stored before this migration has spans and pull_requests empty until the refresh computes
-- its issue again: REFERENCE.md gives the one-time statement that marks every stored issue changed.
--
-- Every statement can run again over what it made: ADD COLUMN IF NOT EXISTS, a MODIFY QUERY to the
-- text it already has, CREATE OR REPLACE VIEW.

-- Each tuple holds its view's columns but project and issue_key, in the view's order, as the
-- table's other tuples do (20261222030000_issue_timeline).
ALTER TABLE events.issue_timeline_rows
    ADD COLUMN IF NOT EXISTS spans Array(Tuple(field String, role String, step String, value String,
        started_at DateTime64(3, 'UTC'), ended_at Nullable(DateTime64(3, 'UTC')))) AFTER life,
    ADD COLUMN IF NOT EXISTS pull_requests Array(Tuple(repo String, number UInt64,
        opened_at Nullable(DateTime64(3, 'UTC')), reviewed_at Nullable(DateTime64(3, 'UTC')),
        approved_at Nullable(DateTime64(3, 'UTC')), queued_at Nullable(DateTime64(3, 'UTC')),
        merged_at Nullable(DateTime64(3, 'UTC')), closed_at Nullable(DateTime64(3, 'UTC')),
        code_owner_wait_s Nullable(Float64), queue_wait_s Nullable(Float64),
        awaiting_approval_since Nullable(DateTime64(3, 'UTC')), in_queue_since Nullable(DateTime64(3, 'UTC')),
        queue_removals UInt32, queue_stays Array(Tuple(DateTime64(3, 'UTC'), Nullable(DateTime64(3, 'UTC')))))) AFTER spans;

-- The refresh of 20261222030000_issue_timeline with two more parts, one for each new column, each
-- read for the batch's issues alone, as the other parts are.
ALTER TABLE events.issue_timeline_rows_refresh MODIFY QUERY
WITH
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
    if(length(stale) > 2000, stale[2001].3, (now64(3, 'UTC') - INTERVAL 10 SECOND, '', '')) AS through
SELECT project, issue_key, groupArrayArray(visit_rows) AS visits, arraySort(x -> x.2, groupArrayArray(segment_rows)) AS segments,
    groupArrayArray(lives)[1] AS life, groupArrayArray(span_rows) AS spans, groupArrayArray(pull_request_rows) AS pull_requests,
    through, now64(3, 'UTC') AS computed_at
FROM (
    SELECT project, issue_key, groupArray(tuple(* EXCEPT (project, issue_key))) AS visit_rows, [] AS segment_rows, [] AS lives,
        [] AS span_rows, [] AS pull_request_rows
    FROM events.stage_visits
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], groupArray(tuple(* EXCEPT (project, issue_key))), [], [], []
    FROM events.issue_intervals
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [(issue_type, filed_at, done_at)], [], []
    FROM events.issue_lives
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    UNION ALL
    SELECT project, issue_key, [], [], [], groupArray(tuple(* EXCEPT (project, issue_key))), []
    FROM events.issue_state_spans
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT project, issue_key, [], [], [], [], groupArray(tuple(* EXCEPT (project, issue_key)))
    FROM events.issue_pull_requests
    WHERE (project, issue_key) IN (SELECT tupleElement(x, 1), tupleElement(x, 2) FROM (SELECT arrayJoin(batch) AS x))
    GROUP BY project, issue_key
    UNION ALL
    SELECT tupleElement(x, 1), tupleElement(x, 2), [], [], [], [], [] FROM (SELECT arrayJoin(batch) AS x)
)
GROUP BY project, issue_key
SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0;

-- The stored segments, as events.issue_timeline_public gives them, less its computed_at.
CREATE OR REPLACE VIEW events.issue_intervals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (computed_at) FROM events.issue_timeline_public;

CREATE OR REPLACE VIEW events.issue_state_spans_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.field AS field, s.role AS role, s.step AS step, s.value AS value,
    s.started_at AS started_at, s.ended_at AS ended_at
FROM events.issue_timeline_rows FINAL
ARRAY JOIN spans AS s
WHERE project IN (SELECT project_key FROM events.public_projects);

-- An open visit's age runs to the read, as events.stage_visits computes it. The check rule is
-- 20261222150341_check_attempts', read at each read, so a project made private keeps its check
-- results out of the public visits from that moment, before its issues are computed again:
-- checks, a check run's row, and next_check, which is the next comparable check attempt as
-- events.stage_visits finds it (its rule restated here), from the stored visits' results of the
-- projects public at the read, not the stored public_next_check the refresh found. Each issue's
-- arrays of the rule are computed a level below the read, one element for each visit, and the
-- visits are unnested at the read itself: unnested a level below and passed up, a visit's columns
-- took ClickHouse about 50 ms more to plan for one issue.
CREATE OR REPLACE VIEW events.stage_visits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH now64(3, 'UTC') AS as_of, (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys
SELECT project, issue_key, v.issue_type AS issue_type, v.issue_done AS issue_done, v.stage AS stage, v.visit AS visit,
    v.vid AS vid, v.started_at AS started_at, v.start_record AS start_record, v.ended_at AS ended_at,
    v.end_record AS end_record, v.open AS open, v.minutes AS minutes,
    if(v.open AND v.started_at IS NOT NULL, dateDiff('millisecond', assumeNotNull(v.started_at), as_of) / 60000, NULL) AS age_minutes,
    v.session AS session, v.sessions AS sessions, v.model AS model, v.attempt AS attempt, v.slug AS slug,
    v.exit_code AS exit_code, v.step_id AS step_id, v.result AS result, v.returned_to AS returned_to,
    v.handoff_id AS handoff_id, v.handoff_phase AS handoff_phase, v.handoff_at AS handoff_at, v.return_row AS return_row,
    v.return_number AS return_number, v.return_reason AS return_reason, v.return_at AS return_at,
    v.returned_to_stage AS returned_to_stage, v.working_source AS working_source, v.working_minutes AS working_minutes,
    v.idle_minutes AS idle_minutes, v.starting_minutes AS starting_minutes, v.wait_at AS wait_at, v.waits_for AS waits_for,
    v.handoff_ids AS handoff_ids,
    arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), v.checks) AS checks,
    -- open (the visit has not ended), no_head (it holds no public result naming a revision), none
    -- (no public attempt yet), ambiguous (two or more at the first time), or linked to the first.
    CAST(multiIf(v.ended_at IS NULL, ('open', '', NULL), empty(keys), ('no_head', '', NULL), empty(successors), ('none', '', NULL),
            length(successors) > 1 AND successors[2].at = successors[1].at, ('ambiguous', '', NULL),
            ('linked', successors[1].id, toNullable(successors[1].at))),
        'Tuple(state String, id String, at Nullable(DateTime64(3, \'UTC\')))') AS next_check
FROM (
    -- For each visit, the public results after its end that answer a check it holds a public
    -- result of, at that result's revision, oldest first.
    SELECT project, issue_key, visits, visit_keys,
        arrayMap((y, k) -> arrayFilter(c -> c.at > ifNull(y.ended_at, toDateTime64('2200-01-01 00:00:00', 3, 'UTC'))
            AND has(k, (c.check_issue, c.check, c.commit)), public_results), visits, visit_keys) AS visit_successors
    FROM (
        -- The issue's results of public projects' checks, oldest first, from every visit; and for
        -- each visit, the (check issue, check, revision) of its public results that name a revision.
        SELECT project, issue_key, visits,
            arraySort(x -> (x.at, x.id), arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]),
                arrayFlatten(arrayMap(y -> y.checks, visits)))) AS public_results,
            arrayMap(y -> arrayDistinct(arrayMap(c -> (c.check_issue, c.check, c.commit),
                arrayFilter(c -> c.commit != '' AND has(public_keys, splitByChar('-', c.check_issue)[1]), y.checks))), visits) AS visit_keys
        FROM events.issue_timeline_rows FINAL
        WHERE project IN (SELECT project_key FROM events.public_projects)
    )
)
ARRAY JOIN visits AS v, visit_keys AS keys, visit_successors AS successors
WHERE NOT startsWith(v.vid, 'check/') OR has(public_keys, splitByChar('-', v.checks[1].check_issue)[1]);

CREATE OR REPLACE VIEW events.issue_pull_requests_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, toLowCardinality(p.repo) AS repo, p.number AS number, p.opened_at AS opened_at,
    p.reviewed_at AS reviewed_at, p.approved_at AS approved_at, p.queued_at AS queued_at, p.merged_at AS merged_at,
    p.closed_at AS closed_at, p.code_owner_wait_s AS code_owner_wait_s, p.queue_wait_s AS queue_wait_s,
    p.awaiting_approval_since AS awaiting_approval_since, p.in_queue_since AS in_queue_since,
    p.queue_removals AS queue_removals, p.queue_stays AS queue_stays
FROM events.issue_timeline_rows FINAL
ARRAY JOIN pull_requests AS p
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND p.repo NOT IN (SELECT repository FROM events.private_repositories);
