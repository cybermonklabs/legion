import Cores.Workflow.StartAgentRelease
import Cores.Workflow.RevokeRules
import Cores.Workflow.StartAgentReport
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

private theorem handAny_enterAgain (q : Stepping) (t : Task) (p : Int64) (reason : String)
    (hs : isStepPlace t p = true) (hg : grouped (memberView t p) = true) :
    HandAny q (enterMember q t p false default reason default false default) t.id (· = p) := by
  have hm := (isStepPlace_eq_true hs).2.2
  rw [Rows.EnterExact.enterMember_cases]
  split
  · refine HandAny.trans' ?_ (handAny_tellEnded _ _)
    exact HandAny.of_only (HandGroup.Only.of_eq rfl rfl rfl rfl rfl rfl rfl rfl rfl)
      [] (List.append_nil _).symm fun _ hf => absurd hf List.not_mem_nil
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
    have h1 := handAny_enterAgain st (st.s.tasks.getD ti default) r.place reason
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
