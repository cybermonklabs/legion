import Cores.Workflow.C5Answers

/-!
# SilentAnswers: a step silent at an AwaitAgent and at a Delivered

`silentAt` is the copy's `step` with one change: an `AwaitAgent` and a `Delivered` change nothing and emit nothing
(the acceptance's `silentAt`, `Cores/Acceptance/Workflow/OpenOnceSilent.lean` on `infra-6532/accept-join` 6ec23e15,
which meets every statement C5 states as a permission). `refutes_await` shows it fails `AwaitAgentHoldsStart`: task
`a`'s implementer start at place 2, handed over with no start held, opens nothing. `refutes_delivered` shows it fails
`DeliveredCloses`: task `a`'s step owed by effect 9, delivered, is neither closed nor dropped. The copy meets both
(`unchanged`).
-/

namespace Workflow.Faults.SilentAnswers

open C5Witness

/-- The copy, but an `AwaitAgent` and a `Delivered` change nothing. -/
def silentAt (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAwaitAgent ∨ e.kind = EventDelivered then (s, []) else Workflow.step s e

theorem unchanged : AwaitAgentHoldsStart Workflow.step ∧ DeliveredCloses Workflow.step :=
  ⟨await_agent_holds_start, delivered_closes⟩

theorem refutes_await : ¬ AwaitAgentHoldsStart silentAt := by
  intro h
  have hone := (h busyAt2 (NewAwaitAgent 300 implStart) rfl
    (by unfold C5Frames.DistinctTasks; decide +kernel) (busyAt2.tasks.getD 0 default) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel : (busyAt2.tasks.getD 0 default).wait ≠ WaitJoin)
    (by decide +kernel) (by decide +kernel)
    (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by show ∀ w ∈ busyAt2.agentWaiters, _; decide +kernel)
    (by decide +kernel)).1
  exact absurd hone (by decide +kernel)

theorem refutes_delivered : ¬ DeliveredCloses silentAt := by
  intro h
  obtain ⟨o, ho, hoe⟩ := delivered_closes_coverage
  obtain ⟨f, hf, -⟩ := (h (owing (at_ 2) (owedAt 2 Implementer "i")) deliveredNine rfl).2.2.1 o ho hoe
  have hnil : (silentAt (owing (at_ 2) (owedAt 2 Implementer "i")) deliveredNine).2 = [] := by
    simp [silentAt, deliveredNine, NewDelivered]
  rw [hnil] at hf
  exact absurd hf List.not_mem_nil

/-- info: 'Workflow.Faults.SilentAnswers.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.SilentAnswers.refutes_await' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_await
/--
info: 'Workflow.Faults.SilentAnswers.refutes_delivered' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_delivered

end Workflow.Faults.SilentAnswers
