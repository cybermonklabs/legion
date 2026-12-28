-- begin;
-- alter table claims drop column native_task_start_binding;
-- delete from schema_version where version = 20261228080933;
-- commit;
alter table claims add column native_task_start_binding uuid;
