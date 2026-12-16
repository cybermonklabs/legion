import Cores.Workflow.Witnesses.DoneInputs

/-!
# A failure that holds no failed input returns its task

LEGION's decision of 2026-12-16 11:25Z: a failure of a task that implements nothing, at a step that attests inputs,
where no failed input of the run's entry and join attempt is on record (clause 24, `EmptyFailedAttest`), claims nothing
in `returnAttested` and falls to `returnPlace`, as a failure of done inputs does: the step the report names, else the
first implementation step before the failing one, else the failing step itself, which runs again. The task implements
nothing, so no step of its line implements and `returnTarget` finds none (`no_implementation_before`); the two places
its failure can go are its own step and the step its report names.

The fixtures are those of `Witnesses/DoneInputs` with the evidence of each failed input from attempt 2 of the
attester's join, a later attempt than the failing run's, so `putAttestation` keeps it and the failure records no
failed input. Each report's read holds the inputs at their heads, so the attester's join is current and the step's
settle does not rejoin it.

- `own_step_runs_again`: the integration task `t`, whose one step is its tester, fails naming `a` and `c`, both done.
  Its step runs again: a start is owed at place 1, the failed run ends returning there, and `t`'s pass rises to 1.
- `named_step_entered`: task `b`, a planner then a tester, fails at its tester naming `a` and the planner's step 1 as
  the place to return to. `b` is entered at place 1, its planner owed, and the failed run ends returning there.
-/

namespace Workflow.Witnesses.NoFailedInputs

open Workflow Workflow.Witnesses.DoneInputs

/-- The pass of `input` by `attester` at `position`, from attempt 2 of the attester's join, read at `readHead`. -/
def laterPass (input attester : String) (position : Int64) (head readHead : String) : Attestation :=
  { (default : Attestation) with
    task := input, attester, position, entry := 1, attempt := 2,
    verdict := VerdictPass, sourceHead := head, readHead }

/-- W2's state, both inputs done, with the later evidence of each. -/
def integration : State :=
  { integrationOverDone TaskDone with evidence := [laterPass "a" "t" 1 "a1" "t1", laterPass "c" "t" 1 "c1" "t1"] }

/-- After `t`'s failure. -/
def integrationOut : State × List Effect := step integration tEvent

/-- `t`'s failure is clause 24's case, and its step runs again. -/
theorem own_step_runs_again :
    Valid integration tReport ∧ integration.attests = true ∧ ¬ LateReviewed integration tReport ∧
    FailedAttest integration 200 tReport ∧ EmptyFailedAttest integration 200 tReport ∧
    (taskIn integrationOut.1 "t").«at» = 1 ∧ (taskIn integrationOut.1 "t").state = TaskRunning ∧
    (taskIn integrationOut.1 "t").wait = "" ∧ (taskIn integrationOut.1 "t").pass = 1 ∧
    owedAt integrationOut.2 "t" 1 = (true, true) ∧
    integrationOut.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (integrationOut.2.getD 3 default).step.result = ResultFailed := by
  decide +kernel

/-- W1's state with the later evidence of `a`. -/
def planned : State := { w1 with evidence := [laterPass "a" "b" 2 "a1" "b1"] }

/-- `b`'s tester fails naming `a` and the planner's step 1. -/
def namedReport : Report := { w1Report with returnTo := 1 }

def plannedOut : State × List Effect := step planned (NewReport 200 namedReport)

/-- `b`'s failure is clause 24's case, and `b` is entered at the step its report names. -/
theorem named_step_entered :
    Valid planned namedReport ∧ planned.attests = true ∧ ¬ LateReviewed planned namedReport ∧
    FailedAttest planned 200 namedReport ∧ EmptyFailedAttest planned 200 namedReport ∧
    (taskIn plannedOut.1 "b").«at» = 1 ∧ (taskIn plannedOut.1 "b").state = TaskRunning ∧
    (taskIn plannedOut.1 "b").pass = 1 ∧ owedAt plannedOut.2 "b" 1 = (true, true) ∧
    ((plannedOut.2.find? (·.kind == EffectOweTask)).map (·.owe.role)) = some Planner := by
  decide +kernel

/-- Neither task implements, so no implementation step stands before either failing step: `returnTarget` finds none. -/
theorem no_implementation_before :
    implements (taskIn integration "t") = false ∧ returnTarget (taskIn integration "t") = 0 ∧
    implements (taskIn planned "b") = false ∧ returnTarget (taskIn planned "b") = 0 := by
  decide +kernel

/-- info: 'Workflow.Witnesses.NoFailedInputs.own_step_runs_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_step_runs_again
/-- info: 'Workflow.Witnesses.NoFailedInputs.named_step_entered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms named_step_entered
/-- info: 'Workflow.Witnesses.NoFailedInputs.no_implementation_before' depends on axioms: [propext] -/
#guard_msgs in #print axioms no_implementation_before

end Workflow.Witnesses.NoFailedInputs
