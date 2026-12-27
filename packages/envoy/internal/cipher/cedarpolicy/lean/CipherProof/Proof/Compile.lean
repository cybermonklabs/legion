/-
Translation source: Goose of mit-pdos/perennial at revision
24604b5c9a029cf90b704f82d77e6d650a203e43, over `internal/cipher/cedarpolicy`, the part of
github.com/cedar-policy/cedar-go v1.9.4 that package names, and the three standard-library
packages `compile` reaches, translated from Go 1.27.3.
-/

module

public import CipherProof.Statements.Compile
public import Perennial.Code.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
public import Perennial.GeneratedProof.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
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
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]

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
      github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty k where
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
      obtain ⟨t₁, i₁⟩ := a₁
      obtain ⟨u₁, j₁⟩ := r₁
      obtain ⟨t₂, i₂⟩ := a₂
      obtain ⟨u₂, j₂⟩ := r₂
      simp_all

/--
`intoVal` is injective on `types.EntityUID`: two Go entities with one value have the same two
fields, because a field get is a deterministic pure step, so one value cannot answer two
different field values, and `GoString`'s own injectivity carries each field back.

`wp_map_for_range` asks for this of the key type. It is a fact about the value encoding of the
shipped key, not an assumption; the idiom is Perennial's own, at
`Proof/…/semantics/testMapLiteralStructKey.lean`.
-/
theorem intoValInj_entityUID {hlc : HasLC} {GF : BundledGFunctors} [HeapGS hlc GF]
    [go.Semantics] [github_com.cedar_policy.cedar_go.types.Assumptions] :
    go.IntoValInj GoEntityUID :=
  ⟨fun a b heq => by
    have getField {f : GoString} (v : GoEntityUID) (w : GoString)
        (h : go.IsGoStepPureDetTagged under
          (StructFieldGet github_com.cedar_policy.cedar_go.types.EntityUID.underlying f) #v
          (Val #w)) := h.isGoStep_det_internal.isGoStep_pure_det
    have ht := getField a a.Type'
      (github_com.cedar_policy.cedar_go.types.EntityUID.TypeAssumptions.get_Type a)
    have ht' := getField b b.Type'
      (github_com.cedar_policy.cedar_go.types.EntityUID.TypeAssumptions.get_Type b)
    rw [heq, ht'] at ht
    have hT : a.Type' = b.Type' := by
      have h : Val #(a.Type') = Val #(b.Type') := (congrFun ht (Val #(b.Type'))).mp rfl
      exact go.intoVal_inj (Expr.Val.inj h)
    have hi := getField a a.ID'
      (github_com.cedar_policy.cedar_go.types.EntityUID.TypeAssumptions.get_ID a)
    have hi' := getField b b.ID'
      (github_com.cedar_policy.cedar_go.types.EntityUID.TypeAssumptions.get_ID b)
    rw [heq, hi'] at hi
    have hI : a.ID' = b.ID' := by
      have h : Val #(a.ID') = Val #(b.ID') := (congrFun hi (Val #(b.ID'))).mp rfl
      exact go.intoVal_inj (Expr.Val.inj h)
    cases a
    cases b
    simp only at hT hI
    subst hT
    subst hI
    rfl⟩

/-- `intoVal` is injective on `resourceKey`, by the same route, through its two `EntityUID`
fields. -/
theorem intoValInj_resourceKey {hlc : HasLC} {GF : BundledGFunctors} [HeapGS hlc GF]
    [go.Semantics] [github_com.cedar_policy.cedar_go.types.Assumptions]
    [github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions] :
    go.IntoValInj GoResourceKey :=
  ⟨fun a b heq => by
    haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
    have getField {f : GoString} (v : GoResourceKey) (w : GoEntityUID)
        (h : go.IsGoStepPureDetTagged under
          (StructFieldGet
            github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.underlying f) #v
          (Val #w)) := h.isGoStep_det_internal.isGoStep_pure_det
    have ha := getField a a.action'
      (github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.TypeAssumptions.get_action a)
    have ha' := getField b b.action'
      (github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.TypeAssumptions.get_action b)
    rw [heq, ha'] at ha
    have hA : a.action' = b.action' := by
      have h : Val #(a.action') = Val #(b.action') := (congrFun ha (Val #(b.action'))).mp rfl
      exact go.intoVal_inj (Expr.Val.inj h)
    have hr := getField a a.resource'
      (github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.TypeAssumptions.get_resource a)
    have hr' := getField b b.resource'
      (github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.TypeAssumptions.get_resource b)
    rw [heq, hr'] at hr
    have hR : a.resource' = b.resource' := by
      have h : Val #(a.resource') = Val #(b.resource') :=
        (congrFun hr (Val #(b.resource'))).mp rfl
      exact go.intoVal_inj (Expr.Val.inj h)
    cases a
    cases b
    simp only at hA hR
    subst hA
    subst hR
    rfl⟩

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
  iprop([∗map] k ↦ v ∈ views, v ↦$ inner k)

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
The invariant of the view loop, in the shape `wp_map_for_range` asks for. `keys.take i.toNat` is
what the loop has visited. `R` is what the body borrows and gives back: Goose keeps the range
variables `key` and `view`, and the locals the body captures, on the heap.
-/
def viewLoopInv (scopes : GoInterface × GoInterface) (id : GoPolicyID) (pol : Loc)
    (views : GMap GoResourceKey Loc) (before : GoResourceKey → GMap GoPolicyID Loc)
    (R : IProp GF) (keys : List GoResourceKey) (i : Int) : IProp GF :=
  iprop(∃ inner : GoResourceKey → GMap GoPolicyID Loc,
    ownViews views inner ∗ R ∗
    ⌜(∀ k ∈ keys.take i.toNat, viewStepped k scopes id pol (inner k) (before k)) ∧
      (∀ k, k ∉ keys.take i.toNat → inner k = before k) ∧ 0 ≤ i⌝)

/-! The four pure steps of the loop's bookkeeping. The index bound `0 ≤ i` is carried by the
invariant because without it `i.toNat < (i + 1).toNat` is false at `i = -1`, as
`maps/Copy.lean`'s own `⌜0 ≤ i⌝` conjunct records. -/

theorem mem_take_succ {α : Type _} {keys : List α} {n : Nat} {k : α}
    (hk : keys[n]? = some k) (j : α) :
    j ∈ keys.take (n + 1) ↔ j ∈ keys.take n ∨ j = k := by
  rw [List.take_add_one, hk]
  simp

theorem toNat_succ {i : Int} (h : 0 ≤ i) : (i + 1).toNat = i.toNat + 1 := by omega

theorem take_all {α : Type _} {keys : List α} {n : Nat} (h : keys.length = n) :
    keys.take ((n : Int)).toNat = keys := by
  rw [Int.toNat_natCast, ← h, List.take_length]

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

section loop
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]

/-- A key is not in the prefix before its own index: the loop's key list has no duplicates. -/
theorem not_mem_take_of_getElem? {α : Type _} {keys : List α} {i : Nat} {k : α}
    (hnodup : keys.Nodup) (hik : keys[i]? = some k) : k ∉ keys.take i := by
  intro hin
  obtain ⟨j, hj, hjk⟩ := List.mem_iff_getElem.mp hin
  rw [List.length_take] at hj
  have hjlt : j < i := by omega
  obtain ⟨hilt, hkeq⟩ := List.getElem?_eq_some_iff.mp hik
  have hjlen : j < keys.length := by omega
  have hkj : keys[j]? = some k := by
    rw [List.getElem?_eq_getElem hjlen]
    simpa [List.getElem_take] using hjk
  have hji : i = j := by
    first
      | exact (List.Nodup.getElem?_inj hilt hnodup).mp (hik.trans hkj.symm)
      | exact (hnodup.getElem?_inj hilt).mp (hik.trans hkj.symm)
  omega

/--
A loop over the views that takes one step at each key: every stored view ends with the policy
stored exactly where the Go's two scope tests keep it, and untouched where they do not.

`hbody` is a hypothesis about `body`, not a fact about the Go. This becomes a theorem about the
loop of `compile` (cedarpolicy.lean 4277-4300) only when `hbody` is proved for that loop's body.
`R` is there so that it can be: the real body stores the range variables and loads `p` and `id`
from the heap on each iteration, and without `R` it would own none of them.

It is stated as `wp_map_for_range` is, and not as a `{{ }}` triple: the triple puts a `▷` on the
continuation, and that lemma gives no step to take it off.
-/
theorem wp_view_loop (mref : Loc) (views : GMap GoResourceKey Loc) (dq : DFrac)
    (before : GoResourceKey → GMap GoPolicyID Loc) (scopes : GoInterface × GoInterface)
    (id : GoPolicyID) (pol : Loc) (body : GoFunc) (R : IProp GF) {s : Stuckness} {E : CoPset}
    (hbody : ∀ (k : GoResourceKey) (v : Loc) (m : GMap GoPolicyID Loc) (Q : IProp GF)
        (Ψ : val → IProp GF), views !! k = some v →
      ⊢ (∀ m' : GMap GoPolicyID Loc, ⌜viewStepped k scopes id pol m' m⌝ -∗ v ↦$ m' -∗ R -∗ Q) -∗
      (v ↦$ m : IProp GF) -∗ R -∗
      WP (App (App (Val #body) (Val #k)) (Val #v)) @ s; E
        {{ r, forMapPostcondition Q Ψ r }}) (Φ : val → IProp GF) :
    ⊢ (ownMap mref dq views ∗ ownViews views before ∗ R) -∗
      ((ownMap mref dq views ∗ R ∗
          ∃ inner : GoResourceKey → GMap GoPolicyID Loc, ownViews views inner ∗
            ⌜∀ k, (views !! k).isSome →
              viewStepped k scopes id pol (inner k) (before k)⌝) -∗ Φ executeVal) -∗
      WP (App (App (Val (map.forRange
        github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.resourceKey.ty
        github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Val #mref)) (Val #body)) @ s; E
        {{ Φ }} := by
  iintro ⟨Hm, Hviews, HR⟩ HΦ
  haveI : go.IntoValInj GoResourceKey := intoValInj_resourceKey (hlc := hlc) (GF := GF)
  wp_apply (wp_map_for_range
    (P := viewLoopInv scopes id pol views before R) body) $$ Hm
  iintro %keys ⟨%hmem, %hlen, %hnodup⟩
  simp only [viewLoopInv, ownViews]
  isplitl [Hviews HR]
  · iexists before
    isplitl [Hviews]
    · iexact Hviews
    isplitl [HR]
    · iexact HR
    ipureintro
    exact ⟨by simp, fun _ _ => rfl, by omega⟩
  isplitl []
  · imodintro
    iintro %i %k %v ⟨%hik, %hkv⟩ Hinv
    icases Hinv with ⟨%inner, Hown, HR, %hpure⟩
    obtain ⟨hdone, hrest, hi0⟩ := hpure
    have hnotin : k ∉ keys.take i.toNat := not_mem_take_of_getElem? hnodup hik
    have hbefore : inner k = before k := hrest k hnotin
    icases (Iris.BI.BigSepM.bigSepM_delete (m := views) (i := k) (x := v)
      (Φ := fun (j : GoResourceKey) (w : Loc) => iprop(w ↦$ inner j)) hkv).1 $$ Hown
      with ⟨Hv, Hrest⟩
    iapply (hbody k v (inner k) _ _ hkv) $$ [Hrest] Hv HR
    iintro %m' %hstep Hv' HR
    iexists (fun j => if j = k then m' else inner j)
    isplitl [Hv' Hrest]
    · iapply (Iris.BI.BigSepM.bigSepM_delete (m := views) (i := k) (x := v)
        (Φ := fun (j : GoResourceKey) (w : Loc) =>
          iprop(w ↦$ (if j = k then m' else inner j))) hkv).2
      isplitl [Hv']
      · simp only [↓reduceIte]
        iexact Hv'
      · iapply (Iris.BI.BigSepM.bigSepM_mono (PROP := IProp GF)
          (Φ := fun (j : GoResourceKey) (w : Loc) => iprop(w ↦$ inner j))
          (Ψ := fun (j : GoResourceKey) (w : Loc) =>
            iprop(w ↦$ (if j = k then m' else inner j)))
          (fun {j w} hj => by
            have hjk : j ≠ k := by
              intro h
              subst h
              have hnone : (none : Option Loc) = some w :=
                (Perennial.lookup_delete views j).symm.trans hj
              cases hnone
            simp only [hjk, if_false]
            exact Iris.BI.BIBase.Entails.rfl)) $$ Hrest
    isplitl [HR]
    · iexact HR
    ipureintro
    rw [toNat_succ hi0]
    refine ⟨?_, ?_, by omega⟩
    · intro j hj
      rcases (mem_take_succ hik j).mp hj with hj' | hjk
      · have hjk : j ≠ k := fun h => hnotin (h ▸ hj')
        simp only [hjk, if_false]
        exact hdone j hj'
      · rw [hbefore] at hstep
        rw [hjk]
        simpa only [↓reduceIte] using hstep
    · intro j hj
      have hjk : j ≠ k := fun h => hj ((mem_take_succ hik j).mpr (Or.inr h))
      simp only [hjk, if_false]
      exact hrest j (fun hmem' => hj ((mem_take_succ hik j).mpr (Or.inl hmem')))
  · iintro Hinv Hm
    icases Hinv with ⟨%inner, Hown, HR, %hpure⟩
    obtain ⟨hdone, -, -⟩ := hpure
    iapply HΦ
    isplitl [Hm]
    · iexact Hm
    isplitl [HR]
    · iexact HR
    iexists inner
    isplitl [Hown]
    · iexact Hown
    ipureintro
    intro k hk
    refine hdone k ?_
    rw [take_all hlen]
    exact (hmem k).2 hk

end loop
end inv

end Perennial.CipherBridge
