import Engine.Contracts

namespace Engine.V7.Contracts.FairContinuation

open Engine.V6 TimedFleet

private theorem nativeClock {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    s.now ≤ t.now := by
  cases move <;> try exact Nat.le_refl _
  case base => rw [(TimedFleet.afterBaseClockAndStarts _ _ _).1]; exact Nat.le_refl _
  case tick => exact Nat.le_succ _

private theorem observedClock {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    s.now ≤ t.now := by
  cases move <;> exact Nat.le_refl _

private theorem auditClock {v s p e t} (move : Audit.MoveWith v s p e t) :
    (s : TimedFleet.State).now ≤ t.now := by
  cases move <;> first
  | exact Nat.le_refl _
  | (have proved := nativeClock ‹TimedFleet.Step _ _ _ _›; exact proved)
  | (rw [(TimedFleet.afterBaseClockAndStarts _ _ _).1]; exact Nat.le_refl _)

private theorem admissionClock {v s p e t} (move : AdmissionControls.MoveWith v s p e t) :
    (s : TimedFleet.State).now ≤ t.now := by
  cases move <;> first
  | exact Nat.le_refl _
  | exact nativeClock (by assumption)
  | exact observedClock (by assumption)

private theorem parentClock {v s p e t} (move : ParentCapacityControls.MoveWith v s p e t) :
    (s : TimedFleet.State).now ≤ t.now := by
  cases move <;> first
  | exact Nat.le_refl _
  | exact nativeClock (by assumption)
  | exact observedClock (by assumption)

private theorem gapClock {v s p e t} (move : GapControls.Step v s p e t) :
    (s : GapControls.State).fleet.now ≤ t.fleet.now := by
  cases move <;> first | exact Nat.le_refl _ | exact nativeClock (by assumption)

private theorem finalizationClock {allow z s p e next t}
    (move : NativeFinalization.StepWith allow z s p e next t) :
    (s : TimedFleet.State).now ≤ t.now := by
  cases move <;> try exact Nat.le_refl _
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact Nat.le_refl _
  case record => unfold NativeFinalization.recordFleet; split <;> exact Nat.le_refl _

private theorem dutyClock {d s z p e e' t z'} (move : NativeDuties.Step d s z p e e' t z') :
    (s : TimedFleet.State).now ≤ t.now := by
  cases move <;> try exact Nat.le_refl _
  case delivery => cases ‹NativeDuties.Duty› <;> exact Nat.le_refl _
  case finalized =>
    have recorded := ‹NativeFinalization.Step _ _ _ _ _ _›
    have proved := finalizationClock recorded
    exact proved

/-- Neither the transport lane nor any internal sidecar resets runner time. -/
theorem stepClockMonotone {rules : Rules} {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step rules s p e t) : (timed s).now ≤ (timed t).now := by
  cases move <;> try exact Nat.le_refl _
  case fleet => exact auditClock (by assumption)
  case admission => exact admissionClock (by assumption)
  case parent => exact parentClock (by assumption)
  case gap => exact gapClock (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact Nat.le_refl _
    by_cases reset : rules.fleet = .restartsWorkerProgressOnHeartbeat <;>
      simp [RuleRunner.Rules.afterWorkerClock, reset, NativeTiming.mapDaemon]
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Nat.le_refl _
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact Nat.le_refl _
    case fleet => exact nativeClock (by assumption)
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact Nat.le_refl _
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact Nat.le_refl _ | exact dutyClock (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with changed | ⟨_, same⟩
    · exact finalizationClock changed
    · rw [same]; exact Nat.le_refl _
  case duties => exact dutyClock (by assumption)
  case finalization => exact finalizationClock (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact auditClock (by assumption)
    · exact Nat.le_refl _
  case creditWrongDelivery =>
    have actual := ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    have proved := dutyClock actual
    exact proved

theorem composedClockMonotone {rules : Rules} {s t : RuleRunner.State} {before after p e sender}
    (move : ComposedStep rules s before p e sender t after) : (timed s).now ≤ (timed t).now := by
  cases sender with
  | none => exact stepClockMonotone move.1
  | some action => rw [move.2.1.1]; exact Nat.le_refl _

#print axioms stepClockMonotone
#print axioms composedClockMonotone

end Engine.V7.Contracts.FairContinuation
