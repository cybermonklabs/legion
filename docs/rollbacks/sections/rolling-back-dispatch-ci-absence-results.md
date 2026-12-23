# Rolling back Dispatch's CI absence results

Before an older Dispatch build serves, quarantine results recorded for a check whose named CI job did not run. An older build reads these as ordinary results. It can remove `ci_check` from the verification document and stop reading the job at other commits.

Deployment operators leave `DISPATCH_CI_ABSENCE_WRITES` off until the configured rollback image can read fallback records and settle their supersession by check-run ID. Before rolling back across that boundary, turn the setting off and run the quarantine below.

Run [`rollback-ci-absence-results.sql`](../../../packages/envoy/scripts/rollback-ci-absence-results.sql) against the Dispatch database as the migration owner. Use `psql -v ON_ERROR_STOP=1 -f` with the file path. Do not start the older build unless this command commits.

The script copies each fallback result, its superseding check-run ID and outcome to `dispatch_ci_result_archive`. It also copies the retraction, if present. It removes the live rows and marks their check states for recomputation. It leaves ordinary results, the event history, and the migration version in place. It prevents current builds from writing a new fallback during the rollback. If the script cannot get its table locks, it rolls back without changing data. Retry before starting the older build.

When a build that supports CI absence serves again and the older build is gone, run this statement as the migration owner to re-enable fallback writes:

```sql
ALTER TABLE check_results DROP CONSTRAINT IF EXISTS check_results_ci_absence_rollback;
```

Do not copy old results back into the live table. The archived proof belongs to the repository, commit, and check version recorded in the row, not the check's present head. Run the check again and record its result against the current head.
