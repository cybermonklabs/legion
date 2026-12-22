import Cores.Workflow.StartAgentReport
import Cores.Workflow.StartAgentRelease
import Cores.Workflow.S6Judge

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
verifying), or sets the task's wait. -/
theorem awaitAgent_ids (s : State) (at_ : Core.Time) (start : Owe) (hk : s.runningAgentsKnown = true) :
    (awaitAgent s at_ start).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rcases awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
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

/-- A move back keeps the per-agent invariant: its refusal writes no task and no occupant, and its move is a move's
entry of its task at an earlier place, as a fail's return enters it. -/
theorem backward_keeps (s : State) (at_ : Core.Time) (b : Backward) (h : AgentInv s) :
    AgentInv (backward s at_ b).1 := by
  unfold backward
  split
  · exact StartAgentMove.keeps_refuse _ _ _ _ h
  · rename_i ti target hj
    have hti := (S6Judge.backwardJudge_applied hj).index
    have hmove : ∀ (X : Stepping) (n : Notice) (w : StepRecord), AgentInv X.s → ti < X.s.tasks.length →
        AgentInv (moveBack X ti target b.reason n w).s := by
      intro X n w hX hXt
      unfold moveBack
      dsimp only [Id.run, pure, bind]
      exact StartAgentMove.keeps_emit _
        (StartAgentMove.move_entry_inv _ ti _ hXt (by rfl) (hX.but _) true default b.reason _)
    have hpost : ∀ (M : Stepping) (c : Bool) (e : Effect), AgentInv M.s →
        AgentInv (if c = true then M else (emit M e).2).s := by
      intro M c e hK
      split
      · exact hK
      · exact StartAgentMove.keeps_emit _ hK
    unfold applyBackward
    dsimp only
    refine hpost _ _ _ ?_
    split
    · exact hmove _ _ _ (StartAgentMove.keeps_emit _ h) (by rw [emit_eq]; exact hti)
    · exact hmove _ _ _ h hti

/-- A lost worker's point (`keepLost`) writes the lost workers alone, which the invariant does not read. -/
theorem fixed_keepLost (st : Stepping) (l : Option LostWorker) : StartAgentMove.Fixed st.s (keepLost st l).s := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq st l
  rw [hk]
  exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- What a retry's or a lost worker's decision does keeps the per-agent invariant: a start held again is held as a
hand-off of a busy agent's start holds it (`AwaitAgentRepeat.held`, `held_keeps`), a step entered is entered as a
move's entry enters it (`StartAgentSettle.enter_keeps`), a start held for the children takes no agent, an owe or a
re-send is of a task that waits for nothing, a start already live, and the notice of a stop writes nothing the
invariant reads. -/
theorem restartOut_keeps (s : State) (at_ : Core.Time) (j : Restart) (h : AgentInv s)
    (hrh : ∀ ti start since, j = .rehold ti start since →
      AwaitAgentRepeat.Takes s start ti (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1)
    (how : ∀ o lost, j = .reowe o lost → freeTaskAt s.tasks o.task o.place = true)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason → ti < s.tasks.length) :
    AgentInv (restartOut s at_ j).1 := by
  cases j with
  | refused status code words => exact StartAgentMove.keeps_refuse _ _ _ _ h
  | nothing => exact h
  | rehold ti start since =>
    have hT := hrh ti start since rfl
    show AgentInv (AwaitAgentRepeat.held s at_ start ti _ since).s
    obtain ⟨h1, h2⟩ := held_keeps s at_ start ti _ since h.2.2 hT h.1 (apartBut_of h.2.1 _)
    refine ⟨h1, h2, ?_⟩
    unfold C5Frames.DistinctTasks
    rw [(held_fields s at_ start ti _ since hT h.1.1).1, List.map_set]
    have hti : ti < s.tasks.length := by
      have h' := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
      rw [hT.1] at h'
      exact h'.1
    have he : (s.tasks.map (·.id)).set ti ({ s.tasks.getD ti default with wait := WaitAgent }).id =
        s.tasks.map (·.id) := by
      apply List.ext_getElem (by simp)
      intro k h1' h2'
      by_cases hk : k = ti
      · subst hk
        simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti]
      · rw [List.getElem_set_ne (Ne.symm hk)]
    rw [he]
    exact h.2.2
  | reowe o lost =>
    have hl := fixed_keepLost { s, effects := [], «at» := at_ } lost
    rw [S6Judge.restartOut_reowe_eq]
    exact StartAgentMove.keeps_owe_free (hl.keeps h)
      (by rw [hl.1]; exact StartAgentMove.runsFree_wait h.2.2 (how o lost rfl))
  | resend o =>
    exact StartAgentMove.keeps_emit (st := { s, effects := [], «at» := at_ })
      { (default : Effect) with kind := EffectOweEntry, owe := { o with resent := true } } h
  | enter ti fresh reason =>
    have hti := hen ti fresh reason rfl
    have hset : s.tasks.set ti (s.tasks.getD ti default) = s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some, List.set_getElem_self]
    have hX : ({ s, effects := [], «at» := at_ } : Stepping) =
        { s := { s with tasks := s.tasks.set ti (s.tasks.getD ti default) }, effects := [], «at» := at_ } := by
      rw [hset]
    rw [S6Judge.restartOut_enter_eq]
    exact (StartAgentSettle.enter_keeps' (B := { s, effects := [], «at» := at_ }) hX rfl hti false default reason
      default h rfl).1
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact StartAgentMove.keeps_emit (S6Judge.stoppedNotice s o limit)
      ((fixed_keepLost { s, effects := [], «at» := at_ } (some lost)).keeps h)
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    let B : Stepping := { s, effects := [], «at» := at_ }
    let T := s.tasks.getD ti default
    let Q := forgetRunningAgent B T.id
    let Y := (awaitChildren Q ti T false default (S6Judge.childrenNotice s ti reason) reason).s
    change AgentInv Y
    obtain ⟨hT, hK⟩ := StartAgentRelease.awaitChildren_fields Q ti T false default (S6Judge.childrenNotice s ti reason) reason
    obtain ⟨ra, hQ⟩ := forgetRunningAgent_eq B T.id
    have ht : Y.tasks = s.tasks.set ti { T with state := TaskAwaitingChildren } := hT.trans (by
      show Q.s.tasks.set ti _ = s.tasks.set ti _
      rw [show Q = _ from hQ])
    have hk : Y.runningAgentsKnown = s.runningAgentsKnown := hK.known.trans (by
      show Q.s.runningAgentsKnown = _
      rw [show Q = _ from hQ])
    have ha : Y.ownArchitect = s.ownArchitect := hK.arch.trans (by
      show Q.s.ownArchitect = _
      rw [show Q = _ from hQ])
    have ho : Y.owed = s.owed := hK.owed.trans (by
      show Q.s.owed = _
      rw [show Q = _ from hQ])
    have hr : Y.runningAgents = forgotten s.runningAgents T.id :=
      hK.agents.trans (forget_runningAgents B T.id h.1.1)
    let X := { Y with runningAgents := s.runningAgents }
    have hX : AgentInv X := calm_keeps (StartAgentMove.calm_set ht rfl hk ha rfl
      (fun o hmem => by rw [ho] at hmem; exact hmem)
      (fun _ hl _ => absurd hl.1 awaitingChildren_ne_running)) h
    have hne : ∀ u ∈ Y.tasks, LiveTask Y u → Reserves Y u → u.id ≠ T.id := by
      intro u hu hlu hru he
      by_cases hi : ti < s.tasks.length
      · rw [ht] at hu
        rcases set_cases h.2.2 hi hu with rfl | ⟨_, hnot⟩
        · exact awaitingChildren_ne_running hlu.1
        · exact hnot he
      · have hd : T = default := by
          simp only [T, List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
        exact hru.1 (he.trans (congrArg Task.id hd))
    refine ⟨⟨hX.1.1, by rw [hr]; exact h.1.2.1.sublist (forgotten_sublist _ _), ?_⟩, ?_, hX.2.2⟩
    · intro u hu hlu hru
      have hn := hne u hu hlu hru
      obtain ⟨a, ham, hat, hac, hao⟩ := hX.1.2.2 u hu hlu hru
      refine ⟨a, by rw [hr]; exact mem_forgotten_of_ne ham (by rw [hat]; exact hn), hat, hac, ?_⟩
      have hag : agentOf Y u = agentOf X u := by
        unfold agentOf
        rw [claimOf_frame (s := Y) (s' := X) rfl u u.«at»]
        unfold startIdentity
        dsimp only [X]
        rw [hr, find?_forgotten (fun y hy => by simp [hy, Ne.symm hn])]
      rw [hag]
      exact hao
    · intro a ham b hbm hab hac hbc hla hlb
      rw [hr] at ham hbm
      exact hX.2.1 a (mem_forgotten ham) b (mem_forgotten hbm) hab hac hbc hla hlb

/-- A retry keeps the per-agent invariant. -/
theorem retry_keeps (s : State) (at_ : Core.Time) (r : Retry) (h : AgentInv s) : AgentInv (retry s at_ r).1 := by
  unfold retry
  refine restartOut_keeps s at_ _ h (fun ti start since hj => ?_)
    (fun o lost hj => (S6Judge.retryJudge_owes (Or.inl hj)).1)
    (fun ti fresh reason hj => (S6Judge.retryJudge_enter hj).index)
  have hr := S6Judge.retryJudge_rehold hj
  refine ⟨?_, ?_, hr.place.symm, hr.running, hr.startRole.symm, hr.phase.symm, by rw [hr.place, hr.claim]⟩
  · rw [hr.task]
    exact SettleFrame.taskIndex_nodup h.2.2 hr.index
  · rw [hr.place]
    exact Prod.ext rfl hr.onLine

/-- A lost worker keeps the per-agent invariant. -/
theorem workerLost_keeps (s : State) (at_ : Core.Time) (w : WorkerLost) (h : AgentInv s) :
    AgentInv (workerLost s at_ w).1 := by
  unfold workerLost
  exact restartOut_keeps s at_ _ h
    (fun ti start since hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
    (fun o lost hj => (S6Judge.workerLostJudge_reowe hj).1)
    (fun ti fresh reason hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))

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
  by_cases h9 : (e.kind == EventBackward) = true
  · rw [if_pos h9]; exact backward_keeps s e.«at» e.backward h
  rw [if_neg h9]
  by_cases h10 : (e.kind == EventRetry) = true
  · rw [if_pos h10]; exact retry_keeps s e.«at» e.retry h
  rw [if_neg h10]
  by_cases h11 : (e.kind == EventWorkerLost) = true
  · rw [if_pos h11]; exact workerLost_keeps s e.«at» e.workerLost h
  rw [if_neg h11]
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
