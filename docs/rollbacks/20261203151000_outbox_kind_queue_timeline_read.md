20261203151000_outbox_kind_queue_timeline_read inserts `queue_timeline_read` into `outbox_kinds` and changes none of the phase-entry columns.
Its way back deletes queued rows, the kind row and its own version row, idempotently.
Run it before the outbox-kinds rollback drops that table.

A rollback of a store that the release that admits by signals migrated runs first the way back of `20261208143936_step_commits` ([Rolling back the release that names the commits of each step's run](20261208143936_step_commits.md#rolling-back-the-release-that-names-the-commits-of-each-steps-run)) where the store recorded it and the release the rollback goes to does not hold it, then the seven ways back ordered in [Rolling back the release that admits by signals](#rolling-back-the-release-that-admits-by-signals), and where the rollback goes on past those seven, then the ways back of the other order lines in [`docs/rollbacks/`](README.md), newest first, down to the way back of `20261203085337_phase_step_key` ([Rolling back the release that keys a phases row by its step](20261203085337_phase_step_key.md#rolling-back-the-release-that-keys-a-phases-row-by-its-step)) where that release migrated the store, then that of `20261203030347_outbox_kinds` ([Rolling back the release that keeps the outbox's kinds in a table](20261203030347_outbox_kinds.md#rolling-back-the-release-that-keeps-the-outboxs-kinds-in-a-table)), and then the rest (`internal/store`'s `TestTheOutboxTakesEveryKindAfterEachRollbackChainOfTheReleaseThatAdmitsBySignalsAndItsRollForward` runs this order from the first of the seven through `20261203030347_outbox_kinds`).

# Rolling back the release that admits by signals

The seven migrations add signal inputs, runtime settings, change records and one outbox kind.
An earlier daemon reads none of the new tables or columns and runs over the migrated database, but leaves gaps in their input history.
Before starting it, remove `signal_token_limit_per_minute` and `signal_token_model_pattern` from each project in `legion.yaml`: an older loader refuses those keys.
It reads no signal settings, arms no signal timer and does not enable no-role kill reports in its launcher handshake.

The way back prevents a roll forward from treating the earlier daemon's unrecorded activity as a complete signal window.
Stop every daemon sharing the database before the rollback; all projects share the tables and migration versions.
Run each migration header's final transaction, without its SQL comment markers, through `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`, in this order:

1. `20261203151000_outbox_kind_queue_timeline_read`: delete queued timeline reads before the kind row, then its version row.
   This must precede `20261203030347_outbox_kinds` if the rollback continues past that release.

2. `20261126072843_signal_settings`: drop settings, change records and change ids.
   A person must set the limits and switch again after the roll forward; the change record starts at id 1.

3. `20261126055316_signal_deadlines`: drop deadlines and delete their processed firing marks.
   New fences start at 1 after the roll forward, so an old mark must not turn a new firing into a duplicate.

4. `20261126042544_model_requests`: drop model requests, minute totals, configured token-limit history and claim turns.

5. `20261126025927_approval_asks`: drop asks, issue assignees and project default assignees kept for approvals.

6. `20261126020201_queue_events`: drop queue events and progress, remove the queue input row and the input read-error column.

7. `20261126011110_memory_kills`: drop kills and `signal_inputs` last, because earlier steps remove rows from that table.

Each transaction deletes its migration's version row so the roll forward applies it again.
The first boot then starts each input's coverage anew rather than treating the rollback interval as recorded.
Kills remain unrecorded until their hour is complete; queue history may need its six-hour window.
Roll back and roll forward every daemon sharing this database together.
