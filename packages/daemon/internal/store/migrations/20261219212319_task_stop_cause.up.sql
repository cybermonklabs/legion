-- 20261219212319_task_stop_cause.up.sql — why each stopped task stopped, and which stop it is.
--
-- The workflow core holds a task for its owner's stop (workflow's taskStopped) or for the loss of
-- its step's role or model (workflow's stopLostRole, keepLostStop and stopLostRoles); its loader
-- reads the cause beside the held state (corerun/workflowcore/line.go, stopCause). A stop whose
-- cause the record does not know is a third cause, unknown, which is never read from the reason
-- text: a reason is free text, and an owner's reason can look like a lost role's.
--
-- plan_tasks.stop_cause is 'owner' or 'lost_role' where a writer of this release named the cause,
-- and null (or '') where none did. plan_tasks.stop_episode names one observed stop: every write of
-- state or stopped_reason that leaves a task stopped takes a fresh value from
-- plan_tasks_stop_episode_seq, so two stops of one task, even with the same reason, are two
-- episodes, and the controller's notice of an unknown stop is marked per episode. A writer of this
-- release takes the value itself, in the same statement as the cause, and writes it to
-- stop_cause_stamp; the trigger then makes it the episode. A write that names state or
-- stopped_reason without a fresh stamp is the release before's (its StopTask, MoveTask, or a
-- re-stop by keepLostStop of a row already stopped): the trigger clears the cause and stamp and
-- gives the row a fresh episode, so a cause is trusted only for the stop it was written with. A
-- write that leaves a task out of stopped clears all three. An INSERT that names a stamp takes it
-- as the episode; one that names an episode and no stamp keeps it (this release's CarryPlan copies
-- both); one that names neither, as the release before's PutPlan and CarryPlan, gets a fresh
-- episode and no cause. The legacy merge row held for its children (state 'held', hold_reason
-- 'children', running_kind 'merge'), which the boot converts, is an unknown stop too, with an
-- episode.
--
-- Every stop recorded before this migration has no cause the record knows, so each becomes
-- unknown with an episode of its own, and the controller is told of each once. The partial index
-- serves the controller's scan of unknown stops (record.Store.UnknownStoppedTasks), with the same
-- predicate.
--
-- Way back, with every daemon sharing this database stopped:
--
-- begin;
-- do $$ begin
--   if to_regclass('plan_tasks') is not null then
--     drop trigger if exists plan_tasks_stop_episode on plan_tasks;
--     drop trigger if exists plan_tasks_legacy_held_episode on plan_tasks;
--   end if;
-- end $$;
-- drop function if exists plan_tasks_stop_episode();
-- drop function if exists plan_tasks_legacy_held_episode();
-- drop index if exists plan_tasks_unknown_stops;
-- alter table if exists plan_tasks drop constraint if exists plan_tasks_stop_cause_check;
-- alter table if exists plan_tasks drop column if exists stop_cause, drop column if exists stop_cause_stamp,
--   drop column if exists stop_episode;
-- drop sequence if exists plan_tasks_stop_episode_seq;
-- delete from schema_version where version = 20261219212319;
-- commit;
create sequence plan_tasks_stop_episode_seq as bigint no cycle;

alter table plan_tasks
  add column stop_cause text,
  add column stop_cause_stamp bigint not null default 0,
  add column stop_episode bigint not null default 0;

update plan_tasks set stop_episode = nextval('plan_tasks_stop_episode_seq')
  where state = 'stopped' or (state = 'held' and hold_reason = 'children' and running_kind = 'merge');

alter table plan_tasks add constraint plan_tasks_stop_cause_check check (case
  when state = 'stopped' then stop_episode > 0 and case
    when stop_cause in ('owner', 'lost_role') then stop_cause_stamp = stop_episode
    else coalesce(stop_cause, '') = '' and stop_cause_stamp = 0 end
  when state = 'held' and hold_reason = 'children' and running_kind = 'merge' then
    stop_episode > 0 and coalesce(stop_cause, '') = '' and stop_cause_stamp = 0
  else coalesce(stop_cause, '') = '' and stop_cause_stamp = 0 and stop_episode = 0 end);

create function plan_tasks_stop_episode() returns trigger language plpgsql as $$
declare
  unknown_held boolean := new.state = 'held' and new.hold_reason = 'children' and new.running_kind = 'merge';
begin
  if tg_op = 'INSERT' then
    if new.state = 'stopped' and new.stop_cause_stamp > 0 then
      new.stop_episode := new.stop_cause_stamp;
    elsif (new.state = 'stopped' or unknown_held) and new.stop_episode <= 0 then
      new.stop_episode := nextval('plan_tasks_stop_episode_seq');
    end if;
  elsif new.state = 'stopped' and new.stop_cause_stamp > 0 and new.stop_cause_stamp is distinct from old.stop_cause_stamp then
    new.stop_episode := new.stop_cause_stamp;
  elsif new.state = 'stopped' or unknown_held then
    new.stop_cause := null;
    new.stop_cause_stamp := 0;
    new.stop_episode := nextval('plan_tasks_stop_episode_seq');
  else
    new.stop_cause := null;
    new.stop_cause_stamp := 0;
    new.stop_episode := 0;
  end if;
  return new;
end $$;

create trigger plan_tasks_stop_episode before insert or update of state, stopped_reason on plan_tasks
  for each row execute function plan_tasks_stop_episode();

-- A write that moves a task held for its children onto or off its merge names neither state nor
-- stopped_reason (20261201090000_run_retro_beside_merge's way back moves it to its retro): the
-- episode follows the legacy shape there, and a stopped task's cause is no business of this write.
create function plan_tasks_legacy_held_episode() returns trigger language plpgsql as $$
begin
  if new.state = 'held' and new.hold_reason = 'children' and new.running_kind = 'merge' then
    if new.stop_episode <= 0 then
      new.stop_episode := nextval('plan_tasks_stop_episode_seq');
    end if;
  elsif new.state <> 'stopped' then
    new.stop_cause := null;
    new.stop_cause_stamp := 0;
    new.stop_episode := 0;
  end if;
  return new;
end $$;

create trigger plan_tasks_legacy_held_episode before update of hold_reason, running_kind on plan_tasks
  for each row execute function plan_tasks_legacy_held_episode();

create index plan_tasks_unknown_stops on plan_tasks (issue, task, stop_episode, generation)
  where (state = 'stopped' and (coalesce(stop_cause, '') not in ('owner', 'lost_role')
      or stop_cause_stamp is distinct from stop_episode or coalesce(stop_episode, 0) <= 0))
    or (state = 'held' and hold_reason = 'children' and running_kind = 'merge');
