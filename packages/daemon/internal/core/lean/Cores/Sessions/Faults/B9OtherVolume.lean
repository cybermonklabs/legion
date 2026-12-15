import Cores.Sessions.Faults.Common

/-!
# Planted fault B9: a good save of one volume releases another

The rule of LEGION's 4b10405e: `recapture` read "a good save covered the work" from the operation's
phase alone, so once a park saved the pod's volume `v` and releases it, a release result that finds
only another volume `w`, which no save covered, releases `w`. `stepB9` is the copy's step with that
`recapture`. The sequence refutes `kept_volume_kept`; the unchanged step, whose cover is the target's
volume alone, keeps `w` on the same sequence.
-/

namespace Sessions.Faults.B9OtherVolume

/-- `recapture` whose cover is any good save: past stopping, a volume no pod holds is released. -/
def recaptureOld (c : Ctx) (k : String) (t : Target) : Ctx :=
  let unsaved := ((c.s.issue? k).map fun is => beforeStopping is.op.phase).getD false
  let c := c.movedTo k t
  if t.pod != "" then c.modOp k fun o => { o with phase := PhaseDraining }
  else if t.volume != "" && unsaved then
    ((c.failedTry k).tellSave k "no live pod holds its volume").modOp k fun o => { o with phase := PhaseDraining }
  else
    let c := (c.modOp k fun o => { o with target := t, phase := PhaseReleasing }).emitPhase k
    if unsaved then c.tellUnsaved k "its pod and volume went before a save" else c

def stepB9 : StepFn := stepWith (applyRecapture recaptureOld)

/-- The park's save of `p` with volume `v` (effect 1) is good; it stops nothing and releases `p`. -/
def savedV : Event := { kind := EventSaved, «at» := 4, saved := { effect := 1, ok := true, manifest := [{ copy := "c1" }] } }

/-- The release of `p` (effect 2) finds no pod, only volume `w`. -/
def otherVolume : Event :=
  { kind := EventReleased, «at» := 5, released := { effect := 2, outcome := ReleaseMoved, live := { volume := "w" } } }

theorem refutes : ¬ KeptVolumeKept stepB9 := by
  intro h
  have h1 := h.2 lf _ otherVolume (reach_of_events stepB9 lf (keptPrefix ++ [savedV]))
  revert h1
  decide +kernel

/-- The unchanged step keeps `w`: no release, the owner told `save:`, the park draining again. -/
theorem valid : KeptVolumeKeptStep (runState step lf {} (keptPrefix ++ [savedV])) otherVolume
    (step lf (runState step lf {} (keptPrefix ++ [savedV])) otherVolume) ∧
    ((step lf (runState step lf {} (keptPrefix ++ [savedV])) otherVolume).2.filter
      (·.kind == EffectReleasePod)).length = 0 := by
  decide +kernel

/-- info: 'Sessions.Faults.B9OtherVolume.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Sessions.Faults.B9OtherVolume.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.B9OtherVolume
