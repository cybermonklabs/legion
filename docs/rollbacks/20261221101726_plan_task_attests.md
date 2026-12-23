# Rolling back explicit task attestations

Pause routine plan registrations before rollback, and resume them only when every daemon again runs the release that reads `attests`.
While draining plans, register only replacements whose testing and review steps attest the same tasks on both releases.
Keep the current daemons running on the database while you drain the plans that block rollback.

The migration saves the older release's targets for plans already in the database so that an upgrade does not change what their steps attest.
A task with an implementation step attests its own work on both releases.
A null list on the current release attests no other task.
The current release keeps only stored entries that name tasks with an implementation step in the same plan.
The earlier release gives an implementing task no other targets.
For other tasks, it walks `needs` through tasks with no implementation step and takes the first implementing tasks it reaches.

Use [the daemon's database connection](../kubernetes/reaching-the-daemons-database-by-hand.md) to list plans with different targets on the two releases and active attempts with a frozen list that differs from the current plan.
The rows marked `blocks_rollback` are the plans a run is still using or can take on its first step, and the active attempts the rollback would change.
The comparison ignores the order of the targets.

```sql
select distinct selected.issue, selected.generation,
  (
    (
      exists (select 1 from issues i where i.key = selected.issue and i.generation = selected.generation)
      and exists (
        select 1 from plan_tasks unfinished
        where unfinished.issue = selected.issue and unfinished.generation = selected.generation
          and unfinished.state not in ('done', 'left')
      )
    )
    or (selected.generation = 0 and not exists (
      select 1 from issue_plans zero
      join issue_plans later on later.issue = zero.issue and later.generation > 0
        and later.given_at >= zero.given_at
      where zero.issue = selected.issue and zero.generation = 0
        and zero.version = (select max(version) from issue_plans v where v.issue = zero.issue and v.generation = 0)
    ))
    or exists (
      select 1 from issues i
      where i.key = selected.issue and i.phase in ('admitted', 'awaiting_person')
    )
  ) as blocks_rollback
from plan_tasks selected
where array(
    select named.task
    from unnest(coalesce(selected.attests, '{}')) named(task)
    where named.task <> selected.task and exists (
      select 1 from plan_steps s
      where s.issue = selected.issue and s.generation = selected.generation
        and s.task = named.task and s.type = 'implementation'
    )
    order by named.task
  ) <> case when exists (
    select 1 from plan_steps s
    where s.issue = selected.issue and s.generation = selected.generation
      and s.task = selected.task and s.type = 'implementation'
  ) then '{}'::text[] else array(
    with recursive reachable(task) as (
      select unnest(selected.needs)
      union
      select unnest(input.needs)
      from reachable r
      join plan_tasks input on input.issue = selected.issue and input.generation = selected.generation
        and input.task = r.task
      where not exists (
        select 1 from plan_steps s
        where s.issue = input.issue and s.generation = input.generation
          and s.task = input.task and s.type = 'implementation'
      )
    )
    select r.task from reachable r
    where exists (
      select 1 from plan_steps s
      where s.issue = selected.issue and s.generation = selected.generation
        and s.task = r.task and s.type = 'implementation'
    )
    order by r.task
  ) end
union
select selected.issue, selected.generation, true as blocks_rollback
from plan_tasks selected
join issues i on i.key = selected.issue and i.generation = selected.generation
where selected.state in ('running', 'held', 'passed')
  and selected.attempt_attests is not null
  and exists (
    select 1 from unnest(selected.attempt_attests || coalesce(selected.attests, '{}')) named(task)
    where (named.task = any(selected.attempt_attests)) <> (named.task = any(coalesce(selected.attests, '{}')))
      and named.task <> selected.task
      and exists (
        select 1 from plan_steps s
        where s.issue = selected.issue and s.generation = selected.generation
          and s.task = named.task and s.type = 'implementation'
      )
  )
order by issue, generation;
```

1. Let each blocking plan at the issue's current generation finish, or move the issue to `backlog` to cancel its run.
   Stopping a task is not enough because a stopped task can restart.
   Also finish or cancel any active attempt whose fixed targets differ from the current plan, even if the plan itself matches the earlier release.

2. For a blocking generation-zero plan, have its owner register a later version that attests the same tasks on both releases.
   If Dispatch shows an unrecorded issue as done or canceled, move it to `backlog` before registering the new version.
   Use an explicit `attests` attribute in the new version to replace a list copied from `needs`.
   List the earlier release's targets other than the task itself in `attests`.
   Add any listed targets that are not already in `needs`.
   Use `attests=""` if the task must attest no other task.
   A revision changes the list for the next attempt; an attempt that is already running keeps its targets.
   A new plan at the current generation can supersede the generation-zero plan without deleting it.
   If the issue still waits for its first step and the generation-zero plan still blocks rollback, follow step 3.

3. If an issue still waits for its first step and any generation blocks rollback, let the first step run or move the issue to `backlog`.
   If the first step takes a plan that blocks rollback, finish or cancel the run as in step 1.
   For a parked child whose merge history has been answered, request new work: that starts a next change whose first step writes a newer row.
   For a root that left before its first step and still blocks rollback, re-admit it and drain it as in step 1.
   For a member held at `admitted` while its tree lingers, release it into a tree that adopts it, or re-admit the root.
   For an issue in the default-steps group, the owner cannot register a plan; its first step selects the project's default steps.

4. Repeat the inventory query.
   If you cannot clear all rows marked `blocks_rollback`, keep the current release.
   Do not clear a stored selection or change a task's state in the database to pass the check.

5. Once no row is marked `blocks_rollback`, stop every daemon on the database.
   Run the inventory query again and save every issue it lists, including rows that do not block rollback.

6. Run the migration's way back as [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md) describes.
   Pin the earlier daemon only after all the ways back succeed.

An affected issue is any issue in the saved list.
A fresh run can copy an older owner plan and reset its tasks to `waiting`, even if those tasks finished in the earlier run.

- For an affected child whose next run starts at its first step, have its owner register a plan that works without the discarded selection before requesting that run.

- Keep an affected root out of the workflow if its plan does not work without the discarded selection.
  A root moved to `backlog` cannot change the tasks that left with it: `register_plan` refuses with `TASK_DONE`.
