20261204104442_task_pull_request_kinds inserts the outbox kinds `task_pull_requests_close` and `task_copy_remove` into `outbox_kinds`.
They are the kinds of the row that closes the pull requests of an issue's tasks and of the row that removes the working copy of a task a later version removed.
It changes no row and no column of any table, and touches none of the six, so the block holds over it, and it writes no outbox kind check.
A rollback to a release before it runs the ways back below with every daemon of the database stopped.
It runs each one only where the store recorded its migration and the destination release does not hold it.
It first runs these ways back, in this order:

1. `20261209072212_children_wait_owner`.

2. `20261208231848_step_run_waits`.

3. `20261207052831_step_runs`.

4. `20261207052802_status_write_ids`, whose conversion runs for each project as its own section gives it.

5. `20261206214137_task_attestations`.

Then the rollback runs these five ways back, in descending version order:

1. `20261205170634_claim_role_entries`.

2. `20261204223521_plan_added`.

3. `20261204140411_claim_start_plan_task`.

4. The way back in this migration's own header, the last paragraph of that header.

5. `20261204062900_join_wait`.

Only then does the rollback run the older releases' ways back.
It runs them in the order their own pages give, never sorted by stamp.
That order starts with [the sign-off-wake way back](20261206053940_sign_off_wake.md), then the release claims', pod resume claim's and step suspension's.
Next comes that of `20261207001429_production_check_of_each_merge`, and then the older ones.
The older ones include `20261203030347_outbox_kinds`, which drops the table the two kinds are rows of.

This way back deletes each queued row of the two kinds, which the release before does not know, takes the two kinds out of `outbox_kinds` and deletes its version row, so that the roll-forward inserts them again.
The release before closes no pull request of a task and removes no working copy, as it always did.
