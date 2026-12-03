20261114031356_merge_queue_removal adds `merge_queue_read` and `merge_queue_removal` to the outbox kind check.
It changes none of the columns that the phase entry's rollback drops.
For a rollback to a release before it, also follow [Rolling back the release that tells the merger of a merge-queue removal](#rolling-back-the-release-that-tells-the-merger-of-a-merge-queue-removal).

# Rolling back the release that tells the merger of a merge-queue removal

This release adds two outbox kinds, and its migration `20261114031356_merge_queue_removal` adds both names to the outbox's kind check (`outbox_kind_check`).
That migration writes the whole list, `update_ask` among its kinds, and its version stands above the update round's `20261113082214`, so the update round's list never runs after it.
Every migration after it that writes the list writes it whole and keeps both names: `git grep -il 'add constraint outbox_kind_check' -- packages/daemon/internal/store/migrations` names each migration that writes the list, in version order, and the last it names writes the list in force.
A `merge_queue_read` row is the daemon's read of a pull request that GitHub reported out of the merge queue: one read, or up to five in all while the reads fail.
A `merge_queue_removal` row is the message that tells the issue's merger of that removal.
The migration changes no column.

**The rows of the two new kinds must go before the earlier image is pinned.**
An earlier release puts neither kind in an outbox lane (`laneKinds` in `record/outbox.go`), so it never decodes or runs a row of either kind, and such a row holds back no other row.
Left in place, the row waits through the rollback and runs at the roll forward, when the removal it tells of may be long over.
Run this with the daemon stopped, before the earlier image is pinned:

```sql
-- The read of a pull request that left the merge queue, and the message to its merger.
delete from outbox where kind in ('merge_queue_read', 'merge_queue_removal');
```

Each deleted row costs one thing: a merger is not told of one removal from the merge queue.
A deleted `merge_queue_read` row makes no read of GitHub, so the daemon writes no message for that removal.
A deleted `merge_queue_removal` row is a message that nobody delivers.
After the rollback, the merger runs the earlier release's role prompt, and that prompt does not read the merge queue on the pod's `gh`.
Step 5 of `merger.md` in each release from `legion-v20.5.0` up to this one watches with `gh pr view <n> --json state,mergedAt,isInMergeQueue,mergeStateStatus`, and the pod's `gh` 2.98.0 refuses the field `isInMergeQueue` (`Unknown JSON field`).
So after the rollback a merger learns of a removal only when it reads the pull request on GitHub with a command of its own.

The kind check keeps both names after the rollback, and the rollback needs no statement for it: an earlier release never writes either kind, so the check refuses nothing that release writes.
This release's one-time start of the mergers that the `awaiting_merge` cutover left stopped ([Idle release](../kubernetes.md#idle-release)) adds no outbox kind and no payload field, and its one `processed_events` row is harmless to a rollback.
