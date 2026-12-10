20261204140411_claim_start_plan_task, of dispatch://INFRA-4113, adds `claims.start_plan_task`, blank on existing claims.
The phase-entry rollback does not touch the column.
When rolling back past this migration, drop the column and delete its version row as [Rolling back the task of an unfinished claim start](#rolling-back-the-task-of-an-unfinished-claim-start) describes.
Run each way back below only where the store recorded its migration and the destination release does not hold it.
Follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`.
This way back follows `20261204223521_plan_added` and precedes `20261204104442_task_pull_request_kinds`.
Finish that release's ways back before older main releases: next change follows repo, pull requests by repository and number, step commits, the status-write-ids conversion for each project, then sign-off wake.
The release claims, pod resume claim, step suspension, production check of each merge and older ways back follow in their pages' release order, never sorted by stamp.

# Rolling back the task of an unfinished claim start

The column keeps the task ID when the supervisor has accepted a start but has not launched the process.
The older daemon ignores the column.
The way back drops only the task ID; it keeps the saved phase, generation, claim, and any pending delivery.

Stop all daemons that share the database.
Run the way back in the header of `20261204140411_claim_start_plan_task.up.sql`, the last paragraph of that header, in one `psql` session.
Run it after the way back of `20261204223521_plan_added` and before that of `20261204104442_task_pull_request_kinds`, as the order above gives.
Rolling forward adds the column again with blank task IDs.
It does not recover IDs removed by a rollback.
