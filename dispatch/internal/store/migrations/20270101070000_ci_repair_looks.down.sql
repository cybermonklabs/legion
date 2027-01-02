-- The release before this one never reads the table, so its rows mean nothing to it.
create or replace function ci_evidence_repository_id(p_repo text) returns bigint language sql stable as $$
    select repository_id from ci_check_runs where lower(repo) = lower(p_repo) and repository_id <> 0
    order by lower(repo), head_sha limit 1
$$;
drop table ci_repair_looks;
delete from schema_migrations where version = 20270101070000;
