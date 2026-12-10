20261209072212_children_wait_owner names the one task whose start an issue's wait on its open children holds, and lets that wait stand while another task of the issue runs.

## Rolling back the owner of a wait on open children

Stop every daemon that uses the database.
Follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), running each way back only where recorded and absent from the destination release.
Run `20261210084214_legacy_reviewer_runs` before this one, then `20261208231848_step_run_waits`, `20261207052831_step_runs` and the remaining migrations of this release before any older-release way back.

The block checks every wait on open children before it changes anything.
The release before reads a wait only for an issue in awaiting_children with no hold, whose generation holds one task.
So each wait must stand in awaiting_children with no held_from, and its issue's generation must hold exactly one task, finished tasks counted, which is the wait's owner.
A wait beside another task's work, and a wait of a plan of several tasks whose other tasks have already finished, fail that check.
The block then stops, names the issue, and changes nothing.

With this release running, resolve each issue it names in one of three ways, then run the block again:

- Let the issue's open children finish, so the admission pass returns the owner to its start and clears the wait.

- While another task of the issue runs, let its architect stop the owner of the wait (`stop_task`), which clears the wait and starts no other task.

- Take the issue out of the workflow with a person's Dispatch status, such as backlog, which its project's daemon writes done.

A store that passes gets back the check that 20261114232555_awaiting_children wrote, loses `issues.children_wait_owner` and this migration's version row, and keeps every wait whole.
A roll forward names each owner again from the one task of its generation; it copies nothing of the start, the task text or the reason.
The block can run twice before a roll forward with no error.

Run the block with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`:

```sql
begin;
do $$
declare
  found_issue text;
  found_generation bigint;
  found_phase text;
  found_tasks bigint;
begin
  if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'issues'
      and column_name = 'children_wait_owner') then
    select i.key, i.generation, i.phase, (select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation)
      into found_issue, found_generation, found_phase, found_tasks
      from issues i
      where i.children_wait_start is not null
        and (i.phase <> 'awaiting_children' or i.held_from is not null
          or (select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation) <> 1
          or not exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
            and t.task = i.children_wait_owner))
      order by i.key limit 1;
    if found then
      raise exception 'issue % at generation % waits on its open Dispatch children in %, with % tasks at that generation, and the release before reads a wait only in awaiting_children for its one task: let its open children finish, stop the owner of its wait while another task runs, or take the issue out of the workflow, then run this way back again',
        found_issue, found_generation, found_phase, found_tasks;
    end if;
  end if;
end
$$;
alter table issues drop constraint if exists issues_children_wait_shape;
alter table issues add constraint issues_children_wait_shape check (
  case when phase = 'awaiting_children'
    then children_wait_start is not null and children_wait_task is not null
      and children_wait_reason is not null and children_wait_since is not null
      and held_from is null
    else children_wait_start is null and children_wait_task is null
      and children_wait_reason is null and children_wait_since is null
      and children_wait_children is null
  end);
alter table issues drop column if exists children_wait_owner;
delete from schema_version where version = 20261209072212;
commit;
```
