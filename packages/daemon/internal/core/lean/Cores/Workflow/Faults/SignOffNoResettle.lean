import Cores.Workflow.SignOffRules

/-!
# A planted fault: the sign-off pass without its re-settle (INFRA-6532 S4)

The rule `SignOffRules.SignOffsSettled` states the pass as its loop, then, on a plan that attests where the loop moved
a task, the attestation settle again of each task the loop moved (Go's `settleSignOffs`,
`core/workflow/settle.go`). `noResettle` is the loop alone: the pass as the rule read it before the core took the
owner's sign-off on every plan.

The state `signedMerge`: `u` implements and is done at its passed head `h1`; `t` implements nothing (a review, then
the owner's acceptance), needs `u`, and its joined head is `h1`, which is what makes its join current. `t` stands
signed off at its acceptance, its reviewer's row approved at `h2`. The sign-off moves `t` on and records `h2` as its
joined head, so its join is no longer current, and the re-settle joins it again (`wait = WaitJoin`). `noResettle`
leaves it passed, with no join asked, so the two differ and the rule refutes the plant (`refutes_of_differs`).
`copy_meets` is the control: the copy's pass meets the rule at every stepping whose tasks' ids are distinct.
-/

namespace Workflow.Faults.SignOffNoResettle

open SignOffRules

/-- The pass without its re-settle: its loop alone. -/
def noResettle (st : Stepping) : Stepping := signOffLoop st

/-- `u` implements, done at its passed head `h1`. -/
def uDone : Task := { (default : Task) with
  id := "u", line := [fixStep Implementing Implementer "i" true], «at» := 1, state := TaskDone, passedHead := "h1" }

/-- `t` implements nothing (a review, then the owner's acceptance), needs `u`, joined at `h1`, and stands at its
acceptance with no wait. -/
def tSigned : Task := { (default : Task) with
  id := "t", line := [fixStep Reviewing Reviewer "r", fixStep Accepting Architect ownerClaim false true], «at» := 2,
  state := TaskRunning, needs := ["u"], joinedHead := "h1" }

/-- `t`'s reviewer approved at `h2`. -/
def approvedRow : Row := { (default : Row) with
  task := "t", place := 1, role := Reviewer, claim := "r", commit := "h2", completed := 150,
  decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" } }

/-- The owner's sign-off of `t`'s acceptance, as the loader presents it. -/
def signedRow : Row := { (default : Row) with task := "t", place := 2, role := Architect, completed := 200 }

/-- A plan that attests, with `u` done and `t` signed off at its acceptance. -/
def signedMerge : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 1, owner := ownerClaim, attests := true,
      tasks := [uDone, tSigned], rows := [approvedRow, signedRow], runningAgentsKnown := true },
    effects := [], «at» := 300 }

/-- The re-settle joins `t` again, where the loop alone leaves it passed. -/
theorem differs :
    ((settleSignOffs signedMerge).s.tasks.getD 1 default).wait = WaitJoin ∧
    ((noResettle signedMerge).s.tasks.getD 1 default).state = TaskPassed ∧
    ((noResettle signedMerge).s.tasks.getD 1 default).wait = "" ∧
    (noResettle signedMerge).s ≠ (settleSignOffs signedMerge).s := by
  decide +kernel

theorem refutes : ¬ SignOffsFor noResettle :=
  refutes_of_differs signedMerge (by decide) (fun h => differs.2.2.2 (by rw [h]))

/-- The control: the copy's pass meets the rule. -/
theorem copy_meets : SignOffsFor settleSignOffs := signOffsFor_copy

/--
info: 'Workflow.Faults.SignOffNoResettle.differs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms differs
/--
info: 'Workflow.Faults.SignOffNoResettle.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.SignOffNoResettle.copy_meets' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_meets

end Workflow.Faults.SignOffNoResettle
