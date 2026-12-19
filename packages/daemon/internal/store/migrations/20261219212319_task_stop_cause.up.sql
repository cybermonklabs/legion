-- 20261219212319_task_stop_cause.up.sql — why each stopped task stopped.
--
-- The workflow core holds a task for two causes and no other: its owner's stop (workflow's
-- taskStopped) and the loss of its step's role or model to the deployment (workflow's
-- stopLostRole, keepLostStop and stopLostRoles); its loader reads the cause beside the held state
-- (corerun/workflowcore/line.go, stopCause). plan_tasks.stop_cause records it: 'owner' or
-- 'lost_role' on a stopped task, '' on every other.
--
-- The release before wrote a stop with its reason alone (plan_tasks.stopped_reason). A lost role's
-- or model's stop wrote the words of workflow's Walk.lostWork, and no other stop starts with them:
-- "step <n> names the role <role>, which the deployment no longer defines" and "step <n> names the
-- role <role>, whose model <model> the deployment no longer lists; <the models it lists>". The
-- owner's stop writes "task <task> of <issue> was stopped by its owner", and the stop of a failed
-- step with no step to return to "step <n> (<role>) failed and no earlier step of the type
-- implementation can take the work". The migration reads those two lost-role formats as
-- 'lost_role' and every other stop as 'owner'. An unrecognized reason is conservatively an owner
-- stop, not evidence that the deployment lost a role.
--
-- An older daemon can share this database and writes no stop_cause. PostgreSQL fires BEFORE UPDATE
-- triggers in name order, and UPDATE OF fires even for an unchanged assignment. The first trigger
-- marks an explicitly assigned cause in NEW for the second, which unwraps it without changing it,
-- including invalid values that the table must refuse. The marker is never stored. An update that
-- omits the cause is an older writer's: it clears the cause when the task leaves stopped, and reads
-- the reason when the task enters stopped or its stopped reason changes. On INSERT an omitted cause
-- and an explicit NULL are indistinguishable; both are read as an older writer's. Other explicit
-- insert values are kept and checked. A reason that merely imitates lostWork's words is not proof
-- of its origin; the backfill and older writes rely on the production writers that generated them.
--
-- Way back, with every daemon sharing this database stopped:
--
-- begin;
-- do $$ begin
--   if to_regclass('plan_tasks') is not null then
--     drop trigger if exists plan_tasks_10_explicit_stop_cause on plan_tasks;
--     drop trigger if exists plan_tasks_20_normalize_stop_cause on plan_tasks;
--   end if;
-- end $$;
-- drop function if exists plan_tasks_mark_explicit_stop_cause();
-- drop function if exists plan_tasks_normalize_stop_cause();
-- drop function if exists plan_tasks_stop_cause_of(text);
-- alter table if exists plan_tasks drop constraint if exists plan_tasks_stop_cause_check;
-- alter table if exists plan_tasks drop column if exists stop_cause;
-- delete from schema_version where version = 20261219212319;
-- commit;
create function plan_tasks_stop_cause_of(reason text) returns text language sql immutable as $$
  select case
    when reason ~ '^step [0-9]+ names the role .+, which the deployment no longer defines$'
      or reason ~ '^step [0-9]+ names the role .+, whose model .+ the deployment no longer lists; ' then 'lost_role'
    else 'owner'
  end
$$;

alter table plan_tasks add column stop_cause text;
update plan_tasks set stop_cause = case when state = 'stopped' then plan_tasks_stop_cause_of(stopped_reason) else '' end;
alter table plan_tasks alter column stop_cause set not null;

alter table plan_tasks add constraint plan_tasks_stop_cause_check
  check (stop_cause in ('', 'owner', 'lost_role') and (state = 'stopped') = (stop_cause <> ''));

create function plan_tasks_mark_explicit_stop_cause() returns trigger language plpgsql as $$
begin
  if new.stop_cause is null then
    new.stop_cause := chr(1) || '0';
  else
    new.stop_cause := chr(1) || '1' || new.stop_cause;
  end if;
  return new;
end $$;

create function plan_tasks_normalize_stop_cause() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if new.stop_cause is null then
      if new.state = 'stopped' then
        new.stop_cause := plan_tasks_stop_cause_of(new.stopped_reason);
      else
        new.stop_cause := '';
      end if;
    end if;
  elsif left(new.stop_cause, 2) = chr(1) || '0' then
    new.stop_cause := null;
  elsif left(new.stop_cause, 2) = chr(1) || '1' then
    new.stop_cause := substring(new.stop_cause from 3);
  elsif new.state <> 'stopped' then
    new.stop_cause := '';
  elsif old.state <> 'stopped' or new.stopped_reason is distinct from old.stopped_reason then
    new.stop_cause := plan_tasks_stop_cause_of(new.stopped_reason);
  end if;
  return new;
end $$;

create trigger plan_tasks_10_explicit_stop_cause before update of stop_cause on plan_tasks
  for each row execute function plan_tasks_mark_explicit_stop_cause();
create trigger plan_tasks_20_normalize_stop_cause before insert or update on plan_tasks
  for each row execute function plan_tasks_normalize_stop_cause();
