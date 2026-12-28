/-
The premises of `wp_compile_retains` that are proved, put in their places. A premise is met by a theorem only when Lean takes
that theorem where the premise stands: the same function, the same `own`, the same `Nodes`, `weight` and `Share`. That two
statements begin with the same name shows nothing.
-/
module

public import CipherProof.Proof.CompileRetains
public import CipherProof.Proof.AddBounds
public import CipherProof.Proof.Names
public import CipherProof.Proof.NewNode
public import CipherProof.Controls.PremisesTogether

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

/-- `wp_compile_retains` with the premises about `addBounds`, `principalIdentityNames` and `NewNode` gone. In the place of the
first is one about the memory of a policy, `SplitsScopes`. What is left is about `ParsePolicy`, `annotations`, `groupAddress`
and `Inspect`, and about that memory. The memory of a node that `Inspect` lends is now fixed: `ownVisited`. What it says of
`compile`, from `rev` on, is `wp_compile_retains`'s own text. -/
theorem compile_retains_fewer (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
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
  wp_compile_retains (GF := GF) own reads short hparse hann (hbounds := addBoundsAnswers_of_splits own hsplit)
    (hids := names_answers own Nodes weight most hconds newNode_makes hwalk) Nodes weight most hconds (hnode := newNode_makes)
    ownVisited hwalk haddress rev rows creds profs pols hshort hfew dq

set_option hygiene false in
/-- `wp_compile_retains` with these four in their places: `addBounds`, `principalIdentityNames`, `NewNode` and `Inspect`. -/
local macro "in_place " b:term:max n:term:max m:term:max w:term:max : tactic => `(tactic|
  have _ := wp_compile_retains (GF := GF) own reads short hparse hann $b $n Nodes weight most hconds $m ownVisited $w haddress)

/-- The control of `compile_retains_fewer`. The first line is taken. Each of the four lines after it differs from the first in one
place, holds there something that is true of a stand-in or of another memory by its own premise, and is refused. So each place asks
for the Go's own function and for this `own`, and not only for a statement with the right name. The last line is about the memory
of a node: `names_answers` is taken with a walk that lends `ownVisited`, as `hnames` shows, and refused with one that lends nothing. -/
theorem placement_is_exact (own other : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (short : GoString → Prop)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) own reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) own)
    (hsplit : SplitsScopes own)
    (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat) (hconds : GivesConditions own Nodes weight most)
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight ownVisited)
    (haddress : AddressesGroups (GF := GF) (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.groupAddress))
    (hbounds' : AddBoundsAnswers other) (hnames' : NamesAnswers namesSame own) (hnode' : MakesNode (GF := GF) nodeOf)
    (hwalk' : WalksNodes inspectOnce Nodes weight ownVisited)
    (hshare' : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight (fun _ => iprop(True))) : True := by
  have hbounds := addBoundsAnswers_of_splits own hsplit
  have hnames := names_answers own Nodes weight most hconds newNode_makes hwalk
  in_place hbounds hnames newNode_makes hwalk
  fail_if_success in_place hbounds' hnames newNode_makes hwalk
  fail_if_success in_place hbounds hnames' newNode_makes hwalk
  fail_if_success in_place hbounds hnames hnode' hwalk
  fail_if_success in_place hbounds hnames newNode_makes hwalk'
  fail_if_success have _ := names_answers own Nodes weight most hconds newNode_makes hshare'
  trivial

end discharge

end Perennial.CipherBridge
