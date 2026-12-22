import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingBoundTwice: a wait-bound that tells its wait again

`plant` is the copy's `decideTesting` reading no `testing-wait-bound` mark. On `Witnesses.Testing.belowFence` `a`'s
report waits for the fence: at the first wait-bound both tell the owner once; at the second the copy tells nothing and
the plant tells again (`controls`), so `bound_told_once` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingBoundTwice

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  decideTesting { st with s.told := st.s.told.filter fun m => m.kind != ToldTestingBound } ti cause

/-- The first wait-bound tells once; a second tells nothing in the copy and once more in the plant. -/
theorem controls :
    (decideTesting belowFence 0 CauseWaitBound).2.effects.length = 1 ∧
    (decideTesting (decideTesting belowFence 0 CauseWaitBound).2 0 CauseWaitBound).2.effects.length = 1 ∧
    (plant belowFence 0 CauseWaitBound).2.effects.length = 1 ∧
    (plant (plant belowFence 0 CauseWaitBound).2 0 CauseWaitBound).2.effects.length = 2 := by
  decide +kernel

theorem refutes : ¬ BoundToldOnce plant := by
  intro h
  have := congrArg List.length (h belowFence 0 (by decide +kernel) (by decide +kernel) (by decide +kernel))
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingBoundTwice.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingBoundTwice.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingBoundTwice
