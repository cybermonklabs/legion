-- The way back of 20261222035058_tree_fence drops legion_tree_fence() with cascade, and with it the
-- fence triggers of every table. An upgrade after that runs the tree fence again, and the tree fence
-- makes the triggers of its own list of tables alone. 20261228153458_task_workflow_imports and
-- 20261228153502_task_launch_custody carry no way back, so they do not run again, and their six
-- tables keep no fence. This migration makes each of their twelve fence triggers that is missing,
-- as those two migrations make it, and changes no trigger that is there. A trigger of one of those
-- names whose enabled state is not O, or that differs from the one its migration makes, stops this
-- migration with an error that names the trigger and gives its definition.
--
-- Making a trigger takes the table's ShareRowExclusive lock until the migration commits, so the
-- triggers are made in tries with a budget of 15 s from the start of the first try. Before each
-- trigger it makes, a try reads the time left: none left fails the migration with SQLSTATE 55P03,
-- and otherwise lock_timeout ends that lock wait at 500 ms or at the time left, whichever is
-- shorter. So no lock wait starts after the budget is spent or runs past it. A lock timeout rolls
-- the try back to its savepoint, which drops the triggers it made and lets every table go; with
-- time left, the next try starts after a pause that doubles from 100 ms to at most 2 s and never
-- runs past the budget.
--
-- The way back takes off this migration's version row alone, so the next upgrade runs it again.
--
-- begin;
-- delete from schema_version where version = 20261229210226;
-- commit;
do $$
declare
  budget constant interval := interval '15 seconds';
  deadline constant timestamptz := clock_timestamp() + budget;
  pause double precision := 0.1;
  remaining interval;
  fenced text;
  wanted record;
  existing record;
begin
  loop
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
                and t.tgqual is null and cardinality(t.tgattr::int2[]) = 0 and t.tgconstraint = 0
                and t.tgoldtable is null and t.tgnewtable is null as same
            into existing
            from pg_trigger t
            where t.tgrelid = fenced::regclass and t.tgname = wanted.name and not t.tgisinternal;
          if not found then
            remaining := deadline - clock_timestamp();
            if remaining <= interval '0' then
              raise exception using errcode = 'lock_not_available',
                message = format('the fence repair spent its %s budget before it could make %s', budget, wanted.name);
            end if;
            perform set_config('lock_timeout', format('%sms', least(500, ceil(extract(epoch from remaining) * 1000))::int), true);
            execute wanted.statement;
          elsif not existing.same or existing.tgenabled <> 'O' then
            raise exception 'the trigger % on % is % with enabled state %, want % with enabled state O: this migration changes no trigger that is there',
              wanted.name, fenced, pg_get_triggerdef(existing.oid), existing.tgenabled, wanted.statement;
          end if;
        end loop;
      end loop;
      return;
    exception when lock_not_available then
      remaining := deadline - clock_timestamp();
      if remaining <= interval '0' then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from remaining)));
      pause := least(pause * 2, 2);
    end;
  end loop;
end $$;
