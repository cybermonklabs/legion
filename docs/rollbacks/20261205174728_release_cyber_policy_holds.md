20261205174728_release_cyber_policy_holds, of dispatch://LINUX-2309, clears `claims.held_for` on every row and takes the outbox key `decided` off each supervise row, and touches none of the six, so the block holds over it and leaves the column standing, which the release before names in each read and write of a claim.
Its way back changes no row, since the release before reads each claim it held for `cyber_policy` as one failed under `provider_error` and holds none, and reads a start with no `decided` as one nobody decided; it deletes the version row alone, so the roll-forward runs the migration again over a `held_for` and a `decided` that release wrote meanwhile.
With every daemon using this database stopped, first run `20261205170634_claim_role_entries`, `20261204223521_plan_added`, `20261204140411_claim_start_plan_task`, `20261204104442_task_pull_request_kinds`, `20261204062900_join_wait`, `20261128145838_idle_decline_claim` and `20261128145835_pod_wake_backstop_claim`, then `20261203182606_release_suspends_claims`, then `20261203182604_pod_resume_claim`, then `20261203131223_step_suspension_and_delivery_agent`, then `20261205224500_pod_releases_issue_suspending`, then `20261205212853_claim_launch_failure_times`, then `20261201154351_admission_rank`, then claim start (`20261205154717_claim_starting_since`), then cap prompt (`20261204085751_cap_prompt`), in that order where the rollback runs them.
The pod-releases index and admission-rank table have no way back and remain in place.
Run this release-holds way back next, before the older releases.
Newest means the newest to reach main, not the largest migration stamp.
Stop every daemon using this database before you run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`:

```sql
begin;
delete from schema_version where version = 20261205174728;
commit;
```
