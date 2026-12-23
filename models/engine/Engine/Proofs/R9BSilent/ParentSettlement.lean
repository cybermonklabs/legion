import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def Settled (s : V7.State) (key : ParentDutyKey) : Prop :=
  s.decisions key ≠ none ∨ s.cancelledChoices key ≠ none

private def AppliedHasDecision (s : V7.State) (key : ParentDutyKey) : Prop :=
  s.parentEffects key ≠ none → s.decisions key ≠ none

private def KeepsSettlement (s t : V7.State) (key : ParentDutyKey) : Prop :=
  (Settled s key → Settled t key) ∧ (AppliedHasDecision s key → AppliedHasDecision t key)

private theorem engineKeepsSettlement {s t : V7.State} {part label} (move : V7.Step s part label t)
    (asked : ParentDutyKey) : KeepsSettlement s t asked := by
  cases move <;> try exact ⟨id, id⟩
  case commitParentChoice =>
    expose_names
    by_cases same : asked = key
    · exact ⟨fun _ => Or.inl (by simp [put, same]), fun _ _ => by simp [put, same]⟩
    · simpa [KeepsSettlement, Settled, AppliedHasDecision, put, same] using
        (show KeepsSettlement s s asked from ⟨id, id⟩)
  case stopForChild =>
    expose_names
    by_cases same : asked = key
    · exact ⟨fun _ => Or.inl (by simp [State.recordParentStop, put, same]),
        fun _ _ => by simp [State.recordParentStop, put, same]⟩
    · simpa [KeepsSettlement, Settled, AppliedHasDecision, State.recordParentStop, put, same] using
        (show KeepsSettlement s s asked from ⟨id, id⟩)
  case cancelParentChoice =>
    expose_names
    by_cases same : asked = key
    · exact ⟨fun _ => Or.inr (by simp [put, same]), id⟩
    · simpa [KeepsSettlement, Settled, AppliedHasDecision, put, same] using
        (show KeepsSettlement s s asked from ⟨id, id⟩)
  case commitParentEffect =>
    expose_names
    by_cases same : asked = key
    · subst asked
      exact ⟨id, fun _ _ => by rw [decided]; intro bad; cases bad⟩
    · simpa [KeepsSettlement, Settled, AppliedHasDecision, put, same] using
        (show KeepsSettlement s s asked from ⟨id, id⟩)

private theorem fleetKeepsSettlement {s t : Fleet.State} {part label} (move : Fleet.Step s part label t)
    (key : ParentDutyKey) : KeepsSettlement s.engine t.engine key := by
  cases move <;> try exact ⟨id, id⟩
  case engine => exact engineKeepsSettlement (by assumption) key
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact ⟨id, id⟩ | exact engineKeepsSettlement (by assumption) key | contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact ⟨id, id⟩ | exact engineKeepsSettlement (by assumption) key | contradiction

private theorem timedKeepsSettlement {s t : TimedFleet.State} {part label} (move : TimedFleet.Step s part label t)
    (key : ParentDutyKey) : KeepsSettlement s.fleet.engine t.fleet.engine key :=
  fleetKeepsSettlement (TimedFleet.projectsFleet move) key

private theorem finalKeepsSettlement {s t : NativeFinalization.State} {f g p e flag}
    (step : NativeFinalization.StepWith flag s f p e t g) (key : ParentDutyKey) :
    KeepsSettlement f.fleet.engine g.fleet.engine key := by
  cases step <;> try exact ⟨id, id⟩
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact ⟨id, id⟩
  case record => unfold NativeFinalization.recordFleet; split <;> exact ⟨id, id⟩

private theorem dutyKeepsSettlement {s t : NativeDuties.State} {f g z z' p e}
    (step : NativeDuties.Step s f z p e t g z') (key : ParentDutyKey) :
    KeepsSettlement f.fleet.engine g.fleet.engine key := by
  cases step <;> try exact ⟨id, id⟩
  case delivery => cases ‹NativeDuties.Duty› <;> exact ⟨id, id⟩
  case finalized => exact finalKeepsSettlement (by assumption) key

private theorem observedKeepsSettlement {f g : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation f e g) (key : ParentDutyKey) :
    KeepsSettlement f.fleet.engine g.fleet.engine key := by
  cases step <;> exact ⟨id, id⟩

private theorem nativeKeepsSettlement {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (key : ParentDutyKey) :
    KeepsSettlement (fleet s).engine (fleet t).engine key := by
  cases step <;> try exact ⟨id, id⟩
  case fleet => exact timedKeepsSettlement (Audit.originalStep (by assumption)) key
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsSettlement (by assumption) key
    | exact observedKeepsSettlement (by assumption) key
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedKeepsSettlement actual key
    · exact observedKeepsSettlement observed key
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact ⟨id, id⟩
    | exact timedKeepsSettlement (by assumption) key
    | contradiction
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact ⟨id, id⟩
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact ⟨id, id⟩
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _ _› <;> try first | exact ⟨id, id⟩ | exact timedKeepsSettlement (by assumption) key
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact ⟨id, id⟩
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact ⟨id, id⟩ | exact dutyKeepsSettlement (by assumption) key
  case duties => exact dutyKeepsSettlement (by assumption) key
  case finalization => exact finalKeepsSettlement (by assumption) key
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalKeepsSettlement actual key
    · rw [same]; exact ⟨id, id⟩
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsSettlement (Audit.originalStep (by assumption)) key
    · exact ⟨id, id⟩
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem settlementAtNext (r : Runner Original) (n : Nat) (key : ParentDutyKey) :
    KeepsSettlement (fleet (r.state n)).engine (fleet (r.state (n+1))).engine key := by
  have actual := r.valid n
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact ⟨id, id⟩
  | none =>
    rw [sender] at actual
    exact nativeKeepsSettlement (by simpa only [Runner.policy, ite_self] using actual.1) key

/-- The exact parent choice stays settled after either a decision or a cancellation. -/
theorem parentChoiceSettlementPersists (r : Runner Original) (n m : Nat) (key : ParentDutyKey)
    (past : n ≤ m)
    (settled : (fleet (r.state n)).engine.decisions key ≠ none ∨
      (fleet (r.state n)).engine.cancelledChoices key ≠ none) :
    (fleet (r.state m)).engine.decisions key ≠ none ∨ (fleet (r.state m)).engine.cancelledChoices key ≠ none := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le past
  induction k with
  | zero => exact settled
  | succ k prior => exact (settlementAtNext r (n+k) key).1 prior

/-- A recorded parent effect already has a decision for this same key. -/
theorem appliedParentChoiceHasDecision (r : Runner Original) (boot : Boots r) (n : Nat) (key : ParentDutyKey) :
    (fleet (r.state n)).engine.parentEffects key ≠ none → (fleet (r.state n)).engine.decisions key ≠ none := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, init⟩, _⟩ := boot
    intro effect
    exact (effect (by change (r.state 0).fleet.fleet.engine.parentEffects key = none; rw [init])).elim
  | succ n prior => exact (settlementAtNext r n key).2 prior

#print axioms parentChoiceSettlementPersists
#print axioms appliedParentChoiceHasDecision

end Engine.V7.Contracts.Proofs.R9BSilent
