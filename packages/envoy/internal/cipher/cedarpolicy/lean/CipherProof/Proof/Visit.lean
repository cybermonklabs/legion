/-
The callback that `principalIdentityNames` gives to `Inspect` (`principalclasses.go:41-71`), at one
node of any kind. This is about the body in `Proof/VisitBody.lean`. Which answer it gives is not said.
`principalIdentityNames` as a whole is in `Proof/Names.lean`.
-/
module

public import CipherProof.Proof.Fixed
public import CipherProof.Proof.VisitBody

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.cedar_policy.cedar_go.x.exp.ast (NodeTypeAccess NodeTypeEquals NodeTypeNotEquals NodeTypeIn NodeTypeIsIn NodeTypeIs)

section visit
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

/-- What a node is to the callback. `pair` is one of the four comparisons, with its two sides; `is` is `left is Type`. -/
inductive Visited (n : GoInterface) : Option (NodeTree × NodeTree) → Prop where
  | equals (x : NodeTypeEquals) (l r : NodeTree) (h : n = interface.mkOk NodeTypeEquals.ty #x)
      (hl : x.BinaryNode'.Left' = l.node) (hr : x.BinaryNode'.Right' = r.node) : Visited n (some (l, r))
  | notEquals (x : NodeTypeNotEquals) (l r : NodeTree) (h : n = interface.mkOk NodeTypeNotEquals.ty #x)
      (hl : x.BinaryNode'.Left' = l.node) (hr : x.BinaryNode'.Right' = r.node) : Visited n (some (l, r))
  | isIn' (x : NodeTypeIn) (l r : NodeTree) (h : n = interface.mkOk NodeTypeIn.ty #x)
      (hl : x.BinaryNode'.Left' = l.node) (hr : x.BinaryNode'.Right' = r.node) : Visited n (some (l, r))
  | isAndIn (x : NodeTypeIsIn) (l r : NodeTree) (h : n = interface.mkOk NodeTypeIsIn.ty #x)
      (hl : x.NodeTypeIs'.Left' = l.node) (hr : x.Entity' = r.node) : Visited n (some (l, r))
  | access (x : NodeTypeAccess) (h : n = interface.mkOk NodeTypeAccess.ty #x) : Visited n none
  | is (x : NodeTypeIs) (h : n = interface.mkOk NodeTypeIs.ty #x) (hl : VariableTyped x.Left') : Visited n none
  | other (h : ∀ t ∈ [NodeTypeEquals.ty, NodeTypeNotEquals.ty, NodeTypeIn.ty, NodeTypeIsIn.ty, NodeTypeAccess.ty, NodeTypeIs.ty],
      ∀ v : val, n ≠ interface.mkOk t v) : Visited n none

/-- The memory of a node that the callback reads: the arrays of the sets on the two sides of a comparison. -/
def ownVisited (n : GoInterface) : IProp GF :=
  iprop(⌜NodeTyped n ∧ VariableTyped n ∧ AccessTyped n⌝ ∗ ∃ sides : Option (NodeTree × NodeTree), ⌜Visited n sides⌝ ∗
    match sides with
    | none => iprop(True)
    | some (l, r) => iprop(⌜VariableTyped l.node ∧ VariableTyped r.node⌝ ∗ ownTree l ∗ ownTree r))

/-- The callback, over the cells that it captures. -/
def visitFunc (names_ptr fixed_ptr ok_ptr : Loc) : GoFunc :=
  func.mk BAnon "node" (visitBody (Val #names_ptr) (Val #fixed_ptr) (Val #ok_ptr))

theorem visited_open (n : GoInterface) :
    ownVisited (GF := GF) n ⊢ ⌜NodeTyped n ∧ VariableTyped n ∧ AccessTyped n⌝ ∗ ∃ sides : Option (NodeTree × NodeTree),
      ⌜Visited n sides⌝ ∗ match sides with
        | none => iprop(True)
        | some (l, r) => iprop(⌜VariableTyped l.node ∧ VariableTyped r.node⌝ ∗ ownTree l ∗ ownTree r) := by
  unfold ownVisited
  iintro H
  iexact H

theorem visited_pair {n : GoInterface} {l r : NodeTree} (ht : NodeTyped n ∧ VariableTyped n ∧ AccessTyped n)
    (hv : Visited n (some (l, r))) (hs : VariableTyped l.node ∧ VariableTyped r.node) :
    (ownTree (GF := GF) l ∗ ownTree r) ⊢ ownVisited n := by
  unfold ownVisited
  iintro ⟨Hl, Hr⟩
  isplitr
  · ipureintro; exact ht
  iexists some (l, r)
  isplitr
  · ipureintro; exact hv
  isplitr
  · ipureintro; exact hs
  iframe

theorem visited_none {n : GoInterface} {l r : NodeTree} (ht : NodeTyped n ∧ VariableTyped n ∧ AccessTyped n)
    (hv : Visited n none) : (ownTree (GF := GF) l ∗ ownTree r) ⊢ ownVisited n := by
  unfold ownVisited
  iintro -
  isplitr
  · ipureintro; exact ht
  iexists none
  isplitr
  · ipureintro; exact hv
  itrivial

/-- No node at all, which is what `left` and `right` hold when the node is no comparison. -/
def noNode : NodeTree := .leaf .nil

theorem noNode_own : ⊢ ownTree (GF := GF) noNode := by
  unfold noNode ownTree
  ipureintro
  exact ⟨fun v h => (by cases h), fun v h => (by cases h)⟩

theorem noNode_typed : VariableTyped noNode.node := fun v h => by
  simp only [noNode, NodeTree.node] at h
  cases h

set_option hygiene false in
/-- The return of the callback, with the node's memory given back. -/
local macro "visit_ret" : tactic => `(tactic| (
  ihave Hn := hclose $$ [Hl Hr]
  · first
    | (iframe; done)
    | (isplitr
       · iexact Hl
       iexact Hr)
  iapply HΦ
  iframe))

set_option hygiene false in
/-- The callback's last test and its return (`:67-70`). -/
local macro "visit_last" : tactic => `(tactic| (
  wp_apply (wp_variable _ _ hvar) as %bn %hbn
  cases bn
  · wp_auto
    visit_ret
  · wp_auto
    visit_ret))

set_option hygiene false in
/-- The end of the callback (`:64-70`), which every kind of node reaches unless it returned before. -/
local macro "visit_end" : tactic => `(tactic| (
  wp_apply (wp_literal_uid _ hn) as %e %okv -
  cases okv
  · wp_auto
    visit_last
  · wp_auto
    wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.types.EntityUID.ty mref _ e true) $$ Hids as Hids
    try wp_auto
    visit_last))

set_option hygiene false in
/-- The second half of the test (`:61`): `right` is the principal and `left` is fixed. -/
local macro "visit_second" : tactic => `(tactic| (
  wp_apply (wp_variable r.node _ hvr) as %br %hbr
  cases br
  · wp_auto
    visit_end
  · wp_auto
    wp_apply (wp_fixed names_ptr fixed_ptr mref l _) $$ [Hself Hnames Hids Hl] as %bf2 %ids2 ⟨Hself, Hnames, Hids, Hl⟩
    · iframe
      try iexact Hinit
    cases bf2
    · wp_auto
      visit_end
    · wp_auto
      visit_ret))

set_option hygiene false in
/-- A kind of node that the switch leaves `left` and `right` nil for: nothing of the node is held. -/
local macro "visit_nil" : tactic => `(tactic| (
  ihave Hl := noNode_own (GF := GF)
  ihave Hr := noNode_own (GF := GF)
  have hclose := visited_none (GF := GF) (l := noNode) (r := noNode) ht (by assumption)))

set_option hygiene false in
/-- What follows the switch (`:61-70`), over the two sides that it left. -/
local macro "visit_rest" : tactic => `(tactic| (
  rcases hL : l.node with i | _
  rotate_left
  · repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    visit_end
  · repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    rw [← hL]
    wp_apply (wp_variable l.node _ hvl) as %bl %hbl
    cases bl
    · wp_auto
      visit_second
    · wp_auto
      wp_apply (wp_fixed names_ptr fixed_ptr mref r _) $$ [Hself Hnames Hids Hr] as %bf %ids1 ⟨Hself, Hnames, Hids, Hr⟩
      · iframe
        try iexact Hinit
      cases bf
      · wp_auto
        visit_second
      · wp_auto
        visit_ret))

/-- The callback at one node: it returns, it may clear `ok`, it leaves some names, and it gives back what it read. Which answer
it gives is not said. -/
theorem wp_visit (names_ptr fixed_ptr ok_ptr : Loc) (mref : GoMap) (ids : GMap GoEntityUID Bool) (b0 : Bool) (n : GoInterface) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ mref ∗ ownMap mref (DFrac.own 1) ids ∗ ok_ptr ↦ b0 ∗ ownVisited n }}
      (App (Val #(visitFunc names_ptr fixed_ptr ok_ptr)) (Val #n))
    {{ (b : Bool) (b1 : Bool) (ids' : GMap GoEntityUID Bool), RET #b;
        fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ mref ∗ ownMap mref (DFrac.own 1) ids' ∗ ok_ptr ↦ b1 ∗ ownVisited n }} := by
  iintro %Φ ⟨#Hinit, Hself, Hnames, Hids, Hok, Hn⟩ HΦ
  icases (visited_open n) $$ Hn with ⟨%htyped, %sides, %hv, Hsides⟩
  have ht := htyped
  obtain ⟨hn, hvar, hacc⟩ := htyped
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  conv in (App (Val #(visitFunc _ _ _)) _) => unfold visitFunc visitBody visitBodyOf
  have hv' := hv
  cases hv with
  | equals x l r h hl hr =>
    icases Hsides with ⟨%hs, Hl, Hr⟩
    have hclose := visited_pair (GF := GF) ht hv' hs
    obtain ⟨hvl, hvr⟩ := hs
    subst h
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    rw [hl, hr]
    visit_rest
  | notEquals x l r h hl hr =>
    icases Hsides with ⟨%hs, Hl, Hr⟩
    have hclose := visited_pair (GF := GF) ht hv' hs
    obtain ⟨hvl, hvr⟩ := hs
    subst h
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    rw [hl, hr]
    visit_rest
  | isIn' x l r h hl hr =>
    icases Hsides with ⟨%hs, Hl, Hr⟩
    have hclose := visited_pair (GF := GF) ht hv' hs
    obtain ⟨hvl, hvr⟩ := hs
    subst h
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    rw [hl, hr]
    visit_rest
  | isAndIn x l r h hl hr =>
    icases Hsides with ⟨%hs, Hl, Hr⟩
    have hclose := visited_pair (GF := GF) ht hv' hs
    obtain ⟨hvl, hvr⟩ := hs
    subst h
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    rw [hl, hr]
    visit_rest
  | access x h =>
    visit_nil
    subst h
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    wp_apply (wp_attribute _ go!"principal" go!"projects" hacc) as %b1 %hb1
    cases b1
    · wp_auto
      wp_apply (wp_attribute _ go!"principal" go!"listsPrivate" hacc) as %b2 %hb2
      cases b2
      · wp_auto
        visit_end
      · wp_auto
        visit_ret
    · wp_auto
      visit_ret
  | is x h hl =>
    visit_nil
    subst h
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
    wp_apply (wp_variable _ go!"principal" hl) as %b1 %hb1
    cases b1
    · wp_auto
      visit_end
    · wp_auto
      visit_ret
  | other h =>
    visit_nil
    cases n with
    | nil =>
      repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
      visit_end
    | ok i =>
      obtain ⟨t, v⟩ := i
      have hne : ∀ u ∈ [NodeTypeEquals.ty, NodeTypeNotEquals.ty, NodeTypeIn.ty, NodeTypeIsIn.ty, NodeTypeAccess.ty,
          NodeTypeIs.ty], ¬ t = u := fun u hu e => h u hu v (by rw [e])
      have h1 := hne NodeTypeEquals.ty (by simp)
      have h2 := hne NodeTypeNotEquals.ty (by simp)
      have h3 := hne NodeTypeIn.ty (by simp)
      have h4 := hne NodeTypeIsIn.ty (by simp)
      have h5 := hne NodeTypeAccess.ty (by simp)
      have h6 := hne NodeTypeIs.ty (by simp)
      repeat' (first | wp_auto | simp only [h1, h2, h3, h4, h5, h6, ↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self])
      visit_end

end visit

end Perennial.CipherBridge
