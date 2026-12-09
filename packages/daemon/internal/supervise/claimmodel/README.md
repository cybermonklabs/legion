# The life of a claim

This Quint model states the claim lifecycle that INFRA-6266 requires (spec v11, plan v48), before the daemon changes that make it true.
It covers the decisions of `supervise.Machine` that start, resume and replace a claim's process, sort and charge its failures, count the project's run of failed starts, judge its process's end, survive a restart, and take a fresh session.
Each rule is a transition; each property is a monitor that reads the state before an event, the event and the state after it, written apart from the transition it checks.
No action sets a property's verdict.
The permanent Go replay, `TestClaimModelAgreesWithTheCode`, lands with the starts part (p11); "Findings at 5dd96109" below is its draft's run against the historical baseline.

## Run it

From the repository root, with Go's caches and `MODELS_TOOLS_DIR` under `$TMPDIR`:

```sh
go -C tools run ./models/cmd/models tools
go -C tools run ./models/cmd/models validate
go -C tools run ./models/cmd/models run m-claim --depth ci --property aRegisterIsRetried --stage typecheck --stage test --jobs 1
go -C tools run ./models/cmd/models run m-claim --depth sim --seed 0x626601 --samples 1000 --steps 64 --jobs 1
```

The commands use the Quint and Rust evaluator that `.github/ci-tools.yaml` pins.
TLC runs in the `formal-models` job or a build Job, never in an issue pod.

## Files

| File | Contents |
| --- | --- |
| `protocol.qnt` | The claim's state, its events, each decision as a pure function, the monitors, and the fault selector. |
| `claim.qnt` | Entry actions, 44 holds, 84 witnesses and 54 named `quint test` runs. |
| `scenarios.qnt` | Row 0 offers every enabled input; 77 fixed rows are sequences row 0 can also take. |
| `ci.qnt` | The smallest size where each required case can happen: 7 process generations and 23 input events. |
| `sim.qnt` | Supplemental deployment-size sampling at 64 generations and 128 events, run by an explicit command; no manifest depth selects it. |
| `deep.qnt` | The `deep` depth's one bounded entry, 8 generations and 32 events, for both its simulation and its exhaustive search. |
| `faults/*.patch` | 91 model faults, each changing a decision through `FAULT`, and `code-agent-death-uncharged.patch`, the Go fault for p11's replay. |

## State, events and time

The state is one claim and the facts its decisions read: its lifecycle state, generation, running process generations, pod, runtime uncertainty, and a recorded process confirmed gone (distinct from no recorded process).
Its session facts are the recorded session, the session the last start used, the session a fresh start left behind (kept, never deleted), the reason the next start begins a new session, whether the session store can answer and whether the recorded session's file is gone, and the streak of like exits before registration.
Its charge facts are the four budgets of `supervise.Budgets`, the decided death (`DeathCharged`) and the cause the last charged relaunch recorded (`PendingCause`).
Work has an identity as well as pending/confirmed flags: `work` identifies the latest owed task and `task` the delivered one.
The OOM note retains that task identity, independent of process generations consumed by failed starts.
`process` and `predecessor` identify actual process starts; a runtime-refused try consumes a generation but does not become the sentence's predecessor.
The issue supplies phase identity, worker/architect role and whether its current work belongs to this worker (`worksPhase`).
Fresh retry of an eligible failed/retired worker restarts its phase even with pending work.
The resumed path restarts only when it owes no task; an architect never restarts through a phase.
`phaseStarts` counts phase starts/restarts up to 3; automatic memory recovery keeps both phase identity and this count through its consuming launch.
Its wake facts are the waiting relaunch, its kind (an ordinary launch or the stale-plugin refresh), its place in the pacing, its wait, and R1's backoff.
Its hold facts are the capacity hold, the disruption row's running-work hold, the tree lifecycle's answer and a held suspension.
A sibling contributes its live process, its session and its launch failures; the project contributes its run of failed starts and its notices.
The records are the last start failure, the failure of a failed claim, the last death, the out-of-memory note, the ended-process record behind the relaunch sentence, and what the last turn was told.
The plugin facts are the recorded contract, the relaunch mark (`PluginRelaunchFor`), a stale-plugin relaunch's intent, a relaunch held for a turn, and whether the claim's launch installs a plugin.
The intake's deliveries, minutes and give-up are R2's handler rule, independent of the claim.
A physical end deferred by a waiting launch stays in `deferred` until that process is replaced or an unowned `sweep` judges it.
This is the runtime's retained physical fact, not a claim that Go stores a new durable observation field.
The sweep uses the same death/displacement decisions with the original pod, generation and time.
No admission slot is part of this model.

Waits are in seconds: R1's backoff (1, 2, 4 … 64), the charged backoff of `backoff.Wait` (2 s doubled per failure since ready, at the top of its jittered range, checked within it), and none for an uncharged relaunch.
A `pulse` is one scheduler opportunity at the current time: unheld owed work moves toward delivery, an unheld relaunch whose wait and place have come launches, and then time advances to the claim's next timer, because the scheduler sleeps until it.
So a relaunch never launches in the event that raised it, and a wait of any length costs one opportunity.
A deadline input during an owned launch is a no-op at `probe`, not disabled, including after the physical end was deferred.
The function's earlier held-suspension branch still completes that explicit stop before reaching `probe`.
A retryable stop is enabled only at its deadline call site after its wait, and never before a terminal failure's write.
Records contain an explicit `at` time as well as pod and generation.
The bounded logical clock advances at each pulse; death and end records retain the event's time, not the later send time.
This distinguishes the wrong-time mutations; it does not model wall-clock formatting.

| Decision | What it reads and writes | Go it states |
| --- | --- | --- |
| `start` | Generation, recorded session, fresh reason, store and file facts, plugin intent; the chosen session, abandoned session, process, committed mark, or a store failure that starts nothing. | `writeTry`, `launchNow`, `commitPluginRelaunch`, `Machine.start`, `startFresh`, `startWaitsForStore`. |
| `infrastructure` | A failed start or stop and its boundary, class and code; the record, the project's run, R1's backoff, a permanent failure; no budget. | p1b's launch policy over `launchTries`, `registrationDeadline`, `failLaunch`. |
| `died` | The live process, its pod and generation, the state, task, turn, held suspension, like-exit streak, memory attribution, lifecycle; the records, the take-back, the death count, the relaunch and the fresh reason. | `Machine.died`, `chargeDeath`, `interrupted`, `recordGoneEnd`; p11's two session rules. |
| `deferEnd`, `sweep` | Physical end and its original identity, the owned wake and its cancellation; later death/displacement judgement. | `Machine.probe`, `Machine.judge`, `refreshOverturned`, runtime sweep. |
| `raiseDeathRelaunch` | The decided death, its pending cause, the lifecycle, the launch budget; one charge per death, the charged backoff, the failure at the limit. | `relaunchAfterFailure`, `chargeRelaunch`, `deathLaunchFailureCharged`, `relaunchRefused`. |
| `deadlinePassed`, `stopRefused` | Whether the launcher connected, the held suspension, the budget; the agent's charge or the infrastructure's retry; a refused stop keeps its process. | `registrationDeadline`, `suspendProcess`; p1b's launcher row. |
| `podReplaced` | The live process and its pod; an uncharged relaunch at once, or the held suspension's end. | `displaced`, `endedFromOutside`. |
| `recordRegistration`, `staleRegistered`, `refreshPlugin` | The declared contract, the mark, the waiting relaunch, the turn, the install, the budget. | `register`, `reregister`, `staleRegistration`, `refreshPlugin`, `holdStaleRelaunch`, `refreshOverturned`. |
| `beginTurn`, `turnEnded`, `promptRefused` | The task, the note and ended records and their use, background work, the prompt budgets, held suspensions and stale relaunches. | `Delivery.message`, `relaunchSentence`, `turnEnded`, `chargePrompt`. |
| `freshTakes`, `freshEffect`, `freshDecision` | Charged or recorded uncharged failure since ready, process and request identity, holds, phase/role answer, owed work; stop/forget, machine retry or phase retry. | `api/freshsession.go` and `api/claimstart.go` (`retryStart`, `restartWorkedPhase`), with INFRA-3651 R4/R6. |
| `restart` | The durable claim and project rows against the machine's memory; the boot's relaunches. | `relaunchRecordedDeath`, `holdSuspension` (held in memory), R5's in-memory hold, p1b's run row. |
| `pulse` | Owed work, the relaunch's place and wait, the holds, the refresh overturn. | `reserveWake`, `runWake`, `relaunchLater`. |

## Requirement map

Every clause of this model's scope (R2, R7, INFRA-3137 v4, INFRA-3651 v6, INFRA-4576 v3) is listed, with the clauses held outside this state machine.

| Requirement | Model statement and events | Properties, or the boundary |
| --- | --- | --- |
| R2: a launch, registration or stop that a boundary failed charges no budget | `infra-launch`, `permanent-start`, `permanent-register`, `permanent-stop`, unconnected `deadline`, `stop-refused`, store failure; all four budgets kept, including nonzero prompt budgets. | `infraFailureChargesNothing`; registration transport retries keep all budgets too. |
| R2 and R1: a transient one is retried with a backoff doubling to 64 s | The launch's retry run, reset by its registration, carried across relaunches and refused stops. | `transientRetryBackoff` (exact doubling, the cap, the reset, no relaunch in the failing event). R4's bound on the retry (the hour that tells the controller) is the wait table's, owned by m-delivery. |
| R2: a permanent failure ends the claim immediately, recorded and uncharged | `permanent-start`, `permanent-register`, `permanent-stop`. | `permanentStartFailsAtOnce`, `permanentInfrastructureFailsAtOnce`, `failureFieldsRecorded`. |
| R2: sixth failed start tells once; success ends the run; a new sixth tells again | `countProject`, `peer-infra`, actual launch/deadline sequences. First registration is success, as [the architect ruled](dispatch://INFRA-6266/comment/0cf7144c-4e12-4db7-aa3a-1bbb8ad9adc0); connection alone is not. | `controllerToldOnceAtTheSixthInARun`; `sixUnregisteredLaunchesTellOnceAndTheSeventhEndsTheRunTest`, `aConnectionAloneDoesNotEndTheRunTest`. |
| p1b: the run is a store row, so a restart keeps it | `restart`, `upgrade`. | `restartKeepsDurableState`. |
| R2: an agent's failure is charged as `supervise.Charges` charges it today | Deaths before and after ready, with and without a task or a turn; the launch and death limits; the charged backoff; a death reported again; a refused prompt; a connected agent's deadline; the uncharged displaced and held ends. | `agentFailureCharged`, `oneDeathChargesOnce`, `aRefusedPromptIsChargedAsToday`, `aDeadlineChargesOnlyAConnectedAgent`, `heldOrDisplacedEndChargesNothing`, `registration4xxStopsAtOnce`. |
| R2: a memory kill a session's load caused is the agent's | `memory-load`. | `loadMemoryKillIsTheAgents`. |
| R2: each failed claim and failed start records boundary, class and code beside its cause word | The start, failure and death records, with R1's four classes. The state route and the held notice that give them are p1b's API tests. | `failureFieldsRecorded`. |
| R9: failure-record lifetime | `ready` clears `PendingCause` and `LastStartFailure` with its time; failure clears `PendingCause`. | `readyAndFailureClearTheirCauses`. |
| R2: permanent intake error gives up immediately; transient needs 21 deliveries and one hour | The hour starts at the first failed delivery, never before it. Both threshold/time orders are represented. | `intakeGivesUpByClass`. |
| R7: a start resumes the session its claim recorded, after a close and a reopen too | `close`, `reopen`, `start`. | `aReopenResumesItsSession`. |
| R7: a new session only where that session cannot run: two like exits before registration, a load's memory kill | `died`, `start`. | `twoLikeExitsStartNew`, `loadMemoryKillStartsNew`, `memoryRecoveryIsAttributed`. |
| R7: a start keeps a running, ready pod its Sandbox made and replaces a pod only through R6's gate; the shared test services belong to the launcher | The pod is an input here; its replacement ends the process (`pod-replaced`). | Owned by m-pod (pod binding, the permit, the launcher's services). |
| INFRA-3137 R-register: register retried on a 5xx or a transport failure within the deadline; a 4xx stops the agent at once | `register-unanswered`, `register-4xx`; the deadline is an event, so a retry stays possible until it passes. | `registerRetriedInsideTheDeadline`, `registration4xxStopsAtOnce`. The retry and its per-attempt log are TypeScript (`bootLegionClaim`), held by p2's bun tests. |
| INFRA-3137 Acceptance: a first launch that fails records what it met | The start and failure records at generation 1. The architect's notice is p1b's test. | `failureFieldsRecorded`; witness `aFirstLaunchRecordsItsError`. |
| INFRA-3651 R1, R2 (as R8 gives them): a reopen resumes the kept session; a retired session that cannot run reaches a new one with no operator | `reopen` and the two-exit rule. The PostgreSQL rerun through workflow phases is p11's test. | `aReopenResumesItsSession`, `twoLikeExitsStartNew`. |
| INFRA-3651 R1: log whether each start resumed or began new | Logging is a Go effect outside the state-space model. | Gap owned by p11's c-rerun-starts-clean, `TestARerunResumesEachRoleAndARetiredSessionThatCannotRunStartsNewAfterTwoExits`, whose approved clause includes the start-choice log. |
| INFRA-3651 R3: two like exits of a resume before registration start a new session; other failures keep today's budget | The like-exit streak and its reset at registration and at a displacement. The architect's notice and the log are p11's tests. | `twoLikeExitsStartNew`, `agentFailureCharged`. |
| INFRA-3651 R4: fresh recovery between failed launches stops the attempt and starts new, while refusing a turn | Recorded uncharged infrastructure failures count alongside charged failures; ready clears that evidence. An unsafe first attempt still has no permission. | `freshSessionTakenBetweenFailedLaunches`, `freshSessionRefusesUnsafeProcesses`; `anUnchargedFailureAllowsFresh`. |
| INFRA-3651 R5: a matched load kill with no other live role starts fresh, once per attempt, keeping phase, task, budget and siblings, with the old transcript kept | `memory-load`, `unmatched-memory`, `peer-alive`, `peer-relaunched`; one decision per death (`DeathCharged`). | `loadMemoryKillStartsNew`, `memoryRecoveryIsAttributed`, `memoryRecoveryKeepsWorkAndSiblings`, `loadMemoryKillIsTheAgents`. |
| INFRA-3651 R5: log the replaced old session and why | The old session and fresh reason are model state; the emitted Go log is not. | Gap owned by p11's c-memory-kill-load-recovery, `TestIssuePodMemoryKillDuringSessionLoad`, including the R5 replacement/reason log assertion. |
| INFRA-3651 R6: a dead process's waiting relaunch takes a fresh session without changing pacing; a newer registration/launch, live or unknown process, or hold gains no permission | `fresh-read` captures generation/state; `fresh-decide` rechecks those and current eligibility. `fresh-session` is an uninterrupted read/decision. Dead shim/launch claims keep their state while pacing waits. HTTP 200 and `phaseNotRestarted` rendering are p11's API tests. | `freshDecisionIsFenced`, `freshSessionTakenBetweenFailedLaunches`, `aReraiseKeepsItsOwedPlace`, `freshSessionRefusesUnsafeProcesses`, `relaunchWakeReachesLaunch`. |
| INFRA-3651 keeps INFRA-5649's results | Eligible failed/retired phase workers use `retryStart`/`restartWorkedPhase` even with pending work; resumed workers restart only when owing none. The issue's current-role answer gates both; architects use no phase. | `freshSessionTakenBetweenFailedLaunches`, `freshSessionRefusesUnsafeProcesses`, `freshSessionRestartsOnlyItsWorkerPhase`. |
| INFRA-4576 R1: first task turn after the OOM death, naming pod/time, no later turn | Task identity and first-turn use are separate from generation adjacency. A failed intermediate launch consumes no note; another pod or task receives no old note. | `outOfMemoryNoteOnlyInItsPodsFirstTurn`. |
| INFRA-4576 R1: log each note-bearing send with death pod/time | Emitted Go logs are not model state. | Gap owned by p6's c-oom-note-once: `TestAnOutOfMemoryRelaunchsFirstTurnGetsTheNoteAndAReplacedPodsTurnDoesNot`, `TestATaskHeldUnconfirmedAcrossAPodReplacementGetsNoNote`, `TestASecondOutOfMemoryEndInTheNewPodNamesTheNewPod`; these approved R1/R3 checks own the send-log assertions too. |
| INFRA-4576 R2: a relaunch tells no death of an earlier pod or generation; the state names the pod and generation of each record | The ended record, stamped with the ended process's pod and generation before a replacement changes the pod. | `relaunchSentenceOnlyInTheFirstTurn`, `failureFieldsRecorded`. |
| INFRA-4576 R3: the three named supervise tests | Their sequences are the named runs `noteNamesTheDeathsPodTest` and the rows 8 and 9 below; the tests themselves are p6's. | The two properties above. |
| INFRA-4576 R4: the sentence speaks only of the process that ended, to its successor's first turn, and to none after background work | `background-work`. The sentence's words are p6's renderer test. | `relaunchSentenceOnlyInTheFirstTurn`. |
| One live generation | Replacing decisions stop the old process; a refused stop keeps it and launches nothing. | `NoDuplicateLiveGeneration`. |
| Stale-plugin relaunch | A refresh held during a turn is raised at its end, unless superseded; a current registration or working turn overturns a queued refresh. A cancelled refresh leaves a physical end for the next sweep, not a stranded dead claim. | `staleRelaunchWaitsOutTheTurn`, `stalePluginChargesOnlyARepeatedStaleRegistration`, `aHeldRefreshRunsAtTurnEnd`, `deferredEndIsJudgedOnSweep`. |
| Owed work arrives and a paced/re-raised relaunch launches, excluding capacity and running-work holds | Monitors check opportunity ages and each before-state obligation's survival. Owed work clears only on delivery. A wake clears only on launch, terminal stop, refresh overturn, or restart's loss of an in-memory refresh over a live process. | `owedWorkReachesTheClaim`, `relaunchWakeReachesLaunch`, `holdTimeIsExcluded`; discard and delay faults are separate. |
| A restart keeps the durable record and raises waiting relaunches again (INFRA-5472) | `restart`, `upgrade`. | `restartKeepsDurableState`. |
| R9: owned launch observations/timers decide nothing; terminal stop does not retry | Ordinary, 4xx and displaced ends are deferred. Deadline/stop inputs keep the owned wake. Terminal deadline/stale-budget failures write over the live process before requesting a stop; earlier stops respect retry waits. | `aWaitingLaunchOwnsItsObservation`, `terminalBudgetFailureStopsAfterRecord`, `deadlineStopRespectsItsWait`, `aFinalStopRefusalIsNotRetried`. |
| R5: capacity hold preserves a role already running a turn | Installing/removing the hold keeps process, generation, session, task identity and confirmation. A separate real death while held still runs the normal death decision. | `capacityHoldPreservesRunningTurn`, `aCapacityHoldPreservesAnOngoingTurn`, `aRealDeathCanEndATurnUnderCapacityHold`; m-hold owns the scheduling record, and c-pace-live owns the real physical-process check. |

## Properties, witnesses and planted faults

Each hold reads `broken`, which only the monitors extend.
A witness reads the state a run reaches: a process, a budget, a record or a message, not a monitor's verdict.
A model patch changes only `FAULT`, which changes one decision and never a monitor.

| Hold | Witnesses | Faults |
| --- | --- | --- |
| `infraFailureChargesNothing` | `anInfrastructureStartFails` | `infra-charge` |
| `permanentStartFailsAtOnce` | `aPermanentStartFails` | `permanent-retry` |
| `controllerToldOnceAtTheSixthInARun` | `aRunReachesSix`, `aNewRunTellsAgain`, `sixUnregisteredLaunchesTellOnce` | `run-notice`, `run-not-reset` |
| `agentFailureCharged` | `anAgentFailureIsCharged` | `agent-uncharged`, `death-uncounted`, `parked-death-counted`, `charged-no-backoff` |
| `loadMemoryKillIsTheAgents` | `aLoadMemoryKillIsCharged` | `memory-budget-reset` |
| `aReopenResumesItsSession` | `aReopenKeepsItsSession` | `reopen-new-session` |
| `twoLikeExitsStartNew` | `aRetiredSessionThatCannotRunStartsNewAfterTwoExits`, `aSingleDifferentExitKeepsItsSession` | `repeat-like-exits`, `one-exit-forgets` |
| `loadMemoryKillStartsNew` | `aLoadMemoryKillStartsFresh` | `repeat-memory-load`, `load-mark-ignored` |
| `registerRetriedInsideTheDeadline` | `aRegisterIsRetried` | `register-no-retry` |
| `outOfMemoryNoteOnlyInItsPodsFirstTurn` | `anOomNoteNamesItsDeath`, `aNewPodsTurnHasNoOldNote`, `anOomNoteSurvivesAFailedLaunch`, `aNewPhaseTaskDoesNotInheritAnOldNote` | `repeat-oom-note`, `note-send-time`, `note-skips-failed-launch`, `note-for-new-task` |
| `freshSessionTakenBetweenFailedLaunches` | `aFreshRequestReplacesAFailedLaunch`, `aFreshRequestReplacesADelayedResume`, `aDeadShimWaitTakesFresh`, `aDeadLaunchingWaitTakesFresh`, `anUnchargedFailureAllowsFresh` | `fresh-refused`, `fresh-forgets-abandoned`, `ignore-uncharged-start` |
| `NoDuplicateLiveGeneration` | `aLiveGenerationIsReplaced` | `duplicate-generation` |
| `owedWorkReachesTheClaim` | `owedWorkArrives` | `lose-owed-work`, `discard-owed-work` |
| `relaunchWakeReachesLaunch` | `aReraisedWakeLaunches` | `lose-relaunch-wake`, `discard-relaunch` |
| `failureFieldsRecorded` | `aFirstLaunchRecordsItsError` | `failure-record`, `failure-class`, `old-death-time` |
| `transientRetryBackoff` | `aTransientFailureWaits`, `aTransientRetryReachesItsCap`, `aRestartDropsTheRetryDelay` | `retry-backoff`, `retry-constant`, `retry-linear`, `retry-uncapped`, `retry-not-reset`, `retry-reset-at-relaunch`, `restart-keeps-delay` |
| `intakeGivesUpByClass` | `aPermanentHandlerGivesUp`, `aTransientHandlerReachesItsOldBound`, `aLateTransientDeliveryGivesUp`, `anIntakeHourFollowsItsFirstFailure` | `intake-retry-permanent`, `intake-transient-early`, `intake-blocks-late`, `intake-hour-before-failure` |
| `registration4xxStopsAtOnce` | `aRegister4xxStops` | `register-4xx-waits` |
| `memoryRecoveryIsAttributed` | `aLiveSiblingPreventsMemoryRecovery`, `anUnmatchedMemoryFlagKeepsTheSession` | `memory-attribution` |
| `freshSessionRefusesUnsafeProcesses` | `aLiveProcessRefusesFreshSession` | `unsafe-fresh-session` |
| `memoryRecoveryKeepsWorkAndSiblings` | `aLoadRecoveryKeepsItsPendingTask`, `aLoadRecoveryKeepsItsPhase`, `aLoadStartKeepsNondefaultBudgets`, `aSiblingBudgetSurvivesLoadRecovery` | `sibling-session-change`, `load-restarts-phase`, `load-start-resets-budget`, `sibling-budget-change`, `sibling-process-change` |
| `relaunchSentenceOnlyInTheFirstTurn` | `aLaterTurnHasNoRelaunchSentence`, `aRelaunchTellsItsFirstTurn`, `aSentenceSurvivesAnUnstartedTry` | `repeat-relaunch-sentence`, `ended-new-pod`, `sentence-send-time`, `sentence-skips-failed-launch` |
| `stalePluginChargesOnlyARepeatedStaleRegistration` | `aRepeatedStaleRegistrationIsCharged` | `stale-uncharged`, `stale-limit`, `stale-over-wait` |
| `holdTimeIsExcluded` | `aHoldExcludesTime`, `aHoldKeepsTheRelaunchWaiting` | `count-held-time` |
| `oneDeathChargesOnce` | `aRepeatedDeathKeepsItsCharge` | `double-death-charge` |
| `aMissingSessionStartsFresh` | `aMissingSessionIsReplaced` | `missing-session-resume` |
| `aReraiseKeepsItsOwedPlace` | `aReraiseKeepsWaiting` | `fresh-resets-wake` |
| `sessionStoreFailureKeepsItsSession` | `anUnreadableStoreKeepsTheSession` | `store-forgets-session` |
| `restartKeepsDurableState` | `aRestartKeepsTheRun` | `restart-loses-run`, `restart-drops-relaunch` |
| `staleRelaunchWaitsOutTheTurn` | `aRefreshWaitsOutTheTurn`, `aCurrentRegistrationOverturnsRefresh` | `refresh-over-turn`, `mark-kept`, `refresh-ignores-current` |
| `aDeadlineChargesOnlyAConnectedAgent` | `aConnectedAgentsDeadlineIsCharged`, `anUnconnectedDeadlineIsTheInfrastructures`, `aHeldDeadlineOverridesTheQueuedRefresh` | `deadline-waived`, `held-deadline-ignored` |
| `aRefusedPromptIsChargedAsToday` | `aPromptRetirementRelaunches`, `aLastRetirementFailsWithoutLifecycle` | `prompt-uncounted`, `last-retirement-obeys-lifecycle` |
| `heldOrDisplacedEndChargesNothing` | `aDisplacedEndIsUncharged`, `aHeldSuspensionEndsTheDeath` | `displaced-charged`, `held-death-relaunched` |
| `permanentInfrastructureFailsAtOnce` | `aPermanentRegistrationFails`, `aPermanentStopFails` | `permanent-registration-retried`, `permanent-stop-retried` |
| `aWaitingLaunchOwnsItsObservation` | `anEndInsideRefreshKeepsItsWake`, `aDeadlineKeepsTheOwnedRefresh`, `aStopRetryKeepsTheOwnedRefresh` | `judge-during-wait`, `deadline-over-refresh` |
| `readyAndFailureClearTheirCauses` | `aReadyClearsAnEarlierStartFailure`, `aFailureClearsItsPendingCause` | `ready-keeps-failure`, `fail-keeps-cause` |
| `freshDecisionIsFenced` | `aNewerLaunchRefusesTheOldRequest`, `aRegistrationRefusesTheOldRequest`, `aPodChangeRefusesTheOldRequest` | `fresh-chases-launch`, `fresh-after-registration`, `fresh-ignores-pod` |
| `freshSessionRestartsOnlyItsWorkerPhase` | `anArchitectFreshSessionRestartsNoPhase`, `aWorkerFreshSessionRestartsItsPhase`, `aFailedWorkersFreshSessionRestartsItsOwedPhase`, `aFreshSessionOutsideTheIssuesRoleRestartsNoPhase` | `architect-restarts-phase`, `failed-retry-keeps-owed-phase`, `restart-other-role-phase` |
| `aFinalStopRefusalIsNotRetried` | `aFinalStopRefusalStaysFailed` | `final-stop-retried` |
| `deferredEndIsJudgedOnSweep` | `aCancelledRefreshsEndIsJudged`, `aCancelledRefreshs4xxIsJudged`, `aCancelledRefreshsDisplacementIsJudged` | `drop-deferred-end` |
| `aHeldRefreshRunsAtTurnEnd` | `aHeldRefreshStartsAfterTurn` | `drop-held-refresh` |
| `terminalBudgetFailureStopsAfterRecord` | `aTerminalDeadlineKeepsItsProcessForTheStop`, `aTerminalStaleRegistrationKeepsItsProcessForTheStop` | `deadline-stops-before-fail`, `stale-stops-before-fail` |
| `deadlineStopRespectsItsWait` | `aStopRetryWaits` | `stop-before-wait` |
| `capacityHoldPreservesRunningTurn` | `aCapacityHoldPreservesAnOngoingTurn`; negative control `aRealDeathCanEndATurnUnderCapacityHold` | `capacity-hold-stops-turn` |

The 54 named runs in `claim.qnt`, imported by `ci.qnt`, exercise these transitions and monitors.
The second-reader tables below map findings to regressions.
R1's retry is the failed launch operation, not a single spawn/resume call: its delay survives launches and resets at first registration.
This reads R1's “transient error is retried” with p1b's launch policy and the architect's success ruling above.
Restart loses this in-memory delay, but keeps the durable project run.

## Smallest sizes

These sizes are hand-derived from shortest input sequences, not exhaustive state counts.
`B` means `spawn,hello,register,ready`; `P` means `pulse,pulse`; `S` means `spawn,hello,stale-register`.
`S,P` reaches a resumed launch in five events.
`T` means `owe,P`; `A` means `P,hello,register,ready`.

| Case | Shortest sequence | Events | Generations |
| --- | --- | --- | --- |
| Uncharged start; permanent start | `spawn,infra-launch`; `spawn,permanent-start` | 2 | 1 |
| Sixth project failure; new sixth and seventh silent | `peer-infra×6`; `peer-infra×6,spawn,hello,register,peer-infra×7` | 6; 16 | 0; 1 |
| Six actual unregistered launches, seventh registers | `spawn,(deadline,P)×6,hello,register` | 21 (sixth witnessed at 19) | 7 |
| Agent launch charge; launch limit | `spawn,agent-exit`; `spawn,agent-exit,(P,agent-exit)×2` | 2; 8 | 1; 3 |
| Death with a task after ready | `B,T,agent-exit` | 8 | 1 |
| Backoff survives launch; reaches 64 | `spawn,infra-launch,P,infra-launch`; `spawn,stop-refused,(pulse,stop-refused)×6` | 5; 14 | 2; 1 |
| Register retries; 4xx stop | `spawn,hello,register-unanswered×2,register`; `spawn,hello,register-4xx` | 5; 3 | 1 |
| Connected deadline; unconnected deadline; refused stop | `spawn,hello,deadline`; `spawn,deadline`; `spawn,stop-refused` | 3; 2; 2 | 1 |
| Close/reopen resumes | `B,close,reopen,P` | 8 | 2 |
| Generic two-like-exit replacement | `S,P,agent-exit,P,agent-exit,P` | 11 | 4 |
| Retired-session replacement, with close/reopen | `B,close,reopen,P,agent-exit,P,agent-exit,P` | 14 | 4 |
| Load kill charged; its fresh start | `S,P,memory-load`; then `P` | 6; 8 | 2; 3 |
| Memory kill with live sibling; unmatched flag | `S,P,peer-alive,memory-load`; `S,P,unmatched-memory` | 7; 6 | 2 |
| Pending work and sibling session kept | `peer-relaunched,S,owe,P,memory-load` | 8 | 2 |
| Missing session; unreadable store | `S,session-missing,P`; `S,store-unreadable,P` | 6 | 2 |
| Fresh over live failed launch with recorded session | `spawn,hello,register,agent-exit,P,fresh-session` | 7 | 2 |
| Fresh over waiting dead launch; dead shim | `S,P,agent-exit,fresh-session`; insert `hello` before the exit for shim | 7; 8 | 2 |
| Re-raise aged place; then launch | `spawn,agent-exit,pulse,fresh-session`; then `pulse` | 4; 5 | 1; 2 |
| Live working process refuses fresh | `B,turn,fresh-session` | 6 | 1 |
| OOM note at successor's task turn; absent in later generation | `B,T,turn,memory-load,A,turn`; then `agent-exit,A,turn` | 15; 22 | 2; 3 |
| OOM note after pod replacement | `B,T,turn,memory-load,P,pod-replaced,A,turn` | 18 | 3 |
| Relaunch sentence; background suppression | `spawn,agent-exit,A,turn`; insert `background-work` before `turn` | 8; 9 | 2 |
| Stale registration charged; fails at limit | `S,P,hello,stale-register`; repeat `P,hello,stale-register` twice | 7; 15 | 2; 4 |
| Refresh held for turn; overturned by turn | `B,upgrade,turn,stale-plugin`; `B,upgrade,stale-plugin,turn,P` | 7; 9 | 1 |
| Refresh overturned by current registration | `spawn,hello,register,upgrade,stale-plugin,register,P` | 8 | 1 |
| One different resumed exit keeps session | `S,P,different-exit` | 6 | 2 |
| Repeated death after lifecycle refusal; with open turn | `spawn,lifecycle-off,agent-exit,lifecycle-on,repeat-death`; `B,turn,lifecycle-off,agent-exit,lifecycle-on,repeat-death` | 5; 9 | 1 |
| Displaced end; held suspension's death | `spawn,pod-replaced`; `spawn,suspend,agent-exit` | 2; 3 | 1 |
| Prompt retirement; last retirement; last with lifecycle refusal | `B,T,prompt-refused×3`; then `A,prompt-refused×3`; insert `lifecycle-off` before last refusal | 10; 18; 19 | 1; 2; 2 |
| Restart with waiting retry | `spawn,infra-launch,restart` | 3 | 1 |
| Owed delivery; held opportunity | `owe,P`; `owe,capacity-on,pulse` | 3 | 0 |
| Running hold keeps wake | `spawn,agent-exit,running-on,pulse` | 4 | 1 |
| Permanent intake; hour before count threshold; hour after threshold | `intake-permanent`; `intake-transient,intake-hour,intake-transient×20`; `intake-transient×21,intake-hour,intake-transient` | 1; 22; 23 | 0 |
| Permanent registration; permanent stop | `spawn,hello,permanent-register`; `spawn,permanent-stop` | 3; 2 | 1 |
| Recovery keeps a second phase through start | `S,phase-move,P,memory-load,P` | 9 | 3 |
| Architect fresh without phase restart; worker restarts phase | `architect,spawn,hello,register,fresh-session`; `spawn,agent-exit,fresh-session` | 5; 3 | 1 |
| New launch fences old request with recorded session | `spawn,hello,register,agent-exit,fresh-read,P,fresh-decide` | 8 | 2 |
| Registration fences old request | `spawn,agent-exit,P,fresh-read,hello,register,fresh-decide` | 8 | 2 |
| Load start keeps prompt retirement/budget | `B,T,prompt-refused×3,P,memory-load,P` | 15 | 3 |
| End inside refresh changes no decision | `spawn,hello,register,upgrade,stale-plugin,agent-exit` | 6 | 1 |
| Ready clears start failure; failure clears cause | `spawn,infra-launch,P,hello,register,ready`; `spawn,agent-exit,(P,agent-exit)×2` | 7; 8 | 2; 3 |
| Refused final stop; last-retirement example | `spawn,hello,permanent-register,final-stop-refused`; `B,T,prompt-refused×3,A,prompt-refused×3,final-stop-refused` | 4; 19 | 1; 2 |
| Deferred exit after working-turn refresh cancellation | `B,upgrade,stale-plugin,turn,agent-exit,P,sweep` | 11 | 1 |
| Deferred 4xx/displacement after current-registration cancellation | `spawn,hello,register,upgrade,stale-plugin,register,register-4xx,P,sweep`; replace exit with `pod-replaced` for displacement | 10 | 1 |
| Owned deadline; all three deadline-stop inputs | `spawn,hello,register,upgrade,stale-plugin,deadline`; append `stop-refused,permanent-stop` | 6; 8 | 1 |
| Intake clock starts; restart drops retry delay | `intake-transient,intake-hour`; `spawn,infra-launch,restart` | 2; 3 | 0; 1 |
| Note survives failed intermediate launch | `B,T,turn,memory-load,P,deadline,A,turn` | 18 | 3 |
| Sentence follows actual predecessor despite an unstarted try | `spawn,agent-exit,P,infra-launch,A,turn` | 11 | 3 |
| Failed worker with a pending task restarts its phase | `T,spawn,permanent-start,fresh-session` | 6 | 1 |
| Issue works another role, with no pending task; with a failed pending task | `issue-other-role,spawn,agent-exit,fresh-session`; `issue-other-role,T,spawn,permanent-start,fresh-session` | 4; 7 | 1 |
| Terminal deadline before its stop answer; refused terminal stop | `spawn,hello,deadline,(P,hello,deadline)×2`; append `final-stop-refused` | 11; 12 | 3 |
| Terminal stale registration before stop; refused stop | `S,(P,hello,stale-register)×3`; append `final-stop-refused` | 15; 16 | 4 |
| Turn end raises held refresh | `B,upgrade,turn,stale-plugin,end-turn` | 8 | 1 |
| Sibling nonzero budget kept at load-recovery start | `peer-relaunched,S,P,memory-load,P` | 9 | 3 |
| Uncharged recorded start failure permits fresh with recorded session | `S,P,infra-launch,P,fresh-session` | 9 | 3 |
| Pod-only request fence; stop wait outstanding | `spawn,hello,register,agent-exit,fresh-read,pod-replaced,fresh-decide`; `spawn,stop-refused` | 7; 2 | 1 |
| New phase task does not inherit old task's unused note | `B,T,turn,memory-load,A,close,fresh-session,A,turn` | 22 | 3 |
| Install/remove hold preserves confirmed turn; separate death while held | `B,T,turn,capacity-on,capacity-off`; replace the last event with `agent-exit` | 10 | 1 |
| Deadline completes held suspension before probe's wake guard | `spawn,hello,register,upgrade,stale-plugin,suspend,deadline` | 7 | 1 |

The largest required minima are 7 generations and 23 events; these are `ci`'s bounds.
`deep` uses 8 generations and 32 events, and its simulation and exhaustive search both select `deep.qnt`/`claim_deep`.
With one effective entry, a witness or fault the simulator decides needs no TLC search of its own (`manifest.SimulationBacked`, `tools/models/internal/manifest/routing.go`).
The ad-hoc `sim` depth uses `ci.qnt`, as the runner defines.
Deployment-size sampling is supplemental: `quint run sim.qnt --main claim_sim --backend rust --n-threads 1 --seed 0x626601 --max-samples 10000 --max-steps 128 --invariants <every hold the manifest names>` samples 64 generations and 128 events.
It is not the deep bounded entry, decides no witness or fault, and proves nothing; the check script runs it separately.
Every property and fault is selected at both `ci` and `deep`.
The clock and work identities saturate at the horizon, the project run at 7, notices at 3, like exits at 2, turns at 1, deliveries at 22, ages at 4, phase starts at 3 and budgets at their limits.
The intake and sibling's independent relaunch precede this claim's first start; the remaining events interleave freely.
There is no scripts-only exhaustive search or symmetry reduction.

The exhaustive stages have not run in an issue pod.
Their completion within `ci`'s 5-minute limit is unmeasured; plan rule 12 keeps the smallest sizes above in `ci` if they cannot finish, with the measurement written in the pull request.

## Scope gaps and adjacent models

Each gap is a path of the code in scope that the model leaves out, with the reason and where it is held.

- A start that resumes a session by id alone (`resumeByID`) and the two uncharged ends it can make (`OutcomeResumeByAgentUnregistered`, `OutcomeEarlierReleaseProcessEnded`). Every modelled registration records its session with its file. INFRA-6266 changes neither row; `TestChargesDecidesEveryOutcome` holds them.
- The prompt outcomes `Charges` charges nothing (the agent busy, the transport, an identity or start-mark the daemon could not make, a provider error and its run). They change no budget; the model's prompt rows are the charged refusal and its retirements. `TestChargesDecidesEveryOutcome` holds the rest.
- Retryable retirement, fresh-session suspension, stale-plugin replacement and ordinary suspension stops are assumed to succeed. Their refusal returns and probe retries remain `suspendProcess`/`suspendHeld` Go checks.
- Terminal failure writes the failed claim before the runtime stop answers. `final-stop-succeeded` removes physical liveness; `final-stop-refused` keeps it, leaves the claim failed and retries nothing (`chargePrompt`, `stopRecorded`). `aRefusedFinalStopIsNotRetriedTest` covers the refusal. Stop-error logs and `stopUnconfirmed` rendering remain Go checks.
- Fresh-session HTTP rendering, the controller's keeper and API read/lock mechanics are p11's API checks. The model now represents the request's two windows and identity/state recheck.
- A project pause, a suspension's stop deadline, the controller role's keeper, compaction, session-hold conflicts between claims, owed claim writes, and specification building.
- Registration's retry cadence and per-attempt logs, which are TypeScript.
- Start-choice logs are Go effects, not TypeScript exclusions: p11's c-rerun-starts-clean (`TestARerunResumesEachRoleAndARetiredSessionThatCannotRunStartsNewAfterTwoExits`) owns INFRA-3651 R1's resumed/new log clause.
- Replacement/reason logs are Go effects: p11's c-memory-kill-load-recovery (`TestIssuePodMemoryKillDuringSessionLoad`) owns INFRA-3651 R5's old-session/reason clause.
- Note-send logs are Go effects: p6's c-oom-note-once and its three approved tests listed in the requirement map own INFRA-4576 R1's each-send/pod/time clause.
- Phase-restart workflow application failures, held workflow branches and API answer wording remain `api/claimstart.go`/p11 checks. The model reads the issue's current-role answer, but does not duplicate the workflow, its database or admission mechanism.
- The sentence's words, and which ended work a record keeps; the model records every end and checks which turn is told and which process is named.
- R4's bound on a waiting retry and its notice are the wait table's, in the role-delivery model (m-delivery).

The role-delivery model owns outbox waits and delivery; this model receives owed work and hands it a claim.
The capacity-hold model (m-hold) owns refusal counting, pacing and exemptions.
This model owns the physical-process/confirmed-turn frame when the hold changes; c-pace-live checks it in Go.
The hold does not prevent a distinct death or displacement event.
The issue-pod model (m-pod) owns the pod's binding, the disruption permit and the launcher's test services; this model receives the pod's replacement and the running-work hold.
The pull-request fold model (m-fold) owns the workflow facts that set a claim's phase.
INFRA-6366's role-epoch rig extends this model rather than stating a second claim protocol.

## Findings at 5dd96109

The results below are version 2's historical replay.
Version 3's replay and other settled checks are **NOT RUN**: its check batch was deferred to the coordinating parent while another model held the pod's check slot.

The replay draft is evidence, outside this model's package, in the batch's `m-claim-evidence` directory: `claim_model_replay_test.go` and `replay.qnt`, applied to `git archive 5dd96109c02aa298ac93eeeeada36be58cadc953` with the pipeline and model files overlaid, as the plan's "The replay at 5dd96109" says.
The current draft has fourteen sequences through the real supervise harness, fake runtime and controlled clock.
The nine original cases and the failed-intermediate-launch note case use `newHarness`; their model start/runtime-answer split and pacing projection are documented in the evidence's `interfaces.md`.
Four refresh cases use the existing `pacedHarness`, `queueAhead`, real wake timers and `Machine.Handle`.
They compare state, generation, budgets, session and wake kind through the wait, cancellation and next sweep, without that projection.
The v4 draft is **NOT RUN**; it adds no claimed baseline result to the historical table below.
The prepared replay uses `go test -trimpath -count=1 -run '^TestClaimModelAgreesWithTheCode$'` with the archive's own `GOWORK`; it adds no build tags or `-c` compile fill.
Evidence branch: `legion/INFRA-6266-at-5dd96109-m-claim`; evidence commit: none pushed yet.

```sh
go -C packages/daemon test -count=1 -v -run '^TestClaimModelAgreesWithTheCode$' ./internal/supervise
```

Run by name against that archive, without PostgreSQL or NATS, it failed at six cases and passed three, the controls:

```text
--- FAIL: TestClaimModelAgreesWithTheCode (70.95s)
    --- PASS: TestClaimModelAgreesWithTheCode/reopen (10.57s)
    --- FAIL: TestClaimModelAgreesWithTheCode/infra (7.68s)
    --- FAIL: TestClaimModelAgreesWithTheCode/permanent (7.55s)
    --- FAIL: TestClaimModelAgreesWithTheCode/like_exits (7.48s)
    --- PASS: TestClaimModelAgreesWithTheCode/agent_charge (7.50s)
    --- FAIL: TestClaimModelAgreesWithTheCode/memory_load (7.43s)
    --- FAIL: TestClaimModelAgreesWithTheCode/oom_note (7.48s)
    --- PASS: TestClaimModelAgreesWithTheCode/connected_deadline (7.58s)
    --- FAIL: TestClaimModelAgreesWithTheCode/unconnected_deadline (7.34s)
```

| Case | First state that differs, and its input | Difference | Requirement, and the part and test that fix it |
| --- | --- | --- | --- |
| `infra` | 2, `infra-launch` | Launch failures: Go 1, model 0. | R2; p1b, c-charge's `TestAnInfrastructureFailureChargesNoBudget`. |
| `permanent` | 2, `permanent-start` | Generation: Go 3, model 1. Launch failures: Go 3, model 0. | R2; p1b, claim C of the same test. |
| `unconnected_deadline` | 2, `deadline` | Launch failures: Go 1, model 0. | R2 (p1b item 1: a launcher that never connects is the infrastructure's); p1b, claim A of the same test. |
| `like_exits` | 14, `pulse` | Go kept `model-session-2` and resumed it; the model's start began a new session after the second like exit. | R7, INFRA-3651 R3; p11, `TestAResumeThatDiesBeforeRegisterTwiceTheSameWayStartsNew`. |
| `memory_load` | 11, `pulse` | Go kept `model-session-2` and resumed it; the model's start began a new session after the load's memory kill. | R7, INFRA-3651 R5; p11, `TestIssuePodMemoryKillDuringSessionLoad`. |
| `oom_note` | 15, `turn` | The resent task carries no pod UID of the death; the model's note names pod 1, generation 1. | INFRA-4576 R1, R2; p6, `TestAnOutOfMemoryRelaunchsFirstTurnGetsTheNoteAndAReplacedPodsTurnDoesNot`. |

Each difference is a requirement this issue already builds; the replay found no defect that no requirement names.
The three passing cases (a reopen's resume, an agent exit's charge, a connected agent's deadline) are rules the code keeps today, and are not a claim of agreement on every input.
The baseline exposes no typed exit or kubelet end time, no project run, no failure boundary, class or code, no registration retry (TypeScript) and no fresh-session answer to this same-package rig; the evidence's `interfaces.md` names each, and none was replayed or counted as a pass.

The code fault `faults/code-agent-death-uncharged.patch` waives `Charges(OutcomeProcessDied)`.
It is bound to no check in this part's manifest, because the permanent replay test is p11's; its negative control there must fail at the first charged death.

## Second reader

Version 1 of this model was read by four reviewers of the Anthropic Claude Sonnet 5.5 family, which did not write it: a semantic second reader (17 findings) and the reuse, quality and efficiency readers of the simplification pass.
The parent ran five of their counterexamples as `quint test` modules against version 1, and each failed: the retry backoff reset at each relaunch and the monitor that accepted a constant delay; a failed live resume that a fresh session could not reach; wrong failure fields accepted; the unreadable-store contradiction of the two-exit rule; and repeated fresh sessions resetting the relaunch's pacing.
Each passed against version 2, unchanged; none has been rerun against version 3 here.

| Finding on version 1 | This version |
| --- | --- |
| The two-exit rule broken by an unreadable store | A fresh start needs no session store (`Runtime.Resume` alone answers `ErrSessionStore`); `unreadableStoreTwoExitRecoveryTest`. |
| A repeated fresh session reset the relaunch's pacing and lost the abandoned session | A waiting relaunch keeps its place, pacing, wait and kind; the abandoned session is kept; `aReraiseKeepsItsOwedPlace`, `fresh-resets-wake`, `fresh-forgets-abandoned`. |
| The exhaustive `ci` stage cannot be expected to finish | Dead state removed, `ci`'s simulation and exhaustive search share one entry so sampled witnesses and faults skip TLC; the measurement stays the off-pod run's (see "Smallest sizes"). |
| R1's backoff never doubled, and no property said it should | The retry run survives relaunches and resets at registration; exact doubling, cap and reset are monitored, with four faults. |
| The launch after a fresh mark was not checked | Each fresh reason is checked at the start that follows; `load-mark-ignored`. |
| Identity events (`restart`, `repeat-death`, `reraise`) made properties true by construction | A repeated report re-enters the decision with its charge marker; a restart keeps the durable rows and drops memory; the re-raise is the fresh session's over a waiting relaunch. |
| The relaunch sentence could name an earlier death; pod identity was not bound | Sentence and note are bound to the generation right before, records are stamped before a replacement changes the pod, and a pod replacement ends its process as a displaced, uncharged end. |
| The stale-plugin lane: launches over a turn, mark never cleared, no failure at the limit, a registration retry dropping the relaunch | All four are rules now, with `refresh-over-turn`, `mark-kept`, `stale-limit` and `stale-over-wait`; a failed registration attempt changes nothing of the claim. |
| The registration deadline charged no connected agent | The launcher's never connecting is the infrastructure's; a connected agent's deadline is charged as today. |
| Fresh sessions refused supported states and could not reach R6's named states | Version 3 distinguishes a recorded-gone process, keeps dead shim/launch states during pacing, and fences requests against a newer launch or registration. |
| The agent charge policy was mostly unmonitored and charged backoff omitted | Version 2 added charge cases; version 3 corrects final-retirement ordering and the waiting-launch observation guard, with faults/runs below. |
| A successful launch did not end the project's run | The first registration of a launch ends it; `run-not-reset`. |
| One live generation was true by construction | A refused stop keeps its process and launches nothing; `duplicate-generation` relaunches over it. |
| Dead/constant state, replay shortcuts and witnesses missing their case | Version 2 removed shortcuts and made sibling/prompt inputs non-default. Version 3 adds phase identity/count, request identity, explicit times, and close-session history for the retired-session witness. |
| Manifest format; the changelog fragment's time and name | Formatted with the pinned Biome; the fragment's time is a real one, and its name takes the pull request's number once there is one. |
| README prose bound to a session; no per-case size table | Rewritten; see "Smallest sizes". |

Python ports and state counts in two of the readings were not Quint or TLC runs, and were used only as pointers.
Version 2 was independently read by OpenAI GPT-6.1 Sol; its author was Anthropic Claude Opus 5.5.
The reading found four P1 omissions and eleven P2 findings, not an unfaulted-hold counterexample.

| Version-2 finding | Version-3 disposition |
| --- | --- |
| 1. Permanent registration/stop missing | Fixed: `permanentInfrastructureFailsAtOnce`; permanent registration/stop witnesses and mutations; `permanentRegistrationAndStopFailTest`. |
| 2. Phase absent | Fixed: recovery/worker-phase holds, phase/role witnesses, `load-restarts-phase`, `architect-restarts-phase`; `loadRecoveryKeepsASecondPhaseTest`, `aFreshSessionDistinguishesArchitectAndWorkerTest`. |
| 3. Times absent | Fixed: explicit times checked by failure/note/sentence holds; `old-death-time`, `note-send-time`, `sentence-send-time`; `noteNamesTheDeathsPodTest`, `relaunchSentenceNamesThePreviousProcessTest`. |
| 4. Request fence and dead shim absent | Fixed: `freshDecisionIsFenced`, fresh-take hold; four fence/dead-state witnesses; `fresh-chases-launch`, `fresh-after-registration`; `freshRequestsDoNotChaseANewerLaunchOrRegistrationTest`, `deadShimAndLaunchingWaitsTakeFreshTest`. |
| 5. First registration not success | Declined by [the architect](dispatch://INFRA-6266/comment/0cf7144c-4e12-4db7-aa3a-1bbb8ad9adc0). First registration ends the launch and R1 retry run. Both hand traces: `sixUnregisteredLaunchesTellOnceAndTheSeventhEndsTheRunTest`, `aConnectionAloneDoesNotEndTheRunTest`. |
| 6. Saturation blocks late delivery | Fixed: cap 22 without disabling delivery; intake hold, late-delivery witness, `intake-blocks-late`; `aDeliveryAfterTwentyOneFailuresAndTheHourGivesUpTest`. |
| 7. Current re-registration missing | Fixed: re-registration in all four registered live states; refresh hold/witness, `refresh-ignores-current`; `aCurrentReregistrationOverturnsTheRefreshTest`. |
| 8. Missing only-if direction | Fixed: two-exit hold checks mark creation and consumption; single-exit witness, `one-exit-forgets`; `oneDifferentResumedExitKeepsTheSessionTest`. |
| 9. Recovery unchecked at launch | Fixed: recovery hold checks work, budgets, phase, siblings at the consuming launch; non-default-budget witness, `load-start-resets-budget`; `aLoadStartAfterPromptRetirementKeepsTheBudgetTest`. |
| 10. Last retirement asks lifecycle | Fixed: final-retirement branch first; prompt hold, lifecycle-refusal witness, `last-retirement-obeys-lifecycle`; `theLastRetirementDoesNotAskTheLifecycleTest`. |
| 11. Judge charges inside refresh | Fixed: waiting-observation hold/witness, `judge-during-wait`; `anObservationInsideRefreshDecidesNothingTest`. |
| 12. Ready/fail retain causes | Fixed: `readyAndFailureClearTheirCauses`, both witnesses, `ready-keeps-failure`, `fail-keeps-cause`; `readyClearsTheEarlierStartFailureTest`, `terminalFailureClearsThePendingCauseTest`. |
| 13. Silent obligation loss accepted | Fixed: progress holds compare before-state obligations with completion/cancellation; work/re-raise witnesses, `discard-owed-work`, `discard-relaunch`; `discardedObligationsAreRejectedTest`. |
| 14. False minima and retired witness | Fixed: shortest sequences above; `closedSession` binds the abandoned session to close/reopen; two-exit mutation; `aGenericTwoExitRecoveryIsNotARetiredSessionWitnessTest`, `theEightEventPendingTaskRecoveryTest`, `unreadableStoreTwoExitRecoveryTest`. |
| 15. Terminal stop falsely described | Fixed: terminal-stop hold/witness, `final-stop-retried`; `aRefusedFinalStopIsNotRetriedTest`; retryable stop assumptions listed separately. |

Branch-by-branch source readings used `budgets.go` (`chargePrompt`, `chargeRelaunch`), `table.go` (`register`, `reregister`, `ready`, `retry`), `machine.go` (`launchAfter`, `writeTry`, `start`, `died`, `judge`, `fail`, `letGo`), `plugin.go` (`refreshOverturned`), and `api/freshsession.go` (`freshSession`, `refuseWorkingClaim`, `startsAgain`, `agentRunning`).
The named runs follow those branches, except the R1/R2/R7 changes assigned to p1b/p11.
Version 3 was planned under Anthropic Claude Opus 5.5 and implemented after host fallback to OpenAI GPT-6.1 Sol.
Version 3 was then read by an Anthropic reader (Opus 5.5, with a host fallback to Sonnet 5.5).
That reading and version 4's dispositions are recorded below.

## Version-2 local results

Measured in an issue pod, at `--jobs 1`:

| Command | Result |
| --- | --- |
| `go -C tools run ./models/cmd/models validate` | `manifest: valid (3 models)` |
| `go -C tools run ./models/cmd/models run m-claim --depth ci --property aRegisterIsRetried --stage typecheck --stage test --jobs 1` | Typecheck of `ci.qnt` passed in 8.5 s; the 17 named tests passed in 14.0 s. |
| `go -C tools run ./models/cmd/models run m-claim --depth sim --seed 0x626601 --samples 1000 --steps 64 --jobs 1` | `All selected checks passed.`: 33 holds, 43 witnesses and 51 planted faults, each fault caught. 475.3 s of checker time, 480.1 s wall time, past the sim depth's 5-minute limit; each of the 51 fault runs took 8 to 10 s, most of it Quint's start. |
| `quint run sim.qnt --main claim_sim --backend rust --seed 0x626601 --max-samples 10000 --max-steps 128` over the 33 holds | `[ok] No violation found (215789ms at 46 traces/second).` |

A sample that finds no violation is not a proof; the exhaustive stages decide the holds and have not run here.

## Version-3 check status

All named version-3 checks are **NOT RUN**.
That batch was deferred; the current prepared batch is `m-claim-evidence/v4/run-checks.sh`.
This includes validation, typecheck/scripted tests, the fixed-seed simulator, fifteen external regression tests, both spec checks, Biome, reads regeneration/comparison, and the draft baseline replay.
The implemented dispositions above describe the changes, not verified outcomes.

## Third reading: version 3 to version 4

The Anthropic reader reported one documentation omission, six semantic findings and eight smaller findings.
The coordinating parent confirmed the cited Go branches and requirements and supplied three failing immutable Quint regressions for P2-b/c/e, with two passing controls.
Those five tests and the earlier fifteen external tests are unchanged.

| Finding | Version-4 disposition and evidence |
| --- | --- |
| P1: three log clauses unmapped | Added all three Go-effect gaps, their owning p11/p6 parts and the approved test names in the requirement map and gap list. No model flag pretends that a log was emitted. |
| P2-a: cancelled refresh strands physical end | Retain original end identity, defer judgement under the wake, and judge it on the next unowned sweep through `died`/`podReplaced`. `deferredEndIsJudgedOnSweep`, three witnesses, `drop-deferred-end`, `aCancelledRefreshRejudgesAllPhysicalEndsTest`. |
| P2-b: timers overwrite refresh | Deadline and stop inputs remain possible no-ops under an owned wake, even after physical loss. Preserve `registrationDeadline`'s earlier held-suspension branch: separate witness, `held-deadline-ignored` and `aHeldSuspensionCompletesBeforeAnOwnedDeadlineProbeTest`. Ownership fault `deadline-over-refresh` and `queuedRefreshOwnsItsDeadlineAndStopEventsTest` cover the probe branch. |
| P2-c: hour before first failure | Guard the hour by the first failed delivery; fix row 19, clock-origin witness, `intake-hour-before-failure`, `theIntakeClockStartsAtItsFirstFailureTest`. Both 22/23-event count/time orders remain. |
| P2-d: retry delay frame missing | Preserve delay on all non-infrastructure/non-registration/non-restart events and require restart/upgrade to clear it. `retry-reset-at-relaunch`, `restart-keeps-delay`; existing relaunch regression and `retryDelaySurvivesLaunchButNotRestartTest`. |
| P2-e: adjacency consumes first-note obligation | Bind note to task, pod and first use, not adjacent generations. Track actual process predecessor separately for the sentence. Add failed-launch and new-task witnesses; `note-skips-failed-launch`, `sentence-skips-failed-launch`, `note-for-new-task`; the corresponding three named runs. |
| P2-f: failed retry uses resumed-path phase gate | Failed/retired retries and resumed workers now follow their different gates, with the issue's current-role answer and architect exclusion. Two new phase faults and witnesses; `failedRetryAndResumeUseDifferentPhaseRulesTest`. |
| P3-a: permanent stop bypasses call ordering/wait | Stop-failure events represent retryable deadline stop calls, respect the retry wait and are unavailable before a terminal failure's write. `deadlineStopRespectsItsWait`, `aStopRetryWaits`, `stop-before-wait`, `aRetryableStopWaitsBeforeAnotherAttemptTest`. |
| P3-b: two overstated minima | Corrected fresh live recovery to 7 and sentence/background cases to 8/9; `shortestFailedLaunchRecoveryAndSentenceTracesTest` executes them. CI remains 7/23. |
| P3-c: terminal deadline/stale stops too early | Fail over the live process before its terminal stop answer. New terminal-order hold, two witnesses/faults and `terminalDeadlineAndStaleRefusalsKeepTheProcessTest`, including refused stops. |
| P3-d: held refresh release unmonitored | `aHeldRefreshRunsAtTurnEnd`, `aHeldRefreshStartsAfterTurn`, `drop-held-refresh`, `aHeldRefreshIsRaisedAtTurnEndTest`. |
| P3-e: sibling budget/process have no mutations | Add independent `sibling-budget-change` and `sibling-process-change` faults; non-default-budget witness and `aLoadRecoveryKeepsIndependentSiblingFieldsTest`. |
| P3-f: missing source path | Add `api/claimstart.go` to the manifest code paths. |
| P3-g: uncharged recorded failure excluded | Ready-cleared start-failure evidence permits recovery independently of the charge count. `anUnchargedFailureAllowsFresh`, `ignore-uncharged-start`, `anUnchargedRecordedStartFailureAllowsFreshTest`; a first attempt with no such evidence stays refused. |
| P3-h: pod fence has no independent mutation | `aPodChangeRefusesTheOldRequest`, `fresh-ignores-pod`, `aPodFenceIsIndependentOfTheGenerationFenceTest`. |
| Additional R5 physical hold frame | `capacityHoldPreservesRunningTurn`, live confirmed-turn witness and `capacity-hold-stops-turn`. A separate real-death witness/run proves that preservation at hold changes does not mask later deaths. |

Version 4 was implemented by OpenAI GPT-6.1 Sol.
Its inline simplification retained shared transitions and replay helpers; it split the two long event dispatch expressions after a short Rust-evaluator run hit the JSON recursion limit before executing any test.
No required input, interleaving or bound was removed for that fix.

## Version-4 development and final-check status

This worker executed only short, named Quint development runs.
The first four selected runs stopped before execution with `[QNT516] ... recursion limit exceeded`.
After splitting dispatch, the four repaired traces passed; nine other branch runs, three note/capacity runs, corrected-minima and held-deadline-priority runs passed with seed `0x626601` and one sample.
The evidence directory's `v4/development-*.log` files retain all commands' output; `v4/hand-traces.md` records their exact commands.

The coordinating parent's subsequent batch passed validation, typecheck and all twenty unchanged external tests, then reported 52 passing named runs and two failures.
The failing output is preserved in `v4/scripted-tests-before-two-run-repair.log`.
Neither simulation nor the Go replay started in that batch.

The two named-run corrections change no transition:

- `relaunchSentenceNamesThePreviousProcessTest` no longer requires `sentEnded.at < clock`.
  The discrete clock advances only at pulses, so a refresh can record the predecessor's end and deliver its sentence at the same logical tick.
  Elapsed time between those actions is not a requirement.
  The test keeps pod 1, generation 2 and cause `stale_plugin`, and compares the complete sent record with the recorded end, including exact time.
  The independent transition monitor still checks the end's timestamp when written and its exact value when sent; no replacement numeric clock expectation was added.
- `deadShimAndLaunchingWaitsTakeFreshTest` now observes the waiting state before taking the final launch pulse.
  Row 11 ends with that pulse, so its final state is not the earlier fresh-request witness.
  The test explicitly reaches confirmed-gone shim-connected and launching processes with their recorded session and wake, takes each fresh request without advancing generation 2, then checks exactly one fresh generation-3 launch.
  The transition rules and scenario rows are unchanged.

The focused command selecting only those two runs passed: `2 passing (727ms)` with seed `0x626601` and one sample.
Its exact command and output are recorded in `v4/hand-traces.md` and `v4/focused-two-run-repair.log`.
The final script still runs the complete named-test stage, not only the two focused regressions.

Final validation, full typecheck/scripted-test stages, the simulator/fault sweep, the twenty immutable external tests, spec checks, formatting, reads regeneration/comparison and Go replay are **NOT RUN** by this worker.
The coordinating parent runs `m-claim-evidence/v4/run-checks.sh` serially.
No Java/TLC, Go compile, Python port or state enumeration was run.
