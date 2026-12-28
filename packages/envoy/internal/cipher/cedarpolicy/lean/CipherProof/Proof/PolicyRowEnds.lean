/-
One row of the loop of `compile` over the policies (`snapshot.go:77-115`), whose id no earlier row has, from the first
line of the loop's body to each way out of it: an error, or the next row. It is about the body as it stands in
`compile` (`Proof/PolicyBody.lean`).

The functions that a row calls and that are not proved here are premises, each a `def ... : Prop`: `ParsePolicy`
(`ParsesAs`), `annotations`, `addBounds`, `principalIdentityNames`, the closure `rememberGroup`, and cedar-go's `NewNode`
and `Inspect`. Nothing in this file says that the Go meets them.
-/
module

public import CipherProof.Proof.PolicyDuplicate
public import CipherProof.Proof.ErrorfPolicy
public import CipherProof.Proof.PolicyRow
public import Perennial.Golang.Theory.IfJoin

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section parse
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The premise about `annotations`: it gives back the policy it reads, and returns some bounds with a nil error,
or an error that `fmt` can print. `compile`'s result about what each view retains needs no more of it. -/
def AnnotationsAnswers (ann : val) (own : GoTree → IProp GF) : Prop :=
  ∀ (pv : Policy) (t : GoTree),
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        ownPolicy own pv.cedar' t }}
      (App (Val ann) (Val #pv))
    {{ (b : bounds) (err : GoInterface), RET (PairV #b #err);
        ownPolicy own pv.cedar' t ∗ (⌜err = interface.nil⌝ ∨ ∃ e : GoInterfaceOk, ⌜err = interface.ok e⌝ ∗ PrintableError e) }}

/-- The premise about `addBounds`: for a policy whose scopes have honest Go types, it reads the policy and the two
maps of rows, and leaves some limits. -/
def AddBoundsAnswers (own : GoTree → IProp GF) : Prop :=
  ∀ (cl : Loc) (cv : Compiled) (pv : Policy) (t : GoTree) (b : bounds) (mref : GoMap) (lims : GMap GoEntityUID bounds)
    (creds : GMap GoString CredentialRow) (profs : GMap GoString ProfileRow) (dqc dqp : DFrac),
    ScopeCoversTyped t.Action' → ScopeCoversTyped t.Resource' →
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        cl ↦ cv ∗ ownMap cv.credentials' dqc creds ∗ ownMap cv.profiles' dqp profs ∗ ownMap mref (DFrac.own 1) lims ∗
        ownPolicy own pv.cedar' t }}
      (App (App (App (Val #(methods
        github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Compiled.ty.PointerType go!"addBounds" #cl))
        (Val #mref)) (Val #pv)) (Val #b))
    {{ (lims' : GMap GoEntityUID bounds), RET #();
        cl ↦ cv ∗ ownMap cv.credentials' dqc creds ∗ ownMap cv.profiles' dqp profs ∗ ownMap mref (DFrac.own 1) lims' ∗
        ownPolicy own pv.cedar' t }}

/-- The set of names that `compile` keeps, or nil once a policy has ended it. -/
def ownNames (m : GoMap) : IProp GF :=
  iprop(⌜m = map.nil⌝ ∨ ∃ ids : GMap GoEntityUID Bool, ownMap m (DFrac.own 1) ids)

/-- The premise about `principalIdentityNames`: for a policy whose scopes have honest Go types, it gives
back the policy, and leaves some set of names. -/
def NamesAnswers (names : val) (own : GoTree → IProp GF) : Prop :=
  ∀ (pv : Policy) (t : GoTree) (m : GoMap) (ids : GMap GoEntityUID Bool), TreeTyped t →
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        ownPolicy own pv.cedar' t ∗ ownMap m (DFrac.own 1) ids }}
      (App (App (Val names) (Val #pv)) (Val #m))
    {{ (b : Bool) (ids' : GMap GoEntityUID Bool), RET #b;
        ownPolicy own pv.cedar' t ∗ ownMap m (DFrac.own 1) ids' }}

/-- What is asked of the closure `rememberGroup` (`:71-75`): `Groups n` is the groups found so
far with room for `n` more, and a call takes the room of one. -/
def RemembersGroups (remember : GoFunc) (Groups : Nat → IProp GF) : Prop :=
  (∀ n m : Nat, m ≤ n → Groups n ⊢ Groups m) ∧
    ∀ (n : Nat) (e : GoEntityUID), {{ Groups (n + 1) }} (App (Val #remember) (Val #e)) {{ RET #(); Groups n }}

/-- A condition of a policy, `x/exp/ast.ConditionType`. -/
abbrev Condition := github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType

/-- What is asked of `own` for the walk over the conditions: it holds their array and their nodes, and takes both back.
`weight` is the number of nodes that a condition has, and a policy has at most `most`. -/
def GivesConditions (own : GoTree → IProp GF) (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat) :
    Prop :=
  ∀ t : GoTree, own t ⊢ ∃ (sl : GoSlice) (dq : DFrac) (cs : List Condition), ⌜t.Conditions' = sl⌝ ∗
    ⌜(cs.map weight).sum ≤ most⌝ ∗ (sl ↦*{dq} cs : IProp GF) ∗ Nodes cs ∗ ((sl ↦*{dq} cs : IProp GF) -∗ Nodes cs -∗ own t)

/-- A node holds a value of the Go type that it says, as far as `literal` looks: a `NodeValue`, and in it an
`EntityUID`. -/
def NodeTyped (n : GoInterface) : Prop :=
  ∀ v : val, n = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.ty v →
    ∃ x : github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue, v = #x ∧
      ∀ w : val, x.Value' = interface.mkOk github_com.cedar_policy.cedar_go.types.EntityUID.ty w →
        ∃ e : GoEntityUID, w = #e

/-- `literal`, at an entity: it answers for every honest node. Which entity it gives is not said. -/
theorem wp_literal_uid (n : GoInterface) (hn : NodeTyped n) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy }}
      (App (Val #(functions github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.literal
        [github_com.cedar_policy.cedar_go.types.EntityUID.ty])) (Val #n))
    {{ (e : GoEntityUID) (ok : Bool), RET (PairV #e #ok); True }} := by
  wp_start
  cases n with
  | nil =>
    wp_auto
    iapply HΦ
    itrivial
  | ok i =>
    obtain ⟨t, v⟩ := i
    by_cases ht : t = github_com.cedar_policy.cedar_go.x.exp.ast.NodeValue.ty
    · subst ht
      obtain ⟨x, rfl, hx⟩ := hn v rfl
      obtain ⟨g⟩ := x
      cases g with
      | nil =>
        repeat' (first
          | wp_auto
          | simp only [↓reduceIte, decide_false, decide_true]
          | wp_if_destruct)
        all_goals iapply HΦ
        all_goals itrivial
      | ok i' =>
        obtain ⟨t', w⟩ := i'
        by_cases ht' : t' = github_com.cedar_policy.cedar_go.types.EntityUID.ty
        · subst ht'
          obtain ⟨e, rfl⟩ := hx w rfl
          repeat' (first
            | wp_auto
            | simp only [↓reduceIte, decide_false, decide_true]
            | wp_if_destruct)
          all_goals iapply HΦ
          all_goals itrivial
        · repeat' (first
            | wp_auto
            | simp only [ht', ↓reduceIte, decide_false, decide_true]
            | wp_if_destruct)
          all_goals iapply HΦ
          all_goals itrivial
    · repeat' (first
        | wp_auto
        | simp only [ht, ↓reduceIte, decide_false, decide_true]
        | wp_if_destruct)
      all_goals iapply HΦ
      all_goals itrivial

/-- The Go type `x/exp/ast.Node`, which holds one node. -/
abbrev AstNode := github_com.cedar_policy.cedar_go.x.exp.ast.Node

/-- What is asked of `xast.NewNode`: it holds the node it is given. -/
def MakesNode (newNode : val) : Prop :=
  ∀ g : GoInterface, {{ (True : IProp GF) }} (App (Val newNode) (Val #g)) {{ (nd : AstNode), RET #nd; ⌜nd.v' = g⌝ }}

/-- What is asked of `xast.Inspect`: over a condition's body it calls `fn` on honest nodes alone, at most as many times as
the body has nodes, and it gives the nodes back. `I n` is what a caller keeps with room for `n` more calls.
`Share` is the memory of a node that `fn` may read while it is called, such as the array of a set, and has to give back. `fn` is a Go function and not any value that can be called: Go keeps
it in a cell of a function type, so the Go's `Inspect` could not meet a premise about every such value. -/
def WalksNodes (inspect : val) (Nodes : List Condition → IProp GF) (weight : Condition → Nat)
    (Share : GoInterface → IProp GF) : Prop :=
  ∀ (cs : List Condition) (c : Condition), c ∈ cs → ∀ nd : AstNode, nd.v' = c.Body' → ∀ (fn : GoFunc) (I : Nat → IProp GF),
    (∀ n m : Nat, m ≤ n → I n ⊢ I m) →
    (∀ (n : Nat) (node : GoInterface), NodeTyped node →
      {{ I (n + 1) ∗ Share node }} (App (Val #fn) (Val #node)) {{ (b : Bool), RET #b; I n ∗ Share node }}) →
    ∀ n : Nat, {{ I (n + weight c) ∗ Nodes cs }} (App (App (Val inspect) (Val #nd)) (Val #fn)) {{ RET #(); I n ∗ Nodes cs }}

attribute [-instance] pure_wp_slice_for_range in
/-- One row whose id is new. It returns `nil, nil` and an error when the parser fails, when the row's effect is not the
policy's, or when `annotations` fails. Otherwise the row's policy is stored, and what held of the rows before it holds
with it (`rowsKept`): each view has the policies that its key can match, and no other. -/
theorem wp_policy_row_ends (own : GoTree → IProp GF) (reads : GoString → GoInterface × GoInterface → Prop)
    (short : GoString → Prop)
    (hparse : ParsesAs (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.ParsePolicy) own reads short)
    (hann : AnnotationsAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.annotations) own)
    (hbounds : AddBoundsAnswers own)
    (hnames : NamesAnswers (@! github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.principalIdentityNames) own)
    (c_ptr cl row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (old row : PolicyRow) (v0 : Loc) (v1 : GoMap) (v2 : GoInterface) (policies : GMap GoPolicyID Loc)
    (rows : List (GoPolicyID × GoString)) (views : GMap GoResourceKey Loc) (dqv : DFrac)
    (before : GoResourceKey → GMap GoPolicyID Loc) (scopesOf : Loc → GoInterface × GoInterface)
    (trees : GoPolicyID → GoTree) (hkept : rowsKept reads rows views policies before scopesOf trees)
    (mref : GoMap) (lims : GMap GoEntityUID bounds) (creds : GMap GoString CredentialRow) (dqc : DFrac)
    (profs : GMap GoString ProfileRow) (dqp : DFrac) (remember : GoFunc) (Groups : Nat → IProp GF)
    (hrem : RemembersGroups remember Groups) (Nodes : List Condition → IProp GF) (weight : Condition → Nat) (most : Nat)
    (hconds : GivesConditions own Nodes weight most)
    (hnode : MakesNode (GF := GF) (@! github_com.cedar_policy.cedar_go.x.exp.ast.NewNode))
    (Share : GoInterface → IProp GF)
    (hwalk : WalksNodes (@! github_com.cedar_policy.cedar_go.x.exp.ast.Inspect) Nodes weight Share)
    (n : Nat) (hshort : short row.Text')
    (j : w64) (Φ : val → IProp GF) (hnew : policies !! row.ID' = none) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.fmt ∗
        c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ old ∗ revision_ptr ↦ rev ∗ res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
        ownMap cv.policies' (DFrac.own 1) policies ∗ limits_ptr ↦ mref ∗ ownMap mref (DFrac.own 1) lims ∗
        ownMap cv.credentials' dqc creds ∗ ownMap cv.profiles' dqp profs ∗ ownNames cv.principalIdentities' ∗
        ownMap cv.resourceViews' dqv views ∗ ownViews views before ∗ ownStored own policies trees ∗
        remember_ptr ↦ remember ∗ Groups (n + most + 1)) -∗
      (∀ e : GoInterfaceOk, ((c_ptr ↦ cl ∗ cl ↦ cv ∗ row_ptr ↦ row ∗ revision_ptr ↦ rev ∗
        res0 ↦ (null : Loc) ∗ res1 ↦ (map.nil : GoMap) ∗ res2 ↦ (interface.ok e) ∗
        ownMap cv.policies' (DFrac.own 1) policies : IProp GF) -∗ Φ (returnVal #()))) -∗
      (∀ (l : Loc) (t : GoTree) (m : GoMap) (lims' : GMap GoEntityUID bounds)
          (after : GoResourceKey → GMap GoPolicyID Loc) (scopesOf' : Loc → GoInterface × GoInterface),
        ⌜rowsKept reads (rows ++ [(row.ID', row.Text')]) views (<[row.ID' := l]> policies) after scopesOf'
            (treesWith trees row.ID' t)⌝ -∗
        ((c_ptr ↦ cl ∗ cl ↦ ({ cv with principalIdentities' := m } : Compiled) ∗ ownNames m ∗ row_ptr ↦ row ∗
          revision_ptr ↦ rev ∗ res0 ↦ v0 ∗ res1 ↦ v1 ∗ res2 ↦ v2 ∗
          ownMap cv.policies' (DFrac.own 1) (<[row.ID' := l]> policies) ∗ limits_ptr ↦ mref ∗
          ownMap mref (DFrac.own 1) lims' ∗ ownMap cv.credentials' dqc creds ∗ ownMap cv.profiles' dqp profs ∗
          ownMap cv.resourceViews' dqv views ∗ ownViews views after ∗
          ownStored own (<[row.ID' := l]> policies) (treesWith trees row.ID' t) ∗ remember_ptr ↦ remember ∗ Groups n
            : IProp GF)) -∗ Φ executeVal) -∗
      WP (App (App (Val #(policyBody c_ptr row_ptr revision_ptr limits_ptr remember_ptr res0 res1 res2))
        (Val #j)) (Val #row)) {{ Φ }} := by
  iintro ⟨#Hinit, #Hfmt, Hc, Hcl, Hrow, Hrev, H0, H1, H2, Hpol, Hlim, Hlims, Hcreds, Hprofs, Hids, Hviews, Hinner,
    Hstored, Hrem, Hgroups⟩ HΦ HΨ
  unfold policyBody policyBodyExpr policyBodyExprOf
  wp_auto
  wp_apply wp_map_lookup2 github_com.cedar_policy.cedar_go.PolicyID.ty
    (go.GoType.PointerType github_com.cedar_policy.cedar_go.Policy.ty) cv.policies' policies row.ID' (DFrac.own 1)
    $$ [Hpol] as Hpol
  · iframe
  wp_if_destruct
  · exfalso
    simp [hnew] at Hif
  wp_apply (hparse row.ID' row.Text' hshort) as %pv %err Hparsed
  unfold parsedOwns
  icases Hparsed with (⟨⟨%herr, %hid⟩, ⟨%t, ⟨%hreads, %htyped⟩, Hpolicy⟩⟩ | ⟨%e, %herr, #He⟩)
  rotate_left
  · -- the parser's error, wrapped (`snapshot.go:84`)
    subst herr
    wp_auto
    wp_apply wp_slice_literal (V := GoInterface) [interface.mkOk go.int64 #rev, interface.ok e]
    isplitr
    · ipureintro; rfl
    iintro %sl ⟨Hsl, -⟩
    wp_auto
    wp_apply (errorf_revision_wraps rev e _) $$ [Hsl] as %e' -
    · iframe
      iexact He
    iapply HΦ
    iframe
  subst herr
  obtain ⟨ht1, ht2, ht3⟩ := htyped
  wp_auto
  unfold ownPolicy
  icases Hpolicy with ⟨%tl, Hast, Heff, Hann, Hprin, Hact, Hres, Hcond, Hoff, Hown⟩
  wp_apply (wp_Policy_Effect p_ptr tl pv t.Effect' _ _ _) $$ [p Hast Heff] as ⟨p, Hast, Heff⟩
  · iframe
  wp_if_destruct
  rotate_left
  · -- the row's effect is not the policy's (`snapshot.go:87`)
    wp_apply (wp_Policy_Effect p_ptr tl pv t.Effect' _ _ _) $$ [p Hast Heff] as ⟨p, Hast, Heff⟩
    · iframe
    wp_apply wp_slice_literal (V := GoInterface) [interface.mkOk go.string #row.ID',
      interface.mkOk go.string #row.Effect', interface.mkOk go.string #(effectWord t.Effect')]
    isplitr
    · ipureintro; rfl
    iintro %sl ⟨Hsl, -⟩
    wp_auto
    wp_apply (errorf_policy_effect row.ID' row.Effect' (effectWord t.Effect') _) $$ [Hsl] as %e -
    · iframe
    iapply HΦ
    iframe
  -- `annotations` reads the policy, and compile keeps only whether it failed
  ihave Hpolicy : ownPolicy own pv.cedar' t $$ [Hast Heff Hann Hprin Hact Hres Hcond Hoff Hown]
  · unfold ownPolicy
    iexists tl
    iframe
  wp_apply (hann pv t) $$ [Hpolicy] as %b %err ⟨Hpolicy, Hans⟩
  · iframe
  icases Hans with (%herr | ⟨%e, %herr, #He⟩)
  rotate_left
  · -- its error, wrapped (`snapshot.go:91`)
    subst herr
    wp_auto
    wp_apply wp_slice_literal (V := GoInterface) [interface.mkOk go.int64 #rev, interface.ok e]
    isplitr
    · ipureintro; rfl
    iintro %sl ⟨Hsl, -⟩
    wp_auto
    wp_apply (errorf_revision_wraps rev e _) $$ [Hsl] as %e' -
    · iframe
      iexact He
    iapply HΦ
    iframe
  subst herr
  wp_auto
  -- the policy is stored (`snapshot.go:93`)
  wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.PolicyID.ty cv.policies' policies row.ID' pv.cedar')
    $$ Hpol as Hpol
  -- a permit adds its bounds to the limits (`:94-96`)
  unfold ownPolicy
  icases Hpolicy with ⟨%tl, Hast, Heff, Hann, Hprin, Hact, Hres, Hcond, Hoff, Hown⟩
  wp_apply (wp_Policy_tree p_ptr pv tl _ _ _) $$ [p Hast] as ⟨p, Hast⟩
  · iframe
  ihave Hpolicy : ownPolicy own pv.cedar' t $$ [Hast Heff Hann Hprin Hact Hres Hcond Hoff Hown]
  · unfold ownPolicy
    iexists tl
    iframe
  wp_if_join (fun v => (iprop(∃ lims' : GMap GoEntityUID bounds, ⌜v = executeVal⌝ ∗
      c_ptr ↦ cl ∗ limits_ptr ↦ mref ∗ p_ptr ↦ pv ∗ cl ↦ cv ∗ ownMap cv.credentials' dqc creds ∗
      ownMap cv.profiles' dqp profs ∗ ownMap mref (DFrac.own 1) lims' ∗ ownPolicy own pv.cedar' t) : IProp GF))
    with [Hc Hlim p ann Hcl Hcreds Hprofs Hlims Hpolicy]
  · wp_apply (hbounds cl cv pv t b mref lims creds profs dqc dqp ht1 ht2) $$ [Hcl Hcreds Hprofs Hlims Hpolicy]
      as %lims' ⟨Hcl, Hcreds, Hprofs, Hlims, Hpolicy⟩
    · iframe
    iexists lims'
    iframe
    ipureintro
    rfl
  · iexists lims
    iframe
  iintro %v ⟨%lims', %hv, Hc, Hlim, p, Hcl, Hcreds, Hprofs, Hlims, Hpolicy⟩
  subst hv
  wp_auto
  -- the set of names, which one policy can end (`:97-99`)
  wp_bind (If (If _ _ _) _ _)
  iapply (wp_wand (Φ := fun v => (iprop(∃ m : GoMap, ⌜v = executeVal⌝ ∗ c_ptr ↦ cl ∗ p_ptr ↦ pv ∗
      cl ↦ ({ cv with principalIdentities' := m } : Compiled) ∗ ownNames m ∗ ownPolicy own pv.cedar' t) : IProp GF)))
    $$ [Hc p Hcl Hids Hpolicy]
  · unfold ownNames
    icases Hids with (%hnil | ⟨%ids, Hids⟩)
    · simp only [hnil, decide_true, Bool.not_true]
      wp_auto
      iexists cv.principalIdentities'
      iframe
      isplitr
      · ipureintro
        rfl
      ileft
      ipureintro
      exact hnil
    · wp_if_destruct
      · iexists cv.principalIdentities'
        iframe
      · wp_apply (hnames pv t cv.principalIdentities' ids ⟨ht1, ht2, ht3⟩) $$ [Hpolicy Hids] as %b %ids' ⟨Hpolicy, Hids⟩
        · iframe
        cases b
        · simp only [Bool.not_false]
          wp_auto
          iexists map.nil
          iframe
          isplitr
          · ipureintro
            rfl
          ileft
          ipureintro
          rfl
        · simp only [Bool.not_true]
          wp_auto
          iexists cv.principalIdentities'
          iframe
          ipureintro
          rfl
  iintro %v ⟨%m, %hv, Hc, p, Hcl, Hids, Hpolicy⟩
  subst hv
  wp_auto
  -- the loop over the views (`:100-105`)
  wp_bind (App (App (Val (map.forRange resourceKey.ty github_com.cedar_policy.cedar_go.PolicyMap.ty)) _) _)
  rw [recv_eq_func_mk]
  have hloop := wp_policy_row_views (GF := GF) own reads rows cv.resourceViews' views dqv policies before scopesOf trees
    view_ptr key_ptr p_ptr id_ptr pv row.ID' row.Text' t hnew hkept hreads (scopeTyped_of_covers ht1) (scopeTyped_of_covers ht2)
  unfold viewBody viewBodyExpr at hloop
  iapply hloop $$ [Hviews Hinner Hstored Hpolicy view key id p]
  · iframe
    iexact Hinit
  iintro ⟨Hviews, Hstored, -, -, id, p, ⟨%after, %scopesOf', Hinner, %hkept'⟩⟩
  wp_auto
  -- the group that the principal scope names (`:106`): the policy is read where the loop stored it
  have hget : (<[row.ID' := pv.cedar']> policies : GMap GoPolicyID Loc) !! row.ID' = some pv.cedar' := by
    simp [GMap.lookup_insert_eq_iff]
  have hsame : treesWith trees row.ID' t row.ID' = t := by simp [treesWith]
  icases (ownStored_borrow own _ (treesWith trees row.ID' t) row.ID' pv.cedar' hget) $$ Hstored with ⟨Hpolicy, Hback⟩
  rw [hsame]
  unfold ownPolicy
  icases Hpolicy with ⟨%tl', Hast, Heff, Hann, Hprin, Hact, Hres, Hcond, Hoff, Hown⟩
  wp_apply (wp_Policy_tree p_ptr pv tl' _ _ _) $$ [p Hast] as ⟨p, Hast⟩
  · iframe
  wp_apply (wp_scopedEntity t.Principal' ht3) as %e -
  wp_apply (hrem.2 (n + most) e) $$ [Hgroups] as Hgroups
  · iframe
  -- each condition is walked for the groups it names (`:107-114`)
  wp_apply (wp_Policy_tree p_ptr pv tl' _ _ _) $$ [p Hast] as ⟨p, Hast⟩
  · iframe
  icases (hconds t) $$ Hown with ⟨%sl, %dq, %cs, %hsl, %hmost, Hcs, Hnodes, Hownback⟩
  rw [hsl]
  ihave Hgroups := hrem.1 (n + most) (n + ((cs.drop 0).map weight).sum) (by rw [List.drop_zero]; omega) $$ Hgroups
  wp_bind (App (App (Val (slice.forRange github_com.cedar_policy.cedar_go.x.exp.ast.ConditionType.ty)) _) _)
  iapply (wp_slice_for_range sl cs dq
    (fun k => iprop(isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
      (∃ c : Condition, condition_ptr ↦ c) ∗ remember_ptr ↦ remember ∗ Groups (n + ((cs.drop k).map weight).sum) ∗
      Nodes cs)) _ _ rfl
    (fun k c hk hc => ?step)) $$ Hcs [condition Hrem Hgroups Hnodes]
  case step =>
    iintro ⟨#Hinit, ⟨%c0, condition⟩, Hrem, Hgroups, Hnodes⟩
    have hsum : n + ((cs.drop (sint.Z k).toNat).map weight).sum =
        n + ((cs.drop ((sint.Z k).toNat + 1)).map weight).sum + weight c := by
      obtain ⟨hlt, hget⟩ := List.getElem?_eq_some_iff.mp hc
      rw [List.drop_eq_getElem_cons hlt, hget]
      simp only [List.map_cons, List.sum_cons]
      omega
    rw [hsum]
    wp_auto
    wp_apply (hnode c.Body') as %nd %hnd
    have hmem : c ∈ cs := List.mem_of_getElem? hc
    rw [recv_eq_func_mk]
    wp_apply (hwalk cs c hmem nd hnd _ (fun m => iprop(isPkgInit (PROP := IProp GF)
      pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗ remember_ptr ↦ remember ∗ Groups m)) ?less ?cb
      (n + ((cs.drop ((sint.Z k).toNat + 1)).map weight).sum)) $$ [Hrem Hgroups Hnodes] as ⟨⟨-, Hrem, Hgroups⟩, Hnodes⟩
    · intro a b hab
      iintro ⟨#Hinit, Hrem, Hgroups⟩
      ihave Hgroups := hrem.1 a b hab $$ Hgroups
      iframe
      iexact Hinit
    · -- at each node: an entity that it holds is given to `rememberGroup`
      intro m node hn
      iintro %Ψ ⟨⟨#Hinit, Hrem, Hgroups⟩, Hshare⟩ HΨ
      wp_auto
      wp_apply (wp_literal_uid node hn) as %e' %ok -
      wp_if_destruct
      · ihave Hgroups := hrem.1 (m + 1) m (Nat.le_succ m) $$ Hgroups
        iapply HΨ
        iframe
        iexact Hinit
      · wp_apply (hrem.2 m e') $$ [Hgroups] as Hgroups
        · iframe
        iapply HΨ
        iframe
        iexact Hinit
    · iframe
      iexact Hinit
    · simp only [sliceStepPost]
      ileft
      isplitr
      · ipureintro
        exact Or.inl trivial
      iframe
      iexact Hinit
  · iframe
    iexact Hinit
  simp only [List.drop_length, List.map_nil, List.sum_nil, Nat.add_zero]
  iintro ⟨-, ⟨%c', condition⟩, Hrem, Hgroups, Hnodes⟩ Hcs
  ihave Hown := Hownback $$ Hcs Hnodes
  ihave Hstored := Hback $$ [Hast Heff Hann Hprin Hact Hres Hcond Hoff Hown]
  · iexists tl'
    iframe
  iapply HΨ $$ %pv.cedar' %t %m %lims' %after %scopesOf' %hkept'
  iframe

end parse

end Perennial.CipherBridge
