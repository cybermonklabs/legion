import Engine.FleetRuleControls

namespace Engine.V7.TimedFleet.ParentControls

open Engine.V6

private def parent : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def child : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def newParent : EscalationKey := ⟨2, 0⟩
private def duty : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0, 0⟩
private def newDuty : ParentDutyKey := { duty with parent := newParent, linkGeneration := 1 }
private def notice : ParentDuty := ⟨4, 8⟩
private def parents : List Admission.Reservation :=
  [⟨8, parentKey, parent.row.basis, .alreadyWorking⟩, ⟨9, newParent, parent.row.basis, .alreadyWorking⟩]

-- The common input contains two working parents and one eligible child.
-- No disposition or obligation is preloaded; both are exercised below.
private def fixture : State := {
  now := 4
  fleet := {
    occupied := parents
    eligibility := put (fun _ => none) 1 (some ⟨child.row.basis, true⟩)
    engine := {
      capacity := 3
      eligibleSince := put (fun _ => none) childKey (some 0)
      world := {
        dispatch := {
          issues := fun i => if i = 1 then some child else if i = 0 ∨ i = 2 then some parent else none
          parents := put (fun _ => none) 1 (some 0) }
        daemon := {
          slots := [0, 2]
          attempts := put (fun _ => none) 5 (some ⟨parentKey, .architect, .running⟩)
          architectAuthority := put (fun _ => none) parentKey (some 5) } } } } }

private abbrev Path (v : Audit.Variant) := Fleet.Path (Audit.MoveWith v)
private def withEngine (s : State) (engine : V7.State) : State := { s with fleet := { s.fleet with engine } }

private theorem engineStep {s : State} {engine : V7.State} {owner : Part} {action : V7.Action}
    (step : V7.Step s.fleet.engine owner action engine)
    (allowed : Fleet.allowCore action) (gate : s.fleet.engineGate action)
    (regular : regular (.engine action)) (guard : s.baseGuard (.engine action))
    (notReboot : action ≠ .engine .reboot := by intro h; cases h) :
    Step s owner (.base (.engine action)) (withEngine s engine) := by
  let next := (withEngine s engine).fleet
  have actual : Step s owner (.base (.engine action)) (s.afterBase (.engine action) next) :=
    .base s owner (.engine action) next (.engine _ _ _ _ step allowed gate) regular guard
  simpa only [afterBaseEngine _ _ _ notReboot, next, withEngine] using actual

private theorem current : duty.current fixture.fleet.engine.world :=
  ⟨rfl, parent, child, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by decide), rfl⟩
private def queued := withEngine fixture { fixture.fleet.engine with
  pending := put fixture.fleet.engine.pending duty (some notice) }
private def owing := withEngine queued { queued.fleet.engine with
  owed := put queued.fleet.engine.owed duty (some notice) }
private def author (d : ParentDecision) : ParentChoice := ⟨0, 5, 0, d⟩
private def authored (d : ParentDecision) := withEngine owing { owing.fleet.engine with
  parentChoices := put owing.fleet.engine.parentChoices duty (some (author d)) }

private theorem setup (v : Audit.Variant) (d : ParentDecision) : Path v fixture (authored d) := by
  have a : Step fixture .daemon (.base (.engine (.enqueue duty))) queued :=
    engineStep (.overdueChild _ duty 0 4 4 8 rfl current rfl (by decide) (by decide) (Or.inl rfl) rfl)
      trivial trivial trivial trivial
  have b : Step queued .dispatch (.base (.engine (.commit duty))) owing :=
    engineStep (.commitDuty _ duty notice rfl current rfl rfl) trivial trivial trivial trivial
  have c : Step owing .agent (.base (.engine (.decide duty))) (authored d) :=
    engineStep (.parentDecides _ duty notice parent (author d) rfl current rfl rfl rfl ⟨rfl, rfl⟩ rfl)
      trivial trivial trivial trivial
  exact .next (.next (.next .initial (.native a)) (.native b)) (.native c)

private def moved : State := withEngine (authored .replanChild) { (authored .replanChild).fleet.engine with
  world := { fixture.fleet.engine.world with
    dispatch := fixture.fleet.engine.world.dispatch.reparentIssue 1 2 child } }
private def cancelledOnMove := withEngine moved { moved.fleet.engine with
  cancelledChoices := put moved.fleet.engine.cancelledChoices duty (some .childMoved) }
private def newQueued := withEngine cancelledOnMove { cancelledOnMove.fleet.engine with
  pending := put cancelledOnMove.fleet.engine.pending newDuty (some notice) }
private def newOwing := withEngine newQueued { newQueued.fleet.engine with
  owed := put newQueued.fleet.engine.owed newDuty (some notice) }

private theorem movedPrefix (v : Audit.Variant) : Path v fixture moved := by
  have move : Step (authored .replanChild) .dispatch (.base (.engine (.engine (.reparented 1)))) moved :=
    engineStep (.engine _ _ _ _ (.reparent _ 1 2 child parent 0 rfl rfl (by decide) rfl) rfl)
      trivial trivial trivial trivial
  exact .next (setup v .replanChild) (.native move)

/-- A recorded choice from the old parent cannot commit after reparenting.
    The original cancels it and records the new parent's obligation. -/
theorem reparentedChildDispositionControl :
    Path .original fixture newOwing ∧
    newOwing.fleet.engine.cancelledChoices duty = some .childMoved ∧
    newOwing.fleet.engine.owed newDuty = some notice ∧
    ∃ stale, Path .staleParentChoice fixture stale ∧
      stale.fleet.engine.decisions duty = some .replanChild ∧ stale.fleet.engine.owed newDuty = none ∧
      ¬ ParentCommitCurrent moved.fleet.engine (.commitParentChoice duty) stale.fleet.engine := by
  have notParent : moved.fleet.engine.world.dispatch.parents 1 ≠ some 0 := by decide
  have stale : ¬ duty.current moved.fleet.engine.world := fun curr => notParent curr.1
  have nowCurrent : newDuty.current moved.fleet.engine.world :=
    ⟨rfl, parent, { child with row := child.row.edit .todo false }, rfl, rfl, rfl, rfl, Or.inl rfl,
      (fun _ => by decide), rfl⟩
  have cancel : Step moved .dispatch (.base (.engine (.cancelParentChoice duty))) cancelledOnMove :=
    engineStep (.cancelParentChoice _ duty .childMoved rfl stale (Or.inl notParent) rfl rfl) trivial trivial trivial trivial
  have queue : Step cancelledOnMove .daemon (.base (.engine (.enqueue newDuty))) newQueued :=
    engineStep (.overdueChild _ newDuty 0 4 4 8 rfl nowCurrent rfl (by decide) (by decide) (Or.inl rfl) rfl)
      trivial trivial trivial trivial
  have commit : Step newQueued .dispatch (.base (.engine (.commit newDuty))) newOwing :=
    engineStep (.commitDuty _ newDuty notice rfl nowCurrent rfl rfl) trivial trivial trivial trivial
  have bad := Audit.MoveWith.staleParentChoice moved duty (author .replanChild) parent rfl rfl rfl rfl rfl
    ⟨rfl, rfl⟩ rfl rfl (by decide)
  exact ⟨.next (.next (.next (movedPrefix _) (.native cancel)) (.native queue)) (.native commit),
    rfl, rfl, _, .next (movedPrefix _) bad, rfl, rfl, stale⟩

/-- Moving away and back keeps the old decision and cancellation, but gives
the still-due child a fresh obligation without resetting its waiting clock. -/
theorem returnedChildGetsFreshDuty :
    ∃ returned decided : State, ∃ fresh : ParentDutyKey,
      Path .original fixture returned ∧ Path .original returned decided ∧
      fresh = { duty with linkGeneration := 2 } ∧ fresh ≠ duty ∧
      returned.fleet.engine.eligibleSince childKey = some 0 ∧
      returned.fleet.engine.world.dispatch.parents 1 = some 0 ∧
      ¬ duty.current returned.fleet.engine.world ∧
      ParentCancellation.childMoved.matches duty returned.fleet.engine.world ∧
      fresh.current returned.fleet.engine.world ∧
      returned.fleet.engine.pending fresh = none ∧ returned.fleet.engine.decisions fresh = none ∧
      decided.fleet.engine.decisions duty = some .takeWork ∧
      decided.fleet.engine.cancelledChoices duty = some .childMoved ∧
      decided.fleet.engine.parentEffects duty = none ∧
      decided.fleet.engine.owed fresh = some notice ∧
      decided.fleet.engine.parentEffects fresh = some .takeWork := by
  let authoring := authored .takeWork
  let oldDecision := withEngine authoring { authoring.fleet.engine with
    decisions := put authoring.fleet.engine.decisions duty (some .takeWork) }
  let away := withEngine oldDecision { oldDecision.fleet.engine with
    world := { oldDecision.fleet.engine.world with
      dispatch := oldDecision.fleet.engine.world.dispatch.reparentIssue 1 2 child } }
  let cancelled := withEngine away { away.fleet.engine with
    cancelledChoices := put away.fleet.engine.cancelledChoices duty (some .childMoved) }
  let childAway : Issue := { child with row := child.row.edit .todo false }
  let childBack : Issue := { childAway with row := childAway.row.edit .todo false }
  let returned := withEngine cancelled { cancelled.fleet.engine with
    world := { cancelled.fleet.engine.world with
      dispatch := cancelled.fleet.engine.world.dispatch.reparentIssue 1 0 childAway } }
  let fresh : ParentDutyKey := { duty with linkGeneration := 2 }
  let queued := withEngine returned { returned.fleet.engine with
    pending := put returned.fleet.engine.pending fresh (some notice) }
  let owed := withEngine queued { queued.fleet.engine with
    owed := put queued.fleet.engine.owed fresh (some notice) }
  let choice := withEngine owed { owed.fleet.engine with
    parentChoices := put owed.fleet.engine.parentChoices fresh (some (author .takeWork)) }
  let committed := withEngine choice { choice.fleet.engine with
    decisions := put choice.fleet.engine.decisions fresh (some .takeWork) }
  let decided := withEngine committed { committed.fleet.engine with
    parentEffects := put committed.fleet.engine.parentEffects fresh (some .takeWork) }
  have before : Step authoring .dispatch (.base (.engine (.commitParentChoice duty))) oldDecision :=
    engineStep (.commitParentChoice authoring.fleet.engine duty (author .takeWork) parent rfl current rfl rfl rfl
      ⟨rfl, rfl⟩ rfl rfl (by decide))
      trivial trivial trivial trivial
  have detach : Step oldDecision .dispatch (.base (.engine (.engine (.reparented 1)))) away :=
    engineStep (.engine _ _ _ _ (.reparent _ 1 2 child parent 0 rfl rfl (by decide) rfl) rfl)
      trivial trivial trivial trivial
  have unlink : away.fleet.engine.world.dispatch.parents 1 ≠ some 0 := by intro same; cases same
  have cancel : Step away .dispatch (.base (.engine (.cancelParentChoice duty))) cancelled :=
    engineStep (.cancelParentChoice _ _ .childMoved rfl (fun h => unlink h.1) (Or.inl unlink) rfl rfl)
      trivial trivial trivial trivial
  have attach : Step cancelled .dispatch (.base (.engine (.engine (.reparented 1)))) returned :=
    engineStep (.engine _ _ _ _ (.reparent _ 1 0 childAway parent 0 rfl rfl (by decide) rfl) rfl)
      trivial trivial trivial trivial
  have nowCurrent : fresh.current returned.fleet.engine.world :=
    ⟨rfl, parent, childBack, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by decide), rfl⟩
  have enqueue : Step returned .daemon (.base (.engine (.enqueue fresh))) queued :=
    engineStep (.overdueChild _ _ 0 4 4 8 rfl nowCurrent rfl (by decide) (by decide) (Or.inl rfl) rfl)
      trivial trivial trivial trivial
  have grant : Step queued .dispatch (.base (.engine (.commit fresh))) owed :=
    engineStep (.commitDuty _ _ notice rfl nowCurrent rfl rfl) trivial trivial trivial trivial
  have decideFresh : Step owed .agent (.base (.engine (.decide fresh))) choice :=
    engineStep (.parentDecides _ _ notice parent _ rfl nowCurrent rfl rfl rfl ⟨rfl, rfl⟩ rfl)
      trivial trivial trivial trivial
  have commit : Step choice .dispatch (.base (.engine (.commitParentChoice fresh))) committed :=
    engineStep (.commitParentChoice choice.fleet.engine fresh (author .takeWork) parent rfl nowCurrent rfl rfl rfl
      ⟨rfl, rfl⟩ rfl rfl (by decide))
      trivial trivial trivial trivial
  have effect : Step committed .dispatch (.base (.engine (.commitParentEffect fresh))) decided :=
    engineStep (.commitParentEffect _ _ .takeWork rfl nowCurrent rfl rfl (by decide)) trivial trivial trivial trivial
  have historical : duty.linkGeneration ≠ returned.fleet.engine.world.dispatch.parentLinkGeneration 1 := by decide
  refine ⟨returned, decided, fresh, ?_, ?_, rfl, ?_, rfl, rfl, ?_, Or.inr historical, nowCurrent,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · exact .next (.next (.next (.next (setup .original .takeWork) (.native before)) (.native detach))
      (.native cancel)) (.native attach)
  · exact .next (.next (.next (.next (.next .initial (.native enqueue)) (.native grant)) (.native decideFresh))
      (.native commit)) (.native effect)
  · exact ParentDutyKey.differentLinkGeneration (by decide)
  · exact ParentDutyKey.notCurrentOfDifferentLinkGeneration historical

#print axioms returnedChildGetsFreshDuty

private def reservation : Admission.Reservation := ⟨3, childKey, child.row.basis, .needsGrant⟩
private def beforeReserve := authored .stopParent
private def childReserved : State := { beforeReserve with fleet := { beforeReserve.fleet with
  occupied := reservation :: parents
  grants := put beforeReserve.fleet.grants 3 (some reservation)
  engine := { beforeReserve.fleet.engine with world := { beforeReserve.fleet.engine.world with daemon := {
    beforeReserve.fleet.engine.world.daemon with slots := [1, 0, 2] } } } } }
private def childAdmitted : State := { childReserved with fleet := { childReserved.fleet with
  grantReplies := put childReserved.fleet.grantReplies 3 (some (childReserved.fleet.admission.answer reservation).1)
  engine := { childReserved.fleet.engine with world := (childReserved.fleet.admission.answer reservation).2 } } }
private def cancelledOnAdmission := withEngine childAdmitted { childAdmitted.fleet.engine with
  cancelledChoices := put childAdmitted.fleet.engine.cancelledChoices duty (some .childAdmitted) }

private theorem childFirst : ∀ i row route, beforeReserve.fleet.admission.candidate i row route →
    beforeReserve.fleet.admission.precedesOrTies 1 .needsGrant i route := by
  intro i row route found
  have verdict := found.1.2.2
  change (if i = 1 then _ else none) = some _ at verdict
  by_cases same : i = 1
  · subst i
    have rowEq : child = row := Option.some.inj found.1.1
    subst row
    cases route with
    | needsGrant => exact Admission.State.precedesSelf _ _ _
    | alreadyWorking => rcases found.2.1 with h | h | h | h <;> cases h
  · simp [same] at verdict

private theorem admittedPrefix (v : Audit.Variant) : Path v fixture childAdmitted := by
  have reserve : Step beforeReserve .daemon (.base (.admission (.reserve 3))) childReserved :=
    .base _ _ _ _ (.admission _ _ _ _ (.reserve _ 1 3 child .needsGrant
      ⟨⟨rfl, rfl, rfl⟩, rfl, by simp [parents, beforeReserve, authored, owing, queued,
          withEngine, fixture, Fleet.State.admission, parentKey, newParent]⟩
      (by decide) rfl childFirst) trivial ⟨0, rfl⟩) trivial trivial
  have grant : Step childReserved .dispatch (.base (.admission (.reply 3))) childAdmitted :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ 3 reservation rfl rfl rfl) trivial trivial) trivial trivial
  exact .next (.next (setup v .stopParent) (.native reserve)) (.native grant)

/-- Admission lands between the architect's choice and Dispatch handling it.
    The defective handler both stops the parent and writes the disposition. -/
theorem admittedChildStopControl :
    Path .original fixture cancelledOnAdmission ∧
    cancelledOnAdmission.fleet.engine.cancelledChoices duty = some .childAdmitted ∧
    cancelledOnAdmission.fleet.hasAdmittedSlot childKey ∧
    ∃ stopped, Path .staleParentStop fixture stopped ∧ stopped.fleet.engine.decisions duty = some .stopParent ∧
      (∃ row, stopped.fleet.engine.world.dispatch.issues 0 = some row ∧
        row.stopped = some ⟨parentKey, .architect 0, 1⟩) ∧
      ¬ ParentCommitCurrent childAdmitted.fleet.engine (.stopForChild duty) stopped.fleet.engine := by
  have held : 1 ∈ childAdmitted.fleet.engine.world.daemon.slots := List.mem_cons_self ..
  have stale : ¬ duty.current childAdmitted.fleet.engine.world := by
    rintro ⟨_, _, _, _, _, _, _, _, notHeld, _⟩
    exact notHeld rfl held
  have cancel : Step childAdmitted .dispatch (.base (.engine (.cancelParentChoice duty))) cancelledOnAdmission :=
    engineStep (.cancelParentChoice _ duty .childAdmitted rfl stale ⟨rfl, held⟩ rfl rfl) trivial trivial trivial trivial
  have bad := Audit.MoveWith.staleParentStop childAdmitted duty (author .stopParent) parent
    rfl rfl rfl rfl rfl rfl rfl ⟨rfl, rfl⟩ (Or.inl rfl) rfl rfl rfl
  exact ⟨.next (admittedPrefix _) (.native cancel), rfl,
    ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    _, .next (admittedPrefix _) bad, rfl, ⟨_, rfl, rfl⟩, fun commit => stale commit.1⟩

private def childRunning : Attempt := ⟨childKey, .architect, .running⟩
private def childLive := withEngine childAdmitted { childAdmitted.fleet.engine with
  world := { childAdmitted.fleet.engine.world with daemon := { childAdmitted.fleet.engine.world.daemon with
    attempts := put childAdmitted.fleet.engine.world.daemon.attempts 6 (some childRunning) } } }
private def stopRequest : TerminalRequest := .stop parentKey (.person 0) 0 0
private def stopSubmitted : State := { childLive with fleet := { childLive.fleet with
  finalRequests := put childLive.fleet.finalRequests 7 (some stopRequest) } }

/-- Both schedules accept the same stop. Only the original raises the child's
    epoch in that commit, after which the daemon can retire its old session. -/
theorem parentStopCascadesControl :
    ∃ stopped ended missed, Path .original childLive stopped ∧
      (stopped.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 ∧
      Step stopped .daemon (.base (.engine (.engine (.attemptEnded 6)))) ended ∧
      (ended.fleet.engine.world.daemon.attempts 6).map (·.phase) = some .ended ∧
      Path .stopsParentOnly childLive missed ∧ missed.fleet.finalReplies 7 = some .committed ∧
      (missed.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 0 ∧
      missed.fleet.engine.world.daemon.attempts 6 = some childRunning := by
  let world := stopSubmitted.fleet.engine.world
  let after := world.stopFamily parentKey parent (.person 0)
  let answer : TerminalState := { stopSubmitted.fleet.terminal with
    engine := { stopSubmitted.fleet.engine with world := after }
    replies := put stopSubmitted.fleet.finalReplies 7 (some .committed) }
  let stopped := stopSubmitted.afterBase (.terminal (.answer 7)) (stopSubmitted.fleet.applyTerminal answer)
  have submit : Step childLive .agent (.base (.terminal (.submit 7))) stopSubmitted :=
    .base _ _ _ _ (.terminal _ _ _ _
      (.submit _ 7 stopRequest rfl ⟨parent, rfl, rfl, rfl, rfl, by intro _ h; cases h⟩) trivial) trivial trivial
  have stop : TerminalCommit stopRequest world after :=
    .stop world parentKey (.person 0) 0 0 parent rfl rfl (Or.inl rfl) rfl rfl (by intro _ h; cases h)
  have commit : Step stopSubmitted .dispatch (.base (.terminal (.answer 7))) stopped :=
    .base stopSubmitted .dispatch (.terminal (.answer 7)) _ (.terminal _ _ _ answer
      (.accept _ 7 stopRequest after rfl rfl stop) trivial) trivial trivial
  have ended := @engineStep stopped _ .daemon (.engine (.attemptEnded 6))
    (.engine _ _ _ _ (.endAttempt _ 6 childRunning rfl (by decide)) rfl) trivial trivial trivial ⟨_, rfl, rfl⟩
  have missed := Audit.MoveWith.stopsParentOnly stopSubmitted stopped 7 parentKey (.person 0) 0 0
    rfl rfl rfl commit rfl
  exact ⟨stopped, _, _, .next (.next .initial (.native submit)) (.native commit), rfl, ended, rfl,
    .next (.next .initial (.native submit)) missed, rfl, rfl, rfl⟩

private def decided (d : ParentDecision) := withEngine (authored d) { (authored d).fleet.engine with
  decisions := put (authored d).fleet.engine.decisions duty (some d) }

private theorem commitChoice (d : ParentDecision) (notStop : d ≠ .stopParent) :
    Step (authored d) .dispatch (.base (.engine (.commitParentChoice duty))) (decided d) :=
  engineStep (.commitParentChoice _ duty (author d) parent rfl current rfl rfl rfl ⟨rfl, rfl⟩ rfl rfl notStop)
    trivial trivial trivial trivial

theorem parentDispositionsCreateEffects :
    (∀ d, d ≠ .stopParent → ∃ applied, Path .original fixture applied ∧
      applied.fleet.engine.decisions duty = some d ∧ applied.fleet.engine.parentEffects duty = some d) ∧
    (∃ stopped, Path .original fixture stopped ∧
      stopped.fleet.engine.decisions duty = some .stopParent ∧ stopped.fleet.engine.parentEffects duty = some .stopParent) := by
  constructor
  · intro d notStop
    have effect := @engineStep (decided d) _ .dispatch (.commitParentEffect duty)
      (.commitParentEffect _ duty d rfl current rfl rfl notStop) trivial trivial trivial trivial
    exact ⟨_, .next (.next (setup _ _) (.native (commitChoice d notStop))) (.native effect), rfl, rfl⟩
  · have stop := @engineStep (authored .stopParent) _ .dispatch (.stopForChild duty)
      (.stopForChild _ duty (author .stopParent) parent rfl rfl current rfl rfl rfl rfl ⟨rfl, rfl⟩
        (Or.inl rfl) rfl rfl rfl) trivial trivial trivial trivial
    exact ⟨_, .next (setup _ _) (.native stop), rfl, rfl⟩

private def rearmed : ParentDutyKey := { duty with episode := 1 }
private def dueAgain : State := { decided (.waitUntil 5) with now := 5 }
private def requeued := withEngine dueAgain { dueAgain.fleet.engine with
  pending := put dueAgain.fleet.engine.pending rearmed (some ⟨5, 9⟩) }
private def reOpened := withEngine requeued { requeued.fleet.engine with
  owed := put requeued.fleet.engine.owed rearmed (some ⟨5, 9⟩) }

theorem newParentDeadlineRearmsControl :
    Path .original fixture reOpened ∧ reOpened.fleet.engine.owed rearmed = some ⟨5, 9⟩ ∧
    Path .dropsParentRearm fixture dueAgain ∧
    Audit.MoveWith .dropsParentRearm dueAgain .daemon (.base (.engine (.enqueue rearmed))) dueAgain ∧
    dueAgain.fleet.engine.pending rearmed = none ∧ dueAgain.fleet.engine.owed rearmed = none := by
  have opened (v : Audit.Variant) : Path v fixture dueAgain :=
    .next (.next (setup _ _) (.native (commitChoice (.waitUntil 5) (by decide)))) (.native (.tick _))
  have queue : Step dueAgain .daemon (.base (.engine (.enqueue rearmed))) requeued :=
    engineStep (.overdueChild _ rearmed 0 5 4 9 rfl current rfl (by decide) (by decide)
      (Or.inr ⟨0, 5, rfl, rfl, Nat.le_refl _⟩) rfl) trivial trivial trivial trivial
  have commit : Step requeued .dispatch (.base (.engine (.commit rearmed))) reOpened :=
    engineStep (.commitDuty _ rearmed ⟨5, 9⟩ rfl current rfl rfl) trivial trivial trivial trivial
  exact ⟨.next (.next (opened _) (.native queue)) (.native commit), rfl, opened _,
    .dropsParentRearm _ _ rearmed rfl (by decide) queue, rfl, rfl⟩

theorem wrongIssueNoticeRecipientControl :
    Path .original fixture owing ∧ owing.fleet.engine.owed duty = some notice ∧
    owing.fleet.engine.world.daemon.exhausted = [] ∧
    ∃ lost, Path .sendsIssueNoticeToController fixture lost ∧
      lost.fleet.engine.world.daemon.exhausted = [childKey] ∧
      lost.fleet.engine.pending duty = none ∧ lost.fleet.engine.owed duty = none := by
  have enqueue : Step fixture .daemon (.base (.engine (.enqueue duty))) queued :=
    engineStep (.overdueChild _ duty 0 4 4 8 rfl current rfl (by decide) (by decide) (Or.inl rfl) rfl)
      trivial trivial trivial trivial
  have committed : Step queued .dispatch (.base (.engine (.commit duty))) owing :=
    engineStep (.commitDuty _ duty notice rfl current rfl rfl) trivial trivial trivial trivial
  exact ⟨.next (.next .initial (.native enqueue)) (.native committed), rfl, rfl, _,
    .next .initial (.sendsIssueNoticeToController _ _ duty rfl enqueue), rfl, rfl, rfl⟩

end Engine.V7.TimedFleet.ParentControls
