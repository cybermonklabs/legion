/-
`principalIdentityNames` itself (`principalclasses.go:15-77`), and the premise `NamesAnswers` that the loop
over the policies takes, under the premises about cedar-go's `NewNode` and `Inspect`, which this file takes as given. It
returns, and gives back the policy and some set of names. Which names, and which of its two answers, is not said.
-/
module

public import CipherProof.Proof.Visit

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy

section names
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [fmt_sem : fmt.Assumptions]

attribute [-instance] pure_wp_slice_for_range in
/-- The premise about `principalIdentityNames`, of the Go's function, for every `own` whose conditions `Inspect` can walk with
each node's memory as `ownVisited` states it. It rests on the premises about `NewNode` and `Inspect`. -/
theorem names_answers (own : GoTree → IProp GF) (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat)
    (hconds : GivesConditions own Nodes weight most)
    (hnode : MakesNode (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.NewNode))
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight ownVisited) :
    NamesAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.principalIdentityNames) own := by
  intro pv t m ids htyped
  obtain ⟨hta, -, htp⟩ := htyped
  wp_start as ⟨Hpolicy, Hids⟩
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  unfold ownPolicy
  icases Hpolicy with ⟨%tl, Hast, Heff, Hann, Hprin, Hact, Hres, Hcond, Hoff, Hown⟩
  wp_auto
  wp_apply (wp_Policy_tree p_ptr pv tl _ _ _) $$ [p Hast] as ⟨p, Hast⟩
  · iframe
  wp_auto
  wp_apply wp_uid go!"Action" go!"use"
  wp_apply (wp_scopeCanMatch_go t.Action' _ (scopeTyped_of_covers hta)) as %r %hr
  cases r with
  | false =>
    -- no request to use a credential reaches the policy (`:17-19`)
    wp_auto
    iapply HΦ
    iframe Hids
    iexists tl
    iframe
  | true =>
    wp_auto
    wp_apply (wp_scopedEntity t.Principal' htp) as %e -
    -- the principal that the scope names, if it names one (`:20-22`)
    wp_if_join (fun v => (iprop(∃ ids' : GMap GoEntityUID Bool, ⌜v = executeVal⌝ ∗ names_ptr ↦ m ∗
        ownMap m (DFrac.own 1) ids') : IProp GF)) with [names name Hids]
    · -- the scope names nobody: the branch that adds nothing comes first
      iexists ids
      iframe
    · wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.types.EntityUID.ty m ids e true) $$ Hids as Hids
      iexists _
      iframe
      ipureintro
      rfl
    iintro %v ⟨%ids1, %hv, names, Hids⟩
    subst hv
    wp_auto
    ihave Hself : fixed_ptr ↦ fixedFunc names_ptr fixed_ptr $$ [fixed]
    · unfold fixedFunc fixedBody fixedBodyOf
      iexact fixed
    icases (hconds t) $$ Hown with ⟨%sl, %dq, %cs, %hsl, -, Hcs, Hnodes, Hownback⟩
    rw [hsl]
    -- what is left to do at any of the returns, once the array and the nodes are back
    ihave HK : (∀ (b : Bool) (ids' : GMap GoEntityUID Bool), ownMap m (DFrac.own 1) ids' -∗ Nodes cs -∗
        (sl ↦*{dq} cs : IProp GF) -∗ Φ #b) $$ [HΦ Hast Heff Hann Hprin Hact Hres Hcond Hoff Hownback]
    · iintro %b %ids' Hids Hnodes Hcs
      ihave Hown := Hownback $$ Hcs Hnodes
      iapply HΦ $$ %b %ids'
      iframe Hids
      iexists tl
      iframe
    -- the loop over the conditions (`:40-75`)
    wp_bind (App (App (Val (slice.forRange github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty)) _) _)
    iapply (wp_slice_for_range sl cs dq
      (fun _ => iprop(isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        (∀ (b : Bool) (ids' : GMap GoEntityUID Bool), ownMap m (DFrac.own 1) ids' -∗ Nodes cs -∗
          (sl ↦*{dq} cs : IProp GF) -∗ Φ #b) ∗
        fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗ names_ptr ↦ m ∗ (∃ ids' : GMap GoEntityUID Bool, ownMap m (DFrac.own 1) ids') ∗
        (∃ b : Bool, ok_ptr ↦ b) ∗ Nodes cs ∗ (∃ b : Bool, «$res0_ptr» ↦ b) ∗ (∃ c : Condition, clause_ptr ↦ c))) _ _ rfl
      (fun k c hk hc => ?step)) $$ Hcs [HK Hself names Hids ok Hnodes «$res0» clause]
    case step =>
      have hmem : c ∈ cs := List.mem_of_getElem? hc
      iintro ⟨#Hinit, HK, Hself, names, ⟨%ids', Hids⟩, ⟨%b0, ok⟩, Hnodes, ⟨%r0, «$res0»⟩, ⟨%c0, clause⟩⟩
      wp_auto
      wp_apply (hnode c.Body') as %nd %hnd
      rw [recv_eq_func_mk]
      wp_apply (hwalk cs c hmem nd hnd _ (fun _ => iprop(isPkgInit (PROP := IProp GF)
        pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗ fixed_ptr ↦ fixedFunc names_ptr fixed_ptr ∗
        names_ptr ↦ m ∗ (∃ ids' : GMap GoEntityUID Bool, ownMap m (DFrac.own 1) ids') ∗ (∃ b : Bool, ok_ptr ↦ b))) ?less ?cb 0)
        $$ [Hself names Hids ok Hnodes] as ⟨⟨-, Hself, names, ⟨%ids2, Hids⟩, ⟨%b1, ok⟩⟩, Hnodes⟩
      · intro _ _ _
        iintro H
        iexact H
      · -- the callback at each node is `wp_visit`
        intro _ node _
        iintro %Ψ ⟨⟨#Hinit, Hself, names, ⟨%ids3, Hids⟩, ⟨%b2, ok⟩⟩, Hshare⟩ HΨ
        have hvisit := wp_visit (GF := GF) names_ptr fixed_ptr ok_ptr m ids3 b2 node
        unfold visitFunc visitBody visitBodyOf at hvisit
        wp_apply hvisit $$ [Hself names Hids ok Hshare] as %b %b3 %ids4 ⟨Hself, names, Hids, ok, Hshare⟩
        · iframe
        iapply HΨ
        iframe
        iexact Hinit
      · iframe
        iexact Hinit
      -- a condition that reads the principal itself ends the function (`:72-74`)
      cases b1 with
      | true =>
        wp_auto
        simp only [sliceStepPost]
        ileft
        isplitr
        · ipureintro
          exact Or.inl trivial
        iframe
        iexact Hinit
      | false =>
        wp_auto
        simp only [sliceStepPost]
        iright
        iright
        iexists #()
        isplitr
        · ipureintro
          rfl
        iintro Hcs
        wp_auto
        iapply HK $$ %false %ids2 Hids Hnodes Hcs
    · iframe
      iexact Hpkg
    iintro ⟨-, HK, Hself, names, ⟨%ids', Hids⟩, ⟨%b0, ok⟩, Hnodes, ⟨%r0, «$res0»⟩, ⟨%c0, clause⟩⟩ Hcs
    wp_auto
    iapply HK $$ %true %ids' Hids Hnodes Hcs

end names

end Perennial.CipherBridge
