# Rolling back the release that reminds architects of an overdue design gate

Earlier daemons cannot decode a `design-gate-overdue` notice.
One of these rows on retry backoff makes the earlier daemon's `GET /legion/v1/state` fail for the whole project: the state read decodes every waiting architect notice, not just the notices it displays.

Stop the project's daemon.
Before starting the earlier release, connect to PostgreSQL as described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand).
Replace `<PROJECT>` with the project key from `legion.yaml`, then run:

```sql
delete from outbox
where project = '<PROJECT>'
  and kind = 'notice'
  and payload->>'kind' = 'design-gate-overdue';
```

The outbox deletes finished rows.
This statement discards only the reminders still queued for that project; it leaves other notices and design-gate registrations intact.

Keep the remaining `slow-before-gate` marks in `architect_stalled_notices`.
The daemon clears a mark when it drops the last queued reminder because the root left `admitted` in the same run.
This rollback does not clear marks for the rows it deletes.
The earlier daemon still shows the stall in state.
It does not send a controller notice for a marked run, even if the rollback discarded that run's reminder.
