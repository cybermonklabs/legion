import Cores.Workflow.LackingRules

/-!
# HeldWithoutWait: a task the verifying guard holds, with no wait recorded

LEGION's rule (INFRA-3570): while a task verifies, nothing re-attests or returns an input; the next change does it. Its
ruling (a): a task the guard holds records why it waits (`verifying`), passed or waiting for its attestation, so its
next move, the end of that verifying, is read from the task. The plants hold without recording a wait: `noWaitPass`,
the settle's last pass that changes nothing while a task verifies, and `noWaitRejoin`, the rejoin that changes nothing
while a task verifies.

`refutes_pass` reads `HeldRecorded` on #9982's state with `c`'s pull request open, the read of `head-c` lacking `a`,
while the merge `m` verifies: the copy's pass leaves `c` passed and waiting for the verifying; the plant leaves `c`
passed and waiting for nothing. `refutes_rejoin` reads `RejoinRecordsHold` on a reviewer `r` that runs and waits for its
attestation while `m` verifies: the copy's rejoin leaves `r` running and waiting for the verifying; the plant leaves it
waiting for its attestation. `control_pass` and `control_rejoin` state both outputs.
-/

namespace Workflow.Faults.HeldWithoutWait

open Workflow Workflow.LackingRules Workflow.Rows Workflow.Witnesses.OwnHeadRead

/-- The settle's last pass that holds without recording a wait: while a task verifies it changes nothing. -/
def noWaitPass (st : Stepping) : Stepping := if aTaskVerifies st.s.tasks = true then st else returnLacking st

/-- The rejoin that holds without recording a wait: while a task verifies it changes nothing. -/
def noWaitRejoin (x : Stepping) (n : Nat) : Stepping :=
  if aTaskVerifies x.s.tasks = true then x else rejoinAttester x n

/-- `m`: the issue's merge, verifying. -/
def mTask : Task :=
  { (default : Task) with id := "m", line := [implStep], «at» := 1, state := TaskVerifying, needs := ["c"] }

/-- #9982's state with `c`'s pull request open, the read of `head-c` lacking `a`, while `m` verifies. -/
def passedCase : Stepping :=
  { s := { withC lacking PullRequestOpen with tasks := (withC lacking PullRequestOpen).tasks ++ [mTask] },
    effects := [], «at» := 100 }

theorem passedCase_contract : Contract passedCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: `c` is in the return's case while `m` verifies; the copy's pass leaves it passed and waiting for the
verifying, the plant leaves it waiting for nothing. -/
theorem control_pass :
    aTaskVerifies passedCase.s.tasks = true ∧
    returnsLacking passedCase.s (passedCase.s.tasks.getD 1 default) = true ∧
    ((returnLacking passedCase).s.tasks.getD 1 default).state = TaskPassed ∧
    ((returnLacking passedCase).s.tasks.getD 1 default).wait = WaitVerifying ∧
    ((noWaitPass passedCase).s.tasks.getD 1 default).wait = "" := by
  decide +kernel

/-- `returnLacking_holds` refuses the plant: `c` is in the return's case while `m` verifies, and the plant records no
wait. -/
theorem refutes_pass : ¬ HeldRecorded noWaitPass := by
  intro h
  obtain ⟨hv, hr, -, -, hw⟩ := control_pass
  have hk := h passedCase passedCase_contract hv 1 (by decide) hr
  have := congrArg Task.wait hk
  rw [hw] at this
  exact absurd this (by decide +kernel)

/-- A reviewer's step, which attests. -/
def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }

/-- `r` reviews, and waits for its attestation at its step. -/
def rTask : Task :=
  { (default : Task) with id := "r", line := [reviewStep], «at» := 1, state := TaskRunning, wait := WaitAttestation }

/-- `r` waits for its attestation while `m` verifies. -/
def runningCase : Stepping :=
  { s := { (default : State) with attests := true, tasks := [rTask, mTask] }, effects := [], «at» := 100 }

/-- The control: `r` implements nothing and has its step to go back to, while `m` verifies; the copy's rejoin leaves it
running and waiting for the verifying, the plant leaves it waiting for its attestation. -/
theorem control_rejoin :
    aTaskVerifies runningCase.s.tasks = true ∧ implements (runningCase.s.tasks.getD 0 default) = false ∧
    (stepAt (runningCase.s.tasks.getD 0 default) (firstAttesting (runningCase.s.tasks.getD 0 default))).2 = true ∧
    ((rejoinAttester runningCase 0).s.tasks.getD 0 default).state = TaskRunning ∧
    ((rejoinAttester runningCase 0).s.tasks.getD 0 default).wait = WaitVerifying ∧
    ((noWaitRejoin runningCase 0).s.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-- `rejoinAttester_records` refuses the plant: `r` is held while `m` verifies, and the plant records no wait. -/
theorem refutes_rejoin : ¬ RejoinRecordsHold noWaitRejoin := by
  intro h
  obtain ⟨hv, hi, hok, -, -, hw⟩ := control_rejoin
  have hk := h runningCase 0 (by decide) hv hi hok
  have := congrArg Task.wait hk
  rw [hw] at this
  exact absurd this (by decide +kernel)

/-- info: 'Workflow.Faults.HeldWithoutWait.control_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_pass
/-- info: 'Workflow.Faults.HeldWithoutWait.refutes_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_pass
/-- info: 'Workflow.Faults.HeldWithoutWait.control_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_rejoin
/-- info: 'Workflow.Faults.HeldWithoutWait.refutes_rejoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rejoin

end Workflow.Faults.HeldWithoutWait
