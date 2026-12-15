import Cores.Sessions.Faults.Common

/-!
# Planted fault B9: a kept volume released before a good save

The rule before B9: a fenced result that finds no pod releases what it found, a volume included,
and tells the owner its work went unsaved. `stepB9` is the copy's step with that `recapture` for a
`saved` result. The save of the parked issue's pod finds only its volume: the sequence refutes
`kept_volume_kept`, and the unchanged step keeps it on the same sequence.
-/

namespace Sessions.Faults.B9EarlyRelease

/-- `recapture` with no kept volume: a volume no pod holds is released like an empty target. -/
def recaptureOld (c : Ctx) (k : String) (t : Target) : Ctx :=
  let unsaved := ((c.s.issue? k).map fun is => beforeStopping is.op.phase).getD false
  let c := c.movedTo k t
  if t.pod != "" then c.modOp k fun o => { o with phase := PhaseDraining }
  else
    let c := (c.modOp k fun o => { o with target := t, phase := PhaseReleasing }).emitPhase k
    if unsaved then c.tellUnsaved k "its pod and volume went before a save" else c

def stepB9 : StepFn := stepWith (applyRecapture recaptureOld)

/-- The park's save (effect 1) finds no pod, only the volume `v`. -/
def movedToVolume : Event := { kind := EventSaved, «at» := 4, saved := { effect := 1, moved := true, live := { volume := "v" } } }

theorem refutes : ¬ KeptVolumeKept stepB9 := by
  intro h
  have h1 := h.2 lf _ movedToVolume (reach_of_events stepB9 lf keptPrefix)
  revert h1
  decide +kernel

/-- The unchanged step keeps the volume: no release, the owner told `save:`, the park draining again. -/
theorem valid : KeptVolumeKeptStep (runState step lf {} keptPrefix) movedToVolume
    (step lf (runState step lf {} keptPrefix) movedToVolume) := by
  decide +kernel

/-- info: 'Sessions.Faults.B9EarlyRelease.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Sessions.Faults.B9EarlyRelease.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.B9EarlyRelease
