import Cores.Workflow.Proofs
set_option maxErrors 100000

/-!
# Planted fault: the receipt's repeat answered with nothing (INFRA-6532 (c))

At 0d2156a2 `servesNoRun` answered a merger's repeat its receipt holds with no effect and the state unchanged
(`core/workflow/merger.go:34-36`), and the route's `AnswerOf` inferred `HANDOFF_ALREADY_RECORDED` from "unspent and no
effects" (`corerun/workflowcore/workflowcore.go:264-266`). LEGION (2026-12-18 23:12Z) made the repeat an explicit
refusal the route reads. `inferred` is the copy's `step` with the old answer put back: on a report that serves no run
(`NoRun`), `report` is `servesNoRun` (`report_noRun`), and there `recoversByReceipt` is `RepeatsReceipt`
(`recoversByReceipt_iff`), so `inferred` is 0d2156a2's step on every report.

- `refutes_repeat`: clause 3 of `ValidReportAdvances` (a merger's repeat is refused 409 `HANDOFF_ALREADY_RECORDED`,
  unspent) rejects it.
- `refutes_unspent`: clause 2 (a report the step leaves unspent ends in its refusal, the one answer `AnswerOf` reads)
  rejects it: the repeat leaves its key unspent and answers nothing.
- `control`: at the same case the copy refuses the repeat, and at a merger's report of no run with no receipt the plant
  answers as the copy does (`HANDOFF_NO_RUN`), so the two clauses fire for the planted answer alone.
-/

namespace Workflow.Faults.InferredRecorded

open Workflow Workflow.Witness

/-- The issue at verifying, with the receipt of the merger's completion taken in its generation. -/
def receiptState : State :=
  { verifying with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }

/-- The merger's completion sent again once its claim serves no run. -/
def repeatReport : Report := { merger with serving := 0 }

/-- The copy's `step`, but a merger's repeat its receipt holds is answered with nothing, as at 0d2156a2. -/
def inferred (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport ∧ NoRun s e.report ∧ RepeatsReceipt s e.report then (s, []) else step s e

theorem inferred_repeat : inferred receiptState (NewReport 300 repeatReport) = (receiptState, []) := by
  decide +kernel

/-- Clause 3 rejects the plant: the repeat must be refused 409 `HANDOFF_ALREADY_RECORDED`. -/
theorem refutes_repeat : ¬ ValidReportAdvances inferred := by
  intro h
  obtain ⟨-, -, -, hrep, -⟩ := h.at receiptState 300 repeatReport (by decide +kernel)
  have hc := hrep (by decide +kernel) (by decide +kernel)
  rw [inferred_repeat] at hc
  obtain ⟨-, f, hf, -⟩ := hc
  simp at hf

/-- Clause 2 rejects the plant: the repeat leaves its key unspent and ends in no refusal. -/
theorem refutes_unspent : ¬ ValidReportAdvances inferred := by
  intro h
  obtain ⟨-, -, hun, -⟩ := h.at receiptState 300 repeatReport (by decide +kernel)
  rw [inferred_repeat] at hun
  obtain ⟨l, f, hl, -⟩ := hun (by decide +kernel) (by decide +kernel)
  simp at hl

/-- The controls: at the repeat the copy answers the one refusal 409 `HANDOFF_ALREADY_RECORDED` where the plant answers
nothing; at a merger's report of no run with no receipt (`verifying`) the plant is the copy, which refuses it
`HANDOFF_NO_RUN`. -/
theorem control :
    (step receiptState (NewReport 300 repeatReport)).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
      [(EffectRefuse, 409, "HANDOFF_ALREADY_RECORDED")] ∧
    inferred receiptState (NewReport 300 repeatReport) = (receiptState, []) ∧
    inferred verifying (NewReport 300 repeatReport) = step verifying (NewReport 300 repeatReport) ∧
    (step verifying (NewReport 300 repeatReport)).2.map (fun f => (f.kind, f.refuse.code)) =
      [(EffectRefuse, "HANDOFF_NO_RUN")] := by
  decide +kernel

/-- info: 'Workflow.Faults.InferredRecorded.refutes_repeat' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_repeat
/-- info: 'Workflow.Faults.InferredRecorded.refutes_unspent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_unspent
/-- info: 'Workflow.Faults.InferredRecorded.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.InferredRecorded
