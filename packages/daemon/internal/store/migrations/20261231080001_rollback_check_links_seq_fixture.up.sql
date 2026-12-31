-- 20261231080001_rollback_check_links_seq_fixture.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- alter table issues drop column links_seq;
-- delete from schema_version where version = 20261231080001;
-- commit;
alter table issues add column links_seq bigint not null default 0 check (links_seq > 0);
