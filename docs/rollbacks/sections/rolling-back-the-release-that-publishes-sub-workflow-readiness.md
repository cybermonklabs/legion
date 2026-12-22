# Rolling back the release that publishes sub-workflow readiness

An earlier daemon rejects queued `state_change` rows that name `subWorkflows`. It retries those rows and does not send the project's later state events.

Stop the daemon for the project you are rolling back. Before starting the earlier image, run [sub_workflow_state_way_back.sql](../../../packages/daemon/internal/store/sub_workflow_state_way_back.sql) against the daemon database, with `<PROJECT>` replaced by the bare Dispatch project key, such as `LEGION`. Use the credentials described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand).

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/sub_workflow_state_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/sub_workflow_state_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

The procedure drops rows that carry only the readiness snapshot and keeps any other changes at their original sequence. It leaves other projects' rows untouched. A dropped sequence makes Dispatch take a whole state read when it sees the gap. This procedure only handles the state lane; it does not reverse the sub-workflow schema migrations.
