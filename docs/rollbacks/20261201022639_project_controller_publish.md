## Roll back controller publication

The migration's header carries its way back; this page holds the controller-binding steps that no migration can run.
Before starting a daemon that predates publication or switching to `dispatch_token_file`, stop all publishers for the affected project.
Before clearing the binding, confirm that Dispatch finished processing every publication already sent by those publishers.
A publication still in flight can restore a binding after a clear.
Do not proceed if you cannot confirm the requests have finished.
While Dispatch still serves the route, clear the binding with `PUT /api/v1/projects/<KEY>/controller` and `{"session":null}` on a credential that can write the project's issues.
A bearer that does not prove a session must also send its session actor in the body: `"actor":{"kind":"session","id":"<session-id>"}`.
Confirm that `GET` on the same route returns `session: null` before starting the earlier daemon.
That daemon cannot maintain the binding and ignores the new outbox kind.
Run the migration's way back, in its place among [the ways back of the rollback](../kubernetes.md#the-ways-back-a-rollback-runs), to discard pending publications with every publisher stopped before restoring an older kind check.
A broker-enabled daemon that supports publication queues the current controller at boot, even if no row was pending.
