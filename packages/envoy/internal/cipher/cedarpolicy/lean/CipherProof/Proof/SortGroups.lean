/-
The sort of the groups at the end of `compile` (`snapshot.go:119-121`): Go's own `slices.SortFunc`, `cmp.Compare` and
`cmp.Or`, with the comparison that `compile` writes. For at most 2^62 groups it returns, and the slice holds the same
groups in order.

The bound is Perennial's, and it is about the Go: the heap sort in `slices` computes `2*root + 1` in an `int`.
-/
module

public import CipherProof.Proof.PolicyLoop
public import Perennial.Proof.slices.Link
public import Perennial.Proof.cmp.Link

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section sorts
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cmp_sem : cmp.Assumptions]
variable [slices_sem : slices.Assumptions]

/-- The comparison that `compile` sorts the groups by (`:119-121`), as the translation has it. That it is this one is
checked where `compile`'s theorem applies `wp_sort_groups` to the sort in `compile`. -/
def groupOrder : GoFunc :=
  func.mk BAnon "a"
  (Lam "b"
  (Let "$res0" (App (Val (GoInstruction (GoAlloc go.int))) (App (Val (GoInstruction (GoZeroVal go.int))) (Val #())))
  (Seq (App (Val exceptionDo)
  (Let "b" (App (Val (GoInstruction (GoAlloc groupID.ty))) (Var "b"))
  (Let "a" (App (Val (GoInstruction (GoAlloc groupID.ty))) (Var "a"))
  (Let "$r0" (Let "$a0" (Let "$sl0" (Let "$a0" (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef groupID.ty go!"address"))) (Var "a")))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.string))) (App (Val (GoInstruction (StructFieldRef groupID.ty go!"address"))) (Var "b")))
  (App (App (App (Val (GoInstruction (FuncResolve _root_.Perennial.cmp.Compare [go.string]))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$sl1" (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.String.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty go!"ID"))) (App (Val (GoInstruction (StructFieldRef groupID.ty go!"uid"))) (Var "a"))))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.String.ty))) (App (Val (GoInstruction (StructFieldRef _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty go!"ID"))) (App (Val (GoInstruction (StructFieldRef groupID.ty go!"uid"))) (Var "b"))))
  (App (App (App (Val (GoInstruction (FuncResolve _root_.Perennial.cmp.Compare [_root_.Perennial.github_com.cedar_policy.cedar_go.types.String.ty]))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (App (Val (GoInstruction (CompositeLiteral (go.GoType.SliceType go.int)))) (LiteralValue [(KeyedElement none (ElementExpression go.int (Var "$sl0"))), (KeyedElement none (ElementExpression go.int (Var "$sl1")))]))))
  (App (App (Val (GoInstruction (FuncResolve _root_.Perennial.cmp.Or [go.int]))) (Val #())) (Var "$a0")))
  (App (App (Val exceptionSeq) (Lam BAnon
  (App (Val doReturn)
  (Val #()))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore go.int))) (Pair (Var "$res0") (Var "$r0")))))))))
  (App (Val (GoInstruction (GoLoad go.int))) (Var "$res0")))))

/-- What `cmp.Compare` answers for two strings. -/
def orderOf (x y : GoString) : w64 :=
  if go.GoStringLt x y then W64 (-1) else if go.GoStringLt y x then W64 1 else W64 0

theorem wp_isNaN_String (x : GoString) :
    {{ (True : IProp GF) }}
      (App (Val #(functions cmp.isNaN [github_com.cedar_policy.cedar_go.types.String.ty])) (Val #x))
    {{ RET #false; True }} := by
  wp_start
  wp_auto
  wp_end

theorem wp_Compare_string (x y : GoString) :
    {{ (True : IProp GF) }}
      (App (App (Val #(functions cmp.Compare [go.string])) (Val #x)) (Val #y))
    {{ RET #(orderOf x y); True }} := by
  wp_start
  wp_auto
  wp_apply cmp.wp_isNaN.2.1
  wp_apply cmp.wp_isNaN.2.1
  unfold orderOf
  by_cases h1 : go.GoStringLt x y
  · simp only [h1, decide_true, ↓reduceIte]
    wp_auto
    iapply HΦ
    itrivial
  · simp only [h1, decide_false, ↓reduceIte]
    wp_auto
    by_cases h2 : go.GoStringLt y x
    · simp only [h2, decide_true, ↓reduceIte]
      wp_auto
      iapply HΦ
      itrivial
    · simp only [h2, decide_false, ↓reduceIte]
      wp_auto
      iapply HΦ
      itrivial

theorem wp_Compare_String (x y : GoString) :
    {{ (True : IProp GF) }}
      (App (App (Val #(functions cmp.Compare [github_com.cedar_policy.cedar_go.types.String.ty])) (Val #x)) (Val #y))
    {{ RET #(orderOf x y); True }} := by
  wp_start
  wp_auto
  wp_apply wp_isNaN_String
  wp_apply wp_isNaN_String
  unfold orderOf
  by_cases h1 : go.GoStringLt x y
  · simp only [h1, decide_true, ↓reduceIte]
    wp_auto
    iapply HΦ
    itrivial
  · simp only [h1, decide_false, ↓reduceIte]
    wp_auto
    by_cases h2 : go.GoStringLt y x
    · simp only [h2, decide_true, ↓reduceIte]
      wp_auto
      iapply HΦ
      itrivial
    · simp only [h2, decide_false, ↓reduceIte]
      wp_auto
      iapply HΦ
      itrivial

attribute [-instance] pure_wp_slice_for_range in
/-- `cmp.Or` of two ints: the first, unless it is zero. -/
theorem wp_Or_two (sl : GoSlice) (a b : w64) :
    {{ (sl ↦* [a, b] : IProp GF) }}
      (App (Val #(functions cmp.Or [go.int])) (Val #sl))
    {{ RET #(if a = W64 0 then b else a); True }} := by
  wp_start as Hsl
  wp_auto
  wp_bind (App (App (Val (slice.forRange go.int)) _) _)
  iapply (wp_slice_for_range sl [a, b] (DFrac.own 1)
    (fun k => iprop((True -∗ Φ #(if a = W64 0 then b else a)) ∗ «$res0_ptr» ↦ W64 0 ∗ zero_ptr ↦ W64 0 ∗
      (∃ w : w64, val_ptr ↦ w) ∗ ⌜∀ (j : Nat) (w : w64), j < k → [a, b][j]? = some w → w = W64 0⌝)) _ _ rfl
    (fun k c hk hc => ?step)) $$ Hsl [HΦ «$res0» zero val]
  case step =>
    iintro ⟨HΦ, «$res0», zero, ⟨%w, val⟩, %hzero⟩
    wp_auto
    by_cases h0 : c = W64 0
    · simp only [h0, decide_true, Bool.not_true]
      wp_auto
      simp only [sliceStepPost]
      ileft
      isplitr
      · ipureintro
        exact Or.inl trivial
      iframe
      ipureintro
      intro j w' hj hw
      rcases Nat.lt_succ_iff_lt_or_eq.mp hj with hj | hj
      · exact hzero j w' hj hw
      · subst hj
        exact (Option.some.inj (hw.symm.trans hc)).trans h0
    · simp only [h0, decide_false, Bool.not_false]
      wp_auto
      simp only [sliceStepPost]
      iright
      iright
      iexists #()
      isplitr
      · ipureintro
        rfl
      iintro -
      wp_auto
      have hres : c = if a = W64 0 then b else a := by
        generalize (sint.Z k).toNat = n at hc hzero
        match n, hc with
        | 0, hc =>
          have : a = c := by simpa using hc
          rw [← this] at h0 ⊢
          split
          · exact absurd ‹a = W64 0› h0
          · rfl
        | 1, hc =>
          have hb : b = c := by simpa using hc
          have ha : a = W64 0 := hzero 0 a (by omega) rfl
          simp [ha, hb]
        | n + 2, hc => simp at hc
      rw [← hres]
      iapply HΦ
      itrivial
  · iframe
    ipureintro
    intro j w hj
    omega
  iintro ⟨HΦ, «$res0», zero, -, %hzero⟩ -
  wp_auto
  have ha : a = W64 0 := hzero 0 a (by simp) rfl
  have hb : b = W64 0 := hzero 1 b (by simp) rfl
  subst ha hb
  simp only [↓reduceIte]
  iapply HΦ
  itrivial

/-- The order of `compile`'s comparison: by address, and by the id where the addresses are the same. -/
def groupLt (a b : groupID) : Prop :=
  go.GoStringLt a.address' b.address' ∨ (a.address' = b.address' ∧ go.GoStringLt a.uid'.ID' b.uid'.ID')

theorem groupLt_order : slices.StrictWeakOrder groupLt where
  strict_weak_order_irrefl x h := by
    rcases h with h | h
    · exact go.goStringLt_irrefl _ h
    · exact go.goStringLt_irrefl _ h.2
  strict_weak_order_trans x y z h1 h2 := by
    rcases h1 with h1 | ⟨e1, h1⟩ <;> rcases h2 with h2 | ⟨e2, h2⟩
    · exact Or.inl (go.goStringLt_trans h1 h2)
    · exact Or.inl (e2 ▸ h1)
    · exact Or.inl (e1 ▸ h2)
    · exact Or.inr ⟨e1.trans e2, go.goStringLt_trans h1 h2⟩
  strict_weak_order_equiv := by
    have key : ∀ {x y : groupID}, ¬ groupLt x y ∧ ¬ groupLt y x → x.address' = y.address' ∧ x.uid'.ID' = y.uid'.ID' := by
      intro x y h
      have ha : x.address' = y.address' := go.goStringLt_eq_of_not_lt (fun e => h.1 (Or.inl e)) (fun e => h.2 (Or.inl e))
      exact ⟨ha, go.goStringLt_eq_of_not_lt (fun e => h.1 (Or.inr ⟨ha, e⟩)) (fun e => h.2 (Or.inr ⟨ha.symm, e⟩))⟩
    have irr : ∀ {x y : groupID}, x.address' = y.address' → x.uid'.ID' = y.uid'.ID' → ¬ groupLt x y := by
      intro x y ha hi h
      rcases h with h | h
      · rw [ha] at h; exact go.goStringLt_irrefl _ h
      · rw [hi] at h; exact go.goStringLt_irrefl _ h.2
    refine ⟨fun x => ⟨irr rfl rfl, irr rfl rfl⟩, fun h => ⟨h.2, h.1⟩, fun h1 h2 => ?_⟩
    have e1 := key h1
    have e2 := key h2
    exact ⟨irr (e1.1.trans e2.1) (e1.2.trans e2.2), irr (e1.1.trans e2.1).symm (e1.2.trans e2.2).symm⟩

/-- The sign of what the comparison returns is that order. -/
theorem groupOrder_sign (a b : groupID) :
    sint.Z (if orderOf a.address' b.address' = W64 0 then orderOf a.uid'.ID' b.uid'.ID'
      else orderOf a.address' b.address') < 0 ↔ groupLt a b := by
  have neg : sint.Z (W64 (-1)) < 0 := by decide
  have pos : ¬ sint.Z (W64 1) < 0 := by decide
  have zero : ¬ sint.Z (W64 0) < 0 := by decide
  have hne : (W64 (-1) : w64) ≠ W64 0 := by decide
  have hne' : (W64 1 : w64) ≠ W64 0 := by decide
  unfold groupLt orderOf
  by_cases h1 : go.GoStringLt a.address' b.address'
  · simp only [h1, ↓reduceIte, hne, neg, true_or]
  · by_cases h2 : go.GoStringLt b.address' a.address'
    · have : a.address' ≠ b.address' := fun e => by rw [e] at h2; exact go.goStringLt_irrefl _ h2
      simp only [h1, h2, ↓reduceIte, hne', pos, this, false_and, or_self]
    · have he := go.goStringLt_eq_of_not_lt h1 h2
      simp only [↓reduceIte, he, go.goStringLt_irrefl, true_and, false_or]
      by_cases h3 : go.GoStringLt a.uid'.ID' b.uid'.ID'
      · simp only [h3, ↓reduceIte, neg]
      · by_cases h4 : go.GoStringLt b.uid'.ID' a.uid'.ID'
        · simp only [h3, h4, ↓reduceIte, pos]
        · simp only [h3, h4, ↓reduceIte, zero]

theorem groupOrder_implements : ⊢ slices.cmpImplements (GF := GF) groupLt groupOrder := by
  unfold slices.cmpImplements
  iintro %x %y
  imodintro
  iintro %Φ - HΦ
  unfold groupOrder
  wp_auto
  wp_apply (wp_Compare_string x.address' y.address')
  wp_apply (wp_Compare_String x.uid'.ID' y.uid'.ID')
  wp_apply wp_slice_literal (V := w64) [orderOf x.address' y.address', orderOf x.uid'.ID' y.uid'.ID']
  isplitr
  · ipureintro
    rfl
  iintro %l ⟨Hl, -⟩
  try wp_auto
  wp_apply (wp_Or_two _ _ _) $$ [Hl]
  · iframe
  iintro -
  try wp_auto
  iapply HΦ
  ipureintro
  exact groupOrder_sign x y

/-- `slices.SortFunc` at `compile`'s comparison, for at most 2^62 groups: the same groups, in order. -/
theorem wp_sort_groups (sl : GoSlice) (gs : List groupID) (h : gs.length ≤ 2 ^ 62) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗ (sl ↦* gs : IProp GF) }}
      (App (App (Val #(functions slices.SortFunc [go.GoType.SliceType groupID.ty, groupID.ty])) (Val #sl)) (Val #groupOrder))
    {{ (gs' : List groupID), RET #(); sl ↦* gs' ∗ ⌜gs ≡ₚ gs' ∧ ∀ (i j : Nat) (x y : groupID),
        gs'[i]? = some x → gs'[j]? = some y → i < j → ¬ groupLt y x⌝ }} := by
  iintro %Φ ⟨#Hinit, Hsl⟩ HΦ
  ihave #Hcmp := groupOrder_implements (GF := GF)
  wp_apply (slices.wp_SortFunc (GF := GF) (E := groupID) (Et := groupID.ty) groupLt sl groupOrder gs groupLt_order) $$ [Hsl]
    as %gs' ⟨Hsl, %hperm, %hsorted⟩
  · iframe
    isplitr
    · ipureintro
      exact h
    iexact Hcmp
  iapply HΦ
  iframe
  ipureintro
  exact ⟨hperm, hsorted⟩

end sorts

end Perennial.CipherBridge
