/-
Go's own `fmt.Errorf` on arguments that it prints, about the translation of Go 1.27.3's `Errorf` and
`errorf` and of the printer they run. Perennial's `fmt.wp_Errorf` is not used: it is about a Go model.

The formats are those of `fmt.Fits`: literal text, `%d %v %x` of an integer, `%s %v %x %q` of a string
or of a value with an `Error` or `String` method, some others, and `%w` of an error. Without a `%w` the
result is an error made by `errors.New`. With one it is a `*fmt.wrapError`, which keeps the error it
wraps. More than one `%w` is not covered.
-/
module

public import Perennial.Proof.fmt.LinkGo127
public import Perennial.Proof.errors.Results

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

/-- An error that `fmt` prints by calling its `Error` method, which returns some string. -/
def PrintableError (e : GoInterfaceOk) : IProp GF :=
  iprop(⌜fmt.MethodArg e go!"Error"⌝ ∗ fmt.methodSpec e go!"Error" (fun _ => True))

instance printableError_persistent (e : GoInterfaceOk) : Persistent (PrintableError (GF := GF) e) := by
  unfold PrintableError; infer_instance

theorem errorString_methodArg [errors_sem : errors.Assumptions] (l : Loc) :
    fmt.MethodArg (GoInterfaceOk.mk (go.GoType.PointerType errors.errorString.ty) #l) go!"Error" := by
  refine ⟨by simp only [fmt.SwitchType, gooseReduceGoTypeEq, or_self, not_false_eq_true], by go_type_set,
    Or.inl ⟨rfl, by go_type_set⟩⟩

theorem wrapError_methodArg (l : Loc) :
    fmt.MethodArg (GoInterfaceOk.mk (go.GoType.PointerType fmt.wrapError.ty) #l) go!"Error" := by
  refine ⟨by simp only [fmt.SwitchType, gooseReduceGoTypeEq, or_self, not_false_eq_true], by go_type_set,
    Or.inl ⟨rfl, by go_type_set⟩⟩

/-- Without a `%w`. -/
theorem wp_Errorf_printed (format : GoString) (ps : List fmt.Piece) (args_sl : GoSlice)
    (xs : List GoInterface) (args : List fmt.Arg) (dq : DFrac)
    (hformat : format = fmt.encode ps) (hfits : fmt.Fits ps args) (hsome : args ≠ [])
    (hplain : fmt.wrapped ps 0 = []) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗ args_sl ↦*{dq} xs ∗
        [∗list] x;a ∈ xs;args, fmt.isArg x a }}
      (App (App (Val (@! fmt.Errorf)) (Val #format)) (Val #args_sl))
    {{ (e : Loc) (text : GoString), RET #(interface.mkOk (go.GoType.PointerType errors.errorString.ty) #e);
        ⌜fmt.Out ps args text⌝ ∗ args_sl ↦*{dq} xs ∗ ([∗list] x;a ∈ xs;args, fmt.isArg x a) ∗
        e.[errors.errorString, go!"s"] ↦□ text ∗
        □ ∀ Φ : val → IProp GF, ▷ Φ #text -∗
          WP (App (Val #(methods (go.GoType.PointerType errors.errorString.ty) go!"Error" #e)) (Val #()))
            {{ Φ }} }} := by
  wp_start as ⟨Hsl, Hargs⟩
  ihave %Hlen := (BigSepL2.bigSepL2_length (PROP := IProp GF)) $$ Hargs
  ihave %Hsllen := ownSlice_len $$ Hsl
  have hpos : 0 < args.length := List.length_pos_iff.mpr hsome
  wp_auto
  wp_func_call
  wp_call
  wp_auto
  rw [decide_eq_false (show ¬ args_sl.len = W64 0 by intro h; rw [h] at Hsllen; simp at Hsllen; word)]
  wp_auto
  wp_apply fmt.wp_newPrinter as %p Hp
  unfold fmt.isPrinterAny fmt.isPrinter
  icases Hp with ⟨%hnn, %F, %wid, %prec, Hbuf, Hfmt, Hib, Hreord, Hgood, Hpan, Herr, Hwrap, Hwe⟩
  wp_auto
  -- `errorf` sets `wrapErrs`, and the printer runs with it
  wp_apply fmt.pp.wp_doPrintf p true [] [] format ps args_sl xs args dq hformat hfits (fun _ => rfl)
    $$ [Hbuf Hfmt Hib Hreord Hgood Hpan Herr Hwrap Hwe Hsl Hargs] as ⟨%out, %hout, Hp, Hsl, Hargs⟩
  · iframe
    unfold fmt.isPrinterAny fmt.isPrinter
    isplitr
    · ipureintro; exact hnn
    iexists F, wid, prec
    iframe
  rw [hplain, List.append_nil]
  unfold fmt.isPrinterAny fmt.isPrinter fmt.bufferOwn
  icases Hp with ⟨-, %F', %wid', %prec', ⟨%bsl, Hb, Hbs, Hcap⟩, Hfmt, Hib, Hreord, Hgood, Hpan, Herr, Hwrap,
    ⟨%wsl, Hw, Hws, Hwcap⟩⟩
  wp_auto
  wp_apply wp_bytes_to_string bsl ([] ++ out) (DFrac.own 1) $$ Hbs as Hbs
  -- no `%w`, so `errors.New`
  ihave %Hwlen := ownSlice_len $$ Hws
  have hw0 : wsl.len = W64 0 := by simp at Hwlen; word
  rw [decide_eq_true hw0]
  wp_auto
  wp_apply errors.wp_New_errorString as %e #E
  wp_apply fmt.pp.wp_free p true [] ([] ++ out) $$ [Hb Hbs Hcap Hfmt Hib Hreord Hgood Hpan Herr Hwrap Hw Hws Hwcap]
  · iframe
    unfold fmt.isPrinterAny fmt.isPrinter fmt.bufferOwn
    isplitr
    · ipureintro; exact hnn
    iexists F', wid', prec'
    iframe
  iapply HΦ
  iframe
  isplitr
  · ipureintro; simpa using hout
  simp only [List.nil_append]
  iexact E

/-- With one `%w`, which takes argument `k`: a `*fmt.wrapError` that keeps that argument. -/
theorem wp_Errorf_wrapping (format : GoString) (ps : List fmt.Piece) (args_sl : GoSlice)
    (xs : List GoInterface) (args : List fmt.Arg) (dq : DFrac) (k : Nat) (P : GoString → Prop)
    (hformat : format = fmt.encode ps) (hfits : fmt.Fits ps args)
    (hone : fmt.wrapped ps 0 = [W64 (k : Int)]) (hk : args[k]? = some (.err P)) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗ args_sl ↦*{dq} xs ∗
        [∗list] x;a ∈ xs;args, fmt.isArg x a }}
      (App (App (Val (@! fmt.Errorf)) (Val #format)) (Val #args_sl))
    {{ (w : Loc) (text : GoString) (ii : GoInterfaceOk),
        RET #(interface.mkOk (go.GoType.PointerType fmt.wrapError.ty) #w);
        ⌜fmt.Out ps args text ∧ xs[k]? = some (interface.ok ii)⌝ ∗
        args_sl ↦*{dq} xs ∗ ([∗list] x;a ∈ xs;args, fmt.isArg x a) ∗
        w.[fmt.wrapError, go!"msg"] ↦□ text ∗ w.[fmt.wrapError, go!"err"] ↦□ (interface.ok ii) }} := by
  wp_start as ⟨Hsl, Hargs⟩
  ihave %Hlen := (BigSepL2.bigSepL2_length (PROP := IProp GF)) $$ Hargs
  ihave %Hsllen := ownSlice_len $$ Hsl
  have hklt : k < args.length := (List.getElem?_eq_some_iff.mp hk).1
  wp_auto
  wp_func_call
  wp_call
  wp_auto
  rw [decide_eq_false (show ¬ args_sl.len = W64 0 by intro h; rw [h] at Hsllen; simp at Hsllen; word)]
  wp_auto
  wp_apply fmt.wp_newPrinter as %p Hp
  unfold fmt.isPrinterAny fmt.isPrinter
  icases Hp with ⟨%hnn, %F, %wid, %prec, Hbuf, Hfmt, Hib, Hreord, Hgood, Hpan, Herr, Hwrap, Hwe⟩
  wp_auto
  wp_apply fmt.pp.wp_doPrintf p true [] [] format ps args_sl xs args dq hformat hfits (fun _ => rfl)
    $$ [Hbuf Hfmt Hib Hreord Hgood Hpan Herr Hwrap Hwe Hsl Hargs] as ⟨%out, %hout, Hp, Hsl, Hargs⟩
  · iframe
    unfold fmt.isPrinterAny fmt.isPrinter
    isplitr
    · ipureintro; exact hnn
    iexists F, wid, prec
    iframe
  rw [hone, List.nil_append]
  unfold fmt.isPrinterAny fmt.isPrinter fmt.bufferOwn
  icases Hp with ⟨-, %F', %wid', %prec', ⟨%bsl, Hb, Hbs, Hcap⟩, Hfmt, Hib, Hreord, Hgood, Hpan, Herr, Hwrap,
    ⟨%wsl, Hw, Hws, Hwcap⟩⟩
  wp_auto
  wp_apply wp_bytes_to_string bsl ([] ++ out) (DFrac.own 1) $$ Hbs as Hbs
  -- one `%w`
  ihave %Hwlen := ownSlice_len $$ Hws
  have hw1 : wsl.len = W64 1 := by simp at Hwlen; word
  rw [hw1]
  wp_auto
  iStructNamed «$r0»
  simp only [show 0 ≤ sint.Z (W64 0) ∧ sint.Z (W64 0) < sint.Z wsl.len from by rw [hw1]; decide,
    _root_.and_self, ↓reduceIte]
  wp_apply wp_load_slice_index wsl (sint.Z (W64 0)) [W64 (k : Int)] (DFrac.own 1) (W64 (k : Int))
    (by decide) $$ [Hws] with Hws
  · iframe; ipureintro; rfl
  obtain ⟨xk, hxk⟩ : ∃ x, xs[k]? = some x := ⟨_, List.getElem?_eq_getElem (by omega)⟩
  have hkn : (sint.Z (W64 (k : Int))).toNat = k := by word
  simp only [show 0 ≤ sint.Z (W64 (k : Int)) ∧ sint.Z (W64 (k : Int)) < sint.Z args_sl.len from
    ⟨by word, by word⟩, _root_.and_self, ↓reduceIte]
  wp_apply wp_load_slice_index args_sl (sint.Z (W64 (k : Int))) xs dq xk (by word) $$ [Hsl] with Hsl
  · iframe; ipureintro; rw [hkn]; exact hxk
  -- the argument is an error, so the assertion succeeds
  icases (BigSepL2.bigSepL2_lookup_acc hxk hk) $$ Hargs with ⟨Hxk, Hargs⟩
  iunfold fmt.isArg at Hxk
  icases Hxk with ⟨%ii, ⟨%hx, %hm⟩, #Hm⟩
  subst hx
  have hE : go.typeSetContains ii.ty go.error = true := by
    rcases hm.2.2 with ⟨-, h⟩ | ⟨h, -, -⟩
    · exact h
    · exact absurd h (by decide)
  ihave Hargs : ([∗list] x;a ∈ xs;args, fmt.isArg (GF := GF) x a) $$ [Hargs]
  · iapply Hargs
    iunfold fmt.isArg
    iexists ii
    isplitr
    · ipureintro; exact ⟨rfl, hm⟩
    iexact Hm
  ipersist msg
  simp only [hE, ↓reduceIte]
  wp_pures
  wp_store
  ipersist err
  wp_auto
  wp_apply fmt.pp.wp_free p true [W64 (k : Int)] ([] ++ out)
    $$ [Hb Hbs Hcap Hfmt Hib Hreord Hgood Hpan Herr Hwrap Hw Hws Hwcap]
  · iframe
    unfold fmt.isPrinterAny fmt.isPrinter fmt.bufferOwn
    isplitr
    · ipureintro; exact hnn
    iexists F', wid', prec'
    iframe
  iapply HΦ
  iframe
  isplitr
  · ipureintro; exact ⟨by simpa using hout, hxk⟩
  simp only [List.nil_append]
  isplitr
  · iexact msg
  · iexact err

/-- What `Errorf` returns can be an argument of `Errorf` again, for `%w` or `%v`. -/
theorem wrapError_printable (w : Loc) (text : GoString) :
    w.[fmt.wrapError, go!"msg"] ↦□ text ⊢
      PrintableError (GF := GF) (GoInterfaceOk.mk (go.GoType.PointerType fmt.wrapError.ty) #w) := by
  unfold PrintableError fmt.methodSpec
  iintro #msg
  isplitr
  · ipureintro; exact wrapError_methodArg w
  imodintro
  iintro %Φ HΦ
  rw [method_unfold]
  wp_auto
  iapply HΦ
  ipureintro
  trivial

end errorf

end Perennial.CipherBridge
