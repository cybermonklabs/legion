20261208121431_force_start_decisions adds the table `force_start_decisions`, with one immutable decision per Dispatch Force start request id, and the outbox kind `force_start_publish`, which publishes that decision to Dispatch ([Rolling back Force start decisions](#rolling-back-force-start-decisions)).
The table's checks refuse a decision whose request id, project or issue in its JSON is absent, null or different from the row's columns, whose action is not `force-start`, or whose result state is not `started` or `refused`.
A trigger refuses every update and delete of a decision.
The migration does not change the run-permit columns.

## Rolling back Force start decisions

Stop the selected project's daemon before rollback.
Publish its pending decisions with this release before starting an earlier release.
Dispatch can recover those decisions after the request deadline.

If publication must be abandoned, replace `<PROJECT>` and run this block with the daemon stopped:

```sql
begin;
delete from outbox
where kind = 'force_start_publish' and split_part(issue, '-', 1) = '<PROJECT>';
commit;
```

The block removes only that project's pending publication rows.
It does not undo a started run or remove its permit, task, phase entry, claim or admission slot.
Keep the immutable decision table, the outbox kind and the migration version.
Other projects may still use them.
Never delete a committed decision to make an earlier daemon read it.
An earlier daemon ignores the new Dispatch request event and cannot report a start for it.
Restore this release to process new requests.
Requests whose deadline passed before a decision receive an expired refusal, not a late start.
For a rollback that also clears run permits, apply the separate run-permit guide without deleting these decisions.

A rollback that also runs [the outbox-kinds way back](../kubernetes.md#the-ways-back-a-rollback-runs) restores `force_start_publish` before its foreign key is added, then keeps the kind in the replacement check before dropping `outbox_kinds`.
It keeps the immutable decisions and this migration's version.
On roll forward, `20261203030347_outbox_kinds` restores `force_start_publish` when this migration's version is recorded or `force_start_decisions` still exists, even when no publication is queued.
Any publication left queued survives that reapplication intact.
