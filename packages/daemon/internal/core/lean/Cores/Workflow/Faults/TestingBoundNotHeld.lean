import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingBoundNotHeld: a report that asks the bound of its wait and holds no pending bound

`plant` is the copy's `decideTesting` with the pending bounds left as they were. On `Witnesses.Testing.belowFence` `a`'s
report waits for the fence: the copy holds the report's wait pending and the plant holds nothing (`controls`), so
`report_holds_bound` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingBoundNotHeld

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  let r := decideTesting st ti cause
  (r.1, { r.2 with s.waitBounds := st.s.waitBounds })

/-- At the report the copy holds `a`'s wait pending; the plant holds no bound. -/
theorem controls : (decideTesting belowFence 0 testingCauseReport).2.s.waitBounds = [waitA] ∧
    (plant belowFence 0 testingCauseReport).2.s.waitBounds = [] := by
  decide +kernel

theorem refutes : ¬ ReportHoldsBound plant := by
  intro h
  have := h belowFence 0 (by decide +kernel) (by decide +kernel) (by decide +kernel)
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingBoundNotHeld.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingBoundNotHeld.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingBoundNotHeld
