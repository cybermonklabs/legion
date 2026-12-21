import Cores.Close.Doors
import Cores.Close.Faults.RuleFaults

/-!
# MergeCloses: the merge writes done itself

The prior doors: the merge's own row out of merging (`table.go:185`, guarded by `closeWaitsNot`,
which `engine_transition.go:74-81` reads at the merge) and, in a tree that lingers, the merge's done
branch (`pullrequest.go:1570-1596`) write done at the merge where the wait read then is done,
beside the judge. `refutes` and `refutes_lingering` show that `DoorsSound` does not hold of either:
on facts whose wait is done (`RuleFaults.clean`), the merge writes done, and not as the close on its
checks. `control`: the engine's decision of each merge enters verifying and writes no done.
-/

namespace Close.Faults.MergeCloses

open Close Close.Doors Close.Faults.RuleFaults

/-- The decision with the merge's own row, in a tree that does not linger. -/
def decide : Door → Action
  | .merge false => .closeAtMerge
  | d => Doors.decide d

/-- The decision with the lingering tree's done branch of the merge. -/
def decideLingering : Door → Action
  | .merge true => .closeAtMerge
  | d => Doors.decide d

theorem refutes : ¬ DoorsSound decide := by
  intro h
  have := h (.merge false) clean .atMerge (by simp [decide, writesDone, clean_done])
  simp at this

theorem refutes_lingering : ¬ DoorsSound decideLingering := by
  intro h
  have := h (.merge true) clean .atMerge (by simp [decideLingering, writesDone, clean_done])
  simp at this

theorem control : writesDone (Doors.decide (.merge false)) clean = none ∧
    writesDone (Doors.decide (.merge true)) clean = none := by decide

/-- info: 'Close.Faults.MergeCloses.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.MergeCloses.refutes_lingering' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_lingering
/-- info: 'Close.Faults.MergeCloses.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.MergeCloses
