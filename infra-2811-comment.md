The repeated-resume fix from the INFRA-6726 plan, version 21, is open for review: https://github.com/cybermonklabs/legion/pull/8908 (head `a752a0ac5ed8`, base main `abc7d87cc989`).

**Task.** A phase worker that completed its phase task and came back on the same saved session got that task again. `readyWorkerTask` (`workflow/catch_up.go`) and `startSuspendedOwner` (`workflow/resume.go`) queued the level-entry resume whenever nothing was pending. A completed task had already retired its delivery, so every relaunch looked like a worker with nothing to do.

**Source change.**
- `shimwire.PromptResult` now carries the frame's existing optional `status`. It passes through `stream.PromptResult` and `supervise.StreamPromptResult`, and the Claude bridge sets it. Only `completed` counts as proof.
- On a completed result, `Machine.retirePendingWithCompletion` (`supervise/delivery.go`) writes `Claim.CompletedPhase` (session, generation, phase, plan task, entry) in the same write that retires the delivery. An owed write keeps it for the repair. Supersession, phase end, failure, retirement, provider error, no-turn, interruption and an older frame without `status` record nothing.
- Additive migration `20261211074433_completed_phase_assignment`: `claims.completed_phase_*` and `pending_task_deliveries.phase_assignment_id` / `phase_assignment_entry`, all with defaults, so a daemon of the previous release still reads these rows.
- `readyWorkerTask` skips the automatic resume only when `PhaseCompletion.Matches` holds for the claim's current session, run, phase, plan task and current entry. `OwedEntry` still comes first. At boot, the outbox restores a suspended owner without the task when the same record matches. Registration then runs the ready rule again, so a fresh session that replaced a missing session file gets the task.
- Not changed: no timeout, transport or ACP work.

**Proof (build farm, namespace `builds`, PostgreSQL and NATS, `-race`):**
- Red: the test changes alone on main (Job `daemon-go-vmpcz`). `TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession` fails in all three comebacks (operator suspend and resume, relaunch after a death, pod replacement) with `Resume the existing phase work` delivered again. The full-daemon `TestTheDaemonDoesNotRepeatACompletedTaskOnResume` fails the same way. The pending-recovery control `TestAComeBackWithATaskStillPendingGivesNoSecondCopy` passes.
- Green: the branch on main (Job `daemon-go-9q6ft`, #8807 runner `80b9807c`). 23 of 23 named tests pass, VERDICT pass. They include the same-session and boot cases, the full-daemon resume, and the positive controls: interruption, provider error, a turn that ran nothing, aborted, error and missing status, a newer entry, and a fresh session after a missing session file at boot and at replacement. They also include the given-entry, busy-turn, background-turn, suspension-record and idle-release boundary tests.
- Mutation controls (guard disabled; status loosened) are running. Their results go into the PR body.

The raw `--- FAIL` / `--- PASS` lines are in the PR body.
