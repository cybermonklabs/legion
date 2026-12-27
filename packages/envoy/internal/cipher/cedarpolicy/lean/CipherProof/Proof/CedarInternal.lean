/-
The real `fmt.Errorf` on a text with no `%` and no argument, on the translation of Go 1.27.3's own
`Errorf` and `errorf`, and the initialiser of cedar-go's `internal`, whose six variables are made so.
The printer is not reached.

Perennial's `fmt.wp_Errorf` is not used. It is about a Go model that replaces `errorf`.
-/
module

public import Perennial.Proof.ProofPrelude
public import Perennial.Code.fmt
public import Perennial.GeneratedProof.fmt
public import Perennial.Code.github_com.cedar_policy.cedar_go.internal
public import Perennial.GeneratedProof.github_com.cedar_policy.cedar_go.internal
public import Perennial.Proof.errors.NewVar
public import Perennial.Proof.«internal».stringslite.LinkGo127

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode

section errorf
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : fmt.Assumptions]

/-- `fmt.Errorf(text)`, for a text with no `%`, is `errors.New(text)`: a fresh error with that text,
and so not nil. -/
theorem wp_Errorf_plain (text : GoString) (plain : internal.bytealg.indexByte text (W8 37) = -1) :
    {{ (True : IProp GF) }}
      (App (App (Val (@! fmt.Errorf)) (Val #text)) (Val #slice.nil))
    {{ (x : Loc), RET #(interface.mkOk (go.GoType.PointerType errors.errorString.ty) #x);
        x.[errors.errorString, go!"s"] ↦□ text ∗
        □ ∀ Φ : val → IProp GF, ▷ Φ #text -∗
          WP (App (Val #(methods (go.GoType.PointerType errors.errorString.ty) go!"Error" #x)) (Val #()))
            {{ Φ }} }} := by
  wp_start
  wp_auto
  wp_func_call
  wp_call
  wp_auto
  wp_apply internal.stringslite.wp_IndexByte
  iintro %_
  rw [plain]
  wp_auto
  wp_apply errors.wp_New_errorString as %x #E
  iapply HΦ
  iexact E

end errorf

section cedarGoInternal
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : github_com.cedar_policy.cedar_go.«internal».Assumptions]
variable [fmt_sem : fmt.Assumptions]
-- whatever fact `fmt` is given: nothing here chooses it
variable [fmtInit : IsPkgInit (IProp GF) pkg_id.fmt] [fmtWf : GetIsPkgInitWf (IProp GF) pkg_id.fmt]

/-- What cedar-go's `internal` holds once it is initialised: each of its six variables holds an
`errors.New` error with its own text, for good. -/
abbrev cedarGoInternalState : IProp GF :=
  iprop(errors.newVar github_com.cedar_policy.cedar_go.«internal».ErrDatetime
      go!"error parsing datetime value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.«internal».ErrDecimal
      go!"error parsing decimal value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.«internal».ErrDuration
      go!"error parsing duration value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.«internal».ErrIP
      go!"error parsing ip value" ∗
    errors.newVar github_com.cedar_policy.cedar_go.«internal».ErrNotComparable
      go!"incompatible types in comparison" ∗
    errors.newVar github_com.cedar_policy.cedar_go.«internal».ErrDurationRange
      go!"duration out of range")

instance cedarGoInternal_isPkgInit_inst :
    IsPkgInit (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal :=
  define_is_pkg_init cedarGoInternalState

instance cedarGoInternal_get_isPkgInit_wf_inst :
    GetIsPkgInitWf (IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal :=
  build_get_is_pkg_init_wf

/-- The initialiser of `internal` establishes that state. Its one import is `fmt`, whose own
initialiser is a premise here and not a result. -/
theorem cedarGoInternal_wp_initialize' (g : GoString → IProp GF)
    (Hinit : GetIsPkgInitProp pkg_id.github_com.cedar_policy.cedar_go.internal g)
    (hfmt : ∀ g' : GoString → IProp GF, GetIsPkgInitProp pkg_id.fmt g' →
      {{ ownInitializing (GF := GF) g' }} (App (Val fmt.initialize') (Val #()))
      {{ RET #(); ownInitializing g' ∗ isPkgInit (PROP := IProp GF) pkg_id.fmt }}) :
    {{ ownInitializing (GF := GF) g }}
      (App (Val github_com.cedar_policy.cedar_go.«internal».initialize') (Val #()))
    {{ RET #(); ownInitializing g ∗
        isPkgInit (PROP := IProp GF) pkg_id.github_com.cedar_policy.cedar_go.internal }} := by
  wp_start as Hown
  iapply wp_package_init (heq := Hinit.1) $$ [Hown] HΦ
  iframe Hown
  iintro Hown
  wp_auto
  wp_apply wp_GlobalAlloc (V := GoInterface)
    github_com.cedar_policy.cedar_go.«internal».ErrDurationRange go.error as H6
  wp_apply wp_GlobalAlloc (V := GoInterface)
    github_com.cedar_policy.cedar_go.«internal».ErrNotComparable go.error as H5
  wp_apply wp_GlobalAlloc (V := GoInterface)
    github_com.cedar_policy.cedar_go.«internal».ErrIP go.error as H4
  wp_apply wp_GlobalAlloc (V := GoInterface)
    github_com.cedar_policy.cedar_go.«internal».ErrDuration go.error as H3
  wp_apply wp_GlobalAlloc (V := GoInterface)
    github_com.cedar_policy.cedar_go.«internal».ErrDecimal go.error as H2
  wp_apply wp_GlobalAlloc (V := GoInterface)
    github_com.cedar_policy.cedar_go.«internal».ErrDatetime go.error as H1
  wp_apply (hfmt _ Hinit.2.1) $$ Hown as ⟨Hown, #Hfmt⟩
  wp_apply (wp_Errorf_plain go!"error parsing datetime value" (by decide +kernel)) as %x1 #E1
  ipersist H1
  wp_apply (wp_Errorf_plain go!"error parsing decimal value" (by decide +kernel)) as %x2 #E2
  ipersist H2
  wp_apply (wp_Errorf_plain go!"error parsing duration value" (by decide +kernel)) as %x3 #E3
  ipersist H3
  wp_apply (wp_Errorf_plain go!"error parsing ip value" (by decide +kernel)) as %x4 #E4
  ipersist H4
  wp_apply (wp_Errorf_plain go!"incompatible types in comparison" (by decide +kernel)) as %x5 #E5
  ipersist H5
  iapply wp_fupd
  wp_apply (wp_Errorf_plain go!"duration out of range" (by decide +kernel)) as %x6 #E6
  ipersist H6
  imodintro
  isplitr
  · ipureintro; exact isPanic_intoVal ()
  iframe Hown
  is_pkg_init_finish
  imodintro
  iunfold cedarGoInternalState
  iunfold errors.newVar
  isplitl []
  · iexists x1; iframe H1 E1
  isplitl []
  · iexists x2; iframe H2 E2
  isplitl []
  · iexists x3; iframe H3 E3
  isplitl []
  · iexists x4; iframe H4 E4
  isplitl []
  · iexists x5; iframe H5 E5
  · iexists x6; iframe H6 E6

end cedarGoInternal

end Perennial.CipherBridge

