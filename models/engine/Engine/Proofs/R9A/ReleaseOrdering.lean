import Engine.Proofs.R9A.ReleaseGap

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem timedPolicy {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    t.drainReleaseStarts = s.drainReleaseStarts := by
  cases move <;> try rfl
  unfold TimedFleet.State.afterBase
  split <;> rfl

private theorem observedPolicy {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    t.drainReleaseStarts = s.drainReleaseStarts := by
  cases move <;> rfl

private theorem finalizationPolicy {flag z s p e next t}
    (move : NativeFinalization.StepWith flag z s p e next t) :
    t.drainReleaseStarts = s.drainReleaseStarts := by
  cases move <;> try rfl
  · unfold NativeFinalization.observeOpenFleet; split <;> rfl
  · unfold NativeFinalization.recordFleet; split <;> rfl

private theorem dutyPolicy {d s z p e e' t z'} (move : NativeDuties.Step d s z p e e' t z') :
    t.drainReleaseStarts = s.drainReleaseStarts := by
  cases move <;> try rfl
  case delivery => cases ‹NativeDuties.Duty› <;> rfl
  case finalized =>
    have frame := finalizationPolicy ‹NativeFinalization.Step _ _ _ _ _ _›
    exact frame

private theorem nativePolicy {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    t.fleet.drainReleaseStarts = s.fleet.drainReleaseStarts := by
  cases move <;> try rfl
  case fleet => exact timedPolicy (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedPolicy (by assumption)
    | exact observedPolicy (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedPolicy actual
    · exact observedPolicy observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | rfl | exact timedPolicy (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | rfl | exact timedPolicy (by assumption)
    case cancelWorkerReservation => cases ‹Option Nat› <;> rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | rfl | exact dutyPolicy (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationPolicy actual
    · rfl
  case duties => exact dutyPolicy (by assumption)
  case finalization => exact finalizationPolicy (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedPolicy (Audit.originalStep (by assumption))
    · rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- Boot sets the ordered release gate, and no composed edge changes it. -/
theorem bootKeepsReleaseDrainPolicy (r : Runner Original) (boot : Boots r) (n : Nat) :
    (timed (r.state n)).drainReleaseStarts = true := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.drainReleaseStarts = true
    simp only [empty]
  | succ n prior =>
    cases action : r.senderEvent n with
    | some sent => rw [((r.senderMoveAt n sent).mp action).2.1]; exact prior
    | none =>
      have valid := r.valid n
      rw [action] at valid
      exact (nativePolicy (by simpa only [Runner.policy, ite_self] using valid.1)).trans prior

#print axioms bootKeepsReleaseDrainPolicy

end Engine.V7.Contracts.Proofs.R9A
