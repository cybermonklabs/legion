import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingPullHead: a testing decision that reads the pull request's head, not the tested head

`plant` is the copy's `decideTesting` with the tester's row reading its task's pull request head as its TestedHead.
On `Witnesses.Testing.pullHeadPasses` the states at the tested head `h1` are below the fence and the states at the pull
request's head `h9` all pass. The copy holds `a` in testing with or without the entry at `h9`; the plant moves `a` on
only where the entry at `h9` is held (`controls`), so `tested_head_only` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingPullHead

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  let t := st.s.tasks.getD ti default
  decideTesting
    { st with s.rows := st.s.rows.map fun r => if r.task = t.id then { r with testedHead := t.pullHead } else r } ti
    cause

/-- The states held at the tested head alone. -/
def atTested : List TestedStates := [entry "h1" false ["unit"] [yes "unit"]]

/-- The copy holds `a` in testing with or without the states at `h9`; the plant moves it on only with them. -/
theorem controls :
    (decideTesting pullHeadPasses 0 testingCauseReport).1 = false ∧
    (decideTesting { pullHeadPasses with s.tested := atTested } 0 testingCauseReport).1 = false ∧
    (plant pullHeadPasses 0 testingCauseReport).1 = true ∧
    (plant { pullHeadPasses with s.tested := atTested } 0 testingCauseReport).1 = false := by
  decide +kernel

theorem refutes : ¬ TestedHeadOnly plant := by
  intro h
  have := h pullHeadPasses 0 testingCauseReport atTested (by decide +kernel)
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingPullHead.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingPullHead.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingPullHead
