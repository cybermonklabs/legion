-- The way back of 20261222035058_tree_fence drops legion_tree_fence() with cascade, and with it the
-- fence triggers of every table. An upgrade after that runs the tree fence again, and the tree fence
-- makes the triggers of its own list of tables alone. 20261228153458_task_workflow_imports and
-- 20261228153502_task_launch_custody carry no way back, so they do not run again, and their six
-- tables keep no fence. This migration makes each of their twelve fence triggers that is missing,
-- as those two migrations make it, and changes no trigger that is there. A trigger of one of those
-- names that is not enabled, or that differs from the one its migration makes, stops this migration
-- with an error that names the trigger and gives its definition.
--
-- The way back takes off this migration's version row alone, so the next upgrade runs it again.
--
-- begin;
-- delete from schema_version where version = 20261229210226;
-- commit;
do $$
declare
  fenced text;
  wanted record;
  existing record;
begin
  for fenced in select unnest(array['task_workflow_imports', 'task_workflow_import_reports',
    'task_workflow_continuations', 'task_issue_custody', 'task_take_requests', 'task_agent_launches'])
  loop
    for wanted in select * from (values
      (fenced || '_tree_fence', 29, '\x697373756500697373756500'::bytea,
        format('create trigger %I after insert or update or delete on %I for each row execute function legion_tree_fence(%L, %L)',
          fenced || '_tree_fence', fenced, 'issue', 'issue')),
      (fenced || '_truncate_fence', 34, ''::bytea,
        format('create trigger %I before truncate on %I for each statement execute function legion_tree_fence()',
          fenced || '_truncate_fence', fenced))
    ) w(name, type, args, statement)
    loop
      select t.oid, t.tgenabled,
          t.tgtype = wanted.type and t.tgfoid = 'legion_tree_fence()'::regprocedure and t.tgargs = wanted.args
            and t.tgqual is null and t.tgattr::int2[] = '{}' and t.tgconstraint = 0
            and t.tgoldtable is null and t.tgnewtable is null as same
        into existing
        from pg_trigger t
        where t.tgrelid = fenced::regclass and t.tgname = wanted.name and not t.tgisinternal;
      if not found then
        execute wanted.statement;
      elsif not existing.same or existing.tgenabled <> 'O' then
        raise exception 'the trigger % on % is % with enabled state %, want % with enabled state O: this migration changes no trigger that is there',
          wanted.name, fenced, pg_get_triggerdef(existing.oid), existing.tgenabled, wanted.statement;
      end if;
    end loop;
  end loop;
end $$;
