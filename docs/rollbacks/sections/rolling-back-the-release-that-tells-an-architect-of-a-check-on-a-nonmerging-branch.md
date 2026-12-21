# Rolling back the release that tells an architect of a check on a nonmerging branch

This release tells an issue's architect, as a notice of its own, `verification-branch-entry`, when a person's approved Verification check names the branch of a task of the plan in force that does not merge by itself (`workflow.Engine.tellNonMergingBranches`).
It checks on approval and reads the latest person-approved Verification version again when a plan with such a task comes into force. It tells the architect only once for each document, check, branch and task, and changes no plan, step or phase.

The release before this one decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields`), and its list of notice kinds has no `verification-branch-entry`.
It refuses a queued `verification-branch-entry` row at every attempt, and that row retries for ever on its issue's lane.
So a rollback deletes those rows of the project that rolls back while that project's daemon is stopped.
Stop the daemon of the project that rolls back, then run the statement below in one `psql` session (`PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1`), with `<PROJECT>` the key of that project.
It lists, then deletes, the queued `verification-branch-entry` rows of that project and no row of another project:

```sql
select issue, payload->>'reason' from outbox where kind = 'notice' and payload->>'kind' = 'verification-branch-entry' and split_part(issue, '-', 1) = '<PROJECT>';
delete from outbox where kind = 'notice' and payload->>'kind' = 'verification-branch-entry' and split_part(issue, '-', 1) = '<PROJECT>';
```

The earlier release also has no lane for `verification_branches_read`, the read queued when a plan comes into force.
List the affected issues and delete their queued reads before the earlier release starts.
Rolling forward does not queue those reads again. The affected issues wait for a new approval or a plan that makes a task newly nonmerging.

```sql
select distinct issue from outbox where kind = 'verification_branches_read' and split_part(issue, '-', 1) = '<PROJECT>' order by issue;
delete from outbox where kind = 'verification_branches_read' and split_part(issue, '-', 1) = '<PROJECT>';
```

Then start the release before.
The delete costs the architect of each deleted notice its word of that check; the check itself still holds the issue's close, which the architect reads in the issue's close wait.
The receipt of each check stays in `processed_events` (source `verification-branch-entry-told`), a check of a deleted notice included, and the release before never reads it, so after the roll-forward none of those checks is told again: give the architect of each deleted notice the `reason` the `select` listed.
This change writes no column and runs no migration, so no dump and no `alter table` belong here.
