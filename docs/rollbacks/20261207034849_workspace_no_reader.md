# Rolling back the release that keeps a pod no path can read until a person confirms

The way back in the last paragraph of [`20261207034849_workspace_no_reader.up.sql`](../../packages/daemon/internal/store/migrations/20261207034849_workspace_no_reader.up.sql) drops `workspace_no_reader_observations` and `workspace_release_confirmations`.
These tables record reads of a pod no path can read, its notices, and who confirmed its release and when.
Copy both tables out before you run it, with every project's daemon on that database stopped:

```
PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1 \
  -c "\copy workspace_no_reader_observations to 'workspace_no_reader_observations.csv' csv header" \
  -c "\copy workspace_release_confirmations to 'workspace_release_confirmations.csv' csv header"
```

Keep the two files with the record of the rollback.

After rolling forward, run `legion version --contracts`.
Use that release's notices and confirmation routes only if it lists `workspace-release-confirmation` (entry `20261207043452`) and omits `round-and-close-read-nothing` (entry `20261228072956`). See [the historical contract](../../packages/daemon/internal/api/contract_20261207043452_workspace-release-confirmation.go).
