import Cores.Workflow.Proofs

/-!
# A finish that makes a task done that has not passed (INFRA-3570)

The copy's finish (`finishAttested`, Go's `finishAttested`) makes done only a passed task whose attestation is complete,
and skips every other (`Attest.lean`'s finish round). `Workflow.finishAttested_tasks` states it task by task: each task
is as it was, or it passed and the finish made it done with its wait left (`DoneAt`'s second disjunct, which names the
passed state). Clause 14 rests on it: a task the settle leaves waiting for a verifying keeps that wait through the
finish, since a waiting task has not passed.

The plant `finishesRunning` is the copy's finish that also makes each running task done. On `runningCase`, one task
running at its implementation, the plant makes it done, which `DoneAt` refuses: it had not passed (`refutes`).

Controls: the copy meets the statement over every stepping (`control`, `Workflow.finishAttested_tasks`); and on the
same stepping the copy leaves the running task as it was, where the plant makes it done (`copy_keeps`).
-/

namespace Workflow.Faults.FinishDoneUnpassed

open Workflow

/-- `Workflow.finishAttested_tasks`'s statement, read over any finish. -/
def FinishDonesPassed (finish : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, DoneEvery st.s.tasks (finish st).s.tasks

/-- The plant: the copy's finish, then each running task made done with its wait left. -/
def finishesRunning (st : Stepping) : Stepping :=
  { finishAttested st with
    s.tasks := (finishAttested st).s.tasks.map fun t =>
      if t.state = TaskRunning then { t with state := TaskDone, wait := "" } else t }

/-- Task `a`, running at its implementation, place 1. -/
def runTask : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskRunning,
    line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }] }

/-- One running task, on a plan that attests. -/
def runningCase : Stepping :=
  { s := { (default : State) with attests := true, tasks := [runTask] }, effects := [], «at» := 300 }

/-- **The fault**: the plant makes `a` done, which had not passed. -/
theorem refutes : ¬ FinishDonesPassed finishesRunning := by
  intro h
  have h0 := (h runningCase).2.2 0
  revert h0
  unfold DoneAt
  decide +kernel

/-- **The control**: the copy's finish meets the statement over every stepping. -/
theorem control : FinishDonesPassed finishAttested := Workflow.finishAttested_tasks

/-- The control on the same stepping: the copy leaves the running task as it was; the plant makes it done. -/
theorem copy_keeps :
    (finishAttested runningCase).s.tasks = runningCase.s.tasks ∧
      ((finishesRunning runningCase).s.tasks.getD 0 default).state = TaskDone := by
  decide +kernel

/-- info: 'Workflow.Faults.FinishDoneUnpassed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.FinishDoneUnpassed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.FinishDoneUnpassed.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps

end Workflow.Faults.FinishDoneUnpassed
