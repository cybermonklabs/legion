import Cores.Workflow.StartAgentMove
import Cores.Workflow.StartAgentRelease
import Cores.Workflow.StartAgentSettle

/-!
# At most one live start per agent through a report

`report_keeps`: every path of `report` keeps the per-agent invariant (`AgentInv`).

- A refusal, spent or not, and a repeat change only the applied keys and the effect allocator.
- A report behind its role's entry can re-owe it only while the run's task stands at that place without a wait.
  Outside a group that does not create a new live key (`behind_keeps`).
  For a member, the report must name a claim, the member must already have an occupant with a stored claim, and the
  busy test must find nothing blocking that agent.
  The retained row covers a member that becomes live at its first owe (`memberReowe_keeps`).
  An existing held start bars a re-owe even at the group's head (`GroupHeadReowe`).
- A taken report (`C5Reach.report_takenAt`) writes its row, closes the run's owed tasks and keeps its evidence
  (`C5Reach.Pre`, which moves no task), then makes at most one move of its own task (`moveOn_keeps`,
  `returnWork_keeps`, `settleRound_keeps`), then settles the attestations (`settleAttestations_keeps`).
-/

namespace Workflow

open AwaitAgentRepeat StartAgent StartAgentStep StartAgentMove
open Progress (IdsPositive)

set_option linter.unusedSimpArgs false

namespace StartAgentReport
/-! ## Rule 8c's guard -/

/-- The guard of rule 8c before the group-head fix (94fbf548): the task runs at the place and waits for nothing. -/
def runsFreeAtOld (tasks : List Task) (id : String) (place : Int64) : Bool :=
  (taskIndex tasks id).2 && (tasks.getD (taskIndex tasks id).1 default).state == TaskRunning &&
    (tasks.getD (taskIndex tasks id).1 default).wait == "" && (tasks.getD (taskIndex tasks id).1 default).«at» == place

/-- For a task in no group of joined steps, the guard is the one before the fix: a valid held start of such a task at
its place means it waits for its agent (`invalidAgentWait_waits`), which `wait == ""` already refuses. -/
theorem runsFreeAt_solo (s : State) (id : String) (place : Int64)
    (hg : grouped (s.tasks.getD (taskIndex s.tasks id).1 default) = false) :
    runsFreeAt s id place = runsFreeAtOld s.tasks id place := by
  unfold runsFreeAt runsFreeAtOld
  cases hb : ((taskIndex s.tasks id).2 && (s.tasks.getD (taskIndex s.tasks id).1 default).state == TaskRunning &&
      (s.tasks.getD (taskIndex s.tasks id).1 default).wait == "" &&
      (s.tasks.getD (taskIndex s.tasks id).1 default).«at» == place)
  · rfl
  · simp only [Bool.true_and]
    rw [Bool.not_eq_true', List.any_eq_false]
    intro w _ hp
    simp only [Bool.and_eq_true, beq_iff_eq] at hp hb
    obtain ⟨⟨h1, -⟩, h3⟩ := hp
    obtain ⟨⟨⟨-, -⟩, hwt⟩, -⟩ := hb
    have hm : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false := by
      rw [h1]
      simp [memberStanding, hg]
    have hw := invalidAgentWait_waits h3 hm
    rw [h1, hwt] at hw
    exact absurd hw (by unfold WaitAgent; decide)

/-- Rule 8c keeps the invariant: it owes the run's entry again only where `runsFreeAt` holds, a task that waits for
nothing and holds no valid start in the agent queue at its place, so already a live start with its occupant. -/
theorem behind_keeps {st : Stepping} (h : AgentInv st.s) (r : Report) :
    AgentInv (if runsFreeAt st.s (Case.entry st.s r).task (Case.entry st.s r).place then
        if owes st.s.owed r.claim (Case.entry st.s r) then
          (emit st { (default : Effect) with
            kind := EffectOweEntry, owe := { staleOwe st.s r with resent := true } }).2
        else owe st EffectOweEntry (staleOwe st.s r)
      else st).s := by
  split
  · rename_i hfree
    split
    · exact keeps_emit _ h
    · exact keeps_owe_free h (runsFree_wait h.2.2 hfree)
  · exact h


/-- Keeping a report's attestations writes the evidence, and of the task at `ti` only its joined head and inputs. -/
theorem keepAttestations_keeps (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation)
    (h : AgentInv st.s) : AgentInv (keepAttestations st ti r kept).s := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hX : Id.run (forIn kept st fun a r' =>
    ForInStep.yield { r' with s.evidence := putAttestation r'.s.evidence a }) = X
  have hX' : Fixed st.s X.s := by
    rw [← hX]
    exact C5Reach.forIn_keep (fun q : Stepping => Fixed st.s q.s) (Fixed.refl _) fun _ _ b hb => hb
  have hXk := hX'.keeps h
  split
  · exact hXk
  · refine keeps_likeAll (X := X.s) ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (likeAll_set _ _ ?_) hXk
    refine C5Reach.forIn_keep (fun x : Task => Like (X.s.tasks.getD ti default) x) (Like.refl _) ?_
    intro _ _ b hb
    split
    · exact hb
    · exact hb

theorem fixed_tellLateReview (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    Fixed st.s (tellLateReview st ti entry c row).s := by
  unfold tellLateReview
  simp only [Id.run_bind]
  refine C5Reach.forIn_keep (fun q : Stepping => Fixed st.s q.s) (Fixed.refl _) ?_
  intro _ _ b hb
  repeat' split
  all_goals exact hb

/-- What rule 17 does before it moves a task keeps the invariant. -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hp : C5Reach.Pre s t r st)
    (h : AgentInv s) : AgentInv st.s := by
  induction hp with
  | base row g hst =>
    subst hst
    unfold takenWith
    rw [closeOwed_eq]
    exact withdrawOwes_keeps s _ _ h (fun _ ho => (List.mem_filter.1 ho).1)
  | keep ti kept _ ih => exact keepAttestations_keeps _ ti r kept ih
  | merger entry _ ih => exact Fixed.keeps ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ ih
  | plain f _ _ ih => exact keeps_emit f ih
  | rows rows _ ih => exact Fixed.keeps ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ ih
  | lateReview ti entry c row _ ih => exact (fixed_tellLateReview _ ti entry c row).keeps ih
  | pullRequest T commit pr _ ih => exact Fixed.keeps ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ ih
  | ite _ _ iha ihb => split <;> assumption

/-- Every stepping a taken report reaches before the attestations settle keeps the invariant. -/
theorem reachAt_keeps {s : State} {t : Core.Time} {r : Report} {X : Stepping} (hT : Taken s r)
    (hX : C5Reach.ReachAt s t r X) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive X.effects) : AgentInv X.s := by
  have hlt := (C5Frames.taskIndex_found (OfTask.bools hT.1.1.1).2.1).1
  revert hids
  induction hX with
  | pre hp => exact fun _ => pre_keeps hp h
  | moveOn c n w hp hrun =>
    intro hids
    exact moveOn_keeps _ _ c n w (by rw [SettleFrame.length_of_ids hp.kept.ids]; exact hlt)
      hrun (pre_keeps hp h) (counter (grows_pre hp) h0 (idsPositive_of_grows (ProgressEntry.grows_moveOn _ _ c n w) hids)) hids
  | returnWork c reason n w hp hrun =>
    intro hids
    exact returnWork_keeps _ _ _ c reason n w (by rw [SettleFrame.length_of_ids hp.kept.ids]; exact hlt)
      hrun (pre_keeps hp h) (counter (grows_pre hp) h0
        (idsPositive_of_grows (ProgressEntry.grows_returnWork _ _ _ c reason n w) hids)) hids
  | settleRound row before at' c n w hp hrun =>
    intro hids
    exact settleRound_keeps _ _ row before at' c n w (by rw [SettleFrame.length_of_ids hp.kept.ids]; exact hlt)
      hrun (pre_keeps hp h) (counter (grows_pre hp) h0
        (idsPositive_of_grows (grows_settleRound _ _ row before at' c n w) hids)) hids
  | plain f _ _ ih => exact fun hids => keeps_emit f (ih (idsPositive_of_grows (ProgressEntry.grows_emit _ _) hids))
  | ite _ _ iha ihb => split <;> assumption

private theorem grows_reachG {s : State} {t : Core.Time} {r : Report} {g : Option GroupTake} {x : Stepping}
    (h : C5Reach.ReachG s t r g x) : ProgressEntry.Grows { s, effects := [], «at» := t } x := by
  induction h with
  | pre hp => exact grows_pre hp.pre
  | moveOn c n w hp => exact (grows_pre hp.pre).trans (ProgressEntry.grows_moveOn _ _ c n w)
  | returnWork c reason n w hp => exact (grows_pre hp.pre).trans (ProgressEntry.grows_returnWork _ _ _ c reason n w)
  | settleRound row before at' c n w hp => exact (grows_pre hp.pre).trans (grows_settleRound _ _ row before at' c n w)
  | plain f _ _ ih => exact ih.trans (ProgressEntry.grows_emit _ f)
  | ite _ _ iha ihb => split <;> assumption


/-- Outside a member's take, refusals and the report behind its entry change no live start; a taken report
makes at most one move before settling the attestations. -/
theorem reportOn_keeps (s : State) (at_ : Core.Time) (r : Report) (h : AgentInv s)
    (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (reportOn { s, effects := [], «at» := at_ } r).effects) :
    AgentInv (reportOn { s, effects := [], «at» := at_ } r).s := by
  change IdsPositive (reportOn { s, effects := [], «at» := at_ } r).out.2 at hids
  show AgentInv (reportOn { s, effects := [], «at» := at_ } r).out.1
  rcases report_cases s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [reportOn_invalidReturnTo (g := none) hc]; exact keeps_refuse _ _ _ _ h
  · rw [reportOn_noRun (g := none) hc]
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape (s := s) (t := at_) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [he]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨w, hw⟩ := reportOn_stale (t := at_) (g := none) hc
    rw [hw]; exact keeps_refuseSpent _ _ _ _ h
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := at_) (g := none) hc
    rw [hw]; exact keeps_refuseSpent _ _ _ _ h
  · obtain ⟨w, hw⟩ := reportOn_author (t := at_) (g := none) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := at_) (g := none) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := at_) (g := none) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨w, hw⟩ := reportOn_behind (t := at_) (g := none) hc
    simp only [staleReoweAllowed, Option.isNone_none, Bool.true_or, Bool.and_true] at hw
    rw [hw]
    exact keeps_refuse _ _ _ _ (behind_keeps (st := { s, effects := [], «at» := at_ }) h r)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := at_) (g := none) hc
    rw [hw]; exact keeps_refuse _ _ _ _ h
  · rcases reportOn_later (t := at_) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact keeps_refuseSpent _ _ _ _ h
    · rw [hw]; exact keeps_refuse _ _ _ _ h
  · obtain ⟨X, hX, hout⟩ := C5Reach.reportOn_takenAt (t := at_) hc
    rw [hout] at hids ⊢
    have hidsX := idsPositive_of_grows (StartAgentSettle.grows_settleAttestations X) hids
    exact settleAttestations_keeps X (reachAt_keeps hc hX h h0 hidsX)
      (counter (grows_reachAt hX) h0 hidsX) hids

/-- A group report reads a standing member or a permitted late review. Other late reports are refused. -/
theorem report_keeps_of
    (hgroup : ∀ (s : State) (at_ : Core.Time) (r : Report) (ti : Nat) (m : Int64),
      reportMember s r = (ti, m) → m ≠ 0 →
      AgentInv s → 0 ≤ s.lastEffect.toInt →
      IdsPositive (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).effects →
      AgentInv (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).s)
    (s : State) (at_ : Core.Time) (r : Report) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive (report s at_ r).2) : AgentInv (report s at_ r).1 := by
  refine report_by_member (fun out => IdsPositive out.2 → AgentInv out.1) (fun _ => reportOn_keeps s at_ r h h0)
    ?_ ?_ hids
  · intro ti m hm hne _ hi
    let bad := decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation || r.generation != s.generation
    cases hg : bad with
    | false =>
      by_cases hr : lateMemberReview s (s.tasks.getD ti default) m r = true
      · rw [lateMember_review hm hne hg hr] at hi ⊢
        exact hgroup s at_ r ti m hm hne h h0 hi
      · have hno : lateMemberReview s (s.tasks.getD ti default) (groupMember (s.tasks.getD ti default) r.role) r =
            false := by
          rw [reportMember_place hm hne]
          exact Bool.eq_false_iff.2 hr
        rw [lateMember_refuse hg hno]
        exact keeps_refuse _ _ _ _ h
    | true =>
      unfold lateMember at hi ⊢
      simp only [show (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
        r.generation != s.generation) = true from hg, ↓reduceIte] at hi ⊢
      exact reportOn_keeps s at_ r h h0 hi
  · exact fun ti m hm hne _ hi => hgroup s at_ r ti m hm hne h h0 hi

private theorem like_of_strip {a b : Task} (h : C5Reach.strip b = C5Reach.strip a) : Like a b :=
  ⟨congrArg Task.id h, congrArg Task.line h, congrArg Task.«at» h, congrArg Task.ownersRetro h,
    congrArg Task.state h, congrArg Task.agentHeldByChildren h, congrArg Task.wait h, congrArg Task.groupTaken h⟩

theorem restore_member_join {ts xs : List Task} {ti : Nat} {m : Int64}
    (h : C5Reach.JoinFrame (putTask ts ti (memberView (ts.getD ti default) m)) xs)
    (hi : ti < ts.length) :
    C5Reach.JoinFrame ts (putTask xs ti (memberView (xs.getD ti default) (ts.getD ti default).«at»)) := by
  have hD := h.getD ti
  rw [putTask, getD_set_self_proof hi] at hD
  have hC : C5Reach.strip (memberView (xs.getD ti default) (ts.getD ti default).«at») =
      C5Reach.strip (ts.getD ti default) := by
    have hAt := congrArg (fun (t : Task) => { t with «at» := (ts.getD ti default).«at» }) hD
    exact hAt
  unfold C5Reach.JoinFrame at h ⊢
  rw [putTask, List.map_set, h, putTask, List.map_set, hC, List.set_set]
  have he : (ts.map C5Reach.strip).getD ti default = C5Reach.strip (ts.getD ti default) := by
    simp only [List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hi,
      Option.map_some, Option.getD_some]
  rw [← he, C5Frames.set_getD_self]

theorem restored_member_keeps {s : State} {xs : Stepping} {ti : Nat} {m : Int64}
    (hJ : C5Reach.JoinFrame (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) xs.s.tasks)
    (hi : ti < s.tasks.length) (hk : xs.s.runningAgentsKnown = s.runningAgentsKnown)
    (ha : xs.s.ownArchitect = s.ownArchitect) (hR : xs.s.runningAgents = s.runningAgents)
    (ho : ∀ o ∈ xs.s.owed, o ∈ s.owed) (hq : xs.s.agentWaiters = s.agentWaiters) (hg : xs.s.generation = s.generation)
    (hRuns : xs.s.openRuns = s.openRuns) (hOwner : xs.s.childrenWait.owner = s.childrenWait.owner)
    (h : AgentInv s) :
    AgentInv { xs.s with tasks := putTask xs.s.tasks ti
      (memberView (xs.s.tasks.getD ti default) (s.tasks.getD ti default).«at») } := by
  have hf := restore_member_join hJ hi
  have hBase := withdrawOwes_keeps s xs.s.owed xs.s.lastEffect h ho
  exact keeps_likeAll ⟨rfl, hk, ha, hR, rfl, hq, hg, hRuns, hOwner⟩
    ⟨hf.length, fun j => like_of_strip (hf.getD j)⟩ hBase

private structure ReadFrame (s x : State) : Prop where
  known : x.runningAgentsKnown = s.runningAgentsKnown
  arch : x.ownArchitect = s.ownArchitect
  agents : x.runningAgents = s.runningAgents
  owed : ∀ o ∈ x.owed, o ∈ s.owed
  waiters : x.agentWaiters = s.agentWaiters
  gen : x.generation = s.generation
  runs : x.openRuns = s.openRuns
  childrenOwner : x.childrenWait.owner = s.childrenWait.owner

private theorem ReadFrame.refl (s : State) : ReadFrame s s :=
  ⟨rfl, rfl, rfl, fun _ h => h, rfl, rfl, rfl, rfl⟩

private theorem ReadFrame.trans {s x y : State} (h : ReadFrame s x) (hy : ReadFrame x y) : ReadFrame s y :=
  ⟨hy.known.trans h.known, hy.arch.trans h.arch, hy.agents.trans h.agents,
    fun o ho => h.owed o (hy.owed o ho), hy.waiters.trans h.waiters, hy.gen.trans h.gen,
    hy.runs.trans h.runs, hy.childrenOwner.trans h.childrenOwner⟩

private theorem Fixed.readFrame {s x : State} (h : Fixed s x) : ReadFrame s x :=
  ⟨h.2.1, h.2.2.1, h.2.2.2.1, fun _ ho => h.2.2.2.2.1 ▸ ho, h.2.2.2.2.2.1, h.generation,
    h.openRuns, h.childrenOwner⟩

private theorem readFrame_keep (st : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    ReadFrame st.s (keepAttestations st ti r kept).s := by
  unfold keepAttestations
  simp only [Id.run_bind]
  generalize hx : Id.run (forIn kept st fun a x =>
    ForInStep.yield { x with s.evidence := putAttestation x.s.evidence a }) = q
  have hq : ReadFrame st.s q.s := by
    rw [← hx]
    exact C5Reach.forIn_keep (fun b : Stepping => ReadFrame st.s b.s) (ReadFrame.refl _) (fun _ _ _ hb => hb)
  split <;> exact hq

private theorem readFrame_pre {s : State} {at_ : Core.Time} {r : Report} {g : Option GroupTake} {x : Stepping}
    (h : C5Reach.PreG s at_ r g x) : ReadFrame s x.s := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact ⟨rfl, rfl, rfl, fun _ ho => (List.mem_filter.1 ho).1, rfl, rfl, rfl, rfl⟩
  | keep ti kept _ ih => exact ih.trans (readFrame_keep _ ti r kept)
  | merger entry _ ih => exact ih
  | plain effect _ _ ih => exact ih
  | rows rows _ ih => exact ih
  | lateReview ti entry c row _ ih => exact ih.trans (Fixed.readFrame (fixed_tellLateReview _ ti entry c row))
  | pullRequest task commit pr _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

private theorem fixed_openRound (st : Stepping) (ti : Nat) (worked : StepRecord) :
    Fixed st.s (openRound st ti worked).s := by
  obtain ⟨last, h⟩ := openRound_state st ti worked
  rw [h]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem fixed_settleRound_member (st : Stepping) (ti : Nat) (row : Row) (before : Round) (at_ : Core.Time)
    (c : Handoff) (n : Notice) (w : StepRecord) {g : GroupTake} (hg : st.group = some g) :
    Fixed st.s (settleRound st ti row before at_ c n w).s := by
  have hR := fixed_evidence (rejectedAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hA := fixed_evidence (approveAttestation_shape st (st.s.tasks.getD ti default) row).1
  have hRG := (C5Reach.rejectedAttestation_group st (st.s.tasks.getD ti default) row).trans hg
  have hAG := (C5Reach.approveAttestation_group st (st.s.tasks.getD ti default) row).trans hg
  unfold settleRound
  dsimp only [Id.run, pure, bind]
  split
  · split
    · exact (hR.trans (fixed_tellRejection _ _ _ _)).trans (fixed_openRound _ _ _)
    · rw [returnWork_group _ _ _ _ _ _ _ hRG]; exact hR
  · split
    · split
      · exact hA.trans (fixed_openRound _ _ _)
      · rw [moveOn_group _ _ _ _ _ hAG]; exact hA
    · split
      · split
        · exact (fixed_tellStuckMergeState _ _ _ _).trans (fixed_openRound _ _ _)
        · exact (fixed_stuckRound _ _ _ _ _).trans (fixed_openRound _ _ _)
      · exact fixed_openRound _ _ _

private theorem readFrame_reach {s : State} {at_ : Core.Time} {r : Report} {g : GroupTake} {x : Stepping}
    (h : C5Reach.ReachG s at_ r (some g) x) : ReadFrame s x.s := by
  induction h with
  | pre hp => exact readFrame_pre hp
  | moveOn c n w hp =>
    rw [moveOn_group _ _ _ _ _ hp.group]; exact readFrame_pre hp
  | returnWork c reason n w hp =>
    rw [returnWork_group _ _ _ _ _ _ _ hp.group]; exact readFrame_pre hp
  | settleRound row before t c n w hp =>
    exact (readFrame_pre hp).trans (Fixed.readFrame (fixed_settleRound_member _ _ row before t c n w hp.group))
  | plain effect _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- Taking a member's report does not move its task alone. Restore the task's place before judging which starts
are live; `reportOn` read the member's place only to find its run. -/
theorem taken_member_restored {s : State} {at_ : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hi : ti < s.tasks.length) (h : AgentInv s) (hT : Taken (memberStart s at_ ti m).s r) :
    let X := reportOn (memberStart s at_ ti m) r
    let R := { X with s.tasks := putTask X.s.tasks ti
      (memberView (X.s.tasks.getD ti default) (s.tasks.getD ti default).«at») }
    AgentInv R.s ∧ R.s.tasks.length = s.tasks.length ∧ ProgressEntry.Grows { s, effects := [], «at» := at_ } R ∧
      grouped (memberView (X.s.tasks.getD ti default) (s.tasks.getD ti default).«at») =
        grouped (s.tasks.getD ti default) := by
  let V := memberStart s at_ ti m
  have ht := C5Reach.reportOn_takenG (t := at_) { place := m } hT
  change C5Reach.FinishesG V.s at_ r (some { place := m }) (reportOn V r) at ht
  obtain ⟨X, hX, he⟩ := ht
  dsimp only
  rw [show reportOn (memberStart s at_ ti m) r = reportOn.settleOwed X from he]
  have hTake : C5Reach.TakeOK r (some { place := m }) := ⟨_, rfl, Or.inl rfl⟩
  have hJ := C5Reach.ReachG.tasks hTake hX
  have hF := readFrame_reach hX
  change ReadFrame { s with tasks := putTask s.tasks ti (memberView (s.tasks.getD ti default) m) } X.s at hF
  change C5Reach.JoinFrame (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)) X.s.tasks at hJ
  have hEq := hJ.getD ti
  rw [putTask, getD_set_self_proof hi] at hEq
  refine ⟨restored_member_keeps hJ hi hF.known hF.arch hF.agents hF.owed hF.waiters hF.gen hF.runs hF.childrenOwner h,
    (restore_member_join hJ hi).length,
    (ProgressEntry.grows_of_eq rfl rfl).trans ((grows_reachG hX).trans (ProgressEntry.grows_of_eq rfl rfl)), ?_⟩
  exact grouped_congr (congrArg Task.line hEq) rfl

/-- With a named claim, moving the report's view to a running member changes none of the report's scope reads. -/
private theorem memberStart_scope_named {s : State} {r : Report} {at_ : Core.Time} {ti : Nat} {m : Int64}
    (hr : (s.tasks.getD ti default).state = TaskRunning) (hc : r.claim ≠ "") :
    scopeTask (memberStart s at_ ti m).s r = scopeTask s r :=
  CaseRules.scopeTask_memberView_named s r ti m hr hc

private theorem reportView_runsFree {s : State} (ti : Nat) (m : Int64) (hi : ti < s.tasks.length) (h : AgentInv s)
    {id : String} {p : Int64}
    (hf : runsFreeAt { s with tasks := putTask s.tasks ti (memberView (s.tasks.getD ti default) m) } id p = true) :
    ∀ u ∈ s.tasks, u.id = id → u.wait = "" ∧
      (u.«at» ≠ p → u = s.tasks.getD ti default ∧ p = m) ∧
      ((u.«at» = p ∨ memberStanding u p = true) →
        ∀ w ∈ s.agentWaiters, w.task = id → w.place = p → invalidAgentWait s w ≠ "") := by
  let V : State := { s with tasks := putTask s.tasks ti (memberView (s.tasks.getD ti default) m) }
  have hVM : V.tasks.map (·.id) = s.tasks.map (·.id) := C5Frames.map_id_set rfl
  intro u hu huid
  obtain ⟨j, hj, hej⟩ := List.mem_iff_getElem.1 hu
  have hget : s.tasks.getD j default = u := by rw [getD_eq_getElem hj, hej]
  have hfind : taskIndex V.tasks id = (j, true) := by
    rw [C5Frames.taskIndex_ids hVM, ← huid, ← hget, C5Frames.taskIndex_nodup h.2.2 hj]
  have hVid := (C5Frames.taskIndex_found (show (taskIndex V.tasks id).2 = true by rw [hfind])).2.2
  rw [hfind] at hVid
  have hW : (V.tasks.getD j default).«at» = p ∧ (V.tasks.getD j default).wait = "" ∧
      ¬ ∃ w ∈ V.agentWaiters, w.task = (V.tasks.getD j default).id ∧
        w.place = (V.tasks.getD j default).«at» ∧ invalidAgentWait V w = "" := by
    change runsFreeAt V id p = true at hf
    simp only [runsFreeAt, hfind, Bool.true_and, Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hf
    obtain ⟨⟨⟨_, hWait⟩, hAt⟩, hNone⟩ := hf
    refine ⟨hAt, hWait, ?_⟩
    rintro ⟨w, hw, ht, hp, hv⟩
    have hy : (V.agentWaiters.any fun w =>
        w.task == id && w.place == p && invalidAgentWait V w == "") = true :=
      List.any_eq_true.2 ⟨w, hw, by simp [ht.trans hVid, hp.trans hAt, hv]⟩
    exact Bool.false_ne_true (hNone.symm.trans hy)
  by_cases he : ti = j
  · subst j
    have hg : V.tasks.getD ti default = memberView u m := by
      show (s.tasks.set ti _).getD ti default = _
      rw [getD_set_self_proof hj, hget]
    rw [hg] at hW
    have hp : m = p := hW.1
    refine ⟨hW.2.1, fun _ => ⟨hget.symm, hp.symm⟩, ?_⟩
    intro hPlace w hw hTask hP hValid
    apply hW.2.2
    have hId : w.task = u.id := hTask.trans huid.symm
    have hP' : w.place = m := hP.trans hp.symm
    refine ⟨w, hw, hId, hP', ?_⟩
    rcases hPlace with hOwn | hMem
    · have he : memberView (s.tasks.getD ti default) m = s.tasks.getD ti default := by
        rw [hget, hp, ← hOwn]
        cases u
        rfl
      have hSame : V = s := by simp [V, putTask, he, C5Frames.set_getD_self]
      rwa [hSame]
    · obtain ⟨hState, hWait, hGroup, hMember⟩ := memberStanding_parts hMem
      have hG := HandGroup.grouped_member (isStepPlace_of_grouped hGroup) hGroup hMember
      have hVStand : memberStanding (memberView u m) w.place = true := by
        rw [hP']
        have hAt : m ∈ groupOf (memberView u m) := by
          obtain ⟨ps, hps⟩ := groupOf_head (memberView u m)
          rw [hps]
          exact List.mem_cons_self
        rcases hState with hr | hh <;>
          simp [memberStanding, memberView, hr, hWait, show grouped { u with «at» := m } = true from hG, hAt,
            List.contains_iff_mem]
      have hVo : taskWithId V w.task = some (memberView u m) := by
        rw [taskWithId_eq, hTask, hfind, hg]
        rfl
      have hFound : taskIndex s.tasks w.task = (ti, true) := by rw [← C5Frames.taskIndex_ids hVM, hTask, hfind]
      have hSo : taskWithId s w.task = some u := by
        rw [taskWithId_eq, hFound, hget]
        rfl
      have hWant : WantsWait V (memberView u m) w ↔ WantsWait s u w := Iff.rfl
      have hNot : tookReport u w.place = false := by
        have he := validWait_not_taken hValid
        rwa [hFound, hget] at he
      have hNotView : tookReport (memberView u m) w.place = false := hNot
      rw [← staleWait_eq] at hValid ⊢
      have hGen : w.generation = s.generation := by
        by_contra hn
        simp [staleWait, hn, Core.RunEnd] at hValid
      have hWant' : WantsWait s u w := by
        by_contra hn
        simp [staleWait, hGen, hSo, show memberStanding u w.place = true by rw [hP]; exact hMem,
          hNot, hn, Core.NoLongerWanted] at hValid
      simp [staleWait, show w.generation = V.generation from hGen, hVo, hNotView, hVStand, hWant, hWant']
  · have huV : V.tasks.getD j default = u := by
      show (s.tasks.set ti _).getD j default = u
      rw [getD_set_ne_proof (Ne.symm he), hget]
    rw [huV] at hW
    have hvalid : SameValidBut s V (s.tasks.getD ti default).id := SameValidBut.set rfl rfl rfl rfl
    have hNe : u.id ≠ (s.tasks.getD ti default).id := by
      intro hid
      rw [← hget] at hid
      have hx := (C5Frames.taskIndex_nodup h.2.2 hj).symm.trans
        ((congrArg (taskIndex s.tasks) hid).trans (C5Frames.taskIndex_nodup h.2.2 hi))
      exact he (congrArg Prod.fst hx).symm
    refine ⟨hW.2.1, fun hn => (hn hW.1).elim, ?_⟩
    intro _ w hw hwt hwp hv
    have hWT := hwt.trans huid.symm
    exact hW.2.2 ⟨w, hw, hWT, hwp.trans hW.1.symm,
      (hvalid w (fun he => hNe (hWT.symm.trans he))).trans hv⟩

/-- A first re-owe at a sibling's key uses that key's own stored claim and the complete group busy read. -/
private theorem memberReowe_backed {s : State} {at_ : Core.Time} {ti : Nat} {m : Int64} {r : Report}
    (hi : ti < s.tasks.length) (h : AgentInv s)
    (hSite : taskIndex s.tasks (scopeTask s r) = (ti, true))
    (hRun : (s.tasks.getD ti default).state = TaskRunning)
    (hReady : staleReoweAllowed (memberStart s at_ ti m).s (some { place := m }) r = true)
    {u : Task} (hu : u ∈ s.tasks) :
    let dest := Case.entry (memberStart s at_ ti m).s r
    u.id = dest.task → dest.place ≠ u.«at» → memberStanding u dest.place = true → ReservesAt s u dest.place →
    ∃ a ∈ s.runningAgents, a.task = u.id ∧ a.place = dest.place ∧ a.childrenHeld = false ∧
      Occupies a (startIdentity s (memberView u dest.place) (stepAt u dest.place).1 (claimOf s u dest.place)) ∧
      ∀ b ∈ s.runningAgents, (b.task, b.place) ≠ (a.task, a.place) → b.childrenHeld = false →
        LiveKeyId s b.task b.place → agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false := by
  let V := (memberStart s at_ ti m).s
  let dest := Case.entry V r
  let t := s.tasks.getD ti default
  let view := memberView t m
  intro hid hp hm hRes
  have hFree0 : runsFreeAt V dest.task dest.place = true := ((Bool.and_eq_true _ _).mp hReady).1
  obtain ⟨huEq, hpEq⟩ := (reportView_runsFree ti m hi h hFree0 u hu hid).2.1 (Ne.symm hp)
  subst u
  have hFacts := ((Bool.and_eq_true _ _).mp hReady).2
  simp only [Option.isNone_some, Bool.false_or, Bool.and_eq_true, bne_iff_ne, Bool.not_eq_true'] at hFacts
  obtain ⟨⟨⟨⟨hClaim, hKnown⟩, _⟩, hAny⟩, hBusy⟩ := hFacts
  have hCase : Case.task V r = view := by
    have hScope : scopeTask V r = scopeTask s r := memberStart_scope_named hRun hClaim
    have hIds : V.tasks.map (·.id) = s.tasks.map (·.id) := C5Frames.map_id_set rfl
    unfold Case.task Case.index
    rw [hScope, C5Frames.taskIndex_ids hIds, hSite]
    exact getD_set_self_proof hi
  change memberStanding t dest.place = true at hm
  rw [hpEq] at hm hRes
  rw [hCase, hpEq] at hAny hBusy
  obtain ⟨a, ha, hA⟩ := List.any_eq_true.1 hAny
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true', bne_iff_ne, memberView] at hA
  obtain ⟨⟨⟨haTask, haPlace⟩, haChildren⟩, haClaim⟩ := hA
  have hLookup : taskWithId s t.id = some t := by
    rw [taskWithId_eq, C5Frames.taskIndex_nodup h.2.2 hi]
    rfl
  have hAgent : a.agent = (stepAt t m).1.agent :=
    h.1.members.1 a ha t (by simp [hLookup]) (haPlace.symm ▸ hm)
  have hIdentity (claim : String) :
      startIdentity s view (stepAt t m).1 claim = ⟨a.agent, a.claimAgent⟩ := by
    unfold startIdentity
    simp only [h.1.1, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rw [find?_unique h.1.2.1 ha (p := fun b => b.task == view.id && b.place == view.«at» && b.claimAgent != "")
      (by simp [view, memberView, haTask, haPlace, haClaim])
      (fun b hb => by simp only [Bool.and_eq_true, beq_iff_eq, memberView, view] at hb; exact hb.1)]
    simp only [agentOfStep, hAgent]
  refine ⟨a, ha, haTask, haPlace.trans hpEq.symm, haChildren, ?_, ?_⟩
  · rw [hpEq, hIdentity]
    exact ⟨rfl, rfl⟩
  · intro b hb hne hChildren hLive
    have hStart : startBusy V view (stepAt t m).1 r.claim = false :=
      HandGroup.startBusy_of_memberBusy _ _ _ _ hBusy
    rw [← hIdentity r.claim]
    by_cases hBt : b.task = t.id
    · obtain ⟨u, hu, huId, huLive, huRes⟩ := hLive
      have he : u = t := same_task h.2.2 hi hu (huId.trans hBt)
      subst u
      have hBp : b.place ≠ m := fun hb' => hne (Prod.ext (hBt.trans haTask.symm) (hb'.trans haPlace.symm))
      have hBadGuard : (view.id == "" || r.claim == "" || (stepAt t m).1.phase == Merging ||
          (stepAt t m).1.owner) = false := by
        simp [view, memberView, hRes.1, hClaim, hRes.2.2.2.1, hRes.2.2.2.2.1]
      change memberBusy V view (stepAt t m).1 r.claim = false at hBusy
      unfold memberBusy at hBusy
      rw [if_neg (by rw [hBadGuard]; decide)] at hBusy
      exact StartAgentRelease.groupAgentRunning_live_apart h.1.1 hm hb hBt hBp hChildren huLive huRes
        (Bool.or_eq_false_iff.1 hBusy).2
    · exact free_apart hKnown hRes.1 hClaim hRes.2.2.2.2.1 hRes.2.2.2.1 hStart b hb hBt hChildren

private theorem memberReowe_keeps {s : State} {at_ : Core.Time} {ti : Nat} {m : Int64} {r : Report}
    (hi : ti < s.tasks.length) (h : AgentInv s)
    (hSite : taskIndex s.tasks (scopeTask s r) = (ti, true))
    (hRun : (s.tasks.getD ti default).state = TaskRunning)
    (hReady : staleReoweAllowed (memberStart s at_ ti m).s (some { place := m }) r = true)
    (last : Core.EffectID) :
    let dest := Case.entry (memberStart s at_ ti m).s r
    let row : Owed := {
      effect := s.lastEffect + 1, task := dest.task, place := dest.place, claim := r.claim,
      role := dest.role, entry := dest.entry }
    AgentInv { s with owed := s.owed ++ [row], lastEffect := last } := by
  let V := (memberStart s at_ ti m).s
  let dest := Case.entry V r
  let row : Owed := {
    effect := s.lastEffect + 1, task := dest.task, place := dest.place, claim := r.claim,
    role := dest.role, entry := dest.entry }
  let out := { s with owed := s.owed ++ [row], lastEffect := last }
  change AgentInv out
  have hFree := reportView_runsFree ti m hi h ((Bool.and_eq_true _ _).mp hReady).1
  have hOwed (o : Owed) (ho : o ∈ s.owed) : o ∈ out.owed := List.mem_append_left _ ho
  have hHead (u : Task) (hu : u ∈ s.tasks) : LiveTask out u ↔ LiveTask s u := by
    unfold LiveTask
    constructor
    · rintro ⟨hs, hc, hp, hw | ⟨o, ho, hid, hat, hr⟩⟩
      · exact ⟨hs, hc, hp, Or.inl hw⟩
      · change o ∈ s.owed ++ [row] at ho
        rw [List.mem_append, List.mem_singleton] at ho
        rcases ho with ho | rfl
        · exact ⟨hs, hc, hp, Or.inr ⟨o, ho, hid, hat, hr⟩⟩
        · have hF := hFree u hu hid.symm
          refine ⟨hs, hc, hp, Or.inl ⟨hF.1, ?_⟩⟩
          rintro ⟨w, hw, hiw, hpw, hv⟩
          exact hF.2.2 (Or.inl hat.symm) w hw (hiw.trans hid.symm) (hpw.trans hat.symm) hv
    · rintro ⟨hs, hc, hp, hw | ⟨o, ho, hid, hat, hr⟩⟩
      · exact ⟨hs, hc, hp, Or.inl hw⟩
      · exact ⟨hs, hc, hp, Or.inr ⟨o, hOwed o ho, hid, hat, hr⟩⟩
  have hNew (u : Task) (hu : u ∈ s.tasks) (p : Int64) (hk : LiveKey out u p) :
      LiveKey s u p ∨ (u.id = dest.task ∧ p = dest.place ∧ p ≠ u.«at» ∧ memberStanding u p = true) := by
    rcases hk with ⟨hp, hl⟩ | ⟨hne, hs, ht, hr | ⟨o, ho, hid, hp⟩⟩
    · exact Or.inl (Or.inl ⟨hp, (hHead u hu).1 hl⟩)
    · exact Or.inl (Or.inr ⟨hne, hs, ht, Or.inl hr⟩)
    · change o ∈ s.owed ++ [row] at ho
      rw [List.mem_append, List.mem_singleton] at ho
      rcases ho with ho | rfl
      · exact Or.inl (Or.inr ⟨hne, hs, ht, Or.inr ⟨o, ho, hid, hp⟩⟩)
      · exact Or.inr ⟨hid.symm, hp.symm, hne, hs⟩
  have hOld (u : Task) (hu : u ∈ s.tasks) (p : Int64) (hk : LiveKey s u p) : LiveKey out u p := by
    rcases hk with ⟨hp, hl⟩ | ⟨hne, hs, ht, hr | ⟨o, ho, hid, hp⟩⟩
    · exact Or.inl ⟨hp, (hHead u hu).2 hl⟩
    · exact Or.inr ⟨hne, hs, ht, Or.inl hr⟩
    · exact Or.inr ⟨hne, hs, ht, Or.inr ⟨o, hOwed o ho, hid, hp⟩⟩
  have hKind (a : AgentOccupant) (hk : LiveKeyId out a.task a.place) :
      LiveKeyId s a.task a.place ∨
        ∃ u ∈ s.tasks, u.id = a.task ∧ u.id = dest.task ∧
          a.place = dest.place ∧ a.place ≠ u.«at» ∧ memberStanding u a.place = true ∧ ReservesAt s u a.place := by
    obtain ⟨u, hu, hid, hl, hr⟩ := hk
    rcases hNew u hu a.place hl with hl | ⟨ht, hp, hn, hs⟩
    · exact Or.inl ⟨u, hu, hid, hl, hr⟩
    · exact Or.inr ⟨u, hu, hid, ht, hp, hn, hs, hr⟩
  have hApart {a b : AgentOccupant} (ha : a ∈ s.runningAgents) (hb : b ∈ s.runningAgents)
      (hne : (a.task, a.place) ≠ (b.task, b.place)) (hc : b.childrenHeld = false)
      (hNewA : ∃ u ∈ s.tasks, u.id = a.task ∧ u.id = dest.task ∧
        a.place = dest.place ∧ a.place ≠ u.«at» ∧ memberStanding u a.place = true ∧ ReservesAt s u a.place)
      (hOldB : LiveKeyId s b.task b.place) :
      agentsMatch ⟨a.agent, a.claimAgent⟩ ⟨b.agent, b.claimAgent⟩ = false := by
    obtain ⟨u, hu, huid, ht, hp, hn, hm, hr⟩ := hNewA
    rw [hp] at hn hm hr
    obtain ⟨v, hv, hId, hPlace, _, _, hFreeB⟩ := memberReowe_backed hi h hSite hRun hReady hu ht hn hm hr
    have he : a = v := unique_of_pairwise h.1.2.1 ha hv (huid.symm.trans hId.symm) (hp.trans hPlace.symm)
    subst v
    exact hFreeB b hb hne hc hOldB
  have hClauses : SnapshotMemberClauses out :=
    memberClauses_append_owe s row last h.1 (fun u hu hi => (hFree u hu hi).1) (by
      intro w hw ht hp u hLookup hs
      obtain ⟨hu, hid⟩ := taskWithId_mem hLookup
      exact (hFree u hu (hid.trans ht)).2.2 (Or.inr (by rwa [← hp])) w hw ht hp)
  refine ⟨RunningSnapshot.of_parts h.1.1 h.1.2.1 ?_ ?_ h.1.stands h.1.owned hClauses h.1.retroPlaces, ?_, h.2.2⟩
  · intro u hu p hl hr
    rcases hNew u hu p hl with hl | ⟨hid, hp, hn, hs⟩
    · exact h.1.2.2.1 u hu p hl hr
    · subst p
      obtain ⟨a, ha, hId, hPlace, hChild, hOcc, _⟩ := memberReowe_backed hi h hSite hRun hReady hu hid hn hs hr
      exact ⟨a, ha, hId, hPlace, hChild, hOcc⟩
  · rintro a ha
    obtain ⟨hc, u, hu, hi, hOwner, hRow⟩ := h.1.rows a ha
    refine ⟨hc, u, hu, hi, hOwner, ?_⟩
    rcases hRow with ⟨hl, hr⟩ | ho | hm | hRetro | hHeld | hChildren | hZero | hMember | hAccept
    · exact Or.inl ⟨hOld u hu a.place hl, hr⟩
    all_goals repeat' (first | assumption | exact Or.inl (by assumption) | apply Or.inr)
  · intro a ha b hb hne hca hcb hLa hLb
    rcases hKind a hLa with hA | hA <;> rcases hKind b hLb with hB | hB
    · exact h.2.1 a ha b hb hne hca hcb hA hB
    · rw [agentsMatch_comm]
      exact hApart hb ha (fun he => hne he.symm) hca hB hA
    · exact hApart ha hb hne hcb hA hB
    · obtain ⟨u, _, hUa, hU, hPa, _, _, _⟩ := hA
      obtain ⟨v, _, hVb, hV, hPb, _, _, _⟩ := hB
      exact (hne (Prod.ext (hUa.symm.trans (hU.trans (hV.symm.trans hVb))) (hPa.trans hPb.symm))).elim

private theorem restored_fin_keeps {s : State} {ti : Nat} {m : Int64} {q : Stepping} {out : State × List Effect}
    (hg : q.group = some { place := m })
    (ht : out.1.tasks = putTask s.tasks ti (memberView (s.tasks.getD ti default) m))
    (h : AgentInv { out.1 with tasks := s.tasks }) :
    AgentInv (afterMemberReport (reportOn.fin q out) ti (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  rw [afterMemberReport_quiet _ _ _ _ hg]
  unfold reportOn.fin
  dsimp only
  rw [ht, putTask_restore]
  exact h

private theorem member_refuse_keeps (s : State) (at_ : Core.Time) (ti : Nat) (m : Int64)
    (status : Int64) (code words : String) (h : AgentInv s) :
    AgentInv (afterMemberReport (reportOn.fin (memberStart s at_ ti m)
      (refuse (memberStart s at_ ti m) status code words)) ti (s.tasks.getD ti default).«at» s.agentWaiters).s :=
  restored_fin_keeps rfl rfl ((show Fixed s { (refuse (memberStart s at_ ti m) status code words).1 with
    tasks := s.tasks } from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h)

private theorem member_refuseSpent_keeps (s : State) (at_ : Core.Time) (ti : Nat) (m : Int64)
    (r : Report) (code words : String) (h : AgentInv s) :
    AgentInv (afterMemberReport (reportOn.fin (memberStart s at_ ti m)
      (refuseSpent (memberStart s at_ ti m) r code words)) ti (s.tasks.getD ti default).«at» s.agentWaiters).s :=
  restored_fin_keeps rfl rfl ((show Fixed s { (refuseSpent (memberStart s at_ ti m) r code words).1 with
    tasks := s.tasks } from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h)

private theorem member_behind_keeps (s : State) (at_ : Core.Time) (ti : Nat) (m : Int64) (r : Report)
    (hi : ti < s.tasks.length) (h : AgentInv s)
    (hSite : taskIndex s.tasks (scopeTask s r) = (ti, true))
    (hRun : (s.tasks.getD ti default).state = TaskRunning)
    (hBehind : StaleEntryBehind (memberStart s at_ ti m).s r) :
    AgentInv (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  let V := memberStart s at_ ti m
  let dest := Case.entry V.s r
  let owed := staleOwe V.s r
  obtain ⟨w, he⟩ := reportOn_behind_fin (t := at_) (g := some { place := m }) hBehind
  change AgentInv (afterMemberReport (reportOn V r) ti (s.tasks.getD ti default).«at» s.agentWaiters).s
  have he' : reportOn V r =
      let q := if staleReoweAllowed V.s (some { place := m }) r then
        if owes V.s.owed r.claim dest then
          (emit V { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else owe V EffectOweEntry owed
      else V
      reportOn.fin q (refuse q 409 "HANDOFF_STALE_ENTRY" w) := he
  rw [he']
  dsimp only
  by_cases hReady : staleReoweAllowed V.s (some { place := m }) r = true
  · rw [if_pos hReady]
    by_cases hOwe : owes V.s.owed r.claim dest = true
    · rw [if_pos hOwe]
      exact restored_fin_keeps rfl rfl ((show Fixed s
        { (refuse (emit V { (default : Effect) with
            kind := EffectOweEntry, owe := { owed with resent := true } }).2 409 "HANDOFF_STALE_ENTRY" w).1 with
          tasks := s.tasks }
        from ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩).keeps h)
    · rw [if_neg hOwe]
      have ht : (refuse (owe V EffectOweEntry owed) 409 "HANDOFF_STALE_ENTRY" w).1.tasks = V.s.tasks := by
        rw [owe_eq]
        rfl
      have hg : (owe V EffectOweEntry owed).group = some { place := m } := by rw [owe_eq]; rfl
      refine restored_fin_keeps hg ht ?_
      rw [owe_eq]
      exact memberReowe_keeps hi h hSite hRun hReady _
  · rw [if_neg hReady]
    exact member_refuse_keeps s at_ ti m 409 "HANDOFF_STALE_ENTRY" w h

theorem refused_member_keeps (s : State) (at_ : Core.Time) (ti : Nat) (m : Int64) (r : Report)
    (hi : ti < s.tasks.length) (h : AgentInv s)
    (hSite : taskIndex s.tasks (scopeTask s r) = (ti, true))
    (hRun : (s.tasks.getD ti default).state = TaskRunning)
    (hT : ¬ Taken (memberStart s at_ ti m).s r) :
    AgentInv (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  let V := memberStart s at_ ti m
  let g : Option GroupTake := some { place := m }
  have hv : V = { s := V.s, effects := [], «at» := at_, group := g } := rfl
  change AgentInv (afterMemberReport (reportOn V r) ti (s.tasks.getD ti default).«at» s.agentWaiters).s
  rcases report_cases V.s r with hc | hc | hc | hc | hc | hc | hc | hc | hc | ⟨hJ, hRL⟩ | hc
  · rw [hv, reportOn_invalidReturnTo_fin (g := g) hc]
    exact member_refuse_keeps s at_ ti m _ _ _ h
  · rw [hv, reportOn_noRun_fin (g := g) hc]
    obtain ⟨code, w, he⟩ :=
      servesNoRun_shape_on (s := V.s) (t := at_) (g := g)
        (T := V.s.tasks.getD (taskIndex V.s.tasks r.task).1 default) (r := r)
    rw [he]
    exact member_refuse_keeps s at_ ti m _ _ _ h
  · obtain ⟨w, hw⟩ := reportOn_stale_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact member_refuseSpent_keeps s at_ ti m r _ _ h
  · obtain ⟨code, w, hw⟩ := reportOn_noTask_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact member_refuseSpent_keeps s at_ ti m r _ _ h
  · obtain ⟨w, hw⟩ := reportOn_author_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact member_refuse_keeps s at_ ti m _ _ _ h
  · obtain ⟨w, hw⟩ := reportOn_superseded_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact member_refuse_keeps s at_ ti m _ _ _ h
  · obtain ⟨code, w, hw⟩ := reportOn_ahead_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact member_refuse_keeps s at_ ti m _ _ _ h
  · exact member_behind_keeps s at_ ti m r hi h hSite hRun hc
  · obtain ⟨w, hw⟩ := reportOn_stalePlace_fin (t := at_) (g := g) hc
    rw [hv, hw]
    exact member_refuse_keeps s at_ ti m _ _ _ h
  · rcases reportOn_later_fin (t := at_) (g := g) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hv, hw]
      exact member_refuseSpent_keeps s at_ ti m r _ _ h
    · rw [hv, hw]
      exact member_refuse_keeps s at_ ti m _ _ _ h
  · exact (hT hc).elim

end StartAgentReport

/-! ## The guard before the group-head fix, refuted

Task `a` stands at its tester (place 3), the first member of a group with a checker at place 4. Its tester's start
waits in the agent queue, since task `b` runs its tester under the claim agent `t`. So `a` waits for nothing and has
no occupant. Its tester's run there is entry 2, and the worker of entry 1 reports late. The guard before the fix
(`runsFreeAtOld`) holds, and its owe of entry 2 makes `a` a live start beside `b` under `t`. The copy's guard refuses,
and the report owes nothing (`witness`). The control: `a` holds no start in the queue and runs alone under its own
occupant. Both guards hold, and the owe keeps the invariant (`control`). -/

namespace GroupHeadReowe

open Witness

def checkStep : LineStep := { (stepOf StepPhase "checker" "c") with together := true }

def groupLine : List LineStep :=
  [stepOf Planning Planner "p", stepOf Implementing Implementer "i" true, stepOf Testing Tester "t", checkStep]

/-- Task `a` at its tester (place 3), the group's first member, waiting for nothing. -/
def gtask : Task := { task with line := groupLine, «at» := 3 }

def testStep : LineStep := stepOf Testing Tester "t"

def waiterStart : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 3, phase := Testing }

/-- `a`'s tester's start, held in the agent queue (`waitMember`). -/
def waiter : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 3, role := Tester, claim := "t",
    agent := (agentOfStep testStep "t").planned, claimAgent := (agentOfStep testStep "t").claim,
    since := 50, episode := 9, start := waiterStart }

def headRuns : List Run := runs.take 3 ++ [run 3 Tester "t" 2]

def waits : State :=
  { at_ 3 with
    tasks := [gtask, { gtask with id := "b" }],
    runs := headRuns,
    agentWaiters := [waiter],
    runningAgentsKnown := true,
    runningAgents := [{ task := "b", place := 3, agent := "", claimAgent := "t", childrenHeld := false }],
    lastEffect := 9 }

/-- The late report of `a`'s tester entry 1, at a head the pull request does not name. -/
def late : Report := { tester "pass" with commit := "h1" }

/-- The start the guard before the fix owes: `a`'s tester entry 2 again. -/
def reowed : Owe := { waiterStart with entry := 2 }

theorem witness :
    AgentInv waits ∧ invalidAgentWait waits waiter = "" ∧
    runsFreeAtOld waits.tasks "a" 3 = true ∧ runsFreeAt waits "a" 3 = false ∧
    ¬ OneLiveStartPerAgent (owe { s := waits, effects := [], «at» := 200 } EffectOweEntry reowed).s ∧
    (step waits (NewReport 200 late)).1.owed = [] ∧ AgentInv (step waits (NewReport 200 late)).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- `a` at its tester, holding no start in the queue, under its own occupant, alone. -/
def runsAlone : State :=
  { at_ 3 with
    tasks := [gtask], runs := headRuns, runningAgentsKnown := true,
    runningAgents := [{ task := "a", place := 3, agent := "", claimAgent := "t", childrenHeld := false }],
    lastEffect := 9 }

theorem control :
    AgentInv runsAlone ∧ runsFreeAtOld runsAlone.tasks "a" 3 = true ∧ runsFreeAt runsAlone "a" 3 = true ∧
    AgentInv (owe { s := runsAlone, effects := [], «at» := 200 } EffectOweEntry reowed).s ∧
    AgentInv (step runsAlone (NewReport 200 late)).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end GroupHeadReowe

/-- info: 'Workflow.StartAgentReport.report_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentReport.report_keeps_of
/-- info: 'Workflow.StartAgentReport.runsFreeAt_solo' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentReport.runsFreeAt_solo
/-- info: 'Workflow.StartAgentReport.behind_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentReport.behind_keeps
/-- info: 'Workflow.GroupHeadReowe.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupHeadReowe.witness
/-- info: 'Workflow.GroupHeadReowe.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms GroupHeadReowe.control

end Workflow
