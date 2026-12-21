# Rolling back fixed task branch names

Stop every daemon that uses the database.
Before the way back, list each task that still waits for a reused branch to move to its new start, because the way back drops the checkpoints that this read needs:

```sql
select p.issue, p.generation, p.task, p.branch, s.head
from plan_tasks p
join task_ref_starts s on s.allocation = p.branch_allocation and s.branch = p.branch
where not s.written;
```

For each row, read the branch's head on GitHub.
If it is not `head`, the ref move did not run, and the older daemon would start the task on the earlier work.
Keep the earlier head under another branch name, then move the branch to `head`.

Then run the way back in the header of `20261221082259_fixed_task_branches.up.sql`, in its place among [the ways back of the rollback](../kubernetes.md#the-ways-back-a-rollback-runs).

The way back restores `plan_branches.one_task` from the saved true keys; a key first written by the fixed-name allocator gets `false`.
It removes the new allocation field from pending `task_branch` rows, removes the ref-start checkpoints and retirement flags, and removes the migration's version row.
Assigned task branches, including numbered branches, do not change.

SQL cannot undo a ref move or reopen a pull request on GitHub.
The older daemon does not check for the task's retired pull-request numbers.
A roll forward takes a new snapshot of true keys and does not rerun previously recorded starts.
