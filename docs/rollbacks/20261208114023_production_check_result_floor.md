20261208114023_production_check_result_floor adds `production_checks.result_floor`, which the phase-entry block leaves standing, and has its own [Rolling back the production-check result floor](#rolling-back-the-production-check-result-floor) section.
The floor records the Dispatch event-log position read before a closing fail report or a retained-merge assessment's final pending report.
Results within that prefix cannot request another assessment of the retained merge.
Existing checks receive 0, which means unknown.
The migration adds no table or outbox kind.

## Rolling back the production-check result floor

Run this rollback where the store recorded the migration and the destination release does not hold it.

1. Stop every daemon that uses the database.

2. Run the transaction below with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`, as the [migration header](../../packages/daemon/internal/store/migrations/20261208114023_production_check_result_floor.up.sql) specifies.

3. Complete the older release rollbacks before starting the earlier daemon.

Run this rollback before every older release's rollback, regardless of migration timestamps.
The transaction drops only `production_checks.result_floor` and this migration's version row.
An earlier binary can use the database with the column present because its statements do not read or write it.
Removing the version row makes the reported schema version match that earlier release.

```sql
begin;
alter table production_checks drop column if exists result_floor;
delete from schema_version where version = 20261208114023;
commit;
```

## Roll-forward

The next migration run adds the column again at 0 on every check.
The previous floors are lost.
A delayed result recorded before an earlier closing report can therefore request one assessment.
That assessment's closing report establishes a new floor.
