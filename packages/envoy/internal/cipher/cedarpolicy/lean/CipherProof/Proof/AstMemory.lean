/-
**A draft: Lean has not accepted this file yet, so it shows nothing until it has.**

The memory of a policy's conditions: every node of `x/exp/ast` with its children, to any depth (cedar-go v1.9.4, `node.go`). `NodeTree`
(`Proof/Fixed.lean`) covers sets alone and takes every other node as a leaf. `Inspect` and `annotations` go into all of them.

The arrays are held for good (`↦*□`): nothing writes to a policy's nodes once it is parsed. So this memory can be lent any number of
times, and nothing has to be given back. That it is so when the parser returns is for the proof of `ParsePolicy` to show.

`astNodes w` holds a tree of at most `w` nodes for each condition. The bound is one number for all conditions, and not each one's count:
`GivesConditions` takes the weight of a condition from its Go value alone, and that value does not hold what is in the arrays behind it.
-/
module

public import CipherProof.Proof.PolicyMemory
public import CipherProof.Proof.Visit

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.cedar_policy.cedar_go.x.exp.ast (BinaryNode UnaryNode StrOpNode NodeTypeOr NodeTypeAnd NodeTypeLessThan
  NodeTypeLessThanOrEqual NodeTypeGreaterThan NodeTypeGreaterThanOrEqual NodeTypeNotEquals NodeTypeEquals NodeTypeIn NodeTypeHasTag
  NodeTypeSub NodeTypeAdd NodeTypeMult NodeTypeGetTag NodeTypeContains NodeTypeContainsAll NodeTypeContainsAny NodeTypeNegate NodeTypeNot
  NodeTypeIsEmpty NodeTypeAccess NodeTypeHas NodeTypeLike NodeTypeIs NodeTypeIsIn NodeTypeIfThenElse NodeTypeExtensionCall NodeTypeRecord
  RecordElementNode NodeTypeSet NodeTypeVariable NodeValue)

/-- A node with its children. A set, a call of an extension function and a record have theirs in an array; every other node has them in
its own fields. -/
inductive AstTree [GooseExts] where
  | fields (n : GoInterface) (kids : List AstTree)
  | set (sl : GoSlice) (kids : List AstTree)
  | call (x : NodeTypeExtensionCall) (kids : List AstTree)
  | record (x : NodeTypeRecord) (els : List RecordElementNode) (kids : List AstTree)

section shapes
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]

def AstTree.root : AstTree → GoInterface
  | .fields n _ => n
  | .set sl _ => interface.mkOk setTy #(NodeTypeSet.mk sl)
  | .call x _ => interface.mkOk NodeTypeExtensionCall.ty #x
  | .record x _ _ => interface.mkOk NodeTypeRecord.ty #x

def AstTree.kids : AstTree → List AstTree
  | .fields _ kids => kids
  | .set _ kids => kids
  | .call _ kids => kids
  | .record _ _ kids => kids

mutual
/-- The number of nodes. -/
def AstTree.size : AstTree → Nat
  | .fields _ kids => sizes kids + 1
  | .set _ kids => sizes kids + 1
  | .call _ kids => sizes kids + 1
  | .record _ _ kids => sizes kids + 1
def sizes : List AstTree → Nat
  | [] => 0
  | t :: ts => t.size + sizes ts
end

theorem size_kids (t : AstTree) : t.size = sizes t.kids + 1 := by
  cases t <;> simp [AstTree.size, AstTree.kids]

theorem sizes_drop {ts : List AstTree} {k : Nat} {t : AstTree} (h : ts[k]? = some t) :
    sizes (ts.drop k) = t.size + sizes (ts.drop (k + 1)) := by
  obtain ⟨hk, ht⟩ := List.getElem?_eq_some_iff.mp h
  rw [List.drop_eq_getElem_cons hk, ht, sizes]

/-! ## Nodes with their children in their fields -/

inductive IsBinary : GoInterface → BinaryNode → Prop where
  | or (x : NodeTypeOr) : IsBinary (interface.mkOk NodeTypeOr.ty #x) x.BinaryNode'
  | and (x : NodeTypeAnd) : IsBinary (interface.mkOk NodeTypeAnd.ty #x) x.BinaryNode'
  | less (x : NodeTypeLessThan) : IsBinary (interface.mkOk NodeTypeLessThan.ty #x) x.BinaryNode'
  | lessEq (x : NodeTypeLessThanOrEqual) : IsBinary (interface.mkOk NodeTypeLessThanOrEqual.ty #x) x.BinaryNode'
  | greater (x : NodeTypeGreaterThan) : IsBinary (interface.mkOk NodeTypeGreaterThan.ty #x) x.BinaryNode'
  | greaterEq (x : NodeTypeGreaterThanOrEqual) : IsBinary (interface.mkOk NodeTypeGreaterThanOrEqual.ty #x) x.BinaryNode'
  | notEquals (x : NodeTypeNotEquals) : IsBinary (interface.mkOk NodeTypeNotEquals.ty #x) x.BinaryNode'
  | equals (x : NodeTypeEquals) : IsBinary (interface.mkOk NodeTypeEquals.ty #x) x.BinaryNode'
  | isIn' (x : NodeTypeIn) : IsBinary (interface.mkOk NodeTypeIn.ty #x) x.BinaryNode'
  | hasTag (x : NodeTypeHasTag) : IsBinary (interface.mkOk NodeTypeHasTag.ty #x) x.BinaryNode'
  | sub (x : NodeTypeSub) : IsBinary (interface.mkOk NodeTypeSub.ty #x) x.BinaryNode'
  | add (x : NodeTypeAdd) : IsBinary (interface.mkOk NodeTypeAdd.ty #x) x.BinaryNode'
  | mult (x : NodeTypeMult) : IsBinary (interface.mkOk NodeTypeMult.ty #x) x.BinaryNode'
  | getTag (x : NodeTypeGetTag) : IsBinary (interface.mkOk NodeTypeGetTag.ty #x) x.BinaryNode'
  | contains (x : NodeTypeContains) : IsBinary (interface.mkOk NodeTypeContains.ty #x) x.BinaryNode'
  | containsAll (x : NodeTypeContainsAll) : IsBinary (interface.mkOk NodeTypeContainsAll.ty #x) x.BinaryNode'
  | containsAny (x : NodeTypeContainsAny) : IsBinary (interface.mkOk NodeTypeContainsAny.ty #x) x.BinaryNode'

inductive IsUnary : GoInterface → UnaryNode → Prop where
  | negate (x : NodeTypeNegate) : IsUnary (interface.mkOk NodeTypeNegate.ty #x) x.UnaryNode'
  | not (x : NodeTypeNot) : IsUnary (interface.mkOk NodeTypeNot.ty #x) x.UnaryNode'
  | isEmpty (x : NodeTypeIsEmpty) : IsUnary (interface.mkOk NodeTypeIsEmpty.ty #x) x.UnaryNode'

inductive IsStrOp : GoInterface → StrOpNode → Prop where
  | access (x : NodeTypeAccess) : IsStrOp (interface.mkOk NodeTypeAccess.ty #x) x.StrOpNode'
  | has (x : NodeTypeHas) : IsStrOp (interface.mkOk NodeTypeHas.ty #x) x.StrOpNode'

/-- What `NodeTyped` says of an entity literal, for a string literal. -/
def StringTyped (n : GoInterface) : Prop :=
  ∀ v : val, n = interface.mkOk NodeValue.ty v →
    ∃ x : NodeValue, v = #x ∧
      ∀ w : val, x.Value' = interface.mkOk github_com.cedar_policy.cedar_go.types.String.ty w → ∃ s : GoString, w = #s

/-- `Fields n ks`: the node `n` holds the nodes `ks` in its own fields, in the order in which `inspect` visits them. With sets, calls and
records these are all the types of `node.go` that are an `IsNode`. No node at all is one too: `inspectNode` returns on it. -/
inductive Fields : GoInterface → List GoInterface → Prop where
  | absent : Fields interface.nil []
  | value (x : NodeValue) (h : NodeTyped (interface.mkOk NodeValue.ty #x))
      (hs : StringTyped (interface.mkOk NodeValue.ty #x)) : Fields (interface.mkOk NodeValue.ty #x) []
  | var (x : NodeTypeVariable) : Fields (interface.mkOk NodeTypeVariable.ty #x) []
  | ifThenElse (x : NodeTypeIfThenElse) : Fields (interface.mkOk NodeTypeIfThenElse.ty #x) [x.If', x.Then', x.Else']
  | like (x : NodeTypeLike) : Fields (interface.mkOk NodeTypeLike.ty #x) [x.Arg']
  | is (x : NodeTypeIs) : Fields (interface.mkOk NodeTypeIs.ty #x) [x.Left']
  | isAndIn (x : NodeTypeIsIn) : Fields (interface.mkOk NodeTypeIsIn.ty #x) [x.NodeTypeIs'.Left', x.Entity']
  | binary (n : GoInterface) (b : BinaryNode) (h : IsBinary n b) : Fields n [b.Left', b.Right']
  | unary (n : GoInterface) (u : UnaryNode) (h : IsUnary n u) : Fields n [u.Arg']
  | strOp (n : GoInterface) (s : StrOpNode) (h : IsStrOp n s) : Fields n [s.Arg']

theorem map_one {α β : Type _} {f : α → β} {xs : List α} {a : β} (h : xs.map f = [a]) : ∃ x, xs = [x] ∧ f x = a := by
  cases xs with
  | nil => simp at h
  | cons x xs =>
    cases xs with
    | nil => exact ⟨x, rfl, by simpa using h⟩
    | cons _ _ => simp at h

theorem map_two {α β : Type _} {f : α → β} {xs : List α} {a b : β} (h : xs.map f = [a, b]) :
    ∃ x y, xs = [x, y] ∧ f x = a ∧ f y = b := by
  cases xs with
  | nil => simp at h
  | cons x xs =>
    simp only [List.map_cons, List.cons.injEq] at h
    obtain ⟨y, hy, hb⟩ := map_one h.2
    exact ⟨x, y, by rw [hy], h.1, hb⟩

theorem map_three {α β : Type _} {f : α → β} {xs : List α} {a b c : β} (h : xs.map f = [a, b, c]) :
    ∃ x y z, xs = [x, y, z] ∧ f x = a ∧ f y = b ∧ f z = c := by
  cases xs with
  | nil => simp at h
  | cons x xs =>
    simp only [List.map_cons, List.cons.injEq] at h
    obtain ⟨y, z, hyz, hb, hc⟩ := map_two h.2
    exact ⟨x, y, z, by rw [hyz], h.1, hb, hc⟩

/-! ## No type of node is another -/

set_option hygiene false in
/-- Closes a goal from `h : interface.mkOk T v = interface.mkOk U w` for two types `T` and `U` of nodes that differ. -/
local macro "ty_ne " h:ident : tactic => `(tactic| (
  have hty := mkOk_ty $h
  try unfold setTy at hty
  try unfold variableTy at hty
  try unfold accessTy at hty
  try unfold NodeTypeOr.ty at hty
  try unfold NodeTypeAnd.ty at hty
  try unfold NodeTypeLessThan.ty at hty
  try unfold NodeTypeLessThanOrEqual.ty at hty
  try unfold NodeTypeGreaterThan.ty at hty
  try unfold NodeTypeGreaterThanOrEqual.ty at hty
  try unfold NodeTypeNotEquals.ty at hty
  try unfold NodeTypeEquals.ty at hty
  try unfold NodeTypeIn.ty at hty
  try unfold NodeTypeHasTag.ty at hty
  try unfold NodeTypeSub.ty at hty
  try unfold NodeTypeAdd.ty at hty
  try unfold NodeTypeMult.ty at hty
  try unfold NodeTypeGetTag.ty at hty
  try unfold NodeTypeContains.ty at hty
  try unfold NodeTypeContainsAll.ty at hty
  try unfold NodeTypeContainsAny.ty at hty
  try unfold NodeTypeNegate.ty at hty
  try unfold NodeTypeNot.ty at hty
  try unfold NodeTypeIsEmpty.ty at hty
  try unfold NodeTypeAccess.ty at hty
  try unfold NodeTypeHas.ty at hty
  try unfold NodeTypeLike.ty at hty
  try unfold NodeTypeIs.ty at hty
  try unfold NodeTypeIsIn.ty at hty
  try unfold NodeTypeIfThenElse.ty at hty
  try unfold NodeTypeExtensionCall.ty at hty
  try unfold NodeTypeRecord.ty at hty
  try unfold NodeTypeSet.ty at hty
  try unfold NodeTypeVariable.ty at hty
  try unfold NodeValue.ty at hty
  injection hty with hty
  simp at hty))

set_option hygiene false in
/-- The node of the goal is none of the six that the callback of `principalIdentityNames` looks into. -/
local macro "no_side" : tactic => `(tactic| (
  refine .other fun t ht v h => ?_
  simp only [List.mem_cons, List.not_mem_nil, or_false] at ht
  rcases ht with rfl | rfl | rfl | rfl | rfl | rfl <;> (exfalso; ty_ne h)))

/-- What `NodeTyped` and `VariableTyped` ask, and that the node is no set. -/
def Honest (n : GoInterface) : Prop :=
  NodeTyped n ∧ VariableTyped n ∧ ∀ v : val, n ≠ interface.mkOk setTy v

theorem fields_honest {n : GoInterface} {ks : List GoInterface} (h : Fields n ks) : Honest n := by
  cases h with
  | absent => exact ⟨fun v h => (by cases h), fun v h => (by cases h), fun v h => (by cases h)⟩
  | value x hx hs => exact ⟨hx, fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | var x => exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => ⟨x, (mkOk_val h).symm⟩, fun v h => (by ty_ne h)⟩
  | ifThenElse x => exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | like x => exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | is x => exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | isAndIn x => exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | binary n b hb =>
    cases hb <;> exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | unary n u hu =>
    cases hu <;> exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩
  | strOp n s hs =>
    cases hs <;> exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩

/-- A string literal holds a Go string. `annotations` reads such literals, and `NodeTyped` speaks of entities alone. -/
theorem fields_strings {n : GoInterface} {ks : List GoInterface} (h : Fields n ks) : StringTyped n := by
  cases h with
  | absent => exact fun v h => (by cases h)
  | value x hx hs => exact hs
  | var x => exact fun v h => (by exfalso; ty_ne h)
  | ifThenElse x => exact fun v h => (by exfalso; ty_ne h)
  | like x => exact fun v h => (by exfalso; ty_ne h)
  | is x => exact fun v h => (by exfalso; ty_ne h)
  | isAndIn x => exact fun v h => (by exfalso; ty_ne h)
  | binary n b hb => cases hb <;> exact fun v h => (by exfalso; ty_ne h)
  | unary n u hu => cases hu <;> exact fun v h => (by exfalso; ty_ne h)
  | strOp n s hs => cases hs <;> exact fun v h => (by exfalso; ty_ne h)

end shapes

/-! ## The memory -/

section memory
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

mutual
def ownAst : AstTree → IProp GF
  | .fields n kids => iprop(⌜Fields n (kids.map AstTree.root)⌝ ∗ ownAsts kids)
  | .set sl kids => iprop((sl ↦*□ (kids.map AstTree.root) : IProp GF) ∗ ownAsts kids)
  | .call x kids => iprop((x.Args' ↦*□ (kids.map AstTree.root) : IProp GF) ∗ ownAsts kids)
  | .record x els kids =>
    iprop((x.Elements' ↦*□ els : IProp GF) ∗ ⌜els.map (fun e => e.Value') = kids.map AstTree.root⌝ ∗ ownAsts kids)
def ownAsts : List AstTree → IProp GF
  | [] => iprop(True)
  | t :: ts => iprop(ownAst t ∗ ownAsts ts)
end

theorem ownAst_persistent (t : AstTree) : Persistent (ownAst (GF := GF) t) :=
  AstTree.rec (motive_1 := fun t => Persistent (ownAst (GF := GF) t)) (motive_2 := fun ts => Persistent (ownAsts (GF := GF) ts))
    (fun n kids ih => by haveI : Persistent (ownAsts (GF := GF) kids) := ih; unfold ownAst; infer_instance)
    (fun sl kids ih => by haveI : Persistent (ownAsts (GF := GF) kids) := ih; unfold ownAst; infer_instance)
    (fun x kids ih => by haveI : Persistent (ownAsts (GF := GF) kids) := ih; unfold ownAst; infer_instance)
    (fun x els kids ih => by haveI : Persistent (ownAsts (GF := GF) kids) := ih; unfold ownAst; infer_instance)
    (by unfold ownAsts; infer_instance)
    (fun t ts ht hts => by
      haveI : Persistent (ownAst (GF := GF) t) := ht
      haveI : Persistent (ownAsts (GF := GF) ts) := hts
      unfold ownAsts
      infer_instance) t

instance ownAst_persistent' (t : AstTree) : Persistent (ownAst (GF := GF) t) := ownAst_persistent t

instance ownAsts_persistent : ∀ ts : List AstTree, Persistent (ownAsts (GF := GF) ts)
  | [] => by unfold ownAsts; infer_instance
  | t :: ts => by
    haveI := ownAsts_persistent ts
    unfold ownAsts
    infer_instance

theorem ownAsts_mem {t : AstTree} : ∀ {ts : List AstTree}, t ∈ ts → ownAsts (GF := GF) ts ⊢ ownAst t
  | s :: ts, h => by
    unfold ownAsts
    rcases List.mem_cons.mp h with h | h
    · subst h
      iintro ⟨Ht, -⟩
      iexact Ht
    · iintro ⟨-, Hts⟩
      iapply (ownAsts_mem h)
      iexact Hts

theorem ownAst_kids (t : AstTree) : ownAst (GF := GF) t ⊢ ownAsts t.kids := by
  cases t with
  | fields n kids => unfold ownAst AstTree.kids; iintro ⟨-, H⟩; iexact H
  | set sl kids => unfold ownAst AstTree.kids; iintro ⟨-, H⟩; iexact H
  | call x kids => unfold ownAst AstTree.kids; iintro ⟨-, H⟩; iexact H
  | record x els kids => unfold ownAst AstTree.kids; iintro ⟨-, -, H⟩; iexact H

theorem root_typed (t : AstTree) : ownAst (GF := GF) t ⊢ ⌜NodeTyped t.root ∧ VariableTyped t.root⌝ := by
  cases t with
  | fields n kids =>
    unfold ownAst
    iintro ⟨%h, -⟩
    ipureintro
    exact ⟨(fields_honest h).1, (fields_honest h).2.1⟩
  | set sl kids =>
    iintro -
    ipureintro
    exact ⟨fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h), fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)⟩
  | call x kids =>
    iintro -
    ipureintro
    exact ⟨fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h), fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)⟩
  | record x els kids =>
    iintro -
    ipureintro
    exact ⟨fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h), fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)⟩

theorem root_strings (t : AstTree) : ownAst (GF := GF) t ⊢ ⌜StringTyped t.root⌝ := by
  cases t with
  | fields n kids =>
    unfold ownAst
    iintro ⟨%h, -⟩
    ipureintro
    exact fields_strings h
  | set sl kids =>
    iintro -
    ipureintro
    exact fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)
  | call x kids =>
    iintro -
    ipureintro
    exact fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)
  | record x els kids =>
    iintro -
    ipureintro
    exact fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)

/-- The memory can hold: a string literal has it. -/
theorem string_literal_has_it (s : GoString) :
    ⊢ ownAst (GF := GF) (.fields (interface.mkOk NodeValue.ty
      #(NodeValue.mk (interface.mkOk github_com.cedar_policy.cedar_go.types.String.ty #s))) []) := by
  unfold ownAst ownAsts
  isplitl []
  · ipureintro
    refine Fields.value _ (fun v h => ⟨_, (mkOk_val h).symm, fun w hw => ?_⟩)
      (fun v h => ⟨_, (mkOk_val h).symm, fun w hw => ⟨s, (mkOk_val hw).symm⟩⟩)
    exfalso
    have hty := mkOk_ty hw
    unfold github_com.cedar_policy.cedar_go.types.String.ty github_com.cedar_policy.cedar_go.types.EntityUID.ty at hty
    injection hty with hty
    simp at hty
  itrivial

/-! ## What the callback borrows

`ownVisited` asks for the sets on the two sides of a comparison, as `NodeTree`s. -/

mutual
def AstTree.sets : AstTree → NodeTree
  | .fields n _ => .leaf n
  | .set sl kids => .set sl (setsOf kids)
  | .call x _ => .leaf (interface.mkOk NodeTypeExtensionCall.ty #x)
  | .record x _ _ => .leaf (interface.mkOk NodeTypeRecord.ty #x)
def setsOf : List AstTree → List NodeTree
  | [] => []
  | t :: ts => t.sets :: setsOf ts
end

theorem sets_node (t : AstTree) : t.sets.node = t.root := by
  cases t <;> simp [AstTree.sets, NodeTree.node, AstTree.root]

theorem setsOf_nodes : ∀ ts : List AstTree, (setsOf ts).map NodeTree.node = ts.map AstTree.root
  | [] => by simp [setsOf]
  | t :: ts => by simp [setsOf, sets_node t, setsOf_nodes ts]

theorem ast_sets (t : AstTree) : ownAst (GF := GF) t ⊢ ownTree t.sets :=
  AstTree.rec (motive_1 := fun t => ownAst (GF := GF) t ⊢ ownTree t.sets) (motive_2 := fun ts => ownAsts (GF := GF) ts ⊢ ownForest (setsOf ts))
    (fun n kids _ => by
      unfold ownAst AstTree.sets ownTree
      iintro ⟨%h, -⟩
      ipureintro
      exact ⟨(fields_honest h).1, (fields_honest h).2.2⟩)
    (fun sl kids ih => by
      unfold ownAst AstTree.sets ownTree
      rw [setsOf_nodes]
      iintro ⟨Hsl, Hkids⟩
      isplitl [Hsl]
      · iexists DFrac.discard
        iexact Hsl
      iapply ih
      iexact Hkids)
    (fun x kids _ => by
      unfold AstTree.sets ownTree
      iintro -
      ipureintro
      exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩)
    (fun x els kids _ => by
      unfold AstTree.sets ownTree
      iintro -
      ipureintro
      exact ⟨fun v h => (by exfalso; ty_ne h), fun v h => (by ty_ne h)⟩)
    (by
      unfold ownAsts setsOf ownForest
      iintro H
      iexact H)
    (fun t ts ht hts => by
      unfold ownAsts setsOf ownForest
      iintro ⟨Ht, Hts⟩
      isplitl [Ht]
      · iapply ht
        iexact Ht
      iapply hts
      iexact Hts) t

/-- A node that holds no comparison lends nothing. -/
theorem visited_nothing {n : GoInterface} (h : NodeTyped n ∧ VariableTyped n ∧ AccessTyped n) (hv : Visited n none) :
    ⊢ ownVisited (GF := GF) n := by
  ihave Hl := noNode_own (GF := GF)
  ihave Hr := noNode_own (GF := GF)
  iapply (visited_none (GF := GF) (l := noNode) (r := noNode) h hv) $$ [Hl Hr]
  isplitr
  · iexact Hl
  iexact Hr

theorem fields_visited {n : GoInterface} {ks : List GoInterface} (hf : Fields n ks) (kids : List AstTree)
    (hk : kids.map AstTree.root = ks) (hn : n ≠ interface.nil) : ownAsts (GF := GF) kids ⊢ ownVisited n := by
  have honest := fields_honest hf
  -- the two sides of a comparison
  have pair : ∀ (l r : AstTree), kids = [l, r] → AccessTyped n → Visited n (some (l.sets, r.sets)) →
      ownAsts (GF := GF) kids ⊢ ownVisited n := by
    intro l r hkids ha hv
    subst hkids
    unfold ownAsts ownAsts ownAsts
    iintro ⟨#Hl, #Hr, -⟩
    ihave %hl := root_typed l $$ Hl
    ihave %hr := root_typed r $$ Hr
    iapply (visited_pair ⟨honest.1, honest.2.1, ha⟩ hv (by rw [sets_node, sets_node]; exact ⟨hl.2, hr.2⟩))
    isplitr
    · iapply (ast_sets l)
      iexact Hl
    iapply (ast_sets r)
    iexact Hr
  -- a node that lends nothing
  have alone : AccessTyped n → Visited n none → ownAsts (GF := GF) kids ⊢ ownVisited n := by
    intro ha hv
    iintro -
    iapply (visited_nothing ⟨honest.1, honest.2.1, ha⟩ hv)
  cases hf with
  | absent => exact absurd rfl hn
  | value x hx hs => exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)
  | var x => exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)
  | ifThenElse x => exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)
  | like x => exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)
  | is x =>
    obtain ⟨l, hl, hroot⟩ := map_one hk
    subst hl
    unfold ownAsts
    iintro ⟨#Hl, -⟩
    ihave %ht := root_typed l $$ Hl
    iapply (visited_nothing ⟨honest.1, honest.2.1, fun v h => (by exfalso; ty_ne h)⟩ (.is x rfl (hroot ▸ ht.2)))
  | isAndIn x =>
    obtain ⟨l, r, hkids, hl, hr⟩ := map_two hk
    exact pair l r hkids (fun v h => (by exfalso; ty_ne h)) (.isAndIn x _ _ rfl (by rw [sets_node, hl]) (by rw [sets_node, hr]))
  | binary n b hb =>
    obtain ⟨l, r, hkids, hl, hr⟩ := map_two hk
    cases hb with
    | equals x =>
      exact pair l r hkids (fun v h => (by exfalso; ty_ne h)) (.equals x _ _ rfl (by rw [sets_node, hl]) (by rw [sets_node, hr]))
    | notEquals x =>
      exact pair l r hkids (fun v h => (by exfalso; ty_ne h)) (.notEquals x _ _ rfl (by rw [sets_node, hl]) (by rw [sets_node, hr]))
    | isIn' x =>
      exact pair l r hkids (fun v h => (by exfalso; ty_ne h)) (.isIn' x _ _ rfl (by rw [sets_node, hl]) (by rw [sets_node, hr]))
    | _ => exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)
  | unary n u hu => cases hu <;> exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)
  | strOp n s hs =>
    obtain ⟨a, ha, hroot⟩ := map_one hk
    cases hs with
    | access x =>
      subst ha
      unfold ownAsts
      iintro ⟨#Ha, -⟩
      ihave %ht := root_typed a $$ Ha
      iapply (visited_nothing ⟨honest.1, honest.2.1, fun v h => ⟨x, (mkOk_val h).symm, hroot ▸ ht.2⟩⟩ (.access x rfl))
    | has x => exact alone (fun v h => (by exfalso; ty_ne h)) (by no_side)

/-- Every node lends what the callback of `principalIdentityNames` reads at it. -/
theorem ast_visited (t : AstTree) (hn : t.root ≠ interface.nil) : ownAst (GF := GF) t ⊢ ownVisited t.root := by
  cases t with
  | fields n kids =>
    unfold ownAst
    iintro ⟨%h, Hkids⟩
    simp only [AstTree.root]
    iapply (fields_visited h kids rfl hn)
    iexact Hkids
  | set sl kids =>
    iintro H
    ihave %h := root_typed (.set sl kids) $$ H
    iapply (visited_nothing ⟨h.1, h.2, fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)⟩ (by simp only [AstTree.root]; no_side))
  | call x kids =>
    iintro H
    ihave %h := root_typed (.call x kids) $$ H
    iapply (visited_nothing ⟨h.1, h.2, fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)⟩ (by simp only [AstTree.root]; no_side))
  | record x els kids =>
    iintro H
    ihave %h := root_typed (.record x els kids) $$ H
    iapply (visited_nothing ⟨h.1, h.2, fun v h => (by exfalso; simp only [AstTree.root] at h; ty_ne h)⟩ (by simp only [AstTree.root]; no_side))

/-! ## The conditions of a policy -/

/-- For each condition a tree of at most `w` nodes. -/
def astNodes (w : Nat) : List Condition → IProp GF
  | [] => iprop(True)
  | c :: cs => iprop((∃ t : AstTree, ⌜t.root = c.Body' ∧ t.size ≤ w⌝ ∗ ownAst t) ∗ astNodes w cs)

instance astNodes_persistent (w : Nat) : ∀ cs : List Condition, Persistent (astNodes (GF := GF) w cs)
  | [] => by unfold astNodes; infer_instance
  | c :: cs => by
    haveI := astNodes_persistent w cs
    unfold astNodes
    infer_instance

theorem astNodes_mem {w : Nat} {c : Condition} : ∀ {cs : List Condition}, c ∈ cs →
    astNodes (GF := GF) w cs ⊢ ∃ t : AstTree, ⌜t.root = c.Body' ∧ t.size ≤ w⌝ ∗ ownAst t
  | d :: cs, h => by
    unfold astNodes
    rcases List.mem_cons.mp h with h | h
    · subst h
      iintro ⟨Ht, -⟩
      iexact Ht
    · iintro ⟨-, Hcs⟩
      iapply (astNodes_mem h)
      iexact Hcs

/-- What a parsed policy owns beside its fields: at most `most / w` conditions, each of at most `w` nodes. -/
def parsedMemory (w most : Nat) : GoTree → IProp GF := policyMemory (astNodes w) (fun _ => w) most

end memory

end Perennial.CipherBridge
