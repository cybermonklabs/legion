import Cores.Workflow.Proofs
set_option maxErrors 100000

/-!
# B3: a refusal that writes a merger receipt

From the acceptance of c82171ed (`Cores/Acceptance/RefusalWrites.lean`, `poisonReceipt`), renamed into this
namespace. `poisonReceipt` is `Workflow.step` except on one input: a merger's report that serves no run, refused
`HANDOFF_NO_RUN`, also writes a merger receipt. The same report sent again is then a receipt's repeat, answered as
already recorded (`HANDOFF_ALREADY_RECORDED`, INFRA-6532 (c)), while the issue still waits for its merger
(`mergerOwed`): a refusal that changed what a later completion is answered.

The statement pins the whole next state of a refusal (`Refused`: the state as it was but for the allocator), so
`refutes` shows `ValidReportAdvances` does not hold of `poisonReceipt`, by the acceptance's case.
-/

namespace Workflow.Faults.RefusalReceipt

open Workflow Workflow.Witness

def refusedMerger : Report := { merger with serving := 0 }

def poisonReceipt (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if s = verifying ∧ e = NewReport 200 refusedMerger then
    ({ out.1 with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }, out.2)
  else out

/-- The refusal's receipt makes the same report, sent again, a repeat refused as already recorded, while the merger is
still owed; the copy refuses it `HANDOFF_NO_RUN` again. -/
theorem refusal_changes_a_later_report :
    ¬ RepeatsReceipt verifying refusedMerger ∧
    RepeatsReceipt (poisonReceipt verifying (NewReport 200 refusedMerger)).1 refusedMerger ∧
    (poisonReceipt verifying (NewReport 200 refusedMerger)).1.mergerOwed = true ∧
    (step (poisonReceipt verifying (NewReport 200 refusedMerger)).1 (NewReport 300 refusedMerger)).2.map
      (·.refuse.code) = ["HANDOFF_ALREADY_RECORDED"] ∧
    (step (step verifying (NewReport 200 refusedMerger)).1 (NewReport 300 refusedMerger)).2.map (·.refuse.code) =
      ["HANDOFF_NO_RUN"] := by
  decide +kernel

/-- Clause 3 fails at the acceptance's case: the merger's report serves no run and repeats no receipt, so it is refused
with the state as it was but for the allocator, and `poisonReceipt` leaves a receipt behind. -/
theorem refutes : ¬ ValidReportAdvances poisonReceipt := by
  intro h
  have hc := (h.at verifying 200 refusedMerger (by decide +kernel)).2.2.2.2.1 (by decide) (by decide)
  exact absurd (congrArg State.receipts hc.1) (by decide +kernel)

/--
info: 'Workflow.Faults.RefusalReceipt.refusal_changes_a_later_report' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms refusal_changes_a_later_report
/-- info: 'Workflow.Faults.RefusalReceipt.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.RefusalReceipt
