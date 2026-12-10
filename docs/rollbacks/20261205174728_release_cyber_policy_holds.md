20261205174728_release_cyber_policy_holds, of dispatch://LINUX-2309, clears `claims.held_for` on every row and takes the outbox key `decided` off each supervise row, and touches none of the six, so the block holds over it and leaves the column standing, which the release before names in each read and write of a claim.
Its way back changes no row, since the release before reads each claim it held for `cyber_policy` as one failed under `provider_error` and holds none, and reads a start with no `decided` as one nobody decided; it deletes the version row alone, so the roll-forward runs the migration again over a `held_for` and a `decided` that release wrote meanwhile.
Run each way back only where the store recorded its migration and the destination release does not hold it.
With every daemon using this database stopped, first run the way back of each recorded migration with a higher version than `20261207052831_step_runs` that the destination release does not hold, in descending version order, and then [the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step).
Then run the ways back of `20261207052802_status_write_ids` and `20261206214137_task_attestations`, in that order, where the rollback runs them, and then [the sign-off-wake way back](20261206053940_sign_off_wake.md).
Then run `20261203182606_release_suspends_claims`, `20261203182604_pod_resume_claim` and `20261203131223_step_suspension_and_delivery_agent`, in that order.
Next run `20261207001429_production_check_of_each_merge`, then `20261205212853_claim_launch_failure_times`, then this release-holds way back, before claim start (`20261205154717_claim_starting_since`), cap prompt (`20261204085751_cap_prompt`) and the older releases, in that order.
Newest means the newest to reach main, not the largest migration stamp.
Stop every daemon using this database before you run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`:

```sql
begin;
delete from schema_version where version = 20261205174728;
commit;
```
