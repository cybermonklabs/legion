import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def KeepsOwed (f g : TimedFleet.State) : Prop :=
  ∀ id d, f.fleet.engine.owed id = some d → g.fleet.engine.owed id = some d

private theorem fleetOwed {f g : Fleet.State} {p e} (step : Fleet.Step f p e g) :
    ∀ id d, f.engine.owed id = some d → g.engine.owed id = some d := by
  intro id d prior
  cases step <;> first | exact prior | exact Engine.V7.Step.parentOwedSticks (by assumption) prior
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact prior
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact prior
      split <;> try exact prior
      split <;> exact prior
    all_goals contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;>
      first | exact prior | exact Engine.V7.Step.parentOwedSticks (by assumption) prior | contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;>
      first | exact prior | exact Engine.V7.Step.parentOwedSticks (by assumption) prior | contradiction

private theorem timeOwed {f g : TimedFleet.State} {p e} (step : TimedFleet.Step f p e g) : KeepsOwed f g :=
  fleetOwed (TimedFleet.projectsFleet step)

private theorem finalOwed {s t : NativeFinalization.State} {f g p e flag}
    (step : NativeFinalization.StepWith flag s f p e t g) : KeepsOwed f g := by
  intro id d prior
  cases step <;> try exact prior
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact prior
  case record => unfold NativeFinalization.recordFleet; split <;> exact prior

private theorem nativeOwed {s t : NativeDuties.State} {f g z z' p e}
    (step : NativeDuties.Step s f z p e t g z') : KeepsOwed f g := by
  intro id d prior
  cases step <;> try exact prior
  case delivery => cases ‹NativeDuties.Duty› <;> exact prior
  case finalized =>
    expose_names
    exact finalOwed recorded id d prior

private theorem observedOwed {f g : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation f e g) : KeepsOwed f g := by
  intro id d prior
  cases step <;> exact prior

private theorem composedOwed {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : KeepsOwed s.fleet t.fleet := by
  intro id d prior
  cases step <;> try exact prior
  case fleet => exact timeOwed (Audit.originalStep (by assumption)) id d prior
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timeOwed (by assumption) id d prior
    | exact observedOwed (by assumption) id d prior
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timeOwed actual id d prior
    · exact observedOwed observed id d prior
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact prior | exact timeOwed (by assumption) id d prior | contradiction
  case acceptReady => unfold NativeTiming.acceptReady; split <;> exact prior
  case recoverReady => unfold NativeTiming.acceptReady; split <;> exact prior
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact prior
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact prior
  case drain => cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | exact prior | exact timeOwed (by assumption) id d prior
  case dutyInput => cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
    first | exact prior | exact nativeOwed (by assumption) id d prior
  case duties => exact nativeOwed (by assumption) id d prior
  case finalization => exact finalOwed (by assumption) id d prior
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalOwed actual id d prior
    · rw [same]; exact prior
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timeOwed (Audit.originalStep (by assumption)) id d prior
    · exact prior
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem parentRowAtNext (r : Runner Original) (n : Nat) (id : ParentDutyKey) (d : ParentDuty)
    (prior : (fleet (r.state n)).engine.owed id = some d) :
    (fleet (r.state (n + 1))).engine.owed id = some d := by
  have valid := r.valid n
  cases found : r.senderEvent n with
  | none =>
    rw [found] at valid
    exact composedOwed (by simpa only [Runner.policy, ite_self] using valid.1) id d prior
  | some action => rw [((r.senderMoveAt n action).mp found).2.1]; exact prior

/-- The parent duty source survives settlement, replay, and replacement.
The original clock is read from that exact row, not the current time. -/
theorem parentDutyClockPersists (r : Runner Original) (n m : Nat) (key : EscalationKey) (id : ParentDutyKey)
    (opened : DutyOpen (r.state n) key (.parent id)) (later : n ≤ m) :
    DutyClock (r.state m) (.parent id) = DutyClock (r.state n) (.parent id) := by
  obtain ⟨_, _, ⟨record, present⟩, _, _⟩ := opened
  have stable (k : Nat) : (fleet (r.state (n + k))).engine.owed id = some record := by
    induction k with
    | zero => exact present
    | succ k prior => exact parentRowAtNext r (n + k) id record prior
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  change ((fleet (r.state (n + k))).engine.owed id).map _ = ((fleet (r.state n)).engine.owed id).map _
  rw [stable k, present]

#print axioms parentDutyClockPersists

end Engine.V7.Contracts.Proofs.R9ADelivery
