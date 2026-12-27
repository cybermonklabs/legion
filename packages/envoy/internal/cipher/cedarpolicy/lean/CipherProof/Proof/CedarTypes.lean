/-
The initialiser of cedar-go's `types` establishes what `Proof/CedarState.lean` says of its 23
variables, given the initialisers of the packages it imports.
-/
module

public import CipherProof.Proof.Bridge
public import CipherProof.Proof.TimeDate
public import CipherProof.Proof.Init
public import Perennial.Proof.errors.Link

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode

section cedarGoTypes
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]

/-- What `internal` holds, from its package fact. -/
theorem cedarGoInternal_access :
    isPkgInit (PROP := IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal ⊢
      cedarGoInternalState (GF := GF) := by
  with_unfolding_all
    exact isPkgInit_access (PROP := IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal

/-- An initialiser of `pkg` establishes the package's fact. -/
abbrev Initialises (pkg : GoString) (init : val) [IsPkgInit (IProp GF) pkg]
    [GetIsPkgInitWf (IProp GF) pkg] : Prop :=
  ∀ g : GoString → IProp GF, GetIsPkgInitProp pkg g →
    {{ ownInitializing (GF := GF) g }} (App (Val init) (Val #()))
    {{ RET #(); ownInitializing g ∗ isPkgInit (PROP := IProp GF) pkg }}

/-- Making an empty map gives a map, and this says no more of it. Perennial's `wp_map_make1` also gives
what the map holds, and for that it asks how a value of its type lies in memory. `types` makes one map
whose values are `Entity`, for a variable without a name. cedar-go's `internal/mapset` is not
translated, so that `Entity` has no such instance here but one with a hole. -/
theorem wp_map_make1_unowned {V : Type} [ZeroVal V] {t : go.GoType} (key_type elem_type : go.GoType)
    [t ↓u go.MapType key_type elem_type] [TypeRepr elem_type V] :
    {{ (True : IProp GF) }}
      (App (Val #(functions go.make1 [t])) (Val #()))
    {{ (mref : Loc), RET #mref; True }} := by
  wp_start
  wp_func_call
  wp_call
  wp_auto
  wp_apply (wp_alloc_untyped (PairV #(zero_val V) (ArrayV (List.map map.entryV [])))
    (map.mapV_not_panic #(zero_val V) [])) with %l -
  iapply HΦ
  ipureintro
  trivial

-- The two instances with a hole. Without this Lean finds them first, and the theorem rests on sorryAx.
attribute [-instance] github_com.cedar_policy.cedar_go.types.Entity.Entity_into_val_typed
  github_com.cedar_policy.cedar_go.types.Entity.Entity_typed_pointsto in
set_option maxHeartbeats 1600000 in
theorem cedarGoTypes_wp_initialize'
    (herrors : Initialises (GF := GF) pkg_id.errors errors.initialize')
    (hfmt : Initialises (GF := GF) pkg_id.fmt fmt.initialize')
    (htime : Initialises (GF := GF) pkg_id.time time.initialize')
    (hinternal : Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.internal
      github_com.cedar_policy.cedar_go.«internal».initialize') :
    Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.types
      github_com.cedar_policy.cedar_go.types.initialize' := by
  intro g Hinit
  wp_start as Hown
  iapply wp_package_init (heq := Hinit.1) $$ [Hown] HΦ
  iframe Hown
  iintro Hown
  wp_auto
  repeat (first
    | wp_apply wp_GlobalAlloc (V := GoArray github_com.cedar_policy.cedar_go.types.String 2)
        github_com.cedar_policy.cedar_go.types.reservedKeys _ as Hreserved
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONInvalidPatternComponent go.error as Hpattern
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONReservedKey go.error as Hrkey
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONEntityNotFound go.error as Henf
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONExtNotFound go.error as Hxnf
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONExtFnMatch go.error as Hxfm
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONUnsupportedType go.error as Hunsup
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONLongOutOfRange go.error as Hlong
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONDecode go.error as Hdecode
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONInvalidExtn go.error as Hextn
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errIP go.error as Hip
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errInvalidUID go.error as Huid
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errInvalidEntityType go.error as Hetype
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errInvalidPath go.error as Hpath
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errJSONInvalidEntity go.error as Hentity
    | wp_apply wp_GlobalAlloc (V := GoSlice)
        github_com.cedar_policy.cedar_go.types.unitOrder _ as Horder
    | wp_apply wp_GlobalAlloc (V := Loc)
        github_com.cedar_policy.cedar_go.types.unitToMillis _ as Hunit
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errDuration go.error as Hdur
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errDecimal go.error as Hdec
    | wp_apply wp_GlobalAlloc (V := time.Time)
        github_com.cedar_policy.cedar_go.types.minDatetime _ as Hmin
    | wp_apply wp_GlobalAlloc (V := time.Time)
        github_com.cedar_policy.cedar_go.types.maxDatetime _ as Hmax
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errDatetime go.error as Hdt
    | wp_apply wp_GlobalAlloc (V := GoInterface)
        github_com.cedar_policy.cedar_go.types.errInvalidAnnotationKey go.error as Hann)
  wp_apply (hinternal _ Hinit.2.2.2.2.1) $$ Hown as ⟨Hown, #Hinternal⟩
  wp_apply (htime _ Hinit.2.2.2.1) $$ Hown as ⟨Hown, #Htime⟩
  wp_apply (hfmt _ Hinit.2.2.1) $$ Hown as ⟨Hown, #Hfmt⟩
  wp_apply (herrors _ Hinit.2.1) $$ Hown as ⟨Hown, #Herrors⟩
  ihave ⟨#Hutc, _⟩ := time.isPkgInit_UTC $$ Htime
  ihave #Hint := cedarGoInternal_access $$ Hinternal
  icases Hint with ⟨#N1, #N2, #N3, #N4, _⟩
  iunfold errors.newVar at N1 N2 N3 N4
  icases N1 with ⟨%i1, #I1, #J1⟩
  icases N2 with ⟨%i2, #I2, #J2⟩
  icases N3 with ⟨%i3, #I3, #J3⟩
  icases N4 with ⟨%i4, #I4, #J4⟩
  -- errInvalidAnnotationKey, errDatetime
  wp_apply (errors.wp_New_errorString go!"invalid annotation key") as %x1 #E1
  ipersist Hann
  ipersist Hdt
  -- maxDatetime, minDatetime
  wp_apply wp_time_Date_utc as %tmax -
  ipersist Hmax
  wp_apply wp_time_Date_utc as %tmin -
  ipersist Hmin
  -- errDecimal, errDuration
  ipersist Hdec
  ipersist Hdur
  -- unitToMillis, unitOrder
  wp_apply (wp_map_make1 (K := GoString) (V := w64)) as %units Hunits
  wp_apply wp_mapInsert $$ Hunits as Hunits
  wp_apply wp_mapInsert $$ Hunits as Hunits
  wp_apply wp_mapInsert $$ Hunits as Hunits
  wp_apply wp_mapInsert $$ Hunits as Hunits
  wp_apply wp_mapInsert $$ Hunits as Hunits
  ipersist Hunit
  wp_apply wp_slice_literal (V := GoString) [go!"d", go!"h", go!"m", go!"s", go!"ms"]
  isplitr
  · ipureintro; rfl
  iintro %order ⟨-, -⟩
  wp_auto
  ipersist Horder
  -- errJSONInvalidEntity, and a variable without a name
  wp_apply (wp_Errorf_plain go!"invalid entity" (by decide +kernel)) as %e1 #F1
  ipersist Hentity
  wp_apply (wp_map_make1_unowned github_com.cedar_policy.cedar_go.types.EntityUID.ty
    github_com.cedar_policy.cedar_go.types.Entity.ty) as %blank -
  -- errInvalidPath, errInvalidEntityType, errInvalidUID, errIP
  wp_apply (errors.wp_New_errorString go!"invalid path") as %e2 #F2
  ipersist Hpath
  wp_apply (errors.wp_New_errorString go!"invalid entity type") as %e3 #F3
  ipersist Hetype
  wp_apply (errors.wp_New_errorString go!"invalid EntityUID") as %e4 #F4
  ipersist Huid
  ipersist Hip
  -- the errors about JSON
  wp_apply (wp_Errorf_plain go!"invalid extension" (by decide +kernel)) as %e5 #F5
  ipersist Hextn
  wp_apply (wp_Errorf_plain go!"error decoding json" (by decide +kernel)) as %e6 #F6
  ipersist Hdecode
  wp_apply (wp_Errorf_plain go!"long out of range" (by decide +kernel)) as %e7 #F7
  ipersist Hlong
  wp_apply (wp_Errorf_plain go!"unsupported type" (by decide +kernel)) as %e8 #F8
  ipersist Hunsup
  wp_apply (wp_Errorf_plain go!"json extn mismatch" (by decide +kernel)) as %e9 #F9
  ipersist Hxfm
  wp_apply (wp_Errorf_plain go!"json extn not found" (by decide +kernel)) as %e10 #F10
  ipersist Hxnf
  wp_apply (wp_Errorf_plain go!"json entity not found" (by decide +kernel)) as %e11 #F11
  ipersist Henf
  wp_apply (wp_Errorf_plain go!"record uses reserved key" (by decide +kernel)) as %e12 #F12
  ipersist Hrkey
  iapply wp_fupd
  wp_apply (wp_Errorf_plain go!"invalid pattern component" (by decide +kernel)) as %e13 #F13
  ipersist Hpattern
  ipersist Hreserved
  imodintro
  isplitr
  · ipureintro; exact isPanic_intoVal ()
  iframe Hown
  is_pkg_init_finish
  imodintro
  iunfold cedarGoTypesState
  iunfold errors.newVar
  isplitl []
  · iexists x1; iframe Hann E1
  isplitl []
  · iexists i1; iframe Hdt J1
  isplitl []
  · iexists i2; iframe Hdec J2
  isplitl []
  · iexists i3; iframe Hdur J3
  isplitl []
  · iexists i4; iframe Hip J4
  isplitl []
  · iexists e1; iframe Hentity F1
  isplitl []
  · iexists e2; iframe Hpath F2
  isplitl []
  · iexists e3; iframe Hetype F3
  isplitl []
  · iexists e4; iframe Huid F4
  isplitl []
  · iexists e5; iframe Hextn F5
  isplitl []
  · iexists e6; iframe Hdecode F6
  isplitl []
  · iexists e7; iframe Hlong F7
  isplitl []
  · iexists e8; iframe Hunsup F8
  isplitl []
  · iexists e9; iframe Hxfm F9
  isplitl []
  · iexists e10; iframe Hxnf F10
  isplitl []
  · iexists e11; iframe Henf F11
  isplitl []
  · iexists e12; iframe Hrkey F12
  isplitl []
  · iexists e13; iframe Hpattern F13
  isplitl []
  · iexists _; iexact Hmax
  isplitl []
  · iexists _; iexact Hmin
  isplitl []
  · iexists _; iexact Hunit
  isplitl []
  · iexists _; iexact Horder
  · iexists _; iexact Hreserved

end cedarGoTypes

section joined
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [types_sem : github_com.cedar_policy.cedar_go.types.Assumptions]
variable [internal_sem : github_com.cedar_policy.cedar_go.«internal».Assumptions]
variable [fmt_sem : fmt.Assumptions] [time_sem : time.Assumptions] [errors_sem : errors.Assumptions]

/-- The same with every import's initialiser proved but `fmt`'s. The four instances are what Perennial's
proofs of `errors` and `time` assume: its models of reflection and of the clock. -/
theorem cedarGoTypes_initialises [ExtSemantics clockExt] [ClockSemOk] [HasExt clockExt] [HasExt reflectExt]
    (hfmt : Initialises (GF := GF) pkg_id.fmt fmt.initialize') :
    Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.types
      github_com.cedar_policy.cedar_go.types.initialize' :=
  cedarGoTypes_wp_initialize' errors.wp_initialize' hfmt time.wp_initialize'
    (fun g Hinit => cedarGoInternal_wp_initialize' g Hinit hfmt)

/-- `x/exp/ast` imports `types` alone, so its initialiser too is left with `fmt`'s. -/
theorem ast_initialises [ExtSemantics clockExt] [ClockSemOk] [HasExt clockExt] [HasExt reflectExt]
    [ast_sem : github_com.cedar_policy.cedar_go.x.exp.ast.Assumptions]
    (hfmt : Initialises (GF := GF) pkg_id.fmt fmt.initialize') :
    Initialises (GF := GF) pkg_id.github_com.cedar_policy.cedar_go.x.exp.ast
      github_com.cedar_policy.cedar_go.x.exp.ast.initialize' :=
  fun g Hinit => ast_wp_initialize' g Hinit (cedarGoTypes_initialises hfmt)

end joined

end Perennial.CipherBridge
