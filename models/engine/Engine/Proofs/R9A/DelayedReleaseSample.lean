import Engine.Proofs.R9A.ReleaseService
import Engine.Proofs.FairContinuation.ClockFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

theorem firstAtOrAfter {p : Nat → Prop} (first bound : Nat) :
    (∃ last, first ≤ last ∧ last ≤ bound ∧ p last) →
    ∃ m ≥ first, p m ∧ ∀ k, first ≤ k → k < m → ¬ p k := by
  classical
  induction bound with
  | zero =>
    rintro ⟨last, lower, upper, selected⟩
    exact ⟨last, lower, selected, fun k _ prior => (by omega : False).elim⟩
  | succ n ih =>
    intro existsBefore
    by_cases earlier : ∃ k, first ≤ k ∧ k ≤ n ∧ p k
    · exact ih earlier
    · obtain ⟨k, lower, upper, selected⟩ := existsBefore
      exact ⟨k, lower, selected, fun m low high actual => earlier ⟨m, low, by omega, actual⟩⟩

private theorem releaseClockNeverBack (r : Runner Original) (n m : Nat) (later : n ≤ m) :
    (timed (r.state n)).now ≤ (timed (r.state m)).now := by
  obtain ⟨distance, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction distance with
  | zero => exact Nat.le_refl _
  | succ d ih => exact Nat.le_trans ih (FairContinuation.composedClockMonotone (r.valid (n+d)))

/-- Joint launch availability is not needed to reach the first open cut at
or after the retry deadline, or to clear the debt before such a cut. -/
theorem firstDueReleaseSample (r : Runner Original) (boot : Boots r) (fair : Temporal r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (start due : Nat) (clears : Nat → Prop) :
    (∃ n ≥ start, clears n ∧ ∀ k, start ≤ k → k < n →
      ¬ (due ≤ (timed (r.state k)).now ∧ (fleet (r.state k)).startsOpen)) ∨
    ∃ n ≥ start, ∃ episode, due ≤ (timed (r.state n)).now ∧
      (fleet (r.state n)).release = .ready episode ∧ ∀ k, start ≤ k → k < n →
        ¬ (due ≤ (timed (r.state k)).now ∧ (fleet (r.state k)).startsOpen) := by
  let eligible k := due ≤ (timed (r.state k)).now ∧ (fleet (r.state k)).startsOpen
  obtain ⟨d, after, deadline⟩ := fair.2.2.2.1 start due
  obtain ⟨m, later, opened⟩ := releaseOffersOpenSample r boot fair configured d
  have dueAtM := Nat.le_trans deadline (releaseClockNeverBack r d m later)
  obtain ⟨n, since, first, minimal⟩ := firstAtOrAfter (p := fun k => clears k ∨ eligible k)
    start m ⟨m, Nat.le_trans after later, Nat.le_refl _, Or.inr ⟨dueAtM, opened⟩⟩
  have noEarlier : ∀ k, start ≤ k → k < n → ¬ eligible k :=
    fun k lower prior e => minimal k lower prior (Or.inr e)
  rcases first with clear | ⟨deadline, episode, ready⟩
  · exact Or.inl ⟨n, since, clear, noEarlier⟩
  · exact Or.inr ⟨n, since, episode, deadline, ready, noEarlier⟩

#print axioms firstAtOrAfter
#print axioms firstDueReleaseSample

end Engine.V7.Contracts.Proofs.R9A
