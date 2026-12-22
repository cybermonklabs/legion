-- An earlier daemon cannot complete or preserve the manager assigned by a binding.
-- Stop the daemons before running this way back. If it refuses, keep the current release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from take_ins where kind = 'sub_workflow') then
--     raise exception 'cannot roll back while a sub-workflow take-in is recorded';
--   end if;
-- end $$;
-- alter table take_ins drop constraint take_ins_kind_check,
--   add constraint take_ins_kind_check check (kind in ('take_in', 'takeover'));
-- alter table take_ins drop column sub_workflow_send_generation;
-- update outbox o set payload = jsonb_set(payload, '{tasks}', (
--   select jsonb_agg(task - 'owner' - 'part_of' - 'issue' - 'view' order by position)
--   from jsonb_array_elements(o.payload->'tasks') with ordinality as t(task, position)
-- )) where kind = 'plan_record' and jsonb_typeof(payload->'tasks') = 'array' and jsonb_array_length(payload->'tasks') > 0;
-- delete from schema_version where version = 20261222074316;
-- commit;
alter table take_ins drop constraint take_ins_kind_check,
    add constraint take_ins_kind_check check (kind in ('take_in', 'takeover', 'sub_workflow')),
    add column sub_workflow_send_generation bigint check (sub_workflow_send_generation >= 0);
