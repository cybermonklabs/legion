/-
What the loop over the policies (`snapshot.go:77-115`) assumes of `ParsePolicy`, and the facts that carry
the loop's result from one row to the next when the parser chooses a new pointer for each policy.

`compile` stores the pointer that `ParsePolicy` returns, and `CompileRetainsExactly` speaks of stored
pointers through `scopesOf`. The pointer is new at each run, so nothing can say before the run which
scopes it will have. The premise says only which scopes a text can have, and the loop builds `scopesOf` as
it goes.
-/
module

public import CipherProof.Proof.RowViews
public import CipherProof.Proof.ErrorfRows
public import CipherProof.Proof.Covers
public import CipherProof.Proof.Scoped

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

/-! ## A new pointer's scopes, beside those of the pointers already stored -/

/-- `scopesOf` with the scopes `s` at the pointer `l`. -/
def scopesWith [GooseExts] (scopesOf : Loc → GoInterface × GoInterface) (l : Loc) (s : GoInterface × GoInterface) :
    Loc → GoInterface × GoInterface :=
  fun m => if m = l then s else scopesOf m

theorem scopesWith_same [GooseExts] (scopesOf : Loc → GoInterface × GoInterface) (l : Loc)
    (s : GoInterface × GoInterface) : scopesWith scopesOf l s l = s := by
  simp [scopesWith]

theorem scopesWith_other [GooseExts] (scopesOf : Loc → GoInterface × GoInterface) {l m : Loc}
    (s : GoInterface × GoInterface) (h : m ≠ l) : scopesWith scopesOf l s m = scopesOf m := by
  simp [scopesWith, h]

/-- What a view retains does not change when a pointer that no policy has gets scopes. -/
theorem retains_scopesWith [GooseExts] [GoGlobalContext] {k : GoResourceKey}
    {scopesOf : Loc → GoInterface × GoInterface} {policies view : GMap GoPolicyID Loc} {l : Loc}
    (s : GoInterface × GoInterface) (hnew : ∀ id m, policies !! id = some m → m ≠ l)
    (h : RetainsExactlyGo k scopesOf policies view) :
    RetainsExactlyGo k (scopesWith scopesOf l s) policies view := by
  refine ⟨h.1, fun id m hm => ?_⟩
  rw [scopesWith_other scopesOf s (hnew id m hm)]
  exact h.2 id m hm

/-- Nor does what the stored policies are. `reads text s` says that a policy with this text has these
scopes, and a stored pointer parses to a text when the text reads as the scopes the pointer has. -/
theorem policiesAreRows_scopesWith [GooseExts] {reads : GoString → GoInterface × GoInterface → Prop}
    {scopesOf : Loc → GoInterface × GoInterface} {rows : List (GoPolicyID × GoString)}
    {policies : GMap GoPolicyID Loc} {l : Loc} (s : GoInterface × GoInterface)
    (hnew : ∀ id m, policies !! id = some m → m ≠ l)
    (h : PoliciesAreRows (fun text m => reads text (scopesOf m)) rows policies) :
    PoliciesAreRows (fun text m => reads text (scopesWith scopesOf l s m)) rows policies := by
  refine ⟨fun id m hm => ?_, fun id text hr => ?_⟩
  · obtain ⟨text, hr, hp⟩ := h.1 id m hm
    exact ⟨text, hr, by simpa only [scopesWith_other scopesOf s (hnew id m hm)] using hp⟩
  · obtain ⟨m, hm, hp⟩ := h.2 id text hr
    exact ⟨m, hm, by simpa only [scopesWith_other scopesOf s (hnew id m hm)] using hp⟩

/-- A control: with a stored pointer in place of a new one the step is false. The stored policy keeps its
place in a view that its old scopes put it in, and its new scopes would take it out. -/
theorem retains_scopesWith_needs_new [GooseExts] [GoGlobalContext] {k : GoResourceKey}
    {scopesOf : Loc → GoInterface × GoInterface} {id : GoPolicyID} {l : Loc} {s : GoInterface × GoInterface}
    (hold : GoKeeps k (scopesOf l)) (hs : ¬ GoKeeps k s) :
    RetainsExactlyGo k scopesOf (<[id := l]> ∅) (<[id := l]> ∅) ∧
      ¬ RetainsExactlyGo k (scopesWith scopesOf l s) (<[id := l]> ∅) (<[id := l]> ∅) := by
  have hget : (<[id := l]> (∅ : GMap GoPolicyID Loc)).lookup id = some l := by
    simp [GMap.lookup_insert_eq_iff]
  constructor
  · refine ⟨fun _ _ h => h, fun id' m hm => ⟨fun _ => ?_, fun _ => hm⟩⟩
    by_cases h : id' = id
    · subst h
      rw [hget] at hm
      cases hm
      exact hold
    · have h' : ¬ id = id' := fun e => h e.symm
      simp only [GMap.lookup_insert_eq_iff, if_neg h', GMap.lookup_empty] at hm
      exact absurd hm (by simp)
  · intro h
    have := (h.2 id l hget).mp hget
    rw [scopesWith_same] at this
    exact hs this

/-! ## What the loop owns of a policy, and what `ParsePolicy` gives -/

section owned
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]

/-- The Go policy tree, `x/exp/ast.Policy`. -/
abbrev GoTree := github_com.cedar_policy.cedar_go.x.exp.ast.Policy

/-- The `*cedar.Policy` at `l` is owned with its tree `t`. `compile` reads every field of the tree but its
position, whose offset is here because it shows that no second policy is at `l`.

`own t` is the rest of the tree's memory: the arrays of its annotations and conditions, and what the
conditions' nodes point at. `annotations` and the walk over the conditions read it, and nothing here says what
it is. A premise that left it out would be false of them. -/
def ownPolicy (own : GoTree → IProp GF) (l : Loc) (t : GoTree) : IProp GF :=
  iprop(∃ tl : Loc,
    structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" l ↦ tl ∗
    structFieldRef GoTree go!"Effect" tl ↦ t.Effect' ∗
    structFieldRef GoTree go!"Annotations" tl ↦ t.Annotations' ∗
    structFieldRef GoTree go!"Principal" tl ↦ t.Principal' ∗
    structFieldRef GoTree go!"Action" tl ↦ t.Action' ∗
    structFieldRef GoTree go!"Resource" tl ↦ t.Resource' ∗
    structFieldRef GoTree go!"Conditions" tl ↦ t.Conditions' ∗
    structFieldRef github_com.cedar_policy.cedar_go.x.exp.ast.Position go!"Offset"
      (structFieldRef GoTree go!"Position" tl) ↦ t.Position'.Offset' ∗
    own t)

/-- One address holds one policy. -/
theorem ownPolicy_false (own : GoTree → IProp GF) (l : Loc) (t u : GoTree) :
    ownPolicy own l t ∗ ownPolicy own l u ⊢ False := by
  unfold ownPolicy
  iintro ⟨⟨%tl, Ha, -, -, -, -, -, -, Ho, -⟩, ⟨%tl', Ha', -, -, -, -, -, -, Ho', -⟩⟩
  ihave %h := typedPointsto_agree_wand _ _ _ tl tl' $$ Ha Ha'
  subst h
  iapply (typedPointsto_own_false (by decide) _ _ _ (DFrac.own 1)) $$ [$Ho $Ho']

/-- The stored policies, each owned with its tree. -/
def ownStored (own : GoTree → IProp GF) (policies : GMap GoPolicyID Loc) (trees : GoPolicyID → GoTree) : IProp GF :=
  iprop([∗map] id ↦ l ∈ policies, ownPolicy own l (trees id))

/-- A policy beside the stored ones is at none of their addresses. -/
theorem ownStored_new (own : GoTree → IProp GF) (policies : GMap GoPolicyID Loc) (trees : GoPolicyID → GoTree)
    (l : Loc) (t : GoTree) :
    ownStored own policies trees ∗ ownPolicy own l t ⊢ ⌜∀ id m, policies !! id = some m → m ≠ l⌝ := by
  iintro ⟨Hall, Hnew⟩ %id %m %hm %heq
  subst heq
  unfold ownStored
  icases (Iris.BI.BigSepM.bigSepM_delete (m := policies) (i := id) (x := m)
    (Φ := fun (j : GoPolicyID) (w : Loc) => ownPolicy own w (trees j)) hm).1 $$ Hall with ⟨Hold, -⟩
  iapply (ownPolicy_false own m (trees id) t) $$ [$Hold $Hnew]

/-- One stored policy, to read and to give back. -/
theorem ownStored_borrow (own : GoTree → IProp GF) (policies : GMap GoPolicyID Loc) (trees : GoPolicyID → GoTree)
    (id : GoPolicyID) (l : Loc) (h : policies !! id = some l) :
    ownStored own policies trees ⊢
      ownPolicy own l (trees id) ∗ (ownPolicy own l (trees id) -∗ ownStored own policies trees) := by
  have hsplit := Iris.BI.BigSepM.bigSepM_delete (m := policies) (i := id) (x := l)
    (Φ := fun (j : GoPolicyID) (w : Loc) => ownPolicy own w (trees j)) h
  iintro Hall
  unfold ownStored
  icases hsplit.1 $$ Hall with ⟨Hone, Hrest⟩
  iframe Hone
  iintro Hone
  iapply hsplit.2
  iframe

/-- Each scope of the tree holds a value of the type that it says. That is Go's type system, and it is a premise
here and nowhere else: `scopeCovers` reads all six forms of the action and the resource scope, and `scopedEntity`
three of the principal's. -/
def TreeTyped (t : GoTree) : Prop :=
  ScopeCoversTyped t.Action' ∧ ScopeCoversTyped t.Resource' ∧ ScopeNodeTyped t.Principal'

theorem scopeTyped_of_covers {g : GoInterface} (h : ScopeCoversTyped g) : ScopeTyped g := by
  intro v hv
  obtain ⟨x, hx⟩ := h.2.1 v hv
  exact ⟨x.Entity', hx⟩

/-- What `ParsePolicy(id, text)` returns: a policy with that id, whose scopes the text can have, owned
with its tree; or an error that `fmt` can print. `reads text s` says that the text can have the scopes `s`. -/
def parsedOwns (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop) (id text : GoString)
    (pv : Policy) (err : GoInterface) : IProp GF :=
  iprop((⌜err = interface.nil ∧ pv.id' = id⌝ ∗ ∃ t : GoTree,
      ⌜reads text (t.Action', t.Resource') ∧ TreeTyped t⌝ ∗ ownPolicy own pv.cedar' t) ∨
    ∃ e : GoInterfaceOk, ⌜err = interface.ok e⌝ ∗ PrintableError e)

/-- The premise about a function `parse` in the place of `ParsePolicy`. It is a premise: nothing here says
that cedar-go's parser meets it. `short` says for
which texts: a bound on the text is what bounds the groups that its policy can name. -/
def ParsesAs (parse : val) (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (short : GoString → Prop) : Prop :=
  ∀ id text : GoString, short text →
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (App (Val parse) (Val #id)) (Val #text))
    {{ (pv : Policy) (err : GoInterface), RET (PairV #pv #err); parsedOwns own reads id text pv err }}

/-! ## The premise can hold -/

/-- The scope that covers everything, as `principal`, `action` or `resource` alone gives it. -/
abbrev allScope : GoInterface :=
  interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty
    #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.mk)

/-- A tree whose three scopes cover everything, with no annotation and no condition. -/
def allTree : GoTree :=
  { (zero_val GoTree) with Principal' := allScope, Action' := allScope, Resource' := allScope }

/-- A stand-in for `ParsePolicy` that answers each text with a new policy of the tree `allTree`. It is no
parser. It is here to show that a function can meet `ParsesAs`. -/
def parseAll : val :=
  LamV "id" (Lam "text"
    (Let "t" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty))) (Val #allTree))
    (Let "c" (App (Val (GoInstruction (GoAlloc github_com.cedar_policy.cedar_go.Policy.ty)))
        (App (Val (GoInstruction (GoZeroVal github_com.cedar_policy.cedar_go.Policy.ty))) (Val #())))
    (Seq (App (Val (GoInstruction (GoStore
          (go.GoType.PointerType github_com.cedar_policy.cedar_go.x.exp.ast.Policy.ty))))
        (Pair (App (Val (GoInstruction (StructFieldRef github_com.cedar_policy.cedar_go.Policy.ty go!"ast"))) (Var "c"))
          (Var "t")))
    (Pair (App (Val (GoInstruction (CompositeLiteral Policy.ty)))
        (LiteralValue [(KeyedElement (some (KeyField go!"id")) (ElementExpression go.string (Var "id"))),
          (KeyedElement (some (KeyField go!"cedar"))
            (ElementExpression (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty) (Var "c")))]))
      (Val #interface.nil))))))

/-- `allScope` is of no other type, so what an honest type asks of the others does not touch it. -/
theorem allScope_other {t : go.GoType} (h : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠ t) (v : val) :
    allScope ≠ interface.mkOk t v :=
  fun e => h (congrArg (fun g : GoInterface => match g with | .ok i => i.ty | .nil => go.string) e)

theorem allTree_typed : TreeTyped allTree := by
  have hin : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIn.ty
    intro h; injection h with h; simp at h
  have hset : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty
    intro h; injection h with h; simp at h
  have his : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIs.ty
    intro h; injection h with h; simp at h
  have hisin : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty ≠
      github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty := by
    unfold github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeAll.ty github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeIsIn.ty
    intro h; injection h with h; simp at h
  have hcovers : ScopeCoversTyped allScope :=
    ⟨fun v h => by cases h; exact ⟨_, rfl⟩, fun v h => absurd h (allScope_other all_ne_eq v),
      fun v h => absurd h (allScope_other hin v), fun v h => absurd h (allScope_other hset v),
      fun v h => absurd h (allScope_other his v), fun v h => absurd h (allScope_other hisin v)⟩
  exact ⟨hcovers, hcovers, scopeTyped_of_covers hcovers, fun v h => absurd h (allScope_other hin v),
    fun v h => absurd h (allScope_other hisin v)⟩

/-- `ParsesAs` is met by a function that makes a policy, so what is proved under it is not empty. `own` can be
anything that holds of `allTree`, as the ownership of its two empty slices does. -/
theorem parseAll_parsesAs (own : GoTree → IProp GF) (hown : ⊢ own allTree) (short : GoString → Prop) :
    ParsesAs parseAll own (fun _ scopes => scopes = (allScope, allScope)) short := by
  intro id text _
  iintro %Φ - HΦ
  unfold parseAll
  wp_call
  wp_auto
  iStructNamed t
  iStructNamed c
  iStructNamed Position
  iapply HΦ
  unfold parsedOwns
  ileft
  isplitr
  · ipureintro; exact ⟨rfl, rfl⟩
  iexists allTree
  isplitr
  · ipureintro; exact ⟨rfl, allTree_typed⟩
  unfold ownPolicy
  iexists t_ptr
  iframe
  iapply hown

end owned

end Perennial.CipherBridge
