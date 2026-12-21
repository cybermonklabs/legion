# Rolling back the release that alerts on unheard pod notices

A daemon that does not know `unheard-pod-alert` retries each queued alert it cannot decode.
The alert reaches nobody on that daemon.
With every daemon on the database stopped, before running the [ways back](../../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), run [unheard_pod_alert_way_back.sql](../../../packages/daemon/internal/store/unheard_pod_alert_way_back.sql) for each project whose target release does not know the alert kind.

From the repository root, substitute the project's Dispatch key for `LEGION` in this example and inspect the SQL before running it.
Connect as [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) describes.

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/unheard_pod_alert_way_back.sql
```

```sh
set -o pipefail
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/unheard_pod_alert_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

Each returned row is an alert the outbox did not finish; read its reason and act on the corresponding issue if needed.
The procedure leaves the Dispatch messages intact, including any still queued.
