-- 20261231100002_proof_draft_ready.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- alter table issues drop column if exists rollback_proof_draft;
-- delete from schema_version where version = 20261231100002;
-- commit;
alter table issues add column rollback_proof_draft bigint not null default 0;
