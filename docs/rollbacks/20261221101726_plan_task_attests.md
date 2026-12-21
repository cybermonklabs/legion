# Rolling back explicit task attestations

Before rollback, have plan authors and automation omit the `attests` attribute from `plan_task` blocks in Dispatch plan documents they submit to `register_plan`.
Keep the attribute out of submissions until every daemon again runs the release you are rolling back from.
Keep the current daemons running on the database while you drain the plans that block rollback.

Use [the daemon's database connection](../kubernetes/reaching-the-daemons-database-by-hand.md) to list the plans that block the rollback:

```sql
select distinct selected.issue, selected.generation
from plan_tasks selected
where selected.attests is not null
  and (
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
        and not exists (select 1 from issue_plans own where own.issue = i.key and own.generation = i.generation)
    )
  )
order by selected.issue, selected.generation;
```

1. Let each listed plan at the issue's current generation finish, or move the issue to `backlog` to cancel its run.
   Stopping a task is not enough because a stopped task can restart.

2. For a listed generation-zero plan, have its owner register a later version without `attests`.
   If Dispatch shows an unrecorded issue as done or canceled, move it to `backlog` before registering the new version.
   Give each implementation task the testing or review it needs under the default selection from `needs`.
   The new version clears the generation-zero blocker whether Legion registers it at generation zero or at the issue's current generation.

3. If the issue still waits for its first step and has no plan at its current generation, have its owner register a plan without `attests` at that generation or let the first step run.
   If the first step takes a plan with a list, finish or cancel the run as in step 1.
   For a parked child whose merge history has been answered, request new work: that starts a next change whose first step writes a newer row.
   For a root that left before its first step, re-admit it and drain it as in step 1.
   For a member held at `admitted` while its tree lingers, release it into a tree that adopts it, or re-admit the root.
   For an issue in the default-steps group, the owner cannot register a plan, so only letting the first step run clears it.

4. Repeat the blocking read.
   If you cannot drain a listed plan, keep the current release.
   Do not clear a stored selection or change a task's state in the database to pass the check.

5. Once the blocking read is empty, stop every daemon on the database.
   Run the query below and save its output before the way back drops `attests`.
   It includes issues with a list in any generation, not just issues that blocked the rollback.

   ```sql
   select distinct issue
   from plan_tasks
   where attests is not null
   order by issue;
   ```

6. Run the migration's way back as [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md) describes.
   Pin the earlier daemon only after all the ways back succeed.

An affected issue is any issue in the saved list.
A fresh run can copy an older owner plan and reset its tasks to `waiting`, even if those tasks finished in the earlier run.

- For an affected child whose next run starts at its first step, have its owner register a plan that works without the discarded selection before requesting that run.

- Keep an affected root out of the workflow if its plan does not work without the discarded selection.
  A root moved to `backlog` cannot change the tasks that left with it: `register_plan` refuses with `TASK_DONE`.
