/-
The errors that `compile` and `ParsePolicy` make, each a call of `fmt.Errorf` with a fixed format, and
the loop of `compile` over a revision's credentials with nothing assumed about `fmt.Errorf`.
-/
module

public import CipherProof.Proof.Errorf
public import CipherProof.Proof.CredentialLoopAny

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std Iris.ProofMode
open github_com.sjawhar.envoy.«internal».cipher.cedarpolicy
open github_com.sjawhar.envoy.«internal».cipher.policyrev

section rows
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [fmt_sem : fmt.Assumptions]

/-- For arguments that own nothing: numbers and strings. -/
theorem errorfIsError_of_fits {format : GoString} {xs : List GoInterface} (ps : List fmt.Piece)
    (args : List fmt.Arg) (hformat : format = fmt.encode ps) (hfits : fmt.Fits ps args) (hsome : args ≠ [])
    (hplain : fmt.wrapped ps 0 = []) (hargs : ⊢ ([∗list] x;a ∈ xs;args, fmt.isArg (GF := GF) x a)) :
    ErrorfIsError (GF := GF) format xs := by
  intro sl
  iintro %Φ ⟨#Hpkg, Hsl⟩ HΦ
  iapply (wp_Errorf_printed format ps sl xs args (DFrac.own 1) hformat hfits hsome hplain) $$ [Hsl]
  · iframe
    isplitr
    · iexact Hpkg
    iapply hargs
  inext
  iintro %e %text -
  iapply HΦ
  itrivial

/-- `revision %d: …%q`, as for the name of a credential, a profile or a policy. -/
theorem errorfIsError_revision_name (format before : GoString) (rev : w64) (name : GoString)
    (hformat : format = fmt.encode [.lit go!"revision ", .dir none fmt.verb_d, .lit before, .dir none fmt.verb_q])
    (hbefore : W8 37 ∉ before) :
    ErrorfIsError (GF := GF) format [interface.mkOk go.int64 #rev, interface.mkOk go.string #name] := by
  refine errorfIsError_of_fits _ [.int (sint.Z rev), .str name] hformat ?_ (by simp) rfl ?_
  · exact .lit _ _ _ (by decide) (.dir _ _ _ _ _ ⟨Or.inl rfl, trivial⟩
      (.lit _ _ _ hbefore (.dir _ _ _ _ _ (Or.inr (Or.inr (Or.inr rfl))) .nil)))
  · simp only [BigSepL2.bigSepL2_cons, fmt.isArg]
    iintro
    isplitr
    · ipureintro; exact fmt.IntArg.int64 rev
    isplitr
    · ipureintro; rfl
    iapply BigSepL2.bigSepL2_nil.2
    itrivial

theorem errorf_credential_name (rev : w64) (name : GoString) :
    ErrorfIsError (GF := GF) go!"revision %d: invalid or duplicate credential name %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #name] :=
  errorfIsError_revision_name _ go!": invalid or duplicate credential name " rev name (by decide +kernel) (by decide +kernel)

theorem errorf_profile_name (rev : w64) (name : GoString) :
    ErrorfIsError (GF := GF) go!"revision %d: invalid or duplicate profile name %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #name] :=
  errorfIsError_revision_name _ go!": invalid or duplicate profile name " rev name (by decide +kernel) (by decide +kernel)

theorem errorf_policy_id (rev : w64) (id : GoString) :
    ErrorfIsError (GF := GF) go!"revision %d: duplicate policy ID %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #id] :=
  errorfIsError_revision_name _ go!": duplicate policy ID " rev id (by decide +kernel) (by decide +kernel)

theorem errorf_profile_credential (rev : w64) (name credential : GoString) :
    ErrorfIsError (GF := GF) go!"revision %d: profile %q has no credential %q"
      [interface.mkOk go.int64 #rev, interface.mkOk go.string #name, interface.mkOk go.string #credential] := by
  refine errorfIsError_of_fits [.lit go!"revision ", .dir none fmt.verb_d, .lit go!": profile ", .dir none fmt.verb_q,
    .lit go!" has no credential ", .dir none fmt.verb_q] [.int (sint.Z rev), .str name, .str credential]
    (by decide +kernel) ?_ (by simp) rfl ?_
  · exact .lit _ _ _ (by decide) (.dir _ _ _ _ _ ⟨Or.inl rfl, trivial⟩ (.lit _ _ _ (by decide +kernel)
      (.dir _ _ _ _ _ (Or.inr (Or.inr (Or.inr rfl))) (.lit _ _ _ (by decide +kernel)
        (.dir _ _ _ _ _ (Or.inr (Or.inr (Or.inr rfl))) .nil)))))
  · simp only [BigSepL2.bigSepL2_cons, fmt.isArg]
    iintro
    isplitr
    · ipureintro; exact fmt.IntArg.int64 rev
    isplitr
    · ipureintro; rfl
    isplitr
    · ipureintro; rfl
    iapply BigSepL2.bigSepL2_nil.2
    itrivial

/-- `Errorf(format, x, err)` where `%w` takes `err`: the result is an error that `Errorf` can wrap again,
as `compile` wraps what `ParsePolicy` returns, which itself wraps the parser's error. -/
theorem errorf_wraps_second {format : GoString} (x : GoInterface) (a : fmt.Arg) (ps : List fmt.Piece)
    (err : GoInterfaceOk) (sl : GoSlice) (hformat : format = fmt.encode ps)
    (hfits : fmt.Fits ps [a, .err (fun _ => True)]) (hone : fmt.wrapped ps 0 = [W64 ((1 : Nat) : Int)])
    (harg : ⊢ fmt.isArg (GF := GF) x a) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗ sl ↦* [x, interface.ok err] ∗ PrintableError err }}
      (App (App (Val (@! fmt.Errorf)) (Val #format)) (Val #sl))
    {{ (e : GoInterfaceOk), RET #(interface.ok e); PrintableError e }} := by
  iintro %Φ ⟨#Hpkg, Hsl, #Herr⟩ HΦ
  iapply (wp_Errorf_wrapping format ps sl [x, interface.ok err] [a, .err (fun _ => True)] (DFrac.own 1) 1
    (fun _ => True) hformat hfits hone rfl) $$ [Hsl]
  · iframe
    isplitr
    · iexact Hpkg
    iapply BigSepL2.bigSepL2_cons.2
    isplitr
    · iapply harg
    iapply BigSepL2.bigSepL2_cons.2
    isplitr
    · iunfold fmt.isArg
      iunfold PrintableError at Herr
      icases Herr with ⟨%hm, #Hm⟩
      iexists err
      isplitr
      · ipureintro; exact ⟨rfl, hm⟩
      iexact Hm
    iapply BigSepL2.bigSepL2_nil.2
    itrivial
  inext
  iintro %w %text %ii ⟨-, -, -, #msg, -⟩
  iapply HΦ
  iapply wrapError_printable w text
  iexact msg

/-- `compile`'s `fmt.Errorf("revision %d: %w", revision, err)` (`snapshot.go:84` and `:90`). -/
theorem errorf_revision_wraps (rev : w64) (err : GoInterfaceOk) (sl : GoSlice) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗ sl ↦* [interface.mkOk go.int64 #rev, interface.ok err] ∗
        PrintableError err }}
      (App (App (Val (@! fmt.Errorf)) (Val #(go!"revision %d: %w"))) (Val #sl))
    {{ (e : GoInterfaceOk), RET #(interface.ok e); PrintableError e }} := by
  refine errorf_wraps_second _ (.int (sint.Z rev)) [.lit go!"revision ", .dir none fmt.verb_d, .lit go!": ",
    .dir none fmt.verb_w] err sl (by decide +kernel) ?_ rfl ?_
  · exact .lit _ _ _ (by decide) (.dir _ _ _ _ _ ⟨Or.inl rfl, trivial⟩
      (.lit _ _ _ (by decide) (.dir _ _ _ _ _ rfl .nil)))
  · simp only [fmt.isArg]
    iintro
    ipureintro
    exact fmt.IntArg.int64 rev

/-- `ParsePolicy`'s `fmt.Errorf("policy %q: %w", id, err)` (`parse.go:41` and `:50`). -/
theorem errorf_policy_wraps (id : GoString) (err : GoInterfaceOk) (sl : GoSlice) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.fmt ∗ sl ↦* [interface.mkOk go.string #id, interface.ok err] ∗
        PrintableError err }}
      (App (App (Val (@! fmt.Errorf)) (Val #(go!"policy %q: %w"))) (Val #sl))
    {{ (e : GoInterfaceOk), RET #(interface.ok e); PrintableError e }} := by
  refine errorf_wraps_second _ (.str id) [.lit go!"policy ", .dir none fmt.verb_q, .lit go!": ",
    .dir none fmt.verb_w] err sl (by decide +kernel) ?_ rfl ?_
  · exact .lit _ _ _ (by decide) (.dir _ _ _ _ _ (Or.inr (Or.inr (Or.inr rfl)))
      (.lit _ _ _ (by decide) (.dir _ _ _ _ _ rfl .nil)))
  · simp only [fmt.isArg]
    iintro
    ipureintro
    trivial

/-- A control. The text is fixed where Go's is: `Errorf("revision %d", 7)` has the text `revision 7`, so
the theorem about `Errorf` tells one text from another. -/
theorem errorf_text_control (text : GoString)
    (h : fmt.Out [.lit go!"revision ", .dir none fmt.verb_d] [.int 7] text) : text = go!"revision 7" := by
  cases h with
  | lit s ps args out hout =>
    cases hout with
    | dir zw v a o ps args out ho hrest =>
      cases hrest
      cases ho
      decide +kernel

variable [package_sem : github_com.sjawhar.envoy.«internal».cipher.cedarpolicy.Assumptions]
variable [cedar_sem : github_com.cedar_policy.cedar_go.Assumptions]

/-- The credential loop of `compile` for every list of rows, about Go's own `fmt.Errorf`. What is left to
its caller is that the maps it starts from hold none of the rows, which `compile`'s new maps do not. -/
theorem wp_credential_loop
    (c_ptr cl row_ptr revision_ptr res0 res1 res2 : Loc) (cv : Compiled) (rev : w64)
    (v0 : Loc) (v1 : GoMap) (v2 : GoInterface)
    (names₀ : GMap GoString CredentialRow) (V₀ : GMap GoResourceKey Loc)
    (sl : GoSlice) (rows : List CredentialRow) (dq : DFrac) (Φ : val → IProp GF)
    (hnew : ∀ r ∈ rows, names₀ !! r.Name' = none)
    (hviewsnew : ∀ r ∈ rows, V₀ !! (credKey r.Name') = none) :
    ⊢ (sl ↦*{dq} rows : IProp GF) -∗
      credLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀
        sl dq Φ rows 0 -∗
      (credLoopInvAny c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀
          sl dq Φ rows rows.length -∗ (sl ↦*{dq} rows : IProp GF) -∗ Φ executeVal) -∗
      WP (App (App (Val (slice.forRange CredentialRow.ty)) (Val #sl))
        (Val #(credentialBody c_ptr row_ptr revision_ptr res0 res1 res2))) {{ Φ }} :=
  wp_credential_loop_any c_ptr cl row_ptr revision_ptr res0 res1 res2 cv rev v0 v1 v2 names₀ V₀ sl rows dq Φ
    hnew hviewsnew (fun r _ => errorf_credential_name rev r.Name')

end rows

end Perennial.CipherBridge
