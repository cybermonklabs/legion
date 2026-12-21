import Cores.Workflow.Proofs
set_option maxErrors 100000

/-!
# B3, ported: the earlier acceptance's `RefusalWrites.lean` steps against today's `ValidReportAdvances`

Both steps are the earlier acceptance's (16c6d286), unchanged.

- `poisonReceipt`: the merger's report that serves no run, refused `HANDOFF_NO_RUN`, also writes a merger receipt.
  Clause 5 (`NoRun → ¬ RepeatsReceipt → Refused`, `Proofs.lean:7020`) now pins the whole next state of the refusal
  (`Refused`, `Proofs.lean:399-400`), so `poison_closed` proves the statement rejects it.
- `resetAllocator`: the planner's valid pass sets `lastEffect` back to 0. Clause 23 (`Numbered`, `Proofs.lean:5090`)
  now pins the allocator to the last id the step gave, so `reset_closed` proves the statement rejects it.

The taken half of B3 (a taken outcome that writes the merger's wait or receipts) is not closed: see
`StillDropsMergerOwed.lean` and `StuckForgesApproval.lean`.
-/

namespace AccWf.B3Closed

open Workflow Workflow.Witness

def refusedMerger : Report := { merger with serving := 0 }

def poisonReceipt (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if s = verifying ∧ e = NewReport 200 refusedMerger then
    ({ out.1 with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }, out.2)
  else out

theorem poison_facts : NoRun verifying refusedMerger ∧ ¬ RepeatsReceipt verifying refusedMerger ∧
    (poisonReceipt verifying (NewReport 200 refusedMerger)).1.receipts ≠ verifying.receipts := by
  decide +kernel

theorem poison_closed : ¬ ValidReportAdvances poisonReceipt := by
  intro h
  obtain ⟨hn, hr, hne⟩ := poison_facts
  have hc := (h.at verifying 200 refusedMerger (by decide +kernel)).2.2.2.2.1 hn hr
  have h2 := congrArg State.receipts hc.1
  exact hne h2

def resetAllocator (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if s = at_ 1 ∧ e = NewReport 200 planner then ({ out.1 with lastEffect := 0 }, out.2) else out

theorem reset_facts : ¬ Numbered (at_ 1) (resetAllocator (at_ 1) (NewReport 200 planner)) := by
  decide +kernel

theorem reset_closed : ¬ ValidReportAdvances resetAllocator := by
  intro h
  exact reset_facts (h.at (at_ 1) 200 planner (by decide +kernel)).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1

#print axioms poison_facts
#print axioms poison_closed
#print axioms reset_facts
#print axioms reset_closed

end AccWf.B3Closed
