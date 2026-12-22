import Cores.Workflow.C5Starts
import Cores.Workflow.DoneKept
import Cores.Workflow.StartAgentGroup
import Cores.Workflow.StartRunFrame

/-!
# At most one live start per agent at any time

The per-agent invariant `AgentInv` (the loader's contract `RunningSnapshot`, the occupants of live starts apart, and
tasks of distinct ids) holds after every event the copy's `step` takes from a state where it holds, so
`OneLiveStartPerAgent` holds at every state a run of the copy reaches from one that meets the contract
(`step_keeps_one_live_start`). The merger's hand-off is among those events: a merge reserves no agent, so its
hand-off owes the start, takes a merge already made (row 5's rule) or finds the merge in the issue's base, and
starts no live start of an agent (`owes_merge_keeps`). So on this core the guarantee says nothing of a merger's agent
(`MergerHandOff`, `StartAgentExclusive.lean`), until p-several-merges, where a merge reserves its merger's agent.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep
open Progress (IdsPositive)

/-- A step can remove an open run but cannot change the line that distinguishes retro from numbered places. -/
theorem step_keeps_retro_open_off_step_places (s : State) (e : Event)
    (hd : C5Frames.DistinctTasks s) (h : HeldRelease.RetroOpenOffStepPlaces s) :
    HeldRelease.RetroOpenOffStepPlaces (step s e).1 := by
  intro r hr hRetro t ht hTask
  have hOldRun : r ∈ s.openRuns := (step_runs_sublist s e).1.subset hr
  have hLine : (t.id, t.line) ∈ DoneKept.idsLines (step s e).1 := List.mem_map.2 ⟨t, ht, rfl⟩
  rw [DoneKept.step_keeps_tasks s e hd] at hLine
  obtain ⟨u, hu, he⟩ := List.mem_map.1 hLine
  have hId : u.id = r.task := (congrArg Prod.fst he).trans hTask
  have hEq : t.line = u.line := (congrArg Prod.snd he).symm
  rw [isStepPlace_congr hEq]
  exact h r hOldRun hRetro u hu hId

/-- A hand-off keeps the task IDs. Starting a worker clears its wait, taking a merge makes its task verifying,
and holding a worker start marks the task waiting; those task updates keep the ID. -/
theorem awaitAgent_ids (s : State) (at_ : Core.Time) (start : Owe) (hk : s.runningAgentsKnown = true) :
    (awaitAgent s at_ start).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rcases awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, -, h⟩ | ⟨ti, stp, since, hT, -, -, h⟩ |
      ⟨ti, stp, -, hg, h⟩ <;> rw [h]
  · by_cases hstp : stp.phase = Merging
    · rcases (owes_merge_fields s at_ start ti stp hstp).2.2.2.1 with h' | h'
      · split at h'
        · rw [h', putTask, C5Frames.map_id_set rfl]
        · rw [h']
      · have hidx : (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti := by
          have hf := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
          rw [hT.1] at hf
          rw [hf.2.2, hT.1]
        rw [h', hidx]
        exact C5Frames.map_id_set rfl
    · rw [(owes_fields s at_ start ti stp hstp).1, putTask, C5Frames.map_id_set rfl]
  · rw [(held_fields s at_ start ti stp since hT hk).1, List.map_set]
    have hti : ti < s.tasks.length := by
      have h := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
      rw [hT.1] at h
      exact h.1
    apply List.ext_getElem (by simp)
    intro j h1 h2
    by_cases hj : j = ti
    · subst hj
      simp [List.getElem?_eq_getElem hti]
    · rw [List.getElem_set_ne (Ne.symm hj)]
  · have ht := handGroup_tasks s at_ ti start hg
    split at ht
    · rw [ht, putTask, C5Frames.map_id_set rfl]
    · rw [ht]

/-- A hand-off keeps the per-agent invariant, under the copy's id contract (`handoff_keeps_one_live_start`). -/
theorem awaitAgent_keeps (s : State) (at_ : Core.Time) (start : Owe) (h : AgentInv s)
    (hpos : IdsPositive (awaitAgent s at_ start).2) (h0 : 0 ≤ s.lastEffect) :
    AgentInv (awaitAgent s at_ start).1 := by
  have he : (NewAwaitAgent at_ start).kind = EventAwaitAgent := rfl
  have hstep : step s (NewAwaitAgent at_ start) = awaitAgent s at_ start := step_awaitAgent_eq he
  obtain ⟨h1, h2, -⟩ := handoff_keeps_one_live_start s (NewAwaitAgent at_ start) he h.2.2 h.1 h.2.1
    (by rw [hstep]; exact hpos) h0
  rw [hstep] at h1 h2
  refine ⟨h1, h2, ?_⟩
  unfold C5Frames.DistinctTasks
  rw [awaitAgent_ids s at_ start h.1.1]
  exact h.2.2

/-- Each step preserves the per-agent invariant when effect ids do not wrap and input waits use ids already minted. -/
theorem step_keeps_inv (s : State) (e : Event) (h : AgentInv s) (hpos : IdsPositive (step s e).2)
    (h0 : 0 ≤ s.lastEffect) (hminted : ∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) : AgentInv (step s e).1 := by
  have h0' : 0 ≤ s.lastEffect.toInt := by
    simpa only [Int64.toInt_zero] using Int64.le_iff_toInt_le.1 h0
  unfold step at hpos ⊢
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1] at hpos ⊢; exact report_keeps s e.«at» e.report h h0' hpos
  rw [if_neg h1] at hpos ⊢
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact delivered_keeps s e.effect h
  rw [if_neg h2] at hpos ⊢
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3] at hpos ⊢; exact pullRequest_keeps s e.«at» e.pullRequest h h0' hminted hpos
  rw [if_neg h3] at hpos ⊢
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_keeps s e.«at» e.agentGeneration none h
  rw [if_neg h4] at hpos ⊢
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5] at hpos ⊢; exact awaitAgent_keeps s e.«at» e.agentStart h hpos h0
  rw [if_neg h5] at hpos ⊢
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6] at hpos ⊢; exact settle_keeps s e.«at» h h0' hpos
  rw [if_neg h6] at hpos ⊢
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_keeps s e.«at» e.starting h
  rw [if_neg h7] at hpos ⊢
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_keeps s e.«at» s.generation (some e.point) h
  rw [if_neg h8]
  exact h

/-- At most one live start per agent after each whole step, including a merger's hand-off. -/
theorem step_keeps_one_live_start : StepKeepsOneLiveStart step :=
  fun s e h hpos h0 hminted => (step_keeps_inv s e h hpos h0 hminted).one

/-- The state a run of events leaves. -/
def runFrom (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

/-- Each event of the run starts from a nonnegative last id and emits positive ids. -/
def RunIdsPositive : State → List Event → Prop
  | _, [] => True
  | s, e :: es => IdsPositive (step s e).2 ∧ 0 ≤ s.lastEffect ∧ RunIdsPositive (step s e).1 es

/-- The initial episode bound holds at each later step because `step_keeps_idsBelow` preserves it. -/
theorem run_keeps_one_live_start (s : State) (es : List Event) (h : AgentInv s) (hp : RunIdsPositive s es)
    (hminted : ∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect) :
    AgentInv (runFrom s es) ∧ OneLiveStartPerAgent (runFrom s es) := by
  induction es generalizing s with
  | nil => exact ⟨h, h.one⟩
  | cons e es ih =>
    have h0 : 0 ≤ s.lastEffect.toInt := by
      simpa only [Int64.toInt_zero] using Int64.le_iff_toInt_le.1 hp.2.1
    exact ih (step s e).1 (step_keeps_inv s e h hp.1 hp.2.1 hminted) hp.2.2
      (step_keeps_idsBelow s e hminted h0 hp.1)

/-- info: 'Workflow.step_keeps_retro_open_off_step_places' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_retro_open_off_step_places
/-- info: 'Workflow.step_keeps_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_inv
/-- info: 'Workflow.step_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_one_live_start
/-- info: 'Workflow.run_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_one_live_start
/-- info: 'Workflow.awaitAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps

end Workflow
