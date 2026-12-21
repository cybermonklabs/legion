import Cores.Workflow.SignOffRules

/-!
# Planted fault: today's core, which ignores the sign-off of a plan that does not attest

`ignored` is the sign-off pass of today's workflow core: it moves nothing, so the owner's sign-off on a plan that does
not attest waits for the engine's `signOff` (`workflow/engine.go:3764-3851`). `differs`: on `signedAt` the copy moves
task `a` on to its retro (place 4) and `ignored` leaves it at its acceptance (place 3). `refutes`: `ignored` does not
meet the rule (`SignOffRules.SignOffsFor`): the rule fixes the pass's output (`signOffs_is_the_copy`), and the two
differ at `signedAt`. `copy_meets` is the control: the copy meets the same statement.
-/

namespace Workflow.Faults.SignOffIgnored

open SignOffRules

/-- Today's pass: the core ignores the sign-off of a plan that does not attest. -/
def ignored (st : Stepping) : Stepping := st

theorem differs :
    ((settleSignOffs signedAt).s.tasks.getD 0 default).«at» = 4 ∧
    ((ignored signedAt).s.tasks.getD 0 default).«at» = 3 ∧ (ignored signedAt).s ≠ (settleSignOffs signedAt).s := by
  decide +kernel

theorem refutes : ¬ SignOffsFor ignored :=
  refutes_of_differs signedAt (by decide) fun h => differs.2.2 (congrArg Stepping.s h)

theorem copy_meets : SignOffsFor settleSignOffs := signOffsFor_copy

/-- info: 'Workflow.Faults.SignOffIgnored.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.SignOffIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SignOffIgnored.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.SignOffIgnored
