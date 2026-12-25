# Rolling back below ranked member restarts

A member that the flow limit defers keeps its restart obligation in `issues.flow_restart_owed`, and its root no longer lists it among the members it owes.
An earlier daemon reads neither, so it does not restart those members.
The way back of this migration drops the column, so a rollback that runs it with an obligation outstanding loses that restart.
The way back refuses while any obligation remains.

Before the rollback, drain the obligations on the current release:

1. Resume the project if it is paused: where `legion state` prints a `paused:` line, run `legion project resume --operator-token-file <file>`.
   A paused project's admission pass returns before it reads the line, so it clears no obligation, and the pause is a row of `project_pauses` that outlives a restart and that only a resume ends ([Pausing a project](../kubernetes/pausing-a-project.md#pausing-a-project)).
   Without the resume, the read in step 3 returns its rows however often you restart the daemon.
2. Remove each `flow_target_hours` entry from `legion.yaml`, and restart the daemon of each project on the database.
   After its boot catch-up, its admission pass clears each obligation and restarts the member through the ranked restart.
3. Check that no obligation remains.
   The read below must return no row:

   ```sql
   select key from issues where flow_restart_owed;
   ```

   While it returns a row, keep the current release running and read it again after the hold below has ended.

A row can stay after the restart while admission holds the member's tree: the pass keeps the obligation of a member whose tree's root it holds (`held` in `returnUntargetedRestarts`, `packages/daemon/internal/admit/flow_gate.go`).
Admission holds a root for one of two reasons, and the pass that the end of either hold runs clears the obligation:

- The boot's catch-up of that root has not applied.
  The boot holds each root that runs or waits on a person until it has read the Dispatch events of that root it missed (`holdForCatchUp` and `finishCatchUp`, `packages/daemon/internal/daemon/awaiting_catchup.go`).
  The boot ends that hold for every root before its log line `legion workflow boot stage` with `stage=admission`: until that line, the boot is still catching up.
- A Dispatch change to that root is not applied yet.
  Admission holds the change until the Dispatch consumer's acknowledged position reaches the stream position the daemon listed it at, and logs `admission reconcile: holding roots for the Dispatch consumer to reach a stream position` with `count`, `target` and `ack_floor` when the hold begins.
  A hold that has waited 2 minutes logs `admission: a hold has not released` with `waiting`, `target` and `ack_floor`, again every 5 minutes.
  The hold ends when the consumer's `ack_floor` reaches `target` or the consumer has no message left to deliver or acknowledge, and the daemon then logs `admission: the Dispatch consumer has caught up; releasing held roots`.

Then follow [the rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
It runs the transaction in the [migration header](../../packages/daemon/internal/store/migrations/20261223181831_flow_member_restarts.up.sql), which drops the column and its version row.
If the way back refuses with `drain the flow restart obligations`, start the current release again, as step 5 of that procedure says, and drain the obligations.
