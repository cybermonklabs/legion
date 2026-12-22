import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingBoundKept: a wait-bound event that keeps its own pending bound

`plant` is the copy's `testingEvent` with the pending bounds left as they were. On `Witnesses.Testing.boundPending` the
bound of `a`'s wait is pending and its wait-bound arrives: the copy drops it and the plant keeps it (`controls`), so
`wait_bound_drops_its_wait` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingBoundKept

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (s : State) («at» : Core.Time) (e : TestingEvent) : State × List Effect :=
  let r := testingEvent s «at» e
  ({ r.1 with waitBounds := s.waitBounds }, r.2)

/-- The wait-bound of `a`'s pending wait drops it in the copy; the plant keeps it. -/
theorem controls : waitA ∈ boundPending.s.waitBounds ∧
    waitA ∉ (testingEvent boundPending.s 300 { cause := CauseWaitBound, wait := waitA }).1.waitBounds ∧
    waitA ∈ (plant boundPending.s 300 { cause := CauseWaitBound, wait := waitA }).1.waitBounds := by
  decide +kernel

theorem refutes : ¬ WaitBoundDropsItsWait plant :=
  fun h => h boundPending.s 300 waitA (by decide +kernel)

/-- info: 'Workflow.Faults.TestingBoundKept.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingBoundKept.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingBoundKept
