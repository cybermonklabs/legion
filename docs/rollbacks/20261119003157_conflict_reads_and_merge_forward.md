20261119003157_conflict_reads_and_merge_forward, of cybermonklabs/legion#4464, writes the outbox's kind check again with `conflict_confirm` and `merge_forward` added to the plan record's list, deletes the queued `phase_ended` rows and adds `pull_requests.conflict_read` and `pull_requests.merge_forward`, and touches none of the six, so the block holds over it, and a rollback to a release before it takes the steps of its own section, [Rolling back the release that merges a conflicting head forward in its phase](#rolling-back-the-release-that-merges-a-conflicting-head-forward-in-its-phase).

# Rolling back the release that merges a conflicting head forward in its phase

This release stops a conflict from sending an issue back to `implementing`.
Its migration `20261119003157_conflict_reads_and_merge_forward` adds two outbox kinds to the kind check (`outbox_kind_check`), keeps `phase_ended` in it, deletes every queued `phase_ended` row, and adds two nullable columns to `pull_requests`.
Every migration after it that writes the list writes it whole and keeps both names and `phase_ended`: `git grep -il 'add constraint outbox_kind_check' -- packages/daemon/internal/store/migrations` names each migration that writes the list, in version order, and the last it names writes the list in force.
The release that holds a parent's start while a child of it is open queues `phase_ended` rows again for one move of its own ([Rolling back the release that holds a parent's start while a child of it is open](20261114064234_design_gate_basis.md#rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open)).
A `conflict_confirm` row is the second read of a head a first read found conflicting, due a minute after it, and `pull_requests.conflict_read` holds that first read.
A `merge_forward` row is one message to one role about a conflict the daemon acted on, and `pull_requests.merge_forward` holds the ask that the implementer merge the base forward.

**The rows of the two new kinds, and the two columns, must be cleared before the earlier image is pinned.**
An earlier release puts neither kind in an outbox lane (`laneKinds` in `record/outbox.go`), so it never runs a row of either kind, and such a row would wait through the rollback and run at the roll forward, when the head it names has long moved.
The earlier release never names the two columns either, so it neither reads nor clears them, and a first read or an ask it left standing would name a head its own moves have overtaken by the roll forward.
Run this with the daemon stopped, before the earlier image is pinned:

```sql
begin;
-- The second reads of conflicting heads, and the merge-forward messages.
delete from outbox where kind in ('conflict_confirm', 'merge_forward');
update pull_requests set conflict_read = null, merge_forward = null
  where conflict_read is not null or merge_forward is not null;
commit;
```

Each deleted `conflict_confirm` row costs one second read: the earlier release reads mergeability its own way and acts on a conflict at its first read.
Each deleted `merge_forward` row is a message that nobody delivers.

The kind check keeps `phase_ended` and both new names after the rollback, so it refuses nothing the earlier release writes.
That release queues `phase_ended` rows again when a conflict sends an issue back, and the migration that deletes them does not run a second time, since the database still records its version.
So run this once more with the earlier release stopped, before this release starts again:

```sql
-- A phase-ended message the earlier release queued about a move this release no longer makes.
delete from outbox where kind = 'phase_ended';
```
