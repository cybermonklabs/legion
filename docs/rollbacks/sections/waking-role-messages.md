# Rolling back waking role messages

An earlier daemon does not decode the `wake` field of a role message. Stop the daemon and remove the queued waking messages before starting the earlier image:

```sql
delete from outbox where kind = 'role_message' and payload ? 'wake';
```

The earlier daemon ignores the `stuckAsked` key in review decisions. It needs no database migration.
