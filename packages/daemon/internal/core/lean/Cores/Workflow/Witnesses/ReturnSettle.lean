import Cores.Workflow.C5

/-!
# A return while waiting for attestation ends the wait

A tester's failing report on a task that waits for attestation returns the task to its implementing
step. The return clears the task's attestation wait (`returnWork`, `step.go`), so the same step's
settle pass does not move the task on again: the task stands at the return place, owed there only.
Before the fix the settle pass entered the task a second time, at testing, and left the implementer
owed at a place the task had left. The Go regression is
`TestReturnWhileWaitingForAttestationOwesTheReturnPlaceOnly`.
-/

namespace Workflow.Witnesses.ReturnSettle

open C5Witness

def line : List LineStep :=
  [ { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t" } ]

/-- Task `a` stands at its testing step, waiting for attestation; the issue attests. -/
def waitingTest : State :=
  { at_ 1 with
    attests := true
    tasks := [{ (default : Task) with
      id := "a", line := line, «at» := 2, state := TaskRunning, wait := WaitAttestation }]
    runs := [run 1 Implementer "i" 1, run 2 Tester "t" 1] }

def testerFails : Report := by_ Tester "t" 1 "{}" VerdictFail

/-- The return enters task `a` once: it stands at its implementing step with no wait, owed there only. -/
theorem return_ends_wait :
    ((step waitingTest (NewReport 200 testerFails)).1.tasks.getD 0 default).«at» = 1 ∧
    ((step waitingTest (NewReport 200 testerFails)).1.tasks.getD 0 default).wait = "" ∧
    (step waitingTest (NewReport 200 testerFails)).1.owed.map (fun o => (o.task, o.place, o.role)) =
      [("a", 1, Implementer)] := by
  decide +kernel

/--
info: 'Workflow.Witnesses.ReturnSettle.return_ends_wait' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms return_ends_wait

end Workflow.Witnesses.ReturnSettle
