20261206214137_task_attestations adds the immutable run mode, passed implementation and join heads, per-input evidence, the task state `passed` and the step wait `attestation`; it changes none of the phase-entry columns, so the phase-entry block holds over it.
[Rolling back task attestation](#rolling-back-task-attestation) runs this migration's header transaction before the earlier daemon starts.

## Rolling back task attestation

Stop every daemon that uses the database.
Run the complete transaction in the header of `packages/daemon/internal/store/migrations/20261206214137_task_attestations.up.sql` with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`, then pin the earlier image.
Run it in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), only where recorded and absent from the destination release.
It clears attestation waits before the join-wait way back narrows their check.

The transaction converts passed tasks to done and ends waits for attestation at their existing places.
It clears those waiting steps' old completions, deletes only read-only `task_branch` operations, drops the evidence and head columns and the run flag, restores the old state/wait checks, and removes its schema-version row.
It keeps claims, sessions, working copies, branch commits and ordinary joins.
The earlier daemon does not perform attestation: the operator must restart each formerly waiting step through that image's backward-move/retry path.
Discarded evidence cannot be recovered by rolling forward.

At roll-forward, existing run rows get the old completion model again; only new run starts select attestation.
The migration's named rollback regression is `TestTaskAttestationsMigrationPreservesOldRunsAndRollsBack` in `internal/store`.

`passed_head` keeps the implementation pass.
At the last own-step pass, `joined_head` freezes that step's head and `joined_inputs` carries the input snapshot to it.
A read-only ancestry read of that frozen head replaces `joined_inputs` with the inputs it found there, `head:<task>`, and `read:<task>`, a digest of the inputs it compared; the task finishes only on that answer, while it still names the inputs the task needs, save the task that merges once its own pull request merged, which its merge finishes.
It does not move the frozen head or count a new pass.
A later upstream head does not restart an implementing dependent.
Its existing agent receives informational head messages and decides when to take the head.

Head notifications and review clarifications reuse the existing `cap_prompt` payload and exact-claim kept delivery.
Their producer marks and outbox rows commit together.
Delivery retains the existing one-hour bound and the existing visible undelivered log for a failed or retired claim or an expired message.
No new outbox payload needs removal on rollback.
The transaction above drops the frozen-head coverage with the other head columns and leaves claims, sessions and branch commits intact.
