20261220145249_check_state_serials, 20261220145250_phase_verdict_gone, 20261220145251_phase_return_to and 20261222042725_task_attestation_pending make the release whose testing move follows Dispatch's check states.

## Rolling back the release whose testing move follows Dispatch's check states

This release moves an issue out of `testing` by the states Dispatch publishes for the issue's `before_merge` checks as `check.state_changed` events, where the tester's `test` record carries a check states serial.
The daemon keeps the `check_states_serial` of that record on the tester's row, and the move waits until it holds the issue's state events through that serial.
A test record written while its issue had no state event carries serial 0, which passes that wait at once.
A tester's completion whose `test` record carries no serial, such as one a Dispatch that publishes no check states writes, is decided by the tester's verdict, as in the release before.
A tester may name the implementation inputs that failed and the step its task returns to, which the daemon keeps on the tester's row until the states or that verdict decide.
Stored notices keep no verdict of a tester's, and a role the issue's plan defines names its step's pass or fail under `step_verdict` on its phase-finished notice.

**Every daemon of one database moves to this release, and back from it, together.**
The release before decodes a queued notice strictly and has no `step_verdict`, `head`, `waits_for`, `waiting` or `failing` key, and the ways back drop phase columns this release reads for every project.
So this is not a rolling upgrade: stop every daemon of the database before the migrations, and start the earlier release only after the full set of ways back has run.

**Dispatch and the daemon deploy in either order.**
Against a Dispatch that publishes no check states, the `test` records carry no serial and each tester's verdict moves its issue.
The first migration sets every issue's catch-up cursor back to 0, so the first boot reads each issue's event log from the start and holds the serial of every state event an earlier boot read.
If the daemon can read an event's issue and serial but cannot read the rest, it counts the serial without changing the held checks or states.
If the rest reads but its state word is unknown, the daemon neither applies the event nor holds its serial, so a testing move whose wait includes it waits.
The catch-up reads the event again at each boot, so deploy a daemon that reads a new state word before the Dispatch that publishes it.

**At the rollback**, stop every daemon of the database.
Run the ways back in the headers of the four migrations, newest first, in their place among [the ways back of the rollback](../kubernetes.md#the-ways-back-a-rollback-runs), before the earlier image starts.
The way back of `20261222042725_task_attestation_pending` deletes each pending attestation: the evidence of a tester's report on an attesting step that the check states have not decided yet, which the earlier release cannot read.
Those reports are the ones the way back of `20261220145250_phase_verdict_gone` reopens, so each of their testers tests again under the earlier release, and its completion attests anew.
The way back of `20261220145250_phase_verdict_gone` reopens each completed tester whose own task still runs at that tester's step or is held there, or whose issue without plan rows stands in `testing`, so the earlier release prompts that tester again, a held one once its hold is released; every other row keeps its handoff.
A tester whose task waits at that step for its attestation or for a verifying is left as it is: the check states decided its report, and the task's gate opens only for a completed row.
The way back also raises the entry of each reopened tester's open run above every entry the issue's tester holds, so the earlier release sends that tester its start again, and its retest at the same head with the same verdict takes a completion key that was never spent instead of being answered `HANDOFF_ALREADY_RECORDED`.
It takes the testing move's keys off each queued notice and gives a plan role's `step_verdict` back as that release's `verdict`.
After a roll forward, a completed tester whose named return step the rollback dropped goes back on failure to the first implementation step before it, and its failure fails every input of its attestation.

The migration headers are the authoritative executable ways back; this page keeps no SQL copy.
