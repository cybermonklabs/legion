import Engine.Contracts

namespace Engine.V7.Contracts.FairContinuation

/-- Each entry uses the sample of its potential arrival as its identity.
A paired response can share the entry while either arm has no arrival. -/
def sampleScript (entries : Nat → Option Input) (takes : Nat → Bool) (limits : Limits) : InputTrace where
  script := entries
  arrival n := if takes n && (entries n).isSome then some n else none
  limits := limits

@[simp] theorem atSampleScript (entries : Nat → Option Input) (takes : Nat → Bool) (limits : Limits) (n : Nat) :
    (sampleScript entries takes limits).at n = if takes n then entries n else none := by
  cases taken : takes n <;> cases entry : entries n <;> simp [InputTrace.at, sampleScript, taken, entry]

private theorem sampleIndex {entries : Nat → Option Input} {takes : Nat → Bool} {limits : Limits} {n j : Nat}
    (arrived : (sampleScript entries takes limits).arrival n = some j) :
    j = n ∧ takes n = true ∧ (entries n).isSome = true := by
  change (if takes n && (entries n).isSome then some n else none) = some j at arrived
  split at arrived
  · rename_i accepted
    have enables : takes n = true ∧ (entries n).isSome = true := by
      cases want : takes n <;> cases found : (entries n).isSome <;> simp [want, found] at accepted ⊢
    exact ⟨(Option.some.inj arrived).symm, enables⟩
  · cases arrived

theorem sampleScriptDelivers {entries : Nat → Option Input} {takes : Nat → Bool} {limits : Limits}
    (mandatory : ∀ n entry, entries n = some entry → ¬ ResponseInput entry → takes n = true) :
    ∀ index entry, (sampleScript entries takes limits).script index = some entry → ¬ ResponseInput entry →
      ∃ n, (sampleScript entries takes limits).arrival n = some index := by
  intro index entry listed input
  change entries index = some entry at listed
  refine ⟨index, ?_⟩
  change (if takes index && (entries index).isSome then some index else none) = some index
  rw [mandatory index entry listed input, listed] <;> rfl

theorem sampleScriptListed {entries : Nat → Option Input} {takes : Nat → Bool} {limits : Limits} :
    ∀ n j, (sampleScript entries takes limits).arrival n = some j →
      (sampleScript entries takes limits).script j ≠ none := by
  intro n j arrived
  obtain ⟨same, _, available⟩ := sampleIndex arrived
  subst j
  intro missing
  change entries n = none at missing
  rw [missing] at available
  cases available

theorem sampleScriptOrdered {entries : Nat → Option Input} {takes : Nat → Bool} {limits : Limits} :
    ∀ n m i j, n < m → (sampleScript entries takes limits).arrival n = some i →
      (sampleScript entries takes limits).arrival m = some j → i < j := by
  intro n m i j prior atN atM
  rw [(sampleIndex atN).1, (sampleIndex atM).1]
  exact prior

theorem sampleScriptMatches {entries : Nat → Option Input} {good bad : Nat → Bool} {limits : Limits}
    {cut : Nat} {temporal : Bool} (pre : ∀ n ≤ cut, good n = bad n)
    (mandatory : ∀ n entry, entries n = some entry → ¬ ResponseInput entry → good n = bad n) :
    MatchedArrivals (sampleScript entries good limits) (sampleScript entries bad limits) cut temporal := by
  refine ⟨rfl, rfl, ?_, ?_⟩
  · intro n early
    simp only [sampleScript, pre n early]
  · intro _ n index entry listed required
    change entries index = some entry at listed
    constructor
    · intro a
      obtain ⟨same, _, _⟩ := sampleIndex a
      subst index
      simpa only [sampleScript, mandatory n entry listed required] using a
    · intro a
      obtain ⟨same, _, _⟩ := sampleIndex a
      subst index
      simpa only [sampleScript, mandatory n entry listed required] using a

#print axioms sampleScript
#print axioms atSampleScript
#print axioms sampleScriptDelivers
#print axioms sampleScriptListed
#print axioms sampleScriptOrdered
#print axioms sampleScriptMatches

end Engine.V7.Contracts.FairContinuation
