import Cores.Workflow.Proofs

/-!
# C5 at a held start's work point and at an agent-available fact, over a step function

`start_point` and `agent_available` (`Proofs.lean`) state what these two events must do, but as theorems of
`Workflow.step` itself, so no planted step can be refuted by them. The acceptance worker's review
(`infra-6532/accept-core` e1dda6a7, `AwaitSilentStartPoint` and `AwaitBusyStart`) planted a step silent at every start
work point and a step that starts a held start whose agent is still busy; both met every statement then over a step
function. This module states the two rules over a step function, word for word as the two theorems state them of the
copy:

- `StartPointRule` (`start_point_rule`, `doc.go:376-380`): at a start's work point, the output is the starting pass
  over the held starts from the state as it is, naming only the work point's start (`StartPass`, `StartReady`,
  `Names`).
- `AgentAvailableRule` (`agent_available_rule`, `doc.go:382-387`): at an agent-available fact of the state's
  generation, the stale held starts are withdrawn (`reconciled`); then the output is the starting pass over the held
  starts left, naming every one.

Both are restated to LEGION's decision of 2026-12-17 22:45Z (INFRA-6532; INFRA-3570 R41): no issue lingers, so the
lingering case, where the step did nothing more, is gone.

`Cores/Acceptance/Workflow/AwaitSilentStartPointClosed.lean` and `AwaitBusyStartClosed.lean` refute them with the
worker's two steps.
-/

namespace Workflow

/-- C5 at a held start's work point (`doc.go:376-380`, "A WorkPoint of an agent-wait start rechecks only that start
against the current agent and FIFO snapshot: if it can start, Close (started) ends its wait and owe_task opens its step
wait; otherwise it emits nothing"): its output is the starting pass over the held starts from the state as it is,
naming only the work point's start. Restated to LEGION's decision of 2026-12-17 22:45Z: the case of an issue that
lingers, where the step did nothing, is gone, since no issue lingers. -/
def StartPointRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → e.point.kind = "start" →
    StartPass (some e.point) s.agentWaiters.length 0 { s, effects := [], «at» := e.«at» }
      { s := (stepFn s e).1, effects := (stepFn s e).2, «at» := e.«at» }

/-- C5 at an agent-available fact of the state's generation (`doc.go:382-387`, "AgentAvailable reconciles retained
starts ... eligible core-owned waiters start in Since/task order. A running step or an earlier eligible legacy or core
waiter sharing either the logical agent or claim agent blocks it"): the stale held starts withdrawn (`reconciled`);
then the starting pass over the held starts left, naming every one. Restated to LEGION's decision of 2026-12-17
22:45Z: the case of an issue that lingers, where nothing more happened after the withdrawal, is gone, since no issue
lingers. -/
def AgentAvailableRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration = s.generation →
    StartPass none (reconciled s e.«at»).s.agentWaiters.length 0 (reconciled s e.«at»)
      { s := (stepFn s e).1, effects := (stepFn s e).2, «at» := e.«at» }

theorem start_point_rule : StartPointRule step := fun s e hk hp => start_point s e hk hp

theorem agent_available_rule : AgentAvailableRule step := fun s e hk hg => agent_available s e hk hg

open C5Witness in
/-- Both rules' starting cases occur: in `freed` task `a`'s held start (episode 1) is ready, and its work point and an
agent-available fact of the generation each start it (`close`, then `owe_task` and its `Open`); in `waiting`, where
task `b` runs under the same agent, the agent-available fact starts nothing. Restated to LEGION's decision of
2026-12-17 22:45Z: the conjunct that `freed` does not linger is gone, since no state lingers. -/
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
