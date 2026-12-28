/-
`compile` itself, from its first line to its return (`snapshot.go:37-123`), for every revision whose policies can name at
most 2^62 groups and whose texts the parser's premise is about (`short`): it returns `nil, nil` and an error, or a nil
error and a value that meets `CompileRetainsExactly`.

**This rests on premises about seven functions that `compile` calls, and none of them is shown of the Go in this file:**
`ParsePolicy`, `annotations`, `addBounds`, `principalIdentityNames`, `groupAddress`, and cedar-go's `NewNode` and
`Inspect`; and on one about the memory of a policy (`GivesConditions`). The sort is Go's own (`Proof/SortGroups.lean`).
`Controls/PremisesTogether.lean` meets six of the functions' premises and the one about the memory at once, with
stand-ins and one memory. That is no evidence about the Go, and `addBounds` is not in it.
-/
module

public import CipherProof.Proof.CompileRefuses
public import CipherProof.Proof.PolicyLoop
public import CipherProof.Proof.SortGroups

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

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

/-- What is asked of `groupAddress`: some string for every id. -/
def AddressesGroups (address : val) : Prop :=
  ∀ s : GoString, {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
    (App (Val address) (Val #s)) {{ (a : GoString), RET #a; True }}

/-- The groups found so far, in the map that `rememberGroup` writes, with room for `n` more: there are never more than
2^62, which is what Go's sort can take. -/
def groupsFound (groups_ptr : Loc) (mg : GoMap) (n : Nat) : IProp GF :=
  iprop(isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
    groups_ptr ↦ mg ∗ ∃ g : GMap GoEntityUID GoString, ownMap mg (DFrac.own 1) g ∗ ⌜GMap.size g + n ≤ 2 ^ 62⌝)

attribute [-instance] pure_wp_slice_for_range in
/-- `compile`. When it returns a nil error, the stored policies are the revision's, and each view holds
exactly the ones that its key's two scope tests keep. `inner` is what the memory of the views holds, and the scopes are
those of the policy stored at each pointer. Of an error it says only that nothing else is returned: not when there is
one. It says nothing of the limits, the groups or the names.

`hshort` and `hfew` are conditions on the revision and not on the Go: each text is one that the parser's premise is about,
and with at most `most` nodes in a policy's conditions, all the policies together can name at most 2^62 groups. -/
theorem wp_compile_retains (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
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
                policies⌝)) }} := by
  wp_start as ⟨Hcreds, Hprofs, Hpols⟩
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  haveI : go.IntoValInj GoResourceKey := intoValInj_resourceKey (hlc := hlc) (GF := GF)
  wp_auto
  wp_apply (wp_map_make2 (K := GoString) (V := CredentialRow) _ _ _) as %mc Hmc
  try wp_auto
  wp_apply (wp_map_make2 (K := GoString) (V := ProfileRow) _ _ _) as %mp Hmp
  try wp_auto
  wp_apply (wp_map_make2 (K := GoPolicyID) (V := Loc) _ _ _) as %mq Hmq
  try wp_auto
  wp_apply (wp_map_make2 (K := GoResourceKey) (V := Loc) _ _ _) as %mv Hmv
  try wp_auto
  wp_apply (wp_map_make1 (K := GoEntityUID) (V := Bool) _ _) as %mi Hmi
  try wp_auto
  let cv : Compiled := ⟨mc, mp, zero_val GoSlice, mq, mv, mi⟩
  -- the loop over the credentials
  wp_bind (App (App (Val (slice.forRange CredentialRow.ty)) _) _)
  iapply (wp_wand (Φ := credLoopEnds c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr» «$res2_ptr» cv rev
    null map.nil interface.nil ∅ ∅ rows.Credentials' dq creds))
    $$ [Hcreds «$res0» «$res1» «$res2» revision Hmc Hmv «$r0» c row]
  · -- a closure that `compile` writes out is the value that the theorems about loops take
    rw [recv_eq_func_mk]
    have hloop := wp_credential_loop_ends (GF := GF) c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr»
      «$res2_ptr» cv rev null map.nil interface.nil ∅ ∅ rows.Credentials' creds dq (fun r _ => by simp)
      (fun r _ => by simp)
    unfold credentialBody credentialBodyExpr credentialBodyExprOf at hloop
    iapply hloop $$ Hpkg2 Hcreds
    unfold credLoopInv
    iexists (zero_val CredentialRow), ∅, ∅
    iframe
    isplitr
    · iexact Hpkg
    isplitr
    · unfold ownViews
      iapply Iris.BI.BigSepM.bigSepM_empty.2
      itrivial
    ipureintro
    exact ⟨fun s r => by simp, fun k => by simp⟩
  iintro %v Hends
  unfold credLoopEnds
  icases Hends with ⟨Hcreds, (⟨⟨%hv, %hok⟩, Hinv⟩ | ⟨%e, %m, %r, ⟨%hv, %hbad⟩, Hinv⟩)⟩
  rotate_left
  · subst hv
    unfold credLoopInv
    icases Hinv with ⟨%old, %names, %V, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», -⟩
    wp_auto
    iapply HΦ
    iframe
    ileft
    iexists e
    ipureintro
    exact ⟨rfl, rfl, rfl⟩
  subst hv
  unfold credLoopInv
  icases Hinv with ⟨%old, %names, %V, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», Hmc, Hmv, Hviews, %hnames⟩
  wp_auto
  -- the loop over the profiles
  wp_bind (App (App (Val (slice.forRange ProfileRow.ty)) _) _)
  iapply (wp_wand (Φ := profLoopEnds c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr» «$res2_ptr» cv rev
    null map.nil interface.nil names (DFrac.own 1) ∅ V rows.Profiles' dq profs))
    $$ [Hprofs «$res0» «$res1» «$res2» revision Hmc Hmp Hmv Hviews Hcl c row]
  · rw [recv_eq_func_mk]
    have hloop := wp_profile_loop_ends (GF := GF) c_ptr «$r0_ptr» row_ptr revision_ptr «$res0_ptr» «$res1_ptr»
      «$res2_ptr» cv rev null map.nil interface.nil names (DFrac.own 1) ∅ V rows.Profiles' profs dq
      (fun r _ => by simp) (fun r _ => profile_views_new hnames.2 r)
    unfold profileBody profileBodyExpr profileBodyExprOf at hloop
    iapply hloop $$ Hpkg2 Hprofs
    unfold profLoopInv
    iexists (zero_val ProfileRow), ∅, V
    iframe
    isplitr
    · iexact Hpkg
    ipureintro
    exact ⟨fun s r => by simp, fun k => by simp⟩
  iintro %v2 Hends
  unfold profLoopEnds
  icases Hends with ⟨Hprofs, (⟨⟨%hv2, %hok2⟩, Hinv⟩ | ⟨%e, %m, %r, ⟨%hv2, %hbad2⟩, Hinv⟩)⟩
  rotate_left
  · subst hv2
    unfold profLoopInv
    icases Hinv with ⟨%old2, %pnames, %V2, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», -⟩
    wp_auto
    iapply HΦ
    iframe
    ileft
    iexists e
    ipureintro
    exact ⟨rfl, rfl, rfl⟩
  subst hv2
  unfold profLoopInv
  icases Hinv with ⟨%old2, %pnames, %V2, -, c, Hcl, row, revision, «$res0», «$res1», «$res2», Hmp, Hmc, Hmv, Hviews, %hpnames⟩
  wp_auto
  -- the groups found, the closure that finds them, and the limits (`:70-76`)
  wp_apply (wp_map_make1 (K := GoEntityUID) (V := GoString) _ _) as %mg Hmg
  try wp_auto
  wp_apply (wp_map_make1 (K := GoEntityUID) (V := bounds) _ _) as %ml Hml
  try wp_auto
  -- the closure `rememberGroup`, as `compile` stores it, keeps the groups
  ihave Hclosure : (∃ f : GoFunc, rememberGroup_ptr ↦ f ∗ ⌜RemembersGroups f (groupsFound (GF := GF) groups_ptr mg)⌝) $$ [rememberGroup]
  · iexists _
    isplitl [rememberGroup]
    · iexact rememberGroup
    ipureintro
    refine ⟨fun a b hab => ?_, fun n e => ?_⟩
    · unfold groupsFound
      iintro ⟨#Hinit, Hgptr, ⟨%g, Hg, %hfit⟩⟩
      isplitr
      · iexact Hinit
      isplitl [Hgptr]
      · iexact Hgptr
      iexists g
      isplitl [Hg]
      · iexact Hg
      ipureintro
      omega
    iintro %Ψ Hg HΨ
    unfold groupsFound
    icases Hg with ⟨#Hinit, Hgptr, ⟨%g, Hg, %hfit⟩⟩
    wp_auto
    wp_if_destruct
    · wp_apply (haddress e.ID') as %a -
      wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.types.EntityUID.ty mg g e a) $$ Hg as Hg
      iapply HΨ
      isplitr
      · iexact Hinit
      isplitl [Hgptr]
      · iexact Hgptr
      iexists _
      isplitl [Hg]
      · iexact Hg
      ipureintro
      rw [GMap.map_size_insert]
      split <;> omega
    · iapply HΨ
      isplitr
      · iexact Hinit
      isplitl [Hgptr]
      · iexact Hgptr
      iexists g
      isplitl [Hg]
      · iexact Hg
      ipureintro
      omega
  icases Hclosure with ⟨%f, rememberGroup, %hf⟩
  -- the loop over the policies (`:77-115`)
  wp_bind (App (App (Val (slice.forRange PolicyRow.ty)) _) _)
  rw [recv_eq_func_mk]
  have hloop := wp_policy_loop_ends (GF := GF) own reads short hparse hann hbounds hids c_ptr «$r0_ptr» row_ptr revision_ptr
    limits_ptr rememberGroup_ptr «$res0_ptr» «$res1_ptr» «$res2_ptr» cv rev null map.nil interface.nil V2 (DFrac.own 1) ml
    names (DFrac.own 1) pnames (DFrac.own 1) f (groupsFound groups_ptr mg) hf Nodes weight most hconds hnode Share hwalk
    rows.Policies' pols hshort dq
  unfold policyBody policyBodyExpr policyBodyExprOf at hloop
  ihave Hloop := hloop $$ [] Hpols [Hmq Hmi c Hcl revision «$res0» «$res1» «$res2» Hmp Hmc Hmv Hviews Hmg groups rememberGroup
    Hml limits row]
  · isplitr
    · iexact Hpkg
    iexact Hpkg2
  · unfold policyLoopInv
    iexists ∅, (fun _ => ∅), (fun _ => (interface.nil, interface.nil)), (fun _ => zero_val GoTree), mi, ∅, (zero_val PolicyRow)
    isplitr
    · ipureintro
      exact rowsKept_empty reads V2 _ _
    unfold ownNames ownStored groupsFound
    iframe
    isplitr
    · iapply Iris.BI.BigSepM.bigSepM_empty.2
      itrivial
    isplitr
    · iexact Hpkg
    ipureintro
    simpa [GMap.map_size_empty] using hfew
  iapply wp_wand $$ Hloop
  iintro %v3 ⟨Hpols, Hends⟩
  icases Hends with (⟨%hv3, Hinv⟩ | ⟨%e, %hv3, «$res0», «$res1», «$res2»⟩)
  rotate_left
  · subst hv3
    wp_auto
    iapply HΦ
    iframe Hcreds Hprofs Hpols
    ileft
    iexists e
    ipureintro
    exact ⟨rfl, rfl, rfl⟩
  subst hv3
  unfold policyLoopInv
  icases Hinv with ⟨%policies, %inner, %scopesOf, %trees, %m, %lims, %old3, %hkept, c, Hcl, Hids, row, revision, «$res0», «$res1»,
    «$res2», Hmq, limits, Hml, Hmc, Hmp, Hmv, Hviews, Hstored, rememberGroup, Hgroups⟩
  unfold groupsFound
  icases Hgroups with ⟨-, groups, ⟨%g, Hmg, %hfit⟩⟩
  have hsize : GMap.size g ≤ 2 ^ 62 := Nat.le_trans (Nat.le_add_right _ _) hfit
  wp_auto
  -- the loop that lists the groups found (`:116-118`), in whatever order Go takes them
  wp_bind (App (App (Val (map.forRange github_com.cedar_policy.cedar_go.types.EntityUID.ty go.string)) _) _)
  rw [recv_eq_func_mk]
  ihave Hempty : (∃ (sl : GoSlice) (gs : List groupID), ⌜sl = cv.groupIDs' ∧ gs = []⌝ ∗ (sl ↦* gs : IProp GF) ∗ ownSliceCap groupID sl (DFrac.own 1)) $$ []
  · iexists slice.nil, []
    isplitr
    · ipureintro
      exact ⟨rfl, rfl⟩
    isplitr
    · iapply ownSlice_nil
    iapply ownSliceCap_nil
  icases Hempty with ⟨%sl₀, %gs₀, %hnil, Hgs, Hcap⟩
  obtain ⟨hsl₀, hgs₀⟩ := hnil
  iapply (wp_map_for_range (K := GoEntityUID) (V := GoString)
    (fun _ i => iprop(∃ (sl : GoSlice) (gs : List groupID) (a : GoString) (u : GoEntityUID),
      c_ptr ↦ «$r0_ptr» ∗ «$r0_ptr» ↦ ({ cv with principalIdentities' := m, groupIDs' := sl } : Compiled) ∗
      (sl ↦* gs : IProp GF) ∗ ownSliceCap groupID sl (DFrac.own 1) ∗ address_ptr ↦ a ∗ id_ptr ↦ u ∗
      ⌜(gs.length : Int) = i⌝))
    _ github_com.cedar_policy.cedar_go.types.EntityUID.ty go.string mg g (DFrac.own 1)) $$ Hmg
  iintro %keys %hkeys
  isplitl [c Hcl Hgs Hcap address id]
  · iexists sl₀, gs₀, _, _
    rw [hsl₀]
    iframe
    ipureintro
    rw [hgs₀]
    rfl
  isplitr
  · imodintro
    iintro %i %key %a %hik ⟨%sl, %gs, %a', %u, c, Hcl, Hgs, Hcap, address, id, %hlen⟩
    wp_auto
    wp_apply wp_slice_literal (V := groupID) [(⟨key, a⟩ : groupID)]
    isplitr
    · ipureintro
      rfl
    iintro %one ⟨Hone, -⟩
    wp_auto
    wp_apply (wp_slice_append (V := groupID) sl gs _ [(⟨key, a⟩ : groupID)] (DFrac.own 1)) $$ [Hgs Hcap Hone]
      as %sl' ⟨Hgs, Hcap, -⟩
    · iframe
    try wp_auto
    unfold forMapPostcondition
    iright
    ileft
    isplitr
    · ipureintro
      rfl
    iexists sl', _, _, _
    iframe
    ipureintro
    rw [List.length_append]
    simp only [List.length_cons, List.length_nil]
    omega
  iintro ⟨%sl, %gs, %a', %u, c, Hcl, Hgs, Hcap, address, id, %hlen⟩ Hmg
  wp_auto
  -- the sort (`:119-121`), and the return
  rw [recv_eq_func_mk]
  have hs := wp_sort_groups (GF := GF) sl gs (by omega)
  unfold groupOrder at hs
  wp_apply hs $$ [Hgs] as %gs' ⟨Hgs, -⟩
  · iframe
    try iexact Hpkg
  try wp_auto
  ihave %hcontents := ownViews_retains V2 inner scopesOf policies hkept.2.1 $$ Hviews
  obtain ⟨contents, hcontents, hretains⟩ := hcontents
  iapply HΦ
  iframe Hcreds Hprofs Hpols
  iright
  isplitr
  · ipureintro
    rfl
  iexists _, V2, policies, inner, trees, scopesOf, contents
  iframe
  ipureintro
  refine ⟨hcontents, hkept.2.2, fun _ => ⟨?_, hretains⟩⟩
  have hrows := hkept.1
  rwa [List.take_length] at hrows

end compiles

end Perennial.CipherBridge
