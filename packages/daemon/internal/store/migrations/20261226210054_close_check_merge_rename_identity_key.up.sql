-- Stop every daemon sharing this database before running the way back.
-- The old key cannot hold two distinct repository IDs for the same name pair
-- and merge. If such rows exist, the rollback transaction refuses without
-- deleting either witness.
--
-- begin;
-- alter table close_check_merge_renames
--     drop constraint close_check_merge_renames_pkey,
--     add primary key (issue, old_repo, new_repo, number, merge_sha);
-- delete from schema_version where version = 20261226210054;
-- commit;

alter table close_check_merge_renames
    drop constraint close_check_merge_renames_pkey,
    add primary key (issue, old_repo, new_repo, number, merge_sha, repository_id);
