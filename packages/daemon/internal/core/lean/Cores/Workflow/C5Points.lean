import Cores.Workflow.Proofs

/-!
# C5 at a held start's work point and at an agent-available fact, over a step function

`start_point` and `agent_available` (`Proofs.lean`) state what these two events must do, but as theorems of
`Workflow.step` itself, so no planted step can be refuted by them. The acceptance worker's review
(`infra-6532/accept-core` e1dda6a7, `AwaitSilentStartPoint` and `AwaitBusyStart`) planted a step silent at every start
work point and a step that starts a held start whose agent is still busy; both met every statement then over a step
function. This module states the two rules over a step function, word for word as the two theorems state them of the
copy:

- `StartPointRule` (`start_point_rule`, `doc.go:376-380`): at a start's work point, where the issue lingers the step
  does nothing; else its output is the passes over the held starts from the state as it is, naming only the work
  point's start (`startPasses`, each pass a `StartPass` by `startPass_spec`: `StartReady`, `Names`).
- `AgentAvailableRule` (`agent_available_rule`, `doc.go:382-387`): at an agent-available fact of the state's
  generation, the stale held starts are withdrawn (`reconciled`); then, where the issue does not linger, the output is
  the passes over the held starts left, naming every one.

The passes are LEGION's ruling of 2026-12-19 11:23:24Z (INFRA-6532): a pass runs again while the one before it freed
an agent and started a held start, so a held start passed over while a later start in the same pass held its agent
starts once that start frees it (`Faults/StartPassOnce.lean`).

`Cores/Acceptance/Workflow/AwaitSilentStartPointClosed.lean` and `AwaitBusyStartClosed.lean` refute them with the
worker's two steps.
-/

namespace Workflow

/-- C5 at a held start's work point (`doc.go:376-380`, "A WorkPoint of an agent-wait start rechecks only that start
against the current agent and FIFO snapshot: if it can start, Close (started) ends its wait and owe_task opens its step
wait; otherwise it emits nothing"): where the issue lingers the step does nothing; else its output is the passes over
the held starts from the state as it is, naming only the work point's start. -/
def StartPointRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → e.point.kind = "start" →
    (s.lingers = true → stepFn s e = (s, [])) ∧
    (s.lingers = false → stepFn s e =
      ((startPasses s.generation (some e.point) (s.agentWaiters.length + 1) { s, effects := [], «at» := e.«at» }).s,
        (startPasses s.generation (some e.point) (s.agentWaiters.length + 1)
          { s, effects := [], «at» := e.«at» }).effects))

/-- C5 at an agent-available fact of the state's generation (`doc.go:382-387`, "AgentAvailable reconciles retained
starts ... If the tree does not linger, eligible core-owned waiters start in Since/task order. A running step or an
earlier eligible legacy or core waiter sharing either the logical agent or claim agent blocks it"): the stale held
starts withdrawn (`reconciled`); then, where the issue does not linger, the passes over the held starts left, naming
every one; where it lingers, nothing more. -/
def AgentAvailableRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration = s.generation →
    (s.lingers = true → stepFn s e = ((reconciled s e.«at»).s, (reconciled s e.«at»).effects)) ∧
    (s.lingers = false → stepFn s e =
      ((startPasses e.agentGeneration none ((reconciled s e.«at»).s.agentWaiters.length + 1) (reconciled s e.«at»)).s,
        (startPasses e.agentGeneration none ((reconciled s e.«at»).s.agentWaiters.length + 1)
          (reconciled s e.«at»)).effects))

theorem start_point_rule : StartPointRule step := fun s e hk hp => start_point s e hk hp

theorem agent_available_rule : AgentAvailableRule step := fun s e hk hg => agent_available s e hk hg

open C5Witness in
/-- Both rules' starting cases occur: in `freed` task `a`'s held start (episode 1) is ready on a state that does not
linger, and its work point and an agent-available fact of the generation each start it (`close`, then `owe_task` and
its `Open`); in `waiting`, where task `b` runs under the same agent, the agent-available fact starts nothing. -/
theorem start_rules_coverage :
    freed.lingers = false ∧ freed.agentWaiters.length = 1 ∧ StartReady freed 0 ∧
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
