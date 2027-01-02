-- begin;
-- alter table claims drop column unissued_process_start;
-- delete from schema_version where version = 20270102040437;
-- commit;
alter table claims add column unissued_process_start bigint not null default 0;
