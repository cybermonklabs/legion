20261203030000_merged_into_issue_base adds `pull_requests.merged_into_issue_base` and fills it on existing merges into recorded branches of another issue in the same project and repository; it touches none of the six, so the phase entry block holds over it (see [Rolling back the release that records stacked merges](#rolling-back-the-release-that-records-stacked-merges)).

A rollback of a store that the release that records stacked merges migrated, one that recorded `20261203030000_merged_into_issue_base`, runs the way back of [Rolling back the release that records stacked merges](#rolling-back-the-release-that-records-stacked-merges) before [the branch-refusals rollback](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good), with every daemon of the database stopped: it drops `pull_requests.merged_into_issue_base` and deletes that version's row.

## Rolling back the release that records stacked merges

Stop every daemon using this database before you run the block with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It drops the recorded decision and deletes the version row.
It keeps the recorded merges, the pending production check waits, and the production checks already opened.
If you upgrade again, the migration fills the decision from the pull request rows the store holds then.

```sql
begin;
alter table pull_requests drop column if exists merged_into_issue_base;
delete from schema_version where version = 20261203030000;
commit;
```
