-- begin;
-- do $$
-- declare
--   kept text;
-- begin
--   foreach kept in array array['daemon_task_writes_removed', 'task_branch_rows_removed'] loop
--     if to_regclass(kept) is not null then
--       execute format('drop trigger if exists %I on %I', kept || '_tree_fence', kept);
--       execute format('drop trigger if exists %I on %I', kept || '_truncate_fence', kept);
--     end if;
--   end loop;
-- end $$;
-- delete from schema_version where version = 20261226095200;
-- commit;
do $$
declare
  kept text;
begin
  foreach kept in array array['daemon_task_writes_removed', 'task_branch_rows_removed'] loop
    if to_regclass(kept) is not null then
      execute format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(%L)',
        kept || '_tree_fence', kept, 'exclusive');
      execute format('create trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
        kept || '_truncate_fence', kept);
    end if;
  end loop;
end $$;
