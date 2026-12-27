-- The way back of 20261222035058 drops its function and all dependent triggers.
-- Import and custody tables keep their rows and versions, so their original migrations do not run again.
-- Restore the same row and truncate fences on those tables, including on databases that already rolled forward.
-- When going back, keep the fences for a release that still uses them. A way back past 20261222035058
-- removes them with the function. Forget this migration so the next roll forward restores them again.
--
-- delete from schema_version where version = 20261226100633;
set local lock_timeout = '500ms';

do $fences$
declare
  relation text;
begin
  foreach relation in array array['task_agent_launches', 'task_issue_custody', 'task_take_requests',
      'task_workflow_import_reports', 'task_workflow_imports'] loop
    execute format('create or replace trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(''issue'', ''issue'')',
      relation || '_tree_fence', relation);
    execute format('create or replace trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
      relation || '_truncate_fence', relation);
  end loop;
end $fences$;
