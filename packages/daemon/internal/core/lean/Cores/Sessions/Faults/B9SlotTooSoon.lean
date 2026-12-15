import Cores.Sessions.Faults.Common

/-!
# Planted fault B9: a slot returned while the volume is kept

`stepB9` is the copy's step with a `recapture` that, when it keeps a volume no good save covers,
gives the park's allocation back at once, as a release would. The save of the parked issue's pod
finds only its volume: the sequence refutes `kept_volume_kept`, and the unchanged step keeps it on the
same sequence.
-/

namespace Sessions.Faults.B9SlotTooSoon

/-- `recapture`, then the allocation of a park that keeps its volume given back. -/
def recaptureSlot (c : Ctx) (k : String) (t : Target) : Ctx :=
  let c := c.recapture k t
  match c.s.issue? k with
  | some is =>
    if keepsVolume is && is.op.admission != 0 then
      (c.emit_ { kind := EffectReturnSlot, returnSlot := { issue := k, admission := is.op.admission } }).modOp k
        fun o => { o with admission := 0 }
    else c
  | none => c

def stepB9 : StepFn := stepWith (applyRecapture recaptureSlot)

/-- The park's save (effect 1) finds no pod, only the volume `v`. -/
def movedToVolume : Event := { kind := EventSaved, «at» := 4, saved := { effect := 1, moved := true, live := { volume := "v" } } }

theorem refutes : ¬ KeptVolumeKept stepB9 := by
  intro h
  have h1 := h.2 lf _ movedToVolume (reach_of_events stepB9 lf keptPrefix)
  revert h1
  decide +kernel

/-- The unchanged step keeps the park's allocation 7 while it keeps the volume. -/
theorem valid : KeptVolumeKeptStep (runState step lf {} keptPrefix) movedToVolume
    (step lf (runState step lf {} keptPrefix) movedToVolume) := by
  decide +kernel

/-- info: 'Sessions.Faults.B9SlotTooSoon.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Sessions.Faults.B9SlotTooSoon.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.B9SlotTooSoon
