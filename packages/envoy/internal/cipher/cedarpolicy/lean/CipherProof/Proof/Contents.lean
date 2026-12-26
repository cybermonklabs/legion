/-
The views by address. The loops of `compile` speak of a view by its key, and
`CompileRetainsExactly` speaks of what is stored at the view's address. The two agree because
owning every view once leaves no room for two keys to give one address different contents.
-/

module

public import CipherProof.Proof.Compile

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section contents
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]

/-- Two keys with one address have one content. -/
theorem ownViews_agree (views : GMap GoResourceKey Loc)
    (inner : GoResourceKey → GMap GoPolicyID Loc) (k k' : GoResourceKey) (v : Loc)
    (hk : views !! k = some v) (hk' : views !! k' = some v) :
    ownViews (GF := GF) views inner ⊢ ⌜inner k = inner k'⌝ := by
  by_cases hkk : k = k'
  · subst hkk
    iintro _
    ipureintro
    rfl
  · have hdel : GMap.delete k views !! k' = some v := by
      rw [Perennial.lookup_delete_ne _ hkk]
      exact hk'
    simp only [ownViews]
    iintro Hown
    icases (Iris.BI.BigSepM.bigSepM_delete (m := views) (i := k) (x := v)
      (Φ := fun (j : GoResourceKey) (w : Loc) => iprop(w ↦$ inner j)) hk).1 $$ Hown
      with ⟨Hv, Hrest⟩
    icases (Iris.BI.BigSepM.bigSepM_delete (m := GMap.delete k views) (i := k') (x := v)
      (Φ := fun (j : GoResourceKey) (w : Loc) => iprop(w ↦$ inner j)) hdel).1 $$ Hrest
      with ⟨Hv', _⟩
    ihave %h := ownMap_agree v (DFrac.own 1) (DFrac.own 1) (inner k) (inner k') $$ [$Hv $Hv']
    ipureintro
    exact h

/-- So there is a content for each address, and it is the content of every key that has it. -/
theorem ownViews_contents (views : GMap GoResourceKey Loc)
    (inner : GoResourceKey → GMap GoPolicyID Loc) :
    ownViews (GF := GF) views inner ⊢
      ⌜∃ contents : Loc → GMap GoPolicyID Loc,
        ∀ (k : GoResourceKey) (v : Loc), views !! k = some v → contents v = inner k⌝ := by
  have hall : ownViews (GF := GF) views inner ⊢
      ⌜∀ (k k' : GoResourceKey) (v : Loc), views !! k = some v → views !! k' = some v →
        inner k = inner k'⌝ := by
    iintro Hown
    iintro %k %k' %v %hk %hk'
    iapply (ownViews_agree views inner k k' v hk hk') $$ Hown
  refine hall.trans (pure_mono fun h => ?_)
  classical
  refine ⟨fun v => if hv : ∃ k, views !! k = some v then inner hv.choose else ∅, ?_⟩
  intro k v hk
  have hv : ∃ k, views !! k = some v := ⟨k, hk⟩
  simp only [dif_pos hv]
  exact h _ _ v hv.choose_spec hk

/-- The conclusion of `CompileRetainsExactly` about the views, from the loops' conclusion. -/
theorem ownViews_retains (views : GMap GoResourceKey Loc)
    (inner : GoResourceKey → GMap GoPolicyID Loc) (scopesOf : Loc → GoInterface × GoInterface)
    (policies : GMap GoPolicyID Loc)
    (h : ∀ k, (views !! k).isSome → RetainsExactlyGo k scopesOf policies (inner k)) :
    ownViews (GF := GF) views inner ⊢
      ⌜∃ contents : Loc → GMap GoPolicyID Loc,
        (∀ (k : GoResourceKey) (v : Loc), views !! k = some v → contents v = inner k) ∧
        ∀ (k : GoResourceKey) (v : Loc), views !! k = some v →
          RetainsExactlyGo k scopesOf policies (contents v)⌝ := by
  refine (ownViews_contents views inner).trans (pure_mono ?_)
  rintro ⟨contents, hc⟩
  refine ⟨contents, hc, fun k v hk => ?_⟩
  rw [hc k v hk]
  exact h k (by rw [hk]; rfl)

end contents

end Perennial.CipherBridge
