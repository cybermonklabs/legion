-- Fence the task tables that share the tree barrier. A checkpoint keyed by allocation has
-- no issue or tree column, so a write to it takes the exclusive barrier.
--
-- begin;
-- drop trigger if exists plan_branches_one_task_tree_fence on plan_branches_one_task;
-- drop trigger if exists plan_branches_one_task_truncate_fence on plan_branches_one_task;
-- drop trigger if exists plan_task_removals_tree_fence on plan_task_removals;
-- drop trigger if exists plan_task_removals_truncate_fence on plan_task_removals;
-- drop trigger if exists task_ref_merges_tree_fence on task_ref_merges;
-- drop trigger if exists task_ref_merges_truncate_fence on task_ref_merges;
-- drop trigger if exists task_ref_starts_tree_fence on task_ref_starts;
-- drop trigger if exists task_ref_starts_truncate_fence on task_ref_starts;
-- drop trigger if exists task_retros_tree_fence on task_retros;
-- drop trigger if exists task_retros_truncate_fence on task_retros;
-- delete from schema_version where version = 20261222161309;
-- commit;
set local lock_timeout = '500ms';

do $fence$
declare
  fenced record;
  started timestamptz := clock_timestamp();
  budget interval := interval '15 seconds';
  pause real := 0.1;
begin
  loop
    begin
      for fenced in select * from (values
        ('plan_branches_one_task', 'issue', array['issue']),
        ('plan_task_removals', 'issue', array['issue']),
        ('task_ref_merges', 'issue', array['issue']),
        ('task_ref_starts', 'exclusive', '{}'),
        ('task_retros', 'tree', array['tree'])
        ) v(name, kind, columns)
      loop
        execute format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(%s)',
          fenced.name || '_tree_fence', fenced.name, (select string_agg(quote_literal(arg), ', ' order by n)
            from unnest(fenced.kind || fenced.columns) with ordinality u(arg, n)));
        execute format('create trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
          fenced.name || '_truncate_fence', fenced.name);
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
