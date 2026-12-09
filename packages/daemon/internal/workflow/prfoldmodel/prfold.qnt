module prfold_model {
  const BOUND: int
  const EVENT_BOUND: int
  import prfold_protocol(MOVE_BOUND = 2 * BOUND, WAIT_BOUND = BOUND, STEP_BOUND = 2 * BOUND,
    SETTLED_BOUND = BOUND, HORIZON = EVENT_BOUND).* from "./protocol"
  import prfold_scenarios.* from "./scenarios"

  action init = {
    nondet pick = 0.to(2 * SCRIPTS.length() - 1).oneOf()
    val row = if (pick < SCRIPTS.length()) pick else pick % 4
    reset(row, SCRIPTS[row]._1)
  }
  action step = {
    val script = SCRIPTS[scenario]._2
    nondet event = (if (pc >= EVENT_BOUND) Set(ev("idle", 0))
      else if (scenario < 4) laneEvents(s.lane).filter(x => canTake(s, x)).union(Set(ev("idle", 0)))
      else if (pc < script.length()) Set(ev(script[pc]._1, script[pc]._2)) else Set(ev("idle", 0))).oneOf()
    take(event)
  }
  action scripted(row: int): bool = reset(row, SCRIPTS[row]._1).then(
    SCRIPTS[row]._2.length().reps(i => take(ev(SCRIPTS[row]._2[i]._1, SCRIPTS[row]._2[i]._2))))

  invariant allHolds = broken == Set()
  invariant theSettlementThatStandsIsThePushesFirstOne = not(broken.contains("theSettlementThatStandsIsThePushesFirstOne"))
  invariant aReopenThatNamesNoHeadMovesNone = not(broken.contains("aReopenThatNamesNoHeadMovesNone"))
  invariant anEarlySettlementIsAppliedAtItsHead = not(broken.contains("anEarlySettlementIsAppliedAtItsHead"))
  invariant aWebhookHeadIsNotUndone = not(broken.contains("aWebhookHeadIsNotUndone"))
  invariant theMergeStateNamesItsReadAndHead = not(broken.contains("theMergeStateNamesItsReadAndHead"))
  invariant theHistoriesKeepTheirBounds = not(broken.contains("theHistoriesKeepTheirBounds"))
  invariant aDecidingReviewIsCountedAtCompletion = not(broken.contains("aDecidingReviewIsCountedAtCompletion"))
  invariant aReviewIsJudgedOneWay = not(broken.contains("aReviewIsJudgedOneWay"))
  invariant aReviewActsOnce = not(broken.contains("aReviewActsOnce"))
  invariant aStuckNoticeNamesTheReviewsSetAside = not(broken.contains("aStuckNoticeNamesTheReviewsSetAside"))
  invariant aFailedReadKeepsTheCompletion = not(broken.contains("aFailedReadKeepsTheCompletion"))
  invariant aLateRequestForChangesEndsTheRound = not(broken.contains("aLateRequestForChangesEndsTheRound"))
  invariant anUndecidedRoundIsReadAgain = not(broken.contains("anUndecidedRoundIsReadAgain"))
  invariant aLingeringMemberMovesNothing = not(broken.contains("aLingeringMemberMovesNothing"))
  invariant aMergeTheReadFindsIsRecorded = not(broken.contains("aMergeTheReadFindsIsRecorded"))
  invariant anUnknownMergeabilityIsReadAgain = not(broken.contains("anUnknownMergeabilityIsReadAgain"))
  invariant anUnconfirmedEventMovesNothing = not(broken.contains("anUnconfirmedEventMovesNothing"))
  invariant theRecordShowsEachLoginsNewestReview = not(broken.contains("theRecordShowsEachLoginsNewestReview"))
  invariant aBasePushReadsTwiceInEveryConflictPhase = not(broken.contains("aBasePushReadsTwiceInEveryConflictPhase"))
  invariant aPushToAnIssueBranchIsABasePush = not(broken.contains("aPushToAnIssueBranchIsABasePush"))
  invariant anApprovalEndsTheRoundOnlyAfterTheCompletion = not(broken.contains("anApprovalEndsTheRoundOnlyAfterTheCompletion"))
  invariant aReviewDecidesOnlyItsRound = not(broken.contains("aReviewDecidesOnlyItsRound"))
  invariant aRateLimitedReadIsMadeAgain = not(broken.contains("aRateLimitedReadIsMadeAgain"))
  invariant aCompletionAfterItsOwnReviewIsRecorded = not(broken.contains("aCompletionAfterItsOwnReviewIsRecorded"))
  invariant aMergedRoundWaitsForNoReview = not(broken.contains("aMergedRoundWaitsForNoReview"))
  invariant anUnmergeableNoticeWaitsForASecondRead = not(broken.contains("anUnmergeableNoticeWaitsForASecondRead"))
  invariant aMoveToAcceptingTellsTheArchitect = not(broken.contains("aMoveToAcceptingTellsTheArchitect"))
  invariant onlyAMergeIntoTheDefaultBranchCloses = not(broken.contains("onlyAMergeIntoTheDefaultBranchCloses"))
  invariant anAggregateOnlySettlementSaysSo = not(broken.contains("anAggregateOnlySettlementSaysSo"))
  invariant noMergeAskWhileCIRuns = not(broken.contains("noMergeAskWhileCIRuns"))
  invariant aChangesRequestStartsTheArchitect = not(broken.contains("aChangesRequestStartsTheArchitect"))
  invariant anOffGateStaysOpenAtItsVersion = not(broken.contains("anOffGateStaysOpenAtItsVersion"))
  invariant anAnswerIsToldOnce = not(broken.contains("anAnswerIsToldOnce"))
  invariant aSupersededChangesRequestIsNotTold = not(broken.contains("aSupersededChangesRequestIsNotTold"))
  invariant aRootWithDoneBlockersStarts = not(broken.contains("aRootWithDoneBlockersStarts"))
  invariant aWaitIsLoggedOncePerChange = not(broken.contains("aWaitIsLoggedOncePerChange"))
  invariant aCatchUpRunsOnePass = not(broken.contains("aCatchUpRunsOnePass"))
  invariant aMemberDispatchMovedLeavesItsTree = not(broken.contains("aMemberDispatchMovedLeavesItsTree"))
  invariant aFactThatWritesNothingRunsNoPass = not(broken.contains("aFactThatWritesNothingRunsNoPass"))
  invariant aTreeWithALiveMemberIsNotRetired = not(broken.contains("aTreeWithALiveMemberIsNotRetired"))

  pure def position(log: List[Ev], event: Ev, after: int): int =
    range(after + 1, log.length()).foldl(-1, (found, i) => if (found < 0 and log[i] == event) i else found)
  observation aSettlementArrivesAgainAfterARenumberedOne = s.lane == "fold" and s.f.pr.generation == 5
    and s.f.pr.runs.length() == 2 and not(runOpen(s.f.pr)) and last == ev("push", 0)
    and position(s.f.log, ev("settle", 0), position(s.f.log, ev("settle", 1), -1)) >= 0
  observation anEmptyHeadReopenKeepsTheHead = s.lane == "fold" and last == ev("reopen", 0) and s.f.pr.head == "h2" and not(s.f.pr.runsSet)
  observation anEarlySettlementWakesAtItsHead = s.lane == "fold" and last.k == "sync" and s.f.pr.checkedHead == "h2"
    and s.f.wakes == 1 and position(s.f.log, ev("settle", 0), -1) < position(s.f.log, ev("sync", 0), -1)
  observation aFollowDropsAfterTheWebhook = s.lane == "fold" and last.k == "follow-sync" and s.f.follow.dropped and s.f.pr.head == "h3"
  observation aMergeReadIsStamped = s.lane == "fold" and s.f.pr.stateReadAt == 5 and s.f.pr.stateHead == "h2" and s.f.pr.mergeState == "clean"
  observation aRunReachesItsBound = s.lane == "fold" and s.f.log.length() > 4 and not(runOpen(s.f.pr))
    and s.f.log[0] == ev("sync", 0) and position(s.f.log, ev("push", 0), -1) < 0
  observation aCompletionReadsTheMissingApproval = s.lane == "review" and last.k == "complete" and s.r.phase == "accepting"
    and s.r.applies == [1] and not(s.r.applied.contains(("webhook", 1)))
  observation aCompletionSelectsTheNewestDecision = s.lane == "review" and last.k == "complete" and s.r.applies == [2] and s.r.phase == "implementing"
  observation aReviewDeliveredTwoWaysActsOnce = s.lane == "review" and last == ev("deliver", 0) and s.r.acted == Set(1)
    and s.r.applied.contains(("webhook", 1)) and s.r.row.dstate == "approved"
  observation aStuckNoticeNamesRefusedReviews = s.lane == "review" and s.r.notices.foldl(false, (b, n) => b or (n.cause == "undecided" and n.named.length() == 2))
  observation aFailedCompletionReadCompletes = s.lane == "review" and s.r.readFails and s.r.row.completed
  observation aLateChangesRequestRejects = s.lane == "review" and last == ev("deliver", 1) and s.r.phase == "implementing" and s.r.rounds == 1
    and reviewOf(s.r, 2).at < s.r.row.completedAt
  observation anUndecidedRoundGetsItsNextRead = s.lane == "review" and last.k == "reread" and s.r.acted.contains(1)
  observation aLingeringCompletionIsRefused = s.lane == "review" and last.k == "complete" and s.r.lingering and not(s.r.row.completed)
  observation aReadyReadRecordsAMerge = s.lane == "review" and last.k == "ready" and s.r.phase == "done" and s.r.prState == "merged"
  observation anUnknownHandoffClimbs = s.lane == "review" and last.k == "complete" and s.r.row.completed and s.r.ladder
  observation aForgedReviewIsIgnored = s.lane == "review" and last == ev("deliver", 0) and s.r.reviews.length() == 0 and s.r.row.dstate == "" and s.r.row.refused == ""
  observation theListKeepsTwoLogins = s.lane == "review" and last.k == "pass" and s.r.logins.length() == 2
    and s.r.logins.foldl(false, (found, l) => found or (l.author == "app" and l.state == "CHANGES_REQUESTED"))
  observation aRetroBasePushGetsBothReads = s.lane == "review" and last.k == "base-read" and s.r.phase == "retro" and s.r.baseReads == 0 and s.r.clock > 1
  observation anIssueBranchAsksItsStack = s.lane == "review" and s.r.stackedMoved and s.r.stackedAsked
  observation anApprovalWaitsThenCompletes = s.lane == "review" and last.k == "complete" and s.r.row.completed and s.r.phase == "accepting"
    and s.r.applied.contains(("webhook", 1))
  observation anOldEntryDecidesNothing = s.lane == "review" and last == ev("deliver", 0) and s.r.row.entry == 2 and s.r.row.dstate == "" and s.r.seenId == 0
  observation aLimitedReadRunsAfterReset = s.lane == "review" and last.k == "owed-read" and s.r.limitedUntil != 0 and s.r.clock >= s.r.limitedUntil and not(s.r.owedRead)
  observation anOwnMoveKeepsItsCompletion = s.lane == "review" and last.k == "complete" and s.r.phase == "implementing" and s.r.row.ownMoved and s.r.row.completed
  observation aMergedUndecidedRoundEnds = s.lane == "review" and s.r.prState == "merged" and s.r.phase == "accepting" and s.r.row.completed and s.r.row.dstate == ""
  observation anUnmergeableHeadIsToldOnItsSecondRead = s.lane == "review" and last.k == "merge-read" and s.r.clock >= s.r.unmergeable.at + SECOND_READ
    and s.r.notices.foldl(false, (b, n) => b or n.cause == "merge-state")
  observation aCleanReadTellsOfAccepting = s.lane == "review" and last.k == "merge-read" and s.r.phase == "accepting"
    and s.r.unmergeable.head != "" and s.r.notices.foldl(false, (b, n) => b or n.cause == "accepting")
  observation aNonDefaultMergeLeavesTheIssueOpen = s.lane == "review" and s.r.prState == "merged" and s.r.mergedBase != DEFAULT_BASE
    and s.r.phase == "merging" and s.r.readyRefused and s.r.toldOtherBase == 1
  observation anAggregateOnlySettlementIsNamedFirst = s.lane == "review" and last == ev("settle", 1) and s.r.aggregateFirst
  observation aRunningCIHoldsThenSettlesRed = s.lane == "review" and last.k == "merge-read" and s.r.putOffAt != 0 and s.r.asks == 1
  observation aPutOffAskReachesItsTwoHourBound = s.lane == "review" and s.r.released2h and s.r.asks == 1
  observation aChangesRequestReachesAWaitingArchitect = s.lane == "gate" and last.k == "changes" and s.g.waiting and s.g.tasks.length() == 1
  observation anOffOpeningSurvivesRegistration = s.lane == "gate" and last == ev("register", 0) and s.g.gated and s.g.approvedMark == 0 and gateOpen(s.g)
  observation anAnswerResumesOneTurn = s.lane == "gate" and last.k == "reconcile" and s.g.taken.select(t => t.kind == "resume").length() == 1 and s.g.tasks.length() == 0
  observation aLaterApprovalSuppressesOldChanges = s.lane == "gate" and last.k == "replay-changes" and gateOpen(s.g) and s.g.tasks.length() == 0
  observation aRootStartsBesideItsHeldChild = s.lane == "admit" and s.a.started and not(s.a.blocked) and s.a.childHeld and s.a.xDone and s.a.yDone
  observation aWaitIsLoggedAtItsChangesAndEnd = s.lane == "admit" and s.a.started and s.a.logs == 3
  observation aCatchUpEndsWithOnePass = s.lane == "admit" and last.k == "catch-up-end" and s.a.catchUpEvents == 2 and s.a.passes == 1
  observation aClearedParentLeavesTheOldTree = s.lane == "admit" and last.k == "todo" and s.a.mTree == "M" and not(s.a.beneath)
  observation aNoopFactRunsNoPass = s.lane == "admit" and last.k == "fact-noop" and s.a.passes == 0
  observation aLiveMemberRefusesRetirement = s.lane == "admit" and last.k == "close" and s.a.wLive and s.a.refusedClose and not(s.a.retired) and not(s.a.released)
  observation aRetireCommitsBeforeRelease = s.lane == "admit" and last.k == "release" and s.a.refusedClose and s.a.retired and s.a.released
  observation aVersionHandbackTakesOneTurn = s.lane == "gate" and last.k == "reconcile"
    and s.g.taken.select(t => t.kind == "resume" and t.reason == "version" and t.version == 2).length() == 1 and s.g.tasks.length() == 0

  run renumberedSettlementTest = scripted(4).expect(aSettlementArrivesAgainAfterARenumberedOne and broken == Set())
  run emptyHeadReopenTest = scripted(5).expect(anEmptyHeadReopenKeepsTheHead and broken == Set())
  run earlySettlementTest = scripted(6).expect(anEarlySettlementWakesAtItsHead and broken == Set())
  run followHeadWindowTest = scripted(7).expect(aFollowDropsAfterTheWebhook and broken == Set())
  run mergeReadAndHeadMoveTest = scripted(8).expect(s.f.pr.head == "h3" and s.f.pr.stateReadAt == 0 and broken == Set())
  run runBoundTest = scripted(9).expect(aRunReachesItsBound and broken == Set())
  run completionReadTest = scripted(10).expect(aCompletionReadsTheMissingApproval and broken == Set())
  run newestReviewTest = scripted(11).expect(aCompletionSelectsTheNewestDecision and broken == Set())
  run duplicateReviewTest = scripted(12).expect(aReviewDeliveredTwoWaysActsOnce and broken == Set())
  run refusedReviewNoticeTest = scripted(13).expect(aStuckNoticeNamesRefusedReviews and broken == Set())
  run readFailureTest = scripted(14).expect(aFailedCompletionReadCompletes and broken == Set())
  run lateChangesRequestTest = scripted(15).expect(aLateChangesRequestRejects and broken == Set())
  run boundedRereadTest = scripted(16).expect(anUndecidedRoundGetsItsNextRead and broken == Set())
  run lingeringCompletionTest = scripted(17).expect(aLingeringCompletionIsRefused and broken == Set())
  run readyReadTest = scripted(18).expect(aReadyReadRecordsAMerge and broken == Set())
  run unknownHandoffTest = scripted(19).expect(not(s.r.ladder) and s.r.ladderRead == "clean" and broken == Set())
  run forgedEventTest = scripted(20).expect(s.r.prState == "open" and s.r.row.dstate == "" and broken == Set())
  run newestLoginTest = scripted(21).expect(theListKeepsTwoLogins and broken == Set())
  run retroBasePushTest = scripted(22).expect(aRetroBasePushGetsBothReads and broken == Set())
  run issueBranchPushTest = scripted(23).expect(anIssueBranchAsksItsStack and broken == Set())
  run approvalWaitsTest = scripted(24).expect(anApprovalWaitsThenCompletes and broken == Set())
  run oldRoundTest = scripted(25).expect(anOldEntryDecidesNothing and broken == Set())
  run rateLimitResetTest = scripted(26).expect(aLimitedReadRunsAfterReset and broken == Set())
  run completionAfterMoveTest = scripted(27).expect(anOwnMoveKeepsItsCompletion and broken == Set())
  run mergedRoundTest = scripted(28).expect(aMergedUndecidedRoundEnds and broken == Set())
  run secondMergeReadTest = scripted(29).expect(anUnmergeableHeadIsToldOnItsSecondRead and broken == Set())
  run acceptingNoticeTest = scripted(30).expect(aCleanReadTellsOfAccepting and broken == Set())
  run defaultBaseTest = scripted(31).expect(aNonDefaultMergeLeavesTheIssueOpen and broken == Set())
  run aggregateOnlyTest = scripted(32).expect(anAggregateOnlySettlementIsNamedFirst and broken == Set())
  run runningCITest = scripted(33).expect(aRunningCIHoldsThenSettlesRed and broken == Set())
  run putOffBoundTest = scripted(34).expect(aPutOffAskReachesItsTwoHourBound and broken == Set())
  run changesRequestTest = scripted(35).expect(aChangesRequestReachesAWaitingArchitect and broken == Set())
  run offGateTest = scripted(36).expect(not(gateOpen(s.g)) and s.g.latest == 2 and broken == Set())
  run answerOnceTest = scripted(37).expect(anAnswerResumesOneTurn and broken == Set())
  run oldAnswerTest = scripted(38).expect(s.g.tasks.length() == 0 and broken == Set())
  run supersededChangesTest = scripted(39).expect(aLaterApprovalSuppressesOldChanges and broken == Set())
  run blockersTest = scripted(40).expect(aRootStartsBesideItsHeldChild and broken == Set())
  run waitLogTest = scripted(41).expect(aWaitIsLoggedAtItsChangesAndEnd and broken == Set())
  run catchUpTest = scripted(42).expect(aCatchUpEndsWithOnePass and broken == Set())
  run clearedParentTest = scripted(43).expect(aClearedParentLeavesTheOldTree and broken == Set())
  run movedParentTest = scripted(44).expect(s.a.mAdoptable and s.a.mTree == "" and not(s.a.beneath) and broken == Set())
  run noOpTest = scripted(45).expect(aNoopFactRunsNoPass and broken == Set())
  run retireTest = scripted(46).expect(aRetireCommitsBeforeRelease and broken == Set())
  run pushesFirstRenumberedSettlementTest = scripted(47).expect(s.f.pr.generation == 5 and s.f.pr.runs.length() == 2 and broken == Set())
  run waitingPairsBoundTest = scripted(48).expect(s.f.pr.pushes.length() == 16 and s.f.pr.pushes[0].sha == "h2" and broken == Set())
  run copiesBoundTest = scripted(49).expect(s.f.pr.pushes.length() == 17 and broken == Set())
  run repeatsBoundTest = scripted(50).expect(repeatCount(s.f.pr) == 16 and broken == Set())
  run movesBoundTest = scripted(51).expect(s.f.pr.moves.length() == 32 and broken == Set())
  run settledHeadsBoundTest = scripted(52).expect(s.f.pr.settledHeads.length() == 16 and s.f.pr.settledHeads[0].head == "h2" and broken == Set())
  run namesBoundTest = scripted(53).expect(namesCount(s.f.pr) == 32 and broken == Set())
  run retireWithoutMemberTest = scripted(54).expect(s.a.retired and s.a.released and broken == Set())
  run nilAndEmptyRunsTest = scripted(55).expect(s.f.pr.runsSet and s.f.pr.runs == [] and s.f.pr.snapshot == "" and broken == Set())
  run mixedAttemptsTest = scripted(56).expect(s.f.pr.runs.foldl([], (ids, r) => ids.append(r.id)) == [2, 2] and s.f.pr.failing == [] and s.f.pr.generation == 1 and broken == Set())
  run cancellationTest = scripted(57).expect(s.f.pr.cancelled == ["B"] and s.f.pr.runs[1].conclusion == "cancelled" and broken == Set())
  run statusOnlyTest = scripted(58).expect(s.f.pr.generation == 2 and s.f.pr.snapshot == "cancel" and s.f.pr.cancelled == ["B"]
    and s.f.pr.statuses[0].state == "failure" and broken == Set())
  run equalSecondStatusTest = scripted(59).expect(s.f.pr.generation == 3 and s.f.pr.statuses[0].state == "success" and broken == Set())
  run skippedSynchronizeTest = scripted(60).expect(s.f.pr.head == "h3" and not(runOpen(s.f.pr)) and broken == Set())
  run ambiguousTiedSynchronizesTest = scripted(61).expect(s.f.pr.head == "h4" and runOpen(s.f.pr) and namesCount(s.f.pr) == 3 and broken == Set())
  run lateAndRepeatedSynchronizeTest = scripted(62).expect(s.f.pr.head == "h2" and not(runOpen(s.f.pr)) and broken == Set())
  run appSessionsShareLoginTest = scripted(63).expect(s.r.logins.length() == 1 and s.r.logins[0].author == "app" and broken == Set())
  run oldHeadReviewTest = scripted(64).expect(s.r.logins.length() == 1 and not(s.r.logins[0].atHead) and s.r.logins[0].commit == "h1" and broken == Set())
  run lingeringReadmitTest = scripted(65).expect(s.r.phase == "reviewing" and not(s.r.row.completed) and broken == Set())
  run completedEntryNoopTest = scripted(66).expect(s.r.row.completed and s.r.notices.length() == 1 and broken == Set())
  run changesWhileWorkingTest = scripted(67).expect(s.g.tasks.length() == 1 and s.g.tasks[0].version == 1 and broken == Set())
  run conflictPastReviewKeepsPhaseTest = scripted(68).expect(s.r.phase == "retro" and s.r.pr.mergeState == "behind" and broken == Set())
  run versionHandbackOnceTest = scripted(69).expect(aVersionHandbackTakesOneTurn and broken == Set())
  run unchangedCompletionReadNamesRefusalsTest = scripted(70).expect(
    s.r.row.completed and s.r.notices[s.r.notices.length() - 1].named == [3] and broken == Set())
  run lateWaitChangeTest = scripted(71).expect(s.a.passes == 10 and s.a.logs == 2 and broken == Set())
  run twoNonAppLoginsTest = reset(1, "review").then(take(ev("submit", 2))).then(take(ev("submit", 4))).then(take(ev("pass", 0)))
    .expect(s.r.logins.length() == 2 and not(theListKeepsTwoLogins) and broken == Set())
  // Refusals in NameMove: each call reaches the real decision with a different missing prerequisite.
  run nameMoveNoopsTest = reset(0, "fold").expect(namedMoveRefusals(s.f.pr))
  run redundantSettlementNoopTest = scripted(4).then(take(ev("settle", 0))).expect(
    s.f.pr.generation == 5 and s.f.pr.runs.length() == 2 and broken == Set())
  action replayInit(row: int): bool = reset(row, SCRIPTS[row]._1)
  action replayStep(row: int): bool = {
    val script = SCRIPTS[row]._2
    nondet event = Set(if (pc < script.length()) ev(script[pc]._1, script[pc]._2) else ev("idle", 0)).oneOf()
    take(event)
  }
}
