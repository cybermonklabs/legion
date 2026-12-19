import Cores.Workflow.StartAgentReport
import Cores.Workflow.StartAgentRelease

/-!
# At most one live start per agent at any time

The per-agent invariant `AgentInv` (the loader's contract `RunningSnapshot`, the occupants of live starts apart, and
tasks of distinct ids) holds after every event the copy's `step` takes from a state where it holds, so
`OneLiveStartPerAgent` holds at every state a run of the copy reaches from one that meets the contract
(`step_keeps_one_live_start`). The merger's hand-off is among those events: a merge reserves its merger's agent as any
step reserves its own (LEGION's rule of 2026-12-18, agreed 03:02Z), so two merges of one plan under one merger agent
get one live start at a time, with no contract on how many tasks a plan merges.
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep

/-- A hand-off keeps the tasks' ids: it changes nothing, owes the start, takes a merge already made (its task to
verifying or done), or sets the task's wait. -/
theorem awaitAgent_ids (s : State) (at_ : Core.Time) (start : Owe) (hk : s.runningAgentsKnown = true) :
    (awaitAgent s at_ start).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rcases awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · by_cases hm : stp.phase = Merging
    · have hm' : (stp.phase == Merging) = true := by rw [hm]; rfl
      by_cases hx : (takesMergeAtMove s (s.tasks.getD ti default) || ((s.tasks.getD ti default).pullState ==
          PullRequestMerged && (s.tasks.getD ti default).pullMergedIntoIssueBase)) = true
      · rcases (owes_taken_fields s at_ start ti stp hm hx).2.2.2.1 with ⟨h', -⟩ | ⟨x, -, h'⟩
        · rw [h']
        · have hidx : (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti := by
            have hf := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
            rw [hT.1] at hf
            rw [hf.2.2, hT.1]
          rw [h', hidx]
          exact C5Frames.map_id_set rfl
      · obtain ⟨h1, h2⟩ := merge_answers _ _ _ hx
        rw [(owes_fields s at_ start ti stp (by rw [hm', Bool.true_and]; exact h1)
          (by rw [hm', Bool.true_and]; exact h2)).1]
    · have hm' : (stp.phase == Merging) = false := by simpa using hm
      rw [(owes_fields s at_ start ti stp (by rw [hm']; rfl) (by rw [hm']; rfl)).1]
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
theorem awaitAgent_keeps (s : State) (at_ : Core.Time) (start : Owe) (h : AgentInv s) :
    AgentInv (awaitAgent s at_ start).1 := by
  have he : (NewAwaitAgent at_ start).kind = EventAwaitAgent := rfl
  have hstep : step s (NewAwaitAgent at_ start) = awaitAgent s at_ start := step_awaitAgent_eq he
  obtain ⟨h1, h2, -⟩ := handoff_keeps_one_live_start s (NewAwaitAgent at_ start) he h.2.2 h.1 h.2.1
  rw [hstep] at h1 h2
  refine ⟨h1, h2, ?_⟩
  unfold C5Frames.DistinctTasks
  rw [awaitAgent_ids s at_ start h.1.1]
  exact h.2.2

/-- Every event the copy's `step` takes keeps the per-agent invariant, the merger's hand-off among them. -/
theorem step_keeps_inv (s : State) (e : Event) (h : AgentInv s) : AgentInv (step s e).1 := by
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
  · rw [if_pos h5]; exact awaitAgent_keeps s e.«at» e.agentStart h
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
  exact h

/-- At most one live start per agent after every event the copy's `step` takes from a state that meets the
invariant: the whole step, the merger's hand-off included. -/
theorem step_keeps_one_live_start : StepKeepsOneLiveStart step :=
  fun s e h => (step_keeps_inv s e h).one

/-- The state a run of events leaves. -/
def runFrom (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

/-- At any time: every state a run of the copy reaches from one that meets the invariant keeps it, so at most one
live start per agent stands there. -/
theorem run_keeps_one_live_start (s : State) (es : List Event) (h : AgentInv s) :
    AgentInv (runFrom s es) ∧ OneLiveStartPerAgent (runFrom s es) := by
  induction es generalizing s with
  | nil => exact ⟨h, h.one⟩
  | cons e es ih => exact ih (step s e).1 (step_keeps_inv s e h)

/-- info: 'Workflow.step_keeps_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_inv
/-- info: 'Workflow.step_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_one_live_start
/-- info: 'Workflow.run_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_one_live_start
/-- info: 'Workflow.awaitAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps

end Workflow
