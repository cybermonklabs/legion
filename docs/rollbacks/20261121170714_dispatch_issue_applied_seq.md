20261121170714_dispatch_issue_applied_seq adds `dispatch_issues.applied_seq` at its default, 0, and touches none of the six, so the block holds over it.
A rollback past it runs the header's way back using the [rollback order](README.md#rollback-order), which drops the column and deletes its version row.
Stop every daemon of the database: `dispatch_issues` holds every project's rows, and a daemon of this release still running for another project would fail every issue event after the drop.

A rollback of a store that #4903's release migrated runs the header's way back for `20261121170714_dispatch_issue_applied_seq` using the [rollback order](README.md#rollback-order).
It deletes that version's row.
