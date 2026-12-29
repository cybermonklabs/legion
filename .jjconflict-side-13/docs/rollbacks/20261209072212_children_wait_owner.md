20261209072212_children_wait_owner names the one task whose start an issue's wait on its open children holds, and lets that wait stand while another task of the issue runs.

## Rolling back the owner of a wait on open children

Stop every daemon that uses the database.
Run the way back in the header of `20261209072212_children_wait_owner.up.sql`, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).

The block checks every wait on open children before it changes anything.
The release before reads a wait only for an issue in awaiting_children with no hold, whose generation holds one task.
So each wait must stand in awaiting_children with no held_from, and its issue's generation must hold exactly one task, finished tasks counted, which is the wait's owner.
A wait beside another task's work, and a wait of a plan of several tasks whose other tasks have already finished, fail that check.
The block then stops, names the issue, and changes nothing.

With this release running, resolve each issue it names in one of three ways, then start the rollback again from step 1 of [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), since this release's `Migrate` has applied again each migration whose way back ran before this one and deleted its version row:

- Let the issue's open children finish, so the admission pass returns the owner to its start and clears the wait.

- While another task of the issue runs, let its architect stop the owner of the wait (`stop_task`), which clears the wait and starts no other task.

- Take the issue out of the workflow with a person's Dispatch status, such as backlog, which its project's daemon writes done.

A store that passes gets back the check that 20261114232555_awaiting_children wrote, loses `issues.children_wait_owner` and this migration's version row, and keeps every wait whole.
A roll forward names each owner again from the one task of its generation; it copies nothing of the start, the task text or the reason.
The block can run twice before a roll forward with no error.

The migration header is the authoritative executable transaction; this page keeps the operator's prerequisites and no SQL copy.
