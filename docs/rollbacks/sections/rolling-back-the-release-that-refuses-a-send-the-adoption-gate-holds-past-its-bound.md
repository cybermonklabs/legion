# Rolling back the release that refuses a send the adoption gate holds past its bound

This release bounds a phase task's hold by the adoption gate with `worker_background_hours`, counted from the start of the hold ([Troubleshooting](../../site/src/content/docs/legion/troubleshooting.md), "A phase task the adoption gate holds past `worker_background_hours` has its send refused, and the controller is told").
Past the bound, each decision that still holds the task refuses its send, and the refusal is written on the task's record of failed sends, which `read_state` serves as `sendFailures` and `lastSendError`.
It also tells the project's controller, in a controller notice of a new kind, `adoption-refused`.
It adds no migration, no outbox kind and no contract entry: each notice is a `controller_notice` outbox row whose payload's `kind` is `adoption-refused`, and each refusal is written in the columns `pending_task_deliveries.send_failures`, `last_send_failure_at` and `last_send_error`, which earlier releases already write and read.
An earlier release refuses a controller notice of a kind it does not know (`record.DecodeOutboxPayload`, `unknown controller notice kind`), and its runner retries such a row on its backoff for ever.
While it does, the row holds every later status write and notice of its issue behind it, the controller's wakes among them.
Run this with the daemon of the project that rolls back stopped, before its earlier image is pinned, with `<PROJECT>` replaced by the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`:

```sql
-- The notices to the controller of a send the adoption gate refused past its bound.
delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'adoption-refused'
  and split_part(issue, '-', 1) = '<PROJECT>';
```

Each deleted row is a notice the controller never gets: the task it names still waits under the earlier release, which holds it with no bound, as it did before.
A task's record of failed sends keeps the refusals this release wrote until a send of the task reaches a turn, which clears it under either release.
This release records each notice it told as a row of `processed_events`, whose id is `adoption-refused:<claim>:<launch>:<delivery>:<period>:<start of the hold>`.
An earlier release reads no such row, so the rollback needs no statement for those rows.
