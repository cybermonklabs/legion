# Rolling back the release whose testing move follows Dispatch's check states

This release moves an issue out of `testing` by the states Dispatch publishes for the issue's `before_merge` checks as `check.state_changed` events, where the tester's `test` record carries a check states serial.
The daemon keeps the `check_states_serial` of that record on the tester's row, and the move waits until it holds the issue's state events through that serial.
A serial is either absent or a number, and the daemon keeps it as Dispatch sent it: an absent serial stays absent on the row, and a serial 0 stays 0.
A serial 0, which a Dispatch that stores serials writes on a test record of an issue with no state event yet, is still a serial: the check states decide that report, and the wait for state events passes at once.
A tester's completion whose `test` record carries no serial is decided by the tester's verdict, as in the release before; the Dispatch built from the same commit stores no serial on any test record, so against it every tester's verdict still decides.
A tester may name the implementation inputs that failed and the step its task returns to, which the daemon keeps on the tester's row until the states or that verdict decide.
The notices this release writes keep no verdict of a testing step: neither the tester's nor that of a role the issue's plan defines with the type testing.
Every other role's notice keeps its step's `verdict` as the release before stores it.
`20261220145250_phase_verdict_gone` takes the `verdict` off the tester's notices the release before queued, and leaves every other queued notice as that release wrote it, a plan role's of the type testing among them, since that release decided such a step by its verdict.
A notice the release before already tried to publish keeps the copy of its first publish as that release sent it, verdict and all, because a retry of a publish sends the same message again.

**The daemons of one database move to this release one project at a time, and back from it together.**
The release before names every `phases` column it reads and writes, so it neither reads nor writes the columns this release adds; it names neither table of check states nor `daemon_boot.holds_state_serials`; it writes no pending attestation, so the widened check of `task_attestations` admits every row it writes; and its strict decoder reads every notice these migrations leave, since they take only the tester's `verdict` off the tester's queued notices.
Each boot of the release before raises the catch-up cursor of each issue of its project (`issues.check_states_seq`) past the state events it reads, and holds no serial of them.
This release undoes that by itself: each of its boots, after it records its `daemon_boot` row and before its catch-up, finds whether the project's newest earlier boot is one of this release, which marks its own row (`holds_state_serials`); where it is not, it sets the project's cursors back to 0, so that boot reads each event log from the start and holds every serial.
No operator step is owed for it.
The ways back drop columns and tables that every daemon of this release reads, so every daemon of this release on the database stops before they run.

**Dispatch and the daemon deploy in either order.**
Against a Dispatch that publishes no check states, the `test` records carry no serial and each tester's verdict moves its issue.
`20261220145249_check_state_serials` sets every issue's catch-up cursor back to 0, so the first boot reads from the start the event log of each issue the daemon records that is neither done nor lingering, and holds the serial of every state event in it.
`20261223131850_check_state_serials_fence` gives `check_state_serials` and `check_state_through` the two triggers the tree write fence (`20261222035058_tree_fence`) gives every table of one issue's rows: an after-row trigger over the `issue` column and a `BEFORE TRUNCATE` trigger.
If the daemon can read an event's issue and serial but cannot read the rest, it counts the serial without changing the held checks or states.
If the rest reads but its state word is unknown, the daemon neither applies the event nor holds its serial, so a testing move whose wait includes it waits.
The catch-up reads the event again at each boot, so deploy a daemon that reads a new state word before the Dispatch that publishes it.

**At the rollback**, stop every daemon of the database.
Run the ways back that [The ways back a rollback runs](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) prints for the migrations the store recorded and the earlier release does not hold, in the order it prints them, before the earlier image starts.
The way back of `20261222042725_task_attestation_pending` deletes each pending attestation: the evidence of a report on an attesting step of the type `testing`, the tester's or that of a role the issue's plan defines, that the check states have not decided yet, which the earlier release cannot read.
Those reports are the ones the way back of `20261220145250_phase_verdict_gone` reopens, so the worker of each tests again under the earlier release, and its completion attests anew.
The way back of `20261220145250_phase_verdict_gone` reopens each completed row of a testing step whose row carries a check states serial (`states_serial` is not null) — the tester's row, or the row of a role the issue's plan defines whose step there is of the type `testing` — and where either its own task still runs at that step or is held there, or, for an issue with no plan rows, the tester's issue stands in `testing`, so the earlier release prompts that worker again, a held one once its hold is released.
Every other row keeps its handoff: a row with no serial, which its step's verdict decided, and a row whose task no longer stands at that row's step.
A row whose task waits at that step for its attestation or for a verifying is left as it is: the check states decided its report, and the task's gate opens only for a completed row.
The way back also raises the entry of each reopened row's open run above every entry the issue holds of that row's role, so the earlier release sends that worker its start again, and its retest at the same head with the same verdict takes a completion key that was never spent instead of being answered `HANDOFF_ALREADY_RECORDED`.
It takes the testing move's keys off each queued notice.
A late tester's report on a serial record, one of a step its task had left, is among the rows kept: this release decided it when it took it and keeps no pending decision of it, so the earlier release finds nothing of it to finish.
This release reads a failure of work on main back from the end of the step at or after the report, since the check states end it at a later state event; the earlier release reads it only from an end at the report's own event.
So a task held at its gate whose testing step the check states ended failed for work on main loses that mark at the earlier release's first load, which then no longer counts the step a failure of merged work (`mergedFailure`): that release may rejoin its tester, who tests again, and the defect this release recorded stays.
The way back of `20261223131850_check_state_serials_fence` drops its four triggers; it runs before the way back of `20261222035058_tree_fence`, whose function the triggers call, and before that of `20261220145249_check_state_serials`, which drops both tables and `daemon_boot.holds_state_serials`, as the guide prints them newest first.
After a roll forward, a completed row of a testing step, the tester's or that of a role the issue's plan defines, whose named return step the rollback dropped goes back on failure to the first implementation step before that step, and its failure fails every input of its attestation.

The migration headers are the authoritative executable ways back; this page keeps no SQL copy.
