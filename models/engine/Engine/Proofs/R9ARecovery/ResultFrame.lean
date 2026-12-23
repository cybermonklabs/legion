import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem putKeepsSome {α : Type} (rows : Table Nat α) (written id : Nat) (value : α)
    (present : rows id ≠ none) : put rows written (some value) id ≠ none := by
  by_cases same : id = written <;> simp [put, same, present]

private theorem timedKeepsResult {s t : TimedFleet.State} {p event}
    (move : TimedFleet.Step s p event t) (id : Nat) (present : s.results id ≠ none) :
    t.results id ≠ none := by
  cases move <;> first
  | exact present
  | rw [afterBaseResults]; exact present
  | exact putKeepsSome _ _ _ _ present

private theorem finalizationKeepsResult {flag s t f next p event}
    (move : NativeFinalization.StepWith flag s f p event t next) (id : Nat) : next.results id = f.results id := by
  cases move <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem intakeKeepsResult {s t f next p event}
    (move : NativeFinalization.Intake s f p event t next) (id : Nat) : next.results id = f.results id := by
  rcases move.effectOrUnchanged with accepted | ⟨_, same⟩
  · exact finalizationKeepsResult accepted id
  · rw [same]

private theorem dutyKeepsResult {s t f g z z' p event}
    (move : NativeDuties.Step s f z p event t g z') (id : Nat) : g.results id = f.results id := by
  cases move <;> try rfl
  case delivery => cases ‹NativeDuties.Duty› <;> rfl
  case finalized =>
    have remembered := finalizationKeepsResult (‹NativeFinalization.Step _ _ _ _ _ _›) id
    exact remembered

private theorem dutyInputKeepsResult {fault s t f g z z' p duty attempt}
    (move : NativeDuties.DutyIntake fault s f z p duty attempt t g z') (id : Nat) : g.results id = f.results id := by
  cases move <;> first | rfl | exact dutyKeepsResult (by assumption) id

private theorem olderKeepsResult (s : TimedFleet.State) (id old : Nat) (a : Attempt)
    (present : s.results id ≠ none) : (NativeTiming.retireOlder s old a).results id ≠ none := by
  simp only [NativeTiming.retireOlder]
  split <;> first | exact present | exact putKeepsSome _ _ _ _ present

private theorem stopKeepsResult (s : TimedFleet.State) (id : Nat) (stop : StopReceipt)
    (present : s.results id ≠ none) : (NativeTiming.applyStop s stop).results id ≠ none := by
  simp only [NativeTiming.applyStop]
  split
  · split
    · simp
    · exact present
  · exact present

private theorem drainKeepsResult {s t f g p event}
    (move : NativeDrain.Step s f p event t g) (id : Nat) (present : f.results id ≠ none) : g.results id ≠ none := by
  cases move <;> first
  | exact present
  | exact timedKeepsResult (by assumption) id present
  | exact putKeepsSome _ _ _ _ present
  | (cases ‹Option Nat› <;> exact present)

private theorem observedKeepsResult {s t : TimedFleet.State} {event}
    (move : AdmissionControls.DispatchObservation s event t) (id : Nat) : t.results id = s.results id := by
  cases move <;> rfl

private theorem nativeKeepsResult {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) (id : Nat) (present : (timed s).results id ≠ none) :
    (timed t).results id ≠ none := by
  cases move <;> try exact present
  case fleet => exact timedKeepsResult (Audit.originalStep (by assumption)) id present
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsResult (by assumption) id present
    | (rw [observedKeepsResult (by assumption) id]; exact present)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact present
    | exact timedKeepsResult (by assumption) id present
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedKeepsResult native id present
    · exact (observedKeepsResult observed id).symm ▸ present
  case acceptReady => exact putKeepsSome _ _ _ _ present
  case recoverReady => exact putKeepsSome _ _ _ _ present
  case expireQueue => exact putKeepsSome _ _ _ _ present
  case applyStop => exact stopKeepsResult _ id _ present
  case retireOlder => exact olderKeepsResult _ id _ _ present
  case drain => exact drainKeepsResult (by assumption) id present
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact present
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact present
  case dutyInput => exact (dutyInputKeepsResult (by assumption) id).symm ▸ present
  case trainInput => exact (intakeKeepsResult (by assumption) id).symm ▸ present
  case duties => exact (dutyKeepsResult (by assumption) id).symm ▸ present
  case finalization => exact (finalizationKeepsResult (by assumption) id).symm ▸ present
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsResult (Audit.originalStep (by assumption)) id present
    · exact present
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- The result of a given issued ticket never becomes absent again. -/
theorem startResultStaysPresent (r : Runner Original) (id n : Nat)
    (present : (timed (r.state n)).results id ≠ none) :
    ∀ m ≥ n, (timed (r.state m)).results id ≠ none := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => simpa only [Nat.add_zero] using present
  | succ k ih =>
    have step := r.valid (n + k)
    cases tag : r.senderEvent (n + k) with
    | none =>
      rw [tag] at step
      have original : r.policy (n + k) = Original := by simp [Runner.policy]
      have raw : RuleRunner.Step (r.policy (n+k)) (r.state (n+k)) (r.owner (n+k))
          (r.event (n+k)) (r.state (n+k+1)) := step.1
      rw [original] at raw
      exact nativeKeepsResult raw id ih
    | some action =>
      have same := ((r.senderMoveAt (n + k) action).mp tag).2.1
      exact (congrArg (fun s : RuleRunner.State => (timed s).results id) same).symm ▸ ih

#print axioms startResultStaysPresent

end Engine.V7.Contracts.Proofs.R9ARecovery
