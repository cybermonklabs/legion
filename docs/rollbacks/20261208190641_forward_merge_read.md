20261208190641_forward_merge_read inserts the outbox kind `forward_merge_read` into `outbox_kinds`, the daemon's read through Dispatch's conflict worker of a head observed in merging; it touches none of the six, so the block holds over it, and it writes no outbox kind check; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that records a forward-merge read](#rolling-back-the-release-that-records-a-forward-merge-read), its own section.

## Rolling back the release that records a forward-merge read

This release's migration `20261208190641_forward_merge_read.up.sql` inserts `forward_merge_read` into `outbox_kinds`.
The outbox runs that kind outside the fact transaction to ask Dispatch's conflict worker whether a head observed in merging only merges its base forward over the reviewer's approved head, and records the worker's answer on `pull_requests.merge_forward->'read'` (`record.MergeForward.Read`).
For a head observed with no merge-forward ask standing, `pull_requests.merge_forward` holds `read` alone with an empty `head`; an earlier release reads any non-null `merge_forward` as an ask and leaves `forward_merge_read` outbox rows unrun.

**Remove the project's `forward_merge_read` rows and `read` entries before pinning the earlier image.**
Run this with the daemon of the project that rolls back stopped, before its earlier image is pinned, with `<PROJECT>` replaced by the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.

Which ways back a rollback runs depends on the release it goes to: `git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, each as that migration's own rollback section gives it.
Run this one after the ways back of the migrations above it that the rollback runs, before the way back of [the release that keeps the identities of a next change's writes](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes), and before the way back of every migration below it that the rollback runs.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It keeps `forward_merge_read` in `outbox_kinds` so another project's daemon sharing the database can still queue the kind, and each statement runs again with no error.

```sql
begin;
delete from outbox where kind = 'forward_merge_read' and split_part(issue, '-', 1) = '<PROJECT>';
update pull_requests set merge_forward = case when merge_forward->>'head' = '' then null else merge_forward - 'read' end
  where merge_forward ? 'read' and split_part(issue, '-', 1) = '<PROJECT>';
delete from schema_version where version = 20261208190641;
commit;
```

The header of `20261208190641_forward_merge_read.up.sql` carries this same block.
