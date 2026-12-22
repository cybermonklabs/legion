# Rolling back the release that publishes attestations

This release queues an `attestation_record` row for each write of `task_attestations`, and for each attestation a carried plan copies to a new generation (`AttestationRecord` in `record/outbox_dispatch.go`, `PutAttestation` and `CarryPlan` in `record`).
It also writes each task's attesters on every `plan_record` row: each task of the row's `tasks` carries `attesters`, the steps of the plan that attest its work, `[]` for none (`PlanRecordTask` in `record/outbox_dispatch.go`).
The release before puts `attestation_record` in no outbox lane (`laneKinds` in `record/outbox.go`), so it never decodes or runs such a row: one left in place would wait through the rollback and be sent at the roll forward.
It decodes a `plan_record` row strictly (`DisallowUnknownFields` in `record/outbox.go`), with no `attesters` in its `PlanRecordTask`, and a decode error is no permanent refusal (`permanentRefusal` in `internal/daemon/outbox.go`), so each plan row that carries `attesters` fails at every attempt and is retried on its backoff until the roll forward.
This change runs no migration and changes no column, so no dump and no `alter table` belong here.

Deploy Dispatch first, then the daemon.
A Dispatch of the release before has no attestation route, and its router answers 404, which the outbox's row waits on (`execute` in `internal/daemon/outbox.go`) until Dispatch rolls.
It ignores `attesters`, a member its plan write does not declare, so it stores each plan this release's daemon writes to it with every task's attesters not recorded.
Dispatch's check of a Legion pull request will refuse a plan whose attesters are not recorded, once it reads them.
A run that takes no task attestations (`run_retros.task_attestations` false, or no plan rows) publishes no attesters either, so its plan reads as not recorded and the check will fail closed for as long as the run stands, so a repository that requires the check holds that run's pull requests until a later run of the issue replaces it.
No repository may require Dispatch's check of a pull request for a project until that project's daemon runs this release and has written the plan of each run that check gates: a run whose plan an earlier release wrote has no attesters in Dispatch until Legion takes a later version of its plan.
No repository may require the check for a project while a run of that project without task attestations (`run_retros.task_attestations` false, or no plan rows) is open.
Do not require the check while an open run's plan or the project's `default_steps` leaves an implementation task without an attesting step.
That task publishes `[]`, so the check would require no attestation.
Checking new plan input does not update plans already in force.
Do not require the Dispatch check until replacing a task cannot reuse an earlier verdict and replay cannot attach the verdict to a different role's step record.
At each boot this release queues the attestations of each open run that no queued row writes (`QueueOpenAttestations` in `record/attestations.go`), so an attestation an earlier release wrote reaches Dispatch at the first boot of this release.

Before rolling back a project's daemon, stop requiring the Dispatch check in every repository that project serves.
The earlier daemon can revoke a pass without publishing the revocation, so Dispatch could still read the old pass during the rollback.

At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [attestation_record_way_back.sql](../../../packages/daemon/internal/store/attestation_record_way_back.sql) once, with `<PROJECT>` the key of the project whose daemon rolls back.
It deletes each queued `attestation_record` row of that project, and takes `attesters` off each task of each queued `plan_record` row of that project, leaving the rest of the row as it was.
The outbox is shared by every project's daemon on the database, so both statements filter on `project`, the stored column that derives the project key from the issue key.
Both statements commit together, so a failed plan update leaves the queued attestation records intact.
A second run changes nothing.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/attestation_record_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/attestation_record_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

The attestation rows are deleted, though the release before would leave them alone, because it still writes `task_attestations` and queues no record of them: a row left in place would send Dispatch, at the roll forward, a fact the daemon may since have replaced.
The daemon's own `task_attestations` rows stay, so its completion rules read them as before.
What the rollback costs is each attestation whose write had not reached Dispatch, and each one the release before writes: nothing sends it while the release before runs, so Dispatch's check of the pull request that carries its task finds it missing, or finds the fact Dispatch held at the rollback, until the roll forward's first boot queues the attestations of each open run (`QueueOpenAttestations`).
The plan rows are stripped rather than deleted, as the needs' way back strips them ([Rolling back the release that records each task's needs](rolling-back-the-release-that-records-each-tasks-needs.md#rolling-back-the-release-that-records-each-tasks-needs)): a stripped row is the write the release before would have made.
