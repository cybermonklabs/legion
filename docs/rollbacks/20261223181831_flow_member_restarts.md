# Rolling back below ranked member restarts

A member that the flow limit defers keeps its restart obligation in `issues.flow_restart_owed`, and its root no longer lists it among the members it owes.
An earlier daemon reads neither, so it does not restart those members.
The way back of this migration drops the column, so a rollback that runs it with an obligation outstanding loses that restart.
The way back refuses while any obligation remains.

Before the rollback, drain the obligations on the current release:

1. Remove each `flow_target_hours` entry from `legion.yaml`, and restart the daemon of each project on the database.
   After its boot catch-up, its admission pass clears each obligation and restarts the member through the ranked restart.
2. Check that no obligation remains.
   The read below must return no row:

   ```sql
   select key from issues where flow_restart_owed;
   ```

   While it returns a row, keep the current release running and read it again.

Then follow [the rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
It runs the transaction in the [migration header](../../packages/daemon/internal/store/migrations/20261223181831_flow_member_restarts.up.sql), which drops the column and its version row.
If the way back refuses with `drain the flow restart obligations`, start the current release again, as step 5 of that procedure says, and drain the obligations.
