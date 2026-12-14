import Cores.Sessions.Faults.Common

/-!
# Defect B9: a good save of one volume releases another

The copy of LEGION's step (4b10405e) itself, not a planted fault. `recapture` reads "a good save
covered the work" from the operation's phase alone, so once the park saved the pod's volume `v` and
releases it, a release result that finds another volume `w`, which no save covered, releases `w`.
The sequence refutes `kept_volume_kept` on `step`; Go's `TestGoodSaveOfOneVolumeReleasesNoOtherVolume`
fails on the same events.
-/

namespace Sessions.Faults.B9OtherVolume

/-- The park's save of `p` with volume `v` (effect 1) is good; it stops nothing and releases `p`. -/
def savedV : Event := { kind := EventSaved, «at» := 4, saved := { effect := 1, ok := true, manifest := [{ copy := "c1" }] } }

/-- The release of `p` (effect 2) finds no pod, only volume `w`. -/
def otherVolume : Event :=
  { kind := EventReleased, «at» := 5, released := { effect := 2, outcome := ReleaseMoved, live := { volume := "w" } } }

theorem releases_w : ((step lf (runState step lf {} (keptPrefix ++ [savedV])) otherVolume).2.filter
    (·.kind == EffectReleasePod)).map (·.podWork.target) = [{ volume := "w" }] := by
  decide +kernel

theorem refutes : ¬ KeptVolumeKept step := by
  intro h
  have h1 := h lf _ otherVolume (reach_of_events step lf (keptPrefix ++ [savedV]))
  revert h1
  decide +kernel

/-- info: 'Sessions.Faults.B9OtherVolume.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Sessions.Faults.B9OtherVolume
