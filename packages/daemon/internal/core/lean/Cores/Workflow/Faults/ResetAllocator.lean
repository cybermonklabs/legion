import Cores.Workflow.Proofs
set_option maxErrors 100000

/-!
# B3, second step: a taken report that resets the allocator

From the acceptance of c82171ed (`Cores/Acceptance/RefusalWrites.lean`, `resetAllocator`, 16c6d286), renamed into this
namespace. `resetAllocator` is `Workflow.step` except on one input: the planner's valid pass on `at_ 1`, which it
takes as the copy does and then sets `lastEffect` back to 0, so the next step's first effect reuses the id of the owed
task's effect the pass just emitted.

Clause 15 of `ValidReportAdvances` (`Numbered`) states the allocator: the step's effects are numbered one after
another from `s.lastEffect + 1`, and the `lastEffect` it leaves holds the last number given. So `refutes` shows that
`ValidReportAdvances` does not hold of `resetAllocator`, at the acceptance's case.
-/

namespace Workflow.Faults.ResetAllocator

open Workflow Workflow.Witness

def resetAllocator (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if s = at_ 1 ∧ e = NewReport 200 planner then ({ out.1 with lastEffect := 0 }, out.2) else out

/-- After the reset, the next step mints effect 1 again: the identity of the owed task's effect. -/
theorem reset_allocator_reuses_an_effect_id :
    let out := resetAllocator (at_ 1) (NewReport 200 planner)
    (out.2.getD 0 default).id = 1 ∧ (out.2.getD 0 default).kind = EffectOweTask ∧
    ((step out.1 (NewReport 201 { planner with returnTo := -1 })).2.getD 0 default).id = 1 := by
  decide +kernel

/-- Clause 15 fails at the acceptance's case: the pass emits effects numbered from 1, and `resetAllocator` leaves
the allocator at 0. -/
theorem refutes : ¬ ValidReportAdvances resetAllocator := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hn, -, -, -, -, -⟩ :=
    h.at (at_ 1) 200 planner (by decide +kernel)
  exact absurd hn (by decide +kernel)

/-- info: 'Workflow.Faults.ResetAllocator.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ResetAllocator.reset_allocator_reuses_an_effect_id' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms reset_allocator_reuses_an_effect_id

end Workflow.Faults.ResetAllocator
