# Rolling back the release that reports a permanent boundary refusal

This release queues a `boundary_refused` notice to an issue's architect or the project's controller.
The daemon queues these notices for Dispatch writes and reads, GitHub issue and project operations, and broker operations.
An earlier release cannot decode a notice of this kind.
It retries the notice forever, and the notice can fail reads of the project's state.
Stop the daemon for the project being rolled back before you run this statement.
Replace `<PROJECT>` with that project's key and run the statement before you pin the earlier image:

```sql
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'boundary_refused'
  and split_part(issue, '-', 1) = '<PROJECT>';
```

Each deleted row removes one pending notice.
The refusal stays in the daemon log.
The release adds no database schema change.
Leave the deduplication rows in `processed_events` in place.
