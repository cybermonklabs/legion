import Cores.Workflow.C5Answers

/-!
# StaleDropsStarts: a stale agent-available fact that drops the held starts

The acceptance worker's review (`infra-6532/accept-core` e1dda6a7, `AwaitWithdrawSilent`) planted `staleDrops`, which
satisfied every statement of the entry as it stood: the copy's `step`, except that at an `AgentAvailable` of
generation 2 in `C5Witness.waiting` (generation 3) it emits nothing, as the copy does, and drops the held starts, so
the start obligation opened for episode 1 never closes. CLOSED by `StaleAgentAvailableIsQuiet` (`C5Answers.lean`): an
agent-available fact of another generation changes nothing.
-/

namespace Workflow.Faults.StaleDropsStarts

open C5Witness

def stale : Event := NewAgentAvailable 300 2

/-- The copy, but a stale agent-available fact drops the held starts. -/
def staleDrops (s : State) (e : Event) : State × List Effect :=
  if s = waiting ∧ e = stale then ({ (Workflow.step s e).1 with agentWaiters := [] }, (Workflow.step s e).2)
  else Workflow.step s e

/-- The worker's control: the copy changes nothing at the stale fact, where `waiting` holds episode 1's start, and
`staleDrops` holds no start after it. -/
theorem unchanged :
    Workflow.step waiting stale = (waiting, []) ∧
    waiting.agentWaiters.map (·.episode) = [1] ∧
    (staleDrops waiting stale).1.agentWaiters = [] := by
  refine ⟨by decide +kernel, by decide +kernel, ?_⟩
  simp only [staleDrops, and_self, ↓reduceIte]

theorem refutes : ¬ StaleAgentAvailableIsQuiet staleDrops := by
  intro h
  have hq := h waiting stale rfl (by decide +kernel)
  have hw := congrArg (fun r => r.1.agentWaiters) hq
  simp only [staleDrops, and_self, ↓reduceIte] at hw
  exact absurd hw (by decide +kernel)

/-- info: 'Workflow.Faults.StaleDropsStarts.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.StaleDropsStarts.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.StaleDropsStarts
