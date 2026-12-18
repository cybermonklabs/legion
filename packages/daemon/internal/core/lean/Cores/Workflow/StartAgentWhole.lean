import Cores.Workflow.StartAgentReport
import Cores.Workflow.StartAgentRelease

/-!
# At most one live start per agent at any time

The per-agent invariant `AgentInv` (the loader's contract `RunningSnapshot`, the occupants of live starts apart, and
tasks of distinct ids) holds after every event the copy's `step` takes from a state where it holds, so
`OneLiveStartPerAgent` holds at every state a run of the copy reaches from one that meets the contract
(`step_keeps_one_live_start`). The merger's start is left out of the hand-off: a merge reserves no agent, and its
hand-off may take a merge already made, which is row 5's rule.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep

/-- A hand-off keeps the tasks' ids: it changes nothing, owes the start, or sets the task's wait. -/
theorem awaitAgent_ids (s : State) (at_ : Core.Time) (start : Owe) (hm : start.phase ≠ Merging)
    (hk : s.runningAgentsKnown = true) :
    (awaitAgent s at_ start).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rcases awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · have hstp : stp.phase ≠ Merging := by rw [hT.2.2.2.2.2.1]; exact hm
    rw [(owes_fields s at_ start ti stp hstp).1]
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

/-- A hand-off keeps the per-agent invariant. -/
theorem awaitAgent_keeps (s : State) (at_ : Core.Time) (start : Owe) (hm : start.phase ≠ Merging)
    (h : AgentInv s) : AgentInv (awaitAgent s at_ start).1 := by
  have he : (NewAwaitAgent at_ start).kind = EventAwaitAgent := rfl
  have hstep : step s (NewAwaitAgent at_ start) = awaitAgent s at_ start := step_awaitAgent_eq he
  obtain ⟨h1, h2, -⟩ := handoff_keeps_one_live_start s (NewAwaitAgent at_ start) he h.2.2 hm h.1 h.2.1
  rw [hstep] at h1 h2
  refine ⟨h1, h2, ?_⟩
  unfold C5Frames.DistinctTasks
  rw [awaitAgent_ids s at_ start hm h.1.1]
  exact h.2.2

/-- A change that clears only the waits of tasks that wait for their agent at no step of their line, keeps the
occupants, the agents known and the architect, and owes no task that was not owed, is calm: a cleared task stands at no
step, so it reserves no agent. -/
theorem calm_of_cleared {X Y : State} (ht : TasksCleared X.tasks Y.tasks)
    (hk : Y.runningAgentsKnown = X.runningAgentsKnown) (ha : Y.ownArchitect = X.ownArchitect)
    (hr : Y.runningAgents = X.runningAgents) (ho : ∀ o ∈ Y.owed, o ∈ X.owed) : StartAgentStep.Calm X Y := by
  refine ⟨hk, ha, hr, ht.ids, fun u hu hl hres => ?_⟩
  obtain ⟨a, haX, hc⟩ := ht.mem hu
  rcases hc with rfl | ⟨-, -, hs, rfl⟩
  · obtain ⟨h1, h2, h3⟩ := hl
    refine ⟨u, haX, rfl, rfl, rfl, rfl, h1, h2, ?_⟩
    rcases h3 with h3 | ⟨o, hoY, h4⟩
    · exact Or.inl h3
    · exact Or.inr ⟨o, ho o hoY, h4⟩
  · exact absurd (hs.symm.trans hres.2.1) (by decide)

/-- The boot's adoption of the legacy waits keeps the per-agent invariant: it writes no running agent, owes no task
(`adopt_frame`), and clears only waits of tasks at no step of their line, so the change is calm. -/
theorem adopt_keeps (s : State) (at_ : Core.Time) (h : AgentInv s) : AgentInv (adoptLegacyAgentWaits s at_).1 := by
  obtain ⟨ts, ow, ws, L, hs, hsub, htc⟩ := adopt_frame s at_
  refine calm_keeps (calm_of_cleared ?_ ?_ ?_ ?_ ?_) h <;> rw [hs]
  · exact htc
  · exact hsub

/-- Every event the copy's `step` takes keeps the per-agent invariant, the merger's hand-off left out. -/
theorem step_keeps_inv (s : State) (e : Event) (h : AgentInv s)
    (hm : e.kind = EventAwaitAgent → e.agentStart.phase ≠ Merging) : AgentInv (step s e).1 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1]; exact report_keeps s e.«at» e.report h
  rw [if_neg h1]
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact delivered_keeps s e.effect h
  rw [if_neg h2]
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3]; exact pullRequest_keeps s e.«at» e.pullRequest h
  rw [if_neg h3]
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_keeps s e.«at» e.agentGeneration none h
  rw [if_neg h4]
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5]; exact awaitAgent_keeps s e.«at» e.agentStart (hm (by simpa using h5)) h
  rw [if_neg h5]
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6]; exact settle_keeps s e.«at» h
  rw [if_neg h6]
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_keeps s e.«at» e.starting h
  rw [if_neg h7]
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_keeps s e.«at» s.generation (some e.point) h
  rw [if_neg h8]
  by_cases h9 : (e.kind == EventAdoptLegacyAgentWaits) = true
  · rw [if_pos h9]; exact adopt_keeps s e.«at» h
  rw [if_neg h9]
  exact h

/-- At most one live start per agent after every event the copy's `step` takes from a state that meets the
invariant: the whole step, with nothing left out but the merger's hand-off. -/
theorem step_keeps_one_live_start : StepKeepsOneLiveStart step :=
  fun s e h hm => (step_keeps_inv s e h hm).one

/-- The state a run of events leaves. -/
def runFrom (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

/-- At any time: every state a run of the copy reaches from one that meets the invariant keeps it, so at most one
live start per agent stands there. -/
theorem run_keeps_one_live_start (s : State) (es : List Event) (h : AgentInv s)
    (hm : ∀ e ∈ es, e.kind = EventAwaitAgent → e.agentStart.phase ≠ Merging) :
    AgentInv (runFrom s es) ∧ OneLiveStartPerAgent (runFrom s es) := by
  induction es generalizing s with
  | nil => exact ⟨h, h.one⟩
  | cons e es ih =>
    have h' := step_keeps_inv s e h (hm e (List.mem_cons_self))
    exact ih (step s e).1 h' (fun x hx => hm x (List.mem_cons_of_mem _ hx))

/-- info: 'Workflow.step_keeps_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_inv
/-- info: 'Workflow.step_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_one_live_start
/-- info: 'Workflow.run_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_one_live_start
/-- info: 'Workflow.awaitAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps

end Workflow
