# Rolling back explicit task attestations

Stop plan authors and automation from registering versions that include `attests`.
Keep that restriction in place through the rollback.
Keep the current daemons running on the database while you finish or cancel the affected plans.

Use [the daemon's database connection](../kubernetes/reaching-the-daemons-database-by-hand.md) to list the plans that block the rollback:

```sql
select distinct selected.issue, selected.generation
from plan_tasks selected
where selected.attests is not null and exists (
  select 1 from plan_tasks unfinished
  where unfinished.issue = selected.issue and unfinished.generation = selected.generation
    and unfinished.state not in ('done', 'left')
)
order by selected.issue, selected.generation;
```

1. Let each listed running plan finish, or cancel its run by moving the issue out of the workflow, for example to `backlog`.
   Stopping a task is not enough because a stopped task can restart.

2. For a plan registered before its issue starts, have its owner register a later version without `attests`.
   Give each implementation task the testing or review it needs under the default selection from `needs`.

3. Repeat the read.
   If you cannot drain a listed plan, keep the current release.
   Do not clear a stored selection or change a task's state in the database to pass the check.

4. Once the read is empty, stop every daemon on the database.
   Run the migration's way back as [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md) describes.
   Pin the earlier daemon only after all the ways back succeed.

Before starting a fresh run on an affected issue, register a plan that works without the discarded selection.
A fresh run can copy an older owner plan and reset its tasks to `waiting`, even if those tasks finished in the earlier run.
