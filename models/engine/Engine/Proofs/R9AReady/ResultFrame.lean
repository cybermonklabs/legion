import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

private def KeepsResult (s t : TimedFleet.State) : Prop :=
  ∀ id, s.results id ≠ none → t.results id ≠ none

private theorem sameResults {s t : TimedFleet.State} (same : t.results = s.results) : KeepsResult s t :=
  fun id known => by rwa [same]

private theorem updatingResult {s t : TimedFleet.State} {id : SessionId} {result : StartResult}
    (writes : t.results = put s.results id (some result)) : KeepsResult s t := by
  intro j known
  rw [writes]
  by_cases selected : j = id
  · subst j
    simp [put]
  · simpa [put, selected] using known

private theorem timedResults {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) : KeepsResult s t := by
  cases step <;> first | exact sameResults rfl | exact updatingResult rfl | exact sameResults (TimedFleet.afterBaseResults _ _ _)

private theorem observeResults {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    KeepsResult s t := by cases step <;> exact sameResults rfl

private theorem finalizationResults {flag s t f next p event}
    (step : NativeFinalization.StepWith flag s f p event t next) : KeepsResult f next := by
  cases step <;> try exact sameResults rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact sameResults rfl
  · unfold NativeFinalization.recordFleet
    split <;> exact sameResults rfl

private theorem nativeResults {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    KeepsResult s.fleet t.fleet := by
  cases step <;> try exact sameResults rfl
  case fleet => exact timedResults (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedResults (by assumption)
    | exact observeResults (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact sameResults rfl
    | exact timedResults (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedResults actual
    · exact observeResults observed
  case acceptReady => exact updatingResult rfl
  case recoverReady => exact updatingResult rfl
  case applyStop =>
    intro id known
    expose_names
    change (NativeTiming.applyStop s.fleet (Original.stopFromView s stop)).results id ≠ none
    unfold NativeTiming.applyStop
    dsimp only
    split <;> try exact known
    split <;> first | exact known | simp
  case expireQueue => exact updatingResult rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact sameResults rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact sameResults rfl
  case drain => cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact sameResults rfl
    | exact updatingResult rfl
    | exact timedResults (by assumption)
    | (expose_names; cases successor <;> exact sameResults rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact sameResults rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact sameResults rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationResults actual
    · exact sameResults rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameResults rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have kept := finalizationResults recorded
      exact kept
  case finalization => exact finalizationResults (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedResults (Audit.originalStep (by assumption))
    · exact sameResults rfl
  case retireOlder =>
    change KeepsResult _ (NativeTiming.retireOlder _ _ _)
    unfold NativeTiming.retireOlder
    split <;> first | exact sameResults rfl | exact updatingResult rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem resultAt (r : Runner Original) (n : Nat) : KeepsResult (timed (r.state n)) (timed (r.state (n+1))) := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact sameResults rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeResults (by simpa only [Runner.policy, ite_self] using valid.1)

/-- A settled first-turn result cannot return to the unanswered state. -/
theorem resultRemainsRecorded (r : Runner Original) (n id : Nat) (recorded : (timed (r.state n)).results id ≠ none) :
    ∀ m ≥ n, (timed (r.state m)).results id ≠ none := by
  intro m after
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction offset with
  | zero => exact recorded
  | succ offset previous => exact resultAt r (n + offset) id previous

#print axioms resultRemainsRecorded

end Engine.V7.Contracts.Proofs.R9AReady
