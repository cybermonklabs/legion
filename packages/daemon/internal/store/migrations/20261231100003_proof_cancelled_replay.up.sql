-- 20261231100003_proof_cancelled_replay.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- alter table issues drop column if exists rollback_proof_cancel;
-- delete from schema_version where version = 20261231100003;
-- commit;
alter table issues add column rollback_proof_cancel bigint not null default 0;
