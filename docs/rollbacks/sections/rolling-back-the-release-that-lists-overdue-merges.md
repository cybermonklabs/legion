# Rolling back the release that lists overdue merges

A controller tick can include `stalledMerges`, the merge tasks that still look open and overdue in the daemon's record.
An earlier daemon does not recognize this field in a queued controller notice and cannot send that notice.

Stop the daemon of the project that rolls back.
Replace `<PROJECT>` with that project's key from `legion.yaml`.

```sql
update outbox
set payload = payload - 'stalledMerges'
where kind = 'controller_notice'
  and payload->>'kind' = 'tick'
  and payload ? 'stalledMerges'
  and issue = '<PROJECT>';
```

This keeps the rest of each tick notice and does not change any task or pull request record.
