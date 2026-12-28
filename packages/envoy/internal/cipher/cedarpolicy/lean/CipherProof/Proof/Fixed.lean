/-
The closure `fixed` of `principalIdentityNames` (`principalclasses.go:24-38`): is a node an entity, or a set of nothing else,
at any depth. It adds each entity that it meets to the names. It calls itself through the cell that holds it. This is about
the body in `Proof/FixedBody.lean`. `principalIdentityNames` as a whole is in `Proof/Names.lean`.
-/
module

public import CipherProof.Proof.NodeTests
public import CipherProof.Proof.FixedBody

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

/-- A node with the nodes of the sets in it. `leaf` is a node that is not a set. -/
inductive NodeTree [GooseExts] where
  | leaf (n : GoInterface)
  | set (sl : GoSlice) (kids : List NodeTree)

section fixed
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

abbrev setTy : go.GoType := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty

def NodeTree.node : NodeTree → GoInterface
  | .leaf n => n
  | .set sl _ => interface.mkOk setTy #(github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.mk sl)

mutual
/-- The arrays of the sets in a node, and that each node is honest. -/
def ownTree : NodeTree → IProp GF
  | .leaf n => iprop(⌜NodeTyped n ∧ ∀ v : val, n ≠ interface.mkOk setTy v⌝)
  | .set sl kids => iprop((∃ dq : DFrac, (sl ↦*{dq} kids.map NodeTree.node : IProp GF)) ∗ ownForest kids)
def ownForest : List NodeTree → IProp GF
  | [] => iprop(True)
  | t :: ts => iprop(ownTree t ∗ ownForest ts)
end

theorem leaf_open (n : GoInterface) :
    ownTree (GF := GF) (.leaf n) ⊢ ⌜NodeTyped n ∧ ∀ v : val, n ≠ interface.mkOk setTy v⌝ := by
  unfold ownTree
  iintro H
  iexact H

theorem set_open (sl : GoSlice) (kids : List NodeTree) :
    ownTree (GF := GF) (.set sl kids) ⊢ (∃ dq : DFrac, (sl ↦*{dq} kids.map NodeTree.node : IProp GF)) ∗ ownForest kids := by
  unfold ownTree
  iintro H
  iexact H

theorem set_close (sl : GoSlice) (kids : List NodeTree) (dq : DFrac) :
    ((sl ↦*{dq} kids.map NodeTree.node : IProp GF) ∗ ownForest kids) ⊢ ownTree (GF := GF) (.set sl kids) := by
  unfold ownTree
  iintro ⟨Hsl, Hkids⟩
  iframe Hkids
  iexists dq
  iexact Hsl

theorem ownForest_borrow {t : NodeTree} : ∀ {ts : List NodeTree}, t ∈ ts →
    ownForest (GF := GF) ts ⊢ ownTree t ∗ (ownTree t -∗ ownForest ts)
  | s :: ts, h => by
    unfold ownForest
    rcases List.mem_cons.mp h with h | h
    · subst h
      iintro ⟨Ht, Hts⟩
      iframe Ht
      iintro Ht
      iframe
    · have ih := ownForest_borrow h
      iintro ⟨Hs, Hts⟩
      icases ih $$ Hts with ⟨Ht, Hback⟩
      iframe Ht
      iintro Ht
      iframe Hs
      iapply Hback
      iexact Ht

/-- The closure, over the cells of `names` and of itself. -/
def fixedFunc (names_ptr fixed_ptr : Loc) : GoFunc :=
  func.mk BAnon "n" (fixedBody (Val #names_ptr) (Val #fixed_ptr))

/-- What the proof carries for one node. -/
def FixedAnswers (names_ptr fixed_ptr : Loc) (mref : GoMap) (t : NodeTree) : Prop :=
  ∀ ids : GMap GoEntityUID Bool,
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ mref ∗ ownMap mref (DFrac.own 1) ids ∗ ownTree t }}
      (App (Val #(fixedFunc names_ptr fixed_ptr)) (Val #t.node))
    {{ (b : Bool) (ids' : GMap GoEntityUID Bool), RET #b;
        fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ mref ∗ ownMap mref (DFrac.own 1) ids' ∗ ownTree t }}

theorem fixed_leaf (names_ptr fixed_ptr : Loc) (mref : GoMap) (n : GoInterface) :
    FixedAnswers (GF := GF) names_ptr fixed_ptr mref (.leaf n) := by
  intro ids
  iintro %Φ ⟨#Hinit, Hself, Hnames, Hids, Ht⟩ HΦ
  ihave %hleaf := leaf_open n $$ Ht
  obtain ⟨hn, hset⟩ := hleaf
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  simp only [NodeTree.node]
  conv in (App (Val #(fixedFunc _ _)) _) => unfold fixedFunc fixedBody fixedBodyOf
  wp_auto
  wp_apply (wp_literal_uid n hn) as %e %ok -
  cases ok with
  | true =>
    wp_auto
    wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.types.EntityUID.ty mref ids e true) $$ Hids as Hids
    iapply HΦ
    iframe
  | false =>
    wp_auto
    cases n with
    | nil =>
      repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
      iapply HΦ
      iframe
    | ok i =>
      obtain ⟨t, v⟩ := i
      have ht : ¬ t = setTy := fun h => hset v (by rw [h])
      repeat' (first | wp_auto | simp only [ht, ↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
      iapply HΦ
      iframe

attribute [-instance] pure_wp_slice_for_range in
theorem fixed_set (names_ptr fixed_ptr : Loc) (mref : GoMap) (sl : GoSlice) (kids : List NodeTree)
    (ih : ∀ t ∈ kids, FixedAnswers (GF := GF) names_ptr fixed_ptr mref t) :
    FixedAnswers (GF := GF) names_ptr fixed_ptr mref (.set sl kids) := by
  intro ids
  iintro %Φ ⟨#Hinit, Hself, Hnames, Hids, Ht⟩ HΦ
  have hn : NodeTyped (NodeTree.set sl kids).node := by
    intro v h
    exfalso
    have h := mkOk_ty h
    unfold setTy github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeSet.ty github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.ty at h
    injection h with h
    simp at h
  conv in (App (Val #(fixedFunc _ _)) _) => unfold fixedFunc fixedBody fixedBodyOf
  wp_auto
  wp_apply (wp_literal_uid _ hn) as %e %ok -
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  cases ok with
  | true =>
    wp_auto
    wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.types.EntityUID.ty mref ids e true) $$ Hids as Hids
    iapply HΦ
    iframe
  | false =>
    simp only [NodeTree.node]
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    icases (set_open sl kids) $$ Ht with ⟨⟨%dq, Hsl⟩, Hkids⟩
    wp_bind (App (App (Val (slice.forRange github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty)) _) _)
    iapply (wp_slice_for_range sl (kids.map NodeTree.node) dq
      (fun _ => iprop(isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        (∀ (b : Bool) (ids' : GMap GoEntityUID Bool), (fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ mref ∗
          ownMap mref (DFrac.own 1) ids' ∗ ownTree (.set sl kids)) -∗ Φ #b) ∗
        fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ mref ∗ (∃ ids' : GMap GoEntityUID Bool, ownMap mref (DFrac.own 1) ids') ∗
        ownForest kids ∗ (∃ b : Bool, «$res0_ptr» ↦ b) ∗ (∃ n : GoInterface, element_ptr ↦ n))) _ _ rfl
      (fun k c hk hc => ?step)) $$ Hsl [HΦ Hself Hnames Hids Hkids «$res0» element]
    case step =>
      rw [List.getElem?_map] at hc
      obtain ⟨t, ht, rfl⟩ := Option.map_eq_some_iff.mp hc
      have hmem : t ∈ kids := List.mem_of_getElem? ht
      iintro ⟨#Hinit, HΦ, Hself, Hnames, ⟨%ids', Hids⟩, Hkids, ⟨%b0, «$res0»⟩, ⟨%n0, element⟩⟩
      wp_auto
      icases (ownForest_borrow hmem) $$ Hkids with ⟨Ht, Hback⟩
      wp_apply (ih t hmem ids') $$ [Hself Hnames Hids Ht] as %b %ids'' ⟨Hself, Hnames, Hids, Ht⟩
      · iframe
        try iexact Hinit
      ihave Hkids := Hback $$ Ht
      cases b with
      | true =>
        wp_auto
        simp only [sliceStepPost]
        ileft
        isplitr
        · ipureintro
          exact Or.inl trivial
        iframe
        try iexact Hinit
      | false =>
        wp_auto
        simp only [sliceStepPost]
        iright
        iright
        iexists #()
        isplitr
        · ipureintro
          rfl
        iintro Hsl
        wp_auto
        ihave Ht := set_close sl kids dq $$ [Hsl Hkids]
        · iframe
        iapply HΦ $$ %false %ids''
        iframe
    · iframe
      try iexact Hinit
    iintro ⟨-, HΦ, Hself, Hnames, ⟨%ids', Hids⟩, Hkids, ⟨%b0, «$res0»⟩, ⟨%n0, element⟩⟩ Hsl
    wp_auto
    ihave Ht := set_close sl kids dq $$ [Hsl Hkids]
    · iframe
    iapply HΦ $$ %true %ids'
    iframe

/-- `fixed`, at every honest node, with sets in sets to any depth: it returns, it leaves some names, and it gives back the
arrays that it read. Which answer it gives is not said. -/
theorem wp_fixed (names_ptr fixed_ptr : Loc) (mref : GoMap) (t : NodeTree) :
    FixedAnswers (GF := GF) names_ptr fixed_ptr mref t :=
  NodeTree.rec (motive_1 := fun t => FixedAnswers (GF := GF) names_ptr fixed_ptr mref t)
    (motive_2 := fun ts => ∀ t ∈ ts, FixedAnswers (GF := GF) names_ptr fixed_ptr mref t)
    (fun n => fixed_leaf names_ptr fixed_ptr mref n) (fun sl kids ih => fixed_set names_ptr fixed_ptr mref sl kids ih)
    (fun t h => by simp at h)
    (fun s ts hs hts t h => by
      rcases List.mem_cons.mp h with h | h
      · exact h ▸ hs
      · exact hts t h) t

end fixed

end Perennial.CipherBridge
