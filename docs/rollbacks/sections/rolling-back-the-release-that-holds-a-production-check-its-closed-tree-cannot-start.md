# Rolling back the release that holds a production check its closed tree cannot start

This release tells the project's controller when a closed tree cannot start a production check's role or its pod needs operator action before it can be replaced.
It queues a `controller_notice` row with payload kind `production-check-held`, with no new migration or outbox kind.
An earlier daemon cannot decode that notice kind and will retry the row, which prevents later writes on the issue's board lane from running in order.

Stop the project's daemon before pinning the earlier image.
Replace `<PROJECT>` with the project key from `legion.yaml`, such as `LEGION`.
Run this statement with the daemon stopped:

```sql
delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'production-check-held'
  and split_part(issue, '-', 1) = '<PROJECT>';
```

The controller will not receive the deleted notices.
This statement changes neither a production check nor its bound.
If the earlier daemon cannot run the last look and receives no report, the check closes as not run.
