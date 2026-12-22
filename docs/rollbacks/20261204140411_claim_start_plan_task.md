# Rolling back the task of an unfinished claim start

The column keeps the task ID when the supervisor has accepted a start but has not launched the process.
The older daemon ignores the column.
The way back drops only the task ID; it keeps the saved phase, generation, claim, and any pending delivery.

Stop all daemons that share the database.
Run the way back in the header of `20261204140411_claim_start_plan_task.up.sql`, the last paragraph of that header, in one `psql` session.
Run it in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
Rolling forward adds the column again with blank task IDs.
It does not recover IDs removed by a rollback.
