import Engine.Proofs.R9BDrain.AbortSeries
import Engine.Proofs.R9BSilent.Continuation

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

private theorem cutoverServiceImpliesSurvivingCoverage (r : Runner Original)
    (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (drains : ∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key)
    (boot : Boots r) : SurvivingFenceCoverage r := by
  intro fence old key res target fenced current held belongs committed stays noExit
  have phase := R9ADelivery.fenceStartsExactDrain r (config fence) fenced
  have next := R9.currentAdmittedReservationStays r boot fence key res current belongs held committed
  obtain ⟨_, _, _, _, _, _, _, _, _, _, m, after, _, result⟩ := drains (fence+1) key
    (stays _ (Nat.le_refl _)) ⟨res, next.1, belongs, next.2⟩ .a2 target phase
  apply False.elim
  rcases result with ⟨abort, actual, _⟩ | ⟨_, ⟨row, found, _, ended⟩, _⟩
  · apply noExit m after
    cases abort with
    | false =>
      rcases actual.2.1 with native | ⟨bound, attached⟩
      · exact Or.inl ⟨_, _, native⟩
      · exact Or.inr (Or.inr ⟨bound, Or.inl ⟨_, _, attached⟩⟩)
    | true =>
      rcases actual.2.1 with native | ⟨bound, attached⟩
      · exact Or.inr (Or.inl ⟨_, native⟩)
      · exact Or.inr (Or.inr ⟨bound, Or.inr ⟨_, attached⟩⟩)
  · obtain ⟨live, same, _, active⟩ := stays (m+1) (by omega)
    have sameRow := Option.some.inj (found.symm.trans same)
    subst live
    rcases ended with ⟨stopped, _⟩ | ⟨closed, _⟩ <;> unfold Issue.active at active
    · rw [stopped] at active
      rcases active with h | h | h | h <;> cases h
    · rw [closed] at active
      rcases active with h | h | h | h <;> cases h

/-- The silent replacement lane needs only the admitted-drain service.
Carry, terminal accounting and all restored generations are proved from the
same actual transitions; no separate restoration premise is supplied. -/
theorem silentFenceContinuationOfAdmittedService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r)
    (drains : ∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key) :
    R9BSilent.SilentFenceContinuation r := by
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  have config (j : Nat) : (r.state j).native.limits = some input.limits :=
    (r.configurationIsImmutable j).trans initial
  intro m id owed old target fenced current admitted stored survives
  exact silentNativeFenceRecovers r input boot service input.limits config
    (cutoverServiceImpliesSurvivingCoverage r input.limits config drains boot)
    m old id owed target fenced current admitted stored survives

#print axioms silentFenceContinuationOfAdmittedService

end Engine.V7.Contracts.Proofs.R9BDrain
