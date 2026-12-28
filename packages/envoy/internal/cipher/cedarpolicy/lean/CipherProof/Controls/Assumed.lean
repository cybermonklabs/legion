/-
What these theorems take as given: `addBoundsAnswers_of_splits`, `names_answers`, `wp_compile_retains`, `compile_retains_fewer` and
`premises_together`. Each statement is written out again, word for word, and proved by that theorem alone, with nothing at
hand but what stands in it and the classes above it. If one of them gets one more parameter that Lean cannot fill from
that, a proposition, a value or a class, this file does not build. The axiom gate cannot see that: a theorem that takes its own
conclusion as given rests on no axiom.

What a named definition says, such as `SplitsScopes`, is read in review: a stronger one changes no line here. No lemma is here:
what one asks is shown where it is used, or asked by the theorem that uses it.
-/
module

public import CipherProof.Proof.AddBounds
public import CipherProof.Proof.Names
public import CipherProof.Proof.CompileRetains
public import CipherProof.Proof.Discharge
public import CipherProof.Controls.PremisesTogether

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section addBounds
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [slices_sem : slices.Assumptions]

/-! Three theorems that ask for one thing more than `addBoundsAnswers_of_splits` does. -/

theorem asks_a_proposition (own : GoTree → IProp GF) (hsplit : SplitsScopes (GF := GF) own) (_ : False) :
    AddBoundsAnswers (GF := GF) own := addBoundsAnswers_of_splits own hsplit

theorem asks_a_value (own : GoTree → IProp GF) (hsplit : SplitsScopes (GF := GF) own) (_ : PLift False) :
    AddBoundsAnswers (GF := GF) own := addBoundsAnswers_of_splits own hsplit

theorem asks_a_class (own : GoTree → IProp GF) (hsplit : SplitsScopes (GF := GF) own) [Inhabited False] :
    AddBoundsAnswers (GF := GF) own := addBoundsAnswers_of_splits own hsplit

/-- `addBounds`. The control comes first: each of the three is taken when it gets the thing more that it asks for, and is refused
in the place of the theorem that asks for nothing more. -/
theorem assumed_addBounds (own : GoTree → IProp GF)
    (hsplit : SplitsScopes (GF := GF) own) : AddBoundsAnswers (GF := GF) own := by
  have _ : False → AddBoundsAnswers (GF := GF) own := asks_a_proposition own hsplit
  fail_if_success have _ : AddBoundsAnswers (GF := GF) own := asks_a_proposition own hsplit
  have _ : PLift False → AddBoundsAnswers (GF := GF) own := asks_a_value own hsplit
  fail_if_success have _ : AddBoundsAnswers (GF := GF) own := asks_a_value own hsplit
  have _ : Inhabited False → AddBoundsAnswers (GF := GF) own := fun _ => asks_a_class own hsplit
  fail_if_success have _ : AddBoundsAnswers (GF := GF) own := asks_a_class own hsplit
  exact addBoundsAnswers_of_splits own hsplit

end addBounds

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

/-- `principalIdentityNames`. -/
theorem assumed_names (own : GoTree → IProp GF) (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat)
    (hconds : GivesConditions own Nodes weight most)
    (hnode : MakesNode (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.NewNode))
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight ownVisited) :
    NamesAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.principalIdentityNames) own :=
  names_answers own Nodes weight most hconds hnode hwalk

end names

section compiles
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

/-- `compile`, with all eight premises. -/
theorem assumed_compile (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (short : GoString → Prop)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) own reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) own)
    (hbounds : AddBoundsAnswers own)
    (hids : NamesAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.principalIdentityNames) own)
    (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat) (hconds : GivesConditions own Nodes weight most)
    (hnode : MakesNode (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.NewNode))
    (Share : GoInterface → IProp GF)
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight Share)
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
            ownViews views inner ∗ ownStored own policies trees ∗
            ⌜(∀ (k : GoResourceKey) (v : Loc), views !! k = some v → contents v = inner k) ∧
              (∀ id m, policies !! id = some m → scopesOf m = ((trees id).Action', (trees id).Resource')) ∧
              CompileRetainsExactly err (fun text m => reads text (scopesOf m)) (rowPairs pols) scopesOf views contents
                policies⌝)) }} :=
  wp_compile_retains (GF := GF) own reads short hparse hann hbounds hids Nodes weight most hconds hnode Share hwalk
    haddress rev rows creds profs pols hshort hfew dq

/-- `compile`, with the premises about `addBounds`, `principalIdentityNames` and `NewNode` gone. -/
theorem assumed_compile_fewer (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (short : GoString → Prop)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) own reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) own)
    (hsplit : SplitsScopes own)
    (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat) (hconds : GivesConditions own Nodes weight most)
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
            ownViews views inner ∗ ownStored own policies trees ∗
            ⌜(∀ (k : GoResourceKey) (v : Loc), views !! k = some v → contents v = inner k) ∧
              (∀ id m, policies !! id = some m → scopesOf m = ((trees id).Action', (trees id).Resource')) ∧
              CompileRetainsExactly err (fun text m => reads text (scopesOf m)) (rowPairs pols) scopesOf views contents
                policies⌝)) }} :=
  compile_retains_fewer own reads short hparse hann hsplit Nodes weight most hconds hwalk haddress
    rev rows creds profs pols hshort hfew dq

end compiles

section together
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]

/-- The joint witness, of stand-ins alone. -/
theorem assumed_together :
    SplitsScopes (GF := GF) oneMemory ∧ GivesConditions (GF := GF) oneMemory visitedNodes (fun _ => 1) 1 ∧
      ParsesAs (GF := GF) parseOne oneMemory (fun _ scopes => ∃ es, scopes = (inScope es, allScope))
        (fun _ => True) ∧
      AnnotationsAnswers (GF := GF) annotationsNone oneMemory ∧ NamesAnswers (GF := GF) namesSame oneMemory ∧
      AddressesGroups (GF := GF) addressSame ∧ MakesNode (GF := GF) nodeOf ∧
      WalksNodes (GF := GF) inspectOnce visitedNodes (fun _ => 1) ownVisited :=
  premises_together

end together

end Perennial.CipherBridge
