20261201022639_project_controller_publish adds the controller publication outbox kind and allows one pending publication per project.

## Roll back controller publication

20261201022639_project_controller_publish extends `outbox_kind_check` to accept `project_controller_publish` and adds a partial unique index that allows one pending publication per project.
It touches none of the phase-entry block's six columns.
Keep the additive schema on rollback unless the rollback restores or reruns an older kind check.
Before starting a daemon that predates publication or switching to `dispatch_token_file`, stop all publishers for the affected project.
Before clearing the binding, confirm that Dispatch finished processing every publication already sent by those publishers.
A publication still in flight can restore a binding after a clear.
Do not proceed if you cannot confirm the requests have finished.
While Dispatch still serves the route, clear the binding with `PUT /api/v1/projects/<KEY>/controller` and `{"session":null}` on a credential that can write the project's issues.
A bearer that does not prove a session must also send its session actor in the body: `"actor":{"kind":"session","id":"<session-id>"}`.
Confirm that `GET` on the same route returns `session: null` before starting the earlier daemon.
That daemon cannot maintain the binding and ignores the new outbox kind.
To discard a pending publication for one project, delete only its `project_controller_publish` row, whose `outbox.issue` is the bare project key.
If the store recorded `20261201022639` and the rollback restores or reruns an older `outbox_kind_check`, stop all daemons and publishers that use the database.
Run the newer releases' ways back first, in the order their guides give, including `20261203093000_outbox_kind_agent_message` after `20261203110224_claim_session_agent` and before `20261203085337_phase_step_key`.
Run the ways back of `20261203030347_outbox_kinds`, `20261202072700_pull_requests_by_task`, `20261202072600_task_copies`, `20261201223438_merged_new_work` and `20261201223437_done_by_checks` for any of those versions the store recorded, each after the newer releases' ways back, as [Rolling back the release that keeps the outbox's kinds in a table](20261203030347_outbox_kinds.md#rolling-back-the-release-that-keeps-the-outboxs-kinds-in-a-table) says.
Then run this transaction before the older rollback steps:

```sql
begin;
delete from outbox where kind = 'project_controller_publish';
drop index if exists outbox_project_controller_publish_project_unique;
delete from schema_version where version = 20261201022639;
commit;
```

`20261201022639` has no way back of its own.
Deleting its version row makes roll-forward reapply its kind check, and dropping the index lets that migration recreate it.
A broker-enabled daemon that supports publication queues the current controller at boot, even if no row was pending.
