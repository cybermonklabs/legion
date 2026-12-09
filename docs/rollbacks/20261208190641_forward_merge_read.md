20261208190641_forward_merge_read adds `pull_requests.forward_read`, null on existing rows, and inserts the outbox kind `forward_merge_read` into `outbox_kinds`.
It touches none of the phase entry block's six fields.
A rollback past it first runs each recorded newer migration's way back, then [this migration's block](#rolling-back-the-release-that-records-a-forward-merge-read).

## Rolling back the release that records a forward-merge read

This release's migration `20261208190641_forward_merge_read.up.sql` adds the nullable jsonb column `pull_requests.forward_read` (`record.PullRequest.ForwardRead`) and inserts `forward_merge_read` into `outbox_kinds`.
The outbox runs that kind outside the fact transaction to ask Dispatch's conflict worker whether a head observed in merging only merges its base forward over the reviewer's approved head.
It records the observation and the worker's answer in `forward_read`, independently of any ask in `merge_forward`.
The release before names each column of `pull_requests` it reads and writes (`pullRequestColumns` and `PutPullRequest` in `record/store.go`), so it neither reads nor writes this column and its update of a row keeps it.
It leaves `forward_merge_read` rows unrun: none of its outbox lanes lists the kind (`record.LaneKinds`), and its sweep starts no lane for a kind in no lane (`record.Store.UnfinishedLanes`).

Run the way back below with every daemon of the database stopped and before the earlier image is pinned.
It deletes the queued reads for every project, drops `forward_read` and its observations and answers, deletes the kind's row and deletes this migration's version row.
It never rewrites a merge-forward ask.

Which ways back a rollback runs depends on the release it goes to: `git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, each as that migration's own rollback section gives it.
Run this one after the ways back of the migrations above it that the rollback runs, before the way back of [the release that keeps the identities of a next change's writes](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes), and before the way back of every migration below it that the rollback runs.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
Each statement runs again with no error.
Deleting the queued rows first lets the foreign key from `outbox.kind` accept deletion of the kind.
Deleting the version row makes a roll forward add the column again, null on every row, and insert the kind again.

```sql
begin;
delete from outbox where kind = 'forward_merge_read';
alter table pull_requests drop column if exists forward_read;
delete from outbox_kinds where kind = 'forward_merge_read';
delete from schema_version where version = 20261208190641;
commit;
```

The header of `20261208190641_forward_merge_read.up.sql` carries this same block.
