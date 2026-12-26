/-
Translation source: Goose of mit-pdos/perennial at revision
24604b5c9a029cf90b704f82d77e6d650a203e43, over `internal/cipher/cedarpolicy`, the part of
github.com/cedar-policy/cedar-go v1.9.4 that package names, and the three standard-library
packages `compile` reaches, translated from Go 1.27.3.
-/

module

public import CipherProof.Statements.Compile
public import Envoy.Code.github_com.sjawhar.envoy.internal.cipher.cedarpolicy
public import Envoy.GeneratedProof.github_com.sjawhar.envoy.internal.cipher.cedarpolicy
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.x.exp.ast
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.types
public import Perennial.Golang.Theory
public import Perennial.Proof.ProofPrelude

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open Cedar.Spec

section keys
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.internal.cipher.cedarpolicy.Assumptions]

/--
`types.EntityUID` is a safe Go map key: its `==` answers `decide (k = k')`.

Not through `safeMapKey_of_go_eq` (`Golang/Theory/Map.lean:248`), which wants one pure step:
`go_eq_struct` (`Golang/Defn/PostLang.lean:313`) makes a struct comparison a fold over the
fields, which takes several. `SafeMapKey`'s own field is a weakest precondition, so it composes
them.
-/
instance safeMapKey_entityUID (k : GoEntityUID) :
    SafeMapKey (GF := GF) github_com.cedar_policy.cedar_go.types.EntityUID.ty k where
  key_ok := trivial
  wp_go_eq_map_key k' _ s E Φ := by
    iintro HΦ
    repeat' (first
      | wp_auto
      | wp_if_destruct)
    all_goals
      iExactEq HΦ
      obtain ⟨t₁, i₁⟩ := k
      obtain ⟨t₂, i₂⟩ := k'
      simp_all

/-- `resourceKey` is a safe Go map key: it is two `EntityUID`s, each of which is one. -/
instance safeMapKey_resourceKey (k : GoResourceKey) :
    SafeMapKey (GF := GF)
      github_com.sjawhar.envoy.internal.cipher.cedarpolicy.resourceKey.ty k where
  key_ok := trivial
  wp_go_eq_map_key k' _ s E Φ := by
    iintro HΦ
    repeat' (first
      | wp_auto
      | wp_if_destruct)
    all_goals
      iExactEq HΦ
      obtain ⟨a₁, r₁⟩ := k
      obtain ⟨a₂, r₂⟩ := k'
      simp_all

end keys

section inv
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]

/--
The views of a compiled value, as the proof carries them: the map `resourceViews` holds, and a
points-to for each stored view, since `map.forRange` hands the body the view's `Loc` and the
body writes through it (`Golang/Theory/Map.lean`, `wp_map_for_range`).
-/
def ownViews (views : GMap GoResourceKey Loc) (inner : GoResourceKey → GMap GoPolicyID Loc) :
    IProp GF :=
  iprop([∗ map] k ↦ v ∈ views, v ↦$ inner k)

/--
One key's view after the body has run for the row `(id, pol)`: the policy is stored when the
Go's two scope tests keep it at that key, and the view is untouched when they do not. The
condition is `GoKeeps`, on Go values, so it reads nothing of Cedar.
-/
def viewStepped (k : GoResourceKey) (scopes : GoInterface × GoInterface) (id : GoPolicyID)
    (pol : Loc) (after before : GMap GoPolicyID Loc) : Prop :=
  (GoKeeps k scopes ∧ after = GMap.insert id pol before) ∨
  (¬ GoKeeps k scopes ∧ after = before)

/--
The invariant of the view loop, in the shape `wp_map_for_range` asks for: `P : List K → Int →
IProp GF`, given the key list and the index, with the body holding none of the outer map's
points-to. So `ownViews` lives inside it, and "already visited" is `keys.take i.toNat`, the
prefix the index names.
-/
def viewLoopInv (scopes : GoInterface × GoInterface) (id : GoPolicyID) (pol : Loc)
    (views : GMap GoResourceKey Loc) (before : GoResourceKey → GMap GoPolicyID Loc)
    (keys : List GoResourceKey) (i : Int) : IProp GF :=
  iprop(∃ inner : GoResourceKey → GMap GoPolicyID Loc,
    ownViews views inner ∗
    ⌜(∀ k ∈ keys.take i.toNat, viewStepped k scopes id pol (inner k) (before k)) ∧
      (∀ k, k ∉ keys.take i.toNat → inner k = before k)⌝)

/--
What the loop leaves, read as the statement's per-key conclusion: a view that was `before` and
has had every row stepped into it retains exactly the policies the Go keeps. This is the step
from the loop's invariant at `GMap.size views` to `RetainsExactlyGo`.
-/
def viewsRetainOn (visited : List GoResourceKey) (scopesOf : Loc → GoInterface × GoInterface)
    (policies : GMap GoPolicyID Loc) (inner before : GoResourceKey → GMap GoPolicyID Loc) :
    Prop :=
  (∀ k ∈ visited, RetainsExactlyGo k scopesOf policies (inner k)) ∧
  (∀ k, k ∉ visited → inner k = before k)

end inv

end Perennial.CipherBridge
