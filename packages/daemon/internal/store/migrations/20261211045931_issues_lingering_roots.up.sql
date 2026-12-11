-- 20261211045931_issues_lingering_roots.up.sql — the indexes the reads of shown claims use.
--
-- issues_lingering_roots indexes roots whose linger may still run.
-- claims_issue_lifecycle indexes live and retired claims by issue; its hyphen predicate keeps it
-- out of live-claim reads that need the project-keyed index.
-- Each create index blocks writes to its table while it builds, in this migration's transaction
-- under the daemon's migration lock.
--
-- It carries no way back: a release before this one reads and writes claims and issues the same
-- with both indexes in place, so a rollback leaves them standing.
create index issues_lingering_roots on issues (project, linger_until)
    where linger_until is not null and key = tree;
create index claims_issue_lifecycle on claims (retired, issue collate "C", project)
    where strpos(issue, '-') > 0;
