import Engine.FleetRuleControls

namespace Engine.V7.TimedFleet.ParentControls

open Engine.V6

private def parent : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def child : Issue := { row := ⟨.in_progress, true, ⟨1, 0⟩⟩ }
private def parentKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def newParent : EscalationKey := ⟨2, 0⟩
private def duty : ParentDutyKey := ⟨parentKey, childKey, .childArchitectFailed, 0⟩
private def newDuty : ParentDutyKey := { duty with parent := newParent, linkGeneration := 1 }
private def notice : ParentDuty := ⟨4⟩
private def reservations : List Admission.Reservation :=
  [⟨8, parentKey, parent.row.basis, .alreadyWorking⟩, ⟨9, newParent, parent.row.basis, .alreadyWorking⟩,
    ⟨7, childKey, child.row.basis, .alreadyWorking⟩]

-- The common input contains two working parents and one working child whose
-- architect has failed once. No disposition or obligation is preloaded.
private def fixture : State := {
  now := 4
  fleet := {
    occupied := reservations
    engine := {
      capacity := 3
      retries := put (fun _ => none) childKey (some ⟨1, 1⟩)
      world := {
        dispatch := {
          issues := fun i => if i = 1 then some child else if i = 0 ∨ i = 2 then some parent else none
          parents := put (fun _ => none) 1 (some 0) }
        daemon := {
          slots := [0, 1, 2]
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
  ⟨rfl, parent, child, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩
private def queued := withEngine fixture { fixture.fleet.engine with
  pending := put fixture.fleet.engine.pending duty (some notice) }
private def owing := withEngine queued { queued.fleet.engine with
  owed := put queued.fleet.engine.owed duty (some notice) }
private def author (d : ParentDecision) : ParentChoice := ⟨0, 5, 0, d⟩
private def authored (d : ParentDecision) := withEngine owing { owing.fleet.engine with
  parentChoices := put owing.fleet.engine.parentChoices duty (some (author d)) }

private theorem enqueueDuty : Step fixture .daemon (.base (.engine (.enqueue duty))) queued :=
  engineStep (.reportRepeatedFailure _ duty 4 1 ⟨1, 1⟩ rfl current rfl (by decide) rfl)
    trivial trivial trivial trivial

private theorem setup (v : Audit.Variant) (d : ParentDecision) : Path v fixture (authored d) := by
  have b : Step queued .dispatch (.base (.engine (.commit duty))) owing :=
    engineStep (.commitDuty _ duty notice rfl current rfl rfl) trivial trivial trivial trivial
  have c : Step owing .agent (.base (.engine (.decide duty))) (authored d) :=
    engineStep (.parentDecides _ duty notice parent (author d) rfl current rfl rfl rfl ⟨rfl, rfl⟩ (Or.inl rfl))
      trivial trivial trivial trivial
  exact .next (.next (.next .initial (.native enqueueDuty)) (.native b)) (.native c)

private def moved : State := withEngine (authored .stopChild) { (authored .stopChild).fleet.engine with
  world := { fixture.fleet.engine.world with
    dispatch := fixture.fleet.engine.world.dispatch.reparentIssue 1 2 child } }
private def cancelledOnMove := withEngine moved { moved.fleet.engine with
  cancelledChoices := put moved.fleet.engine.cancelledChoices duty (some .childMoved) }
private def newQueued := withEngine cancelledOnMove { cancelledOnMove.fleet.engine with
  pending := put cancelledOnMove.fleet.engine.pending newDuty (some notice) }
private def newOwing := withEngine newQueued { newQueued.fleet.engine with
  owed := put newQueued.fleet.engine.owed newDuty (some notice) }

private theorem movedPrefix (v : Audit.Variant) : Path v fixture moved := by
  have move : Step (authored .stopChild) .dispatch (.base (.engine (.engine (.reparented 1)))) moved :=
    engineStep (.engine _ _ _ _ (.reparent _ 1 2 child parent 0 rfl rfl (by decide) rfl) rfl)
      trivial trivial trivial trivial
  exact .next (setup v .stopChild) (.native move)

/-- A recorded choice from the old parent cannot commit after reparenting.
    The original cancels it and records the new parent's obligation (R62). -/
theorem reparentedChildDispositionControl :
    Path .original fixture newOwing ∧
    newOwing.fleet.engine.cancelledChoices duty = some .childMoved ∧
    newOwing.fleet.engine.owed newDuty = some notice ∧
    ∃ stale, Path .staleParentChoice fixture stale ∧
      stale.fleet.engine.decisions duty = some .stopChild ∧ stale.fleet.engine.owed newDuty = none ∧
      ¬ ParentCommitCurrent moved.fleet.engine (.commitParentChoice duty) stale.fleet.engine := by
  have notParent : moved.fleet.engine.world.dispatch.parents 1 ≠ some 0 := by decide
  have stale : ¬ duty.current moved.fleet.engine.world := fun curr => notParent curr.1
  have nowCurrent : newDuty.current moved.fleet.engine.world :=
    ⟨rfl, parent, { child with row := child.row.edit .in_progress false }, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩
  have cancel : Step moved .dispatch (.base (.engine (.cancelParentChoice duty))) cancelledOnMove :=
    engineStep (.cancelParentChoice _ duty .childMoved rfl stale (Or.inl notParent) rfl rfl) trivial trivial trivial trivial
  have queue : Step cancelledOnMove .daemon (.base (.engine (.enqueue newDuty))) newQueued :=
    engineStep (.reportRepeatedFailure _ newDuty 4 1 ⟨1, 1⟩ rfl nowCurrent rfl (by decide) rfl)
      trivial trivial trivial trivial
  have commit : Step newQueued .dispatch (.base (.engine (.commit newDuty))) newOwing :=
    engineStep (.commitDuty _ newDuty notice rfl nowCurrent rfl rfl) trivial trivial trivial trivial
  have bad := Audit.MoveWith.staleParentChoice moved duty (author .stopChild) parent rfl rfl rfl rfl rfl
    ⟨rfl, rfl⟩ rfl rfl
  exact ⟨.next (.next (.next (movedPrefix _) (.native cancel)) (.native queue)) (.native commit),
    rfl, rfl, _, .next (movedPrefix _) bad, rfl, rfl, stale⟩

private def childRunning : Attempt := ⟨childKey, .architect, .running⟩
private def childLive := withEngine fixture { fixture.fleet.engine with
  world := { fixture.fleet.engine.world with daemon := { fixture.fleet.engine.world.daemon with
    attempts := put fixture.fleet.engine.world.daemon.attempts 6 (some childRunning) } } }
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
  -- The stop raised the child's epoch, so its old architect is not the
  -- current run's and its end records no failure (R50).
  have notCurrent : ¬ stopped.current childKey := by
    rintro ⟨x, found, same, -⟩
    have epoch : (stopped.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 := rfl
    change stopped.fleet.engine.world.dispatch.issues 1 = some x at found
    rw [found] at epoch
    have zero := congrArg EscalationKey.epoch same
    simp [Issue.key, childKey] at zero epoch
    omega
  have ended := @engineStep stopped _ .daemon (.engine (.attemptEnded 6))
    (.engine _ _ _ _ (.endAttempt _ 6 childRunning rfl (by decide)) rfl) trivial trivial trivial
    ⟨_, rfl, rfl, fun _ live => (notCurrent live).elim, fun live => (notCurrent live).elim⟩
  have missed := Audit.MoveWith.stopsParentOnly stopSubmitted stopped 7 parentKey (.person 0) 0 0
    rfl rfl rfl commit rfl
  exact ⟨stopped, _, _, .next (.next .initial (.native submit)) (.native commit), rfl, ended, rfl,
    .next (.next .initial (.native submit)) missed, rfl, rfl, rfl⟩

/-- The repeated-failure notice reaches the parent's architect; the faulty
    route sends the issue fact to the controller and records no obligation. -/
theorem wrongIssueNoticeRecipientControl :
    Path .original fixture owing ∧ owing.fleet.engine.owed duty = some notice ∧
    owing.fleet.engine.world.daemon.exhausted = [] ∧
    ∃ lost, Path .sendsIssueNoticeToController fixture lost ∧
      lost.fleet.engine.world.daemon.exhausted = [childKey] ∧
      lost.fleet.engine.pending duty = none ∧ lost.fleet.engine.owed duty = none := by
  have committed : Step queued .dispatch (.base (.engine (.commit duty))) owing :=
    engineStep (.commitDuty _ duty notice rfl current rfl rfl) trivial trivial trivial trivial
  exact ⟨.next (.next .initial (.native enqueueDuty)) (.native committed), rfl, rfl, _,
    .next .initial (.sendsIssueNoticeToController _ _ duty rfl enqueueDuty), rfl, rfl, rfl⟩

private def childStopRequest : TerminalRequest := .stop childKey (.person 0) 0 0
private def childStopSubmitted : State := { authored .letRetry with fleet := { (authored .letRetry).fleet with
  finalRequests := put (authored .letRetry).fleet.finalRequests 7 (some childStopRequest) } }

/-- R62: "It checks that the child still belongs to that parent and is not
    stopped." The child's stop raises its run epoch, so the parent's recorded
    choice is no longer current: the original can only cancel it as stale,
    and the mutant commits it. -/
theorem stoppedChildDispositionControl :
    ∃ stopped cancelled bad, Path .original fixture stopped ∧ ¬ duty.current stopped.fleet.engine.world ∧
      stopped.fleet.engine.parentChoices duty = some (author .letRetry) ∧
      Step stopped .dispatch (.base (.engine (.cancelParentChoice duty))) cancelled ∧
      cancelled.fleet.engine.cancelledChoices duty = some .staleRun ∧
      Audit.MoveWith .staleParentChoice stopped .dispatch (.base (.engine (.commitParentChoice duty))) bad ∧
      bad.fleet.engine.decisions duty = some .letRetry := by
  let source := childStopSubmitted
  let world := source.fleet.engine.world
  let after := world.stopFamily childKey child (.person 0)
  let answer : TerminalState := { source.fleet.terminal with
    engine := { source.fleet.engine with world := after }
    replies := put source.fleet.finalReplies 7 (some .committed) }
  let stopped := source.afterBase (.terminal (.answer 7)) (source.fleet.applyTerminal answer)
  have submit : Step (authored .letRetry) .agent (.base (.terminal (.submit 7))) source :=
    .base _ _ _ _ (.terminal _ _ _ _
      (.submit _ 7 childStopRequest rfl ⟨child, rfl, rfl, rfl, rfl, by intro _ h; cases h⟩) trivial) trivial trivial
  have stop : TerminalCommit childStopRequest world after :=
    .stop world childKey (.person 0) 0 0 child rfl rfl (Or.inl rfl) rfl rfl (by intro _ h; cases h)
  have commit : Step source .dispatch (.base (.terminal (.answer 7))) stopped :=
    .base source .dispatch (.terminal (.answer 7)) _ (.terminal _ _ _ answer
      (.accept _ 7 childStopRequest after rfl rfl stop) trivial) trivial trivial
  have stale : ¬ duty.current stopped.fleet.engine.world := by
    rintro ⟨_, _, x, _, found, _, same, _, _⟩
    have epoch : (stopped.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 := rfl
    change stopped.fleet.engine.world.dispatch.issues 1 = some x at found
    rw [found] at epoch
    have zero := congrArg EscalationKey.epoch same
    simp [Issue.key, duty, childKey] at zero epoch
    omega
  have cancel : Step stopped .dispatch (.base (.engine (.cancelParentChoice duty)))
      (withEngine stopped { stopped.fleet.engine with
        cancelledChoices := put stopped.fleet.engine.cancelledChoices duty (some .staleRun) }) :=
    engineStep (.cancelParentChoice _ duty .staleRun rfl stale stale rfl rfl) trivial trivial trivial trivial
  have bad := Audit.MoveWith.staleParentChoice stopped duty (author .letRetry) parent rfl rfl rfl rfl rfl
    ⟨rfl, rfl⟩ rfl rfl
  exact ⟨stopped, _, _, .next (.next (setup _ .letRetry) (.native submit)) (.native commit), stale, rfl,
    cancel, rfl, bad, rfl⟩

#print axioms stoppedChildDispositionControl

private def decided (d : ParentDecision) := withEngine (authored d) { (authored d).fleet.engine with
  decisions := put (authored d).fleet.engine.decisions duty (some d) }

private theorem commitDecision (d : ParentDecision) :
    Step (authored d) .dispatch (.base (.engine (.commitParentChoice duty))) (decided d) :=
  engineStep (.commitParentChoice _ duty (author d) parent rfl current rfl rfl rfl ⟨rfl, rfl⟩ rfl rfl)
    trivial trivial trivial trivial

private noncomputable def stoppedByParent := withEngine (decided .stopChild) { (decided .stopChild).fleet.engine with
  world := fixture.fleet.engine.world.stopFamily childKey child (.managingArchitect 0)
  parentEffects := put (decided .stopChild).fleet.engine.parentEffects duty (some .stopChild) }

/-- R62: the parent's architect stops the child. Its disposition commits
while the premise holds, and the effect stops the child's run as the
managing parent architect: the run epoch rises, so the obligation's premise
is no longer current. -/
theorem parentStopsChildWitness :
    Path .original fixture stoppedByParent ∧
      stoppedByParent.fleet.engine.parentEffects duty = some .stopChild ∧
      stoppedByParent.fleet.engine.world.dispatch.issues 1 =
        some (child.withStop childKey (.managingArchitect 0)) ∧
      (stoppedByParent.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 ∧
      ¬ duty.current stoppedByParent.fleet.engine.world := by
  have effect : Step (decided .stopChild) .dispatch (.base (.engine (.commitParentEffect duty .stopChild)))
      stoppedByParent :=
    engineStep (.commitParentStop _ duty (author .stopChild) parent child rfl rfl rfl
      current rfl rfl rfl rfl (Or.inl rfl) rfl rfl) trivial trivial trivial trivial
  have row : stoppedByParent.fleet.engine.world.dispatch.issues 1 =
      some (child.withStop childKey (.managingArchitect 0)) := by
    simp [stoppedByParent, withEngine, World.stopFamily, put, childKey]
  have epoch : (stoppedByParent.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 := by
    rw [row]
    rfl
  refine ⟨.next (.next (setup _ .stopChild) (.native (commitDecision _))) (.native effect),
    by simp [stoppedByParent, withEngine, put], row, epoch, ?_⟩
  rintro ⟨_, _, x, _, found, _, same, _, _⟩
  change stoppedByParent.fleet.engine.world.dispatch.issues 1 = some x at found
  rw [found] at epoch
  have zero := congrArg EscalationKey.epoch same
  simp [Issue.key, duty, childKey] at zero epoch
  omega

private def retried := withEngine (decided .letRetry) { (decided .letRetry).fleet.engine with
  parentEffects := put (decided .letRetry).fleet.engine.parentEffects duty (some .letRetry) }

/-- R62: the parent's architect lets the retries continue. The effect leaves
the child's run current, and the child's architect then gets a fresh attempt
under R49's capped backoff. After the effect the decision and the current
relationship stay as they were, and the effect is recorded, so the
disposition is resolved: `ParentReconcile` asks nothing more of it. -/
theorem parentLetsRetryWitness :
    ∃ restarted, Path .original fixture retried ∧
      retried.fleet.engine.parentEffects duty = some .letRetry ∧
      retried.fleet.engine.decisions duty = some .letRetry ∧
      retried.fleet.engine.world.dispatch.issues 1 = some child ∧ duty.current retried.fleet.engine.world ∧
      Step retried .daemon (.start childKey 6) restarted ∧
      restarted.fleet.engine.world.daemon.attempts 6 = some ⟨childKey, .architect, .pending⟩ := by
  have effect : Step (decided .letRetry) .dispatch (.base (.engine (.commitParentEffect duty .letRetry)))
      retried :=
    engineStep (.commitParentRetry _ duty (author .letRetry) parent rfl rfl rfl current rfl rfl rfl rfl rfl)
      trivial trivial trivial trivial
  have noWait : ¬ retried.fleet.engine.world.openPersonWait childKey := by
    rintro ⟨_, _, h, _⟩
    cases h
  have noLive : ¬ LiveOrReplacing retried.fleet.engine.world childKey := by
    rintro ⟨id, a, h, same, _, _⟩
    change put (fun _ => none) 5 (some ⟨parentKey, .architect, .running⟩) id = some a at h
    by_cases at5 : id = 5
    · subst at5
      simp [put] at h
      subst h
      simp [parentKey, childKey] at same
    · simp [put, at5] at h
  have slot : retried.fleet.hasAdmittedSlot childKey :=
    ⟨⟨7, childKey, child.row.basis, .alreadyWorking⟩, List.Mem.tail _ (List.Mem.tail _ (List.Mem.head _)),
      rfl, Or.inl rfl⟩
  have start : Step retried .daemon (.start childKey 6) _ :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ childKey 6 child 1 rfl rfl (Or.inl rfl)
      (by decide) rfl noWait (Nat.le_refl 1)) trivial ⟨⟨0, rfl⟩, slot⟩) (by decide) noLive rfl rfl
  exact ⟨_, .next (.next (setup _ .letRetry) (.native (commitDecision _))) (.native effect),
    by simp [retried, withEngine, put], rfl, rfl, current, start, by simp [put]⟩

private def switchedParent : Issue := { parent with modeEpoch := parent.modeEpoch + 1, stepless := true }
private def modeSwitched := withEngine (decided .stopChild) { (decided .stopChild).fleet.engine with
  world := { fixture.fleet.engine.world with dispatch := { fixture.fleet.engine.world.dispatch with
    issues := put fixture.fleet.engine.world.dispatch.issues 0 (some switchedParent) } } }
private def fencedOver := withEngine modeSwitched { modeSwitched.fleet.engine with
  decisions := put modeSwitched.fleet.engine.decisions duty none
  fencedChoices := put modeSwitched.fleet.engine.fencedChoices duty (some (author .stopChild)) }

/-- R69, R70: the parent's mode switches after its `stopChild` disposition
committed and before the effect. Same child, same run, same repeated
failure; only the parent's mode epoch moved. The old disposition can no
longer stop the child. Dispatch records it as fenced, and the obligation
stays owed and current for the current decider, which can author a new
disposition. From the same state without the switch the effect commits
(`parentStopsChildWitness`). -/
theorem parentModeFenceControl :
    Path .original fixture modeSwitched ∧ duty.current modeSwitched.fleet.engine.world ∧
      modeSwitched.fleet.engine.decisions duty = some .stopChild ∧
      modeSwitched.fleet.engine.retries childKey = some ⟨1, 1⟩ ∧
      (∀ t, ¬ Step modeSwitched .dispatch (.base (.engine (.commitParentEffect duty .stopChild))) t) ∧
      Step modeSwitched .dispatch (.base (.engine (.fenceParentChoice duty))) fencedOver ∧
      fencedOver.fleet.engine.decisions duty = none ∧
      fencedOver.fleet.engine.fencedChoices duty = some (author .stopChild) ∧
      fencedOver.fleet.engine.owed duty = some notice ∧ duty.current fencedOver.fleet.engine.world ∧
      fencedOver.fleet.engine.world = modeSwitched.fleet.engine.world ∧
      fencedOver.fleet.engine.parentChoices duty = fencedOver.fleet.engine.fencedChoices duty := by
  have switch : Step (decided .stopChild) .dispatch (.base (.engine (.engine (.modeFenced 0)))) modeSwitched :=
    engineStep (.engine _ _ _ _ (.fenceMode _ 0 parent true rfl) rfl) trivial trivial trivial trivial
  have stillCurrent : duty.current modeSwitched.fleet.engine.world :=
    ⟨rfl, switchedParent, child, rfl, rfl, rfl, rfl, Or.inl rfl, rfl⟩
  have noEffect : ∀ t, ¬ V7.Step modeSwitched.fleet.engine .dispatch (.commitParentEffect duty .stopChild) t := by
    intro t step
    obtain ⟨choice, row, _, authored, found, mode, _⟩ := V7.Step.parentStopStopsChild step
    have sameChoice : some choice = some (author .stopChild) := authored.symm.trans rfl
    have sameRow : some row = some switchedParent := found.symm.trans rfl
    cases sameChoice
    cases sameRow
    exact absurd mode (by decide)
  have fence : Step modeSwitched .dispatch (.base (.engine (.fenceParentChoice duty))) fencedOver :=
    engineStep (.fenceParentChoice _ duty (author .stopChild) switchedParent rfl stillCurrent rfl (by decide)
      (by intro h; cases h) rfl rfl) trivial trivial trivial trivial
  refine ⟨.next (.next (setup _ .stopChild) (.native (commitDecision _))) (.native switch), stillCurrent,
    rfl, rfl, ?_, fence, by simp [fencedOver, withEngine, put], by simp [fencedOver, withEngine, put], rfl,
    stillCurrent, rfl, by simp [fencedOver, withEngine, put, modeSwitched, decided, authored]⟩
  intro t step
  cases step
  all_goals (cases ‹Fleet.Step _ _ _ _›; exact noEffect _ ‹V7.Step _ _ _ _›)

#print axioms parentStopsChildWitness
#print axioms parentLetsRetryWitness
#print axioms parentModeFenceControl

end Engine.V7.TimedFleet.ParentControls
