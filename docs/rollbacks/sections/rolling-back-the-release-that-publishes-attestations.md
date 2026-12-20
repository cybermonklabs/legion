# Rolling back the release that publishes attestations

This release queues an `attestation_record` row for each write of `task_attestations`, and for each attestation a carried plan copies to a new generation (`AttestationRecord` in `record/outbox_dispatch.go`, `PutAttestation` and `CarryPlan` in `record`).
It also writes each task's attesters on every `plan_record` row: each task of the row's `tasks` carries `attesters`, the steps of the plan that attest its work, `[]` for none (`PlanRecordTask` in `record/outbox_dispatch.go`).
The release before knows no `attestation_record` kind, and decodes a `plan_record` row strictly (`DisallowUnknownFields` in `record/outbox.go`) with no `attesters` in its `PlanRecordTask`.
A decode error is no permanent refusal for either kind (`permanentRefusal` in `internal/daemon/outbox.go`), so each such row still queued at the rollback fails at every attempt and is retried on its backoff until the roll forward.
This change runs no migration and changes no column, so no dump and no `alter table` belong here.

Deploy Dispatch first, then the daemon.
A Dispatch of the release before has no attestation route, and its router answers 404, which the outbox's row waits on (`execute` in `internal/daemon/outbox.go`) until Dispatch rolls.
It ignores `attesters`, a member its plan write does not declare, so it stores each plan this release's daemon writes to it with every task's attesters not recorded.
Dispatch's check of a Legion pull request refuses a plan whose attesters are not recorded, so no repository may require that check for a project until that project's daemon is on this release and has written its plans.
A later write of a plan at the same version fills attesters the plan holds none of (`PutPlan` in `workflowstore/plans.go`), so the daemon's next write of that plan records them.

At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [attestation_record_way_back.sql](../../../packages/daemon/internal/store/attestation_record_way_back.sql) once, with `<PROJECT>` the key of the project whose daemon rolls back.
It deletes each queued `attestation_record` row of that project, and takes `attesters` off each task of each queued `plan_record` row of that project, leaving the rest of the row as it was.
The outbox is shared by every project's daemon on the database, so the statements take the rows of the project that rolls back alone (`split_part(issue, '-', 1)` is a row's project, since a project key holds no hyphen).
A second run changes nothing.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/attestation_record_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/attestation_record_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

The attestation rows are deleted because the release before has no way to send them, and the daemon's own `task_attestations` rows stay, so its completion rules read them as before.
What the rollback costs is each attestation whose write had not reached Dispatch: Dispatch's check of the pull request that carries its task finds it missing and fails, until the roll forward attests the task again.
The plan rows are stripped rather than deleted, as the needs' way back strips them ([Rolling back the release that records each task's needs](rolling-back-the-release-that-records-each-tasks-needs.md#rolling-back-the-release-that-records-each-tasks-needs)): a stripped row is the write the release before would have made.
