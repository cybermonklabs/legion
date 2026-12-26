/-
The rule for `for i, v := range s` over a slice, which Perennial does not have. `compile` ranges over
the rows of a revision this way. Nothing here is about Cipher.
-/

module

public import CipherProof.Proof.Bridge

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section slice
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [GoSemanticsFunctions] [preSem : go.PreSemantics]
variable {s : Stuckness} {E : CoPset}
variable {V : Type} [ZeroVal V] [TypedPointsto (GF := GF) V]

/--
What one run of a range body answers: it falls through or continues, carrying the invariant on;
or it breaks or returns, and then the caller's postcondition has to hold.

On a break or a return the slice goes back to the caller: the rule holds it across the loop, so
each of those two branches is handed it. That is how an early return out of the loop still
leaves the caller its slice.
-/
def sliceStepPost (sl : GoSlice) (dq : DFrac) (vs : List V) (P : IProp GF) (Φ : val → IProp GF)
    (r : val) : IProp GF :=
  iprop((⌜r = executeVal ∨ r = continueVal⌝ ∗ P) ∨
    (⌜r = breakVal⌝ ∗ ((sl ↦*{dq} vs : IProp GF) -∗ Φ executeVal)) ∨
    (∃ w : val, ⌜r = returnVal w⌝ ∗ ((sl ↦*{dq} vs : IProp GF) -∗ Φ (returnVal w))))

/--
Ranging over a slice. The rule holds the slice across the whole loop, at any fraction, so the
body cannot write to it: this is a read-only range, which is what `compile`'s row loop does
(`snapshot.go:76`, `for _, row := range rows.Policies`, which writes nothing through `row`).

The body's step is a Lean-level hypothesis rather than a persistent Iris one, so its two side
conditions are ordinary arguments, and the index it is given is the Go `int` the loop holds, not
a Lean `Nat`: the loop's counter is a `w64`, and a `Nat` would need a conversion at every step
that the loop's own code does not do.
-/
theorem wp_slice_for_range {t : go.GoType} [IntoValTyped (GF := GF) V t]
    (sl : GoSlice) (vs : List V) (dq : DFrac) (P : Nat → IProp GF) (body : val)
    (Φ : val → IProp GF) (hbody : body.isPanic = false)
    (hstep : ∀ (j : w64) (v : V), 0 ≤ sint.Z j → vs[(sint.Z j).toNat]? = some v →
      (P (sint.Z j).toNat ⊢
        WP (App (App (Val body) (Val #j)) (Val #v)) @ s; E
          {{ r, sliceStepPost sl dq vs (P ((sint.Z j).toNat + 1)) Φ r }})) :
    ⊢ (sl ↦*{dq} vs : IProp GF) -∗ P 0 -∗
      ((P vs.length -∗ (sl ↦*{dq} vs : IProp GF) -∗ Φ executeVal)) -∗
      WP (App (App (Val (slice.forRange t)) (Val #sl)) (Val body)) @ s; E {{ Φ }} := by
  iintro Hsl HP HΦ
  ihave %Hlen := ownSlice_len _ _ _ $$ Hsl
  wp_auto
  rename_i i_ptr
  ihave HI : (∃ j : w64,
      "i" ∷ i_ptr ↦ j ∗ "Hsl" ∷ (sl ↦*{dq} vs : IProp GF) ∗ "HP" ∷ P (sint.Z j).toNat ∗
      "%Hj" ∷ ⌜0 ≤ sint.Z j ∧ sint.Z j ≤ sint.Z sl.len⌝ : IProp GF) $$ [i Hsl HP]
  · iexists W64 0
    iframe
    ipureintro
    refine ⟨?_, ?_⟩ <;> word
  wp_for HI
  wp_if_destruct
  · have hlt : sint.Z j < sint.Z sl.len := by simpa using Hif
    have Hlt : (sint.Z j).toNat < vs.length := by rw [Hlen.1]; word
    obtain ⟨v, Hv⟩ : ∃ v, vs[(sint.Z j).toNat]? = some v := ⟨_, List.getElem?_eq_getElem Hlt⟩
    simp only [show 0 ≤ sint.Z j ∧ sint.Z j < sint.Z sl.len from ⟨Hj.1, hlt⟩,
      _root_.and_self, ↓reduceIte]
    wp_apply wp_load_slice_index sl (sint.Z j) vs dq v Hj.1 $$ [Hsl] as Hsl
    · iframe
      ipureintro
      exact Hv
    ihave Hstep := hstep j v Hj.1 Hv $$ HP
    wp_apply_core wp_wand $$ Hstep
    iintro %r Hr
    simp only [sliceStepPost]
    icases Hr with (⟨%Hr, HP⟩ | ⟨%Hr, Hbreak⟩ | ⟨%w, %Hr, Hret⟩)
    · have hs : (sint.Z (j + W64 1)).toNat = (sint.Z j).toNat + 1 := by word
      have hb : 0 ≤ sint.Z (j + W64 1) ∧ sint.Z (j + W64 1) ≤ sint.Z sl.len := by
        refine ⟨?_, ?_⟩ <;> word
      rcases Hr with Hr | Hr <;> subst Hr
      · iapply wp_for_post_do
        wp_auto
        iframe HΦ
        iexists (j + W64 1)
        rw [hs]
        iframe
        ipureintro
        exact hb
      · iapply wp_for_post_continue
        wp_auto
        iframe HΦ
        iexists (j + W64 1)
        rw [hs]
        iframe
        ipureintro
        exact hb
    · subst Hr
      iapply wp_for_post_break
      iapply Hbreak
      iframe
    · subst Hr
      iapply wp_for_post_return
      iapply Hret
      iframe
  · have hge : ¬ (sint.Z j < sint.Z sl.len) := by simpa using Hif
    have hj : vs.length = (sint.Z j).toNat := by rw [Hlen.1]; word
    rw [hj]
    ihave Hfin := HΦ $$ HP
    ihave Hfin := Hfin $$ Hsl
    iexact Hfin

end slice

end Perennial.CipherBridge

