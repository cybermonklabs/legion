20261203194600_status_count_owners adds `issues.status_owner`, `issues.status_unlink`, and `issues.gate_mark_owner` to track which status write owns a counted status or a provisional gate mark.
`issues.status_replay` keeps a later caller's decision while a request it dropped can still write to Dispatch.
The partial index `issues_gate_mark_owner` covers only issues with a provisional gate mark.
The phase-entry rollback block changes none of these columns.
Run the project's SQL in [Rolling back the release that stores no tree](../kubernetes.md#rolling-back-the-release-that-stores-no-tree).
The first statements also appear in this migration's header and are not a separate operator step.
The block deletes queued status writes with options and any phase write queued by one of those returns on its own issue or an ancestor it moved.
It restores each status that a deleted row still owns to `issues.dispatch_status`.
An issue with no Dispatch status reading keeps its counted status.
It keeps each issue's recorded phase.
It removes provisional gate marks and clears their owners and the owners of counted statuses.
It clears saved decisions and the markers for open plain status attempts.
The rest of the per-project block removes `tracksCount` from status writes that remain queued.
It keeps permanent gate marks.
The columns, index, and migration version stay in place.
The store reports its highest recorded version: `20261204000300` while the delivery branch migration remains, or `20261203194600` once all four task migrations are removed.
The index has no entry for an issue whose provisional mark the rollback clears.
The earlier daemon does not read or write these columns.
Its inserts take the defaults.
On roll-forward, the daemon tracks ownership of new writes.

For a queued status row without `tracksCount`, the daemon uses the earlier status comparison when undoing a dropped row's option.
It never undoes a count that has a recorded owner on behalf of such a row.
