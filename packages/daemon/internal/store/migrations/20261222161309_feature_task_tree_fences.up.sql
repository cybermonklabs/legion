-- Fence the per-task retro records that share the tree barrier.
--
-- begin;
-- drop trigger if exists task_retros_tree_fence on task_retros;
-- drop trigger if exists task_retros_truncate_fence on task_retros;
-- delete from schema_version where version = 20261222161309;
-- commit;
set local lock_timeout = '500ms';

do $fence$
declare
  started timestamptz := clock_timestamp();
  budget interval := interval '15 seconds';
  pause real := 0.1;
begin
  loop
    begin
      create trigger task_retros_tree_fence after insert or update or delete on task_retros
        for each row execute function legion_tree_fence('tree', 'tree');
      create trigger task_retros_truncate_fence before truncate on task_retros
        for each statement execute function legion_tree_fence();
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
