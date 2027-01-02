-- begin;
-- alter table claims drop column infrastructure_failure;
-- delete from schema_version where version = 20270102030706;
-- commit;
alter table claims add column infrastructure_failure jsonb;
