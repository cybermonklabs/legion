import Lean.Elab.Tactic.Omega

namespace Engine.V7.Contracts.FairContinuation

universe u v

/-- A total index space can contain holes; coverage, not uniqueness of codes,
is what the scheduler needs. -/
structure Enumeration (α : Type u) where
  get : Nat → Option α
  covers : ∀ a, ∃ n, get n = some a

namespace Enumeration

private def pairCode (a b : Nat) : Nat := (a + b) * (a + b) + a

private theorem codeBeforeNextSquare (a b : Nat) :
    pairCode a b < (a + b + 1) * (a + b + 1) := by
  unfold pairCode
  simp only [Nat.add_mul, Nat.mul_add, Nat.one_mul, Nat.mul_one]
  omega

private theorem pairsInjective {a b c d : Nat} (same : pairCode a b = pairCode c d) :
    a = c ∧ b = d := by
  have notEarlier : ¬ a + b < c + d := by
    intro earlier
    have order : (a + b + 1) * (a + b + 1) ≤ (c + d) * (c + d) :=
      Nat.mul_le_mul (by omega) (by omega)
    have near := codeBeforeNextSquare a b
    unfold pairCode at same near
    omega
  have notLater : ¬ c + d < a + b := by
    intro earlier
    have order : (c + d + 1) * (c + d + 1) ≤ (a + b) * (a + b) :=
      Nat.mul_le_mul (by omega) (by omega)
    have near := codeBeforeNextSquare c d
    unfold pairCode at same near
    omega
  have totals : a + b = c + d := by omega
  unfold pairCode at same
  rw [totals] at same
  omega

noncomputable def pairs : Enumeration (Nat × Nat) where
  get n := by
    classical
    exact if h : ∃ p : Nat × Nat, pairCode p.1 p.2 = n then some (Classical.choose h) else none
  covers p := by
    classical
    refine ⟨pairCode p.1 p.2, ?_⟩
    have existsPair : ∃ q : Nat × Nat, pairCode q.1 q.2 = pairCode p.1 p.2 := ⟨p, rfl⟩
    simp only [dite_eq_left existsPair]
    have chosen := pairsInjective (Classical.choose_spec existsPair)
    exact congrArg some (Prod.ext chosen.1 chosen.2)

def naturals : Enumeration Nat := ⟨some, fun n => ⟨n, rfl⟩⟩

def map {α : Type u} {β : Type v} (source : Enumeration α) (f : α → β)
    (surj : ∀ b, ∃ a, f a = b) : Enumeration β where
  get n := (source.get n).map f
  covers b := by
    obtain ⟨a, rfl⟩ := surj b
    obtain ⟨n, found⟩ := source.covers a
    exact ⟨n, by rw [found]; rfl⟩

noncomputable def prod {α : Type u} {β : Type v} (a : Enumeration α) (b : Enumeration β) :
    Enumeration (α × β) where
  get n := (pairs.get n).bind fun ij => (a.get ij.1).bind fun x => (b.get ij.2).map fun y => (x, y)
  covers p := by
    obtain ⟨i, left⟩ := a.covers p.1
    obtain ⟨j, right⟩ := b.covers p.2
    obtain ⟨n, paired⟩ := pairs.covers (i, j)
    refine ⟨n, ?_⟩
    rw [paired]
    change (a.get i).bind (fun x => (b.get j).map fun y => (x, y)) = some p
    rw [left, right]
    cases p
    rfl

def sum {α : Type u} {β : Type v} (a : Enumeration α) (b : Enumeration β) : Enumeration (Sum α β) where
  get n := if n % 2 = 0 then (a.get (n / 2)).map Sum.inl else (b.get (n / 2)).map Sum.inr
  covers p := by
    cases p with
    | inl x =>
      obtain ⟨n, found⟩ := a.covers x
      refine ⟨2 * n, ?_⟩
      have even : (2 * n) % 2 = 0 := by omega
      have divided : (2 * n) / 2 = n := by omega
      rw [ite_eq_left even, divided, found]
      rfl
    | inr y =>
      obtain ⟨n, found⟩ := b.covers y
      refine ⟨2 * n + 1, ?_⟩
      have odd : (2 * n + 1) % 2 ≠ 0 := by omega
      have divided : (2 * n + 1) / 2 = n := by omega
      rw [ite_eq_right odd, divided, found]
      rfl

#print axioms pairs
#print axioms prod
#print axioms sum

end Enumeration
end Engine.V7.Contracts.FairContinuation
