-- begin;
-- drop table project_infrastructure_failure_runs;
-- alter table claims drop column infrastructure_failure;
-- delete from schema_version where version = 20270102030706;
-- commit;
alter table claims add column infrastructure_failure jsonb;

create table project_infrastructure_failure_runs (
    project text primary key,
    failures smallint not null check (failures between 0 and 6)
);
