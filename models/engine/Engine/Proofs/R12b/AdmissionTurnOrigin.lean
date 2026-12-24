import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def RunningFrame (s t : World) : Prop :=
  ∀ id key role, t.daemon.attempts id = some ⟨key, role, .running⟩ →
    s.daemon.attempts id = some ⟨key, role, .running⟩

private theorem sameAttempts {s t : World} (same : t.daemon.attempts = s.daemon.attempts) : RunningFrame s t :=
  fun id _ _ found => (congrFun same id).symm.trans found

private theorem writesNonRunning {s t : World} {chosen : SessionId} {a : Attempt}
    (written : t.daemon.attempts = put s.daemon.attempts chosen (some a)) (other : a.phase ≠ .running) : RunningFrame s t := by
  intro id key role found
  rw [written] at found
  by_cases same : id = chosen
  · subst id
    have equal : a = ⟨key, role, .running⟩ := Option.some.inj (by simpa [put] using found)
    exact (other (congrArg Attempt.phase equal)).elim
  · simpa [put, same] using found

private theorem worldNonReady {s t : World} {p e} (step : Move s p e t)
    (ordinary : ∀ id, e ≠ .receiveRunning id) : RunningFrame s t := by
  cases step <;> try exact sameAttempts rfl
  case receiveRunning => exact (ordinary _ rfl).elim
  all_goals exact writesNonRunning rfl (by intro eq; cases eq)

private theorem fleetNonReady {s t : Fleet.State} {p e} (step : Fleet.Step s p e t)
    (ordinary : ∀ id, e ≠ .engine (.engine (.receiveRunning id))) : RunningFrame s.engine.world t.engine.world := by
  cases step <;> try exact sameAttempts rfl
  case engine =>
    cases ‹V7.Step _ _ _ _› <;> first
      | exact sameAttempts rfl
      | exact writesNonRunning rfl (by intro eq; cases eq)
      | exact worldNonReady (by assumption) (fun id eq =>
          ordinary id (congrArg (fun e => Fleet.Action.engine (V7.Action.engine e)) eq))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first
      | exact sameAttempts rfl
      | contradiction
      | exact sameAttempts ((Admission.admissionPreservesOtherOwners
          (.answer _ _ _ (by assumption) (by assumption) (by assumption))).1 .attempt (by decide))
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
      | exact sameAttempts rfl
      | contradiction
      | exact sameAttempts (everyWriteUsesFactOwner ‹Move _ .dispatch _ _› .attempt (by decide))
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact sameAttempts rfl
      | contradiction
      | exact sameAttempts (everyWriteUsesFactOwner (‹TerminalCommit _ _ _›).worldMove .attempt (by decide))

private theorem timedNonReady {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (notReady : ∀ id, e ≠ .connected id) : RunningFrame s.fleet.engine.world t.fleet.engine.world := by
  apply fleetNonReady (TimedFleet.projectsFleet step)
  intro id projected
  cases e
  case base =>
    simp only [TimedFleet.Event.project] at projected
    subst_vars
    cases step
    contradiction
  case connected => exact notReady _ rfl
  all_goals cases projected

private theorem trainFrame {allow s f p e next t} (step : NativeFinalization.StepWith allow s f p e next t) :
    RunningFrame f.fleet.engine.world t.fleet.engine.world := by
  cases step <;> try exact sameAttempts rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameAttempts rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameAttempts rfl

private theorem dutiesFrame {s f z p e next t z'} (step : NativeDuties.Step s f z p e next t z') :
    RunningFrame f.fleet.engine.world t.fleet.engine.world := by
  cases step <;> try exact sameAttempts rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact sameAttempts rfl
  case finalized =>
    have recorded := ‹NativeFinalization.Step _ _ _ _ _ _›
    have frame := trainFrame recorded
    exact frame

private theorem stopFrame (s : TimedFleet.State) (stop : StopReceipt) :
    RunningFrame s.fleet.engine.world (NativeTiming.applyStop s stop).fleet.engine.world := by
  intro id key role found
  cases before : s.fleet.engine.world.daemon.attempts id with
  | none =>
    change ((s.fleet.engine.world.daemon.attempts id).map _) = some _ at found
    rw [before] at found
    cases found
  | some old =>
    rw [NativeTiming.applyStopExactly _ _ _ _ before] at found
    split at found
    · have equal := Option.some.inj found
      cases congrArg Attempt.phase equal
    · exact found

private def TurnFacts (s : RuleRunner.State) (id : SessionId) (key : EscalationKey) (role : Role) : Prop :=
  s.fleet.current key ∧ ∃ ticket, s.fleet.starts id = some ticket ∧ ticket.key = key ∧ ticket.role = role

private def NewTurns (s t : RuleRunner.State) : Prop :=
  ∀ id key role, (world s).daemon.attempts id ≠ some ⟨key, role, .running⟩ →
    (world t).daemon.attempts id = some ⟨key, role, .running⟩ → TurnFacts s id key role

private theorem fromFrame {s t : RuleRunner.State} (frame : RunningFrame (world s) (world t)) : NewTurns s t :=
  fun id key role new found => (new (frame id key role found)).elim

private theorem openReadyFacts {s : RuleRunner.State} {id ticket next}
    (pending : s.fleet.pending id ticket) (guard : Original.authorizesReady s ticket)
    (receives : Move (world s) .daemon (.receiveRunning id) next)
    (target : SessionId) (key : EscalationKey) (role : Role)
    (before : (world s).daemon.attempts target ≠ some ⟨key, role, .running⟩)
    (after : (NativeTiming.acceptReady s.fleet id ticket next).fleet.engine.world.daemon.attempts target =
      some ⟨key, role, .running⟩) : TurnFacts s target key role := by
  have running : next.daemon.attempts target = some ⟨key, role, .running⟩ := by
    unfold NativeTiming.acceptReady at after
    split at after <;> exact after
  cases receives
  expose_names
  by_cases same : target = id
  · subst target
    have exactPending := Option.some.inj (intent.symm.trans pending.2.2)
    subst a
    have exactRunning : (⟨ticket.key, ticket.role, .running⟩ : Attempt) = ⟨key, role, .running⟩ :=
      Option.some.inj (by simpa [put] using running)
    have sameKey : ticket.key = key := congrArg Attempt.key exactRunning
    have actual := guard.1.resolve_right (by intro beforeGrant; cases beforeGrant.1)
    exact ⟨(by rw [← sameKey]; exact actual), ticket, pending.1, sameKey, congrArg Attempt.role exactRunning⟩
  · exact (before (by simpa [put, same] using running)).elim

private theorem ordinaryNative {s : RuleRunner.State} {e t limits}
    (configured : s.native.limits = some limits) (gate : Original.permitsNativeFleet s e t) :
    ∀ id, e ≠ .connected id := by
  intro id wrong
  subst e
  simp only [RuleRunner.Rules.permitsNativeFleet, configured] at gate
  exact gate.2

private theorem observedNoTurn {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    RunningFrame s.fleet.engine.world t.fleet.engine.world := by
  cases step <;> exact sameAttempts rfl

private theorem nativeTurn {s t : RuleRunner.State} {p e limits}
    (configured : s.native.limits = some limits) (edge : RuleRunner.Step Original s p e t) : NewTurns s t := by
  cases edge <;> try exact fromFrame (sameAttempts rfl)
  case fleet => exact fromFrame (timedNonReady (Audit.originalStep (by assumption)) (ordinaryNative configured (by assumption)))
  case admission =>
    have before := ordinaryNative configured ‹Original.permitsNativeFleet _ _ _›
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact fromFrame (timedNonReady (by assumption) before)
      | exact fromFrame (observedNoTurn (by assumption))
      | contradiction
  case parent =>
    have before := ordinaryNative configured ‹Original.permitsNativeFleet _ _ _›
    rcases ParentCapacityControls.originalMoves (by assumption) with raw | ⟨_, observed⟩
    · exact fromFrame (timedNonReady raw before)
    · exact fromFrame (observedNoTurn observed)
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact fromFrame (sameAttempts rfl)
    case native =>
      expose_names
      simp only [RuleRunner.Rules.permitsNativeGap, configured] at native
      exact fromFrame (timedNonReady actual (ordinaryNative configured native))
    case retire => exact fromFrame (timedNonReady (by assumption) (fun _ wrong => by cases wrong))
  case acceptReady => exact openReadyFacts (by assumption) (by assumption) (by assumption)
  case recoverReady => exact openReadyFacts (‹RuleRunner.State.validReady _ _ _›).1 (by assumption) (by assumption)
  case applyStop => exact fromFrame (stopFrame _ _)
  case expireQueue => exact fromFrame (writesNonRunning rfl (by intro impossible; cases impossible))
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first
      | exact fromFrame (sameAttempts rfl)
      | exact fromFrame (writesNonRunning rfl (by intro impossible; cases impossible))
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact fromFrame (sameAttempts rfl)
  case replaceSilent => exact fromFrame (writesNonRunning rfl (by intro impossible; cases impossible))
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try first
      | exact fromFrame (sameAttempts rfl)
      | exact fromFrame (writesNonRunning rfl (by intro impossible; cases impossible))
      | cases ‹(NativeDrain.Event.fleet _).cutoverIssue = some _›
    case cancelWorkerReservation =>
      cases ‹Option Nat› <;> exact fromFrame (sameAttempts rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
      | exact fromFrame (sameAttempts rfl)
      | exact fromFrame (dutiesFrame (by assumption))
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
      | exact fromFrame (sameAttempts rfl)
      | exact fromFrame (trainFrame ‹NativeFinalization.Step _ _ _ _ _ _›)
  case duties => exact fromFrame (dutiesFrame (by assumption))
  case finalization => exact fromFrame (trainFrame (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact fromFrame (timedNonReady (Audit.originalStep (by assumption)) (fun _ wrong => by cases wrong))
    · exact fromFrame (sameAttempts rfl)
  case creditWrongDelivery =>
    have wrong := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at wrong
  case retireOlder => exact fromFrame (writesNonRunning rfl (by intro impossible; cases impossible))

/-- A fresh running transition consumes an exact pending ticket at the
current issue epoch; a clock, send, retirement or replay cannot forge it. -/
theorem originalTurnHasCurrentTicket (r : Runner Original) {limits : Limits} (n id : Nat) (key : EscalationKey) (role : Role)
    (configured : (r.state n).native.limits = some limits)
    (before : (world (r.state n)).daemon.attempts id ≠ some ⟨key, role, .running⟩)
    (after : (world (r.state (n + 1))).daemon.attempts id = some ⟨key, role, .running⟩) :
    (timed (r.state n)).current key ∧
      ∃ ticket, (timed (r.state n)).starts id = some ticket ∧ ticket.key = key ∧ ticket.role = role := by
  have step := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at step
    have original : r.policy n = Original := by simp [Runner.policy]
    have native : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := step.1
    rw [original] at native
    exact nativeTurn configured native id key role before after
  | some _ =>
    rw [sender] at step
    rw [step.2.1.1] at after
    exact (before after).elim

private def StageOf (key : EscalationKey) (id : SessionId) (label : Option TimedFleet.Event) : Prop :=
  label = some (.start key id) ∨ label = some (.worker key id)

private theorem timedStageHolds {s t : TimedFleet.State} {p e key id}
    (edge : TimedFleet.Step s p e t) (label : StageOf key id (some e)) : s.fleet.hasAdmittedSlot key := by
  rcases label with launched | allocated
  · cases launched
    cases edge
    cases ‹Fleet.Step _ _ _ _›
    exact (by assumption : s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key).2
  · cases allocated
    cases edge
    cases ‹Fleet.Step _ _ _ _›
    exact (by assumption : s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key).2

private theorem nativeStageHolds {s t : RuleRunner.State} {p e key id}
    (edge : RuleRunner.Step Original s p e t) (label : StageOf key id (timedEvent e)) : (fleet s).hasAdmittedSlot key := by
  cases edge <;> try (simp [StageOf, timedEvent, RuleRunner.Event.capturedFleet] at label)
  case fleet => exact timedStageHolds (Audit.originalStep (by assumption)) (by simpa only [StageOf, Option.some.injEq] using label)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedStageHolds (by assumption) (by simpa only [StageOf, Option.some.injEq] using label)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp at label)
      | contradiction
  case parent =>
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact timedStageHolds (by assumption) (by simpa only [StageOf, Option.some.injEq] using label)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp at label)
      | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
      | exact timedStageHolds (by assumption) label
      | simp at label
  case eligibility => simp [RuleRunner.EligibilityVerdict.event] at label
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp at label
  case duties =>
    cases ‹NativeDuties.Event› <;> try simp [NativeDuties.Event.timedEvent] at label
    cases ‹NativeDuties.Duty› <;> simp at label
  case creditWrongDelivery => simp [NativeDuties.Event.timedEvent] at label
  case dropFinalization => simp [NativeDuties.Event.timedEvent] at label

theorem originalStageHasAdmittedSlot (r : Runner Original) (n : Nat) (key : EscalationKey) (id : SessionId)
    (label : Seen r n (.start key id) ∨ Seen r n (.worker key id)) : (fleet (r.state n)).hasAdmittedSlot key := by
  have edge := r.nativeStepAt n _ rfl (by
    intro _ impossible
    unfold Seen at label
    rw [impossible] at label
    rcases label with wrong | wrong <;> cases wrong)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at edge
  exact nativeStageHolds edge label

#print axioms originalStageHasAdmittedSlot

#print axioms originalTurnHasCurrentTicket

end Engine.V7.Proofs.R12b
