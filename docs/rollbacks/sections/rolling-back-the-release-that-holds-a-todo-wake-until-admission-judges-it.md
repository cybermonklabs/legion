# Rolling back the release that holds a todo wake until admission judges it

This release holds a controller `todo` notice in the outbox until an admission pass judges whether a slot is free.
The held row's `next_at` is `2100-01-01 00:00:00+00`, not a publication deadline.
Its payload is a normal controller todo notice, and its `created_at` is the original event's time.
This change adds no database migration.
An earlier daemon understands the payload but never releases a held row, which would suppress later todo notices for that project.

With the project's daemon stopped and before pinning the earlier image, run the statement below in `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
Replace `<PROJECT>` with the Dispatch key of the project rolling back.
Do not run this statement while that project's daemon is running.
It makes only that project's held controller todo notices due at their original event time plus 30 seconds.
The outbox is shared, so the project test uses `split_part(issue, '-', 1)`; project keys contain no hyphen.
The statement changes neither the issue nor the payload, and leaves other projects, other notice kinds and already-released rows untouched.
A second run changes nothing.
The earlier daemon publishes each released notice when it is due, or at its next outbox turn if the original due time has passed.

```sql
update outbox set next_at = created_at + interval '30 seconds'
  where kind = 'controller_notice' and payload->>'kind' = 'todo'
    and next_at = timestamptz '2100-01-01 00:00:00+00'
    and split_part(issue, '-', 1) = '<PROJECT>';
```
