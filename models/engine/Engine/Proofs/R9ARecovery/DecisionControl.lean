import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def request : V3.RequestKey := ⟨0, 0⟩
private def decision (report : Nat) : AuthoredDecision := ⟨0, 3, key, 0, request, ⟨report, 5⟩⟩
private abbrev act : Fleet.Action := .engine (.engine (.workDecided 4))
private abbrev commitDuty : DispatchDuty := .commit 4 (decision 0)
private abbrev invalidDuty : DispatchDuty := .commit 4 (decision 1)

private def authored (s : RuleRunner.State) (report : Nat) : RuleRunner.State :=
  let w := world s
  let f := fleet s
  let t := s.fleet.afterBase act { f with engine := { f.engine with world :=
    { w with agents := { w.agents with decisions := put w.agents.decisions 4 (some (decision report)) } } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base act) t }

private theorem authors (merge : OpaqueMerge.State) (report : Nat) :
    RuleRunner.Step Original (R9.dutyDepartureState merge 10) .agent (.fleet (.base act))
      (authored (R9.dutyDepartureState merge 10) report) := by
  let s := R9.dutyDepartureState merge 10
  let t := authored s report
  let row : Issue := ((world s).dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  have core : Move (world s) .agent (.workDecided 4) (world t) :=
    .decideWork _ 4 _ row (decision report) rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
  have fstep : Fleet.Step s.fleet.fleet .agent act t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial
  have guard : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ stamp captured
      cases kind <;> try cases captured
      have fromDecision : (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) = true := by
        change (if (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) then _ else none) =
          some stamp at captured
        split at captured
        · assumption
        · cases captured
      have idEq : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at fromDecision
      subst id
      have issueEq : i = 0 := by
        change decide (0 = i) = true at fromDecision
        exact (of_decide_eq_true fromDecision).symm
      subst i
      have exactStamp := Option.some.inj captured
      subst stamp
      exact ⟨rfl, rfl, _, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ guard

private theorem reachesDebt (merge : OpaqueMerge.State) (n : Nat) (bound : n ≤ 10) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih =>
    exact .next (ih (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1

private theorem cannotEnqueue (merge : OpaqueMerge.State) :
    ¬ invalidDuty.effect.ready (world (authored (R9.dutyDepartureState merge 10) 1)) := by
  rintro ⟨_, _, _, _, _, _, _, _, _, wrote⟩
  simp [V3.writeWork, decision, request] at wrote

private theorem canEnqueue (merge : OpaqueMerge.State) :
    commitDuty.effect.ready (world (authored (R9.dutyDepartureState merge 10) 0)) := by
  exact ⟨_, _, _, rfl, rfl, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩

/-- Changing only the report in the authored payload disables submission without
blocking authorship. The issue stays in its original run and no request exists
for the normal refusal handler to answer. -/
theorem authoredDecisionCanBlockItsOwnSubmission (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .agent (.fleet (.base (.engine (.engine (.workDecided 4))))) good ∧
      RuleRunner.Step Original before .agent (.fleet (.base (.engine (.engine (.workDecided 4))))) bad ∧
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) bad ∧
      (∃ owed, (world bad).dispatch.obligations 4 = some owed ∧ owed.key = ⟨0, 0⟩) ∧
      bad.fleet.current ⟨0, 0⟩ ∧ (world bad).dispatch.decided 4 = none ∧
      (∃ d, (world bad).agents.decisions 4 = some d ∧ d.request.report ≠ d.work.report) ∧
      commitDuty.effect.ready (world good) ∧ ¬ invalidDuty.effect.ready (world bad) ∧
      ∀ id, (fleet bad).workRequests id = none := by
  exact ⟨_, _, _, reachesDebt merge 10 (by decide), authors merge 0, authors merge 1,
    .next (reachesDebt merge 10 (by decide)) (authors merge 1),
    ⟨_, rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, ⟨decision 1, rfl, by decide⟩,
    canEnqueue merge, cannotEnqueue merge, fun _ => rfl⟩

#print axioms authoredDecisionCanBlockItsOwnSubmission

private abbrev rejectAction : Fleet.Action := .work (.rejectDecision 4 6)

private def rejected (s : RuleRunner.State) : RuleRunner.State :=
  let f := s.fleet.afterBase rejectAction (s.fleet.fleet.applyWork
    (s.fleet.fleet.work.rejectDecision 4 6 (decision 1)))
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base rejectAction) f }

/-- The original negative trace now has a Dispatch rejection. The same
transport ID names its authoritative reply and the architect's next duty,
and no ordinary sender submission or successful decision is manufactured. -/
theorem unwritableDecisionReceivesExactRefusal (merge : OpaqueMerge.State) :
    ∃ bad after,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) bad ∧
      RuleRunner.Step Original bad .dispatch (.fleet (.base (.work (.rejectDecision 4 6)))) after ∧
      (∃ d, (world after).agents.decisions 4 = some d ∧
        d.request.report ≠ d.work.report ∧ (world after).dispatch.workRejections 4 = some ⟨6, d⟩) ∧
      (fleet after).workRequests 6 = none ∧ (fleet after).workReplies 6 = some .preconditionFailed ∧
      (world after).dispatch.decided 4 = none ∧
      (world after).dispatch.obligations 4 = (world bad).dispatch.obligations 4 ∧
      NativeDuties.Open after.fleet ⟨0, 0⟩ (.refusal (.work 6)) ∧
      (timed after).refusalDuties (.terminal 6) = (timed bad).refusalDuties (.terminal 6) ∧
      (∀ row, ¬ (world after).workDecisionMayApply 4 (decision 1) row) ∧
      ¬ (fleet after).work.mayRejectDecision 4 (decision 1) ∧
      ¬ invalidDuty.effect.ready (world after) := by
  let s := authored (R9.dutyDepartureState merge 10) 1
  let t := rejected s
  have legal : s.fleet.fleet.work.mayRejectDecision 4 (decision 1) :=
    ⟨⟨_, _, rfl, rfl, rfl, rfl, Or.inl rfl, rfl, Or.inl (by decide)⟩, rfl, rfl, rfl,
      fun _ impossible => by cases impossible⟩
  have work : WorkStep s.fleet.fleet.work .dispatch (.rejectDecision 4 6)
      (s.fleet.fleet.work.rejectDecision 4 6 (decision 1)) :=
    .rejectDecision _ _ _ _ legal rfl rfl
  have base : TimedFleet.Step s.fleet .dispatch (.base rejectAction) t.fleet :=
    .base _ _ _ _ (.work _ _ _ _ work trivial) trivial trivial
  have native : Original.permitsNativeFleet s (.base rejectAction) t.fleet :=
    ⟨trivial, decision 1, rfl, ⟨_, rfl, rfl, rfl, rfl, rfl⟩, (by intro h; cases h), rfl⟩
  have drain : Original.permitsDrainFleet s (.base rejectAction) t.fleet := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  refine ⟨s, t, .next (reachesDebt merge 10 (by decide)) (authors merge 1),
    .fleet s (.native base) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) native drain,
    ⟨decision 1, rfl, by decide, rfl⟩, rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩, rfl,
    (fun _ allowed => by cases allowed.2.2.2.2.2.1),
    (fun allowed => by cases allowed.2.2.2.1), ?_⟩
  rintro ⟨_, _, _, _, _, _, _, allowed, _, _⟩
  cases allowed.2.2.2.2.2.1

#print axioms unwritableDecisionReceivesExactRefusal

private def capture (s : RuleRunner.State) (event : Fleet.Action) (f : Fleet.State) : RuleRunner.State :=
  let t := s.fleet.afterBase event f
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base event) t }

private abbrev enqueueAction : Fleet.Action := .work (.enqueue 6 commitDuty)
private abbrev answerAction : Fleet.Action := .work (.answer 6)
private abbrev endAction : Fleet.Action := .engine (.engine (.attemptEnded 3))

private def queued (s : RuleRunner.State) : RuleRunner.State :=
  let f := fleet s
  capture s enqueueAction (f.applyWork { f.work with requests := put f.workRequests 6 (some commitDuty) })

private noncomputable def fenced (s : RuleRunner.State) : RuleRunner.State :=
  let row := ((world s).dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem decisionFixtureFence (s : RuleRunner.State)
    (row : Issue) (found : (world s).dispatch.issues 0 = some row)
    (epoch : row.modeEpoch = 0) (a2 : NativeDrain.issueMode row = .a2)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (active : (s.native.drain.ledger s.fleet 0).phase = .active .a2)
    (stamp : (s.native.drain.ledger s.fleet 0).epoch = 0) (coherent : s.modeIssue = none) (untracked : s.gap = none) :
    RuleRunner.Step Original s .dispatch (.drain (.fence 0 .a1)) (fenced s) := by
  have native := NativeDrain.Step.fence s.native.drain s.fleet 0 row .a2 .a1 found live active a2
    (stamp.trans epoch.symm) (by decide)
  have rowValue : ((world s).dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ } = row := by rw [found]; rfl
  have known : NativeDrain.Step s.native.drain s.fleet .dispatch (.fence 0 .a1)
      (fenced s).native.drain (fenced s).fleet := by
    simpa only [fenced, rowValue, epoch, Nat.zero_add] using native
  have actual := RuleRunner.Step.drain (rules := Original) s rfl known
    (by intro _ attached; rw [coherent] at attached; cases attached)
    (Or.inr (Or.inr (by intro attached; rw [coherent] at attached; cases attached))) trivial
  simpa only [fenced, untracked, Option.map_none] using actual

private def ordinaryRefused (s : RuleRunner.State) : RuleRunner.State :=
  let f := fleet s
  capture s answerAction (f.applyWork (f.work.refuse 6 commitDuty))

private def authorEnded (s : RuleRunner.State) : RuleRunner.State :=
  let f := fleet s
  let w := world s
  capture s endAction { f with engine := { f.engine with world := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } } } }

/-- Losing the live process does not change its durable authority. A submitted
request whose mode epoch is fenced instead gets the normal answer under its
already issued transport ID, not a second rejection envelope. -/
theorem endedAuthorAndFencedWorkHaveDifferentOutcomes (merge : OpaqueMerge.State) :
    ∃ signed ended submitted stale refused : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) signed ∧
      RuleRunner.Step Original signed .daemon (.fleet (.base endAction)) ended ∧
      (world ended).daemon.attempts 3 = some ⟨⟨0, 0⟩, .architect, .ended⟩ ∧
      commitDuty.effect.ready (world ended) ∧
      RuleRunner.Step Original ended .daemon (.fleet (.base enqueueAction)) submitted ∧
      RuleRunner.Step Original submitted .dispatch (.drain (.fence 0 .a1)) stale ∧
      ¬ (fleet stale).work.mayRejectDecision 4 (decision 0) ∧
      RuleRunner.Step Original stale .dispatch (.fleet (.base answerAction)) refused ∧
      (fleet refused).workRequests 6 = some commitDuty ∧
      (fleet refused).workReplies 6 = some .preconditionFailed ∧
      (world refused).dispatch.workRejections 4 = some ⟨6, decision 0⟩ ∧
      NativeDuties.Open refused.fleet ⟨0, 0⟩ (.refusal (.work 6)) := by
  let s := authored (R9.dutyDepartureState merge 10) 0
  let ended := authorEnded s
  let sent := queued ended
  let stale := fenced sent
  let after := ordinaryRefused stale
  have endedEdge : RuleRunner.Step Original s .daemon (.fleet (.base endAction)) ended := by
    have m : TimedFleet.Step s.fleet .daemon (.base endAction) ended.fleet :=
      .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
        (.endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)) rfl)
        trivial trivial) trivial ⟨_, rfl, rfl⟩
    refine .fleet s (.native m) (by intro _ impossible; cases impossible) rfl trivial
      (Or.inl rfl) ⟨trivial, trivial⟩ ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have ready : commitDuty.effect.ready (world ended) :=
    ⟨_, _, _, rfl, rfl, rfl, rfl,
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩
  have queueEdge : RuleRunner.Step Original ended .daemon (.fleet (.base enqueueAction)) sent := by
    have m : TimedFleet.Step ended.fleet .daemon (.base enqueueAction) sent.fleet :=
      .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 6 commitDuty ready rfl rfl
        (fun _ impossible => by cases impossible)) trivial) trivial trivial
    refine .fleet ended (.native m) (by intro _ impossible; cases impossible) rfl trivial
      (Or.inl rfl) ⟨trivial, trivial⟩ ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have fenceEdge := decisionFixtureFence sent _ rfl rfl rfl (by intro h; cases h) rfl rfl rfl rfl
  have notReady : ¬ commitDuty.effect.ready (world stale) := by
    rintro ⟨_, row, _, _, _, found, _, allowed, _, _⟩
    have epoch : row.modeEpoch = 1 :=
      congrArg Issue.modeEpoch (Option.some.inj found).symm
    have unchanged := allowed.2.2.2.1
    rw [epoch] at unchanged
    cases unchanged
  have notDone : ¬ commitDuty.effect.completed (world stale) := by
    rintro ⟨_, done⟩
    cases done
  have answerEdge : RuleRunner.Step Original stale .dispatch (.fleet (.base answerAction)) after := by
    have m : TimedFleet.Step stale.fleet .dispatch (.base answerAction) after.fleet :=
      .base stale.fleet _ _ _ (.work stale.fleet.fleet _ _ _
        (.refuse stale.fleet.fleet.work 6 commitDuty rfl rfl notReady notDone) trivial) trivial trivial
    refine .fleet stale (.native m) (by intro _ impossible; cases impossible) rfl trivial
      (Or.inl rfl) ⟨trivial, trivial⟩ ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> try cases impossible
      have sentHere : stale.fleet.fleet.workRequests 6 = some commitDuty := rfl
      simp only [NativeDrain.captureCommit, answerAction, sentHere, commitDuty] at impossible
      have bogus := (of_decide_eq_true impossible).2.2.2.2
      cases bogus
  exact ⟨s, ended, sent, stale, after, .next (reachesDebt merge 10 (by decide)) (authors merge 0),
    endedEdge, rfl, ready, queueEdge, fenceEdge, fun h => h.2.2.2.2 6 rfl, answerEdge,
    rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩⟩

#print axioms endedAuthorAndFencedWorkHaveDifferentOutcomes

private def replacementPending (w : World) : World :=
  { w with daemon := { w.daemon with attempts := put w.daemon.attempts 7 (some ⟨key, .architect, .pending⟩) } }

private def replacementSent (w : World) : World :=
  { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 7 (some key) } }

private def replacementReady (w : World) : World :=
  { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts 7 (some ⟨key, .architect, .running⟩)
      architectAuthority := put w.daemon.architectAuthority key (some 7) } }

/-- The real replacement authority write, not the earlier end, makes an old
decision rejectable even though the issue key, custody and mode stayed put. -/
theorem installedReplacementSupersedesAuthoredAuthority (merge : OpaqueMerge.State) :
    ∃ ended pending sent ready : World,
      ended = world (authorEnded (authored (R9.dutyDepartureState merge 10) 0)) ∧
      Move ended .daemon (.intent 0 7) pending ∧ Move pending .daemon (.sendStart 7) sent ∧
      Move sent .daemon (.receiveRunning 7) ready ∧
      ready.dispatch = ended.dispatch ∧ ready.agents = ended.agents ∧
      ended.daemon.architectAuthority ⟨0, 0⟩ = some 3 ∧
      ready.daemon.architectAuthority ⟨0, 0⟩ = some 7 ∧
      commitDuty.effect.ready ended ∧ ¬ commitDuty.effect.ready ready ∧
      (WorkState.mk { world := ready } (fun _ => none) (fun _ => none)).mayRejectDecision 4 (decision 0) := by
  let ended := world (authorEnded (authored (R9.dutyDepartureState merge 10) 0))
  let pending := replacementPending ended
  let sent := replacementSent pending
  let ready := replacementReady sent
  have started : Move ended .daemon (.intent 0 7) pending :=
    .intent ended 0 ((ended.dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ })
      7 .architect rfl (Or.inl rfl) (List.mem_cons_self ..) rfl
  have sentEdge : Move pending .daemon (.sendStart 7) sent :=
    .sendStart _ 7 ⟨key, .architect, .pending⟩ _ rfl rfl rfl rfl
  have readyEdge : Move sent .daemon (.receiveRunning 7) ready :=
    .receiveRunning _ 7 ⟨key, .architect, .pending⟩ _ rfl rfl rfl rfl rfl
  refine ⟨ended, pending, sent, ready, rfl, started, sentEdge, readyEdge, rfl, rfl, rfl, rfl,
    ⟨_, _, _, rfl, rfl, rfl, rfl,
      ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩, ?_, ?_⟩
  · rintro ⟨_, row, updated, _, _, _, _, _, _, wrote⟩
    change V3.writeWork row.row 7 3 request (decision 0).work _ = some updated at wrote
    simp [V3.writeWork] at wrote
  · exact ⟨⟨_, _, rfl, rfl, rfl, rfl, Or.inl rfl, rfl,
        Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨7, rfl, by decide⟩))))⟩,
      rfl, rfl, rfl, fun _ impossible => by cases impossible⟩

/-- A work rejection and an earlier terminal refusal with the same numeric
transport ID can both be read, without changing either duty's clock. -/
theorem equalNumericRefusalAddressesStayDistinct (merge : OpaqueMerge.State) :
    let bad := authored (R9.dutyDepartureState merge 10) 1
    let old : RefusalDuty := ⟨⟨9, 0⟩, 42⟩
    let before := { bad.fleet with refusalDuties := put bad.fleet.refusalDuties (.terminal 6) (some old) }
    let after := before.afterBase rejectAction (fleet (rejected bad))
    after.refusalDuties (.terminal 6) = some old ∧
      after.refusalDuties (.work 6) = some ⟨⟨0, 0⟩, before.now + before.startLimit⟩ := by
  exact ⟨rfl, rfl⟩

#print axioms installedReplacementSupersedesAuthoredAuthority
#print axioms equalNumericRefusalAddressesStayDistinct

private def writeDecision (w : World) (id : Nat) (d : AuthoredDecision) : World :=
  { w with agents := { w.agents with decisions := put w.agents.decisions id (some d) } }

private def secondDebt (s : TimedFleet.State) : TimedFleet.State :=
  let row := ((NativeDuties.world s).dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  NativeDuties.recordCheck s key row ⟨1, 2⟩ (some .holds) 8

private def setWorld (s : TimedFleet.State) (w : World) : TimedFleet.State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := w } } }

private abbrev secondDuty : DispatchDuty := .commit 8 (decision 1)

/-- Two actual authored obligations share the same report key. The first
transport may commit and replay; it cannot answer for the second decision,
even while it is pending. The second decision gets its own refusal. -/
theorem sameReportKeyDoesNotAliasWorkTransport (merge : OpaqueMerge.State) :
    ∃ debt first signed queued applied refused : TimedFleet.State,
      (let before := R9.dutyDepartureState merge 10
       ∃ duties, NativeDuties.Step before.native.duties before.fleet before.native.finalization .dispatch
         (.check key ⟨1, 2⟩ (some .holds) 8) duties debt before.native.finalization) ∧
      Move (NativeDuties.world debt) .agent (.workDecided 4) (NativeDuties.world first) ∧
      Move (NativeDuties.world first) .agent (.workDecided 8) (NativeDuties.world signed) ∧
      (decision 0).request = (decision 1).request ∧
      TimedFleet.Step signed .daemon (.base (.work (.enqueue 6 commitDuty))) queued ∧
      queued.fleet.work.mayRejectDecision 8 (decision 1) ∧
      TimedFleet.Step queued .dispatch (.base (.work (.answer 6))) applied ∧
      ¬ secondDuty.effect.completed (NativeDuties.world applied) ∧
      TimedFleet.Step applied .dispatch (.base (.work (.rejectDecision 8 9))) refused ∧
      refused.fleet.workRequests 6 = some commitDuty ∧ refused.fleet.workReplies 6 = some .committed ∧
      refused.fleet.workRequests 9 = none ∧ refused.fleet.workReplies 9 = some .preconditionFailed ∧
      (NativeDuties.world refused).dispatch.workRejections 8 = some ⟨9, decision 1⟩ ∧
      NativeDuties.Open refused ⟨0, 0⟩ (.refusal (.work 9)) ∧
      ¬ (∃ next, WorkStep refused.fleet.work .dispatch (.answer 6) next) ∧
      (∃ start sent lost replayed : RequestTransport.Cursor,
        RequestTransport.Step .original refused start .dispatch (.publish 6) sent ∧
        RequestTransport.Step .original refused sent .daemon (.lose 6) lost ∧
        RequestTransport.Step .original refused lost .dispatch (.replay 6 .committed) replayed ∧
        replayed.wire = some .committed) := by
  let before := R9.dutyDepartureState merge 10
  let debt := secondDebt before.fleet
  let priorRow := ((world before).dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  have newSource : ∃ duties,
      NativeDuties.Step before.native.duties before.fleet before.native.finalization .dispatch
        (.check key ⟨1, 2⟩ (some .holds) 8) duties debt before.native.finalization :=
    ⟨_, .check _ _ _ key ⟨1, 2⟩ (some .holds) 8 priorRow
      rfl rfl rfl (by intro impossible; cases impossible) ⟨rfl, rfl⟩⟩
  let first := setWorld debt (writeDecision (NativeDuties.world debt) 4 (decision 0))
  let signed := setWorld first (writeDecision (NativeDuties.world first) 8 (decision 1))
  let w := NativeDuties.world signed
  let row := (w.dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  have firstAuthor : Move (NativeDuties.world debt) .agent (.workDecided 4) (NativeDuties.world first) :=
    .decideWork _ _ _ row (decision 0) rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
  have secondAuthor : Move (NativeDuties.world first) .agent (.workDecided 8) w :=
    .decideWork _ _ _ row (decision 1) rfl rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ rfl
  let queued := signed.afterBase (.work (.enqueue 6 commitDuty)) (signed.fleet.applyWork
    { signed.fleet.work with requests := put signed.fleet.workRequests 6 (some commitDuty) })
  have queue : TimedFleet.Step signed .daemon (.base (.work (.enqueue 6 commitDuty))) queued := by
    have ready : commitDuty.effect.ready w :=
      ⟨_, row, _, rfl, rfl, rfl, rfl,
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩, rfl, rfl⟩
    exact .base _ _ _ _ (.work _ _ _ _ (.enqueue _ 6 commitDuty ready rfl rfl
      (fun _ impossible => by cases impossible)) trivial) trivial trivial
  let updated := put (w.dispatch.work 0) request (some (decision 0).work)
  let committed := { w with dispatch := { w.dispatch with
    work := fun i => if i = 0 then updated else w.dispatch.work i
    decided := put w.dispatch.decided 4 (some (decision 0).work) } }
  let applied := queued.afterBase answerAction (queued.fleet.applyWork
    { queued.fleet.work with engine := { queued.fleet.engine with world := committed }
                             replies := put queued.fleet.workReplies 6 (some .committed) })
  have accepted : TimedFleet.Step queued .dispatch (.base (.work (.answer 6))) applied := by
    have core : Move w .dispatch (.workCommitted 4 (decision 0)) committed :=
      .commitWork w 4 (decision 0) _ row updated rfl rfl rfl rfl
        ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ known => by cases known⟩ rfl rfl
    exact .base _ _ _ _ (.work _ _ _ _ (.execute _ 6 commitDuty _ rfl rfl core) trivial) trivial trivial
  have separate (id : Nat) : queued.fleet.workRequests id ≠ some secondDuty := by
    intro both
    change put (fun _ => none) 6 (some commitDuty) id = some secondDuty at both
    by_cases same : id = 6 <;> simp [put, same, commitDuty, secondDuty] at both
  have whilePending : queued.fleet.work.mayRejectDecision 8 (decision 1) :=
    ⟨⟨_, row, rfl, rfl, rfl, rfl, Or.inl rfl, rfl, Or.inl (by decide)⟩, rfl, rfl, rfl, separate⟩
  let refused := applied.afterBase (.work (.rejectDecision 8 9))
    (applied.fleet.applyWork (applied.fleet.work.rejectDecision 8 9 (decision 1)))
  have refusal : TimedFleet.Step applied .dispatch (.base (.work (.rejectDecision 8 9))) refused := by
    have legal : applied.fleet.work.mayRejectDecision 8 (decision 1) :=
      ⟨⟨_, row, rfl, rfl, rfl, rfl, Or.inl rfl, rfl, Or.inl (by decide)⟩, rfl, rfl, rfl, separate⟩
    exact .base _ _ _ _ (.work _ _ _ _ (.rejectDecision _ 8 9 (decision 1) legal rfl rfl) trivial)
      trivial trivial
  have noSecondEffect : ¬ ∃ next, WorkStep refused.fleet.work .dispatch (.answer 6) next := by
    rintro ⟨_, move⟩
    have replied : refused.fleet.work.replies 6 ≠ none := by
      intro impossible
      cases impossible
    cases move <;> exact replied (by assumption)
  exact ⟨debt, first, signed, queued, applied, refused, newSource, firstAuthor, secondAuthor, rfl,
    queue, whilePending, accepted, (fun completed => by cases completed.2), refusal,
    rfl, rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩, noSecondEffect,
    ⟨{ id := 6 }, _, _, _, .publish _ commitDuty .committed rfl rfl rfl rfl rfl,
      .lose _ .committed rfl rfl, .replay _ commitDuty .committed rfl rfl rfl rfl rfl rfl, rfl⟩⟩

#print axioms sameReportKeyDoesNotAliasWorkTransport

private abbrev decisionAddress : NativeDrain.Addr := (.workDecision, 4)
private def decisionStamp : OpaqueModeDrain.Effect := ⟨4, .workDecision, .a2, 0⟩

private noncomputable def cancelledDecision (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := { s.native with
      drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose decisionAddress .cancelled)
      dutyDrain := Original.afterNativeDutyDrain s 0 s.fleet (.cancel 0 decisionAddress) } }

/-- The original configured runner can dispose the exact authored work
decision before any transport is submitted. The later direct refusal handler
cannot invent another answer after that typed disposition. -/
theorem authoredWorkDecisionCancelsWithoutWorkReply (merge : OpaqueMerge.State) :
    ∃ signed down done : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) signed ∧
      RuleRunner.Step Original signed .dispatch (.drain (.fence 0 .a1)) down ∧
      RuleRunner.Step Original down .dispatch (.drain (.cancel 0 decisionAddress)) done ∧
      (world signed).agents.decisions 4 = some (decision 0) ∧
      (world done).agents.decisions 4 = some (decision 0) ∧
      (world done).dispatch.decided 4 = none ∧
      (world done).dispatch.workRejections 4 = none ∧
      (∀ id, (fleet done).workRequests id = none ∧ (fleet done).workReplies id = none) ∧
      done.fleet.current key ∧
      (done.native.drain.rows 0).dispositions decisionAddress = some .cancelled ∧
      NativeRecoveryDrainRecord down done key decisionStamp .cancelled ∧
      (∃ observed, RuleRunner.Step Original done .daemon (.fleet .tick) observed ∧
        RetainsWorkDecisionDisposition done observed 4 (decision 0) decisionStamp .cancelled ∧
        (world observed).dispatch.decided 4 = none ∧ ∀ id, (fleet observed).workReplies id = none) ∧
      ∀ id next, ¬ Original.permitsNativeFleet done (.base (.work (.rejectDecision 4 id))) next := by
  let signed := authored (R9.dutyDepartureState merge 10) 0
  let down := fenced signed
  let done := cancelledDecision down
  let row := ((world signed).dispatch.issues 0).getD { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  have fence := decisionFixtureFence signed row rfl rfl rfl (by intro h; cases h) rfl rfl rfl rfl
  have cancel : RuleRunner.Step Original down .dispatch (.drain (.cancel 0 decisionAddress)) done :=
    .drain down rfl (.cancel _ _ 0 decisionAddress decisionStamp
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ (by intro guarded; rcases guarded with bad | bad <;> cases bad)
      (by intro _ impossible; cases impossible)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inl rfl)) trivial
  refine ⟨signed, down, done, .next (reachesDebt merge 10 (by decide)) (authors merge 0),
    fence, cancel, rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, ?_, ?_, ?_⟩
  · exact ⟨{ row with modeEpoch := 1 }, .a2, .a1, rfl, rfl, rfl, rfl, (show 0 < 1 by decide),
      rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · let f := { done.fleet with now := done.fleet.now + 1 }
    let observed := { done with fleet := f, native := done.native.captureFleet done.fleet .tick f }
    have move : RuleRunner.Step Original done .daemon (.fleet .tick) observed := by
      refine .fleet done (.native (.tick _)) (by intro _ invalid; cases invalid) rfl trivial
        (Or.inl rfl) ⟨trivial, trivial⟩ ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro _ ⟨kind, _⟩ impossible
        cases kind <;> cases impossible
    exact ⟨observed, move, ⟨rfl, rfl, rfl, rfl⟩, rfl, fun _ => rfl⟩
  · rintro _ _ ⟨_, d, found, _, _, notDisposed⟩
    have exactDecision : decision 0 = d := Option.some.inj found
    subst d
    cases notDisposed

#print axioms authoredWorkDecisionCancelsWithoutWorkReply

end Engine.V7.Contracts.Proofs.R9ARecovery
