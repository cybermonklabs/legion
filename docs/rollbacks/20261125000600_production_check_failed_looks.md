20261125000600_production_check_failed_looks adds `production_checks.failed_looks` at its default, 0, and touches none of the six, so the block holds over it; a rollback past it runs the header's way back using the [rollback order](README.md#rollback-order), which strips `wakeAt` from queued `check_wake` rows, a key the earlier release refuses, drops the column and deletes its version row.
Stop every daemon of the database: `production_checks` holds every project's checks, and a daemon of this release still running would fail every fact that reads a check after the drop.

That release also carries #5303, so [its rollback](20261123224717_members_owed.md) applies too.
Use the [rollback order](README.md#rollback-order).
That store reports the highest version still recorded after the two blocks, #4392's `20261124182040`, which has no way back.
