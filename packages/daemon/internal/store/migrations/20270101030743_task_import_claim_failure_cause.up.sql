-- The staged source of a task workflow import keeps, for each claim of its issue, the cause the
-- release before recorded when it failed that claim (claims.failure_cause). The capture of
-- 20261228153458_task_workflow_imports kept the claim's state, not why it failed, and the import
-- tells a claim whose launch failed at each try (launch_refused, never_registered), which goes on
-- in its kept session, from one that failed after a turn. Only a source whose payload the import
-- has not frozen yet takes the cause, so a payload kept for Dispatch stays the one its source gives,
-- and every continuation source takes it alike, as the recovery view compares them; a claim the
-- table no longer holds takes none.
--
-- An older daemon reads the staged source without the key. Run the way back before starting it.
--
-- begin;
-- update task_workflow_imports set legacy = jsonb_set(legacy, '{claims}', (select coalesce(jsonb_agg(e - 'failure_cause' order by o), '[]'::jsonb)
--   from jsonb_array_elements(legacy->'claims') with ordinality x(e, o))) where jsonb_typeof(legacy->'claims') = 'array';
-- update task_workflow_continuations set legacy = jsonb_set(legacy, '{claims}', (select coalesce(jsonb_agg(e - 'failure_cause' order by o), '[]'::jsonb)
--   from jsonb_array_elements(legacy->'claims') with ordinality x(e, o))) where jsonb_typeof(legacy->'claims') = 'array';
-- delete from schema_version where version = 20270101030743;
-- commit;
update task_workflow_imports m set legacy = jsonb_set(m.legacy, '{claims}', (
  select coalesce(jsonb_agg(case when c.token is null then x.e else x.e || jsonb_build_object('failure_cause', c.failure_cause) end
    order by x.o), '[]'::jsonb)
  from jsonb_array_elements(m.legacy->'claims') with ordinality x(e, o)
  left join claims c on c.token = x.e->>'token'))
where m.imported_at is null and m.payload is null and jsonb_typeof(m.legacy->'claims') = 'array';

update task_workflow_continuations k set legacy = jsonb_set(k.legacy, '{claims}', (
  select coalesce(jsonb_agg(case when c.token is null then x.e else x.e || jsonb_build_object('failure_cause', c.failure_cause) end
    order by x.o), '[]'::jsonb)
  from jsonb_array_elements(k.legacy->'claims') with ordinality x(e, o)
  left join claims c on c.token = x.e->>'token'))
where jsonb_typeof(k.legacy->'claims') = 'array';
