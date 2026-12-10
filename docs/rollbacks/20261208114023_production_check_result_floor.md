20261208114023_production_check_result_floor adds `production_checks.result_floor`, which the phase-entry block leaves standing, and has its own [Rolling back the production-check result floor](#rolling-back-the-production-check-result-floor) section.
The floor records the Dispatch event-log position read before a closing fail report or a retained-merge assessment's final pending report.
Results within that prefix cannot request another assessment of the retained merge.
Existing checks receive 0, which means unknown.
The migration adds no table or outbox kind.

## Rolling back the production-check result floor

Run this rollback where the store recorded the migration and the destination release does not hold it.

1. Stop every daemon that uses the database.

2. Run [the request-asker way back](20261207090000_request_asker.md#rolling-back-the-release-whose-request-on-a-closed-issue-starts-one-next-change), where the rollback requires it.

3. Run the transaction below with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`, as the [migration header](../../packages/daemon/internal/store/migrations/20261208114023_production_check_result_floor.up.sql) specifies.

4. Complete the older release rollbacks before starting the earlier daemon.

Run this rollback next, before the remaining ways back below, regardless of migration timestamps.
Next run the way back of [`20261206031656_next_change_follows_repo`](20261206031656_next_change_follows_repo.md), then [`20261204192929_pull_requests_by_repository_and_number`](20261204192929_pull_requests_by_repository_and_number.md#rolling-back-the-release-that-keys-each-pull-request-by-its-repository-and-number), then [`20261208143936_step_commits`](20261208143936_step_commits.md#rolling-back-the-release-that-names-the-commits-of-each-steps-run), then [`20261207052802_status_write_ids`](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes) for each project that rolls back, then the way back in the header of `20261206053940_sign_off_wake.up.sql` ([its rollback page](20261206053940_sign_off_wake.md)), where the rollback runs them.
Then run the older releases' ways back in the order their rollback pages give, starting with `20261203182606_release_suspends_claims`.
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
