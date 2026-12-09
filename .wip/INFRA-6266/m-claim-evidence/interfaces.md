# Baseline replay interfaces

Baseline: git archive `5dd96109c02aa298ac93eeeeada36be58cadc953`.
Only pipeline/model files and the draft test are overlaid; no runtime Go source is replaced.
Version 2's prepared tree was `/legion/scratch/tmp/claim-at-5dd96109.fMlWmM`.
The v4 reproduction procedure makes a new archive under `$TMPDIR` and prints its path; it has not run.

## Reused code

- `supervise/harness_test.go`: `newHarness`, `newBareHarness`, `harness.start`, `NewMachine`, `Machine.Handle`, `ScriptSpawn`, `ScriptResume`, the in-memory store and controlled clock.
- `supervise/budgets_test.go`: `TestASpawnTheRuntimeRefusesIsALaunchFailure` and `TestChargedLaunchFailuresAreSpacedByTheBackoff` supply the actual runtime-failure injection pattern.
- `supervise/reopen_resumes_session_test.go`: `TestAReopenedClosedClaimResumesTheSessionItKept` supplies close/reopen through real events, not a session assignment in the adapter.
- `supervise/interrupted_test.go`: `TestATaskInterruptedByADeathIsResentToTheRelaunchedAgent` and `TestAnInterruptedTasksNoteIsTheEndThatCutItsLastTurn` supply actual task/turn/OOM event injection and prompt observation.
- Public `modelreplay.Quint`, `RunOptions`, `Replay`, `State`, `Record`, and `Variant` are used exactly as `modelreplay/fixturelock/lock_test.go` uses them. No ITF parser or model runner is copied.
- `supervise/wake_test.go`: `pacedHarness`, `queueAhead`, the real wake pacer and controlled timer advancement.
- `supervise/plugin_refresh_gate_test.go`: `TestARefreshWhoseClaimRegisteredCurrentInsideTheWaitRelaunchesNothing` supplies current re-registration during a queued refresh; `deadprocess_test.go` supplies real `RuntimeObservation` injection while a launch waits.

The adapter reads budgets from `h.claim().Budgets`, session identity from `h.claim().Session`, process generation from the real claim, start method from `h.rt.Calls()`, and note content from `h.prompts()`.
It never maintains an actual-side failure counter or implements a recovery decision.
The fixture's Sandbox locators carry an actual pod UID and role generation.

## How the model's events map to the rig

The traces are the model's own events (`replay.qnt` lists each case); the adapter has no replay-only event.

| Model event | Rig action |
| --- | --- |
| `spawn` | `RequestSpawn`, with the runtime's next start scripted. A spawn whose next event is `infra-launch` or `permanent-start` is run at that answer, because the code makes the start and its answer one decision. |
| `infra-launch`, `permanent-start` | The deferred `RequestSpawn`, with the runtime scripted to answer `ServiceUnavailable` once, or `Forbidden` three times. |
| `hello`, `register`, `ready` | `harness.connect`, `RequestRegister` with the model's session, `RequestReady`. |
| `close`, `reopen` | `RequestIssueClose`, `RequestRetry` (the next start scripted). |
| `agent-exit`, `memory-load`, `register-4xx`, `pod-replaced` | `RuntimeObservation` of the actual locator with `Gone`, `OutOfMemory` or `Displaced` as applicable. The 4xx case models its process-exit consequence, not a TypeScript HTTP response. |
| `owe`, `turn` | `RequestDeliver`, `StreamTurnStart`. |
| `deadline`, `stop-refused`, `permanent-stop` | Original cases advance the registration deadline. Refresh cases arm/fire a valid `TimerRegistration` through `Machine.Handle` without advancing past the queued wake: `probe` must not call the runtime during that wait. Those guarded stop inputs do not claim to test failure classification of an operation that was never called. |
| `upgrade`, `stale-plugin` | The fixture's daemon plugin contract changes, then `queueAhead` queues a real competing claim and `StalePlugin` raises the refresh. The upgrade trace has no other memory to discard. |
| `sweep` | The runtime repeats the same physical observation, retaining its actual locator and end time, through `Machine.Handle`. The adapter stores only this boundary input, not a charge/recovery decision. |
| `pulse` | Original unpaced cases defer lifecycle-state/generation comparison until the model reaches the launch Go already made. Four paced refresh cases instead advance the actual waiting wake timer at the model's opportunity, comparing lifecycle state, generation, budgets, session and wake kind throughout. |

The draft now has fourteen cases: the original nine, the OOM task's failed-intermediate-launch case, and four paced refresh cases (ordinary end, 4xx exit consequence, displacement, owned deadline/stop inputs).
The remaining fresh-session, restart, suspension, prompt-retirement, hold, store/session-fact, intake and API/workflow-phase cases are coverage this draft does not execute, not invented missing interfaces.
`retryStart`/`restartWorkedPhase` are private API methods in `api/claimstart.go`; a same-package supervise rig cannot import API without a cycle.
The model still covers their phase gates; p11's API replay must drive that private-handler boundary.

## Operations that the baseline cannot expose through this adapter

| Requirement | Exact available interface | Missing operation or field | Owning part |
| --- | --- | --- | --- |
| Two matching exits before registration | `runtime.Observation` in `runtime/runtime.go:1010-1067` has `Locator`, `Kind`, `At`, `Detail`, `Displaced`, `OutOfMemory`, `PodEnd`. | No typed exit code or signal exists. The draft supplies the real legacy Detail, reports the resulting session-choice mismatch, and does not parse it into actual-side recovery state. A complete typed-exit replay needs the p11 fields. | p11, R7(b), INFRA-3651 R3. |
| Kubelet death time and incarnation metadata | `Claim.LastDeathCause`, `LastDeathAt`, `LastStartFailure`, `LastStartFailureAt`, `LastReady` in `supervise/machine.go:450-454`; Observation as above. | These times are the daemon's observations, not kubelet `FinishedAt`; the retained failure/death fields have no separate pod/generation metadata. | p6, INFRA-4576 R1/R2/R4. |
| Project infrastructure-failure run | `Machine.Handle`, `supervise.Deps`, claim writes through the harness store. | There is no project launch-failure-run record or transaction operation to read or drive. `ProviderErrorRun` is a different per-claim provider-turn mechanism and is not substituted for it. | p1b, R2. |
| Boundary/class/code on starts and failures | Actual claim failure text/cause and `LastStartFailure` are readable. | No failure boundary/class/code fields exist on the baseline claim or its store encoding (`store/claims.go:667-677,1196-1202`). | p1b, R2 and INFRA-3137 Acceptance. |
| Registration transport retry | Go receives a successful `RequestRegister` (`supervise/table.go:558`); the HTTP caller is `bootLegionClaim` in pi-shared. | There is no Go event for a failed HTTP transport attempt before registration reaches the daemon. Injecting successful Go registrations cannot prove the plugin's retry, 4xx stop or log behavior. | p2, INFRA-3137 R-register. |
| Fresh-session acceptance and HTTP answer | `RequestRetry` (`table.go:736`) has `FreshSession`; `RequestForgetSession` (`table.go:788`) exists; the HTTP recheck/answer is `api.server.freshSession`. | The supervise package cannot call the API's private handler; importing API into a same-package supervise test creates an import cycle. There is no exported atomic delayed-resume replacement operation or typed pacing answer shared with p11. | p11, INFRA-3651 R4/R6. |
| Capacity-held/disruption-held progress and preservation of an already-running confirmed task turn at hold installation/removal | Existing wake pacer and supervise wake callbacks; the real claim, locator and pending task are readable. | No capacity-report hold or disruption-permit API exists at this baseline. The adapter cannot install/remove that hold through a real baseline operation and does not invent its counters, grants or process effects. | p8's c-pace-live and p10a, joined by p11. |
| State route/held notice rendering, log grammar | Failure and death records can be read from the real claim; prompts can be read from the fake connection. | The supervise rig is not a whole-daemon API/notice rig. Contract-band rendering, project notices, and exact logging are tested in their owning code parts, not declared to pass here. | p1b, p6 and p11. |

These are replay coverage limits, not changes to the model requirements.
The permanent p11 test must add the new operations when those interfaces exist.
A missing interface is not a failing behavioral trace, and a compile error is not a baseline defect finding.
