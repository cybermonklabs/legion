import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6
open TimedFleet

private def Bounded (s : TimedFleet.State) : Prop := s.fleet.occupied.length ≤ s.fleet.engine.capacity

private theorem admissionBounded {s t : Admission.State} {p e} (admission : Admission.Step s p e t)
    (before : s.occupied.length ≤ s.capacity) : t.occupied.length ≤ t.capacity := by
  cases admission <;> first
  | exact before
  | exact Nat.succ_le_of_lt (by assumption)
  | exact Nat.le_trans (List.length_filter_le _ _) before

private theorem timedBounded {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (before : Bounded s) : Bounded t :=
  admissionBounded (Fleet.stepProjectsAdmission (TimedFleet.projectsFleet step)) before

private theorem observedBounded {s t : TimedFleet.State} {e}
    (observation : AdmissionControls.DispatchObservation s e t) (before : Bounded s) : Bounded t := by
  cases observation <;> exact before

private theorem originalCapacityStep {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (before : Bounded s.fleet) : Bounded t.fleet := by
  cases step <;> try exact before
  case fleet => exact timedBounded (Audit.originalStep (by assumption)) before
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedBounded (by assumption) before
    | exact observedBounded (by assumption) before
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact before
    | exact timedBounded (by assumption) before
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedBounded native before
    · exact observedBounded observed before
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact before
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact before
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | exact before | exact timedBounded (by assumption) before
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact before
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact before
  case trainInput =>
    have move := ‹NativeFinalization.Intake _ _ _ _ _ _›
    rcases move.effectOrUnchanged with effect | ⟨_, rfl⟩
    · cases effect <;> try exact before
      case observeOpen =>
        unfold NativeFinalization.observeOpenFleet
        split <;> exact before
      case record =>
        unfold NativeFinalization.recordFleet
        split <;> exact before
    · exact before
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact before
    case delivery => cases ‹NativeDuties.Duty› <;> exact before
    case finalized =>
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      unfold NativeFinalization.recordFleet
      split <;> exact before
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact before
    case observeOpen =>
      unfold NativeFinalization.observeOpenFleet
      split <;> exact before
    case record =>
      unfold NativeFinalization.recordFleet
      split <;> exact before
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedBounded (Audit.originalStep (by assumption)) before
    · exact before
  case creditWrongDelivery =>
    have fault := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

theorem originalCapacity (r : Runner Original) (boot : Boots r) :
    ∀ n, (fleet (r.state n)).occupied.length ≤ (fleet (r.state n)).engine.capacity := by
  intro n
  induction n with
  | zero =>
    obtain ⟨capacity, _, _, empty⟩ := boot.1
    change Bounded (r.state 0).fleet
    rw [empty]
    exact Nat.zero_le capacity
  | succ n bounded =>
    have valid := r.valid n
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at valid
      have original : r.policy n = Original := by simp [Runner.policy]
      have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
      rw [original] at move
      exact originalCapacityStep move bounded
    | some action =>
      rw [tag] at valid
      rw [valid.2.1.1]
      exact bounded

/-- An original grant answer checks the exact basis, status, managed label,
and latest published eligibility at the same Dispatch edge. -/
theorem committedGrantChecksCurrentBasis {s : Admission.State} {res : Admission.Reservation} {g : V3.Grant}
    (committed : (s.answer res).1 = .committed g) :
    ∃ x, s.world.dispatch.issues res.key.issue = some x ∧ x.row.basis = res.basis ∧
      x.row.status = .todo ∧ x.row.managed = true ∧ s.eligibility res.key.issue = some ⟨x.row.basis, true⟩ := by
  cases found : s.world.dispatch.issues res.key.issue with
  | none => simp [Admission.State.answer, found] at committed
  | some x =>
    by_cases verdict : s.eligibility res.key.issue = some ⟨x.row.basis, true⟩
    · simp only [Admission.State.answer, found, verdict, ite_true] at committed
      cases grant : V3.grantAdmission x.row res.basis true with
      | none => simp [grant] at committed
      | some val =>
        have guard : x.row.basis = res.basis ∧ x.row.status = .todo ∧ x.row.managed = true ∧ true = true := by
          unfold V3.grantAdmission at grant
          split at grant
          · assumption
          · cases grant
        exact ⟨x, rfl, guard.1, guard.2.1, guard.2.2.1, verdict⟩
    · simp [Admission.State.answer, found, verdict] at committed

#print axioms committedGrantChecksCurrentBasis
#print axioms originalCapacity

end Engine.V7.Contracts.Proofs.R12a2
