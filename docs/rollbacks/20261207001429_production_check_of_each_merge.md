20261207001429_production_check_of_each_merge, of dispatch://INFRA-4116, fills `openedAt` into each queued `check_bound` row, keys `production_checks` by `(issue, opened_at)` and adds `production_checks.task`; the phase-entry block touches none of these; a rollback past it runs [Rolling back the release that keeps a production check for each merge](#rolling-back-the-release-that-keeps-a-production-check-for-each-merge), its own section, after the way back of each recorded migration with a higher version than `20261207052831_step_runs` that the destination release does not hold, in descending version order, 20261208143936_step_commits among them, then `20261207052831_step_runs` ([the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step)), then the ways back of 20261206031656_next_change_follows_repo, 20261204192929_pull_requests_by_repository_and_number, [20261207052802_status_write_ids](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes) for each project that rolls back, 20261206053940_sign_off_wake, 20261203182606_release_suspends_claims, 20261203182604_pod_resume_claim and 20261203131223_step_suspension_and_delivery_agent, whose releases reached main later, where the rollback runs them, and before the way back of every other older migration.

## Rolling back the release that keeps a production check for each merge

Stop every daemon on the database before running this block.
First run the way back of each recorded migration with a higher version than `20261207052831_step_runs` that the destination release does not hold, in descending version order, `20261208143936_step_commits` among them, then [the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step), then the next-change-follows-repo, pull-requests-by-repository-and-number and status-write-ids ways back, then [the sign-off-wake way back](20261206053940_sign_off_wake.md), then the release claims', pod resume claim's and step suspension's ways back, before this block.
Run each only where the store recorded it and the destination release does not hold it.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
Save the list of issues and generations from the first query before the block deletes older checks.
After rollback, set each listed issue whose checks did not all pass to `todo` in Dispatch.
The earlier daemon keeps one production check per issue.
It can otherwise close an issue without all of the passes this release requires.

```sql
begin;
select issue, generation, count(*) from production_checks group by issue, generation having count(*) > 1;
delete from production_checks old using production_checks newer
where old.issue = newer.issue and old.opened_at < newer.opened_at;
alter table production_checks drop constraint production_checks_pkey, add primary key (issue);
alter table production_checks drop column task;
delete from outbox b where b.kind = 'check_bound' and b.payload ? 'openedAt' and not exists (
  select from production_checks c where c.issue = b.issue and c.opened_at = (b.payload->>'openedAt')::timestamptz
);
update outbox set payload = payload - 'openedAt' where kind = 'check_bound' and payload ? 'openedAt';
delete from schema_version where version = 20261207001429;
commit;
```

The header of `20261207001429_production_check_of_each_merge.up.sql` carries the same block.
It keeps `generation` and the retained check's look id, and restores the earlier daemon's bound payload for that check.
The earlier daemon does not refuse an unnamed look report in `verifying` as `CHECK_LOOK_NOT_SERVED`; the request takes the phase path.
