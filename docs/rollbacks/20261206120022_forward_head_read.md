20261206120022_forward_head_read inserts the outbox kind `forward_merge_read` into `outbox_kinds`, the daemon's read of a head pushed in `merging` after a task's last step, and changes no column: the read's decision is the optional member `read` that the release writes in the jsonb of `pull_requests.merge_forward`, which the release before ignores; it touches none of the six, so the block holds over it; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that reads a head pushed in merging](#rolling-back-the-release-that-reads-a-head-pushed-in-merging), its own section.

## Rolling back the release that reads a head pushed in merging

This release's migration `20261206120022_forward_head_read.up.sql` inserts the outbox kind `forward_merge_read` into `outbox_kinds`.
A `forward_merge_read` row asks the daemon to read in Git whether a head pushed in `merging` is a clean forward merge: a commit whose two parents are the head before it and a commit the default branch holds, and whose tree is the one Git computes for the merge of those two.
The read's decision is the member `read` of `pull_requests.merge_forward`, and the release writes the `merge_forward` steps `wait` and `approved` and the supervise key `forwardRead`, none of which the release before knows.
A rollback to that release deletes a project's queued reads, waits and approvals of a forward merge and the reviewer starts that carry `forwardRead`, none of which an earlier image can run, and takes `read` off each of that project's pull requests, so a roll forward finds no read whose queued row the way back deleted.

Run the way back below in a rollback to a release that does not hold this migration, once for each project the rollback takes back, with that project's daemon stopped and before the earlier image is pinned.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, each as that migration's own rollback section gives it.
Put that project's key in place of `<PROJECT>`.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
delete from outbox where issue in (select key from issues where project = '<PROJECT>')
  and (kind = 'forward_merge_read'
    or (kind = 'merge_forward' and payload->>'step' in ('wait', 'approved'))
    or (kind = 'supervise' and payload ? 'forwardRead'));
update pull_requests set merge_forward = merge_forward - 'read'
  where issue in (select key from issues where project = '<PROJECT>');
delete from schema_version where version = 20261206120022;
commit;
```

The header of `20261206120022_forward_head_read.up.sql` carries this same block.

The way back keeps the row of `outbox_kinds`, since another project's daemon on the same database can still write the kind.
A read deleted so decides nothing, and a merger that a `wait` already reached hears no approval from the release before.
A merger that release starts in `merging` at a head this release read is told that the head needs no new review, and to merge it once the checks the repository requires pass.
