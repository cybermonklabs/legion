import Cores.Close.Doors

/-!
# OutsideSessionPerson: a session outside the tree is taken for a person

The prior door (`sessionStatusWrite`, `engine_dispatch.go:413`): whether a session that holds no
claim of the tree writes on a running tree is asked of the issue itself (`record.TreeRunning`),
which answers false for every child, so the session's status on a merged child is taken as a
person's move: its done is recorded as a person's close and the child leaves the workflow at done.
`refutes` shows that `DoorsSound` does not hold of it: that session's done writes done while the
child's close waits. `control`: the engine's decision of the same door on the same facts writes no
done.
-/

namespace Close.Faults.OutsideSessionPerson

open Close Close.Doors

/-- The decision with the prior door: a session outside the tree decides as a person. -/
def decide : Door → Action
  | .status .outsideSession s => Doors.decide (.status .person s)
  | d => Doors.decide d

/-- A merged child whose close waits: it has no read of its checks yet. -/
def waits : Rules.Facts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, 0, [], [], [], none, 1, [], false, [], false,
    0, "", [], [], default⟩

def door : Door := .status .outsideSession "done"

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h door waits .personsClose rfl
  simp [door] at this

theorem control : writesDone (Doors.decide door) waits = none := by decide

/-- info: 'Close.Faults.OutsideSessionPerson.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.OutsideSessionPerson.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.OutsideSessionPerson
