# Rolling back the release that holds a production check its closed tree cannot start

This release tells the project's controller when a closed tree cannot start a production check's role or its pod needs operator action before it can be replaced.
It queues a `controller_notice` row with payload kind `production-check-held`.
A `check_wake` row with `recheckHold` checks whether the role can start before it opens a new look.
An earlier daemon cannot decode the notice kind or the recheck field.
Delete those rows first so the earlier daemon does not retry them.

Stop the project's daemon before pinning the earlier image.
Replace `<PROJECT>` with the project key from `legion.yaml`, such as `LEGION`.
Run this statement with the daemon stopped:

```sql
delete from outbox
where split_part(issue, '-', 1) = '<PROJECT>'
  and ((kind = 'controller_notice' and payload->>'kind' = 'production-check-held')
    or (kind = 'check_wake' and payload->>'recheckHold' = 'true'));
```

The controller will not receive the deleted notices.
This statement changes neither a production check nor its bound.
Without the recheck row, an open held check waits for its existing bound.
If the earlier daemon cannot run the last look and receives no report, the check closes as not run.
