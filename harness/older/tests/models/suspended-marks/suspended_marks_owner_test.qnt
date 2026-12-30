// -*- mode: Bluespec; -*-
/// Scripted orders of events of the owner and of a soft claim. Each run is the order that one planted fault needs: the
/// rule refuses it here, and the patch in faults/ that manifest.json names with the run lets it
/// through and breaks the property that the run ends on.
module suspended_marks_owner_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"

  // "Nothing waits" for the first mark still lies there when the second mark is set.
  run answerWithoutTheIdTest = from(ready).then(marks("P")).then(answers("F"))
    .then(gives("P")).then(asks("P", "mark")).then(mails).then(marks("P")).then(hearsBoth("P"))
    .expect(frozenMissedNothing)

  // P is about to end the first mark. Its successor Q has ended it, set a second one and frozen the agent.
  run endWithoutItsConditionTest = from(late).then(steps("P", 1)).then(asks("Q", "mark"))
    .then(freezes("Q")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)
  run endJudgedBeforeTheKeyTest = from(late).then(asks("Q", "mark"))
    .then(freezes("Q")).then(steps("P", 2)).then(claims)
    .expect(markedKeepsRole)

  // The servers lose the first mark without a word, and Q's new mark gets its number. So P's end takes Q's
  // mark away, which the design accepts until Q's next pass. The new mark itself counts as any other.
  run endAfterAQuietLossTest = from(late).then(steps("P", 1)).then(do(loseQuietly(w, "a"))).then(asks("Q", "mark")).then(freezes("Q"))
    .expect(w.quiet == Set() and kept(w, "a"))
    .then(steps("P", 1))
    .expect(not(kept(w, "a")))
    .then(claims)
    .expect(markedKeepsRole)
    .then(asks("Q", "mark"))
    .expect(w.quiet == Set() and kept(w, "a"))

  // Q finds nothing at a server that is behind, and writes over the first mark. The servers lose Q's mark without a
  // word, and the first one stands again until P ends it.
  run endOfAnOlderMarkAfterAQuietLossTest = from(late).then(steps("P", 1)).then(whole(lookAtMark(w, "Q", NO_MARK), "Q")).then(freezes("Q")).then(do(loseQuietly(w, "a")))
    .expect(w.marks.get("a").id == 1 and kept(w, "a"))
    .then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole and not(w.lease.get("a").held))
    .then(asks("Q", "mark"))
    .expect(w.quiet == Set() and kept(w, "a"))

  // P has heard "nothing waits" from both. Before it freezes the agent, Q gives the suspend up and ends the mark.
  run freezeByAnOldProcessTest = from(marked).then(answers("F")).then(asks("P", "mail")).then(do(ownerLook(w, "P", "roles")))
    .then(gives("Q")).then(asks("Q", "mark")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)

  // Between the claim's two reads the owner puts its mark and `complete` into the new store.
  run markReadBeforeCompleteTest = from(asleep).then(loses("marks")).then(do(claim(w, "a")))
    .then(steps("claim", 1)).then(recovers("P")).then(steps("claim", 3))
    .expect(markedKeepsRole)

  // The claim begins while the agent sleeps. The agent wakes and works again before the claim goes on.
  run silenceReadBeforeTheMarkTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(claim(w, "a"))).then(steps("claim", 1))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P"))).then(asks("P", "mark"))
    .then(steps("claim", 3))
    .expect(workingKeepsRole)

  // A process comes to `complete` before the mark of its agent is written again, as after a look that nobody answered.
  run completeBeforeTheMarksTest = from(asleep).then(loses("marks")).then(learns("P")).then(closes("P")).then(claims)
    .expect(markedKeepsRole)

  // P has found that its agent works, and pauses. Q suspends the agent, and then the store of marks is lost.
  run recordReadBeforeTheStoreTest = from(ready).then(loses("marks")).then(learns("P")).then(do(completes(w, "P"))).then(steps("P", 1))
    .then(learns("Q")).then(freezes("Q")).then(loses("marks")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)

  // P read the store's identity before the loss, and the key after it. Q has put everything right and has suspended the
  // agent again.
  run storeIsNotAskedAgainTest = from(ready).then(loses("marks")).then(learns("Q")).then(closes("Q")).then(freezes("Q"))
    .expect(w.knows.get("P") != w.ids.get("marks"))
    .then(asks("P", "mark"))
    .expect(startsForCause)

  // The servers lose the mark without a word. Under it lies nothing, or the end of an earlier mark.
  run ownerOnlyHearsItsReaderTest = from(ready).then(freezes("P")).then(do(loseQuietly(w, "a"))).then(rests)
    .expect(markedKeepsRole)
  run olderEndIsLeftTest = from(ready).then(marks("P")).then(gives("P")).then(asks("P", "mark")).then(freezes("P"))
    .then(do(loseQuietly(w, "a")))
    .expect(w.marks.get("a").st == "ended" and w.records.get("a").st == "suspended")
    .then(rests)
    .expect(markedKeepsRole)

  // The operator ends the mark. Its owner sees that and starts the agent, and the end expires before the agent runs.
  run endIsNotNotedTest = from(asleep).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .then(do(expireEnd(w, "a"))).then(asks("P", "mark"))
    .expect(endHolds)

  // Mail woke the owner, and the agent that it started has not signed in yet.
  run endBeforeTheAgentHasSignedInTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(asks("P", "mark")).then(claims)
    .expect(markedKeepsRole)

  // P pauses before its write. Q writes the mark, the operator ends it, and the end expires.
  run markWrittenAgainUnderItsIdTest = from(ready).then(do(ownerLook(suspend(w, "P"), "P", "mark"))).then(steps("P", 1))
    .then(asks("Q", "mark")).then(whole(operatorEnds(w, "a"), "O")).then(do(expireEnd(w, "a"))).then(steps("P", 1))
    .expect(endHolds)

  // The servers lose the mark while its agent starts, and no machine lets the agent sign in.
  run startingAgentIsNotMarkedAgainTest = from(alone).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(do(loseQuietly(w, "a"))).then(rests)
    .expect(markedKeepsRole)

  // No server can read a value in front of the mark, so the owner's reader does not bring it. The agent has
  // reported back.
  run owedEndIsDroppedTest = from({ ...asleep, isDeaf: true }).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P")))
    .expect(isOwed(w.records.get("a")) and kept(w, "a"))
    .then(rests)
    .expect(endNotRefusedForGood)

  // The owner gives a suspend up and asks for the next one before it has ended the mark of the first, then gives that
  // one up too.
  run suspendForgetsAnOwedEndTest = from({ ...ready, isDeaf: true }).then(marks("P")).then(gives("P"))
    .then(do(suspend(w, "P"))).then(gives("P"))
    .expect(kept(w, "a"))
    .then(rests)
    .expect(endNotRefusedForGood)
}
