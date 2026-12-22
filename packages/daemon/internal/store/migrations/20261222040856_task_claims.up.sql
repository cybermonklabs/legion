-- The earlier daemon cannot recover a pending reservation or preserve a taken claim's agent assignment.
-- Stop the daemons before running the way back. If it refuses, keep the current release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from task_claims where state in ('pending', 'taken') and cardinality(block_ids) > 0) then
--     raise exception 'cannot roll back while a subset claim is pending or taken';
--   end if;
-- end $$;
-- drop table task_claims;
-- delete from schema_version where version = 20261222040856;
-- commit;
create table task_claims (
    operation uuid primary key,
    issue text not null,
    tree text not null,
    session text not null,
    architect text not null,
    tasks text[] not null,
    block_ids text[] not null,
    generation bigint not null,
    state text not null check (state in ('pending', 'taken', 'refused')),
    refusal_code text not null default '',
    refusal_message text not null default '',
    check (cardinality(tasks) > 0 and (cardinality(tasks) = cardinality(block_ids)
        or (state = 'taken' and cardinality(block_ids) = 0))),
    check ((state = 'refused') = (refusal_code <> ''))
);

create index task_claims_live_issue on task_claims (issue) where state in ('pending', 'taken');
