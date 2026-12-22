# Rolling back the release that publishes attestations

The daemon queues `attestation_record` rows for writes of `task_attestations` and replays saved publications under the new generation when it carries a plan (`PutAttestation` and `CarryPlan` in `record`).
It also writes each task's `attesters` on every `plan_record` row: the plan steps that attest its work, or `[]` if none are required (`PlanRecordTask` in `record/outbox_dispatch.go`).
The earlier daemon does not run `attestation_record` rows.
It cannot decode a `plan_record` row with `attesters` and retries the row until roll forward.
The procedure on this page changes only queued rows.
Follow the separate rollback instructions if the rollback also crosses the release that added [attestation block identities](../20261221211005_attestation_block_identity.md).

Deploy Dispatch first, then the daemon.
An older Dispatch returns 404 on attestation writes; the daemon keeps the rows queued until Dispatch is upgraded.
An older Dispatch also drops `attesters` from plan writes.
A missing list makes the check of a Legion pull request fail closed; it is not the same as `[]`.
A later write of the same plan version can fill a missing list (`workflowstore.PutPlan`).
Do not require the check for a project until both services run the release and the plan of each gated run has been published with its attesters and block identities.
Do not require it while that project has an open run without task attestations (`run_retros.task_attestations` is false, or the run has no plan rows), or an open plan leaves an implementation task without an attesting step, including through the project's `default_steps`.
An unattested task publishes `[]`, so the check would require no attestation.
Validation of new plans does not repair a plan already in force.

On boot, the daemon queues missing per-pull-request publications for the current generation of each open issue (`QueueOpenAttestations` in `record/attestations.go`).
It replays the last publication for each pull request, or rebuilds an older publication from the reporting step when the daemon recorded that step.
An older verdict with neither a saved publication nor a known reporting step stays local.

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
No verdict is sent while the earlier daemon runs, so Dispatch sees the last verdict it received, if any.
On roll forward, the first boot replays the saved publications and rebuilds eligible older publications.
The plan rows are stripped rather than deleted, as the needs' way back strips them ([Rolling back the release that records each task's needs](rolling-back-the-release-that-records-each-tasks-needs.md#rolling-back-the-release-that-records-each-tasks-needs)): a stripped row is the write the release before would have made.
