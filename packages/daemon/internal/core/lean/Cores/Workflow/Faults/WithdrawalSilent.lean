import Cores.Workflow.C5Answers

/-!
# WithdrawalSilent and StaleDropsStarts: the two mutants of W-D5

The acceptance worker's review (`infra-6532/accept-core` e1dda6a7, `AwaitWithdrawSilent`) planted two steps that
satisfied every statement of the entry as it stood:

1. `silentWithdrawal`: the copy's `step`, except that an `AgentWaitsWithdrawn` changes nothing and emits nothing. In
   `C5Witness.waiting` task `a` holds its start (episode 1) on agent `x`; the copy moots it at the generation's
   backlog withdrawal, and after this step the start stays held and later starts, for an issue whose generation went
   to the backlog. CLOSED by `WithdrawalMootsStarts` (`C5Answers.lean`): at a word that withdraws, every core-owned
   held start of the named generation is mooted by that word.
2. `staleDrops`: the copy's `step`, except that at an `AgentAvailable` of generation 2 in `waiting` (generation 3) it
   emits nothing, as the copy does, and drops the held starts, so the start obligation opened for episode 1 never
   closes. CLOSED by `StaleAgentAvailableIsQuiet`: an agent-available fact of another generation changes nothing.
-/

namespace Workflow.Faults.WithdrawalSilent

open C5Witness

def backlog : Event := NewAgentWaitsWithdrawn 300 3 Core.Backlog

def stale : Event := NewAgentAvailable 300 2

/-- The copy, but an `AgentWaitsWithdrawn` changes nothing. -/
def silentWithdrawal (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAgentWaitsWithdrawn then (s, []) else Workflow.step s e

/-- The copy, but a stale agent-available fact drops the held starts. -/
def staleDrops (s : State) (e : Event) : State × List Effect :=
  if s = waiting ∧ e = stale then ({ (Workflow.step s e).1 with agentWaiters := [] }, (Workflow.step s e).2)
  else Workflow.step s e

/-- The worker's controls: the copy moots episode 1 at the backlog withdrawal and changes nothing at the stale fact;
`silentWithdrawal` moots nothing, and `staleDrops` holds no start after it. -/
theorem unchanged :
    (Workflow.step waiting backlog).2.any
      (fun f => f.kind == EffectMoot && f.moot.kind == "start" && f.moot.episode == 1) = true ∧
    (silentWithdrawal waiting backlog).2 = [] ∧
    Workflow.step waiting stale = (waiting, []) ∧
    waiting.agentWaiters.map (·.episode) = [1] ∧
    (staleDrops waiting stale).1.agentWaiters = [] := by
  refine ⟨by decide +kernel, by simp only [silentWithdrawal, backlog, NewAgentWaitsWithdrawn, ↓reduceIte],
    by decide +kernel, by decide +kernel, ?_⟩
  simp only [staleDrops, and_self, ↓reduceIte]

theorem refutes_withdrawal : ¬ WithdrawalMootsStarts silentWithdrawal := by
  intro h
  obtain ⟨f, hf, -⟩ :=
    h waiting backlog rfl (Or.inr (Or.inl rfl)) (waiting.agentWaiters.getD 0 default) (by decide +kernel)
      (by decide +kernel) (by decide +kernel)
  rw [show (silentWithdrawal waiting backlog).2 = [] by
    simp only [silentWithdrawal, backlog, NewAgentWaitsWithdrawn, ↓reduceIte]] at hf
  exact absurd hf List.not_mem_nil

theorem refutes_stale : ¬ StaleAgentAvailableIsQuiet staleDrops := by
  intro h
  have hq := h waiting stale rfl (by decide +kernel)
  have hw := congrArg (fun r => r.1.agentWaiters) hq
  simp only [staleDrops, and_self, ↓reduceIte] at hw
  exact absurd hw (by decide +kernel)

/-- info: 'Workflow.Faults.WithdrawalSilent.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.WithdrawalSilent.refutes_withdrawal' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_withdrawal
/-- info: 'Workflow.Faults.WithdrawalSilent.refutes_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_stale

end Workflow.Faults.WithdrawalSilent
