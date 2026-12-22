# Rolling back fixed task branch names

Stop every daemon that uses the database.
Before the way back, list each task whose reused branch preparation has not finished, because the way back drops its recorded start and the ref heads read at registration:

```sql
select p.issue, p.generation, p.task, p.branch, s.head, p.readded_refs
from plan_tasks p
left join task_ref_starts s on s.allocation = p.branch_allocation and s.branch = p.branch
where (p.branch_allocation <> 0 or p.readded_refs is not null) and not coalesce(s.written, false);
```

For each row, read the branch's head on GitHub.
If it is not `head`, the preparation has not recorded that the task can start at the intended head.
Do not overwrite the ref if a push reached it after registration.
Before moving a ref, save any work the intended head would not keep.

Then run the way back in the header of `20261221082259_fixed_task_branches.up.sql`, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).

The way back restores `plan_branches.one_task` from the saved true keys; a key first written by the fixed-name allocator gets `false`.
It removes the allocation field from pending `task_branch` rows, the recorded ref heads and starts, the record of removals, task ref merge records, pending `task-ref-kept` notices and their deduplication marks, the ref-retention notice marks, retirement flags and the migration's version row.
Assigned task branches, including numbered branches, do not change.

SQL cannot undo a ref move or reopen a pull request on GitHub.
The older daemon does not check for the task's retired pull-request numbers.
A roll forward takes a new snapshot of true keys and does not rerun previously recorded starts.
