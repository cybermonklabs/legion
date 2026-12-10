20261204104442_task_pull_request_kinds inserts the outbox kinds `task_pull_requests_close` and `task_copy_remove` into `outbox_kinds`.
They are the kinds of the row that closes the pull requests of an issue's tasks and of the row that removes the working copy of a task a later version removed.
It changes no row and no column of any table, and touches none of the six, so the block holds over it, and it writes no outbox kind check.
A rollback to a release before it runs the ways back below with every daemon of the database stopped.
It runs each one only where the store recorded its migration and the destination release does not hold it.
Follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`.
Run the way back in this migration's own header, the last paragraph of that header, after `20261204140411_claim_start_plan_task` and before `20261204062900_join_wait`.
Finish that release's ways back before older main releases: next change follows repo, pull requests by repository and number, step commits, the status-write-ids conversion for each project, then sign-off wake.
The release claims, pod resume claim, step suspension, production check of each merge and older ways back follow in their pages' release order, never sorted by stamp.
The older ones include `20261203030347_outbox_kinds`, which drops the table the two kinds are rows of.

This way back deletes each queued row of the two kinds, which the release before does not know, takes the two kinds out of `outbox_kinds` and deletes its version row, so that the roll-forward inserts them again.
The release before closes no pull request of a task and removes no working copy, as it always did.
