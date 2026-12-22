import Cores.Acceptance.Workflow.Transport

/-!
# W6 (the other family's review, `infra-6532/review-core` 4562ef8a): the state an `AwaitAgent` leaves

`broken` is the copy's `step` with one change, at one input: at `s0` (task `a` running its implementer step at place
2) with `e0` (the `AwaitAgent` that hands over `a`'s implementer start), it emits the copy's effects, the `await_agent`
and its `Open`, but leaves `terminal`: no held start in `AgentWaiters`, and every task `done`. The reviewer proved
(`accounting`, `reports`) that it satisfied `ValidReportAdvances` and all fifteen statements of `Transport.AllC5` as
they stood: the `AwaitAgent` statement read the effects alone.

CLOSED: `AwaitAgentHoldsStart` (`C5Answers.lean`) now also states the state the step leaves — the task standing where
it stood, waiting for its agent; the held start in `AgentWaiters`, of that task, place and generation, holding the
start the `await_agent` carries; no held start invented and every other task's kept; the owed tasks only losing the
ones it withdraws; and no other field changed (`AwaitFrame`). `refutes` proves `broken` fails it, and `control` is the
reviewer's own control: on the same input the copy keeps one waiter and the task running.
-/

namespace AccWf.AwaitStateUnheld

open Workflow

def s0 : State := C5Witness.busyAt2
def e0 : Event := NewAwaitAgent 300 C5Witness.implStart

def terminal : State :=
  { (step s0 e0).1 with agentWaiters := [], tasks := ((step s0 e0).1.tasks.map fun t => { t with state := TaskDone }) }

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then (terminal, (step s e).2) else step s e

theorem other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem effects (s : State) (e : Event) : (broken s e).2 = (step s e).2 := by
  unfold broken
  split <;> rfl

/-- The reviewer's control: on the same input the copy keeps one held start and the task running, and `broken` keeps
neither, while both emit the same two effects. -/
theorem control :
    (step s0 e0).1.agentWaiters.length = 1 ∧
    (broken s0 e0).1.agentWaiters = [] ∧
    ((step s0 e0).1.tasks.headD default).state = TaskRunning ∧
    ((broken s0 e0).1.tasks.headD default).state = TaskDone ∧
    (step s0 e0).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    (broken s0 e0).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] := by
  decide +kernel

/-- CLOSED: the strengthened `AwaitAgentHoldsStart` refuses `broken`: at `s0` it leaves no held start. -/
theorem refutes : ¬ AwaitAgentHoldsStart broken := by
  intro h
  obtain ⟨hd, hid, hat, hrun, hrole, hclaim, hw⟩ := await_agent_holds_coverage
  obtain ⟨-, -, -, -, -, g, -, f, -, w, hw', -⟩ :=
    h s0 e0 rfl hd (s0.tasks.getD 0 default) (by decide +kernel) hid hat hrun
      (by decide +kernel : (s0.tasks.getD 0 default).wait ≠ WaitJoin) (by decide +kernel) (by decide +kernel)
      hrole
      (by decide +kernel) hclaim (by show ∀ w ∈ C5Witness.busyAt2.agentWaiters, _; decide +kernel) (by decide +kernel)
  have hb : (broken s0 e0).1.agentWaiters = [] := by
    simp only [broken, and_self, ↓reduceIte]
    rfl
  rw [hb] at hw'
  exact absurd hw' List.not_mem_nil

/-- info: 'AccWf.AwaitStateUnheld.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'AccWf.AwaitStateUnheld.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.AwaitStateUnheld
