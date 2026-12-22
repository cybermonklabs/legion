-- Restore only missing workflow obligation rows for projects with spent point keys. Existing
-- table state and clock stay unchanged. Keep this in a separate transaction after index creation:
-- a writer can hold the obligation row while inserting its core event.
--
-- Way back, with the daemons stopped:
-- begin;
-- delete from schema_version where version = 20261222073043;
-- commit;
-- The restored point high-water marks are valid prior-release state. Never delete them on rollback.

insert into core_obligation_tables (core, project, state)
select e.core, split_part(e.key, ':', 2),
  jsonb_build_object('Table', jsonb_build_object('LastEffect', max(legion_spent_point_id(e.key))))
from core_events e
where e.core = 'workflow' and legion_spent_point_id(e.key) is not null
  and not exists (select 1 from core_obligation_tables t
    where t.core = e.core and t.project = split_part(e.key, ':', 2))
group by e.core, split_part(e.key, ':', 2)
on conflict (core, project) do nothing;
