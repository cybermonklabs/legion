import Cores.Workflow.TestingLaws
import Cores.Workflow.Witnesses.Testing

/-!
# TestingNoBound: a report on a serial record that waits without asking for the bound of its wait

`plant` is the copy's `decideTesting` with every wait_bound effect dropped. On `Witnesses.Testing.belowFence` `a`'s
report waits for the fence: the copy asks for the bound of the wait and the plant does not (`controls`), so
`report_asks_bound` stated over the plant is false (`refutes`).
-/

namespace Workflow.Faults.TestingNoBound

open Workflow Workflow.TestingRules Workflow.Witnesses.Testing

def plant (st : Stepping) (ti : Nat) (cause : String) : Bool × Stepping :=
  let r := decideTesting st ti cause
  (r.1, { r.2 with effects := r.2.effects.filter fun e => e.kind != EffectWaitBound })

/-- At the report the copy asks for the bound of `a`'s wait; the plant asks for none. -/
theorem controls :
    (decideTesting belowFence 0 testingCauseReport).2.effects.any (·.kind == EffectWaitBound) = true ∧
    (plant belowFence 0 testingCauseReport).2.effects.any (·.kind == EffectWaitBound) = false := by
  decide +kernel

theorem refutes : ¬ ReportAsksBound plant := by
  intro h
  obtain ⟨e, he, hk, -⟩ := h belowFence 0 (by decide +kernel) (by decide +kernel) (by decide +kernel)
  have := (List.mem_filter.mp he).2
  simp [hk] at this

/-- info: 'Workflow.Faults.TestingNoBound.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.TestingNoBound.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.TestingNoBound
