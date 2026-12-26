/-
Two uses of `wp_slice_for_range`, to show that it can be used and that its two ways out say
something: a loop that counts its steps, and a loop that returns at its first element.
-/
module

public import CipherProof.Proof.SliceRange

@[expose] public section

noncomputable section

namespace CipherProof.Controls

open Perennial Perennial.CipherBridge
open Iris Iris.BI Iris.ProgramLogic Iris.Std

section controls
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [GoSemanticsFunctions] [preSem : go.PreSemantics]

/-- `n++`, for each element. -/
def countBody (n : Loc) : GoFunc :=
  func.mk BAnon "i" (Lam "v"
    gl(do: (#n <-[go.uint64] (![go.uint64] #n) +⟨go.uint64⟩ #(W64 1))))

/-- Three elements, three steps: the counter ends at exactly 3, and the slice comes back. -/
theorem count_three (sl : GoSlice) (dq : DFrac) (a b c : w64) (n : Loc) (Φ : val → IProp GF) :
    ⊢ (sl ↦*{dq} [a, b, c] : IProp GF) -∗ n ↦ (W64 0) -∗
      (n ↦ (W64 3) -∗ (sl ↦*{dq} [a, b, c] : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val (slice.forRange go.uint64)) (Val #sl)) (Val #(countBody n))) {{ Φ }} := by
  refine wp_slice_for_range sl [a, b, c] dq (fun k => iprop(n ↦ (W64 (k : Int)))) (#(countBody n)) Φ
    (isPanic_intoVal _) (fun j v hj hv => ?_)
  have hlt : (sint.Z j).toNat < 3 := by
    have := (List.getElem?_eq_some_iff.mp hv).1
    simpa using this
  have hs : W64 (((sint.Z j).toNat : Nat) : Int) + W64 1 = W64 (((sint.Z j).toNat + 1 : Nat) : Int) := by
    word
  unfold countBody
  iintro Hn
  wp_auto
  simp only [sliceStepPost]
  ileft
  isplitr
  · ipureintro
    exact Or.inl trivial
  rw [← hs]
  iexact Hn

/-- `return v`, at the first element. -/
def returnBody : GoFunc := func.mk BAnon "i" (Lam "v" gl(return: "v"))

/-- The loop returns its first element, and the caller still has its slice. -/
theorem return_first (sl : GoSlice) (dq : DFrac) (a b c : w64) (Φ : val → IProp GF) :
    ⊢ (sl ↦*{dq} [a, b, c] : IProp GF) -∗
      ((sl ↦*{dq} [a, b, c] : IProp GF) -∗ Φ (returnVal #a)) -∗
      WP (App (App (Val (slice.forRange go.uint64)) (Val #sl)) (Val #returnBody)) {{ Φ }} := by
  iintro Hsl HΦ
  iapply (wp_slice_for_range sl [a, b, c] dq
    (fun k => iprop(⌜k = 0⌝ ∗ ((sl ↦*{dq} [a, b, c] : IProp GF) -∗ Φ (returnVal #a)))) (#returnBody) Φ
    (isPanic_intoVal _) (fun j v hj hv => ?step)) $$ Hsl [HΦ]
  case step =>
    iintro ⟨%h0, HΦ⟩
    rw [h0] at hv
    obtain rfl : a = v := by simpa using hv
    unfold returnBody
    wp_auto
    simp only [sliceStepPost]
    iright
    iright
    iexists #a
    isplitr
    · ipureintro
      rfl
    iexact HΦ
  · isplitr
    · ipureintro
      rfl
    iexact HΦ
  · iintro ⟨%h, _⟩ _
    simp at h

end controls

end CipherProof.Controls

