import Cores.Workflow.ProgressStalls

namespace Workflow.Witnesses.VerifyingRejoin

open Workflow.Progress Workflow.Progress.Stalls

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

def merge : Task :=
  { (default : Task) with id := "z", line := [mergeStep], «at» := 1, state := TaskVerifying, passedHead := "hz", joinedHead := "hz" }

def input : Task := { inputAgain with state := TaskDone, passedHeadOnMain := true }
def tester : Task := { doneTester with state := TaskPassed, passedHeadOnMain := true }
def verifying : State :=
  { testerDone with generation := 3, tasks := [input, tester, merge] }

def notVerifying : State :=
  { verifying with tasks := [input, tester, { merge with state := TaskDone }] }

def verifyingOut : State := (step verifying (NewSettle 300)).1
def notVerifyingOut : State := (step notVerifying (NewSettle 300)).1

/-- While `z` verifies, the settle's rejoin holds the passed tester waiting for that verifying (`waitVerifying`,
LEGION's (B'), 2026-12-20 00:57:40Z): it stays passed, its wait naming the reason. -/
theorem verifying_guard :
    (verifyingOut.tasks.getD 1 default).state = TaskPassed ∧
      (verifyingOut.tasks.getD 1 default).wait = WaitVerifying := by
  decide +kernel

/-- The control: with `z` done, the settle rejoins the tester, which waits for its join. -/
theorem no_verifying_control :
    (notVerifyingOut.tasks.getD 1 default).state = TaskRunning ∧
      (notVerifyingOut.tasks.getD 1 default).wait = WaitJoin := by
  decide +kernel

end Workflow.Witnesses.VerifyingRejoin
