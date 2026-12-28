/-
`addBounds` (`snapshot.go:279-309`) and the premise `AddBoundsAnswers` that the loop over the policies takes. It holds for
every memory of a policy that gives out the entities of its two scopes and takes them back (`SplitsScopes`).

The closure `add` is quoted here, and the bodies of the two loops in `AddBoundsBody.lean`. The proof goes through only where they
stand in the function. It goes on in both branches of the test that comes before them, so nothing else is quoted.
-/
module

public import CipherProof.Proof.AddBoundsBody
public import CipherProof.Proof.AddBoundsLoops
public import CipherProof.Proof.PolicyMemory
public import Perennial.Golang.Theory.MinMax

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section addbounds
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]
variable [slices_sem : slices.Assumptions]

/-- The closure `add`, as the `GoFunc` value its cell holds. -/
def addClosureFunc (limits b : Expr) : GoFunc :=
  func.mk BAnon "id"
  (Seq (App (Val exceptionDo)
  (Let "id" (App (Val (GoInstruction (GoAlloc _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))
  (Let "$r0" (App (App (Val (map.lookup1 _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)) (App (Val (GoInstruction (GoLoad (go.GoType.MapType _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) limits)) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id")))
  (Let "current" (App (Val (GoInstruction (GoAlloc bounds.ty))) (App (Val (GoInstruction (GoZeroVal bounds.ty))) (Val #())))
  (App (App (Val exceptionSeq) (Lam BAnon
  (Let "$r0" (Let "$v0" (Let "$a0" (App (Val (GoInstruction (GoLoad go.uint32))) (App (Val (GoInstruction (StructFieldRef bounds.ty go!"judge"))) (Var "current")))
  (Let "$a1" (App (Val (GoInstruction (GoLoad go.uint32))) (App (Val (GoInstruction (StructFieldRef bounds.ty go!"judge"))) b))
  (App (App (App (Val (GoInstruction (FuncResolve go.max [go.uint32, go.uint32]))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$v1" (Let "$a0" (App (Val (GoInstruction (GoLoad _root_.Perennial.time.Duration.ty))) (App (Val (GoInstruction (StructFieldRef bounds.ty go!"grant"))) (Var "current")))
  (Let "$a1" (App (Val (GoInstruction (GoLoad _root_.Perennial.time.Duration.ty))) (App (Val (GoInstruction (StructFieldRef bounds.ty go!"grant"))) b))
  (App (App (App (Val (GoInstruction (FuncResolve go.max [_root_.Perennial.time.Duration.ty, _root_.Perennial.time.Duration.ty]))) (Val #())) (Var "$a0")) (Var "$a1"))))
  (Let "$v2" (If (App (Val (GoInstruction (GoLoad go.bool))) (App (Val (GoInstruction (StructFieldRef bounds.ty go!"uncapped"))) (Var "current"))) (Val #true) (App (Val (GoInstruction (GoLoad go.bool))) (App (Val (GoInstruction (StructFieldRef bounds.ty go!"uncapped"))) b)))
  (App (Val (GoInstruction (CompositeLiteral bounds.ty))) (LiteralValue [(KeyedElement (some (KeyField go!"judge")) (ElementExpression go.uint32 (Var "$v0"))), (KeyedElement (some (KeyField go!"grant")) (ElementExpression _root_.Perennial.time.Duration.ty (Var "$v1"))), (KeyedElement (some (KeyField go!"uncapped")) (ElementExpression go.bool (Var "$v2")))])))))
  (App (Val doExecute)
  (App (App (App (Val (map.insert _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty)) (App (Val (GoInstruction (GoLoad (go.GoType.MapType _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty)))) limits)) (App (Val (GoInstruction (GoLoad _root_.Perennial.github_com.cedar_policy.cedar_go.types.EntityUID.ty))) (Var "id"))) (Var "$r0"))))))
  (App (Val doExecute)
  (App (Val (GoInstruction (GoStore bounds.ty))) (Pair (Var "current") (Var "$r0")))))))))
  (Val #()))

/-- The entity `addBounds` asks the action scope about (`snapshot.go:280`). -/
@[reducible] def actionUseUid : GoEntityUID :=
  github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Action" go!"use"

/--
What `addBounds` leaves in `limits`, as far as the two loops say: nothing, when the action scope
does not cover `Action::"use"`; else the one entity of an `==` resource scope, or the entity of
every credential name the resource scope covers with no parent, and of every profile name it
covers with that profile's credential as the parent.

For an `==` resource scope this allows either of the last two. The Go does the first of them alone
(`snapshot.go:293-296`), so there this says less than the Go does.
-/
def AddBoundsLimits (t : GoTree) (bv : bounds)
    (entsA entsR : List GoEntityUID)
    (creds : GMap GoString CredentialRow) (profs : GMap GoString ProfileRow)
    (lims lims' : GMap GoEntityUID bounds) : Prop :=
  (ScopeCovers actionUseUid (zero_val GoEntityUID) entsA t.Action' false ∧ lims' = lims) ∨
  (ScopeCovers actionUseUid (zero_val GoEntityUID) entsA t.Action' true ∧
    ((∃ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq,
        t.Resource' =
          interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty #x ∧
        BoundsAddedAt lims (boundsAdded bv) (fun id => id = x.Entity') lims') ∨
      (∃ coverC coverP : GoString → Bool,
        (∀ k, (creds !! k).isSome →
          ScopeCovers (credUid k) (zero_val GoEntityUID) entsR t.Resource' (coverC k)) ∧
        (∀ k r, profs !! k = some r →
          ScopeCovers (profUid k) (credUid r.Credential') entsR t.Resource' (coverP k)) ∧
        BoundsAddedAt lims (boundsAdded bv)
          (fun id => CoveredBy credUid coverC (fun k => (creds !! k).isSome) id ∨
            CoveredBy profUid coverP (fun k => (profs !! k).isSome) id) lims')))

/-- Two runs of `add` over disjoint sets of ids compose, and the pair does not depend on which ran
first: each id is written by one of them, from the entry the other left alone. -/
theorem boundsAddedAt_trans {lims m₁ m₂ : GMap GoEntityUID bounds} {bv : bounds}
    {P Q : GoEntityUID → Prop}
    (hdisj : ∀ id, P id → Q id → False)
    (h₁ : BoundsAddedAt lims bv P m₁) (h₂ : BoundsAddedAt m₁ bv Q m₂) :
    BoundsAddedAt lims bv (fun id => P id ∨ Q id) m₂ := by
  refine ⟨fun id hid => ?_, fun id hid => ?_⟩
  · rcases hid with hp | hq
    · have hnq : ¬ Q id := fun hq => hdisj id hp hq
      rw [h₂.2 id hnq]
      exact h₁.1 id hp
    · have hnp : ¬ P id := fun hp => hdisj id hp hq
      rw [h₂.1 id hq, h₁.2 id hnp]
  · rw [h₂.2 id (fun hq => hid (Or.inr hq)), h₁.2 id (fun hp => hid (Or.inl hp))]

/-- One run of `add`: the one id is merged, and nothing else is touched. -/
theorem boundsAddedAt_single (lims : GMap GoEntityUID bounds) (bv : bounds) (e : GoEntityUID) :
    BoundsAddedAt lims bv (fun id => id = e)
      (<[e := boundsMerge ((lims !! e).getD (zero_val bounds)) bv]> lims) := by
  refine ⟨fun id hid => ?_, fun id hid => ?_⟩
  · have h : id = e := hid
    subst h
    rw [GMap.lookup_insert_eq_iff, if_pos rfl]
  · rw [GMap.lookup_insert_eq_iff, if_neg (fun h => hid h.symm)]

/-- A credential's entity is never a profile's: the entity type differs. -/
theorem credUid_ne_profUid (k k' : GoString) : credUid k ≠ profUid k' := by
  intro h
  injection h with h₁ _
  simp at h₁

/-- The two sets the loops add to are disjoint, so their order does not reach the result. -/
theorem credProf_disjoint (coverC coverP : GoString → Bool) (A B : GoString → Prop) (id : GoEntityUID)
    (hc : CoveredBy credUid coverC A id) (hp : CoveredBy profUid coverP B id) : False := by
  obtain ⟨k, _, hk, _⟩ := hc
  obtain ⟨k', _, hk', _⟩ := hp
  exact credUid_ne_profUid k k' (hk ▸ hk')


/-- The closure `add` does what `AddAnswers` says: it merges the one entry at `id`. -/
theorem wp_add_closure (limits_ptr b_ptr : Loc) (bv : bounds) :
    AddAnswers (GF := GF) (addClosureFunc (Val #limits_ptr) (Val #b_ptr)) limits_ptr b_ptr bv := by
  intro mref m id Ψ
  haveI : go.IntoValInj GoEntityUID := intoValInj_entityUID (hlc := hlc) (GF := GF)
  iintro ⟨Hlim, Hb, Hmap⟩ HΨ
  unfold addClosureFunc
  wp_auto
  wp_apply (wp_map_lookup1 github_com.cedar_policy.cedar_go.types.EntityUID.ty bounds.ty mref m
    id (DFrac.own 1)) $$ [Hmap] as Hmap
  · iframe
  wp_apply (wp_max_uint32 ((m !! id).getD (zero_val bounds)).judge' bv.judge')
  wp_apply (wp_max_int64 ((m !! id).getD (zero_val bounds)).grant' bv.grant')
  cases huc : ((m !! id).getD (zero_val bounds)).uncapped'
  all_goals wp_auto
  all_goals wp_apply (wp_mapInsert github_com.cedar_policy.cedar_go.types.EntityUID.ty mref m id _) $$ [Hmap] as Hmap
  all_goals try iframe
  all_goals try wp_auto
  all_goals try wp_end
  all_goals iapply HΨ
  all_goals simp only [boundsMerge, huc, Bool.false_or, Bool.true_or]
  all_goals iframe


-- The two loops stand in each of the two branches. The default limit was not tried.
set_option maxHeartbeats 1000000 in
/--
`(*Compiled).addBounds` (`snapshot.go:279-309`), over the policy's three fields it reads and the
memory of its two scopes. Either the action scope does not cover `Action::"use"` and `limits` is
untouched, or the resource scope's `==` entity is merged alone, or every credential and profile
entity the resource scope covers is merged. `AddBoundsLimits` has these three, and what it leaves
open for an `==` scope.
-/
theorem wp_addBounds (cl tl : Loc) (cv : Compiled) (pv : Policy)
    (t : GoTree) (bv : bounds) (mref : GoMap) (lims : GMap GoEntityUID bounds)
    (creds : GMap GoString CredentialRow) (profs : GMap GoString ProfileRow) (dqc dqp : DFrac)
    (slA slR : GoSlice) (dqA dqR : DFrac) (entsA entsR : List GoEntityUID)
    (hga : ScopeCoversTyped t.Action') (hgr : ScopeCoversTyped t.Resource')
    (hslA : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
      t.Action' = interface.mkOk
        github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x → x.Entities' = slA)
    (hslR : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
      t.Resource' = interface.mkOk
        github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x → x.Entities' = slR)
    (Φ : val → IProp GF) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        cl ↦ cv ∗ ownMap cv.credentials' dqc creds ∗ ownMap cv.profiles' dqp profs ∗
        ownMap mref (DFrac.own 1) lims ∗
        structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦ tl ∗
        structFieldRef GoTree go!"Action" tl ↦ t.Action' ∗
        structFieldRef GoTree go!"Resource" tl ↦ t.Resource' ∗
        (slA ↦*{dqA} entsA : IProp GF) ∗ (slR ↦*{dqR} entsR : IProp GF)) -∗
      ▷ (∀ lims' : GMap GoEntityUID bounds,
        ⌜AddBoundsLimits t bv entsA entsR creds profs lims lims'⌝ -∗
        (cl ↦ cv ∗ ownMap cv.credentials' dqc creds ∗ ownMap cv.profiles' dqp profs ∗
          ownMap mref (DFrac.own 1) lims' ∗
          structFieldRef github_com.cedar_policy.cedar_go.Policy go!"ast" pv.cedar' ↦ tl ∗
          structFieldRef GoTree go!"Action" tl ↦ t.Action' ∗
          structFieldRef GoTree go!"Resource" tl ↦ t.Resource' ∗
          (slA ↦*{dqA} entsA : IProp GF) ∗ (slR ↦*{dqR} entsR : IProp GF)) -∗ Φ #()) -∗
      WP (App (App (App (Val #(methods
        github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Compiled.ty.PointerType
        go!"addBounds" #cl)) (Val #mref)) (Val #pv)) (Val #bv)) {{ Φ }} := by
  iintro ⟨#Hinit, Hcl, Hcreds, Hprofs, Hmap, Hast, Hact, Hres, HslA, HslR⟩ HΦ
  ihave #Hslices : isPkgInit (PROP := IProp GF) pkg_id.slices $$ []
  · solve_pkg_init
  wp_method_call
  wp_call
  wp_auto
  wp_apply (wp_Policy_tree p_ptr pv tl (DFrac.own 1) (DFrac.own 1)) $$ [p Hast] as ⟨Hp, Hast⟩
  · iframe
  wp_apply wp_uid go!"Action" go!"use"
  wp_apply (wp_scopeCovers t.Action' actionUseUid (zero_val GoEntityUID) slA dqA entsA hga
    hslA) $$ [HslA] as %bA ⟨HslA, %HbA⟩
  · iframe
  cases bA
  · wp_auto
    iapply HΦ
    · ipureintro
      exact Or.inl ⟨HbA, rfl⟩
    iframe
  · wp_auto
    wp_if_destruct
    all_goals (
      -- the cell `b` holds `boundsAdded bv` by now, in the words of this branch
      ihave Hcell : (∃ v : bounds, b_ptr ↦ v ∗ ⌜v = boundsAdded bv⌝) $$ [b]
      · iexists _
        isplitl [b]
        · iexact b
        ipureintro
        first
          | (simp [boundsAdded, Hif]; done)
          | (simp only [boundsAdded, Hif, _root_.decide_true, _root_.decide_false, Bool.true_and, Bool.false_and]; done)
          | (cases bv; simp_all [boundsAdded]; done)
      icases Hcell with ⟨%v, Hb, %hv⟩
      subst hv
      -- `add` is held as some function that does what `AddAnswers` says
      obtain ⟨F, hF⟩ : ∃ F : GoFunc, F = addClosureFunc (Val #limits_ptr) (Val #b_ptr) := ⟨_, rfl⟩
      have hFu := hF
      unfold addClosureFunc at hFu
      rw [← hFu]
      have hadd : AddAnswers (GF := GF) F limits_ptr b_ptr (boundsAdded bv) := by
        rw [hF]
        exact wp_add_closure limits_ptr b_ptr (boundsAdded bv)
      wp_apply (wp_Policy_tree p_ptr pv tl (DFrac.own 1) (DFrac.own 1)) $$ [Hp Hast] as ⟨Hp, Hast⟩
      · iframe
      obtain ⟨hall, heq, hin, hinset, his, hisin⟩ := hgr
      cases hres : t.Resource' with
      | nil =>
        rw [hres] at hall heq hin hinset his hisin hslR
        repeat' (first
          | wp_auto
          | simp only [↓reduceIte, decide_false, decide_true]
          | wp_if_destruct)
        have hcl := fun (Ψ : val → IProp GF) => wp_cred_bounds_loop (GF := GF) limits_ptr b_ptr
          add_ptr scope_ptr name_ptr mref cv.credentials'
          F (boundsAdded bv) GoInterface.nil slR dqR dqc entsR lims
          (zero_val GoString) creds Ψ hadd
          ⟨hall, heq, hin, hinset, his, hisin⟩ hslR
        unfold credBoundsFunc zeroUidExpr at hcl
        wp_apply (hcl _) $$ [Hcreds limits Hb Hmap add scope name HslR]
        · iframe
        iintro %m₁ %nm₁ %coverC %HcovC ⟨Hcreds, limits, Hb, Hmap, add, scope, name, HslR⟩
        wp_auto
        have hpl := fun (np pp : Loc) (nm : GoString)
            (Ψ : val → IProp GF) => wp_prof_bounds_loop (GF := GF)
          limits_ptr b_ptr add_ptr scope_ptr np pp mref cv.profiles'
          F (boundsAdded bv) GoInterface.nil slR dqR dqp entsR m₁
          nm (zero_val ProfileRow) profs Ψ hadd
          ⟨hall, heq, hin, hinset, his, hisin⟩ hslR
        unfold profBoundsFunc credParentExpr at hpl
        wp_apply (hpl _ _ _ _) $$ [Hprofs limits Hb Hmap add scope name p HslR]
        · iframe
        iintro %m₂ %nm₂ %pv₂ %coverP %HcovP ⟨Hprofs, limits, Hb, Hmap, add, scope, name, p, HslR⟩
        try wp_auto
        iapply HΦ
        · ipureintro
          simp only [AddBoundsLimits, hres]
          exact Or.inr ⟨HbA, Or.inr ⟨coverC, coverP, HcovC.1, HcovP.1,
            boundsAddedAt_trans (fun id hp hq => credProf_disjoint _ _ _ _ id hp hq)
              HcovC.2 HcovP.2⟩⟩
        iframe
      | ok i =>
        obtain ⟨ty, v⟩ := i
        by_cases hty : ty = github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeEq.ty
        · subst hty
          obtain ⟨x, rfl⟩ := heq v (by rw [hres])
          rw [hres] at hslR
          repeat' (first
            | wp_auto
            | simp only [↓reduceIte, decide_false, decide_true]
            | wp_if_destruct)
          wp_apply (hadd mref lims x.Entity' _) $$ [limits Hb Hmap] as ⟨limits, Hb, Hmap⟩
          · iframe
          try wp_auto
          iapply HΦ
          · ipureintro
            simp only [AddBoundsLimits, hres]
            exact Or.inr ⟨HbA, Or.inl ⟨x, rfl, boundsAddedAt_single lims (boundsAdded bv) x.Entity'⟩⟩
          iframe
        · repeat' (first
            | wp_auto
            | simp only [hty, ↓reduceIte, _root_.decide_false, _root_.decide_true, eq_self]
            | wp_if_destruct)
          rw [hres] at hall heq hin hinset his hisin hslR
          have hcl := fun (sp np ap : Loc) (g : GoInterface) (nm : GoString)
              (hg : ScopeCoversTyped g)
              (hs : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
                g = interface.mkOk
                  github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x →
                x.Entities' = slR)
              (Ψ : val → IProp GF) =>
            wp_cred_bounds_loop (GF := GF) limits_ptr b_ptr ap sp np mref cv.credentials'
              F (boundsAdded bv) g slR dqR dqc entsR
              lims nm creds Ψ hadd hg hs
          unfold credBoundsFunc zeroUidExpr at hcl
          wp_apply (hcl _ _ _ _ _ ⟨hall, heq, hin, hinset, his, hisin⟩ hslR _) $$
            [Hcreds limits Hb Hmap add scope name HslR]
          · iframe
          iintro %m₁ %nm₁ %coverC %HcovC ⟨Hcreds, limits, Hb, Hmap, add, scope, name, HslR⟩
          wp_auto
          have hpl := fun (sp np pp ap : Loc) (g : GoInterface) (nm : GoString)
              (hg : ScopeCoversTyped g)
              (hs : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
                g = interface.mkOk
                  github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x →
                x.Entities' = slR)
              (Ψ : val → IProp GF) =>
            wp_prof_bounds_loop (GF := GF) limits_ptr b_ptr ap sp np pp mref cv.profiles'
              F (boundsAdded bv) g slR dqR dqp entsR
              m₁ nm (zero_val ProfileRow) profs Ψ hadd
              hg hs
          unfold profBoundsFunc credParentExpr at hpl
          wp_apply (hpl _ _ _ _ _ _ ⟨hall, heq, hin, hinset, his, hisin⟩ hslR _) $$
            [Hprofs limits Hb Hmap add scope name p HslR]
          · iframe
          iintro %m₂ %nm₂ %pv₂ %coverP %HcovP ⟨Hprofs, limits, Hb, Hmap, add, scope, name, p, HslR⟩
          try wp_auto
          iapply HΦ
          · ipureintro
            simp only [AddBoundsLimits, hres]
            exact Or.inr ⟨HbA, Or.inr ⟨coverC, coverP, HcovC.1, HcovP.1,
              boundsAddedAt_trans (fun id hp hq => credProf_disjoint _ _ _ _ id hp hq)
                HcovC.2 HcovP.2⟩⟩
          iframe)

theorem scopeEntities_open (g : GoInterface) :
    ownScopeEntities (GF := GF) g ⊢ ∃ (sl : GoSlice) (dq : DFrac) (ents : List GoEntityUID), (sl ↦*{dq} ents : IProp GF) ∗
      ⌜∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
        g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x → x.Entities' = sl⌝ := by
  unfold ownScopeEntities
  iintro H
  iexact H

theorem scopeEntities_close (g : GoInterface) (sl : GoSlice) (dq : DFrac) (ents : List GoEntityUID)
    (h : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
      g = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x → x.Entities' = sl) :
    (sl ↦*{dq} ents : IProp GF) ⊢ ownScopeEntities g := by
  unfold ownScopeEntities
  iintro H
  iexists sl, dq, ents
  iframe
  ipureintro
  exact h

/--
The premise the policy loop takes, from a memory of the policy that gives its scopes' memory up
and takes it back. The two slices `addBounds` reads come out of `own t` and go back into it, so
the caller sees the policy as it was. Which limits it leaves is `wp_addBounds`' to say, and is not said here.
-/
theorem addBoundsAnswers_of_splits (own : GoTree → IProp GF)
    (hsplit : SplitsScopes (GF := GF) own) : AddBoundsAnswers (GF := GF) own := by
  intro cl cv pv t b mref lims creds profs dqc dqp hga hgr
  iintro %Φ ⟨#Hinit, Hcl, Hcreds, Hprofs, Hmap, Hpol⟩ HΦ
  unfold ownPolicy
  icases Hpol with ⟨%tl, Hast, Heff, Hann, Hprin, Hact, Hres, Hcond, Hpos, Hown⟩
  icases (hsplit t) $$ Hown with ⟨HA, HR, Hback⟩
  icases (scopeEntities_open t.Action') $$ HA with ⟨%slA, %dqA, %entsA, HslA, %hslA⟩
  icases (scopeEntities_open t.Resource') $$ HR with ⟨%slR, %dqR, %entsR, HslR, %hslR⟩
  iapply (wp_addBounds cl tl cv pv t b mref lims creds profs dqc dqp slA slR dqA dqR entsA entsR
    hga hgr hslA hslR Φ) $$ [Hcl Hcreds Hprofs Hmap Hast Hact Hres HslA HslR]
  · iframe
    iexact Hinit
  -- the continuation is under a later here as in the premise, and one step takes both off
  inext
  iintro %lims' %hlim ⟨Hcl, Hcreds, Hprofs, Hmap, Hast, Hact, Hres, HslA, HslR⟩
  ihave HA := scopeEntities_close t.Action' slA dqA entsA hslA $$ HslA
  ihave HR := scopeEntities_close t.Resource' slR dqR entsR hslR $$ HslR
  ihave Hown := Hback $$ HA HR
  iapply HΦ $$ %lims'
  iframe Hcl Hcreds Hprofs Hmap
  iexists tl
  iframe

end addbounds

end Perennial.CipherBridge
