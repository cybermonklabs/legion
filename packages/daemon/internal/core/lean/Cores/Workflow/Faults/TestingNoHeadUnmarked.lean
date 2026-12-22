import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingNoHeadUnmarked: a report with no tested head that tells and marks nothing

`plant` is the copy's `decideTesting` with the told records left as they were. On `Witnesses.Testing.noHead` `a`'s
report waits and names no tested head: the copy tells the owner and marks that tell as the bound's, and the plant marks
nothing (`controls`), so `no_head_marks_bound` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingNoHeadUnmarked

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  let r := decideTesting st ti cause
  (r.1, { r.2 with s.told := st.s.told })

/-- The report's key, under which the copy marks its tell. -/
def mark : Told := { kind := ToldTestingBound, key := testingReportKey noHead.s taskA rowNoHead }

/-- The copy marks the tell at the report with no tested head; the plant marks nothing. -/
theorem controls : mark ∈ (decideTesting noHead 0 testingCauseReport).2.s.told ∧
    (plant noHead 0 testingCauseReport).2.s.told = [] := by
  decide +kernel

theorem refutes : ¬ NoHeadMarksBound plant := by
  intro h
  have := h noHead 0 (by decide +kernel) (by decide +kernel)
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingNoHeadUnmarked.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingNoHeadUnmarked.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingNoHeadUnmarked
