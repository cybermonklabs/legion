/-
The loop of `compile` over the policies (`snapshot.go:77-115`), for every list of rows: it ends with every row kept, or
returns `nil, nil` and an error. It does not say which row the error is for, or when there is one. It rests on the
premises of one row (`Proof/PolicyRowEnds.lean`), about the functions that a row calls.
-/
module

public import CipherProof.Proof.PolicyRowEnds

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section policies
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The id and the text of each row, which is what `CompileRetainsExactly` reads of it. -/
def rowPairs (rows : List PolicyRow) : List (GoPolicyID × GoString) := rows.map fun r => (r.ID', r.Text')

theorem rowPairs_take {rows : List PolicyRow} {k : Nat} {r : PolicyRow} (h : rows[k]? = some r) :
    rowPairs (rows.take (k + 1)) = rowPairs (rows.take k) ++ [(r.ID', r.Text')] := by
  simp [rowPairs, List.take_add_one, h]

/-- What the loop holds after its first `k` rows, none of which failed. The three result cells are as they were. -/
def policyLoopInv (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (views : GMap GoResourceKey Loc) (dqv : DFrac) (mref : GoMap)
    (creds : GMap GoString CredentialRow) (dqc : DFrac) (profs : GMap GoString ProfileRow) (dqp : DFrac)
    (remember : GoFunc) (Groups : Nat → IProp GF) (most : Nat) (rows : List PolicyRow) (k : Nat) : IProp GF :=
  iprop(∃ (policies : GMap GoPolicyID Loc) (before : GoResourceKey → GMap GoPolicyID Loc)
      (scopesOf : Loc → GoInterface × GoInterface) (trees : GoPolicyID → GoTree) (m : GoMap)
      (lims : GMap GoEntityUID bounds) (old : PolicyRow),
    ⌜rowsKept reads (rowPairs (rows.take k)) views policies before scopesOf trees⌝ ∗
    c_ptr ↦ cl ∗ cl ↦ ({ cv with principalIdentities' := m } : Compiled) ∗ ownNames m ∗ row_ptr ↦ old ∗
    revision_ptr ↦ rev ∗ res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗ ownMap cv.policies' (DFrac.own 1) policies ∗
    limits_ptr ↦ mref ∗ ownMap mref (DFrac.own 1) lims ∗ ownMap cv.credentials' dqc creds ∗
    ownMap cv.profiles' dqp profs ∗ ownMap cv.resourceViews' dqv views ∗ ownViews views before ∗
    ownStored own policies trees ∗ remember_ptr ↦ remember ∗ Groups ((rows.length - k) * (most + 1)))

theorem wp_policy_loop_ends (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (short : GoString → Prop)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) own reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) own)
    (hbounds : AddBoundsAnswers own)
    (hnames : NamesAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.principalIdentityNames) own)
    (c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (views : GMap GoResourceKey Loc) (dqv : DFrac) (mref : GoMap)
    (creds : GMap GoString CredentialRow) (dqc : DFrac) (profs : GMap GoString ProfileRow) (dqp : DFrac)
    (remember : GoFunc) (Groups : Nat → IProp GF) (hrem : RemembersGroups remember Groups)
    (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat) (hconds : GivesConditions own Nodes weight most)
    (hnode : MakesNode (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.NewNode))
    (Share : GoInterface → IProp GF)
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight Share)
    (sl : GoSlice) (rows : List PolicyRow) (hshort : ∀ r ∈ rows, short r.Text') (dq : DFrac) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt) -∗ (sl ↦*{dq} rows : IProp GF) -∗
      policyLoopInv own reads c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 cv rev v0 v1 v2 views
        dqv mref creds dqc profs dqp remember Groups most rows 0 -∗
      WP (App (App (Val (slice.forRange PolicyRow.ty)) (Val #sl))
        (Val #(policyBody c_ptr row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2)))
        {{ v, (sl ↦*{dq} rows : IProp GF) ∗
          ((⌜v = executeVal⌝ ∗ policyLoopInv own reads c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2
              cv rev v0 v1 v2 views dqv mref creds dqc profs dqp remember Groups most rows rows.length) ∨
            (∃ e : GoInterfaceOk, ⌜v = returnVal #()⌝ ∗ res0 ↦ (null : Loc) ∗ res1 ↦ (map.nil : GoMap) ∗
              res2 ↦ (interface.ok e))) }} := by
  iintro ⟨#Hinit, #Hfmt⟩ Hsl Hinv
  iapply (wp_slice_for_range sl rows dq
    (fun k => iprop(isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
      isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
      policyLoopInv own reads c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 cv rev v0 v1 v2 views
        dqv mref creds dqc profs dqp remember Groups most rows k)) _ _ (isPanic_intoVal _)
    (fun j r hj hr => ?step)) $$ Hsl [Hinv]
  case step =>
    iintro ⟨#Hinit, #Hfmt, Hinv⟩
    unfold policyLoopInv
    icases Hinv with ⟨%policies, %before, %scopesOf, %trees, %m, %lims, %old, %hkept, Hc, Hcl, Hids, Hrow, Hrev, H0, H1, H2,
      Hpol, Hlim, Hlims, Hcreds, Hprofs, Hviews, Hinner, Hstored, Hrem, Hgroups⟩
    have hroom : (rows.length - (sint.Z j).toNat) * (most + 1) =
        (rows.length - ((sint.Z j).toNat + 1)) * (most + 1) + most + 1 := by
      have hlt := (List.getElem?_eq_some_iff.mp hr).1
      have : rows.length - (sint.Z j).toNat = rows.length - ((sint.Z j).toNat + 1) + 1 := by omega
      rw [this, Nat.succ_mul, ← Nat.add_assoc]
    rw [hroom]
    by_cases hnew : policies !! r.ID' = none
    · have hrow := wp_policy_row_ends (GF := GF) own reads short hparse hann hbounds hnames c_ptr cl row_ptr revision_ptr limits_ptr
        remember_ptr res0 res1 res2 ({ cv with principalIdentities' := m } : Compiled) rev old r v0 v1 v2 policies
        (rowPairs (rows.take (sint.Z j).toNat)) views dqv before scopesOf trees hkept mref lims creds dqc profs dqp remember
        Groups hrem Nodes weight most hconds hnode Share hwalk ((rows.length - ((sint.Z j).toNat + 1)) * (most + 1))
        (hshort r (List.mem_of_getElem? hr)) j
      dsimp only at hrow
      iapply (hrow _ hnew) $$ [Hc Hcl Hids Hrow Hrev H0 H1 H2 Hpol Hlim Hlims Hcreds Hprofs Hviews Hinner Hstored Hrem Hgroups]
      · iframe
        isplitr
        · iexact Hinit
        iexact Hfmt
      · iintro %e ⟨-, -, -, -, H0, H1, H2, -⟩
        simp only [sliceStepPost]
        iright
        iright
        iexists #()
        isplitr
        · ipureintro
          rfl
        iintro Hsl
        iframe Hsl
        iright
        iexists e
        iframe
        ipureintro
        rfl
      · iintro %l %t %m' %lims' %after %scopesOf' %hkept' ⟨Hc, Hcl, Hids, Hrow, Hrev, H0, H1, H2, Hpol, Hlim, Hlims, Hcreds,
          Hprofs, Hviews, Hinner, Hstored, Hrem, Hgroups⟩
        simp only [sliceStepPost]
        ileft
        isplitr
        · ipureintro
          exact Or.inl trivial
        iframe Hinit Hfmt
        iexists (<[r.ID' := l]> policies)
        iexists after
        iexists scopesOf'
        iexists (treesWith trees r.ID' t)
        iexists m'
        iexists lims'
        iexists r
        isplitr
        · ipureintro
          rw [rowPairs_take hr]
          exact hkept'
        iframe
    · iapply (wp_policy_body_error_duplicate c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2
        ({ cv with principalIdentities' := m } : Compiled) rev old r v0 v1 v2 policies (DFrac.own 1) j _ hnew)
        $$ [Hc Hcl Hrow Hrev H0 H1 H2 Hpol]
      · iframe
        isplitr
        · iexact Hinit
        iexact Hfmt
      iintro %e ⟨-, -, -, -, H0, H1, H2, -⟩
      simp only [sliceStepPost]
      iright
      iright
      iexists #()
      isplitr
      · ipureintro
        rfl
      iintro Hsl
      iframe Hsl
      iright
      iexists e
      iframe
      ipureintro
      rfl
  · iframe
    isplitr
    · iexact Hinit
    iexact Hfmt
  iintro ⟨-, -, Hinv⟩ Hsl
  iframe Hsl
  ileft
  iframe
  ipureintro
  rfl

end policies

end Perennial.CipherBridge
