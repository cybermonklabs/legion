-- 20261231080003_rollback_check_safe_index.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- drop index issues_rollback_check_handout_seq;
-- delete from schema_version where version = 20261231080003;
-- commit;
create index issues_rollback_check_handout_seq on issues (handout_seq);
