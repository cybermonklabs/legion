# Version 4: source decisions, development traces and deferred final checks

Authoring family: OpenAI, GPT-6.1 Sol.
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-6266`.
The coordinating parent's v4 brief is `m-claim-v4-brief.md`; the third reading is `agent://ClaimV3SecondReader`.
The parent confirmed the cited Go branches and requirements and supplied three failing immutable regressions with two passing controls. Those were not rerun by this worker.
No Go command, final batch, full simulator/fault sweep, immutable parent test, Java/TLC job, Python port or state enumeration was run.

## Source decisions and each accepted finding

`B = spawn,hello,register,ready`; `P = pulse,pulse`; `S = spawn,hello,stale-register`; `T = owe,P`; `A = P,hello,register,ready`.
The sequence evaluations in this section are hand traces unless the named development run below executed them.
The complete property/witness/fault map and shortest-size table are in the model README.

| Finding | Source branch and v4 decision | Property, witness/fault and executable trace |
| --- | --- | --- |
| P1: three missing logging mappings | Plan v48 p11 item 1 and c-rerun-starts-clean own the resumed/new start log (`TestARerunResumesEachRoleAndARetiredSessionThatCannotRunStartsNewAfterTwoExits`). P11's c-memory-kill-load-recovery (`TestIssuePodMemoryKillDuringSessionLoad`) owns the old-session/reason log of INFRA-3651 R5. P6 item 3/c-oom-note-once and its three approved R1/R3 tests own every note-send's pod/time log. All are explicit Go-effect gaps in the README; none is reclassified as TypeScript or a model success flag. | Documentation mapping only; these approved future Go checks were not run here. |
| P2-a: deferred physical end is stranded | `Machine.probe:6373-6398` and `judge:6120-6135` defer while a launch owns the process, but the runtime's next sweep still reports its physical end after cancellation. Keep the event, original pod/generation/time, then send it through the same `died` or displacement function on `sweep`. A restart does not erase the external physical fact. An actual replacement or explicit stop consumes it. | `deferredEndIsJudgedOnSweep`; ordinary/4xx/displacement witnesses; `drop-deferred-end`. `aCancelledRefreshRejudgesAllPhysicalEndsTest` executes rows 56–58, and also starts the ordinary relaunch. |
| P2-b: timers overwrite refresh | `registrationDeadline:3155` calls `probe`, whose wake guard returns without probing or executing the callback. Deadline, retryable-stop and permanent-stop inputs remain possible no-ops while that launch owns them, including after physical loss. Preserve the separate earlier `held` branch at `table.go:3148-3150`: it completes the explicitly held suspension before reaching probe. | Ownership hold/timer witnesses and `deadline-over-refresh`; `queuedRefreshOwnsItsDeadlineAndStopEventsTest`. Held priority uses the existing deadline hold, `aHeldDeadlineOverridesTheQueuedRefresh`, `held-deadline-ignored`, and `aHeldSuspensionCompletesBeforeAnOwnedDeadlineProbeTest`. |
| P2-c: intake hour precedes its origin | `intake.giveUpDue:98-102` measures from the first failure. The initial hour input is disabled. `intake-transient,intake-hour,intake-transient×20` reaches delivery 21 after the hour in 22 events. The late case still takes 23. The hour itself does not give up without another delivery. | Existing intake hold, new clock-origin witness, `intake-hour-before-failure`; `theIntakeClockStartsAtItsFirstFailureTest`. Row 19 and README sizes/hand traces were corrected. |
| P2-d: retry delay has no frame | R1's operation delay survives start and every unrelated transition. Only infrastructure failure changes it by doubling, first registration clears it, and restart/upgrade loses the memory. `start`'s existing store-unavailable branch is itself an infrastructure failure, not a preservation branch. | `transientRetryBackoff`; existing relaunch test plus `retryDelaySurvivesLaunchButNotRestartTest`; separate `retry-reset-at-relaunch` and `restart-keeps-delay` faults. |
| P2-e: generation adjacency spends the task note | INFRA-4576 R1/R2/R4 and plan p6 item 3 distinguish task first-turn use from process identity. Notes keep task identity, pod, generation and time; an intermediate failed launch spends no note. A new task or another pod gets no old note. The sentence uses the actual predecessor process: a runtime-refused generation is not a process, while a launched process retired at its deadline is one. Neither path tells an earlier process's death as a newer one's own. | Note/sentence holds; failed-launch, actual-predecessor and new-task witnesses; `note-skips-failed-launch`, `sentence-skips-failed-launch`, `note-for-new-task`. `theFirstTaskNoteSurvivesAFailedLaunchTest` executes the supplied 18-event shape; `aRelaunchSentenceUsesTheActualPredecessorTest` and `aRestartedPhaseTaskDoesNotInheritThePreviousTasksNoteTest` exercise the distinct identity rules. |
| P2-f: failed/retired phase retry uses the resumed gate | `api.freshSession:433-435` routes failed/retired claims through `retryStart`; `claimstart.go:47-61` calls `restartWorkedPhase` without the owes-task gate. `claimstart.go:112-136` checks worker role/current issue work. Only `freshsession.go:494-500` gates the resumed path by owed task. Add an external current-role answer, keep architects out, and distinguish pending task identity from a new phase's owed work. | Worker-phase hold; pending failed-worker and current-role witnesses; `failed-retry-keeps-owed-phase`, `restart-other-role-phase`; `failedRetryAndResumeUseDifferentPhaseRulesTest` covers a failed pending worker and both current-role exclusions. |
| P3-a: permanent stop has no actual call-site/wait constraint | Both stop-answer inputs belong to the retryable registration-deadline stop call, wait until its timer, and cannot replace the terminal failure-before-stop branch. Under an owned launch the inputs are no-ops rather than fictitious runtime calls. A refused terminal stop has its own post-record event. | `deadlineStopRespectsItsWait`, `aStopRetryWaits`, `stop-before-wait`; `aRetryableStopWaitsBeforeAnotherAttemptTest`. |
| P3-b: two overstated minima | `spawn,hello,register,agent-exit,P,fresh-session` takes 7, not 8. `spawn,agent-exit,A,turn` takes 8, or 9 with background work before the turn, not 11/12. | `shortestFailedLaunchRecoveryAndSentenceTracesTest` executes all three corrected traces. CI remains 7 generations/23 events. |
| P3-c: terminal deadline/stale stop ordering | `registrationDeadline:3127-3138,3185-3188` writes the terminal failure over the live process, then requests its stop. Earlier attempts stop before relaunch. `staleRegistration` calls charged relaunch, whose budget exhaustion likewise fails before launch's let-go. Keep physical liveness until `final-stop-succeeded`; `final-stop-refused` leaves the claim failed and retries nothing. | `terminalBudgetFailureStopsAfterRecord`; terminal deadline/stale witnesses; `deadline-stops-before-fail`, `stale-stops-before-fail`; `terminalDeadlineAndStaleRefusalsKeepTheProcessTest`, including both refusals. |
| P3-d: held refresh release unmonitored | `turnEnded` must call the existing refresh path for a held stale relaunch after the turn, unless the suspension, contract or lifecycle has superseded it. | `aHeldRefreshRunsAtTurnEnd`, `aHeldRefreshStartsAfterTurn`, `drop-held-refresh`; `aHeldRefreshIsRaisedAtTurnEndTest`. |
| P3-e: independent sibling fields lack faults | Preserve session, nonzero launch-failure budget and process liveness at the attributed death and consuming recovery start. The sibling's own earlier relaunch makes its session/budget non-default; a live sibling still prevents attribution. | Recovery-frame hold; non-default sibling witness; `sibling-budget-change` at the consuming start and `sibling-process-change` at the death, beside the existing session fault; `aLoadRecoveryKeepsIndependentSiblingFieldsTest`. |
| P3-f: missing code path | The fresh recovery's phase gates read `api/claimstart.go`. | Added that path to the manifest. Reads regeneration is the first Go step of the deferred batch. |
| P3-g: uncharged recorded failure ignored | INFRA-3651 R4 explicitly uses a launch failure recorded since ready. R2's infrastructure failure need not charge the agent. Read the ready-cleared start-failure record as well as a positive charge count; do not grant a first attempt with neither evidence. | Fresh-take hold, `anUnchargedFailureAllowsFresh`, `ignore-uncharged-start`; `anUnchargedRecordedStartFailureAllowsFreshTest`. |
| P3-h: pod fence has no fault | A pod can change while request generation/state stay the same. Check that identity independently. | `freshDecisionIsFenced`, `aPodChangeRefusesTheOldRequest`, `fresh-ignores-pod`; `aPodFenceIsIndependentOfTheGenerationFenceTest`. |
| Additional R5 physical-process clause | Capacity-hold installation/removal must leave a working role's process, generation, session, pending task and confirmation unchanged. The hold changes scheduling, not a process already running. A separate death still enters the real death decision while the hold is installed. | `capacityHoldPreservesRunningTurn`, ongoing-turn and real-death witnesses, `capacity-hold-stops-turn`; `capacityHoldChangesKeepTheRunningProcessAndConfirmedTaskTest` and `aCapacityHoldDoesNotMaskARealDeathTest`. README maps this boundary to m-hold plus c-pace-live. |

## Development commands and observed output

All commands ran from the workspace named above. None is the final check batch.
The executable was `/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint` and `QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home`.

CLI discovery, exit 0:

```sh
/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint test --help
```

It advertised `--match`, `--seed`, `--max-samples` and the Rust/TypeScript test backends.

Each development test used this exact common command prefix and suffix, with the match expression below:

```sh
QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home \
  /legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint test \
  packages/daemon/internal/supervise/claimmodel/ci.qnt --main claim_ci \
  --match '<expression below>' --seed 0x626601 --max-samples 1
```

Each was run in a subshell with `set -o pipefail`, `2>&1 | tee <the corresponding absolute v4 log path>`; the tool call returned the pipeline status.

### Initial four traces, before dispatcher split

Expression:

```text
aCancelledRefreshRejudgesAllPhysicalEndsTest|queuedRefreshOwnsItsDeadlineAndStopEventsTest|theIntakeClockStartsAtItsFirstFailureTest|theFirstTaskNoteSurvivesAFailedLaunchTest
```

`development-initial.log`, exit 1:

```text
4 failed
error: [QNT516] Rust evaluator exited with code 1
Error: recursion limit exceeded at line 1 column 3469704
```

Each selected test reported failure after 0 tests. This was the evaluator's JSON/IR recursion limit, not a semantic counterexample or daemon finding.
Splitting `canTake`/`effect` into their start/end and work/environment dispatch halves preserved every input/branch and reduced nesting.

### Same four traces, after dispatcher split

Same expression, `development-dispatch.log`, exit 0:

```text
ok claim_ci::core::aCancelledRefreshRejudgesAllPhysicalEndsTest passed 1 test(s)
ok claim_ci::core::queuedRefreshOwnsItsDeadlineAndStopEventsTest passed 1 test(s)
ok claim_ci::core::theIntakeClockStartsAtItsFirstFailureTest passed 1 test(s)
ok claim_ci::core::theFirstTaskNoteSurvivesAFailedLaunchTest passed 1 test(s)
4 passing (1355ms)
```

### Other new branch traces

Expression:

```text
retryDelaySurvivesLaunchButNotRestartTest|aRelaunchSentenceUsesTheActualPredecessorTest|failedRetryAndResumeUseDifferentPhaseRulesTest|terminalDeadlineAndStaleRefusalsKeepTheProcessTest|aHeldRefreshIsRaisedAtTurnEndTest|aLoadRecoveryKeepsIndependentSiblingFieldsTest|anUnchargedRecordedStartFailureAllowsFreshTest|aPodFenceIsIndependentOfTheGenerationFenceTest|aRetryableStopWaitsBeforeAnotherAttemptTest
```

`development-branches.log`, exit 0:

```text
9 passing (2966ms)
```

The log retains each of the nine `ok ... passed 1 test(s)` rows.

### Task identity and capacity frame

Expression:

```text
aRestartedPhaseTaskDoesNotInheritThePreviousTasksNoteTest|capacityHoldChangesKeepTheRunningProcessAndConfirmedTaskTest|aCapacityHoldDoesNotMaskARealDeathTest
```

`development-task-capacity.log`, exit 0:

```text
ok claim_ci::core::aRestartedPhaseTaskDoesNotInheritThePreviousTasksNoteTest passed 1 test(s)
ok claim_ci::core::capacityHoldChangesKeepTheRunningProcessAndConfirmedTaskTest passed 1 test(s)
ok claim_ci::core::aCapacityHoldDoesNotMaskARealDeathTest passed 1 test(s)
3 passing (970ms)
```

### Corrected minima

Expression `shortestFailedLaunchRecoveryAndSentenceTracesTest`, `development-minima.log`, exit 0:

```text
ok claim_ci::core::shortestFailedLaunchRecoveryAndSentenceTracesTest passed 1 test(s)
1 passing (639ms)
```

### Held-suspension priority before probe

Expression `aHeldSuspensionCompletesBeforeAnOwnedDeadlineProbeTest`, `development-held-deadline.log`, exit 0:

```text
ok claim_ci::core::aHeldSuspensionCompletesBeforeAnOwnedDeadlineProbeTest passed 1 test(s)
1 passing (402ms)
```

## Replay draft and final batch

The draft still uses public `modelreplay.Quint`/`Replay` and the actual supervise rig, not a second model or parser.
It has fourteen cases. Five additions cover the failed intermediate launch and four paced refresh sequences.
The latter use `pacedHarness`, `queueAhead`, a real competing claim, actual `TimerRegistration`/wake events and the same runtime observation replayed at the next sweep.
Lifecycle state, generation, budgets, session and wake kind compare throughout those four cases; only the original unpaced cases use the documented launch-timing projection.
An adapter field retains the original boundary observation, not an actual-side death counter or recovery decision.
The baseline lacks the capacity-report/disruption APIs and the private API phase-retry boundary remains outside a same-package supervise adapter; `interfaces.md` lists those exact limits.

No v4 Go replay has run. No new baseline behavioral mismatch is claimed.
The historical v2 mismatch table remains historical, and a compiler/adapter error would not be a daemon finding.

`v4/run-checks.sh` is the complete deferred batch. It:

- formats the manifest;
- regenerates and compares reads before validation;
- validates the manifest, whose `deep` simulation and exhaustive search now share `deep.qnt`/`claim_deep`, so simulated witnesses and faults back their TLC checks;
- copies only the repaired protocol/scenarios beside the fifteen immutable original parent tests, then executes each original module unchanged;
- copies only the repaired protocol beside the five immutable v3 tests, then runs their exact named command;
- runs the full typecheck/scripted-test stages with `--property aRegisterIsRetried`;
- runs the prescribed 1,000-sample/64-step simulator without raising steps;
- runs `sim.qnt`/`claim_sim` separately at 64 generations and 128 events, 10,000 samples, over every hold the manifest names, each of which it first checks `sim.qnt` declares; this deployment-size sample is supplemental, not the deep bounded entry;
- runs both spec checks and exact selector/manifest equality;
- checks pinned Biome;
- formats the external replay draft, builds a fresh historical archive and runs the draft by name.

The named Go replay uses `-trimpath -count=1`, `GOWORK` explicitly pointing to that archive's own `go.work`, the default existing build tags and `-run '^TestClaimModelAgreesWithTheCode$'`.
It prepares no `-c` fill or e2e-tagged live proof.
Go limits remain `GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1`, caches/tools/archives stay under `$TMPDIR`, and the script reads cgroup-v1 memory before each Go command, refusing above 5 GiB.
Final checks, all twenty immutable external tests, formatting/reads generation and the Go replay are NOT RUN by this worker.

## Changed paths

Workspace changes for v4 are the six model modules (`protocol.qnt`, `claim.qnt`, `scenarios.qnt`, `ci.qnt`, `deep.qnt`, `sim.qnt`), the model README, its manifest entry, `.dispatch/spec/m-claim.yaml`, and these twenty added fault patches:

```text
drop-deferred-end.patch
deadline-over-refresh.patch
intake-hour-before-failure.patch
retry-reset-at-relaunch.patch
restart-keeps-delay.patch
note-skips-failed-launch.patch
sentence-skips-failed-launch.patch
failed-retry-keeps-owed-phase.patch
restart-other-role-phase.patch
deadline-stops-before-fail.patch
stale-stops-before-fail.patch
stop-before-wait.patch
drop-held-refresh.patch
sibling-budget-change.patch
sibling-process-change.patch
ignore-uncharged-start.patch
fresh-ignores-pod.patch
note-for-new-task.patch
capacity-hold-stops-turn.patch
held-deadline-ignored.patch
```

`tests/models/reads.txt` is intentionally left to the prepared generator step because the worker was not granted a Go run.
The existing package changelog fragment already describes the same new model and remains unchanged in v4.
Evidence changes are its README, interfaces, draft Go adapter, replay modules, reproduction script, the final script moved from `v3/` to `v4/`, this trace record and the development logs.
No runtime Go source, batch-2 branch, commit, bookmark or remote was changed.

## Focused repair of the two red named runs

The coordinating parent reported that the repaired search configuration validated, all twenty immutable external tests passed unchanged, and typecheck passed.
The full named-test stage then reported 52 passing and two failing runs.
The worker accepted that output as evidence rather than rerunning the red stage to confirm it.
Its exact output is preserved in `scripted-tests-before-two-run-repair.log`.

No transition or scenario was changed for these corrections:

1. `relaunchSentenceNamesThePreviousProcessTest` retained expected pod 1, generation 2 and cause `stale_plugin`.
   Only `sentEnded.at < clock` was removed: the discrete clock advances at pulses, so recording the stale process's end and consuming its sentence need not have an intervening clock tick.
   The test now requires complete `sentEnded == ended` equality, including exact recorded time.
   The independent monitor still checks the timestamp at the end-record write and at the send.
   This removes an incidental elapsed-time assertion; it does not repin another incidental clock value or relax identity/time attribution.
2. `deadShimAndLaunchingWaitsTakeFreshTest` previously checked row 11's fresh-request witness after row 11 had already taken its final launch pulse.
   It now explicitly asserts confirmed-gone shim-connected and launching states, with recorded session, empty physical live set and a waiting wake.
   Each fresh request must keep generation 2 while replacing the pending resume; only the paced launch advances to generation 3, live with `launchSession == 0` and `freshTaken == "operator"`.
   Both waiting cases and their subsequent single fresh launches are checked; row 11 and all transition guards remain unchanged.

Exact focused command, exit 0:

```sh
cd /legion/workspaces/cybermonklabs/legion/infra-6266 &&
cp /legion/scratch/tmp/b3-models.dl3Gje/m-claim-evidence/v4/scripted-tests.log \
   /legion/scratch/tmp/b3-models.dl3Gje/m-claim-evidence/v4/scripted-tests-before-two-run-repair.log &&
(set -o pipefail;
 QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home \
 /legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint test \
 packages/daemon/internal/supervise/claimmodel/ci.qnt --main claim_ci \
 --match 'relaunchSentenceNamesThePreviousProcessTest|deadShimAndLaunchingWaitsTakeFreshTest' \
 --seed 0x626601 --max-samples 1 --verbosity 3 2>&1 |
 tee /legion/scratch/tmp/b3-models.dl3Gje/m-claim-evidence/v4/focused-two-run-repair.log)
```

Observed output:

```text
  claim_ci
    ok claim_ci::core::relaunchSentenceNamesThePreviousProcessTest passed 1 test(s)
    ok claim_ci::core::deadShimAndLaunchingWaitsTakeFreshTest passed 1 test(s)

  2 passing (727ms)
```

The final script retains the full named-test stage and all twenty immutable tests; it does not substitute this focused selection for either.
Only its explanatory comment changed.
The worker ran no Go command or full sweep after this repair; simulation, replay and full-stage rerun remain pending with the parent.
This focused repair was authored by OpenAI GPT-6.1 Sol.
