20261204140411_claim_start_plan_task, of dispatch://INFRA-4113, adds `claims.start_plan_task`, blank on existing claims.
The phase-entry rollback does not touch the column.
When rolling back past this migration, drop the column and delete its version row as [Rolling back the task of an unfinished claim start](#rolling-back-the-task-of-an-unfinished-claim-start) describes.
Run each way back below only where the store recorded its migration and the destination release does not hold it.
First run these ways back, in this order:

1. `20261209072212_children_wait_owner`.

2. `20261208231848_step_run_waits`.

3. `20261207052831_step_runs`.

4. `20261207052802_status_write_ids`, whose conversion runs for each project as its own section gives it.

5. `20261206214137_task_attestations`.

Then run these five ways back, in descending version order:

1. `20261205170634_claim_role_entries`.

2. `20261204223521_plan_added`.

3. This way back.

4. `20261204104442_task_pull_request_kinds`.

5. `20261204062900_join_wait`.

Only then run the older releases' ways back, in the order their own pages give, never sorted by stamp.
That order starts with [the sign-off-wake way back](20261206053940_sign_off_wake.md), then the release claims', pod resume claim's and step suspension's.
Next comes that of `20261207001429_production_check_of_each_merge`, and then the older ones.

# Rolling back the task of an unfinished claim start

The column keeps the task ID when the supervisor has accepted a start but has not launched the process.
The older daemon ignores the column.
The way back drops only the task ID; it keeps the saved phase, generation, claim, and any pending delivery.

Stop all daemons that share the database.
Run the way back in the header of `20261204140411_claim_start_plan_task.up.sql`, the last paragraph of that header, in one `psql` session.
Run it after the way back of `20261204223521_plan_added` and before that of `20261204104442_task_pull_request_kinds`, as the order above gives.
Rolling forward adds the column again with blank task IDs.
It does not recover IDs removed by a rollback.
