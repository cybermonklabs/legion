import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport
import Cores.Workflow.Faults.SilentAnswers

/-!
# OpenOnceSilent, ported, and the same gap at the events `ValidReportAdvances` does not read

1. `spendOnly` is the earlier acceptance's step (16c6d286, `Cores/Acceptance/OpenOnceSilent.lean`), unchanged: it
   spends the key of each taken report and emits nothing for any event. At 6ec23e15 it satisfied all thirteen C5-side
   step-function statements then registered (`spend_only_satisfies_c5`). CLOSED: `AwaitAgentHoldsStart`
   (`C5Answers.lean`), one of the fifteen now, rejects it (`spend_only_rejected_c5`). `ValidReportAdvances` rejects it (`spend_only_rejected`, clause 1: a `returnTo` below 0 is refused with one
   effect), so at a report it is no entry failure, as the earlier acceptance said.
2. `silentAt` is `Workflow.step` except that an `AwaitAgent` and a `Delivered` change nothing and emit nothing. It
   satisfies every step-function statement the entry registers, `ValidReportAdvances` included
   (`silent_satisfies_all`). doc.go: an `AwaitAgent` that takes its start holds it (`await_agent` and its `open`,
   "the engine writes no wait of its own"), and a `Delivered` closes, as delivered, the wait of the task it names.
   `silent_differs` shows the copy does both on the entry's own coverage states and `silentAt` does neither: a lost
   start and an owed task whose obligation never closes. C5's "each triggering input emits `Open` once" and "`Close`
   emitted by the step that applies the work outcome" were stated only as "at most" and "only at" for these events.
   CLOSED: `C5Answers.lean` states both as what the step must emit (`AwaitAgentHoldsStart`, `DeliveredCloses`), and
   `silentAt` fails them (`silent_rejected`); it still meets `ValidReportAdvances` (`silent_satisfies_reports`), which
   reads reports only. With the fifteen statements in `Transport.AllC5`, `spend_only_satisfies_c5` and
   `silent_satisfies_all` no longer typecheck.
-/

namespace AccWf.OpenOnceSilent

open Workflow Workflow.Witness

def spendOnly (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport ∧ Taken s e.report then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body } }, [])
  else (s, [])

/-- CLOSED: `spendOnly` emits nothing at an `AwaitAgent`, so `AwaitAgentHoldsStart` (`C5Answers.lean`) rejects it. -/
theorem spend_only_rejected_c5 : ¬ Transport.AllC5 spendOnly := by
  intro h
  have hone := (h.2.2.2.2.2.2.2.2.2.2.2.2.1 C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart) rfl
    (by unfold C5Frames.DistinctTasks; decide +kernel)
    (C5Witness.busyAt2.tasks.getD 0 default) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel : (C5Witness.busyAt2.tasks.getD 0 default).wait ≠ WaitJoin)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
    (by show ∀ w ∈ C5Witness.busyAt2.agentWaiters, _; decide +kernel) (by decide +kernel)).1
  have hnil : (spendOnly C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2 = [] := by
    unfold spendOnly; split <;> rfl
  rw [hnil] at hone
  exact absurd hone (by decide)

theorem spend_only_rejected : ¬ ValidReportAdvances spendOnly := by
  intro h
  have hc := (h.at (at_ 1) 200 { planner with returnTo := -1 } (by decide +kernel)).1 (by decide)
  obtain ⟨_, f, hf, _⟩ := hc
  have hn : (spendOnly (at_ 1) (NewReport 200 { planner with returnTo := -1 })).2 = [] := by
    unfold spendOnly; split <;> rfl
  rw [hn] at hf
  exact absurd hf (by simp)

/-- The copy, but an `AwaitAgent` and a `Delivered` change nothing. -/
def silentAt (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAwaitAgent ∨ e.kind = EventDelivered then (s, []) else step s e

theorem silent_other {s : State} {e : Event} (h : ¬ (e.kind = EventAwaitAgent ∨ e.kind = EventDelivered)) :
    silentAt s e = step s e := by
  simp only [silentAt, h, ↓reduceIte]

/-- CLOSED: `silentAt` meets `ValidReportAdvances` (a report is the copy's) but not the step-function statements:
`AwaitAgentHoldsStart` and `DeliveredCloses` (`C5Answers.lean`) reject it (`Faults/SilentAnswers.lean`). -/
theorem silent_satisfies_reports : ValidReportAdvances silentAt := by
  intro s e he
  have heq : silentAt s e = step s e := silent_other (by
    simp [he, EventReport, EventAwaitAgent, EventDelivered])
  rw [heq]
  exact valid_report_advances s e he

theorem silent_rejected : ¬ Transport.AllC5 silentAt := fun h =>
  Workflow.Faults.SilentAnswers.refutes_await h.2.2.2.2.2.2.2.2.2.2.2.2.1

/-- On the entry's own coverage states (`await_agent_coverage`, `close_only_at_outcome_coverage`), the copy holds
the busy agent's start and closes the delivered task's wait; `silentAt` does neither. -/
theorem silent_differs :
    (step C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    silentAt C5Witness.busyAt2 (NewAwaitAgent 300 C5Witness.implStart) = (C5Witness.busyAt2, []) ∧
    (step (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) = true ∧
    (silentAt (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")) (NewDelivered 300 9)).2 = [] ∧
    (silentAt (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")) (NewDelivered 300 9)).1.owed ≠ [] := by
  decide +kernel

/-- info: 'AccWf.OpenOnceSilent.spend_only_rejected_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms spend_only_rejected_c5
#print axioms spend_only_rejected
/--
info: 'AccWf.OpenOnceSilent.silent_satisfies_reports' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms silent_satisfies_reports
/-- info: 'AccWf.OpenOnceSilent.silent_rejected' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent_rejected
#print axioms silent_differs

end AccWf.OpenOnceSilent
