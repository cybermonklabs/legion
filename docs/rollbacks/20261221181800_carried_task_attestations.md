20261221181800_carried_task_attestations keeps, in `issue_plans.carried_task_attestations`, the attestation rules a plan brings when a next change carries it with its run state.

## Rolling back the carried attestation rules

A version that adds a task while an issue verifies opens one next change, and the change carries the plan in force with each task where it stood.
The carry also writes the completion rules of the run the plan came from into this column, at the change's generation.
Until the change's own run starts, the plan reads its rules from this column, so a task carried waiting on a need that passed counts that need as done at the change's gate.
The run's row, written at its start, takes the same rules.
The column is nullable with no default: rows before the migration read null, and a daemon one release older names its columns of `issue_plans` in each read and write, so it runs on this database as it is.

Stop every daemon that uses the database.
Run the way back in the header of `20261221181800_carried_task_attestations.up.sql`, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md).
It drops `issue_plans.carried_task_attestations` and the migration's version row, and changes no other row.
A release before this one reads a run with no row as one that does not attest.
So after the rollback, a next change whose gate has not opened yet, and whose carried plan holds a task waiting on a need that passed and is not done, starts nothing at its gate.
A roll forward adds the column with every row null; a change carried before the roll forward reads its run's rules as before until its run starts.

The migration header is the authoritative executable way back; this page keeps no SQL copy.
