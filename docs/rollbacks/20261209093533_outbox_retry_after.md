# Rolling back the release that keeps the send floor of each role message

This release's migration `20261209093533_outbox_retry_after.up.sql` adds `outbox.retry_after_at`, the absolute wait a server's answer set for one logical role-message send, before which the send gate refuses that send another HTTP request.
`next_at` stays the send's next local evaluation, so an obsolete or expired message can end before its floor permits another request.
The nine publishing kinds (`notice`, `role_message`, `phase_ended`, `hook_prompt`, `cap_prompt`, `update_ask`, `controller_notice`, `merge_queue_removal` and `merge_forward`) keep a floor for their own row id, and a Notice copy keeps the floor of its logical id, `coalesce(resend_of, id)`.
The floor is a column alone: no scheduler member enters a Notice's JSON, and the migration writes no payload.
A pending row of these kinds whose send was attempted can come from a sender that kept a server's wait only in `next_at`, so the migration keeps each such row's future due time as its floor, a conservative barrier rather than a `Retry-After` it infers, and the copies of one Notice share the latest of their barriers.
It keeps the exact pacing sentinel of a never-attempted catch-up, and every lease, attempt count, key, creation time and payload, as they are.
It makes an unleased continuation due for local evaluation now, and leaves a leased row to its runner until that lease ends.

**No floor-unaware sender runs beside this release.**
The release before names each column of `outbox` it reads and writes, so its SQL still runs with this column in place, but it does not keep the floor: it can bring a row due now (`ExpediteOutbox` in `record/store_outbox_leases.go`), which erases the wait that row's `next_at` held, and send before the server's wait has ended.
So the roll forward stops every writer of the database's outbox under the hold of its project and database before it migrates, and replaces each writer's process with this release before it releases that hold.
The hold alone does not prove that an earlier HTTP request's effect ended.
Several projects' daemons can share one database, and the way back's guard reads every project's rows, so every daemon that writes the database is such a writer, whatever its project.

**Stop every writer, then run the way back until no floor stands.**
Run the way back in the header of `20261209093533_outbox_retry_after.up.sql` in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), with every daemon that writes the database stopped, those of this release first, so that no floor is written after its guard reads them, and before the earlier image is pinned.
It touches only `outbox.retry_after_at` and this migration's version row, which no other way back reads or writes.
It is one transaction, and its guard aborts the whole of it while any row's floor lies in the future, leaving the column, the migration's version row and every pending message as they were.
`select max(retry_after_at) from outbox` names the moment the last floor passes: keep every writer stopped, and run the way back again after that moment.
Once every floor has passed, it drops the column and deletes the migration's version row, and nothing else.
A run after that fails at the guard's read of the column it dropped, and changes nothing.

**What the rollback keeps.**
The way back leaves each logical send's terminal marker, the `processed_events` row of source `outbox-notice-ended` that records that a logical Notice ended without publication, and the release before reads no such row.
After the rollback the release before keeps a server's wait only in `next_at`, as it did.
Re-upgrading is safe: the roll forward applies the migration again, under the same hold, and takes the future due time of each pending row of these kinds whose send was attempted as its floor again.
A production rollback still needs its normal approval.
