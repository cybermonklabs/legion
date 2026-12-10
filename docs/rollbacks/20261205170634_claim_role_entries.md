20261205170634_claim_role_entries, of dispatch://INFRA-4113, adds `claims.role_entries`, `{}` on existing claims, and `pending_task_deliveries.role`, blank on existing deliveries.
The phase-entry rollback does not touch the columns.
When rolling back past this migration, drop the two columns and delete its version row as [Rolling back the entries of the other roles a claim works](#rolling-back-the-entries-of-the-other-roles-a-claim-works) describes.
First run the way back of each recorded migration with a higher version than this one that the target release does not hold, in descending version order.
Run this way back after them, before the way back of `20261204223521_plan_added` where the store recorded it, and before the ways back of other lower versions.

# Rolling back the entries of the other roles a claim works

Phase entries are numbered per role, and a keyed agent works the steps of every role its key names in one claim.
`claims.role_entries` keeps, by role, the entry the claim was given and the entry its worker took of each role other than the claim's own, and `pending_task_deliveries.role` the role of a pending task of such a role.
The earlier release names neither column, so it runs with them in place, but a delivery it writes over one of another role would keep that role, so the way back drops both.
A claim of two roles then reads under the earlier release by the one entry `claims.given_entry` holds, as it did before this migration.

Stop all daemons that share the database.
Run the way back in the header of `20261205170634_claim_role_entries.up.sql`, the last paragraph of that header, in one `psql` session, after the ways back of the higher versions and before those of lower versions.
Rolling forward adds both columns again, empty.
