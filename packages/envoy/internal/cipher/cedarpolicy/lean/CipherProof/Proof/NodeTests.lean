/-
The two tests that `principalIdentityNames` and `annotations` make on a node of a condition (`parse.go:56-64`): is it the
variable of a given name, and is it a given attribute of that variable. Each is stated exactly, for a node whose Go type
is honest: the answer is true when the node is that, and only then.
-/
module

public import CipherProof.Proof.PolicyRowEnds

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section tests
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]

abbrev VariableNode := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable
abbrev AccessNode := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess
abbrev variableTy : go.GoType := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable.ty
abbrev accessTy : go.GoType := github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.ty

/-- A node that says it is a variable holds one. -/
def VariableTyped (n : GoInterface) : Prop :=
  ∀ v : val, n = interface.mkOk variableTy v → ∃ x : VariableNode, v = #x

/-- A node that says it is an access holds one, and what it is an access of is honest as `VariableTyped` asks. -/
def AccessTyped (n : GoInterface) : Prop :=
  ∀ v : val, n = interface.mkOk accessTy v → ∃ x : AccessNode, v = #x ∧ VariableTyped x.StrOpNode'.Arg'

/-- The node is the variable `name`. -/
def IsVariable (n : GoInterface) (name : GoString) : Prop :=
  ∃ x : VariableNode, n = interface.mkOk variableTy #x ∧ x.Name' = name

/-- The node is `base.attr`. -/
def IsAttribute (n : GoInterface) (base attr : GoString) : Prop :=
  ∃ x : AccessNode, n = interface.mkOk accessTy #x ∧ x.StrOpNode'.Value' = attr ∧ IsVariable x.StrOpNode'.Arg' base

theorem mkOk_val {t : go.GoType} {v w : val} (h : interface.mkOk t v = interface.mkOk t w) : v = w :=
  congrArg (fun g : GoInterface => match g with | .ok i => i.v | .nil => #()) h

theorem mkOk_ty {t u : go.GoType} {v w : val} (h : interface.mkOk t v = interface.mkOk u w) : t = u :=
  congrArg (fun g : GoInterface => match g with | .ok i => i.ty | .nil => go.string) h

include hG sem types_sem ast_sem in
theorem variableNode_inj {a b : VariableNode} (heq : (#a : val) = #b) : a.Name' = b.Name' := by
  have getField {f : GoString} (v : VariableNode) (w : GoString)
      (h : go.IsGoStepPureDetTagged under
        (StructFieldGet github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable.underlying f) #v (Val #w)) :=
    h.isGoStep_det_internal.isGoStep_pure_det
  have ha := getField a a.Name' (github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable.TypeAssumptions.get_Name a)
  have hb := getField b b.Name' (github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeVariable.TypeAssumptions.get_Name b)
  rw [heq, hb] at ha
  exact go.intoVal_inj (Expr.Val.inj ((congrFun ha (Val #(b.Name'))).mp rfl))

include hG sem types_sem ast_sem in
theorem accessNode_inj {a b : AccessNode} (heq : (#a : val) = #b) :
    a.StrOpNode'.Value' = b.StrOpNode'.Value' ∧ a.StrOpNode'.Arg' = b.StrOpNode'.Arg' := by
  have outer {f : GoString} (v : AccessNode) (w : github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode)
      (h : go.IsGoStepPureDetTagged under
        (StructFieldGet github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.underlying f) #v (Val #w)) :=
    h.isGoStep_det_internal.isGoStep_pure_det
  have oa := outer a a.StrOpNode' (github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.TypeAssumptions.get_StrOpNode a)
  have ob := outer b b.StrOpNode' (github_com.cedar_policy.cedar_go.x.exp.ast.NodeTypeAccess.TypeAssumptions.get_StrOpNode b)
  rw [heq, ob] at oa
  have hin : (#(a.StrOpNode') : val) = #(b.StrOpNode') := Expr.Val.inj ((congrFun oa (Val #(b.StrOpNode'))).mp rfl)
  have value {f : GoString} (v : github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode) (w : GoString)
      (h : go.IsGoStepPureDetTagged under
        (StructFieldGet github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode.underlying f) #v (Val #w)) :=
    h.isGoStep_det_internal.isGoStep_pure_det
  have arg {f : GoString} (v : github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode) (w : GoInterface)
      (h : go.IsGoStepPureDetTagged under
        (StructFieldGet github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode.underlying f) #v (Val #w)) :=
    h.isGoStep_det_internal.isGoStep_pure_det
  have va := value a.StrOpNode' _ (github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode.TypeAssumptions.get_Value _)
  have vb := value b.StrOpNode' _ (github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode.TypeAssumptions.get_Value _)
  have ga := arg a.StrOpNode' _ (github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode.TypeAssumptions.get_Arg _)
  have gb := arg b.StrOpNode' _ (github_com.cedar_policy.cedar_go.x.exp.ast.StrOpNode.TypeAssumptions.get_Arg _)
  rw [hin, vb] at va
  rw [hin, gb] at ga
  exact ⟨go.intoVal_inj (Expr.Val.inj ((congrFun va (Val _)).mp rfl)), go.intoVal_inj (Expr.Val.inj ((congrFun ga (Val _)).mp rfl))⟩

/-- `variable(n, name)`. -/
theorem wp_variable (n : GoInterface) (name : GoString) (hn : VariableTyped n) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.variable)) (Val #n)) (Val #name))
    {{ (b : Bool), RET #b; ⌜b = true ↔ IsVariable n name⌝ }} := by
  wp_start
  cases n with
  | nil =>
    repeat' (first | wp_auto | simp only [↓reduceIte, decide_false, decide_true] | wp_if_destruct)
    all_goals iapply HΦ
    all_goals ipureintro
    all_goals exact ⟨fun h => by simp at h, fun ⟨x, hx, _⟩ => by cases hx⟩
  | ok i =>
    obtain ⟨t, v⟩ := i
    by_cases ht : t = variableTy
    · subst ht
      obtain ⟨x, rfl⟩ := hn v rfl
      repeat' (first | wp_auto | simp only [↓reduceIte, decide_false, decide_true])
      iapply HΦ
      ipureintro
      rw [decide_eq_true_iff]
      exact ⟨fun h => ⟨x, rfl, h⟩, fun ⟨y, hy, hname⟩ => (variableNode_inj (hlc := hlc) (GF := GF) (mkOk_val hy)).trans hname⟩
    · repeat' (first | wp_auto | simp only [ht, ↓reduceIte, decide_false, decide_true] | wp_if_destruct)
      all_goals iapply HΦ
      all_goals ipureintro
      all_goals exact ⟨fun h => by simp at h, fun ⟨x, hx, _⟩ => absurd (mkOk_ty hx) ht⟩

/-- `attribute(n, base, attr)`. -/
theorem wp_attribute (n : GoInterface) (base attr : GoString) (hn : AccessTyped n) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.attribute)) (Val #n)) (Val #base)) (Val #attr))
    {{ (b : Bool), RET #b; ⌜b = true ↔ IsAttribute n base attr⌝ }} := by
  wp_start
  cases n with
  | nil =>
    repeat' (first | wp_auto | simp only [↓reduceIte, decide_false, decide_true] | wp_if_destruct)
    all_goals iapply HΦ
    all_goals ipureintro
    all_goals exact ⟨fun h => by simp at h, fun ⟨x, hx, _⟩ => by cases hx⟩
  | ok i =>
    obtain ⟨t, v⟩ := i
    by_cases ht : t = accessTy
    · subst ht
      obtain ⟨x, rfl, hx⟩ := hn v rfl
      repeat' (first | wp_auto | simp only [↓reduceIte, decide_false, decide_true])
      by_cases ha : x.StrOpNode'.Value' = attr
      · simp only [ha, decide_true, ↓reduceIte]
        wp_auto
        wp_apply (wp_variable x.StrOpNode'.Arg' base hx) as %b %hb
        iapply HΦ
        ipureintro
        rw [hb]
        refine ⟨fun h => ⟨x, rfl, ha, h⟩, fun ⟨y, hy, _, hvar⟩ => ?_⟩
        rw [(accessNode_inj (hlc := hlc) (GF := GF) (mkOk_val hy)).2]
        exact hvar
      · simp only [ha, decide_false, ↓reduceIte]
        wp_auto
        iapply HΦ
        ipureintro
        exact ⟨fun h => by simp at h, fun ⟨y, hy, hval, _⟩ =>
          absurd ((accessNode_inj (hlc := hlc) (GF := GF) (mkOk_val hy)).1.trans hval) ha⟩
    · repeat' (first | wp_auto | simp only [ht, ↓reduceIte, decide_false, decide_true] | wp_if_destruct)
      all_goals iapply HΦ
      all_goals ipureintro
      all_goals exact ⟨fun h => by simp at h, fun ⟨x, hx, _⟩ => absurd (mkOk_ty hx) ht⟩

end tests

end Perennial.CipherBridge
