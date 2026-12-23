# Rolling back the entries of the other roles a claim works

Phase entries are numbered per role, and a keyed agent works the steps of every role its key names in one claim.
`claims.role_entries` keeps, by role, the entry the claim was given and the entry its worker took of each role other than the claim's own, and `pending_task_deliveries.role` the role of a pending task of such a role.
The earlier release names neither column, so it runs with them in place, but a delivery it writes over one of another role would keep that role, so the way back drops both.
A claim of two roles then reads under the earlier release by the one entry `claims.given_entry` holds, as it did before this migration.

Stop all daemons that share the database.
Run the way back in the header of `20261205170634_claim_role_entries.up.sql`, the last paragraph of that header, in one `psql` session.
Run it in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
Rolling forward adds both columns again, empty.
