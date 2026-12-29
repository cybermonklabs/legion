-- 20261211045931_issues_lingering_roots.up.sql — the indexes the reads of shown claims use.
--
-- issues_lingering_roots indexes roots whose linger may still run.
-- claims_issue_lifecycle indexes live and retired claims by issue; its hyphen predicate keeps it
-- out of live-claim reads that need the project-keyed index.
-- Each create index blocks writes to its table while it builds, in this migration's transaction
-- under the daemon's migration lock, within the migration step's own bound (internal/daemon's
-- migrationTimeout), not the boot's budget (bootTimeout).
-- Each is `if not exists`, so an operator may build both beforehand with `create index
-- concurrently` and the same definition, and the boot then skips each one that exists. An index
-- that a failed concurrent build left invalid (pg_index.indisvalid false) still exists by its name,
-- so the operator drops and builds it again before the rollout.
--
-- It carries no way back: a release before this one reads and writes claims and issues the same
-- with both indexes in place, so a rollback leaves them standing.
create index if not exists issues_lingering_roots on issues (project, linger_until)
    where linger_until is not null and key = tree;
create index if not exists claims_issue_lifecycle on claims (retired, issue collate "C", project)
    where strpos(issue, '-') > 0;
