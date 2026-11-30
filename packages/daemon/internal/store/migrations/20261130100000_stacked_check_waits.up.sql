-- 20261130100000_stacked_check_waits.up.sql — a closed stacked pull request can owe a
-- production check on a later merge. Index the branch the check waits on, not the
-- historical pull requests. GitHub's merge time orders the links independently of
-- webhook delivery order. Old rows have no recorded pull request merge time or check wait.
--
-- The previous daemon names its columns and ignores these. The way back drops the pull
-- request merge times and pending waits, not the issue snapshots or any check already opened.
-- It deletes unsent pr-merged-into-base notices, which the previous daemon cannot decode.
-- Run it with every daemon using the database stopped, before starting the previous release.
--
-- begin;
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'pr-merged-into-base';
-- drop index if exists pull_requests_stacked_check_wait;
-- alter table pull_requests drop column if exists stacked_check_after,
--     drop column if exists stacked_check_base, drop column if exists merged_at;
-- delete from schema_version where version = 20261130100000;
-- commit;
alter table pull_requests
    add column merged_at timestamptz,
    add column stacked_check_base text not null default '',
    add column stacked_check_after timestamptz,
    add constraint pull_requests_stacked_check_shape check (
        (stacked_check_base = '' and stacked_check_after is null) or
        (stacked_check_base <> '' and stacked_check_after is not null and state = 'merged')
    );
create index pull_requests_stacked_check_wait
    on pull_requests (lower(repo), stacked_check_base)
    where stacked_check_base <> '';
