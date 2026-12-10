20261204104442_task_pull_request_kinds inserts the outbox kinds `task_pull_requests_close` and `task_copy_remove` into `outbox_kinds`.
They are the kinds of the row that closes the pull requests of an issue's tasks and of the row that removes the working copy of a task a later version removed.
It changes no row and no column of any table, and touches none of the six, so the block holds over it, and it writes no outbox kind check.
A rollback to a release before it first runs the way back of each recorded migration with a higher version than this one that the destination release does not hold, in descending version order.
The rollback then runs the way back in this migration's own header, the last paragraph of that header, with every daemon of the database stopped.
Only after that does it run the ways back of lower versions that the rollback needs, `20261203030347_outbox_kinds` among them, which drops the table the two kinds are rows of.
This way back deletes each queued row of the two kinds, which the release before does not know, takes the two kinds out of `outbox_kinds` and deletes its version row, so that the roll-forward inserts them again.
The release before closes no pull request of a task and removes no working copy, as it always did.
