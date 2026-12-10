20261204140411_claim_start_plan_task, of dispatch://INFRA-4113, adds `claims.start_plan_task`, blank on existing claims.
The phase-entry rollback does not touch the column.
When rolling back past this migration, drop the column and delete its version row as [Rolling back the task of an unfinished claim start](#rolling-back-the-task-of-an-unfinished-claim-start) describes.
First run the way back of each recorded migration with a higher version than this one that the target release does not hold, in descending version order, such as the ways back of `20261205170634_claim_role_entries` and `20261204223521_plan_added`.
Run this way back after them and before the ways back of lower versions.

# Rolling back the task of an unfinished claim start

The column keeps the task ID when the supervisor has accepted a start but has not launched the process.
The older daemon ignores the column.
The way back drops only the task ID; it keeps the saved phase, generation, claim, and any pending delivery.

Stop all daemons that share the database.
Run the way back in the header of `20261204140411_claim_start_plan_task.up.sql`, the last paragraph of that header, in one `psql` session, after the ways back of the higher versions and before those of lower versions.
Rolling forward adds the column again with blank task IDs.
It does not recover IDs removed by a rollback.
