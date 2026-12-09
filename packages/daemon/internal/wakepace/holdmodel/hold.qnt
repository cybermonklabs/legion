module hold_model {
  const HORIZON: int
  import hold_protocol.* from "./protocol"
  import hold_scenarios.* from "./scenarios"

  // At least half the samples use every enabled event, not a scripted path.
  action init = {
    nondet pick = 0.to(2 * SCRIPTS.length() - 1).oneOf()
    nondet rate = Set(0, 1).oneOf()
    nondet burst = Set(-1, 0, 1, 2).oneOf()
    val row = if (pick < SCRIPTS.length()) pick else 0
    reset(row, if (row == 0) rate else rateAt(row), if (row == 0) burst else burstAt(row))
  }
  action step = {
    if (pc >= HORIZON) stop else {
      nondet e = (if (scenario == 0) EVENTS.filter(x => canTake(s, x))
        else if (pc < SCRIPTS.nth(scenario).length()) Set(SCRIPTS.nth(scenario).nth(pc))
        else Set("tick")).oneOf()
      nondet jitter = (if (scenario == 0) Set(0, 1) else Set(jitterAt(scenario, pc))).oneOf()
      nondet packet = (if (scenario == 0 and isReport(e))
        s.payloads.nth(idOf(e)).foldl(Set(defaultPacket(s, e)), (xs, p) => xs.union(Set(p)))
        else Set(defaultPacket(s, e))).oneOf()
      takePacket(e, jitter, packet)
    }
  }

  invariant allRules = broken == Set()
  invariant threeFromTwoStartsAHold = not(broken.contains("threeFromTwoStartsAHold"))
  invariant noPacedWakeInAHold = not(broken.contains("noPacedWakeInAHold"))
  invariant noAdmissionInAHold = not(broken.contains("noAdmissionInAHold"))
  invariant theHoldEndsTwoMinutesAfterItsLastTripMinute = not(broken.contains("theHoldEndsTwoMinutesAfterItsLastTripMinute"))
  invariant noBurstAtTheEnd = not(broken.contains("noBurstAtTheEnd"))
  invariant oneClaimStartsNoHold = not(broken.contains("oneClaimStartsNoHold"))
  invariant rateZeroStartsNoHold = not(broken.contains("rateZeroStartsNoHold"))
  invariant theControllerIsNotHeld = not(broken.contains("theControllerIsNotHeld"))
  invariant eachRefusalReachesTheHoldOnce = not(broken.contains("eachRefusalReachesTheHoldOnce"))
  invariant aReleasedPlaceKeepsItsLet = not(broken.contains("aReleasedPlaceKeepsItsLet"))
  invariant eachTurnTakesItsShare = not(broken.contains("eachTurnTakesItsShare"))
  invariant aWaitingPlaceHasNoToken = not(broken.contains("aWaitingPlaceHasNoToken"))
  invariant leaveGivesUpOnlyAWaitingPlace = not(broken.contains("leaveGivesUpOnlyAWaitingPlace"))
  invariant bindAndReleaseKeepTheirContract = not(broken.contains("bindAndReleaseKeepTheirContract"))
  invariant markMovesToTheBackAndKeepsItsWait = not(broken.contains("markMovesToTheBackAndKeepsItsWait"))
  invariant theLimiterChargesItsJitter = not(broken.contains("theLimiterChargesItsJitter"))
  invariant estimatesAndBeforeCountTheHold = not(broken.contains("estimatesAndBeforeCountTheHold"))
  invariant restartEndsTheInMemoryHold = not(broken.contains("restartEndsTheInMemoryHold"))
  invariant oneLineAtItsStartAndOneAtItsEnd = not(broken.contains("oneLineAtItsStartAndOneAtItsEnd"))
  invariant stateGivesTheHoldItsCauseAndCounts = not(broken.contains("stateGivesTheHoldItsCauseAndCounts"))
  invariant theEndRunsOneAdmissionPass = not(broken.contains("theEndRunsOneAdmissionPass"))
  invariant limiterKeepsItsBurstAndIdleRules = not(broken.contains("limiterKeepsItsBurstAndIdleRules"))
  invariant entryWorkDistinguishesCapacityFromPause = not(broken.contains("entryWorkDistinguishesCapacityFromPause"))
  invariant theReportListKeepsItsBoundAndNumbers = not(broken.contains("theReportListKeepsItsBoundAndNumbers"))

  observation aThirdReportFromASecondClaimTrips = last == "refuse1" and inHold(s) and s.cause.length() == 3
  observation aPendingTurnIsHeld = ghost.heldTurn and last == "tick" and inHold(s) and waiting(s) == 2 and not(s.held) and s.outs.length() == 0
  observation anIssueWaitsInTheHold = last == "pass" and inHold(s) and s.waiting == 1 and s.heldAdmissions == 1
  observation aLaterTripMovesTheEnd = inHold(s) and s.until > s.began + LEASE
  observation twoHeldWakesLeaveAtThePace = ghost.endAt > 0 and ghost.heldReleased >= 2 and s.outs.length() > 0
    and s.places.nth(s.outs.nth(0).id).heldForCapacity and s.outs.nth(0).at >= ghost.endAt + s.interval
  observation threeOfOneClaimDoNotTrip = last == "refuse0" and s.interval > 0 and s.plugins.nth(0).count == 3
    and s.plugins.nth(1).count == 0 and claimsOf(s.reports) == Set(0) and s.until == 0
  observation pacingOffLetsAWakeOut = last == "first" and s.interval == 0 and ghost.zeroReports > 0 and s.outs.length() == 1 and s.until == 0
  observation aControllerAndAPersonPassTheHold = last == "person" and inHold(s) and waiting(s) > 0
    and ghost.exemptRuns == Set("controller", "person") and s.runs == List("person") and s.allocated == 0
  observation aRepeatedCountAddsNothing = last == "report0" and s.seen.nth(0).count == 2 and s.delivered == List()
  observation aReleasedPlaceSurvivesTheTrip = inHold(s) and s.places.nth(0).state == "out" and s.places.nth(0).at == 1
  observation secondTakesTheFourthTurn = s.outs.length() == 1 and s.outs.nth(0).queue == 0 and s.places.nth(0).state == "wait" and s.places.nth(0).queue == 1
  observation aLeftTurnGoesToANewJoin = ghost.leftPending and last == "tick" and s.outs.length() == 1 and s.outs.nth(0).turns == 1 and s.places.nth(0).state == "out"
  observation aGonePlaceRefusesBind = last == "bind0" and s.places.nth(0).state == "gone" and not(s.queryLet)
  observation theReplacementCallbackRuns = s.called.length() == 1 and s.called.nth(0).bind == 2
  observation aMarkKeepsItsJoinedTurn = last == "mark1" and s.queryMark and s.queues.nth(1) == List(0, 1) and s.places.nth(1).joined == 0
  observation aJitteredReservationPushesTheNext = s.reservations.length() == 1 and s.reservations.nth(0).at == 6 and s.places.nth(0).at == 4
  observation aWaitingEstimateIncludesTheHold = inHold(s) and waiting(s) > 0 and estimate(s, order(s).nth(0)) == s.until
  observation reportsTripAgainAfterARestart = ghost.restartedHold and inHold(s) and last == "report1"
  observation theHoldLogsItsEndOnce = s.lines.length() == 1 and s.lines.nth(0).kind == "end"
  observation theHeldAdmissionCountIsBoundedByTheLine = inHold(s) and s.free == 2 and s.waiting == 1 and s.heldAdmissions == 1
  observation theEndAdmitsTheWaitingIssue = s.lines.select(l => l.kind == "end").length() == 1 and s.passes == 1 and s.promoted == 1
  observation aClampedBurstPacesTheSecondJoin = ghost.rawBurst < 1 and last == "second" and s.burst == 1 and s.held and waiting(s) == 1
  observation anExistingEntryContinuesDuringAHold = last == "converge-existing" and inHold(s) and s.entryContinues == 1 and not(s.continuationOwed)
  observation anOwedFirstEntryWaitsDuringAHold = last == "converge-new" and inHold(s) and s.entryOwed and s.entryStarts == 0
  observation anOverflowingHistoryKeepsEightRecentEntries = last == "report0" and s.plugins.nth(0).count == 9
    and snapshot(s, 0).entries.length() == 8 and s.delivered.length() == 8 and s.seen.nth(0).count == 9 and inHold(s)

  action row(which: int): bool = reset(0, rateAt(which), burstAt(which))
  action event(e: str): bool = take(e, 0)
  run tripTest = row(1).then(event("refuse0")).then(event("refuse0")).then(event("refuse1"))
    .expect(aThirdReportFromASecondClaimTrips and broken == Set())
  run singleClaimDoesNotTripTest = row(6).then(event("refuse0")).then(event("refuse0")).then(event("refuse0"))
    .expect(threeOfOneClaimDoNotTrip and broken == Set())
  run aSixtySecondOldRefusalCountsTest = row(20).then(event("refuse0")).then(event("refuse0"))
    .then(event("tick")).then(event("tick")).then(event("refuse1")).expect(inHold(s) and broken == Set())
  run anOlderRefusalDoesNotCountTest = row(21).then(event("refuse0")).then(event("refuse0"))
    .then(event("tick")).then(event("tick")).then(event("tick")).then(event("refuse1")).expect(s.until == 0 and broken == Set())
  run aStaleRepeatedReportDoesNotTripTest = row(29).then(event("refuse0")).then(event("tick")).then(event("tick"))
    .then(event("tick")).then(event("report0")).then(event("refuse1")).then(event("refuse1")).expect(s.until == 0 and broken == Set())
  run repeatedCountIsANoopTest = row(9).then(event("silent0")).then(event("silent0")).then(event("report0")).then(event("report0"))
    .expect(aRepeatedCountAddsNothing and broken == Set())
  run aLaunchResetsTheCountAndAnOldReportDoesNothingTest = row(9).then(event("refuse0")).then(event("launch0"))
    .then(event("refuse0")).then(takePacket("report0", 0, { generation: 1, count: 1, entries: List({ number: 1, ageMs: 0 }) }))
    .expect(s.seen.nth(0).generation == 2 and s.seen.nth(0).count == 1 and s.delivered == List() and broken == Set())
  run aGonePlaceRefusesEveryMutationTest = row(27).then(event("second")).then(event("second")).then(event("leave0"))
    .then(event("bind0")).then(event("mark0")).then(event("leave0")).expect(s.places.nth(0).state == "gone" and estimate(s, 0) == 0 and broken == Set())
  run aLetOutPlaceKeepsEveryQueryTest = row(28).then(event("second")).then(event("bind0")).then(event("mark0"))
    .then(event("leave0")).then(event("detach0")).expect(s.queryLet and s.queryAt == 1 and s.queryTurns == 0 and not(s.queryMark) and broken == Set())
  run aPendingEmptyTurnIsSpentTest = row(22).then(event("second")).then(event("second")).then(event("leave0"))
    .then(event("tick")).then(event("tick")).then(event("second")).expect(s.held and s.pending == 5 and s.turns == 1 and broken == Set())
  run rebindReplacesTheCallbackTest = row(13).then(event("second")).then(event("second")).then(event("bind0"))
    .then(event("rebind0")).then(event("tick")).then(event("tick")).then(event("leave0")).then(event("callback0"))
    .expect(theReplacementCallbackRuns and broken == Set())
  run detachThenBindAfterLetOutTest = row(23).then(event("second")).then(event("second")).then(event("bind0"))
    .then(event("detach0")).then(event("tick")).then(event("tick")).then(event("bind0"))
    .expect(s.queryLet and s.callbacks.length() == 0 and s.queryTurns == 1 and broken == Set())
  run markFirstAndMarkAgainDoNothingTest = row(14).then(event("second")).then(event("first")).then(event("second"))
    .then(event("mark0")).then(event("mark1")).then(event("mark1"))
    .expect(not(s.queryMark) and s.queues.nth(1) == List(0, 1) and broken == Set())
  run aCallbackCanReenterAndLeaveTest = row(24).then(event("second")).then(event("second")).then(event("bind0"))
    .then(event("tick")).then(event("tick")).then(event("leave0")).then(event("callback0"))
    .then(event("first")).then(event("leave0")).expect(s.held and s.places.nth(0).state == "gone" and broken == Set())
  run aZeroAndNegativeRateReserveNowTest = reset(0, 0, 1)
    .expect(reserve(s, 0)._2 == s.now and fresh(-1, 1).interval == 0)
  run aBadJitterNeverReservesInThePastTest = reset(0, 1, 1)
    .expect(reserve(reserve(s, 0)._1, -10)._2 == s.now)
  run negativeAndZeroBurstAreOneTest = reset(0, 1, 0)
    .expect(s.burst == 1 and fresh(1, -1).burst == 1 and reserve(reserve(s, 0)._1, 0)._2 == s.now + 2)
  run beforeRequiresTwoWaitingPlacesInTheSamePacerTest = reset(0, 1, 1)
    .then(event("second")).then(event("first")).then(event("second"))
    .expect(before(s, 0, 1, true) and not(before(s, 0, 1, false)) and not(before(s, 0, 0, true)) and broken == Set())
  run anEmptyTurnHasNoHeadTest = reset(0, 1, 1).then(event("second")).then(event("second"))
    .then(event("leave0")).then(event("tick")).then(event("tick"))
    .expect(s.outs.length() == 0 and not(s.held) and share(0, 0, 3) == -1 and broken == Set())
  run noReportsKeepsTheIdleBurstTest = reset(0, 1, 2).then(event("second")).then(event("second"))
    .expect(s.outs.length() == 1 and s.outs.nth(0).turns == 0 and s.until == 0 and broken == Set())
  run nonqualifyingReportDoesNotExtendTheHoldTest = row(1).then(event("refuse0")).then(event("refuse0")).then(event("refuse1"))
    .then(event("tick")).then(event("tick")).then(event("tick")).then(event("refuse1"))
    .expect(s.until == 5 and broken == Set())
  run pacingOffDoesNotHoldTest = row(7).then(event("refuse0")).then(event("refuse0")).then(event("refuse1"))
    .then(event("first")).expect(pacingOffLetsAWakeOut and broken == Set())
  run anEndedHoldAndAnEmptyPassAreNoopsTest = row(1).then(event("refuse0")).then(event("refuse0")).then(event("refuse1"))
    .then(event("late")).then(event("pass")).then(event("late")).expect(s.passes == 0 and s.lines == List() and s.ended and broken == Set())
  run aCountJumpLogsOnlyItsFirstTripTest = row(9).then(event("refuse1"))
    .then(event("silent0")).then(event("silent0")).then(event("silent0")).then(event("report0"))
    .expect(s.lines.length() == 1 and s.lines.nth(0).cause.length() == 3 and s.cause.length() == 4 and broken == Set())
  run secondHasNoAccumulatedCreditTest = reset(0, 1, 1)
    .expect(share(1, 2, 6) == 0 and share(1, 1, 0) == 1)
  run aPendingTurnComesInsideAHoldTest = reset(0, 1, 1)
    .then(event("second")).then(event("second")).then(event("second"))
    .then(event("refuse0")).then(event("refuse0")).then(event("refuse1"))
    .then(event("tick")).then(event("tick")).expect(aPendingTurnIsHeld and broken == Set())
  run noBurstAfterAnIdleHoldTest = reset(0, 1, 2)
    .then(event("refuse0")).then(event("refuse0")).then(event("refuse1"))
    .then(event("second")).then(event("second")).then(event("late"))
    .then(event("tick")).then(event("tick")).expect(twoHeldWakesLeaveAtThePace and broken == Set())
  run secondTakesOneTurnAfterABurstOfFirstTest = reset(0, 1, 2)
    .then(event("first")).then(event("first")).then(event("first")).then(event("second"))
    .then(event("tick")).then(event("tick")).then(event("first"))
    .then(event("tick")).then(event("tick")).expect(secondTakesTheFourthTurn and broken == Set())
}
