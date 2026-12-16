import Cores.Workflow.Rows.Fixtures
import Cores.Workflow.Rows.HeadFailed

/-!
# Row 1's examples, and the planted fault: a failed head changes nothing (today's core)

Before row 1, the core had no `head_failed` event: a CI or merge failure at an integration task's head
moved nothing, and the task, whose inputs were done, stayed with nothing able to move. `stepToday` is the
copy's `step` with that behaviour, and `refutes` shows that `HeadFailedRule` does not hold of it.
The examples run the copy's `step` on the three shapes of the rule and on a stale head.
-/

namespace Workflow.Faults.HeadFailedIgnored

open Workflow Workflow.Rows Workflow.Rows.Fixtures Workflow.Rows.HeadFailed

def merger : LineStep := lineStep Merging Merger false false ""

/-- Input `a`, done and merged on its own: its work is on main. -/
def aOnMain : Task := { (task "a" [implementer, merger] 2) with state := TaskDone, passedHead := "a1", joinedHead := "a1" }

/-- Input `a`, done with no merge of its own: its work reaches main only through `f`. -/
def aThroughF : Task := { (task "a" [implementer] 1) with state := TaskDone, passedHead := "a1", joinedHead := "a1" }

/-- Integration task `f`: it tests `a` and implements nothing; its pull request's head is `f1`. -/
def fTests : Task :=
  { (task "f" [tester] 1) with
    needs := ["a"], pullState := PullRequestOpen, pullHead := "f1", joinedHead := "f1",
    joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

/-- Task `d`, which needs `f` and waits for it (place 0, as the adapter loads a task that waits on its needs). -/
def dWaits : Task := { (task "d" [implementer] 0) with needs := ["f"] }

def fRun : OpenRun :=
  { generation := 3, task := "f", place := 1, role := Tester, claim := "LEG-7/tester", entry := 1, retroOpen := false }

def integration (a : Task) : State :=
  { (issue [a, fTests, dWaits] [run "a" 1 Implementer 1, run "f" 1 Tester 1]) with
    attests := true, openRuns := [fRun] }

/-- Task `a` implements and stands at its tester; its pull request's head is `a1`. -/
def implementing : State :=
  issue [{ (task "a" [implementer, tester] 2) with pullState := PullRequestOpen, pullHead := "a1", passedHead := "a1" }]
    [run "a" 1 Implementer 1, run "a" 2 Tester 1]

def ciAt (id head : String) : HeadFailed := { task := id, head, kind := HeadFailedCI }

/-- Reachable: every input on main, so `f` records a defect and ends cancelled. -/
theorem all_on_main_cancels :
    let out := step (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))
    (out.1.tasks.getD 1 default).state = TaskCancelled ∧ countDefects out.2 = 1 ∧
      out.2.any (fun e => e.kind == EffectCancelTask && e.defect.task == "f") := by
  decide

/-- Reachable: `a` merges only through `f`, so it returns, counted, and `f` waits for it, passed. -/
theorem through_f_returns :
    let out := step (integration aThroughF) (NewHeadFailed 200 (ciAt "f" "f1"))
    (out.1.tasks.getD 0 default).state = TaskRunning ∧ (out.1.tasks.getD 0 default).«at» = 1 ∧
      (out.1.tasks.getD 0 default).rounds = 1 ∧ (out.1.tasks.getD 1 default).state = TaskPassed ∧
      countDefects out.2 = 0 ∧ 0 < countStarts "a" out.2 := by
  decide

/-- Reachable: a task that implements returns to its first implementation step, counted. -/
theorem implementing_returns :
    let out := step implementing (NewHeadFailed 200 (ciAt "a" "a1"))
    (out.1.tasks.getD 0 default).«at» = 1 ∧ (out.1.tasks.getD 0 default).rounds = 1 ∧
      (out.1.tasks.getD 0 default).passedHead = "" ∧ 0 < countStarts "a" out.2 := by
  decide

/-- Reachable: the one start owed for the return carries, as its reason, the words that name the failing check
(R7a; LEGION, 22:53Z). -/
theorem start_names_failing_check :
    let out := step implementing (NewHeadFailed 200 { ciAt "a" "a1" with failing := ["build"] })
    (out.2.filter (isStart "a")).map (·.owe.reason) = ["a CI check failed at head a1 of task a of LEG-7; failing: build"] := by
  decide

/-- Reachable: a failure at a head that is no longer the task's is stale and changes nothing. -/
theorem stale_head_ignored :
    step (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f0")) = (integration aOnMain, []) := by
  decide

/-- Today's core: `head_failed` changes nothing. -/
def stepToday (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventHeadFailed then (s, []) else step s e

theorem refutes : ¬ HeadFailedRule stepToday := by
  intro h
  have hc : Contract (integration aOnMain) := by unfold Contract ImplementsAtSteps; decide
  have hcur : CurrentHead (integration aOnMain) (ciAt "f" "f1") := by decide
  have := ((h (integration aOnMain) 200 (ciAt "f" "f1") hc).2 hcur (by decide)).2.1 (by decide) (by decide)
  exact absurd this.2.1 (by decide)

/-- info: 'Workflow.Faults.HeadFailedIgnored.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HeadFailedIgnored
