-- Stop every daemon sharing this database before running the way back.
-- The table is additive; earlier releases do not read it. Dropping it forgets
-- the confirmed alternate names of specific merges, not the merges or receipts.
--
-- begin;
-- drop table close_check_merge_renames;
-- delete from schema_version where version = 20261228072151;
-- commit;

create table close_check_merge_renames (
    issue text not null references issues(key) on delete cascade,
    old_repo text not null,
    new_repo text not null,
    number integer not null,
    merge_sha text not null,
    primary key (issue, old_repo, new_repo, number, merge_sha)
);
create trigger close_check_merge_renames_tree_fence after insert or update or delete on close_check_merge_renames
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger close_check_merge_renames_truncate_fence before truncate on close_check_merge_renames
    for each statement execute function legion_tree_fence();
