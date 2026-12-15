import Cores.Workflow.C5

/-!
# A return while waiting for attestation, settled again in the same step

A tester's failing report on a task that waits for attestation returns the task to its implementing
step, and `returnWork` keeps its attestation wait. The same step's settle pass then moves the task on
to testing again. The task ends at testing, still owed to the implementer at the place it left.
The Go core does the same: `TestReturnWhileWaitingForAttestationOwesTheReturnPlaceOnly` on
`infra-6532/return-wait-test` fails on it. A rule of the entries an event makes (a move on, a return,
an input returned for attestation, a waiting task settled, a held start started) holds no second
entry of a returned task.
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

/-- The return and the settle both enter task `a`: it ends at testing, owed at both places. -/
theorem return_then_settle :
    ((step waitingTest (NewReport 200 testerFails)).1.tasks.getD 0 default).«at» = 2 ∧
    (step waitingTest (NewReport 200 testerFails)).1.owed.map (fun o => (o.task, o.place, o.role)) =
      [("a", 1, Implementer), ("a", 2, Tester)] := by
  decide

/--
info: 'Workflow.Witnesses.ReturnSettle.return_then_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms return_then_settle

end Workflow.Witnesses.ReturnSettle
