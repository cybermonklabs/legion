import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem timedSlots {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (old : s.fleet.slotsAgree) : t.fleet.slotsAgree :=
  Fleet.slotsAgreePreserved (TimedFleet.projectsFleet step) old

private theorem observedSlots {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t)
    (old : s.fleet.slotsAgree) : t.fleet.slotsAgree := by
  cases step <;> exact old

private theorem finalizationSlots {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) (old : f.fleet.slotsAgree) :
    next.fleet.slotsAgree := by
  cases step <;> try exact old
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact old
  · unfold NativeFinalization.recordFleet
    split <;> exact old

private theorem nativeSlots {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (old : s.fleet.fleet.slotsAgree) : t.fleet.fleet.slotsAgree := by
  cases step <;> try exact old
  case fleet => exact timedSlots (Audit.originalStep (by assumption)) old
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedSlots (by assumption) old
    | exact observedSlots (by assumption) old
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact old
    | exact timedSlots (by assumption) old
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, m⟩
    · exact timedSlots m old
    · exact observedSlots m old
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact old
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact old
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact old
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact old
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedSlots (by assumption) old
    | exact old
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact old
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact old
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationSlots accepted old
    · exact old
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact old
    case delivery => contradiction
    case finalized =>
      expose_names
      have stable := finalizationSlots recorded old
      simpa only [Fleet.State.slotsAgree, NativeDuties.openOwed] using stable
  case finalization => exact finalizationSlots (by assumption) old
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedSlots (Audit.originalStep (by assumption)) old
    · exact old
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- The daemon slot list and the fleet's reservations agree throughout an
original booted run, including native wrapper and sender edges. -/
theorem bootedSlotsAgree (r : Runner Original) (boot : Boots r) (n : Nat) :
    (fleet (r.state n)).slotsAgree := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, initialized⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.slotsAgree
    rw [initialized]
    rfl
  | succ n old =>
    cases tag : r.senderEvent n with
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact nativeSlots move old
    | some action =>
      have same := ((r.senderMoveAt n action).mp tag).2.1
      rwa [same]

#print axioms bootedSlotsAgree

end Engine.V7.Contracts.Proofs.R9A
