/-
The two loops of `addBounds` (`snapshot.go:297-308`): what each leaves in the map of limits, for every map of rows and
in no order. What the closure `add` does is a premise here, `AddAnswers`. `addBounds` itself is in `AddBounds.lean`.
-/
module

public import CipherProof.Proof.Covers
public import CipherProof.Proof.AddBoundsBody

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section bounds
variable [GooseExts] [GooseSemantics] [GooseInterp] [GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
variable [slices_sem : slices.Assumptions]

/-- The bound a policy carries into `limits`, after `snapshot.go:283` has set `uncapped`. -/
def boundsAdded (b : bounds) : bounds :=
  { b with uncapped' := decide (b.judge' = W32 0) && decide (b.grant' = W64 0) }

/-- One entry after `add`: the maximum of each number and the `or` of `uncapped`, in the form
`go.max` answers (`uint32` unsigned, a `Duration` signed). -/
def boundsMerge (cur b : bounds) : bounds :=
  ⟨if uint.Z b.judge' < uint.Z cur.judge' then cur.judge' else b.judge',
    if sint.Z b.grant' < sint.Z cur.grant' then cur.grant' else b.grant',
    cur.uncapped' || b.uncapped'⟩

/-- What a run of `add` leaves behind: the ids a predicate names are merged, and nothing else is
touched. It does not depend on the order the ids are added in: each name makes its own id, and
`add` reads and writes that entry alone. -/
def BoundsAddedAt (limits₀ : GMap GoEntityUID bounds) (bv : bounds)
    (P : GoEntityUID → Prop) (m : GMap GoEntityUID bounds) : Prop :=
  (∀ id, P id → m !! id = some (boundsMerge ((limits₀ !! id).getD (zero_val bounds)) bv)) ∧
  (∀ id, ¬ P id → m !! id = limits₀ !! id)

/--
What the closure `add` does, for the function value the cell holds: it takes an entity and leaves
the map with that one entry merged. The two cells it captures are read, not written.
-/
def AddAnswers (fv : GoFunc) (limits_ptr b_ptr : Loc) (bv : bounds) : Prop :=
  ∀ (mref : GoMap) (m : GMap GoEntityUID bounds) (id : GoEntityUID) (Φ : val → IProp GF),
    ⊢ ((limits_ptr ↦ mref : IProp GF) ∗ (b_ptr ↦ bv : IProp GF) ∗
        ownMap mref (DFrac.own 1) m) -∗
      (((limits_ptr ↦ mref : IProp GF) ∗ (b_ptr ↦ bv : IProp GF) ∗
        ownMap mref (DFrac.own 1)
          (<[id := boundsMerge ((m !! id).getD (zero_val bounds)) bv]> m)) -∗ Φ #()) -∗
      WP (App (Val #fv) (Val #id)) {{ Φ }}

/-- The entity a credential name makes (`snapshot.go:298`). -/
@[reducible] def credUid (name : GoString) : GoEntityUID :=
  github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Credential" name

/-- The entity a profile name makes (`snapshot.go:304`). -/
@[reducible] def profUid (name : GoString) : GoEntityUID :=
  github_com.cedar_policy.cedar_go.types.EntityUID.mk go!"Profile" name

/-- The ids a loop adds: those of the names it has seen whose answer was `true`. -/
def CoveredBy (uidOf : GoString → GoEntityUID) (cover : GoString → Bool)
    (names : GoString → Prop) (id : GoEntityUID) : Prop :=
  ∃ k, names k ∧ id = uidOf k ∧ cover k = true

/-- What the credential loop holds after the names `seen`, for the answers `cover` records. -/
def credBoundsInv (limits_ptr b_ptr add_ptr scope_ptr name_ptr : Loc) (mref : GoMap)
    (fv : GoFunc) (bv : bounds) (scope : GoInterface) (sl : GoSlice) (dqs : DFrac)
    (ents : List GoEntityUID) (m₀ : GMap GoEntityUID bounds) (seen : List GoString) :
    IProp GF :=
  iprop(∃ (m : GMap GoEntityUID bounds) (nm : GoString) (cover : GoString → Bool),
    limits_ptr ↦ mref ∗ b_ptr ↦ bv ∗ ownMap mref (DFrac.own 1) m ∗
    add_ptr ↦ fv ∗ scope_ptr ↦ scope ∗ name_ptr ↦ nm ∗ (sl ↦*{dqs} ents : IProp GF) ∗
    ⌜(∀ k ∈ seen, ScopeCovers (credUid k) (zero_val GoEntityUID) ents scope (cover k)) ∧
      BoundsAddedAt m₀ bv (CoveredBy credUid cover (fun k => k ∈ seen)) m⌝)

/--
The loop of `addBounds` over `c.credentials` (`snapshot.go:297-302`): a triple, with no
continuation of the caller's inside the invariant, because the loop has one way out.

It ends with `limits` merged at the id of every credential name whose answer from `scopeCovers`
was `true`, and untouched at every other id. The answers travel as a function `cover` that the
loop builds; what pins it is the first conjunct, which says each answer is one `scopeCovers`
gives for that name with the zero entity as the parent.
-/
theorem wp_cred_bounds_loop
    (limits_ptr b_ptr add_ptr scope_ptr name_ptr : Loc) (mref credref : GoMap)
    (fv : GoFunc) (bv : bounds) (scope : GoInterface) (sl : GoSlice) (dqs dqc : DFrac)
    (ents : List GoEntityUID) (m₀ : GMap GoEntityUID bounds) (nm₀ : GoString)
    (creds : GMap GoString CredentialRow) (Φ : val → IProp GF)
    (hadd : AddAnswers (GF := GF) fv limits_ptr b_ptr bv)
    (hg : ScopeCoversTyped scope)
    (hsl : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
      scope = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x →
      x.Entities' = sl) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.slices ∗
        ownMap credref dqc creds ∗
        limits_ptr ↦ mref ∗ b_ptr ↦ bv ∗ ownMap mref (DFrac.own 1) m₀ ∗
        add_ptr ↦ fv ∗ scope_ptr ↦ scope ∗ name_ptr ↦ nm₀ ∗
        (sl ↦*{dqs} ents : IProp GF)) -∗
      (∀ (m : GMap GoEntityUID bounds) (nm : GoString) (cover : GoString → Bool),
        ⌜(∀ k, (creds !! k).isSome →
            ScopeCovers (credUid k) (zero_val GoEntityUID) ents scope (cover k)) ∧
          BoundsAddedAt m₀ bv
            (CoveredBy credUid cover (fun k => (creds !! k).isSome)) m⌝ -∗
        (ownMap credref dqc creds ∗
          limits_ptr ↦ mref ∗ b_ptr ↦ bv ∗ ownMap mref (DFrac.own 1) m ∗
          add_ptr ↦ fv ∗ scope_ptr ↦ scope ∗ name_ptr ↦ nm ∗
          (sl ↦*{dqs} ents : IProp GF)) -∗ Φ executeVal) -∗
      WP (App (App (Val (map.forRange go.string CredentialRow.ty)) (Val #credref))
        (Val #(credBoundsFunc (Val #scope_ptr) (Val #name_ptr) (Val #add_ptr)))) {{ Φ }} := by
  iintro ⟨#Hinit, #Hslices, Hcreds, Hlim, Hb, Hmap, Hadd, Hscope, Hname, Hsl⟩ HΦ
  iapply (wp_map_for_range
    (fun keys i => iprop(⌜0 ≤ i⌝ ∗ credBoundsInv limits_ptr b_ptr add_ptr scope_ptr name_ptr
      mref fv bv scope sl dqs ents m₀ (keys.take i.toNat)))
    (credBoundsFunc (Val #scope_ptr) (Val #name_ptr) (Val #add_ptr))
    go.string CredentialRow.ty credref creds dqc Φ) $$ [Hcreds]
    [Hlim Hb Hmap Hadd Hscope Hname Hsl HΦ]
  · iexact Hcreds
  iintro %keys ⟨%Hkeys, %Hlen, %Hnodup⟩
  isplitl [Hlim Hb Hmap Hadd Hscope Hname Hsl]
  · isplitr
    · ipureintro
      omega
    simp only [credBoundsInv, Int.toNat_zero, List.take_zero]
    iexists m₀, nm₀, (fun _ => false)
    iframe
    ipureintro
    refine ⟨fun k hk => absurd hk (by simp), ⟨fun id hid => ?_, fun id _ => rfl⟩⟩
    obtain ⟨k, hk, _, _⟩ := hid
    exact absurd hk (by simp)
  isplitr
  · iintro !> %i %key %v ⟨%Hkey, %Hval⟩ ⟨%Hi, Hinv⟩
    simp only [credBoundsInv]
    icases Hinv with ⟨%m, %nm, %cover, Hlim, Hb, Hmap, Hadd, Hscope, Hname, Hsl,
      ⟨%Hcov, %Hadded⟩⟩
    have hsucc : (i + 1).toNat = i.toNat + 1 := by omega
    have hfresh : key ∉ keys.take i.toNat := not_mem_take_of_getElem? Hnodup Hkey
    unfold credBoundsFunc
    wp_auto
    wp_apply wp_uid go!"Credential" key
    wp_apply (wp_scopeCovers scope (credUid key) (zero_val GoEntityUID) sl dqs ents hg hsl) $$
      [Hsl] as %b ⟨Hsl, %Hb'⟩
    · iframe
    have hcov' : ∀ k ∈ keys.take (i + 1).toNat,
        ScopeCovers (credUid k) (zero_val GoEntityUID) ents scope
          ((fun k' => if k' = key then b else cover k') k) := by
      intro k hk
      rw [hsucc] at hk
      rcases (mem_take_succ Hkey k).mp hk with hk' | rfl
      · have hne : k ≠ key := fun h => hfresh (h ▸ hk')
        simp only [if_neg hne]
        exact Hcov k hk'
      · simpa using Hb'
    wp_if_destruct
    · simp only [forMapPostcondition]
      iright
      ileft
      isplitr
      · ipureintro
        trivial
      isplitr
      · ipureintro
        omega
      iexists m, _, (fun k' => if k' = key then false else cover k')
      iframe
      ipureintro
      refine ⟨hcov', ?_, ?_⟩
      · intro id hid
        obtain ⟨k, hk, rfl, hck⟩ := hid
        rw [hsucc] at hk
        rcases (mem_take_succ Hkey k).mp hk with hk' | rfl
        · have hne : k ≠ key := fun h => hfresh (h ▸ hk')
          refine Hadded.1 (credUid k) ⟨k, hk', rfl, ?_⟩
          simpa [hne] using hck
        · exfalso
          exact absurd hck (by simp)
      · intro id hid
        refine Hadded.2 id (fun h => hid ?_)
        obtain ⟨k, hk, hid', hck⟩ := h
        have hne : k ≠ key := fun h' => hfresh (h' ▸ hk)
        exact ⟨k, by rw [hsucc]; exact (mem_take_succ Hkey k).mpr (Or.inl hk), hid',
          by simpa [hne] using hck⟩
    · wp_apply (hadd mref m (credUid key)) $$ [Hlim Hb Hmap] as ⟨Hlim, Hb, Hmap⟩
      · iframe
      simp only [forMapPostcondition]
      iright
      ileft
      isplitr
      · ipureintro
        trivial
      isplitr
      · ipureintro
        omega
      iexists _, _, (fun k' => if k' = key then true else cover k')
      iframe
      ipureintro
      refine ⟨hcov', ?_, ?_⟩
      · intro id hid
        obtain ⟨k, hk, rfl, hck⟩ := hid
        rw [hsucc] at hk
        rcases (mem_take_succ Hkey k).mp hk with hk' | rfl
        · have hne : k ≠ key := fun h => hfresh (h ▸ hk')
          have hidne : credUid k ≠ credUid key := by
            intro h
            exact hne (by simpa [credUid] using h)
          rw [GMap.lookup_insert_eq_iff, if_neg (fun h => hidne h.symm)]
          refine Hadded.1 (credUid k) ⟨k, hk', rfl, ?_⟩
          simpa [hne] using hck
        · rw [GMap.lookup_insert_eq_iff, if_pos rfl]
          rw [Hadded.2 (credUid k) ?_]
          intro hcon
          obtain ⟨k', hk', hid', hck'⟩ := hcon
          have hne : k' ≠ k := fun h => hfresh (h ▸ hk')
          exact hne (by simpa [credUid] using hid'.symm)
      · intro id hid
        rw [GMap.lookup_insert_eq_iff, if_neg ?_]
        · refine Hadded.2 id (fun h => hid ?_)
          obtain ⟨k, hk, hid', hck⟩ := h
          have hne : k ≠ key := fun h' => hfresh (h' ▸ hk)
          exact ⟨k, by rw [hsucc]; exact (mem_take_succ Hkey k).mpr (Or.inl hk), hid',
            by simpa [hne] using hck⟩
        · intro h
          refine hid ⟨key, ?_, h.symm, ?_⟩
          · rw [hsucc]
            exact (mem_take_succ Hkey key).mpr (Or.inr rfl)
          · simp
  · iintro ⟨%Hi, Hinv⟩ Hcreds
    simp only [credBoundsInv]
    icases Hinv with ⟨%m, %nm, %cover, Hlim, Hb, Hmap, Hadd, Hscope, Hname, Hsl,
      ⟨%Hcov, %Hadded⟩⟩
    have hall : keys.take ((creds.size : Int)).toNat = keys := by
      rw [show ((creds.size : Int)).toNat = keys.length from by omega]
      exact List.take_length
    rw [hall] at Hcov Hadded
    iapply HΦ
    · ipureintro
      refine ⟨fun k hk => Hcov k ((Hkeys k).mpr hk), ?_⟩
      refine ⟨fun id hid => Hadded.1 id ?_, fun id hid => Hadded.2 id (fun h => hid ?_)⟩
      · obtain ⟨k, hk, hid', hck⟩ := hid
        exact ⟨k, (Hkeys k).mpr hk, hid', hck⟩
      · obtain ⟨k, hk, hid', hck⟩ := h
        exact ⟨k, (Hkeys k).mp hk, hid', hck⟩
    iframe

/-- What the profile loop holds after the names `seen`, for the answers `cover` records. -/
def profBoundsInv (limits_ptr b_ptr add_ptr scope_ptr name_ptr p_ptr : Loc) (mref : GoMap)
    (fv : GoFunc) (bv : bounds) (scope : GoInterface) (sl : GoSlice) (dqs : DFrac)
    (ents : List GoEntityUID) (m₀ : GMap GoEntityUID bounds)
    (profs : GMap GoString ProfileRow) (seen : List GoString) : IProp GF :=
  iprop(∃ (m : GMap GoEntityUID bounds) (nm : GoString) (pv : ProfileRow)
      (cover : GoString → Bool),
    limits_ptr ↦ mref ∗ b_ptr ↦ bv ∗ ownMap mref (DFrac.own 1) m ∗
    add_ptr ↦ fv ∗ scope_ptr ↦ scope ∗ name_ptr ↦ nm ∗ p_ptr ↦ pv ∗
    (sl ↦*{dqs} ents : IProp GF) ∗
    ⌜(∀ k ∈ seen, ∀ r : ProfileRow, profs !! k = some r →
        ScopeCovers (profUid k) (credUid r.Credential') ents scope (cover k)) ∧
      BoundsAddedAt m₀ bv (CoveredBy profUid cover (fun k => k ∈ seen)) m⌝)

/--
The loop of `addBounds` over `c.profiles` (`snapshot.go:303-308`), in the same form as the
credential loop. The parent each row is asked with is the entity of its own credential, which is
what lets a scope `in` a credential cover that credential's profiles.
-/
theorem wp_prof_bounds_loop
    (limits_ptr b_ptr add_ptr scope_ptr name_ptr p_ptr : Loc) (mref profref : GoMap)
    (fv : GoFunc) (bv : bounds) (scope : GoInterface) (sl : GoSlice) (dqs dqp : DFrac)
    (ents : List GoEntityUID) (m₀ : GMap GoEntityUID bounds) (nm₀ : GoString) (pv₀ : ProfileRow)
    (profs : GMap GoString ProfileRow) (Φ : val → IProp GF)
    (hadd : AddAnswers (GF := GF) fv limits_ptr b_ptr bv)
    (hg : ScopeCoversTyped scope)
    (hsl : ∀ x : github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet,
      scope = interface.mkOk github_com.cedar_policy.cedar_go.x.exp.ast.ScopeTypeInSet.ty #x →
      x.Entities' = sl) :
    ⊢ (isPkgInit (PROP := IProp GF) pkg_id.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy ∗
        isPkgInit (PROP := IProp GF) pkg_id.slices ∗
        ownMap profref dqp profs ∗
        limits_ptr ↦ mref ∗ b_ptr ↦ bv ∗ ownMap mref (DFrac.own 1) m₀ ∗
        add_ptr ↦ fv ∗ scope_ptr ↦ scope ∗ name_ptr ↦ nm₀ ∗ p_ptr ↦ pv₀ ∗
        (sl ↦*{dqs} ents : IProp GF)) -∗
      (∀ (m : GMap GoEntityUID bounds) (nm : GoString) (pv : ProfileRow)
          (cover : GoString → Bool),
        ⌜(∀ k r, profs !! k = some r →
            ScopeCovers (profUid k) (credUid r.Credential') ents scope (cover k)) ∧
          BoundsAddedAt m₀ bv
            (CoveredBy profUid cover (fun k => (profs !! k).isSome)) m⌝ -∗
        (ownMap profref dqp profs ∗
          limits_ptr ↦ mref ∗ b_ptr ↦ bv ∗ ownMap mref (DFrac.own 1) m ∗
          add_ptr ↦ fv ∗ scope_ptr ↦ scope ∗ name_ptr ↦ nm ∗ p_ptr ↦ pv ∗
          (sl ↦*{dqs} ents : IProp GF)) -∗ Φ executeVal) -∗
      WP (App (App (Val (map.forRange go.string ProfileRow.ty)) (Val #profref))
        (Val #(profBoundsFunc (Val #scope_ptr) (Val #name_ptr) (Val #p_ptr) (Val #add_ptr))))
        {{ Φ }} := by
  iintro ⟨#Hinit, #Hslices, Hprofs, Hlim, Hb, Hmap, Hadd, Hscope, Hname, Hp, Hsl⟩ HΦ
  iapply (wp_map_for_range
    (fun keys i => iprop(⌜0 ≤ i⌝ ∗ profBoundsInv limits_ptr b_ptr add_ptr scope_ptr name_ptr
      p_ptr mref fv bv scope sl dqs ents m₀ profs (keys.take i.toNat)))
    (profBoundsFunc (Val #scope_ptr) (Val #name_ptr) (Val #p_ptr) (Val #add_ptr))
    go.string ProfileRow.ty profref profs dqp Φ) $$ [Hprofs]
    [Hlim Hb Hmap Hadd Hscope Hname Hp Hsl HΦ]
  · iexact Hprofs
  iintro %keys ⟨%Hkeys, %Hlen, %Hnodup⟩
  isplitl [Hlim Hb Hmap Hadd Hscope Hname Hp Hsl]
  · isplitr
    · ipureintro
      omega
    simp only [profBoundsInv, Int.toNat_zero, List.take_zero]
    iexists m₀, nm₀, pv₀, (fun _ => false)
    iframe
    ipureintro
    refine ⟨fun k hk => absurd hk (by simp), ⟨fun id hid => ?_, fun id _ => rfl⟩⟩
    obtain ⟨k, hk, _, _⟩ := hid
    exact absurd hk (by simp)
  isplitr
  · iintro !> %i %key %v ⟨%Hkey, %Hval⟩ ⟨%Hi, Hinv⟩
    simp only [profBoundsInv]
    icases Hinv with ⟨%m, %nm, %pv, %cover, Hlim, Hb, Hmap, Hadd, Hscope, Hname, Hp, Hsl,
      ⟨%Hcov, %Hadded⟩⟩
    have hsucc : (i + 1).toNat = i.toNat + 1 := by omega
    have hfresh : key ∉ keys.take i.toNat := not_mem_take_of_getElem? Hnodup Hkey
    unfold profBoundsFunc
    wp_auto
    wp_apply wp_uid go!"Profile" key
    wp_apply wp_uid go!"Credential" v.Credential'
    wp_apply (wp_scopeCovers scope (profUid key) (credUid v.Credential') sl dqs ents hg hsl) $$
      [Hsl] as %b ⟨Hsl, %Hb'⟩
    · iframe
    have hcov' : ∀ k ∈ keys.take (i + 1).toNat, ∀ r : ProfileRow, profs !! k = some r →
        ScopeCovers (profUid k) (credUid r.Credential') ents scope
          ((fun k' => if k' = key then b else cover k') k) := by
      intro k hk r hr
      rw [hsucc] at hk
      rcases (mem_take_succ Hkey k).mp hk with hk' | rfl
      · have hne : k ≠ key := fun h => hfresh (h ▸ hk')
        simp only [if_neg hne]
        exact Hcov k hk' r hr
      · have hrv : r = v := by
          have := Hval
          rw [hr] at this
          simpa using this
        subst hrv
        simpa using Hb'
    wp_if_destruct
    · simp only [forMapPostcondition]
      iright
      ileft
      isplitr
      · ipureintro
        trivial
      isplitr
      · ipureintro
        omega
      iexists m, _, _, (fun k' => if k' = key then false else cover k')
      iframe
      ipureintro
      refine ⟨hcov', ?_, ?_⟩
      · intro id hid
        obtain ⟨k, hk, rfl, hck⟩ := hid
        rw [hsucc] at hk
        rcases (mem_take_succ Hkey k).mp hk with hk' | rfl
        · have hne : k ≠ key := fun h => hfresh (h ▸ hk')
          refine Hadded.1 (profUid k) ⟨k, hk', rfl, ?_⟩
          simpa [hne] using hck
        · exact absurd hck (by simp)
      · intro id hid
        refine Hadded.2 id (fun h => hid ?_)
        obtain ⟨k, hk, hid', hck⟩ := h
        have hne : k ≠ key := fun h' => hfresh (h' ▸ hk)
        exact ⟨k, by rw [hsucc]; exact (mem_take_succ Hkey k).mpr (Or.inl hk), hid',
          by simpa [hne] using hck⟩
    · wp_apply (hadd mref m (profUid key)) $$ [Hlim Hb Hmap] as ⟨Hlim, Hb, Hmap⟩
      · iframe
      simp only [forMapPostcondition]
      iright
      ileft
      isplitr
      · ipureintro
        trivial
      isplitr
      · ipureintro
        omega
      iexists _, _, _, (fun k' => if k' = key then true else cover k')
      iframe
      ipureintro
      refine ⟨hcov', ?_, ?_⟩
      · intro id hid
        obtain ⟨k, hk, rfl, hck⟩ := hid
        rw [hsucc] at hk
        rcases (mem_take_succ Hkey k).mp hk with hk' | rfl
        · have hne : k ≠ key := fun h => hfresh (h ▸ hk')
          have hidne : profUid k ≠ profUid key := by
            intro h
            exact hne (by simpa [profUid] using h)
          rw [GMap.lookup_insert_eq_iff, if_neg (fun h => hidne h.symm)]
          refine Hadded.1 (profUid k) ⟨k, hk', rfl, ?_⟩
          simpa [hne] using hck
        · rw [GMap.lookup_insert_eq_iff, if_pos rfl]
          rw [Hadded.2 (profUid k) ?_]
          intro hcon
          obtain ⟨k', hk', hid', hck'⟩ := hcon
          have hne : k' ≠ k := fun h => hfresh (h ▸ hk')
          exact hne (by simpa [profUid] using hid'.symm)
      · intro id hid
        rw [GMap.lookup_insert_eq_iff, if_neg ?_]
        · refine Hadded.2 id (fun h => hid ?_)
          obtain ⟨k, hk, hid', hck⟩ := h
          have hne : k ≠ key := fun h' => hfresh (h' ▸ hk)
          exact ⟨k, by rw [hsucc]; exact (mem_take_succ Hkey k).mpr (Or.inl hk), hid',
            by simpa [hne] using hck⟩
        · intro h
          refine hid ⟨key, ?_, h.symm, ?_⟩
          · rw [hsucc]
            exact (mem_take_succ Hkey key).mpr (Or.inr rfl)
          · simp
  · iintro ⟨%Hi, Hinv⟩ Hprofs
    simp only [profBoundsInv]
    icases Hinv with ⟨%m, %nm, %pv, %cover, Hlim, Hb, Hmap, Hadd, Hscope, Hname, Hp, Hsl,
      ⟨%Hcov, %Hadded⟩⟩
    have hall : keys.take ((profs.size : Int)).toNat = keys := by
      rw [show ((profs.size : Int)).toNat = keys.length from by omega]
      exact List.take_length
    rw [hall] at Hcov Hadded
    iapply HΦ
    · ipureintro
      refine ⟨fun k r hr => Hcov k ((Hkeys k).mpr (by rw [hr]; rfl)) r hr, ?_⟩
      refine ⟨fun id hid => Hadded.1 id ?_, fun id hid => Hadded.2 id (fun h => hid ?_)⟩
      · obtain ⟨k, hk, hid', hck⟩ := hid
        exact ⟨k, (Hkeys k).mpr hk, hid', hck⟩
      · obtain ⟨k, hk, hid', hck⟩ := h
        exact ⟨k, (Hkeys k).mp hk, hid', hck⟩
    iframe

end bounds

end Perennial.CipherBridge
