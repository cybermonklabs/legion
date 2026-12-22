import Cores.ProgressLine.Workflow.ProgressKeptAll

namespace ProgressLine
open _root_.Workflow

/-!
# A headless pass leaves a dependent attester waiting

A planner can complete a task that implements nothing and has no pull request of its own without naming a commit. The
copy passes that task at the empty head. A dependent attester cannot join it, while `Progressing` counts the passed
task's own read as a move even though a read of the empty head can never stand. `Close.StatedExcluded.headsUnrecorded`
excludes this result.

The fixture has a done implementation `u`, a planner task `p` that needs `u`, and a passed attester `w` that needs `p`.
The control reports a nonempty commit and shows that `w` waits for its join.
-/

namespace Workflow.Witnesses.HeadsUnrecordedStall

open Workflow Workflow.Progress Workflow.Progress.Heads
open Workflow.Progress.Close (HeadsRecorded OpenAttesting)

instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-- An uncovered finished attester is absent if every uncovered attester distinct from an open one is unfinished. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, Close.OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ Close.FinishedAttesterUncovered s := by sorry

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-8/impl", implements := true }
def planStep : LineStep :=
  { (default : LineStep) with phase := Planning, role := Planner, claim := "LEG-8/planner" }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-8/tester", attests := true }

/-- `u` implements and is done at `u1`. -/
def taskU : Task :=
  { (default : Task) with
    id := "u", line := [implStep], «at» := 1, state := TaskDone, passedHead := "u1", joinedHead := "u1",
    joinedInputs := [{ key := "head:u", head := "u1" }] }

/-- `p` implements nothing, needs `u`, joined at `u1`, has no pull request of its own, and runs its planner step. -/
def taskP : Task :=
  { (default : Task) with
    id := "p", line := [planStep], «at» := 1, state := TaskRunning, needs := ["u"], joinedHead := "u1",
    joinedInputs := [{ key := "u", head := "u1" }], joinAttempt := 1 }

/-- `w` tests, needs `p`, and passed at `w1`. -/
def taskW : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskPassed, needs := ["p"], passedHead := "w1",
    joinedHead := "w1" }

def runP : Run :=
  { (default : Run) with task := "p", place := 1, role := Planner, claim := "LEG-8/planner", entry := 1, given := true }

/-- The plan attests; the planner's run of `p`'s step is open. -/
def before : State :=
  { (default : State) with
    issue := "LEG-8", tree := "LEG-8", generation := 2, owner := "LEG-8/architect", attests := true,
    tasks := [taskU, taskP, taskW], runningAgentsKnown := true, runs := [runP],
    openRuns := [{ (default : OpenRun) with
                   generation := 2, task := "p", place := 1, role := Planner, claim := "LEG-8/planner", entry := 1 }] }

/-- The planner completes `p`'s step, naming `commit`. -/
def planReport (commit : String) : Report :=
  { (default : Report) with
    key := "p-plan:" ++ commit, claim := "LEG-8/planner", role := Planner, task := "p", generation := 2, serving := 2,
    entry := 1, commit, summary := "planned", body := "{\"plan\":\"done\"}",
    record := "rec-p", version := 1, session := "s-planner" }

/-- The fact: the planner's completion, then the close at time 6 with no engine acts. -/
def fact (commit : String) : List Act := [.event (NewReport 5 (planReport commit))]

def result (commit : String) : State := factOf step before (fact commit) 6 [] []

/-- The plan's needs: `w` above `p` above `u`. -/
def rank (x : String) : Nat := if x = "w" then 2 else if x = "p" then 1 else 0

theorem before_inv : Inv before := by sorry

theorem before_keptAll : KeptAll before := by sorry

/-- The fact meets its contract for the empty and nonempty reports. -/
theorem fact_ok (commit : String) (h : commit = "" ∨ commit = "p1") :
    FactActs step 6 [] [] before [] (fact commit) := by sorry

/-- The headless report meets the extended report contracts. -/
theorem fact_okN : FactActsN step 6 [] [] before [] (fact "") := by sorry

/-- The headless fact meets the loader and event contracts. -/
theorem fact_loads : FactLoads step before (fact "") 6 [] [] := by sorry

/-- `p` and `w` in the result of the headless completion. -/
def resP : Task := (result "").tasks.getD 1 default
def resW : Task := (result "").tasks.getD 2 default

theorem tasks_p : ∀ t ∈ (result "").tasks, t.id = "p" → t = resP := by sorry

theorem tasks_w : ∀ t ∈ (result "").tasks, t.id = "w" → t = resW := by sorry

/-- `p` is passed, its read is due, and it waits only on `w`. -/
theorem p_facts : resP.state = TaskPassed ∧ ¬ Unstarted resP ∧ ReadDue (result "") resP ∧
    ∀ u ∈ (result "").tasks, WaitsForCases (result "") resP u → u.id = "w" := by sorry

/-- `w` is passed, its read is not due, and it waits only on `p`. -/
theorem w_facts : resW.state = TaskPassed ∧ ¬ Unstarted resW ∧ ¬ ReadDue (result "") resW ∧
    ∀ u ∈ (result "").tasks, WaitsForCases (result "") resW u → u.id = "p" := by sorry

/-- `p` and `w` are passed, not unstarted, and each waits only on the other. -/
theorem pw_facts : ∀ t ∈ (result "").tasks, t.id = "p" ∨ t.id = "w" →
    t.state = TaskPassed ∧ ¬ Unstarted t ∧
      ∀ u ∈ (result "").tasks, WaitsForCases (result "") t u → u.id = "p" ∨ u.id = "w" := by sorry

theorem passed_not_idle {t : Task} (h : t.state = TaskPassed) : ¬ Idle t := by sorry

/-- Every move of `p` or `w` rests on `p`'s read. -/
theorem moves_rest_on_read (reaches : Notice → Prop) :
    ∀ t, NextMove reaches (result "") t → t ∈ (result "").tasks → t.id = "p" ∨ t.id = "w" →
      ReadDue (result "") resP := by sorry

/-- A read of a task's own head cannot stand while its joined head is empty. -/
theorem readStands_noHead {s : State} {t : Task} (h : t.joinedHead = "") : readStands s t = false := by sorry

/-- The headless completion meets the fact's premises, but leaves an attester waiting on a read that cannot stand. The
other fields of `Close.StatedExcluded` hold of the result. -/
theorem headsUnrecorded_stalls (reaches : Notice → Prop) :
    Inv before ∧ KeptAll before ∧ FactActs step 6 [] [] before [] (fact "") ∧
      FactLoads step before (fact "") 6 [] [] ∧ (planReport "").commit = "" ∧ ImplementsNothing taskP ∧
      taskP.pullState = "" ∧ Inv (result "") ∧
      resP.state = TaskPassed ∧ resP.passedHead = "" ∧ resP.joinedHead = "" ∧
      OpenAttesting (result "") resW ∧ ¬ HeadsRecorded (result "") ∧
      ¬ Idle resW ∧ ¬ ReadDue (result "") resW ∧
      (∀ u ∈ (result "").tasks, WaitsForCases (result "") resW u → u.id = "p") ∧
      ¬ Idle resP ∧ ReadDue (result "") resP ∧
      (∀ u ∈ (result "").tasks, WaitsForCases (result "") resP u → u.id = "w") ∧
      NextMove reaches (result "") resW ∧
      (∀ t, NextMove reaches (result "") t → t ∈ (result "").tasks → t.id = "p" ∨ t.id = "w" →
        ReadDue (result "") resP) ∧
      (closeFact step (result "") 7 [] []).tasks = (result "").tasks ∧
      ReadDue (closeFact step (result "") 7 [] []) resP ∧ (∀ s, readStands s resP = false) ∧
      ¬ Close.FinishedAttesterUncovered (result "") ∧ ¬ Close.WorkNotStanding (result "") := by sorry

/-- With a nonempty commit, `p` passes at that head and `w` waits for its join. -/
theorem headsUnrecorded_control (reaches : Notice → Prop) :
    FactActs step 6 [] [] before [] (fact "p1") ∧ Inv (result "p1") ∧
      ((result "p1").tasks.getD 1 default).state = TaskPassed ∧
      ((result "p1").tasks.getD 1 default).passedHead = "p1" ∧ HeadsRecorded (result "p1") ∧
      NextMove reaches (result "p1") ((result "p1").tasks.getD 2 default) := by sorry

end Workflow.Witnesses.HeadsUnrecordedStall

end ProgressLine
