module claim_model {
  const GENERATIONS: int
  const HORIZON: int
  import claim_protocol(MAX_GENERATION = GENERATIONS, MAX_EVENTS = HORIZON).* from "./protocol"
  import claim_scenarios.* from "./scenarios"

  // Half of the samples take row 0, every enabled input at each step; the rest share the
  // scripted rows. The exhaustive search starts from every row alike.
  action init = {
    nondet pick = 0.to(2 * SCRIPTS.length() - 1).oneOf()
    reset(if (pick < SCRIPTS.length()) pick else 0)
  }
  action step = {
    nondet e = (if (scenario == 0 and pc < HORIZON) EVENTS.filter(x => canTake(s, x))
      else if (pc < SCRIPTS.nth(scenario).length()) Set(SCRIPTS.nth(scenario).nth(pc))
      else Set("pulse")).oneOf()
    take(e)
  }

  invariant infraFailureChargesNothing = not(broken.contains("infraFailureChargesNothing"))
  invariant permanentStartFailsAtOnce = not(broken.contains("permanentStartFailsAtOnce"))
  invariant controllerToldOnceAtTheSixthInARun = not(broken.contains("controllerToldOnceAtTheSixthInARun"))
  invariant agentFailureCharged = not(broken.contains("agentFailureCharged"))
  invariant loadMemoryKillIsTheAgents = not(broken.contains("loadMemoryKillIsTheAgents"))
  invariant aReopenResumesItsSession = not(broken.contains("aReopenResumesItsSession"))
  invariant twoLikeExitsStartNew = not(broken.contains("twoLikeExitsStartNew"))
  invariant loadMemoryKillStartsNew = not(broken.contains("loadMemoryKillStartsNew"))
  invariant registerRetriedInsideTheDeadline = not(broken.contains("registerRetriedInsideTheDeadline"))
  invariant outOfMemoryNoteOnlyInItsPodsFirstTurn = not(broken.contains("outOfMemoryNoteOnlyInItsPodsFirstTurn"))
  invariant freshSessionTakenBetweenFailedLaunches = not(broken.contains("freshSessionTakenBetweenFailedLaunches"))
  invariant NoDuplicateLiveGeneration = not(broken.contains("NoDuplicateLiveGeneration"))
  invariant owedWorkReachesTheClaim = not(broken.contains("owedWorkReachesTheClaim"))
  invariant relaunchWakeReachesLaunch = not(broken.contains("relaunchWakeReachesLaunch"))
  invariant failureFieldsRecorded = not(broken.contains("failureFieldsRecorded"))
  invariant transientRetryBackoff = not(broken.contains("transientRetryBackoff"))
  invariant intakeGivesUpByClass = not(broken.contains("intakeGivesUpByClass"))
  invariant registration4xxStopsAtOnce = not(broken.contains("registration4xxStopsAtOnce"))
  invariant memoryRecoveryIsAttributed = not(broken.contains("memoryRecoveryIsAttributed"))
  invariant freshSessionRefusesUnsafeProcesses = not(broken.contains("freshSessionRefusesUnsafeProcesses"))
  invariant memoryRecoveryKeepsWorkAndSiblings = not(broken.contains("memoryRecoveryKeepsWorkAndSiblings"))
  invariant relaunchSentenceOnlyInTheFirstTurn = not(broken.contains("relaunchSentenceOnlyInTheFirstTurn"))
  invariant stalePluginChargesOnlyARepeatedStaleRegistration = not(broken.contains("stalePluginChargesOnlyARepeatedStaleRegistration"))
  invariant holdTimeIsExcluded = not(broken.contains("holdTimeIsExcluded"))
  invariant oneDeathChargesOnce = not(broken.contains("oneDeathChargesOnce"))
  invariant aMissingSessionStartsFresh = not(broken.contains("aMissingSessionStartsFresh"))
  invariant aReraiseKeepsItsOwedPlace = not(broken.contains("aReraiseKeepsItsOwedPlace"))
  invariant sessionStoreFailureKeepsItsSession = not(broken.contains("sessionStoreFailureKeepsItsSession"))
  invariant restartKeepsDurableState = not(broken.contains("restartKeepsDurableState"))
  invariant staleRelaunchWaitsOutTheTurn = not(broken.contains("staleRelaunchWaitsOutTheTurn"))
  invariant aDeadlineChargesOnlyAConnectedAgent = not(broken.contains("aDeadlineChargesOnlyAConnectedAgent"))
  invariant aRefusedPromptIsChargedAsToday = not(broken.contains("aRefusedPromptIsChargedAsToday"))
  invariant heldOrDisplacedEndChargesNothing = not(broken.contains("heldOrDisplacedEndChargesNothing"))
  invariant permanentInfrastructureFailsAtOnce = not(broken.contains("permanentInfrastructureFailsAtOnce"))
  invariant aWaitingLaunchOwnsItsObservation = not(broken.contains("aWaitingLaunchOwnsItsObservation"))
  invariant readyAndFailureClearTheirCauses = not(broken.contains("readyAndFailureClearTheirCauses"))
  invariant freshDecisionIsFenced = not(broken.contains("freshDecisionIsFenced"))
  invariant freshSessionRestartsOnlyItsWorkerPhase = not(broken.contains("freshSessionRestartsOnlyItsWorkerPhase"))
  invariant aFinalStopRefusalIsNotRetried = not(broken.contains("aFinalStopRefusalIsNotRetried"))
  invariant deferredEndIsJudgedOnSweep = not(broken.contains("deferredEndIsJudgedOnSweep"))
  invariant aHeldRefreshRunsAtTurnEnd = not(broken.contains("aHeldRefreshRunsAtTurnEnd"))
  invariant terminalBudgetFailureStopsAfterRecord = not(broken.contains("terminalBudgetFailureStopsAfterRecord"))
  invariant deadlineStopRespectsItsWait = not(broken.contains("deadlineStopRespectsItsWait"))
  invariant capacityHoldPreservesRunningTurn = not(broken.contains("capacityHoldPreservesRunningTurn"))

  observation anInfrastructureStartFails = last == "infra-launch" and s.startFailure.code == "ServiceUnavailable" and s.failures == 0 and s.wake
  observation aPermanentStartFails = last == "permanent-start" and s.state == "failed" and s.failures == 0
  observation aRunReachesSix = s.projectRun == 6 and s.controllerNotices == 1
  observation aNewRunTellsAgain = s.projectRun == 6 and s.controllerNotices == 2
  observation anAgentFailureIsCharged = last == "agent-exit" and s.failures == 1 and s.wake and s.waitFor == 2
  observation aLoadMemoryKillIsCharged = last == "memory-load" and s.fresh == "memory-load" and s.failures > 0
  observation aReopenKeepsItsSession = last == "pulse" and s.ended.cause == "closed" and s.session > 0
    and s.launchSession == s.session and s.live == Set(s.generation)
  observation aRetiredSessionThatCannotRunStartsNewAfterTwoExits = s.freshTaken == "two-like-exits"
    and s.closedSession > 0 and s.abandoned == s.closedSession and s.launchSession == 0 and s.live == Set(s.generation)
  observation aLoadMemoryKillStartsFresh = s.freshTaken == "memory-load" and s.abandoned > 0 and s.launchSession == 0
    and s.live == Set(s.generation)
  observation aRegisterIsRetried = s.registerAttempts == 3 and s.state == "registered"
  observation anOomNoteNamesItsDeath = last == "turn" and s.sentNote.generation > 0
    and s.sentNote == s.note and s.sentNote.at < s.clock
  observation aNewPodsTurnHasNoOldNote = last == "turn" and s.pod == 2 and s.note.pod == 1 and s.note.generation > 0
    and s.sentNote == NO_NOTE and s.pending
  observation aFreshRequestReplacesAFailedLaunch = last == "fresh-session" and s.ended.cause == "fresh_session"
    and s.failures > 0 and s.session == 0 and s.abandoned > 0
  observation aFreshRequestReplacesADelayedResume = last == "fresh-session" and s.reraised and s.abandoned > 0
    and s.session == 0 and s.live == Set() and s.wake
  observation aLiveGenerationIsReplaced = s.live == Set(s.generation) and s.generation >= 2 and s.ended.generation == s.generation - 1
    and Set("never_ready", "stale_plugin", "fresh_session", "retired").contains(s.ended.cause)
  observation owedWorkArrives = last == "pulse" and s.pending and not(s.owed)
  observation aReraisedWakeLaunches = last == "pulse" and s.reraised and s.live == Set(s.generation) and s.freshTaken == "operator"
  observation aFirstLaunchRecordsItsError = s.state == "failed" and s.failure.generation == 1 and s.failure.code != ""
    and s.failure.boundary == s.startFailure.boundary and s.failure.code == s.startFailure.code
  observation aTransientFailureWaits = s.wake and s.retryDelay >= 2 and s.waitFor == s.retryDelay and s.live == Set()
  observation aTransientRetryReachesItsCap = s.retryDelay == 64
  observation aPermanentHandlerGivesUp = last == "intake-permanent" and s.intakeGaveUp
  observation aTransientHandlerReachesItsOldBound = s.intakeDeliveries == 21 and s.intakeMinutes == 60 and s.intakeGaveUp
  observation aRegister4xxStops = last == "register-4xx" and s.live == Set() and s.wake and s.failures == 1
  observation aLiveSiblingPreventsMemoryRecovery = last == "memory-load" and s.peerLive and s.fresh != "memory-load"
    and s.launchSession != 0 and Set("launching", "shim_connected").contains(s.state)
  observation anUnmatchedMemoryFlagKeepsTheSession = last == "unmatched-memory" and s.fresh == "" and s.launchSession != 0
    and s.session == s.launchSession
  observation aLiveProcessRefusesFreshSession = last == "fresh-session" and s.state == "working" and s.live != Set() and s.session > 0
  observation aLoadRecoveryKeepsItsPendingTask = last == "memory-load" and s.fresh == "memory-load" and s.pending
    and s.peerSession == 2 and s.peerFailures == 1
  observation aLaterTurnHasNoRelaunchSentence = last == "turn" and s.ended.generation > 0 and s.ended.generation == s.predecessor
    and s.background and s.sentEnded == NO_END
  observation aRelaunchTellsItsFirstTurn = last == "turn" and s.sentEnded.generation > 0 and s.sentEnded.generation == s.predecessor
  observation aRepeatedStaleRegistrationIsCharged = last == "stale-register" and s.failures > 0 and s.pendingCause == "stale_plugin"
  observation aHoldExcludesTime = last == "pulse" and s.capacityHold and s.owed and s.owedAge == 0
  observation aHoldKeepsTheRelaunchWaiting = last == "pulse" and s.runningHold and s.wake and s.wakeAge == 0
  observation aRepeatedDeathKeepsItsCharge = last == "repeat-death" and s.failures == 1 and s.deaths == 1 and s.wake
  observation aMissingSessionIsReplaced = s.freshTaken == "missing" and s.launchSession == 0 and s.abandoned > 0
  observation aReraiseKeepsWaiting = last == "fresh-session" and s.reraised and s.wakeAge > 0
  observation anUnreadableStoreKeepsTheSession = last == "pulse" and not(s.storeReadable) and s.wake and s.session > 0
    and s.live == Set() and s.startFailure.code == "session_store"
  observation aRestartKeepsTheRun = last == "restart" and s.projectRun == 1 and s.wake
  observation aRefreshWaitsOutTheTurn = last == "stale-plugin" and s.staleHeld and s.state == "working"
  observation aConnectedAgentsDeadlineIsCharged = last == "deadline" and s.failures == 1 and s.pendingCause == "never_registered"
  observation anUnconnectedDeadlineIsTheInfrastructures = last == "deadline" and s.failures == 0
    and s.startFailure.code == "launcher_unconnected"
  observation aPromptRetirementRelaunches = last == "prompt-refused" and s.promptRetires == 1 and s.wake and s.pending
  observation aDisplacedEndIsUncharged = last == "pod-replaced" and s.ended.cause == "displaced" and s.wake and s.waitFor == 0
  observation aHeldSuspensionEndsTheDeath = last == "agent-exit" and s.state == "suspended" and s.failures == 0
  observation aPermanentRegistrationFails = last == "permanent-register" and s.state == "failed" and s.failures == 0
  observation aPermanentStopFails = last == "permanent-stop" and s.state == "failed" and s.failures == 0
  observation aLoadRecoveryKeepsItsPhase = s.freshTaken == "memory-load" and s.phase == 2 and s.phaseStarts == 1
    and s.live == Set(s.generation) and s.pending
  observation anArchitectFreshSessionRestartsNoPhase = last == "fresh-session" and s.architect
    and s.phase == 0 and s.phaseStarts == 0 and not(s.owed)
  observation aWorkerFreshSessionRestartsItsPhase = last == "fresh-session" and not(s.architect)
    and s.phaseStarts == 2 and s.owed
  observation aDeadShimWaitTakesFresh = last == "fresh-session" and s.state == "shim_connected"
    and s.reraised and s.wake and s.session == 0 and s.abandoned > 0
  observation aDeadLaunchingWaitTakesFresh = last == "fresh-session" and s.state == "launching"
    and s.reraised and s.wake and s.session == 0 and s.abandoned > 0
  observation aNewerLaunchRefusesTheOldRequest = last == "fresh-decide" and s.state == "launching"
    and s.live != Set() and s.session > 0 and s.failures > 0
  observation aRegistrationRefusesTheOldRequest = last == "fresh-decide" and s.state == "registered"
    and s.live != Set() and s.session > 0 and s.failures > 0
  observation aLateTransientDeliveryGivesUp = last == "intake-transient" and s.intakeDeliveries == 22 and s.intakeGaveUp
  observation aCurrentRegistrationOverturnsRefresh = last == "pulse" and s.wakeKind == "refresh"
    and not(s.wake) and s.contract == 2 and s.state != "working" and s.live != Set()
  observation aSingleDifferentExitKeepsItsSession = last == "different-exit" and s.likeExits == 1
    and s.fresh == "" and s.launchSession > 0 and s.session == s.launchSession and s.wake
  observation aLoadStartKeepsNondefaultBudgets = s.freshTaken == "memory-load" and s.live != Set()
    and s.promptRetires == 1 and s.failures > 0
  observation aLastRetirementFailsWithoutLifecycle = last == "prompt-refused" and not(s.lifecycle)
    and s.state == "failed" and s.failure.cause == "prompt_retires_exhausted"
  observation anEndInsideRefreshKeepsItsWake = last == "agent-exit" and s.wakeKind == "refresh"
    and s.wake and s.live == Set() and s.failures == 0 and s.deaths == 0 and s.death == NO_REC
  observation aReadyClearsAnEarlierStartFailure = last == "ready" and s.generation > 1
    and s.ended == NO_END and s.startFailure == NO_REC and s.pendingCause == ""
  observation aFailureClearsItsPendingCause = s.state == "failed" and s.failure.cause == "died" and s.pendingCause == ""
  observation aFinalStopRefusalStaysFailed = last == "final-stop-refused" and s.state == "failed" and not(s.wake or s.stopPending)
  observation sixUnregisteredLaunchesTellOnce = s.generation == 7 and s.projectRun == 6 and s.controllerNotices == 1
  observation aCancelledRefreshsEndIsJudged = last == "sweep" and s.deferred == NO_DEFERRED
    and s.death.code == "exit-1" and s.failures == 1 and s.deaths == 1 and s.wake
  observation aCancelledRefreshs4xxIsJudged = last == "sweep" and s.deferred == NO_DEFERRED
    and s.death.code == "exit-2" and s.failures == 1 and s.wake
  observation aCancelledRefreshsDisplacementIsJudged = last == "sweep" and s.deferred == NO_DEFERRED
    and s.ended.pod == 1 and s.ended.cause == "displaced" and s.pod == 2 and s.failures == 0 and s.wake
  observation aDeadlineKeepsTheOwnedRefresh = last == "deadline" and s.wakeKind == "refresh" and s.wake and s.failures == 0
  observation aStopRetryKeepsTheOwnedRefresh = last == "permanent-stop" and s.wakeKind == "refresh" and s.wake and s.failures == 0
  observation anIntakeHourFollowsItsFirstFailure = last == "intake-hour" and s.intakeDeliveries == 1
    and s.intakeMinutes == 60 and not(s.intakeGaveUp)
  observation aRestartDropsTheRetryDelay = last == "restart" and s.projectRun == 1 and s.retryDelay == 0 and s.wake
  observation anOomNoteSurvivesAFailedLaunch = last == "turn" and s.note.generation > 0
    and s.note.generation < s.generation - 1 and s.sentNote == s.note
  observation aSentenceSurvivesAnUnstartedTry = last == "turn" and s.sentEnded.generation > 0
    and s.sentEnded.generation < s.generation - 1 and s.sentEnded.generation == s.predecessor
  observation aFailedWorkersFreshSessionRestartsItsOwedPhase = last == "fresh-session"
    and s.failure == NO_FAILURE and s.promptRetires == 0 and s.phaseStarts == 2 and s.pending and s.owed
  observation aFreshSessionOutsideTheIssuesRoleRestartsNoPhase = last == "fresh-session" and not(s.worksPhase)
    and s.phaseStarts == 1 and not(s.owed)
  observation aTerminalDeadlineKeepsItsProcessForTheStop = last == "deadline" and s.state == "failed"
    and s.failure.cause == "never_registered" and s.stopPending and s.live == Set(s.generation)
  observation aTerminalStaleRegistrationKeepsItsProcessForTheStop = last == "stale-register" and s.state == "failed"
    and s.failure.cause == "stale_plugin" and s.stopPending and s.live == Set(s.generation)
  observation aHeldRefreshStartsAfterTurn = last == "end-turn" and s.wake and s.wakeKind == "refresh" and s.pluginIntent
  observation aSiblingBudgetSurvivesLoadRecovery = last == "pulse" and s.freshTaken == "memory-load"
    and s.peerFailures == 1 and not(s.peerLive) and s.peerSession == 2 and s.live != Set()
  observation anUnchargedFailureAllowsFresh = last == "fresh-session" and s.startFailure != NO_REC
    and s.failures == 0 and s.abandoned > 0 and s.live == Set() and s.wake and s.session == 0
  observation aPodChangeRefusesTheOldRequest = last == "fresh-decide" and s.pod == 2 and s.session > 0 and s.ask == NO_ASK
  observation aStopRetryWaits = last == "stop-refused" and s.waitFor > s.waited and s.live != Set() and s.failures == 0
  observation aNewPhaseTaskDoesNotInheritAnOldNote = last == "turn" and s.note.generation > 0
    and s.task != s.note.task and s.sentNote == NO_NOTE and s.pending
  observation aCapacityHoldPreservesAnOngoingTurn = last == "capacity-off" and s.state == "working"
    and s.live == Set(s.generation) and s.generation == 1 and s.session > 0 and s.pending and s.task > 0 and s.confirmed
  observation aRealDeathCanEndATurnUnderCapacityHold = last == "agent-exit" and s.capacityHold and s.deathCharged
    and s.live == Set() and s.failures == 1 and s.deaths == 1 and s.wake and s.pending and not(s.confirmed)
  observation aHeldDeadlineOverridesTheQueuedRefresh = last == "deadline" and s.state == "suspended"
    and s.live == Set() and not(s.wake) and s.failures == 0

  // Named tests run the same transitions and monitors as the searches. Each starts from row 0.
  run registrationRetriesTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register-unanswered"))
    .then(take("register-unanswered")).then(take("register"))
    .expect(aRegisterIsRetried and broken == Set())
  run infrastructureRunTest = reset(0).then(take("spawn"))
    .then(take("peer-infra")).then(take("peer-infra")).then(take("infra-launch"))
    .then(take("peer-infra")).then(take("peer-infra")).then(take("peer-infra"))
    .expect(aRunReachesSix and broken == Set())
  run projectSuccessEndsTheRunTest = reset(0)
    .then(take("peer-infra")).then(take("peer-infra")).then(take("peer-infra")).then(take("peer-infra")).then(take("peer-infra"))
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready")).then(take("peer-infra"))
    .expect(s.projectRun == 1 and s.controllerNotices == 0 and broken == Set())
  run permanentStartTest = reset(0).then(take("spawn")).then(take("permanent-start"))
    .expect(aPermanentStartFails and s.failures == 0 and broken == Set())
  run owedWorkTest = reset(0).then(take("owe")).then(take("capacity-on"))
    .then(take("pulse")).then(take("pulse")).then(take("capacity-off"))
    .then(take("pulse")).then(take("pulse")).expect(owedWorkArrives and broken == Set())
  run backoffSurvivesTheRelaunchTest = reset(0)
    .then(take("spawn")).then(take("infra-launch")).then(take("pulse")).then(take("pulse")).then(take("infra-launch"))
    .expect(s.retryDelay == 2 and s.waitFor == 2 and broken == Set())
  run backoffReachesItsCapTest = reset(0).then(take("spawn"))
    .then(take("stop-refused")).then(take("pulse")).then(take("stop-refused")).then(take("pulse"))
    .then(take("stop-refused")).then(take("pulse")).then(take("stop-refused")).then(take("pulse"))
    .then(take("stop-refused")).then(take("pulse")).then(take("stop-refused")).then(take("pulse"))
    .then(take("stop-refused")).then(take("pulse")).then(take("stop-refused"))
    .expect(s.retryDelay == 64 and s.failures == 0 and s.live == Set(1) and broken == Set())
  run unreadableStoreTwoExitRecoveryTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("close")).then(take("reopen")).then(take("pulse")).then(take("pulse"))
    .then(take("agent-exit")).then(take("pulse")).then(take("pulse")).then(take("agent-exit"))
    .then(take("store-unreadable")).then(take("pulse")).then(take("pulse"))
    .expect(s.freshTaken == "two-like-exits" and s.launchSession == 0 and s.abandoned == 2 and broken == Set())
  run repeatedFreshRequestKeepsTheWakeTest = reset(0)
    .then(take("spawn")).then(take("agent-exit")).then(take("pulse"))
    .then(take("fresh-session")).then(take("pulse")).then(take("fresh-session")).then(take("pulse"))
    .then(take("fresh-session")).then(take("pulse"))
    .expect(broken == Set())
  run failedLiveResumeTakesAFreshSessionTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("close")).then(take("reopen")).then(take("pulse")).then(take("pulse"))
    .then(take("agent-exit")).then(take("pulse")).then(take("pulse")).then(take("fresh-session"))
    .expect(aFreshRequestReplacesAFailedLaunch and s.live == Set() and s.wake and broken == Set())
  run loadMarkIsHonouredAtTheLaunchTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("close")).then(take("reopen")).then(take("pulse")).then(take("pulse"))
    .then(take("memory-load")).then(take("pulse")).then(take("pulse"))
    .expect(aLoadMemoryKillStartsFresh and s.failures == 1 and broken == Set())
  run deathReportedAgainChargesOnceTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("owe")).then(take("pulse")).then(take("pulse")).then(take("turn"))
    .then(take("lifecycle-off")).then(take("agent-exit")).then(take("lifecycle-on")).then(take("repeat-death"))
    .then(take("restart"))
    .expect(s.failures == 1 and s.deaths == 1 and s.wake and broken == Set())
  run relaunchSentenceNamesThePreviousProcessTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("agent-exit")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("upgrade")).then(take("stale-plugin")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("register")).then(take("ready")).then(take("turn"))
    .expect(s.sentEnded.pod == 1 and s.sentEnded.generation == 2 and s.sentEnded.cause == "stale_plugin"
      and s.sentEnded == s.ended and not(s.pluginMark) and broken == Set())
  run noteNamesTheDeathsPodTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("owe")).then(take("pulse")).then(take("pulse")).then(take("turn"))
    .then(take("pod-replaced")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("register")).then(take("ready")).then(take("turn"))
    .then(take("memory-load")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("register")).then(take("ready")).then(take("turn"))
    .expect(s.sentNote.pod == 2 and s.sentNote.generation == 2 and s.sentNote.at < s.clock and broken == Set())
  run staleRegistrationsFailAtTheLimitTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("ready"))
    .then(take("upgrade")).then(take("stale-plugin")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("stale-register")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("stale-register")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("stale-register"))
    .expect(s.state == "failed" and s.failure.cause == "stale_plugin" and s.failures == 3 and broken == Set())
  run staleRelaunchIsNotClobberedByARegistrationRetryTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("stale-register"))
    .expect(s.wake and s.pluginIntent and not(canTake(s, "register-unanswered")) and broken == Set())
  pure val launchingOne = { ...initial, state: "launching", generation: 1, live: Set(1) }
  pure val wrongFields = {
    val right = infrastructure(launchingOne, "kubernetes", "transient", "ServiceUnavailable", true)
    { ...right, startFailure: { ...right.startFailure, boundary: "github", class: "permanent", code: "403" } }
  }
  run wrongFailureFieldsAreRejectedTest = reset(0)
    .expect(monitor(launchingOne, "infra-launch", wrongFields).contains("failureFieldsRecorded"))
  action play(row: int): bool = SCRIPTS.nth(row).length().reps(i => take(SCRIPTS.nth(row).nth(i)))
  // Second reading, finding 5: the approved success boundary is first registration.
  run sixUnregisteredLaunchesTellOnceAndTheSeventhEndsTheRunTest = reset(0)
    .then(take("spawn"))
    .then(6.reps(_ => take("deadline").then(take("pulse")).then(take("pulse"))))
    .expect(sixUnregisteredLaunchesTellOnce and broken == Set())
    .then(take("hello")).then(take("register"))
    .expect(s.projectRun == 0 and not(s.runTold) and s.controllerNotices == 1 and broken == Set())
  run aConnectionAloneDoesNotEndTheRunTest = reset(0)
    .then(5.reps(_ => take("peer-infra"))).then(take("spawn")).then(take("hello")).then(take("peer-infra"))
    .expect(aRunReachesSix and broken == Set())
  // Findings 6 to 12, in the order their hand traces were reported.
  run aDeliveryAfterTwentyOneFailuresAndTheHourGivesUpTest = reset(0).then(play(46))
    .expect(aLateTransientDeliveryGivesUp and broken == Set())
  run aCurrentReregistrationOverturnsTheRefreshTest = reset(0).then(play(47))
    .expect(aCurrentRegistrationOverturnsRefresh and broken == Set())
  run oneDifferentResumedExitKeepsTheSessionTest = reset(0).then(play(48))
    .expect(aSingleDifferentExitKeepsItsSession and broken == Set())
  run aLoadStartAfterPromptRetirementKeepsTheBudgetTest = reset(0).then(play(49))
    .expect(aLoadStartKeepsNondefaultBudgets and broken == Set())
  run theLastRetirementDoesNotAskTheLifecycleTest = reset(0).then(play(50))
    .expect(aLastRetirementFailsWithoutLifecycle and broken == Set())
  run anObservationInsideRefreshDecidesNothingTest = reset(0).then(play(51))
    .expect(anEndInsideRefreshKeepsItsWake and broken == Set())
  run readyClearsTheEarlierStartFailureTest = reset(0).then(play(52))
    .expect(aReadyClearsAnEarlierStartFailure and broken == Set())
  run terminalFailureClearsThePendingCauseTest = reset(0).then(play(53))
    .expect(aFailureClearsItsPendingCause and broken == Set())
  // Finding 13: discard mutations fail the same progress monitor as an indefinite delay.
  pure val owedBefore = { ...initial, owed: true, owedAge: 1 }
  pure val wakeBefore = { ...initial, state: "launching", wake: true, reraised: true, promptRetires: 1 }
  run discardedObligationsAreRejectedTest = reset(0)
    .expect(monitor(owedBefore, "pulse", { ...owedBefore, owed: false, owedAge: 0 }).contains("owedWorkReachesTheClaim")
      and monitor(wakeBefore, "pulse", { ...wakeBefore, wake: false, wakeAge: 0 }).contains("relaunchWakeReachesLaunch"))
  // Finding 14: these two shorter traces do not establish a retired-session history.
  run aGenericTwoExitRecoveryIsNotARetiredSessionWitnessTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("stale-register")).then(take("pulse")).then(take("pulse"))
    .then(take("agent-exit")).then(take("pulse")).then(take("pulse"))
    .then(take("agent-exit")).then(take("pulse")).then(take("pulse"))
    .expect(s.freshTaken == "two-like-exits" and not(aRetiredSessionThatCannotRunStartsNewAfterTwoExits) and broken == Set())
  run theEightEventPendingTaskRecoveryTest = reset(0)
    .then(take("peer-relaunched")).then(take("spawn")).then(take("hello")).then(take("stale-register"))
    .then(take("owe")).then(take("pulse")).then(take("pulse")).then(take("memory-load"))
    .expect(aLoadRecoveryKeepsItsPendingTask and broken == Set())
  run permanentRegistrationAndStopFailTest = reset(0).then(play(38))
    .expect(aPermanentRegistrationFails and broken == Set())
    .then(reset(0)).then(play(39)).expect(aPermanentStopFails and broken == Set())
  run loadRecoveryKeepsASecondPhaseTest = reset(0).then(play(40))
    .expect(aLoadRecoveryKeepsItsPhase and broken == Set())
  run aFreshSessionDistinguishesArchitectAndWorkerTest = reset(0).then(play(41))
    .expect(anArchitectFreshSessionRestartsNoPhase and broken == Set())
    .then(reset(0)).then(play(42)).expect(aWorkerFreshSessionRestartsItsPhase and broken == Set())
  run deadShimAndLaunchingWaitsTakeFreshTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("stale-register"))
    .then(take("pulse")).then(take("pulse")).then(take("hello")).then(take("agent-exit"))
    .expect(s.state == "shim_connected" and s.gone and s.live == Set() and s.wake and s.session > 0 and s.generation == 2)
    .then(take("fresh-session")).expect(aDeadShimWaitTakesFresh and s.generation == 2 and broken == Set())
    .then(take("pulse")).then(take("pulse"))
    .expect(s.generation == 3 and s.live == Set(3) and s.launchSession == 0 and s.freshTaken == "operator" and not(s.wake) and broken == Set())
    .then(reset(0)).then(REOPENED.length().reps(i => take(REOPENED.nth(i))))
    .then(take("agent-exit")).then(take("pulse"))
    .expect(s.state == "launching" and s.gone and s.live == Set() and s.wake and s.session > 0 and s.generation == 2)
    .then(take("fresh-session")).expect(aDeadLaunchingWaitTakesFresh and s.generation == 2 and broken == Set())
    .then(take("pulse"))
    .expect(s.generation == 3 and s.live == Set(3) and s.launchSession == 0 and s.freshTaken == "operator" and not(s.wake) and broken == Set())
  run freshRequestsDoNotChaseANewerLaunchOrRegistrationTest = reset(0).then(play(44))
    .expect(aNewerLaunchRefusesTheOldRequest and broken == Set())
    .then(reset(0)).then(play(45)).expect(aRegistrationRefusesTheOldRequest and broken == Set())
    .then(reset(0)).then(take("spawn")).then(take("hello")).then(take("register"))
    .then(take("agent-exit")).then(take("fresh-read")).then(take("pod-replaced")).then(take("fresh-decide"))
    .expect(s.pod == 2 and s.session > 0 and s.ask == NO_ASK and broken == Set())
  run aRefusedFinalStopIsNotRetriedTest = reset(0).then(play(54))
    .expect(aFinalStopRefusalStaysFailed and s.live == Set(s.generation)
      and not(canTake(s, "final-stop-succeeded")) and broken == Set())
  run aCancelledRefreshRejudgesAllPhysicalEndsTest = reset(0).then(play(56))
    .expect(aCancelledRefreshsEndIsJudged and broken == Set())
    .then(take("pulse")).then(take("pulse")).expect(s.live == Set(s.generation) and broken == Set())
    .then(reset(0)).then(play(57)).expect(aCancelledRefreshs4xxIsJudged and broken == Set())
    .then(reset(0)).then(play(58)).expect(aCancelledRefreshsDisplacementIsJudged and broken == Set())
  run queuedRefreshOwnsItsDeadlineAndStopEventsTest = reset(0).then(play(59))
    .expect(aStopRetryKeepsTheOwnedRefresh and broken == Set())
  run theIntakeClockStartsAtItsFirstFailureTest = reset(0)
    .expect(not(canTake(s, "intake-hour"))).then(play(60))
    .expect(anIntakeHourFollowsItsFirstFailure and broken == Set())
  run retryDelaySurvivesLaunchButNotRestartTest = reset(0).then(play(61))
    .expect(aRestartDropsTheRetryDelay and broken == Set())
  run theFirstTaskNoteSurvivesAFailedLaunchTest = reset(0).then(play(62))
    .expect(anOomNoteSurvivesAFailedLaunch and s.sentEnded.generation == s.predecessor and broken == Set())
  run aRelaunchSentenceUsesTheActualPredecessorTest = reset(0).then(play(63))
    .expect(aSentenceSurvivesAnUnstartedTry and broken == Set())
  run failedRetryAndResumeUseDifferentPhaseRulesTest = reset(0).then(play(64))
    .expect(aFailedWorkersFreshSessionRestartsItsOwedPhase and broken == Set())
    .then(reset(0)).then(play(65)).expect(aFreshSessionOutsideTheIssuesRoleRestartsNoPhase and broken == Set())
    .then(reset(0)).then(play(73)).expect(aFreshSessionOutsideTheIssuesRoleRestartsNoPhase and s.pending and broken == Set())
  run terminalDeadlineAndStaleRefusalsKeepTheProcessTest = reset(0).then(play(66))
    .expect(s.state == "failed" and s.live == Set(s.generation) and not(s.stopPending or s.wake) and broken == Set())
    .then(reset(0)).then(play(67))
    .expect(s.state == "failed" and s.live == Set(s.generation) and not(s.stopPending or s.wake) and broken == Set())
  run aHeldRefreshIsRaisedAtTurnEndTest = reset(0).then(play(68))
    .expect(aHeldRefreshStartsAfterTurn and broken == Set())
  run aLoadRecoveryKeepsIndependentSiblingFieldsTest = reset(0).then(play(69))
    .expect(aSiblingBudgetSurvivesLoadRecovery and broken == Set())
  run anUnchargedRecordedStartFailureAllowsFreshTest = reset(0).then(play(70))
    .expect(anUnchargedFailureAllowsFresh and broken == Set())
  run aPodFenceIsIndependentOfTheGenerationFenceTest = reset(0).then(play(71))
    .expect(aPodChangeRefusesTheOldRequest and broken == Set())
  run aRetryableStopWaitsBeforeAnotherAttemptTest = reset(0).then(play(72))
    .expect(aStopRetryWaits and not(canTake(s, "stop-refused") or canTake(s, "permanent-stop")) and broken == Set())
  run aRestartedPhaseTaskDoesNotInheritThePreviousTasksNoteTest = reset(0).then(play(74))
    .expect(aNewPhaseTaskDoesNotInheritAnOldNote and broken == Set())
  run capacityHoldChangesKeepTheRunningProcessAndConfirmedTaskTest = reset(0).then(play(75))
    .expect(aCapacityHoldPreservesAnOngoingTurn and broken == Set())
  run aCapacityHoldDoesNotMaskARealDeathTest = reset(0).then(play(76))
    .expect(aRealDeathCanEndATurnUnderCapacityHold and broken == Set())
  run shortestFailedLaunchRecoveryAndSentenceTracesTest = reset(0)
    .then(take("spawn")).then(take("hello")).then(take("register")).then(take("agent-exit"))
    .then(take("pulse")).then(take("pulse")).then(take("fresh-session"))
    .expect(aFreshRequestReplacesAFailedLaunch and broken == Set())
    .then(reset(0)).then(take("spawn")).then(take("agent-exit")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("register")).then(take("ready")).then(take("turn"))
    .expect(aRelaunchTellsItsFirstTurn and broken == Set())
    .then(reset(0)).then(take("spawn")).then(take("agent-exit")).then(take("pulse")).then(take("pulse"))
    .then(take("hello")).then(take("register")).then(take("ready")).then(take("background-work")).then(take("turn"))
    .expect(aLaterTurnHasNoRelaunchSentence and broken == Set())
  run aHeldSuspensionCompletesBeforeAnOwnedDeadlineProbeTest = reset(0).then(play(77))
    .expect(aHeldDeadlineOverridesTheQueuedRefresh and broken == Set())
}
