import Cores.Workflow.JoinRules
import Cores.Workflow.StartAgentRelease
import Cores.Workflow.RevokeRules
import Cores.Workflow.StartAgentReport
set_option maxErrors 100000

namespace Workflow

open StartAgent StartAgentStep

open StartAgentMove StartAgentRelease
open AwaitAgentRepeat (emit_effects not_answer_of)
open HandGroup (groupOf_eq_cons at_not_mem_groupAfter)
open Progress (IdsPositive)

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
  have hn : (stepAt (st.s.tasks.getD ti default) (st.s.agentWaiters.getD i default).place).1.phase ≠ Merging :=
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped
      (memberStanding_parts hmember).2.2.1) (memberStanding_parts hmember).2.2.2)).2.2
  have hfalse : ((stepAt (st.s.tasks.getD
      (taskIndex st.s.tasks (st.s.agentWaiters.getD i default).task).1 default)
      (st.s.agentWaiters.getD i default).place).1.phase == Merging) = false := by
    rw [hti]
    exact beq_eq_false_iff_ne.mpr hn
  rw [← hti]
  refine ⟨?_, fromMember_keeps hvalid hready (by rw [hti]; exact hmember) hstart h⟩
  unfold StartFromMember at hstart
  dsimp only at hstart
  obtain ⟨hs, -⟩ := hstart.2.2 (by rw [hfalse]; rfl) (by rw [hfalse]; rfl)
  rw [hs]

private theorem grows_startWaitingMembers (st : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter) :
    Grows st (startWaitingMembers st ti inputWaiters) := by
  unfold startWaitingMembers
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact Grows.refl _
  · refine C5Reach.forIn_keep (fun b : Stepping => Grows st b) (Grows.refl _) ?_
    intro _ _ b hb
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
    repeat' split
    all_goals first | exact hb | exact hb.trans (grows_startMemberWait _ _ _)

theorem startWaitingMembers_keeps (st : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter)
    (hi : ti < st.s.tasks.length) (h : AgentInv st.s) : AgentInv (startWaitingMembers st ti inputWaiters).s := by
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
      (⟨rfl, h⟩ : st.s.tasks = st.s.tasks ∧ AgentInv st.s) ?_).2
    intro p hp b hb
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
    split
    · exact hb
    rename_i hlen
    split
    · exact hb
    split
    · exact hb
    rename_i hready
    let i := (b.s.agentWaiters.findIdx? fun w =>
      w.task == (st.s.tasks.getD ti default).id && w.place == p && w.episode != 0).getD b.s.agentWaiters.length
    have hlt : i < b.s.agentWaiters.length := Nat.lt_of_not_le hlen
    have hpr := findIdx_getD_pred hlt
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
      rcases hstate with hstate | hstate <;> simp [memberStanding, hstate, hwait, hgroup, List.contains_iff_mem, hp]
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

private theorem returnFailedInput_other (st : Stepping) (task : String) (f : GroupFailure) (c : Handoff)
    (ti : Nat) (h : AgentInv st.s) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hO : ¬ OwedAt st.s (st.s.tasks.getD ti default)) :
    let out := returnFailedInput st task f c
    out.s.tasks.length = st.s.tasks.length ∧
      out.s.tasks.getD ti default = st.s.tasks.getD ti default ∧
      ¬ OwedAt out.s (st.s.tasks.getD ti default) := by
  rw [returnFailedInput_eq]
  by_cases hc : (!revocable (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) ||
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks f.input).1 default) == 0) = true
  · rw [returnInputStep_skipped _ _ _ _ _ hc]
    exact ⟨rfl, rfl, hO⟩
  rw [← returnInput_returnInputStep _ _ _ _ _ (Bool.of_not_eq_true hc), returnInput_unfold]
  dsimp only
  let k := (taskIndex st.s.tasks f.input).1
  let u := st.s.tasks.getD k default
  let place := lastImplementation u
  let q := leftFrom st u place
  let T := returnedTask q f.input place
  have hlt := index_lt_of_kept hc
  have hne : k ≠ ti := by
    intro he
    apply hc
    have hu : u.state = TaskRunning := by
      dsimp only [u]
      rw [he]
      exact hrun
    have hr : revocable u = false := by simp [revocable, hu, TaskRunning, TaskPassed, TaskVerifying, TaskDone]
    show (!revocable u || place == 0) = true
    simp [hr]
  have hq : q.s.tasks = st.s.tasks := C5Reach.leftFrom_tasks _ _ _
  have hqk : (taskIndex q.s.tasks f.input).1 = k := by rw [hq]
  have hqt : q.s.tasks.getD k default = u := by rw [hq]
  have hqN : (q.s.tasks.map (·.id)).Nodup := by rw [hq]; exact h.2.2
  have hqL : k < q.s.tasks.length := by rw [hq]; exact hlt
  have hqid : (q.s.tasks.getD k default).id = T.id := by unfold T returnedTask; rw [hqk]
  have hk' : (taskIndex q.s.tasks T.id).1 = k := by rw [← hqid, C5Frames.taskIndex_nodup hqN hqL]
  have hT : T.id ≠ (st.s.tasks.getD ti default).id := by
    rw [← hqid, hq]
    intro hid
    have hti : ti < st.s.tasks.length := by
      refine Classical.byContradiction fun hnone => ?_
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none] at hrun
      exact absurd hrun (by decide)
    have heq : (k, true) = (ti, true) := (C5Frames.taskIndex_nodup h.2.2 hlt).symm.trans
      ((congrArg (taskIndex st.s.tasks) hid).trans (C5Frames.taskIndex_nodup h.2.2 hti))
    exact hne (congrArg Prod.fst heq)
  have he := enters (B := q) (i := k) (T' := T) hqid hk' hqL true c "" default
  dsimp only at he
  have he' : Entry q k T true c "" default [] (returnEntered q f.input place c).s
      (returnEntered q f.input place c).effects := by
    unfold returnEntered putTask
    rw [hqk]
    exact he.2.2.2
  obtain ⟨nt, hnt⟩ := SettleAttest.entry_tasks he'
  have hu' := RevokeRules.entry_others he' hne
  have hO' := RevokeRules.entry_owedAt_other he' (st.s.tasks.getD ti default) (Ne.symm hT)
  let why := returnWhy st.s { (default : Task) with id := task, «at» := f.place } f.row f.input
  obtain ⟨ws, hws⟩ := markAgentWait_eq
    { returnEntered q f.input place c with effects :=
      oweFailedFrom (returnEntered q f.input place c).effects q.effects.length f.input place why }
    q.effects.length f.input (place := place) why
  rw [hws]
  refine ⟨by rw [hnt, List.length_set, hq], hu'.trans (by rw [hq]), ?_⟩
  intro ho
  apply hO
  have h := hO'.1 ho
  unfold q leftFrom at h
  split at h
  · rw [mootOwed_eq] at h
    obtain ⟨o, hoe, hm⟩ := h
    exact ⟨o, (List.mem_filter.1 hoe).1, hm⟩
  · exact h

private theorem endGroupRunsLoop_group (t : Task) (carried : MemberReport) (target : Int64)
    (ms : List MemberReport) (acc : Stepping × Notice × StepRecord) :
    (endGroupRunsLoop t carried target ms acc).1.group = acc.1.group := by
  induction ms generalizing acc with
  | nil => rfl
  | cons m ms ih =>
    obtain ⟨st, ended, worked⟩ := acc
    unfold endGroupRunsLoop
    dsimp only
    split <;> rw [ih] <;> dsimp only
    all_goals (split <;> first | rfl | (unfold tellEnded; split <;> rfl))

private theorem groupMoveBase_inv (st ended : Stepping) (ti : Nat) (t : Task) (reports : List MemberReport)
    (hf : Fixed st.s ended.s) (hid : t.id = (st.s.tasks.getD ti default).id) (h : AgentInv st.s) :
    AgentInvBut { ended with s.tasks := putTask ended.s.tasks ti t, carry := groupReportsOf reports }.s t.id := by
  let base := { ended with s.tasks := putTask ended.s.tasks ti t, carry := groupReportsOf reports }
  have hx : t.id = (ended.s.tasks.getD ti default).id := by rw [hf.1]; exact hid
  have hc := calmBut_of_alikeAt (X := ended.s) (Y := base.s) (k := ti) rfl rfl rfl
    (fun _ ho => ho) rfl rfl (hf.keeps h).2.2 (alikeAt_set _ _ hx)
  refine calmBut_keeps_but' ?_ ((hf.keeps h).but t.id)
  rw [← hx] at hc
  exact hc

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
  have hIB : AgentInvBut base.s t.id := groupMoveBase_inv st ended.1 ti next reports hE.1 rfl h
  have hget : base.s.tasks.getD ti default = next := getD_set_self_proof hlt
  have hBG : Grows st base := hE.2.trans (grows_of_eq rfl rfl)
  refine moveOn_keeps_from base ti _ _ _ ?_ ?_ ?_
    (counter hBG h0 (idsPositive_of_grows (ProgressEntry.grows_moveOn _ _ _ _ _) hids)) hids
  · simpa [base, putTask] using hlt
  · rw [hget]
    exact hIB
  · rintro (hG | hW)
    · exact (hG (show ended.1.group = none from
        (endGroupRunsLoop_group t (carriedOf reports false) 0 reports (st, default, default)).trans hgroup)).elim
    · rw [hget] at hW
      exact (hwait hW).elim

private theorem returnPlace_ne_zero (t : Task) (rt : Int64) (ha : t.«at» ≠ 0) : returnPlace t rt ≠ 0 := by
  unfold returnPlace
  split
  · rename_i hp
    rintro rfl
    exact absurd hp (by decide)
  · dsimp only
    split
    · rename_i hn
      simpa using hn
    · exact ha

theorem returnGroup_unheld_keeps (st : Stepping) (ti : Nat) (reports : List MemberReport)
    (hi : ti < st.s.tasks.length) (hgroup : st.group = none)
    (hwait : (st.s.tasks.getD ti default).wait ≠ WaitAttestation)
    (hplace : (st.s.tasks.getD ti default).«at» ≠ 0)
    (hheld : (returnGroupAttested st ti reports).1 = false)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (returnGroup st ti reports).effects) :
    AgentInv (returnGroup st ti reports).s := by
  unfold returnGroup at hids ⊢
  dsimp only at hids ⊢
  simp only [hheld, Bool.false_eq_true, ↓reduceIte] at hids ⊢
  let t := st.s.tasks.getD ti default
  let earliest := groupReturnTarget t (returnPlace (memberView t t.«at») 0) reports
  let carried := carriedOf reports true
  let ended := endGroupRuns st t reports (failedOwn reports carried) earliest
  let next := { t with groupTaken := [], groupReturnTo := 0 }
  let base := { ended.1 with s.tasks := putTask ended.1.s.tasks ti next, carry := groupReportsOf reports }
  let moved := returnWork base ti earliest (carriedReport carried) (rejectionOf reports) ended.2.1 ended.2.2
  change AgentInv moved.s
  change IdsPositive moved.effects at hids
  have hE : Fixed st.s ended.1.s ∧ Grows st ended.1 :=
    endGroupRunsLoop_frame t (failedOwn reports carried) earliest reports (st, default, default)
  have hlt : ti < ended.1.s.tasks.length := by rw [hE.1.1]; exact hi
  have hget : base.s.tasks.getD ti default = next := getD_set_self_proof hlt
  have hBG : Grows st base := hE.2.trans (grows_of_eq rfl rfl)
  refine returnWork_keeps_from base ti earliest _ _ _ _ ?_ ?_ ?_
    (counter hBG h0 (idsPositive_of_grows (ProgressEntry.grows_returnWork _ _ _ _ _ _ _) hids)) hids
  · simpa [base, putTask] using hlt
  · rw [hget]
    exact groupMoveBase_inv st ended.1 ti next reports hE.1 rfl h
  · rintro (hG | hW | hZ)
    · exact (hG (show ended.1.group = none from
        (endGroupRunsLoop_group t (failedOwn reports carried) earliest reports (st, default, default)).trans hgroup)).elim
    · rw [hget] at hW
      exact (hwait hW).elim
    · rw [hget] at hZ
      exact (returnPlace_ne_zero next earliest hplace hZ).elim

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

theorem grows_settleGroup (st : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter) :
    Grows st (settleGroup st ti inputWaiters) := by
  unfold settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_startWaitingMembers _ _ _
    | exact grows_rerunMembers _ _ _ _ _
    | exact grows_enterGroupAgain _ _ _
    | exact grows_returnGroup _ _ _
    | exact grows_passGroup _ _ _

private def HolderStatus (st : Stepping) (ti : Nat) (held : Bool) : Prop :=
  let t := st.s.tasks.getD ti default
  t.state = TaskRunning ∧
    if held then t.wait = WaitAttestation ∧ ¬ OwedAt st.s t else t.wait ≠ WaitAttestation

private theorem waitAttestation_holder (st : Stepping) (ti : Nat) (held : Bool) (hi : ti < st.s.tasks.length)
    (hkn : st.s.runningAgentsKnown = true) (h : HolderStatus st ti held) :
    HolderStatus (waitAttestation st ti) ti true := by
  by_cases hw : (st.s.tasks.getD ti default).wait = WaitAttestation
  · have hb : held = true := by
      cases held
      · exact ((show (st.s.tasks.getD ti default).wait ≠ WaitAttestation from h.2) hw).elim
      · rfl
    cases hb
    simpa [waitAttestation, hw] using h
  · obtain ⟨ht, _, _, _, ho, _, _⟩ := waitAttestation_state st ti hkn (by simpa using hw)
    have hg : (waitAttestation st ti).s.tasks.getD ti default =
        { st.s.tasks.getD ti default with wait := WaitAttestation } := by
      rw [ht, getD_set_self_proof hi]
    unfold HolderStatus
    dsimp only
    rw [hg]
    refine ⟨h.1, rfl, ?_⟩
    rintro ⟨o, hom, htask, hplace, hrole⟩
    have hp : (o.task == (st.s.tasks.getD ti default).id && o.place == (st.s.tasks.getD ti default).«at» &&
        o.role == (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) = true :=
      by simp [htask, hplace, hrole]
    rw [ho, List.mem_filter, hp] at hom
    exact absurd hom.2 (by decide)

private theorem HolderStatus.fixed {st x : Stepping} {ti : Nat} {held : Bool} (h : HolderStatus st ti held)
    (hf : Fixed st.s x.s) : HolderStatus x ti held := by
  unfold HolderStatus at h ⊢
  dsimp only at h ⊢
  rw [hf.1]
  cases held
  · exact h
  · exact ⟨h.1, h.2.1, fun ho => h.2.2 ((owed_same hf.2.2.2.2.1 _).1 ho)⟩

private theorem holdAttestedAt_holder (st : Stepping) (ti : Nat) (place : Int64) (held : Bool)
    (hi : ti < st.s.tasks.length) (hk : st.s.runningAgentsKnown = true) (h : HolderStatus st ti held) :
    HolderStatus (holdAttestedAt st ti place).2.2.2 ti (held || (holdAttestedAt st ti place).1) := by
  unfold holdAttestedAt
  simp only [Id.run_bind, Id.run_pure, id_run, id_pure]
  repeat' split
  all_goals first
    | simpa only [Bool.or_false] using h
    | (simp only [Bool.or_true]; exact C5Reach.forIn_keep (fun x : Stepping => HolderStatus x ti true)
        (waitAttestation_holder st ti held hi hk h) fun _ _ _ hs => hs.fixed (fixed_tellInputHead _ _ _ _ _))

private theorem holdMembersAttested_holder (ti : Nat) :
    ∀ (ms : List MemberReport) (a : Stepping × Bool × List GroupFailure),
      ti < a.1.s.tasks.length → AgentInv a.1.s → HolderStatus a.1 ti a.2.1 →
      HolderStatus (holdMembersAttested ti ms a).1 ti (holdMembersAttested ti ms a).2.1
  | [], _, _, _, h => h
  | m :: ms, (st, held, fs), hi, hinv, h => by
    by_cases hp : (!m.passed) = true
    · simp only [holdMembersAttested, hp, ↓reduceIte]
      obtain ⟨h1, h2, -⟩ := holdAttestedAt_frame st ti m.place hi hinv
      exact holdMembersAttested_holder ti ms _ (by rw [h2]; exact hi) h1
        (holdAttestedAt_holder st ti m.place held hi hinv.1.1 h)
    · simp only [holdMembersAttested, hp, Bool.false_eq_true, ↓reduceIte]
      exact holdMembersAttested_holder ti ms _ hi hinv h

private theorem returnFailures_holder (ti : Nat) (task : String) (carried : Handoff) :
    ∀ (fs : List GroupFailure) (st : Stepping), AgentInv st.s → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (fs.foldl (fun b f => returnFailedInput b task f carried) st).effects →
      HolderStatus st ti true → HolderStatus (fs.foldl (fun b f => returnFailedInput b task f carried) st) ti true
  | [], _, _, _, _, h => h
  | f :: fs, st, h, h0, hids, hh => by
    have hg := grows_returnFailedInput task carried st f
    have hp := idsPositive_of_grows (grows_returnFailures task carried fs (returnFailedInput st task f carried)) hids
    have hk : AgentInv (returnFailedInput st task f carried).s := by
      rw [returnFailedInput_eq] at hp ⊢
      exact returnInputStep_keeps _ _ _ _ _ h h0 hp
    obtain ⟨-, ht, hNoOwe⟩ := returnFailedInput_other st task f carried ti h hh.1 hh.2.2
    refine returnFailures_holder ti task carried fs _ hk (counter hg h0 hp) hids ?_
    unfold HolderStatus
    dsimp only
    rw [ht]
    exact ⟨hh.1, hh.2.1, hNoOwe⟩

theorem returnGroupAttested_keeps (st : Stepping) (ti : Nat) (reports : List MemberReport)
    (hi : ti < st.s.tasks.length) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (hw : (st.s.tasks.getD ti default).wait ≠ WaitAttestation) (h : AgentInv st.s)
    (h0 : 0 ≤ st.s.lastEffect.toInt) (hids : IdsPositive (returnGroupAttested st ti reports).2.effects) :
    AgentInv (returnGroupAttested st ti reports).2.s := by
  unfold returnGroupAttested at hids ⊢
  dsimp only at hids ⊢
  split at hids ⊢
  · exact h
  · split at hids ⊢
    · exact h
    · rename_i held
      let heldState := holdMembersAttested ti reports (st, false, [])
      let t := st.s.tasks.getD ti default
      let base := { heldState.1 with carry := groupReportsOf reports }
      let carried := carriedReport (carriedOf reports true)
      let ret := heldState.2.2.foldl (fun b f => returnFailedInput b t.id f carried) base
      let next := { ret.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 }
      let cleared := { ret with carry := [], s.tasks := putTask ret.s.tasks ti next }
      have hh := holdMembersAttested_holder ti reports (st, false, []) hi h ⟨hr, hw⟩
      have he : heldState.2.1 = true := by simpa [heldState] using held
      change HolderStatus base ti heldState.2.1 at hh
      rw [he] at hh
      have he' := holdMembersAttested_frame ti reports (st, false, []) hi h
      have hbase : AgentInv base.s := he'.1
      have hg0 : Grows st base := he'.2.2.trans (grows_of_eq rfl rfl)
      have hp : IdsPositive ret.effects := idsPositive_of_grows
        ((grows_of_eq rfl rfl : Grows ret cleared).trans (endMembersHeld_frame next reports cleared).2) hids
      have hbase0 := counter hg0 h0 (idsPositive_of_grows (grows_returnFailures t.id carried _ _) hp)
      have hret : AgentInv ret.s := returnFailures_keeps t.id carried _ base hbase hbase0 hp
      have hhold : HolderStatus ret ti true := returnFailures_holder ti t.id carried _ base hbase hbase0 hp hh
      have hlt : ti < ret.s.tasks.length := by
        refine Classical.byContradiction fun hge => ?_
        have hr := hhold.1
        rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none] at hr
        exact absurd hr (by decide)
      have hc : AgentInv cleared.s := by
        refine quiet_keeps hret rfl hlt rfl rfl rfl rfl rfl (SameWaitsBut.of_eq rfl _) (fun _ _ => Iff.rfl)
          (entryAgents_self _ _) ?_
        rintro ⟨⟨-, -, -, ⟨hWait, -⟩ | hOwe⟩, -⟩
        · have hne : WaitAttestation ≠ "" := by decide
          exact hne (hhold.2.1.symm.trans hWait)
        · exact hhold.2.2 hOwe
      exact (endMembersHeld_frame next reports cleared).1.keeps hc

private theorem handAny_enterAgain (q : Stepping) (t : Task) (p : Int64) (mb : Bool) (reason : String)
    (hs : isStepPlace t p = true) (hg : grouped (memberView t p) = true) :
    HandAny q (enterMember q t p mb default reason default false default) t.id (· = p) := by
  have hm := (isStepPlace_eq_true hs).2.2
  rw [Rows.EnterExact.enterMember_cases]
  split
  · simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    refine HandAny.trans' (HandAny.trans' ?_ (handAny_tellEnded _ _)) ?_
    · exact HandAny.of_only (HandGroup.Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl)
        [] (List.append_nil _).symm fun _ hf => absurd hf List.not_mem_nil
    · refine HandAny.of_only (HandGroup.only_emit _ _) _ (emit_effects _ _) fun f hf hKind => ?_
      rw [List.mem_singleton] at hf
      subst f
      exact absurd hKind (not_answer_of (k := EffectNotice) rfl (by decide) (by decide))
  · split
    · exact handAny_memberBusy _ _ _ _ _ _ _ _
    · rw [HandGroup.enterReady_split _ _ _ _ _ _ _ _ _ _ hm]
      refine HandAny.trans' ?_ (handAny_readyRest _ _ _ _ _ _ _ _ _ _)
      refine HandAny.trans' (HandAny.of_only (HandGroup.only_readyHead q (memberView t p) (stepAt t p).1 false
        (Or.inr hg)) [] (List.append_nil _).symm fun _ hf => absurd hf List.not_mem_nil) (handAny_mootOwed _ _ _ ?_)
      intro o ho
      simp only [Bool.and_eq_true, beq_iff_eq] at ho
      exact ⟨ho.1.1, ho.1.2⟩

private theorem rerunEach_handAny (ti : Nat) :
    ∀ (rs : List (MemberReport × String)) (st : Stepping),
      grouped (st.s.tasks.getD ti default) = true →
      (∀ r ∈ rs, r.1.place ∈ groupOf (st.s.tasks.getD ti default)) →
      HandAny st (rerunEach st ti rs) (st.s.tasks.getD ti default).id (fun p => ∃ r ∈ rs, r.1.place = p)
  | [], st, _, _ => HandAny.refl _ _ _
  | (r, reason) :: rs, st, hg, hm => by
    simp only [rerunEach]
    have hs := isStepPlace_of_grouped hg
    have hp := hm (r, reason) List.mem_cons_self
    have h1 := handAny_enterAgain st (st.s.tasks.getD ti default) r.place false reason
      (mem_groupOf_isStepPlace hs hp) (HandGroup.grouped_member hs hg hp)
    have hXt := h1.tasks
    have h2 := rerunEach_handAny ti rs _ (by rw [hXt]; exact hg)
      (fun x hx => by rw [hXt]; exact hm x (List.mem_cons_of_mem _ hx))
    rw [hXt] at h2
    exact (h1.trans h2).mono fun p hp => by
      rcases hp with rfl | ⟨x, hx, he⟩
      · exact ⟨_, List.mem_cons_self, rfl⟩
      · exact ⟨x, List.mem_cons_of_mem _ hx, he⟩

private theorem rerunEach_mints (ti : Nat) :
    ∀ (rs : List (MemberReport × String)) (st : Stepping),
      (∀ r ∈ rs, isStepPlace (st.s.tasks.getD ti default) r.1.place = true) →
      Rows.EnterExact.Mints st (rerunEach st ti rs)
  | [], st, _ => Rows.EnterExact.mints_refl st
  | (r, reason) :: rs, st, hs => by
    simp only [rerunEach]
    have hsp := hs (r, reason) List.mem_cons_self
    have ht := Rows.enterMember_tasks st (st.s.tasks.getD ti default) r.place
      false default reason default false default hsp
    exact Rows.EnterExact.mints_trans
      (Rows.EnterExact.mints_enterMember _ _ _ _ _ _ _ (isStepPlace_eq_true hsp).2.2)
      (rerunEach_mints ti rs _ fun p hp => by rw [ht]; exact hs p (List.mem_cons_of_mem _ hp))

private theorem endRunStopped_withdrawn (st : Stepping) (r : OpenRun) :
    StartAgentSettle.Withdrawn st (endRunStopped st r) := by
  unfold endRunStopped
  dsimp only
  have h : StartAgentSettle.Withdrawn st (if 0 < r.entry then
      mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd else st) := by
    split
    · exact (StartAgentSettle.Withdrawn.refl _).mootOwed _ _
    · exact StartAgentSettle.Withdrawn.refl _
  exact h.emit _

private theorem endRerunRuns_withdrawn (st : Stepping) (task : String) (rs : List (MemberReport × String)) :
    StartAgentSettle.Withdrawn st (endRerunRuns st task rs) := by
  have loop : ∀ (runs : List OpenRun) (base : Stepping),
      StartAgentSettle.Withdrawn base (runs.foldl endRunStopped base) := by
    intro runs
    induction runs with
    | nil => exact StartAgentSettle.Withdrawn.refl
    | cons r rs ih => intro base; exact (endRunStopped_withdrawn base r).trans (ih _)
  unfold endRerunRuns
  dsimp only
  exact (loop _ _).trans ⟨rfl, rfl, rfl, rfl, fun _ ho => ho, rfl, rfl, grows_of_eq rfl rfl⟩

private theorem handAny_entryShape {q out : Stepping} {ti : Nat} {t : Task} {P : Int64 → Prop}
    (hi : ti < q.s.tasks.length) (ht : q.s.tasks.getD ti default = t)
    (hd : C5Frames.DistinctTasks q.s) (h : HandAny q out t.id P) :
    EntryFrame q.s out.s ti t.id t ∧ EntryAgents q.s.runningAgents out.s.runningAgents t.id := by
  have hx : out.s.tasks = q.s.tasks.set ti t := by rw [h.tasks, ← ht, C5Frames.set_getD_self]
  have hv : SameValidBut q.s out.s t.id := SameValidBut.of_eq h.generation h.tasks h.architect _
  have ho : ∀ u : Task, u.id ≠ t.id → (OwedAt out.s u ↔ OwedAt q.s u) := by
    intro u hu
    constructor <;> rintro ⟨o, hmem, h1, h2, h3⟩
    · exact ⟨o, (h.owed o (fun he => hu (h1.symm.trans he.1))).1 hmem, h1, h2, h3⟩
    · exact ⟨o, (h.owed o (fun he => hu (h1.symm.trans he.1))).2 hmem, h1, h2, h3⟩
  refine ⟨⟨hd, hi, congrArg Task.id ht, rfl, hx, h.known, h.architect, ho, h.other, hv⟩, ?_⟩
  obtain ⟨vs, hvs, hA⟩ := h.agents
  rw [hA]
  exact EntryAgents.foldl vs (fun v hv => (hvs v hv).1) (entryAgents_self _ _)

private theorem rerunsOf_head (m : MemberReport) (ms stale : List MemberReport) (reason again : String)
    (hn : ∀ x ∈ ms, x.place ≠ m.place) :
    let rs := rerunsOf (m :: ms) stale reason again
    (∃ s : String, rs = (m, s) :: rerunsOf ms stale reason again) ∨ ∀ x ∈ rs, x.1.place ≠ m.place := by
  have ht : ∀ x ∈ rerunsOf ms stale reason again, x.1.place ≠ m.place :=
    fun x hx => hn x.1 (rerunsOf_mem hx)
  unfold rerunsOf
  simp only [List.filterMap_cons]
  split
  · exact Or.inl ⟨_, rfl⟩
  · split
    · exact Or.inl ⟨_, rfl⟩
    · exact Or.inr ht

private theorem rerunTask_keep_head (t : Task) (rs : List (MemberReport × String)) (clears : Bool)
    (h : tookReport t t.«at» = true) (hn : ∀ x ∈ rs, x.1.place ≠ t.«at») :
    tookReport (rerunTask t rs clears) t.«at» = true := by
  simp only [tookReport, List.contains_iff_mem] at h ⊢
  unfold rerunTask
  refine List.mem_filter.2 ⟨h, ?_⟩
  rw [Bool.not_eq_true', List.any_eq_false]
  exact fun x hx => by simpa using hn x hx

private theorem busyHead_fresh (q : Stepping) (t : Task) (mb : Bool) (reason : String)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting)
    (hb : memberBusy q.s (memberView t t.«at») (stepAt t t.«at»).1 (claimOf q.s (memberView t t.«at») t.«at») = true)
    {w : AgentWaiter} (hw : w ∈ (enterMember q t t.«at» mb default reason default false default).s.agentWaiters)
    (ht : w.task = t.id) (hp : w.place = t.«at») :
    ∃ e ∈ (enterMember q t t.«at» mb default reason default false default).effects.drop q.effects.length,
      e.id = w.episode := by
  have ha' : ¬ ((stepAt t t.«at»).1.phase == Accepting) = true := fun h => ha (beq_iff_eq.1 h)
  rw [Rows.EnterExact.enterMember_cases, if_neg ha', if_pos hb] at hw ⊢
  unfold Rows.EnterExact.memberBusyBlock at hw ⊢
  dsimp only at hw ⊢
  let base := mootOwed (Rows.EnterExact.rowsIf q (memberView t t.«at») (stepAt t t.«at»).1)
    (fun o => o.task == t.id && o.place == t.«at» && o.role == (stepAt t t.«at»).1.role) Core.EntrySuperseded
  let start := Rows.EnterExact.memberWaitOwe q t t.«at» mb default reason default base.carry
  let waiting := waitMember base t t.«at» (stepAt t t.«at»).1 start base.«at»
  have hm : Rows.EnterExact.Mints q base :=
    Rows.EnterExact.mints_trans (Rows.EnterExact.mints_rowsIf q _ _) (Rows.EnterExact.mints_mootOwed _ _ _)
  obtain ⟨mid, he, _, _, _⟩ := hm
  obtain ⟨ms, e, opened, w', hs, _, _, hws, _, _, _, heid⟩ :=
    HandGroup.waitMember_parts base t t.«at» (stepAt t t.«at»).1 start base.«at»
  change w ∈ (tellEnded waiting default).s.agentWaiters at hw
  change ∃ e ∈ (tellEnded waiting default).effects.drop q.effects.length, e.id = w.episode
  rw [HandGroup.tell_waiters, show waiting.s.agentWaiters = _ from hws] at hw
  rcases (Rows.EnterExact.mem_put _ _ _).2 w hw with hwold | hnew
  · have hh := (List.mem_filter.1 hwold).2
    simp [ht, hp] at hh
  · obtain ⟨tail, hout, _⟩ := Rows.EnterExact.tellEnded_shape waiting default
    refine ⟨e, ?_, heid.trans (congrArg AgentWaiter.episode hnew).symm⟩
    rw [hout, show waiting.effects = _ from hs, show base.effects = _ from he]
    simp [List.append_assoc]

private theorem mint_suffix_ne {a b c : Stepping} (h1 : Rows.EnterExact.Mints a b)
    (h2 : Rows.EnterExact.Mints b c) (h0 : 0 ≤ a.s.lastEffect.toInt) (hids : IdsPositive c.effects)
    {e : Effect} (he : e ∈ b.effects.drop a.effects.length) :
    ∀ f ∈ c.effects.drop b.effects.length, f.id ≠ e.id := by
  have hroom := Rows.EnterExact.Mints.room (Rows.EnterExact.mints_trans h1 h2) h0
    (fun f hf => hids f (List.mem_of_mem_drop hf))
  obtain ⟨hb1, h0b, hb2⟩ := HandGroup.room_split h1 h2 h0 hroom
  obtain ⟨l1, hl1, hlast, hn1, -⟩ := h1
  obtain ⟨l2, hl2, _, hn2, -⟩ := h2
  rw [hl1, List.length_append] at hb1
  rw [hl2, List.length_append] at hb2
  rw [Nat.add_sub_cancel_left] at hb1 hb2
  rw [hl1, drop_append_length] at he
  intro f hf
  rw [hl2, drop_append_length] at hf
  obtain ⟨i, _, hi, hie⟩ := hn1.ids e he
  obtain ⟨j, hj, hj', hjf⟩ := hn2.ids f hf
  have hbV : b.s.lastEffect.toInt = a.s.lastEffect.toInt + l1.length := by
    rw [hlast, Rows.EnterExact.toInt_add_ofNat _ _ h0 (by omega)]
  have heV : e.id.toInt = a.s.lastEffect.toInt + i := by
    rw [hie, Rows.EnterExact.toInt_add_ofNat _ _ h0 (by omega)]
  have hfV : f.id.toInt = b.s.lastEffect.toInt + j := by
    rw [hjf, Rows.EnterExact.toInt_add_ofNat _ _ h0b (by omega)]
  intro heq
  rw [heq] at hfV
  omega

private theorem rerunHead_keeps {q out : Stepping} {ti : Nat} {t : Task} {reason : String} {mb : Bool}
    {P : Int64 → Prop}
    (hi : ti < q.s.tasks.length) (ht : q.s.tasks.getD ti default = t) (hs : grouped t = true)
    (hrun : t.state = TaskRunning) (hwait : t.wait = "")
    (h : AgentInvBut q.s t.id) (h0 : 0 ≤ q.s.lastEffect.toInt) (hids : IdsPositive out.effects)
    (hTail : HandAny (enterMember q t t.«at» mb default reason default false default) out t.id P)
    (hMint : Rows.EnterExact.Mints (enterMember q t t.«at» mb default reason default false default) out)
    (hn : ¬ P t.«at») : AgentInv out.s := by
  let head := enterMember q t t.«at» mb default reason default false default
  let step := (stepAt t t.«at»).1
  let c := claimOf q.s (memberView t t.«at») t.«at»
  have hp : isStepPlace t t.«at» = true := isStepPlace_of_grouped hs
  have hmemHead : t.«at» ∈ groupOf t := by rw [groupOf_eq_cons hp]; exact List.mem_cons_self
  have hHead := handAny_enterAgain q t t.«at» mb reason hp (HandGroup.grouped_member hp hs hmemHead)
  have hAll := hHead.trans hTail
  obtain ⟨F, RA⟩ := handAny_entryShape hi ht h.2.2 hAll
  have hk := h.1.1
  have hnm := (isStepPlace_eq_true hp).2.2
  rcases HandGroup.enterMember_at q t t.«at» mb default reason default false default hnm with
    ⟨hacc, -⟩ | ⟨hacc, hbusy, -, hNoOwe, -⟩ | ⟨hacc, hfree, -, -, hAgents⟩
  · refine inv_of_frame F (entered_quiet F RA h.1 h.2.1 ?_)
    rintro ⟨-, _, _, _, _, _, hn⟩
    exact hn hacc
  · refine inv_of_frame F (entered_quiet F RA h.1 h.2.1 ?_)
    have htIdx : taskIndex q.s.tasks t.id = (ti, true) := by rw [← ht, C5Frames.taskIndex_nodup h.2.2 hi]
    obtain ⟨w, hw, hwt, hwp, hwv⟩ := HandGroup.enterMember_busy_valid q t t.«at» mb default reason default
      false default htIdx ht hrun hwait hs hmemHead hp hacc hbusy
    obtain ⟨e, he, hid⟩ := busyHead_fresh q t mb reason hacc hbusy hw hwt hwp
    have hwout : w ∈ out.s.agentWaiters :=
      hTail.keep w hw (fun he => hn (hwp ▸ he)) fun f hf hfe =>
        mint_suffix_ne (Rows.EnterExact.mints_enterMember q t t.«at» mb default reason default hnm)
          hMint h0 hids he f hf (hfe.trans hid.symm)
    have hvout : invalidAgentWait out.s w = "" := by
      rw [HandGroup.invalidAgentWait_congr hTail.generation hTail.tasks hTail.architect]
      exact hwv
    rintro ⟨⟨-, -, -, ⟨-, hnW⟩ | ⟨o, ho, ho1, ho2, ho3⟩⟩, -⟩
    · exact hnW ⟨w, hwout, hwt, hwp, hvout⟩
    · exact hNoOwe o ((hTail.owed o (fun he => hn (ho2 ▸ he.2))).1 ho) ⟨ho1, ho2, ho3⟩
  · have hC : claimOf out.s t t.«at» = c := by rw [claimOf_frame hAll.architect]; rfl
    by_cases hc : q.s.runningAgentsKnown = true ∧ t.id ≠ "" ∧ c ≠ "" ∧ step.owner = false ∧ step.phase ≠ Merging
    · obtain ⟨_, hid, hclaim, howner, hmerge⟩ := hc
      let A := startIdentity q.s (memberView t t.«at») step c
      let v : AgentOccupant := {
        task := t.id, place := t.«at», agent := A.planned, claimAgent := A.claim, childrenHeld := false }
      have hmem : v ∈ head.s.runningAgents := by
        rw [show head.s.runningAgents = HandGroup.memberAgents q.s t t.«at» from hAgents]
        unfold HandGroup.memberAgents
        rw [if_pos ⟨hk, hid, hclaim, howner, hmerge⟩]
        exact mem_put_self _ _ _
      have hv : v ∈ out.s.runningAgents := by
        obtain ⟨vs, hvs, hea⟩ := hTail.agents
        rw [hea]
        refine mem_foldl_put vs hmem fun u hu he => hn ?_
        have hh := (hvs u hu).2
        rw [← he.2] at hh
        exact hh
      have hsort := RA.sorted h.1.2.1
      have hcl : A.claim ≠ "" := startIdentity_claim_ne _ _ _ hclaim
      refine inv_of_frame F (entered_started F (v := v) rfl rfl RA hv rfl ?_ ?_ h.1 h.2.1)
      · unfold agentOf startIdentity
        rw [hAll.known, hk]
        simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        rw [find?_unique hsort hv (p := fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "")
          (by simp [v, hcl]) (fun y hy => by simp only [Bool.and_eq_true, beq_iff_eq] at hy; exact hy.1)]
        exact ⟨startIdentity_planned _ _ _ _, rfl⟩
      · exact free_apart hk hid hclaim hmerge howner (HandGroup.startBusy_of_memberBusy _ _ _ _ hfree)
    · refine inv_of_frame F (entered_quiet F RA h.1 h.2.1 ?_)
      rintro ⟨-, hId, -, hClaim, hOwner, hMerge, -⟩
      exact hc ⟨hk, hId, by rw [← hC]; exact hClaim, hOwner, hMerge⟩

theorem rerunMembers_keeps (st : Stepping) (ti : Nat) (stale : List MemberReport) (head : String)
    (hi : ti < st.s.tasks.length) (hs : grouped (st.s.tasks.getD ti default) = true)
    (hr : (st.s.tasks.getD ti default).state = TaskRunning) (hw : (st.s.tasks.getD ti default).wait = "")
    (hDone : ∀ p ∈ groupOf (st.s.tasks.getD ti default), tookReport (st.s.tasks.getD ti default) p = true)
    (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (rerunMembers st ti ((groupOf (st.s.tasks.getD ti default)).map
      (readMember st (st.s.tasks.getD ti default))) stale head).effects) :
    AgentInv (rerunMembers st ti ((groupOf (st.s.tasks.getD ti default)).map
      (readMember st (st.s.tasks.getD ti default))) stale head).s := by
  let t := st.s.tasks.getD ti default
  let reports := (groupOf t).map (readMember st t)
  obtain ⟨why, again, he⟩ := JoinRules.rerunMembers_eq st ti reports stale head
  let rs := rerunsOf reports stale why again
  let next := rerunTask t rs (stale.any namesReturn)
  let set := { st with s.tasks := putTask st.s.tasks ti next }
  let q := endRerunRuns set next.id rs
  change AgentInv (rerunMembers st ti reports stale head).s
  change IdsPositive (rerunMembers st ti reports stale head).effects at hids
  rw [he] at hids ⊢
  change AgentInv (rerunEach q ti rs).s
  change IdsPositive (rerunEach q ti rs).effects at hids
  have hspt := isStepPlace_of_grouped hs
  have hIn : ∀ r ∈ rs, r.1.place ∈ groupOf t := fun r hr => mem_reports_place (rerunsOf_mem hr)
  have ht := endRerunRuns_withdrawn set next.id rs
  have hq : q.s.tasks = st.s.tasks.set ti next := ht.1
  have hqL : ti < q.s.tasks.length := by rw [hq, List.length_set]; exact hi
  have hqT : q.s.tasks.getD ti default = next := by rw [hq, getD_set_self_proof hi]
  have hqI : AgentInvBut q.s next.id := calm_keeps_but' ht.calm
    (groupMoveBase_inv st st ti next [] (Fixed.refl _) rfl h)
  have hqG : Grows st q := (grows_putTask st ti next).trans ht.2.2.2.2.2.2.2
  have hq0 := counter hqG h0 (idsPositive_of_grows (grows_rerunEach ti rs q) hids)
  let m := readMember st t t.«at»
  let ms := (groupAfter t t.«at»).map (readMember st t)
  have hms : ∀ x ∈ ms, x.place ≠ m.place := by
    intro x hx
    obtain ⟨p, hpm, rfl⟩ := List.mem_map.1 hx
    change (readMember st t p).place ≠ (readMember st t t.«at»).place
    rw [readMember_place, readMember_place]
    exact fun he => at_not_mem_groupAfter t (he ▸ hpm)
  have hrl : reports = m :: ms := by unfold reports; rw [groupOf_eq_cons hspt]; rfl
  have hm0 : m.place = next.«at» := readMember_place st t t.«at»
  have hCases := rerunsOf_head m ms stale why again hms
  rw [← hrl] at hCases
  change (∃ s, rs = (m, s) :: rerunsOf ms stale why again) ∨ (∀ x ∈ rs, x.1.place ≠ m.place) at hCases
  have hgrpq : grouped (q.s.tasks.getD ti default) = true := by rw [hqT]; exact hs
  rcases hCases with ⟨reason, hfirst⟩ | hLater
  · let tail := rerunsOf ms stale why again
    let first := enterMember q next next.«at» false default reason default false default
    have hqFirst : first.s.tasks.getD ti default = next := by
      have hEq := Rows.enterMember_tasks q next next.«at» false default reason default false default hspt
      rw [first, hEq, hqT]
    have htail : ∀ r ∈ tail, r.1.place ∈ groupOf (first.s.tasks.getD ti default) := by
      intro r hmem
      rw [hqFirst]
      exact hIn r (by rw [hfirst]; exact List.mem_cons_of_mem _ hmem)
    have hx := rerunEach_handAny ti tail first (by rw [hqFirst]; exact hs) htail
    rw [hqFirst] at hx
    have hM := rerunEach_mints ti tail first fun r hr =>
      mem_groupOf_isStepPlace (isStepPlace_of_grouped (by rw [hqFirst]; exact hs)) (htail r hr)
    rw [hfirst] at hids ⊢
    simp only [rerunEach, hm0, hqT] at hids ⊢
    exact rerunHead_keeps hqL hqT hs hr hw hqI hq0 hids hx hM fun ⟨r, hmem, heq⟩ =>
      hms r.1 (rerunsOf_mem hmem) (heq.trans hm0.symm)
  · have hFrame := rerunEach_handAny ti rs q hgrpq (fun r hr => by rw [hqT]; exact hIn r hr)
    rw [hqT] at hFrame
    obtain ⟨F, RA⟩ := handAny_entryShape hqL hqT hqI.2.2 hFrame
    have hHead := rerunTask_keep_head t rs (stale.any namesReturn)
      (hDone _ (by rw [groupOf_eq_cons hspt]; exact List.mem_cons_self))
      (fun r hr heq => hLater r hr (heq.trans hm0.symm))
    refine inv_of_frame F (entered_quiet F RA hqI.1 hqI.2.1 ?_)
    rintro ⟨⟨-, -, hNot, -⟩, -⟩
    exact absurd (hNot hs) (by rw [hHead]; decide)

theorem settleGroup_keeps (st : Stepping) (ti : Nat) (inputWaiters : List AgentWaiter)
    (hi : ti < st.s.tasks.length) (htake : st.group = none) (h : AgentInv st.s) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (settleGroup st ti inputWaiters).effects) :
    AgentInv (settleGroup st ti inputWaiters).s := by
  revert hids
  unfold settleGroup
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  split
  · exact fun _ => h
  · rename_i hc
    let t := st.s.tasks.getD ti default
    have hcheck : (t.state != TaskRunning || t.wait != "" || !grouped t) = false := Bool.eq_false_iff.2 hc
    have hchecks := Bool.or_eq_false.1 hcheck
    have htask := Bool.or_eq_false.1 hchecks.1
    have hr : t.state = TaskRunning := by simpa using htask.1
    have hw : t.wait = "" := by simpa using htask.2
    have hs : grouped t = true := Bool.not_eq_false.1 hchecks.2
    have hnWait : t.wait ≠ WaitAttestation := by rw [hw]; decide
    have hnPlace : t.«at» ≠ 0 := at_ne_zero_of_stepAt (isStepPlace_eq_true (isStepPlace_of_grouped hs)).1
    split
    · exact fun _ => startWaitingMembers_keeps st ti inputWaiters hi h
    · rename_i hnot
      have hall : ∀ p ∈ groupOf t, tookReport t p = true := by
        intro p hp
        cases hv : tookReport t p
        · exact (hnot (List.any_eq_true.2 ⟨p, hp, by simp [hv]⟩)).elim
        · rfl
      split
      · exact fun _ => h
      split
      · exact rerunMembers_keeps st ti _ _ hi hs hr hw hall h h0
      split
      · exact enterGroupAgain_keeps st ti _ hi h h0
      split
      · intro hids
        let reports := (groupOf t).map (readMember st t)
        change AgentInv (returnGroup st ti reports).s
        change IdsPositive (returnGroup st ti reports).effects at hids
        by_cases hh : (returnGroupAttested st ti reports).1 = true
        · unfold returnGroup at hids ⊢
          simp only [hh, ↓reduceIte] at hids ⊢
          exact returnGroupAttested_keeps st ti reports hi hr hnWait h h0 hids
        · exact returnGroup_unheld_keeps st ti reports hi htake hnWait hnPlace (Bool.eq_false_iff.2 hh) h h0 hids
      split
      · exact fun _ => h
      · exact passGroup_keeps st ti _ hi htake hnWait h h0

private theorem keep_find_filter {α : Type} (p keep : α → Bool) :
    ∀ l : List α, (∀ x, p x = true → keep x = true) → (l.filter keep).find? p = l.find? p
  | [], _ => rfl
  | x :: xs, h => by
    cases hx : keep x
    · have hp : p x = false := Bool.eq_false_iff.2 fun hp => by
        have hbad := h x hp
        rw [hx] at hbad
        exact absurd hbad (by decide)
      simp [List.filter_cons, hx, hp, keep_find_filter p keep xs h]
    · simp [List.filter_cons, hx, List.find?_cons, keep_find_filter p keep xs h]

private theorem forgetMember_keeps {st : Stepping} {id : String} {place : Int64} (h : AgentInv st.s)
    (hn : ¬ LiveId st.s id place) : AgentInv (forgetMember st id place).s := by
  let keep : AgentOccupant → Bool := fun a => !(a.task == id && a.place == place)
  let s' := { st.s with runningAgents := st.s.runningAgents.filter keep }
  have hS : forgetMember st id place = { st with s := s' } := by
    unfold forgetMember
    simp [h.1.1, s', keep]
  rw [hS]
  have hv : ∀ w, invalidAgentWait s' w = invalidAgentWait st.s w := invalidAgentWait_congr rfl rfl rfl
  have hl : ∀ t, LiveTask s' t ↔ LiveTask st.s t := by
    intro t
    unfold LiveTask WaitsAt
    simp only [hv]
  have hli : ∀ id p, LiveId s' id p → LiveId st.s id p :=
    fun _ _ ⟨t, ht, hid, hat, hLive, hRes⟩ => ⟨t, ht, hid, hat, (hl t).1 hLive, hRes⟩
  refine ⟨⟨h.1.1, h.1.2.1.sublist List.filter_sublist, ?_⟩, ?_, h.2.2⟩
  · intro t ht hLive hRes
    have hOld := (hl t).1 hLive
    have hs : ¬ (t.id = id ∧ t.«at» = place) := fun he => hn ⟨t, ht, he.1, he.2, hOld, hRes⟩
    obtain ⟨a, ha, htask, hat, hc, ho⟩ := h.1.2.2 t ht hOld hRes
    have hkeep : ∀ x, x.task = t.id → x.place = t.«at» → keep x = true := by
      intro x hx hp
      simp [keep, hx, hp, hs]
    refine ⟨a, List.mem_filter.2 ⟨ha, hkeep a htask hat⟩, htask, hat, hc, ?_⟩
    have hAgent : agentOf s' t = agentOf st.s t := by
      unfold agentOf startIdentity
      rw [show s'.runningAgentsKnown = st.s.runningAgentsKnown from rfl,
        claimOf_frame (show s'.ownArchitect = st.s.ownArchitect from rfl)]
      rw [show s'.runningAgents = st.s.runningAgents.filter keep from rfl, keep_find_filter _ keep _]
      intro x hx
      simp only [Bool.and_eq_true, beq_iff_eq] at hx
      exact hkeep x hx.1.1 hx.1.2
    rwa [hAgent]
  · intro a ha b hb hab hca hcb hla hlb
    exact h.2.1 a (List.mem_filter.1 ha).1 b (List.mem_filter.1 hb).1 hab hca hcb (hli _ _ hla) (hli _ _ hlb)

private theorem put_report_keeps (l : List Int64) (p : Int64) : ∀ q ∈ l, q ∈ put l p compare := by
  intro q hq
  by_cases he : q = p
  · subst he
    exact mem_put_self _ _ _
  · exact mem_put_keep hq fun he' => he (Std.compare_eq_iff_eq.1 he')

private theorem memberTaskAfter_alike (t : Task) (g : GroupTake) : Alike t (memberTaskAfter t g t.«at») := by
  have ht : ∀ x : Task, x.«at» = t.«at» → x.groupTaken = put t.groupTaken g.place compare →
      tookReport x x.«at» = false → tookReport t t.«at» = false := by
    intro x hp hg hfalse
    cases ht : tookReport t t.«at»
    · rfl
    · have htm : t.«at» ∈ t.groupTaken := List.contains_iff_mem.1 ht
      have hxm : x.«at» ∈ x.groupTaken := by rw [hp, hg]; exact put_report_keeps _ _ _ htm
      exact absurd (List.contains_iff_mem.2 hxm) (by rw [hfalse]; decide)
  unfold memberTaskAfter
  dsimp only
  split
  · split
    · split
      all_goals exact ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, ht _ rfl rfl⟩⟩
    · exact ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, ht _ rfl rfl⟩⟩
  · exact Alike.refl _

private theorem memberTaskAfter_took (t : Task) (g : GroupTake) (hg : g.reported = true) :
    tookReport (memberTaskAfter t g t.«at») g.place = true := by
  unfold memberTaskAfter
  simp only [hg, ↓reduceIte]
  dsimp only
  repeat' split
  all_goals exact List.contains_iff_mem.2 (mem_put_self _ _ _)

private theorem writeMemberTake_keeps (st : Stepping) (ti : Nat) (g : GroupTake)
    (hi : ti < st.s.tasks.length) (hs : grouped (st.s.tasks.getD ti default) = true) (h : AgentInv st.s) :
    let t := st.s.tasks.getD ti default
    let next := memberTaskAfter t g t.«at»
    let set := { st with group := none, s.tasks := putTask st.s.tasks ti next }
    AgentInv (if g.reported then forgetMember set next.id g.place else set).s := by
  let t := st.s.tasks.getD ti default
  let next := memberTaskAfter t g t.«at»
  let set := { st with group := none, s.tasks := putTask st.s.tasks ti next }
  have hA := memberTaskAfter_alike t g
  have hSet : AgentInv set.s := keeps_alikeAll rfl rfl rfl (fun _ ho => ho) rfl rfl
    (alikeAll_set st.s.tasks ti hA) h
  dsimp only
  split
  · rename_i hg
    apply forgetMember_keeps hSet
    rintro ⟨u, hu, huId, huPlace, hl, _⟩
    have hx : set.s.tasks.getD ti default = next := getD_set_self_proof hi
    have hm : next ∈ set.s.tasks := hx ▸ getD_mem_of_lt (by
      show ti < (st.s.tasks.set ti next).length
      rw [List.length_set]
      exact hi)
    have he := C5Frames.eq_of_ids_nodup hSet.2.2 hu hm huId
    subst u
    have hg' : grouped next = true := (grouped_congr hA.2.1 hA.2.2.1).trans hs
    have hnot := hl.2.2.1 hg'
    rw [huPlace, memberTaskAfter_took _ _ hg] at hnot
    exact absurd hnot (by decide)
  · exact hSet

private theorem afterTake_forget_grows (X : Stepping) (ti : Nat) (first : Int64) :
    Grows X (forgetMember (afterTake X ti first)
      (memberTaskAfter (X.s.tasks.getD ti default) (X.group.getD { place := 0 }) first).id
      (X.group.getD { place := 0 }).place) := by
  unfold forgetMember
  split <;> exact grows_of_eq rfl rfl

private theorem grows_afterMemberReport (X : Stepping) (ti : Nat) (first : Int64) (inputWaiters : List AgentWaiter) :
    Grows X (afterMemberReport X ti first inputWaiters) := by
  rw [afterMemberReport_eq]
  split
  · refine Grows.trans ?_ (StartAgentSettle.grows_settleAttestations _)
    split
    · exact (afterTake_forget_grows X ti first).trans (grows_settleGroup _ _ _)
    · exact grows_of_eq rfl rfl
  · split
    · exact (afterTake_forget_grows X ti first).trans (grows_settleGroup _ _ _)
    · exact grows_of_eq rfl rfl

private theorem afterMemberReport_from_restored (X : Stepping) (ti : Nat) (first : Int64)
    (inputWaiters : List AgentWaiter)
    (hi : ti < X.s.tasks.length)
    (hg : grouped (memberView (X.s.tasks.getD ti default) first) = true)
    (h : AgentInv { X.s with tasks := putTask X.s.tasks ti (memberView (X.s.tasks.getD ti default) first) })
    (h0 : 0 ≤ X.s.lastEffect.toInt) (hids : IdsPositive (afterMemberReport X ti first inputWaiters).effects) :
    AgentInv (afterMemberReport X ti first inputWaiters).s := by
  let R := { X with s.tasks := putTask X.s.tasks ti (memberView (X.s.tasks.getD ti default) first) }
  let g := X.group.getD { place := 0 }
  let t := memberTaskAfter (X.s.tasks.getD ti default) g first
  let before := forgetMember (afterTake X ti first) t.id g.place
  let decided := if g.reported then settleGroup before ti inputWaiters else afterTake X ti first
  have hR : R.s.tasks.getD ti default = memberView (X.s.tasks.getD ti default) first := getD_set_self_proof hi
  have hLen : ti < R.s.tasks.length := by simpa [R, putTask] using hi
  have hWrite := writeMemberTake_keeps R ti g hLen (by rw [hR]; exact hg) h
  have hAdjusted : ({ R with group := none, s.tasks := putTask R.s.tasks ti
      (memberTaskAfter (R.s.tasks.getD ti default) g (R.s.tasks.getD ti default).«at») } : Stepping) =
      afterTake X ti first := by
    rw [hR]
    unfold R afterTake putTask
    dsimp only
    rw [List.set_set]
    cases X.s.tasks.getD ti default
    rfl
  rw [hAdjusted, hR] at hWrite
  have hMarked : AgentInv (if g.reported then before else afterTake X ti first).s := hWrite
  have hDecided (hp : IdsPositive decided.effects) : AgentInv decided.s := by
    unfold decided at hp ⊢
    split at hp ⊢
    · rename_i ht
      have hLenB : ti < before.s.tasks.length := by
        rw [show before.s.tasks = (afterTake X ti first).s.tasks from forgetMember_tasks _ _ _, afterTake_tasks]
        simpa [putTask] using hi
      have hGroupB : before.group = none := by
        unfold before forgetMember
        split <;> rfl
      have hBase : AgentInv before.s := by simpa only [ht, ↓reduceIte] using hMarked
      exact settleGroup_keeps before ti inputWaiters hLenB hGroupB hBase
        (counter (afterTake_forget_grows X ti first) h0
          (idsPositive_of_grows (grows_settleGroup before ti inputWaiters) hp)) hp
    · rename_i hf
      simpa only [hf, ↓reduceIte] using hMarked
  rw [afterMemberReport_eq] at hids ⊢
  change IdsPositive (if g.settle then settleAttestations decided else decided).effects at hids
  change AgentInv (if g.settle then settleAttestations decided else decided).s
  split at hids ⊢
  · have he := StartAgentSettle.grows_settleAttestations decided
    have hd := idsPositive_of_grows he hids
    have hgrow : Grows X decided := by
      unfold decided
      split
      · exact (afterTake_forget_grows X ti first).trans (grows_settleGroup _ _ _)
      · exact grows_of_eq rfl rfl
    exact settleAttestations_keeps decided (hDecided hd) (counter hgrow h0 hd) hids
  · exact hDecided hids

private theorem taken_member_keeps {s : State} {at_ : Core.Time} {r : Report} {ti : Nat} {m : Int64}
    (hm : reportMember s r = (ti, m)) (hne : m ≠ 0)
    (hstand : memberStanding (s.tasks.getD ti default) m = true)
    (ht : Taken (memberStart s at_ ti m).s r) (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).effects) :
    AgentInv (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  have hF := reportMember_found hm hne
  have hi := (C5Frames.taskIndex_found (show (taskIndex s.tasks (scopeTask s r)).2 = true by rw [hF])).1
  rw [hF] at hi
  let first := (s.tasks.getD ti default).«at»
  let X := reportOn (memberStart s at_ ti m) r
  obtain ⟨hInv, hLen, hGrow, hGroup⟩ := StartAgentReport.taken_member_restored hi h ht
  have hLX : ti < X.s.tasks.length := by simp only [putTask, List.length_set] at hLen; exact hLen ▸ hi
  have hGrp : grouped (memberView (X.s.tasks.getD ti default) first) = true :=
    hGroup.trans (memberStanding_parts hstand).2.2.1
  have hxIds := idsPositive_of_grows (grows_afterMemberReport X ti first s.agentWaiters) hids
  exact afterMemberReport_from_restored X ti first s.agentWaiters hLX hGrp hInv (counter hGrow h0 hxIds) hids

/-- A standing member report either takes its own run or leaves the same group in place with a refusal. -/
theorem standingMember_keeps (s : State) (at_ : Core.Time) (r : Report) (ti : Nat) (m : Int64)
    (hm : reportMember s r = (ti, m)) (hne : m ≠ 0)
    (hstand : memberStanding (s.tasks.getD ti default) m = true)
    (h : AgentInv s) (h0 : 0 ≤ s.lastEffect.toInt)
    (hids : IdsPositive (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).effects) :
    AgentInv (afterMemberReport (reportOn (memberStart s at_ ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).s := by
  by_cases ht : Taken (memberStart s at_ ti m).s r
  · exact taken_member_keeps hm hne hstand ht h h0 hids
  · have hF := reportMember_found hm hne
    have hi := (C5Frames.taskIndex_found (show (taskIndex s.tasks (scopeTask s r)).2 = true by rw [hF])).1
    rw [hF] at hi
    exact StartAgentReport.refused_member_keeps s at_ ti m r hi h ht

private theorem grows_endHold (st : Stepping) (ti : Nat) (reason : String) (worked : StepRecord) :
    Grows st (endHold st ti reason worked) := by
  unfold endHold
  dsimp only [Id.run, pure, bind]
  split
  · exact (grows_emit _ _).trans (ProgressEntry.grows_enterMember _ _ _ _ _ _ _)
  · exact (grows_of_eq rfl rfl).trans ((grows_enter _ _ _ _ _ _).trans (grows_emit _ _))

private theorem grows_applyOnMain (st : Stepping) (at_ : Core.Time) (ti : Nat) (c : Handoff) (n : Notice)
    (w : StepRecord) (head : String) : Grows st (applyOnMain st at_ ti c n w head) := by
  unfold applyOnMain
  dsimp only
  exact (grows_of_eq rfl rfl).trans ((ProgressEntry.grows_moveOn _ _ _ _ _).trans (grows_of_eq rfl rfl))

private theorem grows_releaseImplementation (st : Stepping) (ti : Nat) (tells : Bool) :
    Grows st (releaseImplementation st ti tells) := by
  unfold releaseImplementation
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact Grows.refl _
    | exact grows_endHold _ _ _ _
    | exact grows_applyOnMain _ _ _ _ _ _ _
    | exact (grows_of_eq rfl rfl).trans (ProgressEntry.grows_moveOn _ _ _ _ _)
    | exact grows_emit _ _

private theorem grows_releaseGroupMembers (t : Task) (ti : Nat) (tells : Bool) (inputWaiters : List AgentWaiter) :
    ∀ (places : List Int64) (st : Stepping), Grows st (releaseGroupMembers t ti tells inputWaiters places st)
  | [], st => grows_settleGroup st ti inputWaiters
  | place :: places, st => by
    unfold releaseGroupMembers
    dsimp only
    split
    · let member := { st with
          s.tasks := putTask st.s.tasks ti (memberView (st.s.tasks.getD ti default) place)
          group := some { place } }
      let released := releaseImplementation member ti tells
      let restored := afterMemberReport released ti t.«at» inputWaiters
      have g : Grows st restored := (grows_of_eq rfl rfl).trans
        ((grows_releaseImplementation member ti tells).trans (grows_afterMemberReport released ti t.«at» inputWaiters))
      split
      · exact g
      · exact g.trans (grows_releaseGroupMembers t ti tells inputWaiters places restored)
    · exact grows_releaseGroupMembers t ti tells inputWaiters places st

private theorem grows_releaseGroupImplementation (st : Stepping) (ti : Nat) (tells : Bool)
    (inputWaiters : List AgentWaiter) : Grows st (releaseGroupImplementation st ti tells inputWaiters) := by
  unfold releaseGroupImplementation
  split
  · exact grows_releaseGroupMembers _ _ _ _ _ _
  · exact grows_settleGroup _ _ _

private def memberRead (st : Stepping) (ti : Nat) (place : Int64) : Stepping :=
  { st with
    s.tasks := putTask st.s.tasks ti (memberView (st.s.tasks.getD ti default) place)
    group := some { place } }

private theorem restore_member_quiet (st x : Stepping) (ti : Nat) (place : Int64)
    (inputWaiters : List AgentWaiter) (ht : x.s.tasks = (memberRead st ti place).s.tasks)
    (hg : x.group = some { place }) :
    afterMemberReport x ti (st.s.tasks.getD ti default).«at» inputWaiters =
      { x with group := none, s.tasks := st.s.tasks } := by
  rw [afterMemberReport_quiet _ _ _ _ hg]
  simp only [ht, memberRead, putTask_restore]

/-- Ending a held implementation starts its member again without moving the task that owns the group. -/
theorem endHold_group_keeps (st : Stepping) (ti : Nat) (place : Int64) (reason : String) (worked : StepRecord)
    (inputWaiters : List AgentWaiter) (hi : ti < st.s.tasks.length)
    (hG : grouped (st.s.tasks.getD ti default) = true)
    (hP : place ∈ groupOf (st.s.tasks.getD ti default))
    (hRun : (st.s.tasks.getD ti default).state = TaskRunning) (hWait : (st.s.tasks.getD ti default).wait = "")
    (h : AgentInv st.s) (hMinted : Rows.IdsBelow st) (h0 : 0 ≤ st.s.lastEffect.toInt) :
    let out := endHold (memberRead st ti place) ti reason worked
    let restored := afterMemberReport out ti (st.s.tasks.getD ti default).«at» inputWaiters
    out.group = some { place } ∧ restored.group = none ∧ restored.s.tasks = st.s.tasks ∧
      Rows.EnterExact.Mints st restored ∧ (IdsPositive restored.effects → AgentInv restored.s) := by
  let t := st.s.tasks.getD ti default
  let view := memberView t place
  let a := memberRead st ti place
  let e : Effect := { (default : Effect) with
    kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := place } }
  let b := (emit a e).2
  let out := enterMember b view place true default reason default false default
  have hget : a.s.tasks.getD ti default = view := getD_set_self_proof hi
  have hEq : endHold a ti reason worked = out := by
    unfold endHold
    dsimp only [Id.run, pure, bind]
    rw [hget]
    rfl
  have hSP := mem_groupOf_isStepPlace (isStepPlace_of_grouped hG) hP
  have hnm := (isStepPlace_eq_true hSP).2.2
  have hGT : grouped (memberView view place) = true := HandGroup.grouped_member (isStepPlace_of_grouped hG) hG hP
  have hGroupOut : out.group = some { place } :=
    Rows.enterMember_group b view place true default reason default false default
  have hFrame := handAny_enterAgain b view place true reason hSP hGT
  have hRestored := restore_member_quiet st out ti place inputWaiters hFrame.tasks hGroupOut
  rw [hEq, hRestored]
  let restored := { out with group := none, s.tasks := st.s.tasks }
  have hM0 : Rows.EnterExact.Mints st b := Rows.EnterExact.mints_emit a e
  have hM1 := Rows.EnterExact.mints_enterMember b view place true default reason default hnm
  have hM : Rows.EnterExact.Mints st restored := Rows.EnterExact.mints_trans hM0 hM1
  refine ⟨hGroupOut, rfl, rfl, hM, ?_⟩
  intro hids
  have hg0 : Grows st b := grows_emit a e
  have hIdsB := idsPositive_of_grows (ProgressEntry.grows_enterMember b view place true default reason default) hids
  have h0b := counter hg0 h0 hIdsB
  by_cases hp : place = t.«at»
  · have hView : view = t := by unfold view; rw [hp]; cases t; rfl
    have hTasksB : b.s.tasks = st.s.tasks := by
      change st.s.tasks.set ti view = st.s.tasks
      rw [hView, C5Frames.set_getD_self]
    have hTaskOut : out.s.tasks = st.s.tasks := hFrame.tasks.trans hTasksB
    have hInvB : AgentInv b.s := Fixed.keeps ⟨hTasksB, rfl, rfl, rfl, rfl, rfl, rfl⟩ h
    have hiB : ti < b.s.tasks.length := by rw [hTasksB]; exact hi
    have htB : b.s.tasks.getD ti default = t := by rw [hTasksB]
    have hRel : AgentInv out.s := by
      rw [show out = enterMember b t t.«at» true default reason default false default from by rw [out, hView, hp]]
      exact rerunHead_keeps (P := fun _ => False) hiB htB hG hRun hWait
        (hInvB.but _) h0b hids (HandAny.refl _ _ _) (Rows.EnterExact.mints_refl _) (fun hf => hf)
    change AgentInv { out.s with tasks := st.s.tasks }
    rwa [← hTaskOut]
  · have hRoom0 := Rows.EnterExact.Mints.room hM0 h0 (fun f hf => hIdsB f (List.mem_of_mem_drop hf))
    have hMintB := Rows.EnterExact.idsBelow_mints hMinted hM0 h0 hRoom0
    have hRoom1 := Rows.EnterExact.Mints.room hM1 h0b (fun f hf => hids f (List.mem_of_mem_drop hf))
    have hFresh (w : AgentWaiter) (hw : w ∈ b.s.agentWaiters) (f : Effect)
        (hf : f ∈ out.effects.drop b.effects.length) : f.id ≠ w.episode := by
      obtain ⟨tail, he, _, hn, -⟩ := hM1
      rw [he, drop_append_length] at hf
      rw [he, List.length_append, Nat.add_sub_cancel_left] at hRoom1
      exact Ne.symm (Rows.EnterExact.fresh_mints hMintB he hn.ids h0b hRoom1 f hf w hw)
    refine aside_keeps_frame h hi rfl hp rfl hFrame.known hFrame.architect hFrame.generation ?_ ?_ ?_
    · intro w hw hne
      by_cases he : w.task = t.id
      · exact hFrame.keep w hw (fun hpl => hne ⟨he, hpl⟩) fun f hf => hFresh w hw f hf
      · exact (hFrame.other w he).2 hw
    · intro o ho hne
      exact (hFrame.owed o hne).1 ho
    · rcases HandGroup.enterMember_at b view place true default reason default false default hnm with
        ⟨_, eq⟩ | ⟨_, _, _, _, eq⟩ | ⟨_, _, _, _, eq⟩
      · exact Or.inl eq
      · exact Or.inl eq
      · change out.s.runningAgents = HandGroup.memberAgents b.s view place at eq
        unfold HandGroup.memberAgents at eq
        split at eq
        · exact Or.inr ⟨_, rfl, rfl, eq⟩
        · exact Or.inl eq

private theorem completedMember_keeps (st x : Stepping) (ti : Nat) (place : Int64)
    (inputWaiters : List AgentWaiter) (u : Task) (hi : ti < st.s.tasks.length)
    (hG : grouped (st.s.tasks.getD ti default) = true)
    (hT : x.s.tasks = st.s.tasks.set ti (memberView u place))
    (hF : Fixed st.s { x.s with tasks := st.s.tasks }) (hu : Alike (st.s.tasks.getD ti default) u)
    (h : AgentInv st.s) (h0 : 0 ≤ x.s.lastEffect.toInt)
    (hids : IdsPositive (afterMemberReport x ti (st.s.tasks.getD ti default).«at» inputWaiters).effects) :
    AgentInv (afterMemberReport x ti (st.s.tasks.getD ti default).«at» inputWaiters).s := by
  let first := (st.s.tasks.getD ti default).«at»
  have hiX : ti < x.s.tasks.length := by rw [hT, List.length_set]; exact hi
  have hx : x.s.tasks.getD ti default = memberView u place := by rw [hT, getD_set_self_proof hi]
  have hv : memberView (memberView u place) first = u := by
    have he := hu.2.2.1
    change u.«at» = first at he
    rw [← he]
    cases u
    rfl
  have huG : grouped u = true := (grouped_congr hu.2.1 hu.2.2.1).trans hG
  refine afterMemberReport_from_restored x ti first inputWaiters hiX (by rw [hx, hv]; exact huG) ?_ h0 hids
  rw [hx, hv, hT, putTask, List.set_set]
  exact keeps_alikeAll hF.2.1 hF.2.2.1 hF.2.2.2.1 (fun o ho => hF.2.2.2.2.1 ▸ ho)
    hF.2.2.2.2.2.1 hF.2.2.2.2.2.2 (alikeAll_set st.s.tasks ti hu) h

private theorem quietMember_keeps (st x : Stepping) (ti : Nat) (place : Int64)
    (inputWaiters : List AgentWaiter) (ht : x.s.tasks = (memberRead st ti place).s.tasks)
    (hg : x.group = some { place }) (h : AgentInv st.s)
    (hf : Fixed st.s { x.s with tasks := st.s.tasks }) (hm : Rows.EnterExact.Mints st x) :
    let out := afterMemberReport x ti (st.s.tasks.getD ti default).«at» inputWaiters
    AgentInv out.s ∧ out.group = none ∧ out.s.tasks = st.s.tasks ∧ Rows.EnterExact.Mints st out := by
  rw [restore_member_quiet st x ti place inputWaiters ht hg]
  exact ⟨hf.keeps h, rfl, rfl, hm⟩

private theorem releaseMember_keeps (st : Stepping) (ti : Nat) (place : Int64) (tells : Bool)
    (inputWaiters : List AgentWaiter) (hi : ti < st.s.tasks.length)
    (hG : grouped (st.s.tasks.getD ti default) = true)
    (hP : place ∈ groupOf (st.s.tasks.getD ti default))
    (hRun : (st.s.tasks.getD ti default).state = TaskRunning) (hWait : (st.s.tasks.getD ti default).wait = "")
    (h : AgentInv st.s) (hMinted : Rows.IdsBelow st) (h0 : 0 ≤ st.s.lastEffect.toInt) :
    let x := releaseImplementation (memberRead st ti place) ti tells
    let out := afterMemberReport x ti (st.s.tasks.getD ti default).«at» inputWaiters
    IdsPositive out.effects →
      AgentInv out.s ∧ (¬ (x.group.getD { place := 0 }).reported = true →
        out.group = none ∧ out.s.tasks = st.s.tasks ∧ Rows.EnterExact.Mints st out) := by
  let a := memberRead st ti place
  let t := st.s.tasks.getD ti default
  have htA : a.s.tasks.getD ti default = memberView t place := getD_set_self_proof hi
  have hQuiet : ∀ x : Stepping, x.s.tasks = a.s.tasks → x.group = some { place } →
      Fixed st.s { x.s with tasks := st.s.tasks } → Rows.EnterExact.Mints st x →
      let out := afterMemberReport x ti t.«at» inputWaiters
      AgentInv out.s ∧ (¬ (x.group.getD { place := 0 }).reported = true →
        out.group = none ∧ out.s.tasks = st.s.tasks ∧ Rows.EnterExact.Mints st out) := by
    intro x hx hg hF hM
    obtain ⟨hI, hGroup, hTasks, hM'⟩ := quietMember_keeps st x ti place inputWaiters hx hg h hF hM
    exact ⟨hI, fun _ => ⟨hGroup, hTasks, hM'⟩⟩
  have hMove (at_ : Core.Time) (c : Handoff) (n : Notice) (w : StepRecord) :
      moveOn { a with s.movedAt := at_ } ti c n w =
        { a with s.movedAt := at_, group := some { place, reported := true } } :=
    moveOn_group _ _ _ _ _ rfl
  unfold releaseImplementation
  dsimp only [Id.run, pure, bind]
  split
  · intro _
    exact hQuiet a rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (Rows.EnterExact.mints_refl st)
  split
  · split
    · split
      · unfold applyOnMain
        rw [hMove]
        dsimp only
        rw [htA]
        let u := { t with
          passedHead := mainHead (memberView t place) st.s.pullRequest
          passedHeadOnMain := t.passedHeadOnMain && mainHead (memberView t place) st.s.pullRequest == t.passedHead }
        let x := { a with
          s.movedAt := st.«at», group := some { place, reported := true },
          s.tasks := putTask a.s.tasks ti (memberView u place) }
        intro hids
        refine ⟨completedMember_keeps st x ti place inputWaiters u hi hG ?_
          ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl, id⟩⟩ h h0 hids,
          fun hNo => (hNo rfl).elim⟩
        unfold x a memberRead putTask
        dsimp only
        rw [List.set_set]
      · intro hids
        obtain ⟨hg, hGroup, hTasks, hm, hI⟩ :=
          endHold_group_keeps st ti place _ _ inputWaiters hi hG hP hRun hWait h hMinted h0
        exact ⟨hI hids, fun _ => ⟨hGroup, hTasks, hm⟩⟩
    · intro _
      exact hQuiet a rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (Rows.EnterExact.mints_refl st)
  · split
    · split
      · rw [hMove]
        intro hids
        exact ⟨completedMember_keeps st _ ti place inputWaiters t hi hG rfl
          ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (Alike.refl t) h h0 hids, fun hNo => (hNo rfl).elim⟩
      · intro _
        exact hQuiet a rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (Rows.EnterExact.mints_refl st)
    · split
      · intro _
        exact hQuiet _ rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (Rows.EnterExact.mints_emit _ _)
      · intro _
        exact hQuiet a rfl rfl ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩ (Rows.EnterExact.mints_refl st)

private theorem releaseGroupMembers_keeps (t : Task) (ti : Nat) (tells : Bool) (inputWaiters : List AgentWaiter) :
    ∀ (places : List Int64) (st : Stepping), ti < st.s.tasks.length →
      st.s.tasks.getD ti default = t → st.group = none → grouped t = true → t.state = TaskRunning → t.wait = "" →
      (∀ p ∈ places, p ∈ groupOf t) → AgentInv st.s → Rows.IdsBelow st → 0 ≤ st.s.lastEffect.toInt →
      IdsPositive (releaseGroupMembers t ti tells inputWaiters places st).effects →
      AgentInv (releaseGroupMembers t ti tells inputWaiters places st).s
  | [], st, hi, _, hGroup, _, _, _, _, hInv, _, h0, hids =>
    settleGroup_keeps st ti inputWaiters hi hGroup hInv h0 hids
  | place :: places, st, hi, hT, hGroup, hG, hRun, hWait, hPlaces, hInv, hMinted, h0, hids => by
    unfold releaseGroupMembers at hids ⊢
    dsimp only at hids ⊢
    have hTail : ∀ p ∈ places, p ∈ groupOf t := fun p hp => hPlaces p (List.mem_cons_of_mem _ hp)
    split at hids ⊢
    · let a := memberRead st ti place
      let released := releaseImplementation a ti tells
      let restored := afterMemberReport released ti t.«at» inputWaiters
      have hMember := releaseMember_keeps st ti place tells inputWaiters hi (by rw [hT]; exact hG)
        (by rw [hT]; exact hPlaces place List.mem_cons_self) (by rw [hT]; exact hRun)
        (by rw [hT]; exact hWait) hInv hMinted h0
      rw [hT] at hMember
      split at hids ⊢
      · exact (hMember hids).1
      · rename_i notReported
        have hSuffix := grows_releaseGroupMembers t ti tells inputWaiters places restored
        have hIdsRestored := idsPositive_of_grows hSuffix hids
        obtain ⟨hi', hQuiet⟩ := hMember hIdsRestored
        obtain ⟨hg', ht', hm'⟩ := hQuiet notReported
        have hGrow : Grows st restored := (grows_of_eq rfl rfl).trans
          ((grows_releaseImplementation a ti tells).trans (grows_afterMemberReport released ti t.«at» inputWaiters))
        have hRoom := Rows.EnterExact.Mints.room hm' h0 (fun f hf => hIdsRestored f (List.mem_of_mem_drop hf))
        exact releaseGroupMembers_keeps t ti tells inputWaiters places restored (by rw [ht']; exact hi)
          (by rw [ht']; exact hT) hg' hG hRun hWait hTail hi'
          (Rows.EnterExact.idsBelow_mints hMinted hm' h0 hRoom) (counter hGrow h0 hIdsRestored) hids
    · exact releaseGroupMembers_keeps t ti tells inputWaiters places st hi hT hGroup hG hRun hWait hTail hInv hMinted h0 hids

theorem releaseGroupImplementation_keeps (st : Stepping) (ti : Nat) (tells : Bool) (inputWaiters : List AgentWaiter)
    (hi : ti < st.s.tasks.length) (hg : st.group = none)
    (ht : grouped (st.s.tasks.getD ti default) = true) (hr : (st.s.tasks.getD ti default).state = TaskRunning)
    (h : AgentInv st.s) (hm : Rows.IdsBelow st) (h0 : 0 ≤ st.s.lastEffect.toInt)
    (hids : IdsPositive (releaseGroupImplementation st ti tells inputWaiters).effects) :
    AgentInv (releaseGroupImplementation st ti tells inputWaiters).s := by
  unfold releaseGroupImplementation at hids ⊢
  dsimp only at hids ⊢
  split at hids ⊢
  · rename_i hw
    exact releaseGroupMembers_keeps _ ti tells inputWaiters _ st hi rfl hg ht hr
      (beq_iff_eq.1 hw) (fun _ hp => hp) h hm h0 hids
  · exact settleGroup_keeps st ti inputWaiters hi hg h h0 hids

end StartAgentGroup

/-- info: 'Workflow.StartAgentGroup.endHold_group_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentGroup.endHold_group_keeps

/-- A pull request can settle a group, end a hold, or apply work on main without a second live start.
`hminted` is the loader's `episodesMinted` check (`workflowcore/load.go`), exercised by
`TestALoadRefusesAHeldStartAboveTheLastMintedId`. A new member wait cannot replace an older wait at a different
place with the same queue key (`ReleaseMemberEpisode`). -/
theorem pullRequest_keeps (s : State) (at_ : Core.Time) (p : PullRequestEvent) (h : AgentInv s)
    (h0 : 0 ≤ s.lastEffect.toInt) (hminted : ∀ w ∈ s.agentWaiters, w.episode ≤ s.lastEffect)
    (hids : IdsPositive (pullRequestEvent s at_ p).2) :
    AgentInv (pullRequestEvent s at_ p).1 :=
  pullRequest_keeps_of moveOn_keeps endHold_keeps applyOnMain_keeps
    StartAgentGroup.releaseGroupImplementation_keeps s at_ p h h0 hminted hids

/-- A report preserves the invariant whether it is serial or belongs to a group. -/
theorem report_keeps (s : State) (at_ : Core.Time) (r : Report) (h : AgentInv s)
    (h0 : 0 ≤ s.lastEffect.toInt) (hids : IdsPositive (report s at_ r).2) : AgentInv (report s at_ r).1 :=
  StartAgentReport.report_keeps_of StartAgentGroup.standingMember_keeps s at_ r h h0 hids

/-- info: 'Workflow.StartAgentGroup.settleGroup_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms StartAgentGroup.settleGroup_keeps

/-- info: 'Workflow.pullRequest_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequest_keeps

/-- info: 'Workflow.report_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_keeps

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

theorem blocked_no_settle : settleGroup blocked 0 busy.agentWaiters = blocked := rfl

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

theorem missing_no_settle : settleGroup stranded 0 unstarted.agentWaiters = stranded := rfl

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

namespace ReleaseMemberEpisode

def tester : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" }

def implementer : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", agent := "x", implements := true, together := true }

def waiting : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "a", place := 1, role := Tester, agent := "x", claim := "t", claimAgent := "t",
    episode := 2, since := 200,
    start := { (default : Owe) with task := "a", place := 1, role := Tester, phase := Testing, claim := "t" } }

def before : State :=
  { (default : State) with
    issue := "L-7", generation := 3, runningAgentsKnown := true, lastEffect := 0,
    tasks := [{ (default : Task) with id := "a", state := TaskRunning, «at» := 1, line := [tester, implementer] },
      { (default : Task) with
        id := "z", state := TaskRunning, «at» := 1,
        line := [{ implementer with claim := "z", together := false }] }],
    rows := [{ (default : Row) with task := "a", place := 2, role := Implementer, completed := 10, commit := "old" }],
    runningAgents := [{ task := "z", place := 1, agent := "x", claimAgent := "z", childrenHeld := false }],
    agentWaiters := [waiting] }

def event : PullRequestEvent :=
  { (default : PullRequestEvent) with
    task := "a", own := true, pullRequest := { (default : PullRequest) with state := PullRequestClosed, head := "old" } }

theorem witness :
    AgentInv before ∧ 0 ≤ before.lastEffect.toInt ∧ IdsPositive (pullRequestEvent before 200 event).2 ∧
    ((pullRequestEvent before 200 event).1.agentWaiters.map fun w => (w.place, w.episode)) = [(2, 2)] ∧
    ¬ AgentInv (pullRequestEvent before 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks IdsPositive
  decide +kernel

def unjoined : State :=
  { before with
    tasks := [{ before.tasks.getD 0 default with
      wait := WaitAgent, line := [tester, { implementer with together := false }] }, before.tasks.getD 1 default] }

theorem control :
    AgentInv unjoined ∧ (pullRequestEvent unjoined 200 event).2 = [] ∧
    AgentInv (pullRequestEvent unjoined 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

def minted : State := { before with lastEffect := waiting.episode }

theorem minted_control :
    AgentInv minted ∧
    ((pullRequestEvent minted 200 event).1.agentWaiters.map fun w => (w.place, w.episode)) = [(1, 2), (2, 4)] ∧
    AgentInv (pullRequestEvent minted 200 event).1 := by
  unfold AgentInv C5Frames.DistinctTasks
  decide +kernel

end ReleaseMemberEpisode

/-- info: 'Workflow.ReleaseMemberEpisode.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.witness
/-- info: 'Workflow.ReleaseMemberEpisode.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.control
/-- info: 'Workflow.ReleaseMemberEpisode.minted_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReleaseMemberEpisode.minted_control

end Workflow
