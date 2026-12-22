import Cores.Workflow.Proofs

/-!
# C5 at a held start's work point and at an agent-available fact, over a step function

`start_point` and `agent_available` (`Proofs.lean`) state what these two events must do, but as theorems of
`Workflow.step` itself, so no planted step can be refuted by them. The acceptance worker's review
(`infra-6532/accept-core` e1dda6a7, `AwaitSilentStartPoint` and `AwaitBusyStart`) planted a step silent at every start
work point and a step that starts a held start whose agent is still busy; both met every statement then over a step
function. This module states the two rules over a step function, word for word as the two theorems state them of the
copy:

- `StartPointRule` (`start_point_rule`): the starting pass at a work point names only that work point's held start
  (`StartPass`, `StartReady`, `Names`).
- `AgentAvailableRule` (`agent_available_rule`): at an agent-available fact of the state's generation, the starting
  pass names every held start left after stale starts are withdrawn (`reconciled`).

`Cores/Acceptance/Workflow/AwaitSilentStartPointClosed.lean` and `AwaitBusyStartClosed.lean` refute them with the
worker's two steps.
-/

namespace Workflow

/-- A start work point rechecks only that start against the current agent and first-in, first-out order. -/
def StartPointRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → e.point.kind = "start" →
    StartPass (some e.point) s.agentWaiters.length 0 { s, effects := [], «at» := e.«at» }
      { s := (stepFn s e).1, effects := (stepFn s e).2, «at» := e.«at» }

/-- The agent-available event withdraws stale starts and rechecks all remaining starts (`agent_wait.go:223`). -/
def AgentAvailableRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration = s.generation →
    StartPass none (reconciled s e.«at»).s.agentWaiters.length 0 (reconciled s e.«at»)
      { s := (stepFn s e).1, effects := (stepFn s e).2, «at» := e.«at» }

theorem start_point_rule : StartPointRule step := fun s e hk hp => start_point s e hk hp

theorem agent_available_rule : AgentAvailableRule step := fun s e hk hg => agent_available s e hk hg

open C5Witness in
/-- In `freed`, task `a`'s held start (episode 1) is ready. Its work point and an agent-available fact each start
it (`close`, `owe_task`, `open`). In `waiting`, task `b` runs under the same agent and the fact starts nothing. -/
theorem start_rules_coverage :
    freed.agentWaiters.length = 1 ∧ StartReady freed 0 ∧
    (step freed startPoint).2.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] ∧
    (step freed (NewAgentAvailable 300 3)).2.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] ∧
    ¬ StartReady waiting 0 ∧ step waiting (NewAgentAvailable 300 3) = (waiting, []) := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.start_point_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_point_rule
/-- info: 'Workflow.agent_available_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms agent_available_rule
/-- info: 'Workflow.start_rules_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_rules_coverage

end Workflow
