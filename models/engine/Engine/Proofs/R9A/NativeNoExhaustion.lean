import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev exhausted (s : TimedFleet.State) := s.fleet.engine.world.daemon.exhausted

private theorem fleetExhaustionFrame {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    t.engine.world.daemon.exhausted = s.engine.world.daemon.exhausted := by
  cases move <;> try rfl
  case engine => exact (Engine.V7.noControllerObligation (by assumption)).1
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | rfl | contradiction | skip
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try rfl
      split <;> try rfl
      split <;> rfl
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | rfl
    | contradiction
    | exact everyWriteUsesFactOwner (by assumption) .replacementNotice (by decide : Part.dispatch ≠ .daemon)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | rfl
    | contradiction
    | exact everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) .replacementNotice
        (by decide : Part.dispatch ≠ .daemon)

private theorem timedExhaustionFrame {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) : exhausted t = exhausted s :=
  fleetExhaustionFrame (TimedFleet.projectsFleet move)

private theorem observedExhaustionFrame {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) : exhausted t = exhausted s := by cases move <;> rfl

private theorem finalizationExhaustionFrame {flag s t f next p e}
    (step : NativeFinalization.StepWith flag s f p e t next) : exhausted next = exhausted f := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet; split <;> rfl
  · unfold NativeFinalization.recordFleet; split <;> rfl

private theorem nativeExhaustionFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    exhausted t.fleet = exhausted s.fleet := by
  cases move <;> try rfl
  case fleet => exact timedExhaustionFrame (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedExhaustionFrame (by assumption)
    | exact observedExhaustionFrame (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | rfl | exact timedExhaustionFrame (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedExhaustionFrame actual
    · exact observedExhaustionFrame observed
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | rfl
    | exact timedExhaustionFrame (by assumption)
    | contradiction
    | (expose_names; cases successor <;> rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationExhaustionFrame actual
    · rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have frame := finalizationExhaustionFrame recorded
      exact frame
  case finalization => exact finalizationExhaustionFrame (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedExhaustionFrame (Audit.originalStep (by assumption))
    · rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

/-- Native worker-budget exhaustion is not the legacy controller notice. -/
theorem runsNotExhausted (r : Runner Original) (boot : Boots r) (n : Nat) : (world (r.state n)).daemon.exhausted = [] := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.engine.world.daemon.exhausted = []
    rw [blank]
  | succ n old =>
    cases tag : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp tag).2.1]
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      exact (nativeExhaustionFrame (by simpa only [Runner.policy, ite_self] using valid.1)).trans old

#print axioms runsNotExhausted

end Engine.V7.Contracts.Proofs.R9A
