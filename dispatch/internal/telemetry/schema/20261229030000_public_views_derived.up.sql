-- The public views over derived tables and other views take the form of the raw lanes' public views
-- (INFRA-9238, 20261227173000_public_views_prewhere).
--
-- A view that reads one table has its visibility rule in PREWHERE, with the view's other conditions after
-- it. Its WITH holds rowNumberInAllBlocks(), which no column uses: the former planner (enable_analyzer = 0)
-- does not rewrite a subquery whose WITH holds a stateful function. A view that reads a parametrised view
-- keeps the rule in WHERE, under a LIMIT that no result reaches. Its parameters already bound what it
-- reads, so the LIMIT costs little; on a view without parameters it would make each filtered read a full
-- one.
--
-- Each view returns the same columns and rows as before, but for review_rounds_public's round, which
-- numbers the reviews that the view returns.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW, which keeps the grants.

-- The first starts of projects marked public, from the snapshot that events.first_starts reads.
CREATE OR REPLACE VIEW events.first_starts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT if(throwIf(count() = 0, 'events.tree_fact_rows holds no whole snapshot: see events.tree_fact_rows_refresh in system.view_refreshes') = 0,
            toString(argMax(snapshot_id, (snapshot_at, snapshot_id))), '')
     FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows))) AS newest_id,
    (SELECT max(snapshot_at) FROM (SELECT snapshot_at, snapshot_id FROM events.tree_fact_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id)
     WHERE snapshot_id = newest_id) AS newest_at,
    rowNumberInAllBlocks() AS apart
SELECT project, issue_key, start_at AS at, start_actor_kind AS actor_kind, start_actor_id AS actor_id
FROM events.tree_fact_rows
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND snapshot_at = newest_at AND snapshot_id = newest_id AND snapshot_rows = 0 AND started AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY;

-- The edges whose issue's project and blocker's project are both marked public, from the snapshot that
-- events.issue_blocked_by_edges reads.
CREATE OR REPLACE VIEW events.issue_blocked_by_edges_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    (SELECT if(throwIf(count() = 0, 'events.issue_blocked_by_edge_rows holds no whole snapshot: see events.issue_blocked_by_edge_rows_refresh in system.view_refreshes') = 0,
            toString(argMax(snapshot_id, (snapshot_at, snapshot_id))), '')
     FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocked_by_edge_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id HAVING count() = max(snapshot_rows))) AS newest_id,
    (SELECT max(snapshot_at) FROM (SELECT snapshot_at, snapshot_id FROM events.issue_blocked_by_edge_rows WHERE snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY
         GROUP BY snapshot_at, snapshot_id)
     WHERE snapshot_id = newest_id) AS newest_at,
    rowNumberInAllBlocks() AS apart
SELECT project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, removed_by,
    source, repo, pull_request, blocker_pull_request
FROM events.issue_blocked_by_edge_rows
PREWHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects)
    AND snapshot_at = newest_at AND snapshot_id = newest_id AND snapshot_rows = 0 AND snapshot_at > now64(3, 'UTC') - INTERVAL 1 DAY;

CREATE OR REPLACE VIEW events.ci_run_requests_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH rowNumberInAllBlocks() AS apart
SELECT repository, run_id, run_attempt, min(requested_at) AS requested_at
FROM events.ci_run_requests
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories)
GROUP BY repository, run_id, run_attempt;

-- events.review_rounds over the credits that a public reader may see: the inner read is
-- events.pull_request_credits with the rule in it, so round numbers the reviews that the view returns.
CREATE OR REPLACE VIEW events.review_rounds_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, v.1 AS repo, v.2 AS number, v.3 AS review_id, toUInt32(k) AS round,
    v.4 AS reviewer, v.5 AS state, v.6 AS head, v.7 AS pr_head, v.8 AS submitted_at, v.9 AS dismissed_at,
    multiIf(v.12 != '', 'read', v.11 = 1, 'cut', 'none') AS footer_state,
    JSONExtractString(v.12, 'session') AS session,
    JSONExtractString(v.12, 'phase') AS phase,
    JSONExtractString(v.12, 'head') AS footer_head,
    toUInt32OrZero(trim(BOTH '"' FROM JSONExtractRaw(v.12, 'entry'))) AS entry,
    v.13 AS body, v.10 AS body_truncated, v.14 AS url
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.8, x.3), groupArray(CAST((repo, number, review_id, reviewer, state, head, pr_head, submitted_at, dismissed_at,
                body_truncated, legion_footer, footer, body, url),
            'Tuple(String, UInt64, UInt64, String, String, String, String, DateTime64(3, \'UTC\'), Nullable(DateTime64(3, \'UTC\')), UInt8, UInt8, String, String, String)'))) AS reviews
    FROM (
        SELECT c.project AS project, c.issue_key AS issue_key, toString(r.repository) AS repo, r.number AS number, r.review_id AS review_id,
            argMinIf(r.reviewer, r.received_at, r.action = 'submitted') AS reviewer,
            toString(argMinIf(r.state, r.received_at, r.action = 'submitted')) AS state,
            argMinIf(r.commit_id, r.received_at, r.action = 'submitted') AS head,
            argMinIf(r.head_sha, r.received_at, r.action = 'submitted') AS pr_head,
            argMinIf(ifNull(r.submitted_at, r.received_at), r.received_at, r.action = 'submitted') AS submitted_at,
            if(countIf(r.action = 'dismissed') > 0, toNullable(minIf(r.received_at, r.action = 'dismissed')), NULL) AS dismissed_at,
            argMinIf(r.body_truncated, r.received_at, r.action = 'submitted') AS body_truncated,
            argMinIf(r.legion_footer, r.received_at, r.action = 'submitted') AS legion_footer,
            argMinIf(r.footer, r.received_at, r.action = 'submitted') AS footer,
            argMinIf(r.body, r.received_at, r.action = 'submitted') AS body,
            argMinIf(r.url, r.received_at, r.action = 'submitted') AS url
        FROM events.pull_request_reviews AS r
        INNER JOIN (
            SELECT project, repo, number, argMax(to_issue, (issued_at, event_id)) AS issue_key
            FROM (
                SELECT project, repo, number, event_id,
                    argMax(issued_at, (source_rank, is_deleted)) AS issued_at,
                    argMax(to_issue, (source_rank, is_deleted)) AS to_issue,
                    argMax(is_deleted, (source_rank, is_deleted)) AS deleted
                FROM events.pull_request_credit_events
                PREWHERE project IN (SELECT project_key FROM events.public_projects)
                    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
                    AND repo NOT IN (SELECT repository FROM events.private_repositories)
                GROUP BY project, repo, number, event_id
            )
            WHERE deleted = 0
            GROUP BY project, repo, number
            HAVING startsWith(issue_key, concat(toString(project), '-'))
        ) AS c ON c.repo = r.repository AND c.number = r.number
        GROUP BY project, issue_key, repo, number, review_id
        HAVING countIf(r.action = 'submitted') > 0
    )
    GROUP BY project, issue_key
)
ARRAY JOIN reviews AS v, arrayEnumerate(reviews) AS k;

CREATE OR REPLACE VIEW events.pull_request_heads_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.pull_request_heads(project = {project:String}, issue_key = {issue_key:String})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.issue_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_jobs(project = {project:String}, issue_key = {issue_key:String})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.issue_ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_ci_runs(project = {project:String}, issue_key = {issue_key:String})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repo NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_runs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_jobs(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_ceilings_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_ceilings(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_completeness_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_completeness(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_job_times_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_job_times(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

-- default_branch and runs are scalars of the source view; materialize makes columns of them.
CREATE OR REPLACE VIEW events.repository_ci_merges_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * REPLACE (materialize(default_branch) AS default_branch, materialize(runs) AS runs)
FROM events.repository_ci_merges(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_queue_removals_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_queue_removals(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_queue_times_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_queue_times(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_r5_counts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_r5_counts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_rework_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_rework(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_rework_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_rework_summary(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_runner_minutes_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_runner_minutes(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_wait_part_ranks_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_part_ranks(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_wait_parts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_parts(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_wait_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_wait_summary(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.repository_ci_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.repository_ci_waits(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')}, required = {required:Array(String)})
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND lower({repository:String}) NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.issue_blocker_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocker_waits(issues = {issues:String})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.issue_roots_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_root_paths(issues = {issues:String}, at = {at:DateTime64(3, 'UTC')}, scope = 'public')
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.project_ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.project_ci_jobs(project = {project:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;

CREATE OR REPLACE VIEW events.project_ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.project_ci_runs(project = {project:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories)
LIMIT 18446744073709551615;
