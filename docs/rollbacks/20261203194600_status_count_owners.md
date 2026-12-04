20261203194600_status_count_owners adds `issues.status_owner`, `issues.status_unlink`, and `issues.gate_mark_owner` to track which status write owns a counted status or a provisional gate mark.
`issues.status_replay` keeps a later caller's decision while a request it dropped can still write to Dispatch.
The partial index `issues_gate_mark_owner` covers only issues with a provisional gate mark.
The phase-entry rollback block changes none of these columns.
Run the project's SQL in [Rolling back the release that stores no tree](../kubernetes.md#rolling-back-the-release-that-stores-no-tree).
The first statements are also shown below and in this migration's header.
Do not run them separately when you run the full per-project block.
Before deleting queued status writes with options, the block restores each status those rows still own to `issues.dispatch_status`.
An issue with no Dispatch status reading keeps its counted status.
It keeps each issue's recorded phase.
It removes provisional gate marks and clears their owners and the owners of counted statuses.
It clears saved decisions and the attempt markers for plain status writes.
The rest of the per-project block removes `tracksCount` from status writes that remain queued.
It keeps permanent gate marks.
The columns, index, and migration version stay in place.
The store still reports `20261203194600`, whether the rollback stops at main's phase step key or goes past it.
The index has no entry for an issue whose provisional mark the rollback clears.
The earlier daemon does not read or write these columns.
Its inserts take the defaults.
On roll-forward, the daemon tracks ownership of new writes.

```sql
-- Restore the counted statuses owned by queued option rows before deleting those rows.
update issues i set status = i.dispatch_status
  from outbox o where o.id = i.status_owner and i.project = '<PROJECT>'
    and split_part(o.issue, '-', 1) = '<PROJECT>' and o.kind = 'dispatch_status'
    and o.payload ?| array['includeChildren', 'unlinkChildren', 'includeParent']
    and i.dispatch_status <> ''
    and i.status is distinct from i.dispatch_status;
-- Take back provisional gate marks, leaving permanent gate marks.
update issues set holds_gate = holds_gate and gate_mark_owner is null,
    gate_mark_owner = null, status_owner = null, status_unlink = false
  where project = '<PROJECT>' and (gate_mark_owner is not null or status_owner is not null);
update issues set status_replay = null where project = '<PROJECT>' and status_replay is not null;
update outbox set attempt_body = null, attempt_number = null
  where split_part(issue, '-', 1) = '<PROJECT>' and kind = 'dispatch_status'
    and not (payload ?| array['includeChildren', 'unlinkChildren', 'includeParent'])
    and attempt_body is not null;
delete from outbox where split_part(issue, '-', 1) = '<PROJECT>' and kind = 'dispatch_status'
  and payload ?| array['includeChildren', 'unlinkChildren', 'includeParent'];
```

For a queued status row without `tracksCount`, the daemon uses the earlier status comparison when undoing a dropped row's option.
It never undoes a count that has a recorded owner on behalf of such a row.
