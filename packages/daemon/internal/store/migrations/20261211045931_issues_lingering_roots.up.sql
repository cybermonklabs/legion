-- Index roots whose linger may still be active and live claims by issue prefix.
-- A rollback may leave the indexes in place; to remove them, drop both indexes
-- and delete version 20261211045931 from schema_version before restarting.
create index if not exists issues_lingering_roots on issues (project, linger_until)
    where linger_until is not null and key = tree;
-- A prefix read always names a hyphen; the predicate keeps the index out of
-- other live-claim reads that need the project-keyed index.
create index if not exists claims_live_issue_prefix on claims (issue collate "C")
    where not retired and strpos(issue, '-') > 0;
