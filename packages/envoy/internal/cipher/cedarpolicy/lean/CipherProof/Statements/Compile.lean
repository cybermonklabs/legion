/-
Specification source: cedar-policy/cedar-spec at revision
031ba9512ee863f709a3497b19133da7186c64ab, directory `cedar-lean`
(https://github.com/cedar-policy/cedar-spec).

Translation source: Goose of mit-pdos/perennial at revision
24604b5c9a029cf90b704f82d77e6d650a203e43, over `internal/cipher/cedarpolicy` and the part of
github.com/cedar-policy/cedar-go v1.9.4 that package names.
-/

module

public import CipherProof.Statements.Bridge
public import Envoy.Code.github_com.sjawhar.envoy.internal.cipher.cedarpolicy

@[expose] public section

namespace Perennial.CipherBridge

open Cedar.Spec

section rel
variable [GooseExts] [GoGlobalContext]

/-- A policy id: `types.PolicyID`, which is a Go string. -/
abbrev GoPolicyID : Type := github_com.cedar_policy.cedar_go.types.PolicyID

/-- The key of `Compiled.resourceViews`: the action and the resource of one view. -/
abbrev GoResourceKey : Type :=
  github_com.sjawhar.envoy.internal.cipher.cedarpolicy.resourceKey

/-! The Goose structures carry no `DecidableEq`, and a statement over Go map keys needs one. -/

instance : DecidableEq GoEntityUID := fun a b =>
  decidable_of_iff (a.Type' = b.Type' ∧ a.ID' = b.ID') (by
    constructor
    · rintro ⟨h₁, h₂⟩
      obtain ⟨t₁, i₁⟩ := a
      obtain ⟨t₂, i₂⟩ := b
      simp_all
    · rintro rfl
      exact ⟨rfl, rfl⟩)

instance : DecidableEq GoResourceKey := fun a b =>
  decidable_of_iff (a.action' = b.action' ∧ a.resource' = b.resource') (by
    constructor
    · rintro ⟨h₁, h₂⟩
      obtain ⟨x₁, y₁⟩ := a
      obtain ⟨x₂, y₂⟩ := b
      simp_all
    · rintro rfl
      exact ⟨rfl, rfl⟩)

/-- A Go `resourceKey` and the Cedar action and resource it holds. -/
def ResourceKeyHolds (k : GoResourceKey) (action resource : EntityUID) : Prop :=
  EntityUIDHolds k.action' action ∧ EntityUIDHolds k.resource' resource

/-!
## What the Go keeps, said on Go values

`scopeCanMatch` compares Go values, so the keep decision is stated on them: it needs no Cedar
entity, and it therefore covers every entry a compiled value can hold, decoding or not. The
Cedar reading comes afterwards, in `RetainsExactlyGo.cedar`, for the entries that do decode.
-/

/-- `scopeCanMatch g e` is `false` exactly here: `g` is an equality scope whose stored entity
value is not `e`'s. `wp_scopeCanMatch_eq`, `_other` and `_nil` are the proof that the Go
computes this. -/
def GoScopeKeeps (g : GoInterface) (e : GoEntityUID) : Prop :=
  ∀ v : val,
    g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty v →
      v = #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk e)

theorem GoScopeKeeps.nil (e : GoEntityUID) : GoScopeKeeps .nil e := by
  intro v hv
  simp [interface.mkOk] at hv

theorem GoScopeKeeps.of_ne {t : go.GoType} {w : val} (e : GoEntityUID)
    (h : t ≠ github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty) :
    GoScopeKeeps (interface.mkOk t w) e := by
  intro v hv
  simp only [interface.mkOk, GoInterface.ok.injEq, GoInterfaceOk.mk.injEq] at hv
  exact absurd hv.1 h

theorem GoScopeKeeps.eq_iff (b e : GoEntityUID) :
    GoScopeKeeps (interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
        #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk b)) e ↔
      (#(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk b) : val) =
        #(github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.mk e) := by
  constructor
  · intro h
    exact h _ rfl
  · intro h v hv
    simp only [interface.mkOk, GoInterface.ok.injEq, GoInterfaceOk.mk.injEq] at hv
    rw [← hv.2]
    exact h

/--
The Go answer and Cedar's `canMatch` agree at a related scope and entity.

`hinj` is the injectivity of the value encoding at `ScopeTypeEq`, a fact about
`GoGlobalContext.intoVal` (`go.IntoValInj` is its class). This file does not prove it: it is
needed only to read a Go value equality back as an equality of the entities the relation names,
and the Go statement above needs it nowhere.
-/
theorem GoScopeKeeps.iff_canMatch {g : GoInterface} {s : Scope} {e : GoEntityUID}
    {uid : EntityUID}
    (hinj : ∀ x y : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq,
      (#x : val) = #y → x = y)
    (hc : EntityCoding)
    (hsb : ∀ b : EntityUID, Scope.eqBound s = some b → Segmented b.ty)
    (hsu : Segmented uid.ty)
    (hs : ScopeHolds g s) (he : EntityUIDHolds e uid) :
    GoScopeKeeps g e ↔ _root_.CipherProof.canMatch (Scope.eqBound s) uid = true := by
  cases s with
  | any =>
    simp only [ScopeHolds] at hs
    subst hs
    exact iff_of_true (GoScopeKeeps.of_ne e all_ne_eq) rfl
  | eq u =>
    simp only [ScopeHolds] at hs
    obtain ⟨b, hb, rfl⟩ := hs
    simp only [Scope.eqBound, _root_.CipherProof.canMatch]
    rw [GoScopeKeeps.eq_iff]
    have hfields := EntityUIDHolds.fields_beq hc (hsb u rfl) hsu hb he
    constructor
    · intro h
      have hbe : b = e := by
        have hmk := hinj _ _ h
        injection hmk
      subst hbe
      simpa using hfields.symm
    · intro h
      have hbe : b = e := by
        rw [h] at hfields
        obtain ⟨t₁, i₁⟩ := b
        obtain ⟨t₂, i₂⟩ := e
        simp only [Bool.and_eq_true, decide_eq_true_eq] at hfields
        simp_all
      subst hbe
      rfl
  | mem u =>
    simp only [ScopeHolds] at hs
    obtain ⟨b, -, rfl⟩ := hs
    exact iff_of_true (GoScopeKeeps.of_ne e in_ne_eq) rfl
  | is t =>
    simp only [ScopeHolds] at hs
    obtain ⟨p, -, rfl⟩ := hs
    exact iff_of_true (GoScopeKeeps.of_ne e is_ne_eq) rfl
  | isMem t u =>
    simp only [ScopeHolds] at hs
    obtain ⟨p, b, -, -, rfl⟩ := hs
    exact iff_of_true (GoScopeKeeps.of_ne e isIn_ne_eq) rfl

theorem GoScopeKeeps.iff_actionCanMatch {g : GoInterface} {a : ActionScope} {e : GoEntityUID}
    {uid : EntityUID}
    (hinj : ∀ x y : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq,
      (#x : val) = #y → x = y)
    (hc : EntityCoding)
    (hsb : ∀ b : EntityUID, _root_.CipherProof.actionEqBound a = some b → Segmented b.ty)
    (hsu : Segmented uid.ty)
    (ha : ActionScopeHolds g a) (he : EntityUIDHolds e uid) :
    GoScopeKeeps g e ↔
      _root_.CipherProof.canMatch (_root_.CipherProof.actionEqBound a) uid = true := by
  cases a with
  | actionScope s =>
    simp only [ActionScopeHolds] at ha
    exact GoScopeKeeps.iff_canMatch hinj hc (fun b hb => hsb b hb) hsu ha he
  | actionInAny us =>
    simp only [ActionScopeHolds] at ha
    obtain ⟨sl, rfl⟩ := ha
    exact iff_of_true (GoScopeKeeps.of_ne e inSet_ne_eq) rfl

theorem GoScopeKeeps.iff_resourceCanMatch {g : GoInterface} {r : ResourceScope}
    {e : GoEntityUID} {uid : EntityUID}
    (hinj : ∀ x y : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq,
      (#x : val) = #y → x = y)
    (hc : EntityCoding)
    (hsb : ∀ b : EntityUID, _root_.CipherProof.resourceEqBound r = some b → Segmented b.ty)
    (hsu : Segmented uid.ty)
    (hr : ResourceScopeHolds g r) (he : EntityUIDHolds e uid) :
    GoScopeKeeps g e ↔
      _root_.CipherProof.canMatch (_root_.CipherProof.resourceEqBound r) uid = true := by
  cases r with
  | resourceScope s =>
    simp only [ResourceScopeHolds] at hr
    exact GoScopeKeeps.iff_canMatch hinj hc (fun b hb => hsb b hb) hsu hr he

/-- The part of a stored `*cedar.Policy` this obligation reads: its action and its resource
scope node. `compile` reads no other part of a policy, so this is the policy relation the
statement needs; the principal scope, the conditions and the annotations do not enter it, and
neither does the policy's text. -/
def PolicyScopesHold (scopes : GoInterface × GoInterface) (p : Policy) : Prop :=
  ActionScopeHolds scopes.1 p.actionScope ∧ ResourceScopeHolds scopes.2 p.resourceScope

/-- The two tests `compile` applies to a policy at a key, on Go values. -/
def GoKeeps (k : GoResourceKey) (scopes : GoInterface × GoInterface) : Prop :=
  GoScopeKeeps scopes.1 k.action' ∧ GoScopeKeeps scopes.2 k.resource'

/-- The key's two entities are names no second name writes the string of. -/
def SegmentedKeys (action resource : EntityUID) : Prop :=
  Segmented action.ty ∧ Segmented resource.ty

/-- The same of the two bounds a policy's scopes name, where they name one. -/
def SegmentedBounds (p : Policy) : Prop :=
  (∀ b : EntityUID, _root_.CipherProof.actionEqBound p.actionScope = some b → Segmented b.ty) ∧
  (∀ b : EntityUID, _root_.CipherProof.resourceEqBound p.resourceScope = some b → Segmented b.ty)

theorem GoKeeps.iff_cipherKeeps {k : GoResourceKey} {action resource : EntityUID}
    {scopes : GoInterface × GoInterface} {p : Policy}
    (hinj : ∀ x y : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq,
      (#x : val) = #y → x = y)
    (hc : EntityCoding) (hsk : SegmentedKeys action resource) (hsp : SegmentedBounds p)
    (hk : ResourceKeyHolds k action resource) (hp : PolicyScopesHold scopes p) :
    GoKeeps k scopes ↔ _root_.CipherProof.cipherKeeps action resource p = true := by
  unfold GoKeeps _root_.CipherProof.cipherKeeps
  rw [Bool.and_eq_true,
    GoScopeKeeps.iff_actionCanMatch hinj hc hsp.1 hsk.1 hp.1 hk.1,
    GoScopeKeeps.iff_resourceCanMatch hinj hc hsp.2 hsk.2 hp.2 hk.2]

/-!
## The obligation
-/

/-- One `(action, resource)` view against the full policy map, over ids and stored pointers,
with no order: the view stores the pointer the full map stores, and holds an id exactly when
that id's policy passes the Go's two scope tests. Uniqueness is the map's, and `compile` refuses
a revision with a repeated row id, so neither is stated. -/
def RetainsExactlyGo (k : GoResourceKey) (scopesOf : Loc → GoInterface × GoInterface)
    (policies view : GMap GoPolicyID Loc) : Prop :=
  (∀ (id : GoPolicyID) (l : Loc), view.lookup id = some l → policies.lookup id = some l) ∧
  (∀ (id : GoPolicyID) (l : Loc), policies.lookup id = some l →
      (view.lookup id = some l ↔ GoKeeps k (scopesOf l)))

/-- The Cedar reading of one entry, where that entry's policy decodes. -/
theorem RetainsExactlyGo.cedar {k : GoResourceKey} {action resource : EntityUID}
    {scopesOf : Loc → GoInterface × GoInterface} {policies view : GMap GoPolicyID Loc}
    (hinj : ∀ x y : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq,
      (#x : val) = #y → x = y)
    (hc : EntityCoding) (hsk : SegmentedKeys action resource)
    (hk : ResourceKeyHolds k action resource) (h : RetainsExactlyGo k scopesOf policies view)
    {id : GoPolicyID} {l : Loc} {p : Policy} (hsp : SegmentedBounds p)
    (hp : policies.lookup id = some l)
    (hs : PolicyScopesHold (scopesOf l) p) :
    view.lookup id = some l ↔ _root_.CipherProof.cipherKeeps action resource p = true := by
  rw [h.2 id l hp]
  exact GoKeeps.iff_cipherKeeps hinj hc hsk hsp hk hs

/-- `Compiled.policies` against the revision's rows: the ids are the row ids, and the policy
stored at an id is what that row's text parses to. `parses text l` is the named premise about
`ParsePolicy`: that it returns, for this text, the `*cedar.Policy` at `l`. Nothing here assumes
what the parser builds. -/
def PoliciesAreRows (parses : GoString → Loc → Prop) (rows : List (GoPolicyID × GoString))
    (policies : GMap GoPolicyID Loc) : Prop :=
  (∀ (id : GoPolicyID) (l : Loc), policies.lookup id = some l →
      ∃ text, (id, text) ∈ rows ∧ parses text l) ∧
  (∀ (id : GoPolicyID) (text : GoString), (id, text) ∈ rows →
      ∃ l, policies.lookup id = some l ∧ parses text l)

/-- The runs this obligation is about: `compile` returned a nil error. A run that returns an
error returns no compiled value, and nothing below is claimed of it. -/
def CompileOk (err : GoInterface) : Prop := err = interface.nil

/--
What `compile` has to satisfy. On a nil error: `policies` holds exactly the revision's rows, and
at every key `resourceViews` holds, the stored view retains exactly the policies the Go's scope
tests keep, with the same ids and the same pointers.
-/
def CompileRetainsExactly (err : GoInterface) (parses : GoString → Loc → Prop)
    (rows : List (GoPolicyID × GoString)) (scopesOf : Loc → GoInterface × GoInterface)
    (views : GMap GoResourceKey Loc) (contents : Loc → GMap GoPolicyID Loc)
    (policies : GMap GoPolicyID Loc) : Prop :=
  CompileOk err →
    PoliciesAreRows parses rows policies ∧
    ∀ (k : GoResourceKey) (v : Loc), views.lookup k = some v →
      RetainsExactlyGo k scopesOf policies (contents v)

/-- The policy map the decision reads at a key: the view where `resourceViews` holds one, and
the full map where it does not. `compile` builds a view for a GitHub App credential and for a
profile whose credential is one, and for no other key. -/
def effectiveView (views : GMap GoResourceKey Loc) (contents : Loc → GMap GoPolicyID Loc)
    (policies : GMap GoPolicyID Loc) (k : GoResourceKey) : GMap GoPolicyID Loc :=
  match views.lookup k with
  | some v => contents v
  | none   => policies

/-- Where a key has no view, the decision reads every policy: the fallback as a clause, not a
gap. The kept set at such a key is the full set, which is the set the decision is compared
against. -/
theorem effectiveView_of_none {views : GMap GoResourceKey Loc}
    {contents : Loc → GMap GoPolicyID Loc} {policies : GMap GoPolicyID Loc} {k : GoResourceKey}
    (h : views.lookup k = none) : effectiveView views contents policies k = policies := by
  unfold effectiveView
  rw [h]

end rel

end Perennial.CipherBridge
