import Cores.Close.Doors

/-!
# ArchitectsPark: the owning architect's backlog or icebox on a merged child stands

The prior door (`owningArchitectsMove`, `engine_dispatch.go:461-466`): the owning architect's done on
a merged child is set back and its close judged, but its backlog, icebox or triage stands as the
architect's move, and the child leaves the workflow at done with its close wait dropped. `refutes`
shows that `DoorsSound` does not hold of it: the architect's backlog writes done while the child's
close waits. `control`: the engine's decision of the same door on the same facts writes no done.
-/

namespace Close.Faults.ArchitectsPark

open Close Close.Doors

/-- The decision with the prior door: a move of the owning architect out of the workflow, but done,
is taken as a move that ends the wait. -/
def decide : Door → Action
  | .status .owningArchitect s =>
    if s == "done" then .setBackAndJudge else if outOfWorkflow s then .personsClose else .setBack
  | d => Doors.decide d

/-- A merged child whose close waits: it has no read of its checks yet. -/
def waits : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1, [], false, [], false,
    0, "", [], [], default⟩

def door : Door := .status .owningArchitect "backlog"

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h door waits .personsClose rfl
  simp [door] at this

theorem control : writesDone (Doors.decide door) waits = none := by decide

/-- info: 'Close.Faults.ArchitectsPark.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ArchitectsPark.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ArchitectsPark
