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

private theorem clearOwedHandOffWait_ids (st : Stepping) (ti from_ : Nat) :
    (clearOwedHandOffWait st ti from_).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  unfold clearOwedHandOffWait
  dsimp only
  split
  · exact C5Frames.map_id_set rfl
  · rfl

private theorem handGroup_ids (st : Stepping) (ti : Nat) (start : Owe)
    (hg : grouped (st.s.tasks.getD ti default) = true) :
    (handGroup st ti start).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let t := st.s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  have hpre : pre.s.tasks = st.s.tasks := by
    unfold pre handGroupPreflight
    dsimp only
    have h := (StartAgentSettle.endOverRuns_withdrawn_scoped st none
      (fun r => r.task == t.id && places.contains r.place)).1
    split
    · rw [mootOwed_eq]
      exact h
    · exact h
  have hmembers (carried : Owe) :
      (handMembers ti carried places { pre with carry := carried.groupReports }).s.tasks = st.s.tasks := by
    refine (Rows.handMembers_tasks ti carried places _ ?_).trans hpre
    intro p hp
    change isStepPlace (pre.s.tasks.getD ti default) p = true
    rw [hpre]
    exact mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp
  unfold handGroup
  dsimp only
  rw [clearOwedHandOffWait_ids, hmembers]

/-- A hand-off can set or clear a task's wait but keeps every task's id. -/
theorem awaitAgent_ids (s : State) (at_ : Core.Time) (start : Owe) (hk : s.runningAgentsKnown = true) :
    (awaitAgent s at_ start).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rcases awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, -, h⟩ | ⟨ti, stp, since, hT, -, -, h⟩ |
      ⟨ti, stp, -, hg, h⟩ <;> rw [h]
  · let t := s.tasks.getD ti default
    have hfind : (taskIndex s.tasks start.task).2 = true := by rw [hT.1]
    have hid : t.id = start.task := by
      have hf := C5Frames.taskIndex_found hfind
      rw [hT.1] at hf
      exact hf.2.2
    have hidx : taskIndex s.tasks t.id = (ti, true) := by rw [hid, hT.1]
    have hf := SettleFrame.frame_enterReady { s, effects := [], «at» := at_, carry := start.groupReports }
      t stp start.claim start.movedBack start.report start.reason default true start.failed ti hidx (fresh := start.fresh)
    simpa only [AwaitAgentRepeat.owes, clearOwedHandOffWait_ids] using hf.1.2.2.1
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
  · exact handGroup_ids _ ti start hg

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

private theorem moveBack_cases (x : Stepping) (ti : Nat) (target : Int64) (reason : String) (ended : Notice)
    (worked : StepRecord) :
    let old := x.s.tasks.getD ti default
    let t := { old with wait := "", «at» := target, pass := old.pass + 1 }
    let step := { worked with result := ResultFailed, returnedTo := target }
    let put (q : Stepping) := { q with s.tasks := putTask q.s.tasks ti t }
    moveBack x ti target reason ended worked =
      (emit (enter (put x) t true default reason ended) { (default : Effect) with kind := EffectEndStep, step }).2 ∨
    ∃ generation : Int64, moveBack x ti target reason ended worked =
      enter (put (emit x { (default : Effect) with kind := EffectEndStep,
        step := { step with generation } }).2) t true default reason ended := by
  let old := x.s.tasks.getD ti default
  let t := { old with wait := "", «at» := target, pass := old.pass + 1 }
  let step := { worked with result := ResultFailed, returnedTo := target }
  unfold moveBack
  dsimp only [Id.run, pure, bind]
  generalize (if (isStepPlace old old.«at» && isStepPlace old target && groupStart old == groupStart (memberView old target)) &&
      grouped t && x.s.generation != 0 then
        x.s.openRuns.find? (fun r => r.generation == x.s.generation && r.claim == step.claim && namesRun step r)
      else none) = named
  cases named with
  | none => exact Or.inl rfl
  | some r => exact Or.inr ⟨r.generation, rfl⟩

/-- A move back keeps the per-agent invariant: its refusal writes no task and no occupant, and its move is a move's
entry of its task at an earlier place, as a fail's return enters it. -/
theorem backward_keeps (s : State) (at_ : Core.Time) (b : Backward) (h : AgentInv s)
    (hpos : IdsPositive (backward s at_ b).2) (h0 : 0 ≤ s.lastEffect) :
    AgentInv (backward s at_ b).1 := by
  revert hpos
  unfold backward
  split
  · intro _
    exact StartAgentMove.keeps_refuse _ _ _ _ h
  · rename_i ti target hj
    have hti := (S6Judge.backwardJudge_applied hj).index
    have grows : ∀ (X : Stepping) (n : Notice) (w : StepRecord),
        ProgressEntry.Grows X (moveBack X ti target b.reason n w) := by
      intro X n w
      rcases moveBack_cases X ti target b.reason n w with he | ⟨_, he⟩
      · rw [he]
        exact ((ProgressEntry.grows_putTask _ _ _).trans (ProgressEntry.grows_enter _ _ _ _ _ _)).trans
          (ProgressEntry.grows_emit _ _)
      · rw [he]
        exact ((ProgressEntry.grows_emit _ _).trans (ProgressEntry.grows_putTask _ _ _)).trans
          (ProgressEntry.grows_enter _ _ _ _ _ _)
    have hmove : ∀ (X : Stepping) (n : Notice) (w : StepRecord), AgentInv X.s → ti < X.s.tasks.length →
        0 ≤ X.s.lastEffect.toInt → IdsPositive (moveBack X ti target b.reason n w).effects →
        AgentInv (moveBack X ti target b.reason n w).s := by
      intro X n w hX hXt hX0 hp
      rcases moveBack_cases X ti target b.reason n w with he | ⟨_, he⟩
      · rw [he] at hp ⊢
        exact StartAgentMove.keeps_emit _
          (StartAgentMove.entry_inv X X _ ti _ hXt rfl (hX.but _) true default b.reason n hX0
            (ProgressEntry.Grows.refl _) (ProgressEntry.grows_emit _ _) hp)
      · rw [he] at hp ⊢
        exact StartAgentMove.entry_inv X (emit X _).2 _ ti _ hXt rfl
          ((StartAgentMove.keeps_emit _ hX).but _) true default b.reason n hX0
          (ProgressEntry.grows_emit _ _) (ProgressEntry.Grows.refl _) hp
    have hpost : ∀ (M : Stepping) (c : Bool) (e : Effect),
        (IdsPositive M.effects → AgentInv M.s) →
        IdsPositive (if c = true then M else (emit M e).2).effects →
        AgentInv (if c = true then M else (emit M e).2).s := by
      intro M c e hM hp
      by_cases hc : c = true
      · rw [if_pos hc] at hp ⊢
        exact hM hp
      · rw [if_neg hc] at hp ⊢
        exact StartAgentMove.keeps_emit e (hM (StartAgentMove.idsPositive_of_grows (ProgressEntry.grows_emit _ _) hp))
    intro hpos
    unfold applyBackward at hpos ⊢
    dsimp only at hpos ⊢
    refine hpost _ _ _ ?_ hpos
    intro hp
    split
    · rename_i hc
      rw [if_pos hc] at hp
      exact hmove _ _ _ (StartAgentMove.keeps_emit _ h) (by rw [emit_eq]; exact hti)
        (StartAgentMove.counter (ProgressEntry.grows_emit _ _) h0
          (StartAgentMove.idsPositive_of_grows (grows _ _ _) hp)) hp
    · rename_i hc
      rw [if_neg hc] at hp
      exact hmove _ _ _ h hti h0 hp


/-- A lost worker's point (`keepLost`) writes the lost workers alone, which the invariant does not read. -/
theorem fixed_keepLost (st : Stepping) (l : Option LostWorker) : StartAgentMove.Fixed st.s (keepLost st l).s := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq st l
  rw [hk]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- What a retry's or a lost worker's decision does keeps the per-agent invariant: a start held again is held as a
hand-off of a busy agent's start holds it (`AwaitAgentRepeat.held`, `held_keeps`), a step entered is entered as a
move's entry enters it (`StartAgentSettle.enter_keeps`), a start held for the children is no live start
(`StartAgentSettle.awaitChildren_calm`), an owe or a re-send is of a task that waits for nothing, a start already live,
and the notice of a stop writes nothing the invariant reads. -/
theorem restartOut_keeps (s : State) (at_ : Core.Time) (j : Restart) (h : AgentInv s)
    (hrh : ∀ ti start since, j = .rehold ti start since →
      AwaitAgentRepeat.Takes s start ti (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1)
    (how : ∀ o lost, j = .reowe o lost → ∀ u ∈ s.tasks, u.id = o.task → u.«at» = o.place →
      u.wait = "" ∧ ¬ MemberWaitsAt s u)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason →
      ti < s.tasks.length ∧ 0 ≤ s.lastEffect ∧ IdsPositive (restartOut s at_ j).2) :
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
    refine StartAgentMove.keeps_owe_free (hl.keeps h) ?_
    intro u hu hid hat
    obtain ⟨hw, hfree⟩ := how o lost rfl u (hl.1 ▸ hu) hid hat
    exact ⟨hw, fun hwait => hfree (waits_of_eq hl.2.2.2.2.2.1.symm hl.2.2.2.2.2.2.symm hl.1.symm
      hl.2.2.1.symm u hu hwait)⟩
  | resend o =>
    exact StartAgentMove.keeps_emit (st := { s, effects := [], «at» := at_ })
      { (default : Effect) with kind := EffectOweEntry, owe := { o with resent := true } } h
  | enter ti fresh reason =>
    obtain ⟨hti, h0, hp⟩ := hen ti fresh reason rfl
    have hset : s.tasks.set ti (s.tasks.getD ti default) = s.tasks := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hti, Option.getD_some, List.set_getElem_self]
    have hX : ({ s, effects := [], «at» := at_ } : Stepping) =
        { s := { s with tasks := s.tasks.set ti (s.tasks.getD ti default) }, effects := [], «at» := at_ } := by
      rw [hset]
    rw [S6Judge.restartOut_enter_eq]
    exact (StartAgentSettle.enter_keeps' (B := { s, effects := [], «at» := at_ }) hX rfl hti false default reason
      default h rfl h0 (by rw [S6Judge.restartOut_enter_eq] at hp; exact hp)).1
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact StartAgentMove.keeps_emit (S6Judge.stoppedNotice s o limit)
      ((fixed_keepLost { s, effects := [], «at» := at_ } (some lost)).keeps h)
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact calm_keeps (StartAgentSettle.awaitChildren_calm _ ti _ false default _ reason rfl h.2.2) h

/-- A retry keeps the per-agent invariant. -/
theorem retry_keeps (s : State) (at_ : Core.Time) (r : Retry) (h : AgentInv s)
    (hpos : IdsPositive (retry s at_ r).2) (h0 : 0 ≤ s.lastEffect) : AgentInv (retry s at_ r).1 := by
  unfold retry
  refine restartOut_keeps s at_ _ h (fun ti start since hj => ?_)
    (fun o lost hj u hu hid _ => StartAgentMove.runsFree_wait h.2.2 (S6Judge.retryJudge_owes (Or.inl hj)).1 u hu hid)
    (fun ti fresh reason hj => ⟨(S6Judge.retryJudge_enter hj).index, h0, hpos⟩)
  have hr := S6Judge.retryJudge_rehold hj
  refine ⟨?_, ?_, hr.place.symm, hr.running, hr.startRole.symm, hr.phase.symm, ?_, ?_⟩
  · rw [hr.task]
    exact SettleFrame.taskIndex_nodup h.2.2 hr.index
  · rw [hr.place]
    exact Prod.ext rfl hr.onLine
  · rw [hr.place, hr.claim]
  · rw [hr.waits]
    decide


/-- A lost worker keeps the per-agent invariant. -/
theorem workerLost_keeps (s : State) (at_ : Core.Time) (w : WorkerLost) (h : AgentInv s) :
    AgentInv (workerLost s at_ w).1 := by
  unfold workerLost
  exact restartOut_keeps s at_ _ h
    (fun ti start since hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
    (fun o lost hj => StartAgentMove.workerRunsFree_wait h.2.2 (S6Judge.workerLostJudge_reowe hj).1)
    (fun ti fresh reason hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))

/-- Every event the copy's `step` takes keeps the per-agent invariant, the merger's hand-off among them, where the
step's ids do not wrap (`IdsPositive` from a last id at or above 0; `StepKeepsOneLiveStart`). -/
theorem step_keeps_inv (s : State) (e : Event) (h : AgentInv s) (hpos : IdsPositive (step s e).2)
    (h0 : 0 ≤ s.lastEffect) : AgentInv (step s e).1 := by
  unfold step at hpos ⊢
  by_cases h1 : (e.kind == EventReport) = true
  · rw [if_pos h1] at hpos ⊢; exact report_keeps s e.«at» e.report h h0 hpos
  rw [if_neg h1] at hpos ⊢
  by_cases h2 : (e.kind == EventDelivered) = true
  · rw [if_pos h2]; exact delivered_keeps s e.effect h
  rw [if_neg h2] at hpos ⊢
  by_cases h3 : (e.kind == EventPullRequest) = true
  · rw [if_pos h3] at hpos ⊢; exact pullRequest_keeps s e.«at» e.pullRequest h h0 hpos
  rw [if_neg h3] at hpos ⊢
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · rw [if_pos h4]; exact agentAvailable_keeps s e.«at» e.agentGeneration none h
  rw [if_neg h4] at hpos ⊢
  by_cases h5 : (e.kind == EventAwaitAgent) = true
  · rw [if_pos h5] at hpos ⊢; exact awaitAgent_keeps s e.«at» e.agentStart h hpos h0
  rw [if_neg h5] at hpos ⊢
  by_cases h6 : (e.kind == EventSettle) = true
  · rw [if_pos h6] at hpos ⊢; exact settle_keeps s e.«at» h h0 hpos
  rw [if_neg h6] at hpos ⊢
  by_cases h7 : (e.kind == EventSettleStart) = true
  · rw [if_pos h7]; exact settleStart_keeps s e.«at» e.starting h
  rw [if_neg h7] at hpos ⊢
  by_cases h8 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · rw [if_pos h8]; exact agentAvailable_keeps s e.«at» s.generation (some e.point) h
  rw [if_neg h8] at hpos ⊢
  by_cases h9 : (e.kind == EventSignOff) = true
  · rw [if_pos h9] at hpos ⊢; exact signOff_keeps s e.«at» e.signOffTask h h0 hpos
  rw [if_neg h9] at hpos ⊢
  by_cases h10 : (e.kind == EventBackward) = true
  · rw [if_pos h10] at hpos ⊢; exact backward_keeps s e.«at» e.backward h hpos h0
  rw [if_neg h10] at hpos ⊢
  by_cases h11 : (e.kind == EventRetry) = true
  · rw [if_pos h11] at hpos ⊢; exact retry_keeps s e.«at» e.retry h hpos h0
  rw [if_neg h11]
  by_cases h12 : (e.kind == EventWorkerLost) = true
  · rw [if_pos h12]; exact workerLost_keeps s e.«at» e.workerLost h
  rw [if_neg h12]
  exact h

/-- At most one live start per agent after every event the copy's `step` takes from a state that meets the
invariant, where its ids do not wrap: the whole step, the merger's hand-off included. -/
theorem step_keeps_one_live_start : StepKeepsOneLiveStart step :=
  fun s e h hpos h0 => (step_keeps_inv s e h hpos h0).one

/-- The state a run of events leaves. -/
def runFrom (s : State) (es : List Event) : State := es.foldl (fun x e => (step x e).1) s

/-- Every event of a run, from the state the run reaches before it, starts from a last id at or above 0 and leaves
effects of ids above 0 (`IdsPositive`): no id of the run wraps. -/
def RunIdsPositive : State → List Event → Prop
  | _, [] => True
  | s, e :: es => IdsPositive (step s e).2 ∧ 0 ≤ s.lastEffect ∧ RunIdsPositive (step s e).1 es

/-- At any time: every state a run of the copy reaches from one that meets the invariant, where no id of the run
wraps, keeps it, so at most one live start per agent stands there. -/
theorem run_keeps_one_live_start (s : State) (es : List Event) (h : AgentInv s) (hp : RunIdsPositive s es) :
    AgentInv (runFrom s es) ∧ OneLiveStartPerAgent (runFrom s es) := by
  induction es generalizing s with
  | nil => exact ⟨h, h.one⟩
  | cons e es ih => exact ih (step s e).1 (step_keeps_inv s e h hp.1 hp.2.1) hp.2.2

/-- info: 'Workflow.step_keeps_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_inv
/-- info: 'Workflow.step_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_one_live_start
/-- info: 'Workflow.run_keeps_one_live_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_one_live_start
/-- info: 'Workflow.awaitAgent_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps

end Workflow
