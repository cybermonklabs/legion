/-
**A draft: Lean has not accepted this file yet, so it shows nothing until it has.**

`xast.Inspect` (cedar-go v1.9.4, `inspect.go:7-19`, and the `inspect` methods in `node.go`) meets `WalksNodes`: over a condition's body it
calls `fn` on honest nodes alone, at most as many times as the body has nodes, and leaves the nodes as they are. So this premise of `wp_compile_retains`
holds of the Go's own function, with the memory of `Proof/AstMemory.lean`.

It needs the translation of `x/exp/ast` in which `Inspect`, `inspectNode` and the twelve `inspect` methods have bodies. It has no premise
about any function but `fn`, which is `WalksNodes`'s own. It does not say that every node is visited: `fn` may answer false, and
`compile`'s result does not need it.
-/
module

public import CipherProof.Proof.AstMemory
public import CipherProof.Proof.SliceRange

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.cedar_policy.cedar_go.x.exp.ast (BinaryNode UnaryNode StrOpNode NodeTypeLike NodeTypeIs NodeTypeIsIn NodeTypeIfThenElse
  NodeTypeExtensionCall NodeTypeRecord RecordElementNode NodeTypeSet NodeTypeVariable NodeValue)

section walk
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- `inspectNode(n, fn)`, where `n` is the root of `t`: it takes the room of the nodes of `t`. -/
def WalksAt (fn : GoFunc) (I : Nat → IProp GF) (n : GoInterface) (t : AstTree) : Prop :=
  ∀ m : Nat, {{ I (m + t.size) ∗ ownAst t }}
    (App (App (Val (@! github_com.cedar_policy.cedar_go.x.exp.ast.inspectNode)) (Val #n)) (Val #fn)) {{ RET #(); I m }}

/-- The value `inspect`, given `fn`, walks the children `kids`. -/
def WalksKids (fn : GoFunc) (I : Nat → IProp GF) (inspect : val) (kids : List AstTree) : Prop :=
  ∀ m : Nat, {{ I (m + sizes kids) ∗ ownAsts kids }} (App (Val inspect) (Val #fn)) {{ RET #(); I m }}

set_option hygiene false in
/-- The next step is `inspectNode` on the root of the tree that `Ht` owns. `ih` says what it does, with room for `m` left after it. -/
local macro "visit_kid " ih:term:max m:term:max Ht:ident : tactic => `(tactic| (
  wp_apply ($ih $m) $$ [HI] as HI
  · isplitl [HI]
    · iexact HI
    iexact $Ht
  try wp_auto))

/-! ## The methods of the three structs that the others embed, and of the nodes that have their own -/

theorem binary_walks (fn : GoFunc) (I : Nat → IProp GF) (b : BinaryNode) (l r : AstTree) (hl : WalksAt fn I b.Left' l)
    (hr : WalksAt fn I b.Right' r) : WalksKids fn I #(methods BinaryNode.ty go!"inspect" #b) [l, r] := by
  intro m
  have hroom : m + sizes [l, r] = (m + r.size) + l.size := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts ownAsts
  iintro %Φ ⟨HI, #Hl, #Hr, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  visit_kid hl (m + r.size) Hl
  visit_kid hr m Hr
  iapply HΦ
  iexact HI

theorem unary_walks (fn : GoFunc) (I : Nat → IProp GF) (u : UnaryNode) (a : AstTree) (ha : WalksAt fn I u.Arg' a) :
    WalksKids fn I #(methods UnaryNode.ty go!"inspect" #u) [a] := by
  intro m
  have hroom : m + sizes [a] = m + a.size := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts
  iintro %Φ ⟨HI, #Ha, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  visit_kid ha m Ha
  iapply HΦ
  iexact HI

theorem strOp_walks (fn : GoFunc) (I : Nat → IProp GF) (s : StrOpNode) (a : AstTree) (ha : WalksAt fn I s.Arg' a) :
    WalksKids fn I #(methods StrOpNode.ty go!"inspect" #s) [a] := by
  intro m
  have hroom : m + sizes [a] = m + a.size := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts
  iintro %Φ ⟨HI, #Ha, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  visit_kid ha m Ha
  iapply HΦ
  iexact HI

theorem like_walks (fn : GoFunc) (I : Nat → IProp GF) (x : NodeTypeLike) (a : AstTree) (ha : WalksAt fn I x.Arg' a) :
    WalksKids fn I #(methods NodeTypeLike.ty go!"inspect" #x) [a] := by
  intro m
  have hroom : m + sizes [a] = m + a.size := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts
  iintro %Φ ⟨HI, #Ha, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  visit_kid ha m Ha
  iapply HΦ
  iexact HI

theorem is_walks (fn : GoFunc) (I : Nat → IProp GF) (x : NodeTypeIs) (a : AstTree) (ha : WalksAt fn I x.Left' a) :
    WalksKids fn I #(methods NodeTypeIs.ty go!"inspect" #x) [a] := by
  intro m
  have hroom : m + sizes [a] = m + a.size := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts
  iintro %Φ ⟨HI, #Ha, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  visit_kid ha m Ha
  iapply HΦ
  iexact HI

theorem isIn_walks (fn : GoFunc) (I : Nat → IProp GF) (x : NodeTypeIsIn) (l r : AstTree) (hl : WalksAt fn I x.NodeTypeIs'.Left' l)
    (hr : WalksAt fn I x.Entity' r) : WalksKids fn I #(methods NodeTypeIsIn.ty go!"inspect" #x) [l, r] := by
  intro m
  have hroom : m + sizes [l, r] = (m + r.size) + sizes [l] := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts ownAsts
  iintro %Φ ⟨HI, #Hl, #Hr, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  -- the embedded `NodeTypeIs` walks its own child
  wp_apply (is_walks fn I x.NodeTypeIs' l hl (m + r.size)) $$ [HI] as HI
  · isplitl [HI]
    · iexact HI
    unfold ownAsts ownAsts
    isplitr
    · iexact Hl
    itrivial
  try wp_auto
  visit_kid hr m Hr
  iapply HΦ
  iexact HI

theorem ifThenElse_walks (fn : GoFunc) (I : Nat → IProp GF) (x : NodeTypeIfThenElse) (a b c : AstTree) (ha : WalksAt fn I x.If' a)
    (hb : WalksAt fn I x.Then' b) (hc : WalksAt fn I x.Else' c) :
    WalksKids fn I #(methods NodeTypeIfThenElse.ty go!"inspect" #x) [a, b, c] := by
  intro m
  have hroom : m + sizes [a, b, c] = ((m + c.size) + b.size) + a.size := by simp only [sizes]; omega
  rw [hroom]
  unfold ownAsts ownAsts ownAsts ownAsts
  iintro %Φ ⟨HI, #Ha, #Hb, #Hc, -⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  visit_kid ha ((m + c.size) + b.size) Ha
  visit_kid hb (m + c.size) Hb
  visit_kid hc m Hc
  iapply HΦ
  iexact HI

/-! ## A node with its children in its fields -/

set_option hygiene false in
/-- A node that embeds a struct has the struct's `inspect`: the call goes to the embedded value. -/
local macro "embedded " h:term:max : tactic => `(tactic| (
  intro m
  iintro %Φ ⟨HI, Hkids⟩ HΦ
  wp_method_call
  wp_call
  try wp_auto
  wp_apply ($h m) $$ [HI Hkids] as HI
  · iframe
  try wp_auto
  iapply HΦ
  iexact HI))

theorem fields_walks (fn : GoFunc) (I : Nat → IProp GF) {n : GoInterface} {ks : List GoInterface} (hf : Fields n ks)
    (kids : List AstTree) (hk : kids.map AstTree.root = ks) (ih : ∀ t ∈ kids, WalksAt fn I t.root t) (i : GoInterfaceOk)
    (hi : n = interface.ok i) : WalksKids fn I #(methods i.ty go!"inspect" i.v) kids := by
  cases hf with
  | absent => cases hi
  | value x hx hs =>
    cases hi
    have hnil : kids = [] := by simpa using hk
    subst hnil
    intro m
    iintro %Φ ⟨HI, -⟩ HΦ
    wp_method_call
    wp_call
    try wp_auto
    iapply HΦ
    simp only [sizes, Nat.add_zero]
    iexact HI
  | var x =>
    cases hi
    have hnil : kids = [] := by simpa using hk
    subst hnil
    intro m
    iintro %Φ ⟨HI, -⟩ HΦ
    wp_method_call
    wp_call
    try wp_auto
    iapply HΦ
    simp only [sizes, Nat.add_zero]
    iexact HI
  | ifThenElse x =>
    cases hi
    obtain ⟨a, b, c, hkids, ha, hb, hc⟩ := map_three hk
    subst hkids
    exact ifThenElse_walks fn I x a b c (ha ▸ ih a (by simp)) (hb ▸ ih b (by simp)) (hc ▸ ih c (by simp))
  | like x =>
    cases hi
    obtain ⟨a, hkids, ha⟩ := map_one hk
    subst hkids
    exact like_walks fn I x a (ha ▸ ih a (by simp))
  | is x =>
    cases hi
    obtain ⟨a, hkids, ha⟩ := map_one hk
    subst hkids
    exact is_walks fn I x a (ha ▸ ih a (by simp))
  | isAndIn x =>
    cases hi
    obtain ⟨l, r, hkids, hl, hr⟩ := map_two hk
    subst hkids
    exact isIn_walks fn I x l r (hl ▸ ih l (by simp)) (hr ▸ ih r (by simp))
  | binary n b hb =>
    obtain ⟨l, r, hkids, hl, hr⟩ := map_two hk
    subst hkids
    have h := binary_walks fn I b l r (hl ▸ ih l (by simp)) (hr ▸ ih r (by simp))
    cases hb <;> cases hi <;> embedded h
  | unary n u hu =>
    obtain ⟨a, hkids, ha⟩ := map_one hk
    subst hkids
    have h := unary_walks fn I u a (ha ▸ ih a (by simp))
    cases hu <;> cases hi <;> embedded h
  | strOp n s hs =>
    obtain ⟨a, hkids, ha⟩ := map_one hk
    subst hkids
    have h := strOp_walks fn I s a (ha ▸ ih a (by simp))
    cases hs <;> cases hi <;> embedded h

/-! ## A node with its children in an array -/

set_option hygiene false in
/-- One turn of the loop, whose element is the root of `t`, the child number `k`. -/
local macro "one_turn" : tactic => `(tactic| (
  iintro ⟨#Hkids, HI, fn, ⟨%old, loopvar⟩⟩
  wp_auto
  rw [sizes_drop ht, show m + (t.size + sizes (kids.drop ((sint.Z k).toNat + 1))) = (m + sizes (kids.drop ((sint.Z k).toNat + 1))) + t.size by omega]
  ihave #Ht := (ownAsts_mem (GF := GF) (List.mem_of_getElem? ht)) $$ Hkids
  visit_kid hw (m + sizes (kids.drop ((sint.Z k).toNat + 1))) Ht
  simp only [sliceStepPost]
  ileft
  isplitr
  · ipureintro
    exact Or.inl trivial
  iframe
  try iexact Hkids))

attribute [-instance] pure_wp_slice_for_range in
theorem set_walks (fn : GoFunc) (I : Nat → IProp GF) (sl : GoSlice) (kids : List AstTree) (ih : ∀ t ∈ kids, WalksAt fn I t.root t) :
    ∀ m : Nat, {{ I (m + sizes kids) ∗ ownAst (.set sl kids) }}
      (App (Val #(methods setTy go!"inspect" #(NodeTypeSet.mk sl))) (Val #fn)) {{ RET #(); I m }} := by
  intro m
  unfold ownAst
  iintro %Φ ⟨HI, #Hsl, #Hkids⟩ HΦ
  wp_method_call
  wp_call
  wp_auto
  wp_bind (App (App (Val (slice.forRange github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty)) _) _)
  iapply (wp_slice_for_range sl (kids.map AstTree.root) DFrac.discard
    (fun k => iprop(ownAsts kids ∗ I (m + sizes (kids.drop k)) ∗ fn_ptr ↦ fn ∗ (∃ n : GoInterface, e_ptr ↦ n))) _ _ rfl
    (fun k c hk hc => ?step)) $$ Hsl [HI fn e]
  case step =>
    rw [List.getElem?_map] at hc
    obtain ⟨t, ht, rfl⟩ := Option.map_eq_some_iff.mp hc
    have hw := ih t (List.mem_of_getElem? ht)
    one_turn
  · simp only [List.drop_zero]
    iframe
    try iexact Hkids
  iintro ⟨-, HI, fn, ⟨%last, e⟩⟩ -
  try wp_auto
  iapply HΦ
  rw [List.length_map, List.drop_length]
  simp only [sizes, Nat.add_zero]
  iexact HI

attribute [-instance] pure_wp_slice_for_range in
theorem call_walks (fn : GoFunc) (I : Nat → IProp GF) (x : NodeTypeExtensionCall) (kids : List AstTree)
    (ih : ∀ t ∈ kids, WalksAt fn I t.root t) :
    ∀ m : Nat, {{ I (m + sizes kids) ∗ ownAst (.call x kids) }}
      (App (Val #(methods NodeTypeExtensionCall.ty go!"inspect" #x)) (Val #fn)) {{ RET #(); I m }} := by
  intro m
  unfold ownAst
  iintro %Φ ⟨HI, #Hsl, #Hkids⟩ HΦ
  wp_method_call
  wp_call
  wp_auto
  wp_bind (App (App (Val (slice.forRange github_com.cedar_policy.cedar_go.x.exp.ast.IsNode.ty)) _) _)
  iapply (wp_slice_for_range x.Args' (kids.map AstTree.root) DFrac.discard
    (fun k => iprop(ownAsts kids ∗ I (m + sizes (kids.drop k)) ∗ fn_ptr ↦ fn ∗ (∃ n : GoInterface, a_ptr ↦ n))) _ _ rfl
    (fun k c hk hc => ?step)) $$ Hsl [HI fn a]
  case step =>
    rw [List.getElem?_map] at hc
    obtain ⟨t, ht, rfl⟩ := Option.map_eq_some_iff.mp hc
    have hw := ih t (List.mem_of_getElem? ht)
    one_turn
  · simp only [List.drop_zero]
    iframe
    try iexact Hkids
  iintro ⟨-, HI, fn, ⟨%last, a⟩⟩ -
  try wp_auto
  iapply HΦ
  rw [List.length_map, List.drop_length]
  simp only [sizes, Nat.add_zero]
  iexact HI

attribute [-instance] pure_wp_slice_for_range in
theorem record_walks (fn : GoFunc) (I : Nat → IProp GF) (x : NodeTypeRecord) (els : List RecordElementNode) (kids : List AstTree)
    (ih : ∀ t ∈ kids, WalksAt fn I t.root t) :
    ∀ m : Nat, {{ I (m + sizes kids) ∗ ownAst (.record x els kids) }}
      (App (Val #(methods NodeTypeRecord.ty go!"inspect" #x)) (Val #fn)) {{ RET #(); I m }} := by
  intro m
  unfold ownAst
  iintro %Φ ⟨HI, #Hsl, %hels, #Hkids⟩ HΦ
  have hlen : els.length = kids.length := by simpa using congrArg List.length hels
  wp_method_call
  wp_call
  wp_auto
  wp_bind (App (App (Val (slice.forRange RecordElementNode.ty)) _) _)
  iapply (wp_slice_for_range x.Elements' els DFrac.discard
    (fun k => iprop(ownAsts kids ∗ I (m + sizes (kids.drop k)) ∗ fn_ptr ↦ fn ∗ (∃ el : RecordElementNode, e_ptr ↦ el))) _ _ rfl
    (fun k c hk hc => ?step)) $$ Hsl [HI fn e]
  case step =>
    have hkid : (kids.map AstTree.root)[(sint.Z k).toNat]? = some c.Value' := by rewrite [← hels, List.getElem?_map, hc]; rfl
    rw [List.getElem?_map] at hkid
    obtain ⟨t, ht, hroot⟩ := Option.map_eq_some_iff.mp hkid
    have hw : WalksAt fn I c.Value' t := hroot ▸ ih t (List.mem_of_getElem? ht)
    one_turn
  · simp only [List.drop_zero]
    iframe
    try iexact Hkids
  iintro ⟨-, HI, fn, ⟨%last, e⟩⟩ -
  try wp_auto
  iapply HΦ
  rw [hlen, List.drop_length]
  simp only [sizes, Nat.add_zero]
  iexact HI

/-! ## Every node, to any depth -/

/-- The node's own `inspect`, given that `inspectNode` does what it should on its children. -/
theorem inspect_kids (fn : GoFunc) (I : Nat → IProp GF) (t : AstTree) (ih : ∀ k ∈ t.kids, WalksAt fn I k.root k) (i : GoInterfaceOk)
    (hi : t.root = interface.ok i) (m : Nat) :
    {{ I (m + sizes t.kids) ∗ ownAst t }} (App (Val #(methods i.ty go!"inspect" i.v)) (Val #fn)) {{ RET #(); I m }} := by
  cases t with
  | fields n kids =>
    simp only [AstTree.kids]
    unfold ownAst
    iintro %Φ ⟨HI, %hf, Hkids⟩ HΦ
    iapply (fields_walks fn I hf kids rfl ih i hi m) $$ [HI Hkids]
    · iframe
    iexact HΦ
  | set sl kids =>
    simp only [AstTree.root] at hi
    cases hi
    exact set_walks fn I sl kids ih m
  | call x kids =>
    simp only [AstTree.root] at hi
    cases hi
    exact call_walks fn I x kids ih m
  | record x els kids =>
    simp only [AstTree.root] at hi
    cases hi
    exact record_walks fn I x els kids ih m

theorem node_walks (fn : GoFunc) (I : Nat → IProp GF) (hdown : ∀ n m : Nat, m ≤ n → I n ⊢ I m)
    (hfn : ∀ (n : Nat) (node : GoInterface), NodeTyped node →
      {{ I (n + 1) ∗ ownVisited node }} (App (Val #fn) (Val #node)) {{ (b : Bool), RET #b; I n ∗ ownVisited node }})
    (t : AstTree) (ih : ∀ k ∈ t.kids, WalksAt fn I k.root k) : WalksAt fn I t.root t := by
  intro m
  have hroom : m + t.size = (m + sizes t.kids) + 1 := by rw [size_kids]; omega
  rw [hroom]
  iintro %Φ ⟨HI, #Ht⟩ HΦ
  cases hroot : t.root with
  | nil =>
    wp_func_call
    wp_call
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_true, eq_self])
    iapply HΦ
    iapply (hdown (m + sizes t.kids + 1) m (by omega))
    iexact HI
  | ok i =>
    have hlend := ast_visited (GF := GF) t (by rw [hroot]; intro h; cases h)
    rw [hroot] at hlend
    ihave Hv := hlend $$ Ht
    ihave %hty := root_typed t $$ Ht
    rw [hroot] at hty
    wp_func_call
    wp_call
    repeat' (first | wp_auto | simp only [↓reduceIte, _root_.decide_false, reduceCtorEq])
    wp_apply (hfn (m + sizes t.kids) (interface.ok i) hty.1) $$ [HI Hv] as %b ⟨HI, -⟩
    · iframe
    cases b with
    | false =>
      wp_auto
      iapply HΦ
      iapply (hdown (m + sizes t.kids) m (by omega))
      iexact HI
    | true =>
      wp_auto
      wp_apply (inspect_kids fn I t ih i hroot m) $$ [HI] as HI
      · isplitl [HI]
        · iexact HI
        iexact Ht
      try wp_auto
      iapply HΦ
      iexact HI

theorem tree_walks (fn : GoFunc) (I : Nat → IProp GF) (hdown : ∀ n m : Nat, m ≤ n → I n ⊢ I m)
    (hfn : ∀ (n : Nat) (node : GoInterface), NodeTyped node →
      {{ I (n + 1) ∗ ownVisited node }} (App (Val #fn) (Val #node)) {{ (b : Bool), RET #b; I n ∗ ownVisited node }})
    (t : AstTree) : WalksAt fn I t.root t :=
  AstTree.rec (motive_1 := fun t => WalksAt fn I t.root t) (motive_2 := fun ts => ∀ t ∈ ts, WalksAt fn I t.root t)
    (fun n kids ih => node_walks fn I hdown hfn (.fields n kids) ih)
    (fun sl kids ih => node_walks fn I hdown hfn (.set sl kids) ih)
    (fun x kids ih => node_walks fn I hdown hfn (.call x kids) ih)
    (fun x els kids ih => node_walks fn I hdown hfn (.record x els kids) ih)
    (fun t h => by simp at h)
    (fun s ts hs hts t h => by
      rcases List.mem_cons.mp h with h | h
      · exact h ▸ hs
      · exact hts t h) t

/-- `Inspect` meets the premise. -/
theorem inspect_walks (w : Nat) :
    WalksNodes (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) (astNodes w) (fun _ => w) ownVisited := by
  intro cs c hc nd hnd fn I hdown hfn n
  iintro %Φ ⟨HI, #Hcs⟩ HΦ
  icases (astNodes_mem hc) $$ Hcs with ⟨%t, %ht, #Ht⟩
  have hwalk : WalksAt fn I nd.v' t := by rw [hnd, ← ht.1]; exact tree_walks fn I hdown hfn t
  wp_func_call
  wp_call
  wp_auto
  wp_apply (hwalk n) $$ [HI] as HI
  · isplitl [HI]
    · iapply (hdown (n + w) (n + t.size) (by have := ht.2; omega))
      iexact HI
    iexact Ht
  try wp_auto
  iapply HΦ
  isplitl [HI]
  · iexact HI
  iexact Hcs

end walk

end Perennial.CipherBridge
