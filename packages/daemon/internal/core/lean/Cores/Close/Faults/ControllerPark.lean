import Cores.Close.Doors

/-!
# ControllerPark: the controller's backlog or icebox ends the wait

The prior door (`issueStatus`, `api/issues.go:47-60`): the controller session's `set_status` writes
todo, backlog or icebox in Dispatch as its own write, and the engine takes a backlog or icebox on a
merged issue as a move out of the workflow: the issue leaves at done with its close wait dropped.
`refutes` shows that `DoorsSound` does not hold of it: the controller's icebox writes done while
the close waits. `control`: the engine's decision of the same door on the same facts writes no
done.
-/

namespace Close.Faults.ControllerPark

open Close Close.Doors

/-- The decision with the prior door: the controller's backlog or icebox ends the wait, and its todo
is a request. -/
def decide : Door → Action
  | .status .controller s =>
    if s == "backlog" || s == "icebox" then .personsClose else if s == "todo" then .request else Doors.decide (.status .controller s)
  | d => Doors.decide d

/-- A merged issue whose close waits: it has no read of its checks yet. -/
def waits : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1, [], false, [], false,
    0, "", [], []⟩

def door : Door := .status .controller "icebox"

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h door waits .personsClose rfl
  simp [door] at this

theorem control : writesDone (Doors.decide door) waits = none := by decide

/-- info: 'Close.Faults.ControllerPark.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ControllerPark.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ControllerPark
