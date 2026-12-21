# Rolling back fixed task branch names

Stop every daemon that uses the database.
Run the way back in the header of `20261221082259_fixed_task_branches.up.sql`, in its place among [the ways back of the rollback](../kubernetes.md#the-ways-back-a-rollback-runs).

The way back restores `plan_branches.one_task` from the saved true keys; a key first written by the fixed-name allocator gets `false`.
It removes the new allocation field from pending `task_branch` rows, removes the ref-start checkpoints and retirement flags, and removes the migration's version row.
Assigned task branches, including numbered branches, do not change.

SQL cannot undo a ref move or reopen a pull request on GitHub.
Before starting the older daemon, check any task still waiting for a recycled branch to start, and keep the previous head if the reset had not yet run.
The older daemon does not check for the task's retired pull-request numbers or complete a pending ref move.
A roll forward takes a new snapshot of true keys and does not rerun previously recorded starts.
