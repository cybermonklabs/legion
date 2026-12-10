20261205170634_claim_role_entries, of dispatch://INFRA-4113, adds `claims.role_entries`, `{}` on existing claims, and `pending_task_deliveries.role`, blank on existing deliveries.
The phase-entry rollback does not touch the columns.
When rolling back past this migration, drop the two columns and delete its version row as [Rolling back the entries of the other roles a claim works](#rolling-back-the-entries-of-the-other-roles-a-claim-works) describes.
Run each way back below only where the store recorded its migration and the destination release does not hold it.
First run these ways back, in this order:

1. `20261209072212_children_wait_owner`.

2. `20261208231848_step_run_waits`.

3. `20261207052831_step_runs`.

4. `20261207052802_status_write_ids`, whose conversion runs for each project as its own section gives it.

5. `20261206214137_task_attestations`.

Then run these five ways back, in descending version order:

1. This way back.

2. `20261204223521_plan_added`.

3. `20261204140411_claim_start_plan_task`.

4. `20261204104442_task_pull_request_kinds`.

5. `20261204062900_join_wait`.

Only then run the older releases' ways back, in the order their own pages give, never sorted by stamp.
That order starts with [the sign-off-wake way back](20261206053940_sign_off_wake.md), then the release claims', pod resume claim's and step suspension's.
Next comes that of `20261207001429_production_check_of_each_merge`, and then the older ones.

# Rolling back the entries of the other roles a claim works

Phase entries are numbered per role, and a keyed agent works the steps of every role its key names in one claim.
`claims.role_entries` keeps, by role, the entry the claim was given and the entry its worker took of each role other than the claim's own, and `pending_task_deliveries.role` the role of a pending task of such a role.
The earlier release names neither column, so it runs with them in place, but a delivery it writes over one of another role would keep that role, so the way back drops both.
A claim of two roles then reads under the earlier release by the one entry `claims.given_entry` holds, as it did before this migration.

Stop all daemons that share the database.
Run the way back in the header of `20261205170634_claim_role_entries.up.sql`, the last paragraph of that header, in one `psql` session.
Run it after the way back of `20261206214137_task_attestations` and before that of `20261204223521_plan_added`, as the order above gives.
Rolling forward adds both columns again, empty.
