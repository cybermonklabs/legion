import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingBelowFence: a testing decision that reads every fence as reached

`plant` is the copy's `decideTesting` on the state with every held entry's FenceReached read as true. On
`Witnesses.Testing.belowFence` task `a`'s report waits and its states at `h1` are held below the fence, all passing: the
copy holds `a` in testing and the plant moves it on (`controls`), so `fence_unmet_moves_nothing` stated over the plant
is false (`refutes`).
-/

namespace Workflow.Faults.TestingBelowFence

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  decideTesting { st with s.tested := st.s.tested.map fun ts => { ts with fenceReached := true } } ti cause

theorem fence_unmet : ∀ ts, entryAt belowFence.s.tested (belowFence.s.tasks.getD 0 default).id
    (reportRow belowFence.s (belowFence.s.tasks.getD 0 default)).testedHead = some ts → ts.fenceReached = false := by
  intro ts h
  have he : entryAt belowFence.s.tested (belowFence.s.tasks.getD 0 default).id
      (reportRow belowFence.s (belowFence.s.tasks.getD 0 default)).testedHead =
        some (entry "h1" false ["unit"] [yes "unit"]) := by
    decide +kernel
  rw [he] at h
  cases h
  rfl

/-- Below the fence the copy holds `a` in testing, and the plant moves it on. -/
theorem controls :
    (decideTesting belowFence 0 testingCauseReport).1 = false ∧ (plant belowFence 0 testingCauseReport).1 = true := by
  decide +kernel

theorem refutes : ¬ FenceUnmetMovesNothing plant := by
  intro h
  have := (h belowFence 0 testingCauseReport fence_unmet).1
  revert this
  decide +kernel

/-- info: 'Workflow.Faults.TestingBelowFence.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingBelowFence.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingBelowFence
