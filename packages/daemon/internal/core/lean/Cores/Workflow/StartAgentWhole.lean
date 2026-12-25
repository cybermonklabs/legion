import Cores.Workflow.StartAgentReport
import Cores.Workflow.StartAgentRelease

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

/-- A hand-off keeps the tasks' ids: it changes nothing, owes the start, takes a merge already made (its task to
verifying), sets the task's wait, or hands a group's start to its members, which writes no task. -/
theorem awaitAgent_ids (s : State) (at_ : Core.Time) (start : Owe) (hk : s.runningAgentsKnown = true) :
    (awaitAgent s at_ start).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rcases awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, -, h⟩ | ⟨ti, stp, since, hT, -, -, h⟩ |
      ⟨ti, stp, -, hg, h⟩ <;> rw [h]
  · by_cases hstp : stp.phase = Merging
    · rcases (owes_merge_fields s at_ start ti stp hstp).2.2.2.1 with h' | h'
      · rw [h']
      · have hidx : (taskIndex s.tasks (s.tasks.getD ti default).id).1 = ti := by
          have hf := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
          rw [hT.1] at hf
          rw [hf.2.2, hT.1]
        rw [h', hidx]
        exact C5Frames.map_id_set rfl
    · rw [(owes_fields s at_ start ti stp hstp).1]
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
  · exact congrArg (List.map (·.id)) (handGroup_tasks s at_ ti start hg)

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

/-- Every event the copy's `step` takes keeps the per-agent invariant, the merger's hand-off among them, from a state
that meets the reload premise (`RunsBacked`), where the step's ids do not wrap (`IdsPositive` from a last id at or
above 0; `StepKeepsOneLiveStart`). -/
theorem step_keeps_inv (s : State) (e : Event) (h : AgentInv s) (hback : RunsBacked s)
    (hpos : IdsPositive (step s e).2) (h0 : 0 ≤ s.lastEffect) : AgentInv (step s e).1 := by
  unfold step at hpos ⊢
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1]; exact report_keeps s e.«at» e.report h
  rw [if_neg h1] at hpos ⊢
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact delivered_keeps s e.effect h
  rw [if_neg h2] at hpos ⊢
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3]; exact pullRequest_keeps s e.«at» e.pullRequest h
  rw [if_neg h3] at hpos ⊢
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_keeps s e.«at» e.agentGeneration none h
  rw [if_neg h4] at hpos ⊢
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5] at hpos ⊢; exact awaitAgent_keeps s e.«at» e.agentStart h hpos h0
  rw [if_neg h5] at hpos ⊢
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6]; exact settle_keeps s e.«at» h
  rw [if_neg h6] at hpos ⊢
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_keeps s e.«at» e.starting h
  rw [if_neg h7] at hpos ⊢
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_keeps s e.«at» s.generation (some e.point) h
  rw [if_neg h8]
  exact h

/-- At most one live start per agent after every event the copy's `step` takes from a state that meets the
invariant and the reload premise, where its ids do not wrap: the whole step, the merger's hand-off included. -/
theorem step_keeps_one_live_start : StepKeepsOneLiveStart step :=
  fun s e h hb hpos h0 => (step_keeps_inv s e h hb hpos h0).one

/-! ## Facts as Go's runner applies them

Go's runner applies each fact on its own load of the record: one `Load`, one `ComposedStep`, one `SaveAt`
(`corerun/apply.go:186-202`). The composed step calls the workflow core's `Step` at most once: a workflow event goes to
its issue's `Step` once (`core/daemon/workflow.go:86-100`), and a table point answers at most one work point
(`core/daemon/table.go:375`), which goes to the core once (`core/daemon/workflow.go:135-150`). A carrier that applies to
the issue again in the same transaction goes through the same `apply`, on its own load (`corerun/apply.go:212-215`).
So the copy's raw run of events, which steps each state the last step left (`DeliveredSiblingAlias`,
StartAgentRelease.lean, refutes the per-agent claim on it), is not the runner: the runner's run reloads between facts
(`Reloaded`). -/

/-- Two states that agree on the generation, the tasks and the architect read every held start alike. -/
theorem invalidAgentWait_reload {a b : State} (hg : a.generation = b.generation) (ht : a.tasks = b.tasks)
    (ha : a.ownArchitect = b.ownArchitect) (w : AgentWaiter) : invalidAgentWait a w = invalidAgentWait b w := by
  have hc : ∀ t p, claimOf a t p = claimOf b t p := fun t p => by unfold claimOf; rw [ha]
  unfold invalidAgentWait
  rw [hg, ht]
  simp only [hc]

/-- The reload between two facts (Main's choice (2), 2026-12-21): `loaded` is the state the next fact loads from the
record that the fact leaving `saved` wrote (its save and its carriers). It keeps:

* the tasks, the owed starts (the runner's kept `owe_task` effects: `corerun/apply.go:216-229`, dropped once settled,
  `corerun/workflowcore/composed.go:180-187`), the held starts, the generation and the architect as saved; between two
  facts no writer but the core changes them (a declared simplification: a write of the engine outside the core is a
  fact this relation does not cover);
* the open runs of the record (`record.Postgres.OpenRuns`, `record/step_starts.go:689-702`): each one saved, or the run
  the `owe_task` carrier opened for a start the core owes (`corerun/workflowcore/save.go:29-30`; `record.insertRun`,
  `record/step_starts.go:581-630`) at that start's task, place and claim and the generation, a run the copy's step never
  writes into `openRuns`. A start the core owed and then closed in the same fact is a run this relation leaves out;
* the running agents of the record's running rows (`corerun/workflowcore/load.go:105-113`), which meet the loader's
  contract (`RunningSnapshot`): its occupants stand (the read takes `t.step_wait = ''` rows and no member with a live
  agent-wait obligation, `pods/pods.go:391-398`; the loader test
  `TestLoadOmitsPlannedStepsWaitingForAgentFromRunningSnapshot`) and every held start it reads is the core's own
  (`settle_inputs.go:99-157`); every occupant of a live key is one the saved state held (identity preservation);
* the reload premise (`RunsBacked`): an owed start's run stands in the record from the fact that owed it, so a start
  delivered since (its owed start closed) is still seen by the member busy read.

Every other field is the environment's: the load reads it fresh. -/
structure Reloaded (saved loaded : State) : Prop where
  tasks : loaded.tasks = saved.tasks
  owed : loaded.owed = saved.owed
  waiters : loaded.agentWaiters = saved.agentWaiters
  gen : loaded.generation = saved.generation
  arch : loaded.ownArchitect = saved.ownArchitect
  runs : ∀ r ∈ loaded.openRuns, r ∈ saved.openRuns ∨
    (r.generation = saved.generation ∧ ∃ o ∈ saved.owed, o.task = r.task ∧ o.place = r.place ∧ o.claim = r.claim)
  snapshot : RunningSnapshot loaded
  agents : ∀ a ∈ loaded.runningAgents, a.childrenHeld = false → LiveKeyId loaded a.task a.place →
    a ∈ saved.runningAgents
  backed : RunsBacked loaded

/-- A live key of the load was one of the saved state: the load keeps what a lead's live start reads, and a member's
new open run is the run of a start the saved state owes. -/
theorem Reloaded.liveKeyId {saved loaded : State} (R : Reloaded saved loaded) {id : String} {p : Int64}
    (h : LiveKeyId loaded id p) : LiveKeyId saved id p := by
  have hv : ∀ w, invalidAgentWait loaded w = invalidAgentWait saved w := invalidAgentWait_reload R.gen R.tasks R.arch
  have hc : claimOf loaded = claimOf saved := by
    funext t q
    unfold claimOf
    rw [R.arch]
  obtain ⟨t, ht, hid, hk, hr⟩ := h
  refine ⟨t, R.tasks ▸ ht, hid, ?_, ?_⟩
  · rcases hk with ⟨hp, hl⟩ | hm
    · unfold LiveTask at hl
      obtain ⟨h1, h2, h3, h4⟩ := hl
      refine Or.inl ⟨hp, ?_⟩
      unfold LiveTask
      refine ⟨h1, h2, h3, ?_⟩
      rcases h4 with ⟨hw, hnw⟩ | ⟨o, ho, o1, o2, o3⟩
      · refine Or.inl ⟨hw, ?_⟩
        rintro ⟨w, hw', w1, w2, w3⟩
        exact hnw ⟨w, R.waiters ▸ hw', w1, w2, (hv w).trans w3⟩
      · exact Or.inr ⟨o, R.owed ▸ ho, o1, o2, o3⟩
    · unfold MemberLive at hm
      obtain ⟨hne, hms, htk, hrun⟩ := hm
      refine Or.inr ?_
      unfold MemberLive
      refine ⟨hne, hms, htk, ?_⟩
      rcases hrun with ⟨r, hr', r1, r2, r3⟩ | ⟨o, ho, o1, o2⟩
      · rcases R.runs r hr' with hs | ⟨-, o, ho, o1, o2, -⟩
        · exact Or.inl ⟨r, hs, r1, r2.trans R.gen, r3⟩
        · exact Or.inr ⟨o, ho, o1.trans r1, o2.trans r3⟩
      · exact Or.inr ⟨o, R.owed ▸ ho, o1, o2⟩
  · unfold ReservesAt at hr ⊢
    rw [← hc]
    exact hr

/-- A reload of a state that meets the invariant meets it: the loader's contract by the load, the separation of live
keys by the saved state's (every live key of the load was one of the saved state, held by the same occupant), and
distinct tasks by the tasks kept. -/
theorem reload_keeps {saved loaded : State} (h : AgentInv saved) (R : Reloaded saved loaded) : AgentInv loaded := by
  refine ⟨R.snapshot, ?_, ?_⟩
  · intro a ha b hb hab hac hbc hla hlb
    exact h.2.1 a (R.agents a ha hac hla) b (R.agents b hb hbc hlb) hab hac hbc (R.liveKeyId hla) (R.liveKeyId hlb)
  · unfold C5Frames.DistinctTasks
    rw [R.tasks]
    exact h.2.2

/-- A run of facts as Go's runner applies them: each fact steps a fresh load (`Reloaded`) of what the fact before it
saved, from a last id at or above 0, and leaves effects of ids above 0 (`IdsPositive`): no id of the run wraps. -/
inductive FactRun : State → List Event → State → Prop
  | nil (s : State) : FactRun s [] s
  | cons {s l t : State} {e : Event} {es : List Event} (hpos : IdsPositive (step s e).2) (h0 : 0 ≤ s.lastEffect)
      (hr : Reloaded (step s e).1 l) (rest : FactRun l es t) : FactRun s (e :: es) t

/-- At any time: every state a run of facts reaches, as Go's runner applies them (`FactRun`: each fact on a fresh load
of what the fact before it saved), from a load that meets the invariant and the reload premise, meets the invariant,
so at most one live start per agent stands there. The copy's raw run of events, which steps each state the last step
left, is no such run (`DeliveredSiblingAlias`). -/
theorem run_keeps_one_live_start {s t : State} {es : List Event} (h : AgentInv s) (hb : RunsBacked s)
    (hr : FactRun s es t) : AgentInv t ∧ OneLiveStartPerAgent t := by
  revert h hb
  induction hr with
  | nil s => exact fun h _ => ⟨h, h.one⟩
  | cons hpos h0 hr _ ih => exact fun h hb => ih (reload_keeps (step_keeps_inv _ _ h hb hpos h0) hr) hr.backed

/-- info: 'Workflow.step_keeps_inv' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_inv
/-- info: 'Workflow.step_keeps_one_live_start' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_one_live_start
/-- info: 'Workflow.run_keeps_one_live_start' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_one_live_start
/-- info: 'Workflow.awaitAgent_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps

end Workflow
