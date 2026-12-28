/-
**A draft: Lean has not accepted this file yet, so it shows nothing until it has.**

`wp_compile_retains` with five of its eight premises gone: `addBounds`, `principalIdentityNames`, `NewNode`, `Inspect` and the memory of a
policy (`GivesConditions`), and with them `SplitsScopes`, which stood in the place of the first. The memory is now one that is written
down, `parsedMemory w most`, and not any that meets two conditions.

Three are left, each about one function: `ParsePolicy`, `annotations` and `groupAddress`. The first now has more to show, for each text that
`short` admits: that what the parser returns has this memory, which nothing writes to any more; that its entity and string literals hold
values of their own Go types; that a condition has at most `w` nodes; and that `w` times the number of conditions is at most `most`.
-/
module

public import CipherProof.Proof.Discharge
public import CipherProof.Proof.Inspect

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section discharge
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [rev_sem : github_com.sjawhar.envoy.«internal».cipher.policyrev.Assumptions]
variable [cmp_sem : cmp.Assumptions]
variable [slices_sem : slices.Assumptions]

/-- The memory premises gone, for every `Nodes`. It needs no body of `Inspect`: `Proof/PolicyMemory.lean` has both of them already. -/
theorem compile_retains_memory (reads : GoString → GoInterface × GoInterface → Prop) (short : GoString → Prop)
    (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) (policyMemory Nodes weight most) reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) (policyMemory Nodes weight most))
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight ownVisited)
    (haddress : AddressesGroups (GF := GF) (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.groupAddress))
    (rev : w64) (rows : Rows) (creds : List CredentialRow) (profs : List ProfileRow) (pols : List PolicyRow)
    (hshort : ∀ r ∈ pols, short r.Text') (hfew : pols.length * (most + 1) ≤ 2 ^ 62) (dq : DFrac) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        rows.Credentials' ↦*{dq} creds ∗ rows.Profiles' ↦*{dq} profs ∗ rows.Policies' ↦*{dq} pols }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.compile)) (Val #rev)) (Val #rows))
    {{ (l : Loc) (lim : GoMap) (err : GoInterface), RET (PairV (PairV #l #lim) #err);
        rows.Credentials' ↦*{dq} creds ∗ rows.Profiles' ↦*{dq} profs ∗ rows.Policies' ↦*{dq} pols ∗
        ((∃ e : GoInterfaceOk, ⌜l = null ∧ lim = map.nil ∧ err = interface.ok e⌝) ∨
          (⌜err = interface.nil⌝ ∗ ∃ (cv : Compiled) (views : GMap GoResourceKey Loc) (policies : GMap GoPolicyID Loc)
              (inner : GoResourceKey → GMap GoPolicyID Loc) (trees : GoPolicyID → GoTree)
              (scopesOf : Loc → GoInterface × GoInterface) (contents : Loc → GMap GoPolicyID Loc),
            l ↦ cv ∗ ownMap cv.policies' (DFrac.own 1) policies ∗ ownMap cv.resourceViews' (DFrac.own 1) views ∗
            ownViews views inner ∗ ownStored (policyMemory Nodes weight most) policies trees ∗
            ⌜(∀ (k : GoResourceKey) (v : Loc), views !! k = some v → contents v = inner k) ∧
              (∀ id m, policies !! id = some m → scopesOf m = ((trees id).Action', (trees id).Resource')) ∧
              CompileRetainsExactly err (fun text m => reads text (scopesOf m)) (rowPairs pols) scopesOf views contents
                policies⌝)) }} :=
  compile_retains_fewer (GF := GF) (policyMemory Nodes weight most) reads short hparse hann (policyMemory_splits Nodes weight most) Nodes
    weight most (policyMemory_conditions Nodes weight most) hwalk haddress rev rows creds profs pols hshort hfew dq

/-- `Inspect` gone too. -/
theorem compile_retains_three (reads : GoString → GoInterface × GoInterface → Prop) (short : GoString → Prop) (w most : Nat)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) (parsedMemory w most) reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) (parsedMemory w most))
    (haddress : AddressesGroups (GF := GF) (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.groupAddress))
    (rev : w64) (rows : Rows) (creds : List CredentialRow) (profs : List ProfileRow) (pols : List PolicyRow)
    (hshort : ∀ r ∈ pols, short r.Text') (hfew : pols.length * (most + 1) ≤ 2 ^ 62) (dq : DFrac) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        rows.Credentials' ↦*{dq} creds ∗ rows.Profiles' ↦*{dq} profs ∗ rows.Policies' ↦*{dq} pols }}
      (App (App (Val (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.compile)) (Val #rev)) (Val #rows))
    {{ (l : Loc) (lim : GoMap) (err : GoInterface), RET (PairV (PairV #l #lim) #err);
        rows.Credentials' ↦*{dq} creds ∗ rows.Profiles' ↦*{dq} profs ∗ rows.Policies' ↦*{dq} pols ∗
        ((∃ e : GoInterfaceOk, ⌜l = null ∧ lim = map.nil ∧ err = interface.ok e⌝) ∨
          (⌜err = interface.nil⌝ ∗ ∃ (cv : Compiled) (views : GMap GoResourceKey Loc) (policies : GMap GoPolicyID Loc)
              (inner : GoResourceKey → GMap GoPolicyID Loc) (trees : GoPolicyID → GoTree)
              (scopesOf : Loc → GoInterface × GoInterface) (contents : Loc → GMap GoPolicyID Loc),
            l ↦ cv ∗ ownMap cv.policies' (DFrac.own 1) policies ∗ ownMap cv.resourceViews' (DFrac.own 1) views ∗
            ownViews views inner ∗ ownStored (parsedMemory w most) policies trees ∗
            ⌜(∀ (k : GoResourceKey) (v : Loc), views !! k = some v → contents v = inner k) ∧
              (∀ id m, policies !! id = some m → scopesOf m = ((trees id).Action', (trees id).Resource')) ∧
              CompileRetainsExactly err (fun text m => reads text (scopesOf m)) (rowPairs pols) scopesOf views contents
                policies⌝)) }} :=
  compile_retains_memory (GF := GF) reads short (astNodes w) (fun _ => w) most hparse hann (inspect_walks w) haddress rev rows creds profs
    pols hshort hfew dq

end discharge

end Perennial.CipherBridge
