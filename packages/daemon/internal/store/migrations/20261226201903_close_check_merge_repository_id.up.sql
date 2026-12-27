-- Stop every daemon sharing this database before running the way back.
--
-- begin;
-- alter table close_check_merge_renames drop column repository_id;
-- delete from schema_version where version = 20261226201903;
-- commit;

-- Zero means the transfer was recorded without a GitHub repository ID. The
-- daemon cannot use those rows to match a check across repository names.
alter table close_check_merge_renames
    add column repository_id bigint not null default 0 check (repository_id >= 0);
