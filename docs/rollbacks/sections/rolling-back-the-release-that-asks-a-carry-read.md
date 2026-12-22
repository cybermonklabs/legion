# Rolling back the release that asks a Carry read

The daemon queues a `forward_merge_read` outbox row with `carry: true` when a task's pass waits for a GitHub commit-graph read.
The read checks whether only merges of the default branch lead from the passed commit to the pull request's current head.
An earlier daemon decodes outbox payloads strictly, knows no `carry` field, and retries such a row every time it fails to decode it.
This change adds no database migration.

At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [forward_merge_carry_way_back.sql](../../../packages/daemon/internal/store/forward_merge_carry_way_back.sql) once, with `<PROJECT>` the key of the project whose daemon rolls back.
It deletes each queued `forward_merge_read` row with `carry: true` for that project.
The outbox is shared by every project's daemon on the database, so the statement takes only the rows of the project that rolls back (`split_part(issue, '-', 1)` is the row's project, since a project key holds no hyphen).
The outbox deletes finished rows, so the statement has no completion flag to check.
A queued `forward_merge_read` row without `carry` stays: the earlier daemon decodes it.
A stored `pull_requests.forward_read` value that holds `carry` needs no cleanup: the earlier daemon decodes it leniently.
A second run deletes nothing.

After the rollback, a task whose pull request moved after its pass waits at its merge's gate, as it did before this release.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/forward_merge_carry_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/forward_merge_carry_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```
