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
    exists (select 1 from issues i where i.key = selected.issue and i.generation = selected.generation)
    or (selected.generation = 0 and not exists (
      select 1 from issue_plans registered
      join issue_plans carried on carried.issue = registered.issue and carried.generation > 0
        and carried.version = registered.version and carried.artifact_id = registered.artifact_id
        and carried.given_at = registered.given_at
      where registered.issue = selected.issue and registered.generation = 0
    ))
  )
  and exists (
    select 1 from plan_tasks unfinished
    where unfinished.issue = selected.issue and unfinished.generation = selected.generation
      and unfinished.state not in ('done', 'left')
  )
order by selected.issue, selected.generation;
```

1. Let each listed plan at the issue's current generation finish, or cancel its run by moving the issue out of the workflow, for example to `backlog`.
   Stopping a task is not enough because a stopped task can restart.

2. For a listed generation-zero plan, have its owner register a later version without `attests` if Legion still takes registrations at generation zero, such as for an unrecorded issue.
   Give each implementation task the testing or review it needs under the default selection from `needs`.
   If Legion would register the version at the issue's current generation instead, let the first step take the original plan, then finish or cancel that run.
   A registration at the current generation does not replace the plan at generation zero.

3. Repeat the blocking read.
   If you cannot drain a listed plan, keep the current release.
   Do not clear a stored selection or change a task's state in the database to pass the check.

4. Once the blocking read is empty, stop every daemon on the database.
   Run the query below and save its output before the way back drops `attests`.
   It includes issues with a list in any generation, not just issues that blocked the rollback.

   ```sql
   select distinct issue
   from plan_tasks
   where attests is not null
   order by issue;
   ```

5. Run the migration's way back as [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md) describes.
   Pin the earlier daemon only after all the ways back succeed.

An affected issue is any issue in the saved list.
A fresh run can copy an older owner plan and reset its tasks to `waiting`, even if those tasks finished in the earlier run.

- For an affected child whose next run starts at its first step, have its owner register a plan that works without the discarded selection before requesting that run.

- Keep an affected root out of the workflow if its plan does not work without the discarded selection.
  A root moved to `backlog` cannot change the tasks that left with it: `register_plan` refuses with `TASK_DONE`.
