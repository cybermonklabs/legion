import Cores.Workflow.StartAgentRelease
set_option maxErrors 100000

namespace Workflow

open StartAgent StartAgentStep

open StartAgentMove StartAgentRelease

namespace StartAgentGroup

open ProgressEntry (Grows grows_of_eq grows_emit grows_mootOwed grows_putTask grows_enter grows_enterReady_agent
  grows_removeAgentWait)

private theorem grows_startMemberWait (st : Stepping) (ti i : Nat) : Grows st (startMemberWait st ti i) := by
  unfold startMemberWait
  dsimp only
  exact ((grows_emit _ _).trans (grows_removeAgentWait _ _)).trans
    ((grows_of_eq rfl rfl).trans ((grows_enterReady_agent _ _ _ _ _ _ _ _ _).trans (grows_of_eq rfl rfl)))

private theorem startMemberWait_keeps (st : Stepping) (ti i : Nat)
    (hti : (taskIndex st.s.tasks (st.s.agentWaiters.getD i default).task).1 = ti)
    (hvalid : invalidAgentWait st.s (st.s.agentWaiters.getD i default) = "")
    (hready : agentWaitReady st.s i = true)
    (hmember : memberStanding (st.s.tasks.getD ti default) (st.s.agentWaiters.getD i default).place = true)
    (h : AgentInv st.s) :
    (startMemberWait st ti i).s.tasks = st.s.tasks ∧ AgentInv (startMemberWait st ti i).s := by
  have hstart := startsMember st i
  dsimp only at hstart
  rw [hti] at hstart
  have hn : (stepAt (st.s.tasks.getD ti default) (st.s.agentWaiters.getD i default).place).1.phase ≠ Merging :=
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped
      (memberStanding_parts hmember).2.2.1) (memberStanding_parts hmember).2.2.2)).2.2
  have hfalse : ((stepAt (st.s.tasks.getD ti default) (st.s.agentWaiters.getD i default).place).1.phase ==
      Merging) = false := by simpa using hn
  refine ⟨?_, fromMember_keeps hvalid hready (by rw [hti]; exact hmember) hstart h⟩
  unfold StartFromMember at hstart
  dsimp only at hstart
  rw [hti] at hstart
  obtain ⟨hs, -⟩ := hstart.2.2 (by rw [hfalse]; rfl) (by rw [hfalse]; rfl)
  rw [hs]

private theorem grows_startWaitingMembers (st : Stepping) (ti : Nat) : Grows st (startWaitingMembers st ti) := by
  exact startWaitingMembers_inv (fun b => Grows st b) (Grows.refl _) fun b i hb _ _ _ _ =>
    hb.trans (grows_startMemberWait b ti i)

theorem startWaitingMembers_keeps (st : Stepping) (ti : Nat) (hi : ti < st.s.tasks.length)
    (h : AgentInv st.s) : AgentInv (startWaitingMembers st ti).s := by
  unfold startWaitingMembers
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact h
  · rename_i hs
    have hm : memberStanding (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» = true := by
      cases he : memberStanding (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»
      · simp [he] at hs
      · rfl
    obtain ⟨hstate, hwait, hgroup, -⟩ := memberStanding_parts hm
    refine (C5Reach.forIn_keep (fun b : Stepping => b.s.tasks = st.s.tasks ∧ AgentInv b.s)
      ⟨rfl, h⟩ ?_).2
    intro p hp b hb
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
    split
    · exact hb
    · rename_i hlen
      split
      · exact hb
      · rename_i hready
        let i := (b.s.agentWaiters.findIdx? fun w =>
          w.task == (st.s.tasks.getD ti default).id && w.place == p && w.episode != 0).getD b.s.agentWaiters.length
        have hpr := findIdx_getD_pred (Nat.lt_of_not_le hlen)
        have hw : (b.s.agentWaiters.getD i default).task = (st.s.tasks.getD ti default).id ∧
            (b.s.agentWaiters.getD i default).place = p := by
          simp only [Bool.and_eq_true, beq_iff_eq] at hpr
          exact hpr.1
        have hidx : (taskIndex b.s.tasks (b.s.agentWaiters.getD i default).task).1 = ti := by
          rw [hb.1, hw.1, C5Frames.taskIndex_nodup h.2.2 hi]
        have hv : invalidAgentWait b.s (b.s.agentWaiters.getD i default) = "" := by
          by_cases he : invalidAgentWait b.s (b.s.agentWaiters.getD i default) = ""
          · exact he
          · exact (hready (by simp [i, he])).elim
        have hr : agentWaitReady b.s i = true := by
          cases he : agentWaitReady b.s i
          · exact (hready (by simp [i, he])).elim
          · rfl
        have hmem : memberStanding (b.s.tasks.getD ti default) (b.s.agentWaiters.getD i default).place = true := by
          rw [hb.1, hw.2]
          rcases hstate with hstate | hstate <;> simp [memberStanding, hstate, hwait, hgroup, hp]
        obtain ⟨ht, hk⟩ := startMemberWait_keeps b ti i hidx hv hr hmem hb.2
        exact ⟨ht.trans hb.1, hk⟩

private theorem grows_enterGroupAgain (st : Stepping) (ti : Nat) (place : Int64) :
    Grows st (enterGroupAgain st ti place) := by
  unfold enterGroupAgain
  dsimp only
  exact ((grows_mootOwed _ _ _).trans (grows_putTask _ _ _)).trans (grows_enter _ _ _ _ _ _)

theorem enterGroupAgain_keeps (st : Stepping) (ti : Nat) (place : Int64) (hi : ti < st.s.tasks.length)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (enterGroupAgain st ti place).effects) : AgentInv (enterGroupAgain st ti place).s := by
  unfold enterGroupAgain at hids ⊢
  dsimp only at hids ⊢
  let t := st.s.tasks.getD ti default
  let base := mootOwed st (fun o => o.task == t.id && (groupOf t).contains o.place) Core.NoLongerWanted
  have ht : base.s.tasks = st.s.tasks := C5Reach.mootOwed_tasks _ _ _
  have hb := calm_keeps (mootOwed_calm st _ _) h
  exact entry_inv st base _ ti { t with «at» := place } (by rw [ht]; exact hi) (by rw [ht])
    (hb.but _) false _ _ default h0 (grows_mootOwed _ _ _) (Grows.refl _) hids

private theorem endGroupRunsLoop_frame (t : Task) (carried : MemberReport) (target : Int64) :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord),
      Fixed acc.1.s (endGroupRunsLoop t carried target ms acc).1.s ∧
        Grows acc.1 (endGroupRunsLoop t carried target ms acc).1
  | [], acc => ⟨Fixed.refl _, Grows.refl acc.1⟩
  | m :: ms, (st, ended, worked) => by
    let n := (endingOf st.s (memberView t m.place) m.step.phase m.row m.entry).1
    have ht : Fixed st.s (if ms.isEmpty then st else tellEnded st n).s ∧
        Grows st (if ms.isEmpty then st else tellEnded st n) := by
      split
      · exact ⟨Fixed.refl _, Grows.refl _⟩
      · exact ⟨fixed_tellEnded _ _, ProgressEntry.grows_tellEnded _ _⟩
    by_cases hp : (m.place == carried.place) = true
    · simp only [endGroupRunsLoop, hp, ↓reduceIte]
      obtain ⟨hf, hg⟩ := endGroupRunsLoop_frame t carried target ms _
      exact ⟨ht.1.trans hf, ht.2.trans hg⟩
    · simp only [endGroupRunsLoop, hp, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨hf, hg⟩ := endGroupRunsLoop_frame t carried target ms _
      exact ⟨(ht.1.trans (fixed_emit _ _)).trans hf, (ht.2.trans (grows_emit _ _)).trans hg⟩

private theorem endMembersHeld_frame (t : Task) : ∀ (ms : List MemberReport) (st : Stepping),
    Fixed st.s (endMembersHeld t ms st).s ∧ Grows st (endMembersHeld t ms st)
  | [], st => ⟨Fixed.refl _, Grows.refl st⟩
  | _ :: ms, st => by
    simp only [endMembersHeld]
    obtain ⟨hf, hg⟩ := endMembersHeld_frame t ms _
    exact ⟨(fixed_emit _ _).trans hf, (grows_emit _ _).trans hg⟩

private theorem holdAttestedAt_frame (st : Stepping) (ti : Nat) (place : Int64)
    (hi : ti < st.s.tasks.length) (h : AgentInv st.s) :
    let out := (holdAttestedAt st ti place).2.2.2
    AgentInv out.s ∧ out.s.tasks.length = st.s.tasks.length ∧ Grows st out := by
  unfold holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact ⟨h, rfl, Grows.refl _⟩
    | refine C5Reach.forIn_keep (fun b : Stepping =>
        AgentInv b.s ∧ b.s.tasks.length = st.s.tasks.length ∧ Grows st b)
        ⟨waitAttestation_keeps _ _ hi h, (waitAttestation_frameAt st ti).1,
          ProgressEntry.grows_waitAttestation _ _⟩ ?_
      intro _ _ b hb
      have hf := fixed_tellInputHead b _ _ _ _
      exact ⟨hf.keeps hb.1, by rw [hf.1, hb.2.1], hb.2.2.trans (ProgressEntry.fr_tellInputHead _ _ _ _ _).2⟩

private theorem holdMembersAttested_frame (ti : Nat) :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure),
      ti < acc.1.s.tasks.length → AgentInv acc.1.s →
      AgentInv (holdMembersAttested ti ms acc).1.s ∧
        (holdMembersAttested ti ms acc).1.s.tasks.length = acc.1.s.tasks.length ∧
        Grows acc.1 (holdMembersAttested ti ms acc).1
  | [], _, _, h => ⟨h, rfl, Grows.refl _⟩
  | m :: ms, (st, held, failures), hi, h => by
    by_cases hp : (!m.passed) = true
    · simp only [holdMembersAttested, hp, ↓reduceIte]
      obtain ⟨hk, hl, hg⟩ := holdAttestedAt_frame st ti m.place hi h
      obtain ⟨hk', hl', hg'⟩ := holdMembersAttested_frame ti ms _ (by rw [hl]; exact hi) hk
      exact ⟨hk', hl'.trans hl, hg.trans hg'⟩
    · simp only [holdMembersAttested, hp, Bool.false_eq_true, ↓reduceIte]
      exact holdMembersAttested_frame ti ms _ hi h

private theorem grows_returnFailedInput (task : String) (carried : Handoff) (st : Stepping) (f : GroupFailure) :
    Grows st (returnFailedInput st task f carried) := by
  rw [returnFailedInput_eq]
  exact grows_returnInputStep _ _ _ _ _

private theorem grows_returnFailures (task : String) (carried : Handoff) :
    ∀ (fs : List GroupFailure) (st : Stepping),
      Grows st (fs.foldl (fun b f => returnFailedInput b task f carried) st)
  | [], st => Grows.refl st
  | f :: fs, st =>
    (grows_returnFailedInput task carried st f).trans (grows_returnFailures task carried fs _)

private theorem returnFailures_keeps (task : String) (carried : Handoff) :
    ∀ (fs : List GroupFailure) (st : Stepping), AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (fs.foldl (fun b f => returnFailedInput b task f carried) st).effects →
      AgentInv (fs.foldl (fun b f => returnFailedInput b task f carried) st).s
  | [], _, h, _, _ => h
  | f :: fs, st, h, h0, hids => by
    have hg := grows_returnFailedInput task carried st f
    have hp := idsPositive_of_grows (grows_returnFailures task carried fs (returnFailedInput st task f carried)) hids
    have hk : AgentInv (returnFailedInput st task f carried).s := by
      rw [returnFailedInput_eq] at hp ⊢
      exact returnInputStep_keeps _ _ _ _ _ h h0 hp
    exact returnFailures_keeps task carried fs _ hk (counter hg h0 hp) hids

theorem passGroup_keeps (st : Stepping) (ti : Nat) (reports : List MemberReport) (hi : ti < st.s.tasks.length)
    (hgroup : st.group = none) (hwait : (st.s.tasks.getD ti default).wait ≠ WaitAttestation)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (passGroup st ti reports).effects) :
    AgentInv (passGroup st ti reports).s := by
  let t := st.s.tasks.getD ti default
  let ended := endGroupRuns st t reports (carriedOf reports false) 0
  let next := { t with groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }
  let base := { ended.1 with s.tasks := putTask ended.1.s.tasks ti next, carry := groupReportsOf reports }
  let moved := moveOn base ti (carriedReport (carriedOf reports false)) ended.2.1 ended.2.2
  change AgentInv moved.s
  change IdsPositive moved.effects at hids
  have hE : Fixed st.s ended.1.s ∧ Grows st ended.1 :=
    endGroupRunsLoop_frame t (carriedOf reports false) 0 reports (st, default, default)
  have hlt : ti < ended.1.s.tasks.length := by rw [hE.1.1]; exact hi
  have hIB : AgentInvBut base.s t.id := by
    have hx : next.id = (ended.1.s.tasks.getD ti default).id := by rw [hE.1.1]
    have hc := calmBut_of_alikeAt (X := ended.1.s) (Y := base.s) (k := ti) rfl rfl rfl
      (fun _ ho => ho) rfl rfl (hE.1.keeps h).2.2 (alikeAt_set _ _ hx)
    refine calmBut_keeps_but' ?_ ((hE.1.keeps h).but t.id)
    rw [← hx] at hc
    exact hc
  have hget : base.s.tasks.getD ti default = next := getD_set_self_proof hlt
  have hBG : Grows st base := hE.2.trans (grows_of_eq rfl rfl)
  refine moveOn_keeps_from base ti _ _ _ ?_ ?_ ?_
    (counter hBG h0 (idsPositive_of_grows (ProgressEntry.grows_moveOn _ _ _ _ _) hids)) hids
  · simpa [base, putTask] using hlt
  · rw [hget]
    exact hIB
  · rintro (hG | hW)
    · exact (hG (by
        show ended.1.group = none
        unfold ended endGroupRuns
        have hg : ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord),
            (endGroupRunsLoop t (carriedOf reports false) 0 ms acc).1.group = acc.1.group := by
          intro ms
          induction ms with
          | nil => intro acc; rfl
          | cons m ms ih =>
            rintro ⟨q, n, r⟩
            unfold endGroupRunsLoop
            dsimp only
            split <;> rw [ih] <;> dsimp only <;> (split <;> unfold tellEnded <;> split <;> rfl)
        rw [hg]
        exact hgroup)).elim
    · rw [hget] at hW
      exact (hwait hW).elim

private theorem grows_endRunStopped (st : Stepping) (run : OpenRun) : Grows st (endRunStopped st run) := by
  unfold endRunStopped
  dsimp only
  refine Grows.trans ?_ (grows_emit _ _)
  split
  · exact grows_mootOwed _ _ _
  · exact Grows.refl _

private theorem grows_endRerunRuns (st : Stepping) (task : String) (rs : List (MemberReport × String)) :
    Grows st (endRerunRuns st task rs) := by
  have loop : ∀ (runs : List OpenRun) (base : Stepping), Grows base (runs.foldl endRunStopped base) := by
    intro runs
    induction runs with
    | nil => exact Grows.refl
    | cons r rs ih => intro base; exact (grows_endRunStopped base r).trans (ih _)
  unfold endRerunRuns
  dsimp only
  exact (loop _ _).trans (grows_of_eq rfl rfl)

private theorem grows_rerunEach (ti : Nat) :
    ∀ (rs : List (MemberReport × String)) (st : Stepping), Grows st (rerunEach st ti rs)
  | [], st => Grows.refl st
  | (r, reason) :: rs, st =>
    (ProgressEntry.grows_enterMember st _ r.place false default reason default).trans (grows_rerunEach ti rs _)

private theorem grows_rerunMembers (st : Stepping) (ti : Nat) (reports stale : List MemberReport) (head : String) :
    Grows st (rerunMembers st ti reports stale head) := by
  unfold rerunMembers
  dsimp only
  exact ((grows_putTask _ _ _).trans (grows_endRerunRuns _ _ _)).trans (grows_rerunEach _ _ _)

private theorem grows_holdAttestedAt (st : Stepping) (ti : Nat) (place : Int64) :
    Grows st (holdAttestedAt st ti place).2.2.2 := by
  unfold holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact C5Reach.forIn_keep (fun b : Stepping => Grows st b) (ProgressEntry.grows_waitAttestation st ti)
        fun _ _ b hb => hb.trans (ProgressEntry.fr_tellInputHead b _ _ _ _).2

private theorem grows_holdMembersAttested (ti : Nat) :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool × List GroupFailure),
      Grows acc.1 (holdMembersAttested ti ms acc).1
  | [], acc => Grows.refl acc.1
  | m :: ms, (st, held, fs) => by
    by_cases hp : (!m.passed) = true
    · simp only [holdMembersAttested, hp, ↓reduceIte]
      exact (grows_holdAttestedAt st ti m.place).trans (grows_holdMembersAttested ti ms _)
    · simp only [holdMembersAttested, hp, Bool.false_eq_true, ↓reduceIte]
      exact grows_holdMembersAttested ti ms _

private theorem grows_returnGroupAttested (st : Stepping) (ti : Nat) (reports : List MemberReport) :
    Grows st (returnGroupAttested st ti reports).2 := by
  unfold returnGroupAttested
  dsimp only
  split
  · exact Grows.refl _
  · split
    · exact Grows.refl _
    · exact (grows_holdMembersAttested ti reports (st, false, [])).trans
        ((grows_of_eq rfl rfl).trans ((grows_returnFailures _ _ _ _).trans
          ((grows_of_eq rfl rfl).trans (endMembersHeld_frame _ reports _).2)))

private theorem grows_returnGroup (st : Stepping) (ti : Nat) (reports : List MemberReport) :
    Grows st (returnGroup st ti reports) := by
  unfold returnGroup
  dsimp only
  split
  · exact grows_returnGroupAttested _ _ _
  · exact (endGroupRunsLoop_frame _ _ _ reports (st, default, default)).2.trans
      ((grows_of_eq rfl rfl).trans ((ProgressEntry.grows_returnWork _ _ _ _ _ _ _).trans (grows_of_eq rfl rfl)))

private theorem grows_passGroup (st : Stepping) (ti : Nat) (reports : List MemberReport) :
    Grows st (passGroup st ti reports) := by
  unfold passGroup
  dsimp only
  exact (endGroupRunsLoop_frame _ _ _ reports (st, default, default)).2.trans
    ((grows_of_eq rfl rfl).trans ((ProgressEntry.grows_moveOn _ _ _ _ _).trans (grows_of_eq rfl rfl)))

theorem grows_settleGroup (st : Stepping) (ti : Nat) : Grows st (settleGroup st ti) := by
  unfold settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_startWaitingMembers _ _
    | exact grows_rerunMembers _ _ _ _ _
    | exact grows_enterGroupAgain _ _ _
    | exact grows_returnGroup _ _ _
    | exact grows_passGroup _ _ _

end StartAgentGroup

namespace ReportedGroupHead

open C5Witness

def before : State :=
  { turnHeld with
    runningAgentsKnown := true
    runningAgents := [{ task := "a", place := 2, agent := "x", claimAgent := "t", childrenHeld := false }] }

def event : Event := NewReport 200 testerPass

def SnapshotBefore (s : State) : Prop :=
  s.runningAgentsKnown = true ∧ s.runningAgents.Pairwise OccBefore ∧
    ∀ t ∈ s.tasks, t.state = TaskRunning → t.agentHeldByChildren = false →
      ((t.wait = "" ∧ ¬ WaitsAt s t) ∨
        ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at» ∧ o.role = (stepAt t t.«at»).1.role) →
      Reserves s t → ∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = t.«at» ∧
        a.childrenHeld = false ∧ Occupies a (agentOf s t)

instance (s : State) : Decidable (SnapshotBefore s) := by unfold SnapshotBefore; infer_instance

/- The first place's report frees its agent even when the next member has not reported yet. -/

theorem witness :
    AgentInv before ∧ 0 ≤ before.lastEffect.toInt ∧ IdsPositive (step before event).2 ∧
    tookReport ((step before event).1.tasks.getD 0 default) 2 = true ∧
    ((step before event).1.runningAgents.map (·.place)) = [3] ∧
    SnapshotBefore before ∧ ¬ SnapshotBefore (step before event).1 ∧ AgentInv (step before event).1 := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

def solo : State :=
  { before with
    tasks := [{ before.tasks.getD 0 default with line := turnLine.take 2 }]
    agentWaiters := [] }

theorem control :
    grouped (solo.tasks.getD 0 default) = false ∧ AgentInv solo ∧ SnapshotBefore solo ∧
    AgentInv (step solo event).1 ∧ SnapshotBefore (step solo event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

/-- The reachability claim belongs to the proof of progress after each fact, not to `AgentInv`. It states that in
every state `s` reached by a run with the engine's writes, for `t ∈ s.tasks` with `grouped t = true` and
`tookReport t t.«at» = true`, every `p ∈ groupOf t` with `tookReport t p = false` has one of:

* `∃ o ∈ s.owed, o.task = t.id ∧ o.place = p`
* `∃ a ∈ s.runningAgents, a.task = t.id ∧ a.place = p ∧ a.childrenHeld = false`
* `∃ w ∈ s.agentWaiters, w.task = t.id ∧ w.place = p ∧ invalidAgentWait s w = ""`
* `(stepAt t p).1.phase = Accepting ∧ ∃ r ∈ s.runs, r.task = t.id ∧ r.place = p ∧
  r.role = (stepAt t p).1.role`

The held-start case is necessary even when the hand-off did start or queue every member (`blocked_member`).
Without reachability, the snapshot and distinct-task invariant admits a member never started (`missing_member`). -/
def busy : State :=
  { turnBusy with
    runningAgentsKnown := true
    runningAgents := before.runningAgents ++
      [{ task := "z", place := 1, agent := "y", claimAgent := "j", childrenHeld := false }] }

def blocked : Stepping := { s := (step busy event).1, effects := [], «at» := 200 }

theorem blocked_member :
    AgentInv busy ∧ AgentInv blocked.s ∧ grouped (blocked.s.tasks.getD 0 default) = true ∧
    tookReport (blocked.s.tasks.getD 0 default) 2 = true ∧
    blocked.s.runningAgents.all (·.task != "a") = true ∧ blocked.s.owed.all (·.task != "a") = true ∧
    blocked.s.agentWaiters.any (fun w => w.task == "a" && w.place == 3 && invalidAgentWait blocked.s w == "") =
      true := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem blocked_no_settle : settleGroup blocked 0 = blocked := rfl

def unstarted : State := { before with agentWaiters := [] }

def stranded : Stepping := { s := (step unstarted event).1, effects := [], «at» := 200 }

theorem missing_member :
    AgentInv unstarted ∧ AgentInv stranded.s ∧
    groupOf (stranded.s.tasks.getD 0 default) = [2, 3] ∧
    tookReport (stranded.s.tasks.getD 0 default) 2 = true ∧
    tookReport (stranded.s.tasks.getD 0 default) 3 = false ∧
    memberStarted stranded.s (stranded.s.tasks.getD 0 default) 3 = false ∧
    stranded.s.runningAgents.isEmpty = true ∧ stranded.s.owed.isEmpty = true ∧
    stranded.s.agentWaiters.isEmpty = true := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

theorem missing_no_settle : settleGroup stranded 0 = stranded := rfl

end ReportedGroupHead

/-- info: 'Workflow.ReportedGroupHead.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.witness
/-- info: 'Workflow.ReportedGroupHead.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.control
/-- info: 'Workflow.ReportedGroupHead.blocked_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.blocked_member
/-- info: 'Workflow.ReportedGroupHead.blocked_no_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.blocked_no_settle
/-- info: 'Workflow.ReportedGroupHead.missing_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.missing_member
/-- info: 'Workflow.ReportedGroupHead.missing_no_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReportedGroupHead.missing_no_settle

end Workflow
