import Cores.Workflow.GateRules

/-!
# Main's merged #9982 (22fa0ba1): the rules the copy did not hold, stated over every state

cybermonklabs/legion#9982 merged to main as 22fa0ba1. A read-only comparison of its 17 rules with the copy
(`local/9982-final-check.md`) found three not held (rows 2, 10 and 15) and four partly held (rows 5, 7b, 8b and 12).
Each rule is stated here as main's code states it (paths under `packages/daemon/internal/` at 22fa0ba1), over a
function of the copy, so a planted function can be refuted. Each planted copy before the change is under `Faults/`, and
the table cases are `Witnesses/Main9982.lean`. This file holds row 7b, the one rule of #9982 that the cutover carries
(LEGION, 2026-12-18 15:39Z); the other rows follow it.

- Row 7b (`workflow/attestation.go:867-871`, read through `onMain`): `merged_gate_asks_no_read`: the merge's gate asks
  no read of a task whose work is on main: its stepping is the rounds alone. Fault: `Faults/MergedGateReads.lean`.
-/

namespace Workflow

namespace Main9982Rules

open SettleAttest

/-! ## Row 7b: no read at a merged gate -/

/-- Main's rule over a merge's gate (`workflow/attestation.go:867-871` at 22fa0ba1, read through `onMain`): the gate
asks no read of a task whose work is on main. Its stepping is the rounds that make done each task whose attestation is
complete, and nothing more. -/
def AsksNoMergedRead (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ st ti, onMain ((finishAttested st).s.tasks.getD ti default) = true → (gate st ti).2 = finishAttested st

/-- The copy's gate asks no read of merged work. -/
theorem merged_gate_asks_no_read : AsksNoMergedRead mergeAttested := by
  intro st ti h
  rw [mergeAttested_reads]
  dsimp only
  rw [if_pos h]

/-- info: 'Workflow.Main9982Rules.merged_gate_asks_no_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_gate_asks_no_read

end Main9982Rules

end Workflow
