/-
One row of the loop over the policies, for what `CompileRetainsExactly` says of the result: a policy that
`ParsePolicy` returned goes through the loop over the views, and the facts about the rows before it hold of
the rows with it.
-/
module

public import CipherProof.Proof.PolicyPremises
public import CipherProof.Proof.Contents

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

/-- `trees` with the tree `t` at the policy id `id`. -/
def treesWith [GooseExts] (trees : GoPolicyID → GoTree) (id : GoPolicyID) (t : GoTree) : GoPolicyID → GoTree :=
  fun j => if j = id then t else trees j

/-- What `CompileRetainsExactly` says after `rows`: the stored policies are the rows', and each view holds
those that its key keeps. `scopesOf` gives the scopes of the stored pointers, and they are the ones that the policy
stored there has, `trees` being the stored policies' trees. -/
def rowsKept [GooseExts] [GoGlobalContext] (reads : GoString → GoInterface × GoInterface → Prop)
    (rows : List (GoPolicyID × GoString)) (views : GMap GoResourceKey Loc) (policies : GMap GoPolicyID Loc)
    (inner : GoResourceKey → GMap GoPolicyID Loc) (scopesOf : Loc → GoInterface × GoInterface)
    (trees : GoPolicyID → GoTree) : Prop :=
  PoliciesAreRows (fun text m => reads text (scopesOf m)) rows policies ∧
    (∀ k, (views !! k).isSome → RetainsExactlyGo k scopesOf policies (inner k)) ∧
      ∀ id m, policies !! id = some m → scopesOf m = ((trees id).Action', (trees id).Resource')

/-- Before the first row nothing is stored and each view is empty. -/
theorem rowsKept_empty [GooseExts] [GoGlobalContext] (reads : GoString → GoInterface × GoInterface → Prop)
    (views : GMap GoResourceKey Loc) (scopesOf : Loc → GoInterface × GoInterface) (trees : GoPolicyID → GoTree) :
    rowsKept reads [] views ∅ (fun _ => ∅) scopesOf trees :=
  ⟨policiesAreRows_empty _, fun k _ => retains_empty k scopesOf, fun id m h => by simp at h⟩

/-- The scopes of the stored pointers stay those of the policies stored there when a new one joins. -/
theorem scopesStored_step [GooseExts] {scopesOf : Loc → GoInterface × GoInterface} {policies : GMap GoPolicyID Loc}
    {trees : GoPolicyID → GoTree} {id : GoPolicyID} {l : Loc} {t : GoTree}
    (hfresh : ∀ j m, policies !! j = some m → m ≠ l)
    (h : ∀ j m, policies !! j = some m → scopesOf m = ((trees j).Action', (trees j).Resource')) :
    ∀ j m, (<[id := l]> policies : GMap GoPolicyID Loc) !! j = some m →
      scopesWith scopesOf l (t.Action', t.Resource') m =
        ((treesWith trees id t j).Action', (treesWith trees id t j).Resource') := by
  intro j m hm
  by_cases hj : j = id
  · subst hj
    have : l = m := by simpa [GMap.lookup_insert_eq_iff] using hm
    subst this
    simp [scopesWith, treesWith]
  · have hj' : ¬ id = j := fun e => hj e.symm
    have hold : policies !! j = some m := by simpa [GMap.lookup_insert_eq_iff, hj'] using hm
    rw [scopesWith_other scopesOf _ (hfresh j m hold), h j m hold]
    simp [treesWith, hj]

section join
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- A new policy joins the stored ones. -/
theorem ownStored_insert (own : GoTree → IProp GF) (policies : GMap GoPolicyID Loc) (trees : GoPolicyID → GoTree)
    (id : GoPolicyID) (l : Loc) (t : GoTree) (hnew : policies !! id = none) :
    ownStored own policies trees ∗ ownPolicy own l t ⊢
      ownStored own (<[id := l]> policies) (treesWith trees id t) := by
  unfold ownStored
  refine .trans ?_ (Iris.BI.BigSepM.bigSepM_insert hnew).2
  iintro ⟨Hall, Hnew⟩
  isplitl [Hnew]
  · simp only [treesWith, ↓reduceIte]
    iexact Hnew
  iapply (Iris.BI.BigSepM.bigSepM_mono (fun {j m} hj => ?_)) $$ Hall
  have hj' : policies !! j = some m := hj
  have hne : j ≠ id := fun h => by subst h; rw [hnew] at hj'; cases hj'
  simp only [treesWith, if_neg hne]
  exact .rfl

/-- One row through the loop over the views. `hnew` is the duplicate check that `compile` makes first, and
`hreads` and the two facts about types are what `ParsePolicy` gives for the row's text. -/
theorem wp_policy_row_views (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (rows : List (GoPolicyID × GoString)) (mref : Loc) (views : GMap GoResourceKey Loc) (dq : DFrac)
    (policies : GMap GoPolicyID Loc) (before : GoResourceKey → GMap GoPolicyID Loc)
    (scopesOf : Loc → GoInterface × GoInterface) (trees : GoPolicyID → GoTree)
    (view_ptr key_ptr p_ptr id_ptr : Loc) (pv : Policy) (id : GoPolicyID) (text : GoString) (t : GoTree)
    (hnew : policies !! id = none) (hkept : rowsKept reads rows views policies before scopesOf trees)
    (hreads : reads text (t.Action', t.Resource')) (h₁ : ScopeTyped t.Action') (h₂ : ScopeTyped t.Resource')
    (Φ : val → IProp GF) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        ownMap mref dq views ∗ ownViews views before ∗ ownStored own policies trees ∗ ownPolicy own pv.cedar' t ∗
        (∃ w : Loc, view_ptr ↦ w) ∗ (∃ w : GoResourceKey, key_ptr ↦ w) ∗ id_ptr ↦ id ∗ p_ptr ↦ pv) -∗
      ((ownMap mref dq views ∗ ownStored own (<[id := pv.cedar']> policies) (treesWith trees id t) ∗
          (∃ w : Loc, view_ptr ↦ w) ∗ (∃ w : GoResourceKey, key_ptr ↦ w) ∗ id_ptr ↦ id ∗ p_ptr ↦ pv ∗
          ∃ (after : GoResourceKey → GMap GoPolicyID Loc) (scopesOf' : Loc → GoInterface × GoInterface),
            ownViews views after ∗
            ⌜rowsKept reads (rows ++ [(id, text)]) views (<[id := pv.cedar']> policies) after scopesOf'
              (treesWith trees id t)⌝) -∗
        Φ executeVal) -∗
      WP (App (App (Val (map.forRange resourceKey.ty github_com.cedar_policy.cedar_go.PolicyMap.ty)) (Val #mref))
        (Val #(viewBody view_ptr key_ptr p_ptr id_ptr))) {{ Φ }} := by
  iintro ⟨#Hpkg, Hm, Hviews, Hstored, Hpol, Hv, Hk, Hid, Hp⟩ HΦ
  ihave Hboth : iprop(ownStored own policies trees ∗ ownPolicy own pv.cedar' t) $$ [Hstored Hpol]
  · iframe
  ihave %hfresh := ownStored_new own policies trees pv.cedar' t $$ Hboth
  icases Hboth with ⟨Hstored, Hpol⟩
  have hs : scopesWith scopesOf pv.cedar' (t.Action', t.Resource') pv.cedar' = (t.Action', t.Resource') :=
    scopesWith_same _ _ _
  unfold ownPolicy
  icases Hpol with ⟨%tl, Hast, Heff, Hann, Hprin, Hact, Hres, Hcond, Hoff, Hown⟩
  iapply (wp_compile_view_loop_retains mref views dq before
    (scopesWith scopesOf pv.cedar' (t.Action', t.Resource')) policies view_ptr key_ptr p_ptr id_ptr tl pv id hnew
    (fun k hk => retains_scopesWith _ hfresh (hkept.2.1 k hk)) (by rw [hs]; exact h₁) (by rw [hs]; exact h₂) Φ)
    $$ [Hm Hviews Hv Hk Hid Hp Hast Hact Hres]
  · rw [hs]
    unfold bodyOwns
    iframe
    iexact Hpkg
  rw [hs]
  unfold bodyOwns
  iintro ⟨Hm, ⟨-, Hv, Hk, Hid, Hp, Hast, Hact, Hres⟩, ⟨%after, Hviews, %hafter⟩⟩
  iapply HΦ
  iframe Hm Hv Hk Hid Hp
  isplitl [Hstored Hast Heff Hann Hprin Hact Hres Hcond Hoff Hown]
  · iapply (ownStored_insert own policies trees id pv.cedar' t hnew)
    iframe Hstored
    unfold ownPolicy
    iexists tl
    iframe
  iexists after
  iexists (scopesWith scopesOf pv.cedar' (t.Action', t.Resource'))
  iframe Hviews
  ipureintro
  refine ⟨policiesAreRows_step hnew ?_ (policiesAreRows_scopesWith _ hfresh hkept.1), hafter, scopesStored_step hfresh hkept.2.2⟩
  show reads text (scopesWith scopesOf pv.cedar' (t.Action', t.Resource') pv.cedar')
  rw [hs]
  exact hreads

/-- What the loop has after its last row is the target: `CompileRetainsExactly` for a nil error, with
`parses text l` read as "the text can have the scopes that the policy at `l` has". That `compile` gets
there is not said here. -/
theorem rowsKept_retainsExactly {reads : GoString → GoInterface × GoInterface → Prop}
    {rows : List (GoPolicyID × GoString)} {views : GMap GoResourceKey Loc} {policies : GMap GoPolicyID Loc}
    {inner : GoResourceKey → GMap GoPolicyID Loc} {scopesOf : Loc → GoInterface × GoInterface}
    {trees : GoPolicyID → GoTree} (h : rowsKept reads rows views policies inner scopesOf trees) :
    ownViews (GF := GF) views inner ⊢
      ⌜∃ contents : Loc → GMap GoPolicyID Loc,
        CompileRetainsExactly interface.nil (fun text l => reads text (scopesOf l)) rows scopesOf views contents
          policies⌝ := by
  refine (ownViews_retains views inner scopesOf policies h.2.1).trans (pure_mono ?_)
  rintro ⟨contents, -, hc⟩
  exact ⟨contents, fun _ => ⟨h.1, hc⟩⟩

end join

end Perennial.CipherBridge
