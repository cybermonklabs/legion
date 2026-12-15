import Cores.Sessions.Faults.Common

/-!
# Planted fault: the late admission answer

The rule before LEGION's fix: `admitted` applies whatever the issue's status, so an answer that
arrives after the move to backlog ends the park, gives back the park's allocation and keeps the new
one, with nothing saved and nobody working. `stepLA` is the copy's step with that `admitted`. The
sequence refutes `slot_holders_justified`; the unchanged step gives the late answer back and keeps
the park on the same sequence.
-/

namespace Sessions.Faults.LateAdmitted

/-- `admitted` with no test of the issue's status. -/
def admittedOld (c : Ctx) (ev : Admitted) : Ctx :=
  match c.s.issue? ev.issue with
  | none => c
  | some is =>
    let k := is.key
    let c := c.modIssue k fun is => { is with admission := ev.admission }
    let op := is.op
    if op.kind != OpPark then c
    else if op.phase == PhaseReleased then (c.modOp k fun o => { o with phase := PhaseRestoring }).emitPhase k
    else if op.phase == PhaseDraining then c.endParkEarly k
    else if op.phase == PhaseFreezing || op.phase == PhaseSaving || op.phase == PhaseThawing ||
        op.phase == PhaseReleasing then
      let (c, settled) := if op.effect == 0 then (c, true) else c.cancel op.effect
      if settled then (c.modOp k fun o => { o with effect := 0 }).endParkEarly k
      else c.modOp k fun o => { o with back := true }
    else if op.phase == PhaseStopping then c.modOp k fun o => { o with back := true }
    else c

def stepLA : StepFn := stepWith fun c e => if e.kind == EventAdmitted then admittedOld c e.admitted else c.apply e

def prefix_ : List Event := [issueIn 1 "I" Workflow 1, admit 2 "I" 7, issueIn 3 "I" Backlog 1]

def late : Event := admit 4 "I" 8

theorem refutes : ¬ SlotHoldersJustified stepLA := by
  intro h
  have h1 := (h.2 lf _ late (reach_of_events stepLA lf prefix_)).1
  revert h1
  decide +kernel

/-- The unchanged step on the same sequence: the backlog issue keeps only its park's allocation, and
the late allocation 8 is given back. -/
theorem valid : ((step lf (runState step lf {} prefix_) late).1.issues.all fun i =>
    i.status != Backlog || backlogSlotJustified i) = true ∧
    ((step lf (runState step lf {} prefix_) late).2.filter (·.kind == EffectReturnSlot)).map (·.returnSlot) =
      [{ issue := "I", admission := 8 }] := by
  decide +kernel

/-- info: 'Sessions.Faults.LateAdmitted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

/-- info: 'Sessions.Faults.LateAdmitted.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Sessions.Faults.LateAdmitted
