import Cores.Workflow.C5

/-!
# StartMootUnwithdrawn: a held start mooted or started that no event withdraws or opens

Three steps, each the copy's `step` with one change, and each refuted by C5's causal start rules:

- `step`: a withdrawal of held starts moots the first held start whatever its generation. At a
  withdrawal of generation 9 it moots task `a`'s start of generation 3 by `backlog`: a withdrawal word,
  at a withdrawing event, but no withdrawal of that start. `refutes` shows `MootOnlyAtWithdrawal` does
  not hold of it; the copy answers the same event with nothing (`unchanged`).
- `stepEpisode`: a withdrawal of the right generation moots an episode no start holds (`refutes_episode`).
- `stepClose`: an agent-available fact closes, `started`, an episode no start holds (`refutes_close`,
  against `CloseOnlyAtOutcome`).
-/

namespace Workflow.Faults.StartMootUnwithdrawn

open C5Witness

/-- The first held start's moot, by the event's word, whatever its generation. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAgentWaitsWithdrawn then
    let st := mootAgentWait { s, effects := [], «at» := e.«at» } 0 e.agentWithdrawal
    (st.s, st.effects)
  else Workflow.step s e

/-- A start moot, by the event's word, of an episode no held start holds. -/
def stepEpisode (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAgentWaitsWithdrawn then
    let w := s.agentWaiters.getD 0 default
    let st := (emit { s, effects := [], «at» := e.«at» } { (default : Effect) with
      kind := EffectMoot,
      moot := { kind := "start", subject := agentWaitSubject s.issue w, episode := w.episode + 100,
                by_ := e.agentWithdrawal } }).2
    (st.s, st.effects)
  else Workflow.step s e

/-- A start close, `started`, of an episode no held start holds. -/
def stepClose (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAgentAvailable then
    let w := s.agentWaiters.getD 0 default
    let st := (emit { s, effects := [], «at» := e.«at» } { (default : Effect) with
      kind := EffectClose,
      close := { kind := "start", subject := agentWaitSubject s.issue w, episode := w.episode + 100,
                 outcome := Core.Started } }).2
    (st.s, st.effects)
  else Workflow.step s e

def otherGeneration : Event := NewAgentWaitsWithdrawn 300 9 Core.Backlog

def ownGeneration : Event := NewAgentWaitsWithdrawn 300 3 Core.Backlog

theorem unchanged : (Workflow.step waiting otherGeneration).2 = [] := by
  decide

/-- `waiting` holds one start: task `a`'s, of generation 3 and episode 1. -/
theorem waiting_starts : ∀ x ∈ waiting.agentWaiters, x.generation = 3 ∧ x.episode = 1 ∧ x.task = "a" := by
  decide

theorem refutes : ¬ MootOnlyAtWithdrawal step := by
  intro h
  have hf : (step waiting otherGeneration).2.getD 0 default ∈ (step waiting otherGeneration).2 := by decide
  obtain ⟨-, hok⟩ := h waiting otherGeneration _ hf (by decide)
  rcases hok with ⟨o, -, hm, -⟩ | ⟨-, w, ⟨-, hw | ⟨g, hg, hk, -⟩, -, -⟩, hwd⟩
  · have hk : ((step waiting otherGeneration).2.getD 0 default).moot.kind = ObligationStep :=
      congrArg Core.Moot.kind hm
    exact absurd hk (by decide)
  · rcases hwd with ⟨-, hgen, -⟩ | ⟨hk, -⟩ | ⟨word, hc, -⟩
    · rw [(waiting_starts w hw).1] at hgen
      exact absurd hgen (by decide)
    · exact absurd hk (by decide)
    · rcases hc with ⟨-, g, hg, hk, -⟩ | ⟨-, ⟨g, hg, hk, -⟩ | ⟨g, hg, hk, -⟩ | ⟨hst, -⟩⟩
      · exact (by decide : ∀ g ∈ (step waiting otherGeneration).2, g.kind ≠ EffectStop) g hg hk
      · rcases hk with hk | hk
        · exact (by decide : ∀ g ∈ (step waiting otherGeneration).2, g.kind ≠ EffectOweTask) g hg hk
        · exact (by decide : ∀ g ∈ (step waiting otherGeneration).2, g.kind ≠ EffectAwaitAgent) g hg hk
      · exact (by decide : ∀ g ∈ (step waiting otherGeneration).2, g.kind ≠ EffectTakeMerge) g hg hk
      · exact absurd hst (by decide)
  · exact (by decide : ∀ g ∈ (step waiting otherGeneration).2, g.kind ≠ EffectAwaitAgent) g hg hk

theorem refutes_episode : ¬ MootOnlyAtWithdrawal stepEpisode := by
  intro h
  have hf : (stepEpisode waiting ownGeneration).2.getD 0 default ∈ (stepEpisode waiting ownGeneration).2 := by
    decide
  obtain ⟨-, hok⟩ := h waiting ownGeneration _ hf (by decide)
  rcases hok with ⟨o, -, hm, -⟩ | ⟨-, w, ⟨-, hw | ⟨g, hg, hk, -⟩, hep, -⟩, -⟩
  · have hk : ((stepEpisode waiting ownGeneration).2.getD 0 default).moot.kind = ObligationStep :=
      congrArg Core.Moot.kind hm
    exact absurd hk (by decide)
  · rw [(waiting_starts w hw).2.1] at hep
    exact absurd hep (by decide)
  · exact (by decide : ∀ g ∈ (stepEpisode waiting ownGeneration).2, g.kind ≠ EffectAwaitAgent) g hg hk

theorem refutes_close : ¬ CloseOnlyAtOutcome stepClose := by
  intro h
  have hf : (stepClose waiting (NewAgentAvailable 300 3)).2.getD 0 default ∈
      (stepClose waiting (NewAgentAvailable 300 3)).2 := by
    decide
  rcases h waiting (NewAgentAvailable 300 3) _ hf (by decide) with
    ⟨o, ho, -⟩ | ⟨-, -, w, ⟨-, hw | ⟨g, hg, hk, -⟩, hep, -⟩, -⟩
  · exact (by decide : ∀ o ∈ waiting.owed, False) o ho
  · rw [(waiting_starts w hw).2.1] at hep
    exact absurd hep (by decide)
  · exact (by decide : ∀ g ∈ (stepClose waiting (NewAgentAvailable 300 3)).2, g.kind ≠ EffectAwaitAgent) g hg hk

/-- info: 'Workflow.Faults.StartMootUnwithdrawn.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.StartMootUnwithdrawn.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.StartMootUnwithdrawn.refutes_episode' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_episode
/--
info: 'Workflow.Faults.StartMootUnwithdrawn.refutes_close' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_close

end Workflow.Faults.StartMootUnwithdrawn
