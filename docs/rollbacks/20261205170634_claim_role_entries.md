20261205170634_claim_role_entries, of dispatch://INFRA-4113, adds `claims.role_entries`, `{}` on existing claims, and `pending_task_deliveries.role`, blank on existing deliveries.
The phase-entry rollback does not touch the columns.
When rolling back past this migration, drop the two columns and delete its version row as [Rolling back the entries of the other roles a claim works](#rolling-back-the-entries-of-the-other-roles-a-claim-works) describes.
Run each way back below only where the store recorded its migration and the destination release does not hold it.
Follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`.
This way back follows `20261206214137_task_attestations` and precedes `20261204223521_plan_added`.
Finish that release's ways back before older main releases: next change follows repo, pull requests by repository and number, step commits, the status-write-ids conversion for each project, then sign-off wake.
The release claims, pod resume claim, step suspension, production check of each merge and older ways back follow in their pages' release order, never sorted by stamp.

# Rolling back the entries of the other roles a claim works

Phase entries are numbered per role, and a keyed agent works the steps of every role its key names in one claim.
`claims.role_entries` keeps, by role, the entry the claim was given and the entry its worker took of each role other than the claim's own, and `pending_task_deliveries.role` the role of a pending task of such a role.
The earlier release names neither column, so it runs with them in place, but a delivery it writes over one of another role would keep that role, so the way back drops both.
A claim of two roles then reads under the earlier release by the one entry `claims.given_entry` holds, as it did before this migration.

Stop all daemons that share the database.
Run the way back in the header of `20261205170634_claim_role_entries.up.sql`, the last paragraph of that header, in one `psql` session.
Run it after the way back of `20261206214137_task_attestations` and before that of `20261204223521_plan_added`, as the order above gives.
Rolling forward adds both columns again, empty.
