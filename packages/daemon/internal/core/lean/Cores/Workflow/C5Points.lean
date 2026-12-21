import Cores.Workflow.Proofs
import Cores.Workflow.Witnesses.TechnicalDispatch

/-!
# C5 at a held start's work point and at an agent-available fact, over a step function

`start_point` and `agent_available` (`Proofs.lean`) state what these two events must do, but as theorems of
`Workflow.step` itself, so no planted step can be refuted by them. The acceptance worker's review
(`infra-6532/accept-core` e1dda6a7, `AwaitSilentStartPoint` and `AwaitBusyStart`) planted a step silent at every start
work point and a step that starts a held start whose agent is still busy; both met every statement then over a step
function. This module states the two rules over a step function, word for word as the two theorems state them of the
copy:

- `StartPointRule` (`start_point_rule`): where the issue lingers, the ordinary result is quiet;
  otherwise the held-start passes name only the work point's start.
- `AgentAvailableRule` (`agent_available_rule`): a fact of the current generation withdraws stale
  held starts first, then runs the passes over the remaining starts if the issue does not linger.

Both apply the workflow's `technicalAfter` to that ordinary result. The suffix can withdraw a
technical read left without its review row; it does not start another held task.

The passes are LEGION's ruling of 2026-12-19 11:23:24Z (INFRA-6532): a pass runs again while the one before it freed
an agent and started a held start, so a held start passed over while a later start in the same pass held its agent
starts once that start frees it (`Faults/StartPassOnce.lean`).

`Cores/Acceptance/Workflow/AwaitSilentStartPointClosed.lean` and `AwaitBusyStartClosed.lean` refute them with the
worker's two steps.
-/

namespace Workflow

/-- The ordinary start-point action is followed by reconciliation of the technical reads the event found
(`core/workflow/step.go:30–39` at `865f9897`). -/
def StartPointRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → e.point.kind = "start" →
    (s.lingers = true → stepFn s e = PullRequestRules.technicalAfter s e (s, [])) ∧
    (s.lingers = false → stepFn s e = PullRequestRules.technicalAfter s e
      ((startPasses s.generation (some e.point) (s.agentWaiters.length + 1) { s, effects := [], «at» := e.«at» }).s,
        (startPasses s.generation (some e.point) (s.agentWaiters.length + 1)
          { s, effects := [], «at» := e.«at» }).effects))

/-- Current-generation availability follows the held-start reconciliation and passes with the
technical-read reconciliation (`core/workflow/step.go:26–39` at `865f9897`). -/
def AgentAvailableRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAgentAvailable → e.agentGeneration = s.generation →
    (s.lingers = true → stepFn s e = PullRequestRules.technicalAfter s e
      ((reconciled s e.«at»).s, (reconciled s e.«at»).effects)) ∧
    (s.lingers = false → stepFn s e = PullRequestRules.technicalAfter s e
      ((startPasses e.agentGeneration none ((reconciled s e.«at»).s.agentWaiters.length + 1) (reconciled s e.«at»)).s,
        (startPasses e.agentGeneration none ((reconciled s e.«at»).s.agentWaiters.length + 1)
          (reconciled s e.«at»)).effects))

theorem start_point_rule : StartPointRule step := fun s e hk hp => start_point s e hk hp

theorem agent_available_rule : AgentAvailableRule step := fun s e hk hg => agent_available s e hk hg

open Witnesses.TechnicalDispatch in
/-- Dropping reconciliation returns the old quiet result, which cannot meet this start-point rule. -/
theorem start_point_rule_refutes_dropped_technical_suffix : ¬ StartPointRule dropsStartTechnicalSuffix := by
  intro rule
  have actual := (rule orphanedStart startFollowUp rfl rfl).1 rfl
  have different : dropsStartTechnicalSuffix orphanedStart startFollowUp ≠
      PullRequestRules.technicalAfter orphanedStart startFollowUp (orphanedStart, []) := by
    decide +kernel
  exact different actual

open Witnesses.TechnicalDispatch in
/-- Dropping reconciliation likewise cannot meet the current-generation availability rule. -/
theorem agent_available_rule_refutes_dropped_technical_suffix : ¬ AgentAvailableRule dropsStartTechnicalSuffix := by
  intro rule
  have actual := (rule orphanedStart availableFollowUp rfl rfl).1 rfl
  have different : dropsStartTechnicalSuffix orphanedStart availableFollowUp ≠
      PullRequestRules.technicalAfter orphanedStart availableFollowUp
        ((reconciled orphanedStart availableFollowUp.«at»).s,
         (reconciled orphanedStart availableFollowUp.«at»).effects) := by
    decide +kernel
  exact different actual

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
