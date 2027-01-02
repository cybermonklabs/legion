-- 20270102020259_task_fence_triggers.up.sql — the fence triggers of the task workflow tables, made where they are missing.
--
-- 20261228153458_task_workflow_imports and 20261228153502_task_launch_custody carry no way back, so a
-- rollback keeps them recorded with their six tables, and a roll forward does not apply them again.
-- The way back of 20261222035058_tree_fence drops legion_tree_fence() with cascade, and with it the
-- fence triggers of these tables. This migration makes each of the twelvE that is missing, as those
-- two migrations make them. Its way back deletes only its version row, so a rollback below it leaves
-- it unrecorded, and each roll forward that reaches it applies it again, also one that passes through
-- a release in between, and on a store that an earlier release rolled forward without it.
--
-- It makes the triggers in tries, as 20261222035058_tree_fence does: lock_timeout ends one lock wait
-- at 500 ms, the try rolls back to its savepoint, and the next try starts after a pause that doubles
-- from 100 ms to at most 2 s. A lock timeout at or after 15 s fails the migration with SQLSTATE 55P03,
-- and the daemon's restart retries the boot.
--
-- begin;
-- delete from schema_version where version = 20270102020259;
-- commit;
set local lock_timeout = '500ms';

do $fence$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
  fenced text;
begin
  loop
    begin
      foreach fenced in array array['task_workflow_imports', 'task_workflow_import_reports', 'task_workflow_continuations',
        'task_issue_custody', 'task_take_requests', 'task_agent_launches']
      loop
        if not exists (select from pg_trigger where tgrelid = fenced::regclass and tgname = fenced || '_tree_fence') then
          execute format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(%L, %L)',
            fenced || '_tree_fence', fenced, 'issue', 'issue');
        end if;
        if not exists (select from pg_trigger where tgrelid = fenced::regclass and tgname = fenced || '_truncate_fence') then
          execute format('create trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
            fenced || '_truncate_fence', fenced);
        end if;
      end loop;
      return;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
end $fence$;
