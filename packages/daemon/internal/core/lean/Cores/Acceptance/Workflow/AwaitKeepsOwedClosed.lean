import Cores.Acceptance.Workflow.Transport

/-!
# W-D1 (the acceptance worker's review, `infra-6532/accept-core` e1dda6a7): the superseded owed task

`keepsOwed` is the acceptance worker's step (`Cores/AcceptCore/Workflow/AwaitKeepsOwed.lean`), copied with its
fixture: the copy's `step`, except that at `s0` (task `a` running its implementer step at place 2, owed to claim `i`
by effect 9) with `e0` (the `AwaitAgent` that hands over `a`'s implementer start) it emits the copy's `await_agent`
and its `Open` without the moot, and keeps effect 9 owed. The worker proved it satisfied `ValidReportAdvances` and
all fifteen statements of `Transport.AllC5` as they stood, and that the delivery of effect 9 — the start the busy
agent kept from being made — then closes as delivered.

CLOSED: `AwaitAgentHoldsStart` (`C5Answers.lean`) now states `Owed` as an equation to the input's list with the tasks
owed at that place and role filtered out (doc.go "Rules of Step", AwaitAgent), so the kept entry is refused (`refutes`).
`case_facts` is the worker's own control: the copy moots effect 9 as entry superseded and owes nothing, while
`keepsOwed` emits the same two effects and keeps it.
-/

namespace AccWf.AwaitKeepsOwedClosed

open Workflow

def s0 : State := C5Witness.owing C5Witness.busyAt2 (C5Witness.owedAt 2 Implementer "i")

def e0 : Event := NewAwaitAgent 300 C5Witness.implStart

/-- The copy's `await_agent` and `Open` at `(s0, e0)`. -/
def g0 : Effect := (step s0 e0).2.getD 1 default
def f0 : Effect := (step s0 e0).2.getD 2 default

/-- The copy, but at `(s0, e0)` no moot, and effect 9 stays owed. -/
def keepsOwed (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with owed := s.owed }, [g0, f0]) else step s e

theorem at_point : keepsOwed s0 e0 = ({ (step s0 e0).1 with owed := s0.owed }, [g0, f0]) := by
  simp only [keepsOwed, and_self, ↓reduceIte]

/-- The worker's control: the copy moots effect 9 as entry superseded, then `await_agent` and its `Open`, and owes
nothing; `keepsOwed` emits the same `await_agent` and `Open` alone and keeps effect 9. -/
theorem case_facts :
    (step s0 e0).2.map (·.kind) = [EffectMoot, EffectAwaitAgent, EffectOpen] ∧
    ((step s0 e0).2.getD 0 default).moot.episode = 9 ∧
    ((step s0 e0).2.getD 0 default).moot.by_ = Core.EntrySuperseded ∧
    (step s0 e0).1.owed = [] ∧ (keepsOwed s0 e0).1.owed = s0.owed ∧
    (keepsOwed s0 e0).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] := by
  rw [at_point]
  decide +kernel

/-- CLOSED: the strengthened `AwaitAgentHoldsStart` refuses `keepsOwed`. -/
theorem refutes : ¬ AwaitAgentHoldsStart keepsOwed := by
  intro h
  obtain ⟨-, -, -, howed, -⟩ :=
    h s0 e0 rfl (by unfold C5Frames.DistinctTasks; decide +kernel) (s0.tasks.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel : (s0.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by show ∀ w ∈ s0.agentWaiters, _; decide +kernel) (by decide +kernel)
  exact absurd howed (by decide +kernel)

/-- info: 'AccWf.AwaitKeepsOwedClosed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.AwaitKeepsOwedClosed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.AwaitKeepsOwedClosed
