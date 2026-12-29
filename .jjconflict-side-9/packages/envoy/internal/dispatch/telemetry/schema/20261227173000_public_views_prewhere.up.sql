-- The public views of the raw lanes apply their visibility rule in PREWHERE (INFRA-979).
--
-- Each of these views read its table with the visibility rule in WHERE. ClickHouse 26.8 keeps column
-- statistics by default and, with them, moves conditions into PREWHERE ordered by how many rows it
-- expects each to reject. A reader's condition on the view is pushed into the view's query, so it
-- joined the view's own conditions in one PREWHERE, and a reader's condition that seemed more
-- selective ran on every row first: a filter that fails on a value, such as a cast of payload, printed
-- a hidden row's value in its error, and a throwIf on a hidden key threw. An explicit PREWHERE is left
-- in place and nothing else is moved into it, so the visibility rule now runs on every row before any
-- condition of the reader's, and each view still reads nothing while no snapshot is stored. Only the
-- WHERE keyword changes: the columns, the rule and the rows each view returns are the same.

CREATE OR REPLACE VIEW events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.github_deliveries
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND named_repository != ''
    AND named_repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events
PREWHERE project_key IN (SELECT project_key FROM events.public_projects)
    AND (type NOT IN ('result.recorded', 'result.retracted') OR JSONExtractString(payload, 'issue') = ''
        OR splitByChar('-', JSONExtractString(payload, 'issue'))[1] IN (SELECT project_key FROM events.public_projects));

CREATE OR REPLACE VIEW events.dispatch_records_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_records
PREWHERE project_key IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.legion_state_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.legion_state_events
PREWHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.legion_worker_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.legion_worker_events
PREWHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.envoy_delivery_ends_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.envoy_delivery_ends
PREWHERE project_key = '' OR project_key IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.ci_jobs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_jobs
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.ci_runs_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_runs
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);

CREATE OR REPLACE VIEW events.ci_markers_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.ci_markers
PREWHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND repository NOT IN (SELECT repository FROM events.private_repositories);
