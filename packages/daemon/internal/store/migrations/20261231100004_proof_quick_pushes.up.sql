-- 20261231100004_proof_quick_pushes.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- alter table issues drop column if exists rollback_proof_quick_push;
-- delete from schema_version where version = 20261231100004;
-- commit;
alter table issues add column rollback_proof_quick_push bigint not null default 1;
