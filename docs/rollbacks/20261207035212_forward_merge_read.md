20261207035212_forward_merge_read inserts the outbox kind `forward_merge_read` into `outbox_kinds`, the daemon's read in Git of whether a head pushed in `merging` is a clean forward merge, whose result the release writes as the member `read` of the jsonb of `pull_requests.merge_forward`; it touches none of the six, so the block holds over it; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that records the read of a head pushed in merging](#rolling-back-the-release-that-records-the-read-of-a-head-pushed-in-merging), its own section.

## Rolling back the release that records the read of a head pushed in merging

This release's migration `20261207035212_forward_merge_read.up.sql` inserts the outbox kind `forward_merge_read` into `outbox_kinds`.
A `forward_merge_read` row asks the daemon to read in Git whether a head pushed to the pull request of an issue in `merging` is a clean forward merge: a commit whose two parents are the head before it and a commit the default branch holds, and whose tree is the one Git computes for the merge of those two.
The read's result is the member `read` of `pull_requests.merge_forward`, which names the two heads it read and whether the head is clean; it changes no phase, sends no message and starts no role.
For a head pushed with no merge forward asked, the release writes a `merge_forward` that holds `read` alone and names no head.
The release before reads every `merge_forward` that is not null as a merge forward it asked, so at the next push it would take such a value for an ask of no head that landed, and fail that push's fact on a message to the phase's worker that names no head.
An earlier release also leaves a `forward_merge_read` row unrun: none of its outbox lanes lists the kind (`LaneKinds` in `record/outbox.go`), so a lane that starts for another row of the issue claims none of it, and its sweep starts no lane for a kind in no lane (`UnfinishedLanes` in `record/store.go`).
So the way back deletes the project's queued reads, takes `read` off each of the project's pull requests, and empties the `merge_forward` that held nothing else.

Run the way back below in a rollback to a release that does not hold this migration, once for each project the rollback takes back, with that project's daemon stopped and before the earlier image is pinned.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, each as that migration's own rollback section gives it.
Run this one after the ways back of the migrations above it that the rollback runs, and before the way back of [the release that holds a claim to its failed launches within the hour](20261205212853_claim_launch_failure_times.md#rolling-back-the-release-that-holds-a-claim-to-its-failed-launches-within-the-hour) and of every migration below it that the rollback runs, since the ways back of a rollback run newest first.
Put that project's key in place of `<PROJECT>`.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
delete from outbox where kind = 'forward_merge_read' and split_part(issue, '-', 1) = '<PROJECT>';
update pull_requests set merge_forward = case when merge_forward->>'head' = '' then null else merge_forward - 'read' end
  where merge_forward ? 'read' and split_part(issue, '-', 1) = '<PROJECT>';
delete from schema_version where version = 20261207035212;
commit;
```

The header of `20261207035212_forward_merge_read.up.sql` carries this same block.

The way back keeps the row of `outbox_kinds`, since another project's daemon on the same database can still write the kind, and deletes the migration's version row, so the roll forward inserts the kind again with no error.
A read deleted so decides nothing: the release before reads no such read.
