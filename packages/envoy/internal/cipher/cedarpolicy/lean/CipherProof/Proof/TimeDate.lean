/-
`time.Date`, given `UTC`: it returns, and does not panic. The proof is about the translation that
`perennial-time.patch` adds. What time it returns is not said.
-/
module

public import Perennial.Proof.time.Link

@[expose] public section

noncomputable section

namespace Perennial.CipherBridge

open Iris Iris.BI Iris.ProgramLogic Iris.Std

section date
variable [GooseExts] [GooseSemantics] [GooseInterp]
variable [go_gctx : GoGlobalContext]
variable {hlc : HasLC} {GF : BundledGFunctors} [hG : HeapGS hlc GF]
variable [sem : go.Semantics]
variable [package_sem : time.Assumptions]

/-- `norm` returns when its base is not zero. -/
theorem wp_time_norm (hi lo base : w64) (hb : base ≠ W64 0) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.time }}
      (App (App (App (Val (@! time.norm)) (Val #hi)) (Val #lo)) (Val #base))
    {{ (a b : w64), RET (PairV #a #b); (True : IProp GF) }} := by
  wp_start
  have hz : ¬ sint.Z base = 0 := by
    intro h
    apply hb
    word
  repeat' (first | wp_if_destruct | wp_auto | rw [if_neg hz])
  all_goals wp_end

/-- `dateToAbsDays` returns. -/
theorem wp_time_dateToAbsDays (year month day : w64) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.time }}
      (App (App (App (Val (@! time.dateToAbsDays)) (Val #year)) (Val #month)) (Val #day))
    {{ (d : w64), RET #d; (True : IProp GF) }} := by
  wp_start
  repeat' (first | wp_if_destruct | wp_auto)
  all_goals wp_end

/-- `get` of `&utcLoc` is `&utcLoc`: it is not nil, and it is not `&localLoc`, so nothing is loaded. -/
theorem wp_time_get_utc :
    {{ isPkgInit (PROP := IProp GF) pkg_id.time }}
      (App (Val (globalAddr time.utcLoc @!! go.GoType.PointerType time.Location.ty @!! go!"get")) (Val #()))
    {{ RET #(globalAddr time.utcLoc); (True : IProp GF) }} := by
  wp_start
  ihave ⟨_, ⟨%u, #Hu, _⟩, %hne⟩ := time.isPkgInit_UTC $$ Hpkg
  icases typedPointsto_not_null (globalAddr time.utcLoc) u DFrac.discard $$ Hu with %hnn
  repeat' (first | wp_if_destruct | wp_auto)
  all_goals first
    | wp_end
    | (exfalso; simp_all)

/-- `lookup` in `utcLoc` answers with no offset, as `utcLoc` has no zone. -/
theorem wp_time_lookup_utc (sec : w64) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.time }}
      (App (Val (globalAddr time.utcLoc @!! go.GoType.PointerType time.Location.ty @!! go!"lookup")) (Val #sec))
    {{ (name : GoString) (start stop : w64) (dst : Bool),
        RET (PairV (PairV (PairV (PairV #name #(W64 0)) #start) #stop) #dst); (True : IProp GF) }} := by
  wp_start
  ihave ⟨_, ⟨%u, #Hu, %hz⟩, _⟩ := time.isPkgInit_UTC $$ Hpkg
  wp_auto
  wp_apply wp_time_get_utc
  ihave Hf := typedPointsto_split (globalAddr time.utcLoc) u DFrac.discard $$ Hu
  simp only [typedPointstoDef]
  icases Hf with ⟨_, #Hzone, _⟩
  repeat' (first | wp_if_destruct | wp_auto)
  all_goals first
    | wp_end
    | (exfalso; simp_all)

/-- `Date` in `UTC` returns some time. Go's `Date` panics for a nil location, and `UTC` is not nil. -/
theorem wp_time_Date_utc (year month day hour min sec nsec : w64) :
    {{ isPkgInit (PROP := IProp GF) pkg_id.time }}
      (App (App (App (App (App (App (App (App (Val (@! time.Date)) (Val #year)) (Val #month)) (Val #day))
        (Val #hour)) (Val #min)) (Val #sec)) (Val #nsec)) (Val #(globalAddr time.utcLoc)))
    {{ (t : time.Time), RET #t; (True : IProp GF) }} := by
  wp_start
  ihave ⟨_, ⟨%u, #Hu, _⟩, _⟩ := time.isPkgInit_UTC $$ Hpkg
  icases typedPointsto_not_null (globalAddr time.utcLoc) u DFrac.discard $$ Hu with %hnn
  wp_auto
  wp_if_destruct
  · -- the location is nil: `Date` would panic here
    exfalso
    first
      | exact hnn Hif
      | simp_all
  wp_apply (wp_time_norm _ _ _ (by decide)) as %y1 %m1 -
  try wp_auto
  wp_apply (wp_time_norm _ _ _ (by decide)) as %s2 %n2 -
  try wp_auto
  wp_apply (wp_time_norm _ _ _ (by decide)) as %m3 %s3 -
  try wp_auto
  wp_apply (wp_time_norm _ _ _ (by decide)) as %h4 %m4 -
  try wp_auto
  wp_apply (wp_time_norm _ _ _ (by decide)) as %d5 %h5 -
  try wp_auto
  wp_apply wp_time_dateToAbsDays as %abs -
  try wp_auto
  wp_apply wp_time_lookup_utc as %name %start %stop %dst -
  repeat (first | wp_auto | wp_if_destruct)
  wp_apply time.wp_unixTime as %t -
  try wp_auto
  wp_apply time.Time.wp_setLoc $$ [$t] as %t2 t
  try wp_auto
  wp_end

end date

end Perennial.CipherBridge

