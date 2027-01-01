-- 20270101030741_rollback_check_text_index.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- drop index issues_rollback_check_title;
-- delete from schema_version where version = 20270101030741;
-- commit;
create index issues_rollback_check_title on issues (title);
