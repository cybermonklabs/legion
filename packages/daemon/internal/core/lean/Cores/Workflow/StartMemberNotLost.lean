import Cores.Workflow.StartOneDecider
import Cores.Workflow.HandGroupFacts

/-!
# No lost start at a group of joined steps: S2's (b')

S2's (b) (`NoLostStart`, `StartOneDecider.lean`) holds at a task in no group of joined steps. At a task in a group a
hand-off of its start is the start of each member the group has not started this round (`handGroup`), so (b)'s
companion, as CHECK accepted it (2026-12-21 03:56Z), reads each member:

- `NoLostMemberStart` (b'): where the guard passes at a task in a group and no valid core-owned wait of the handed
  start stands, each member the group has not started (`memberStarted`) gets a start at its own place, an `owe_task`
  or an `await_agent`; a member whose step is an acceptance, which no agent runs, gets its run there instead
  (`enterMember`'s acceptance branch).
- `no_lost_start_covers`: (b) and (b') cover every hand-off whose guard passes.

`member_starts_only_refuted` refutes (b') without its acceptance case: the acceptance member of `groupAccept` answers
with its run alone (`member_accept_witness`); its control is the checker's step of `groupFree`, which is owed its start
(`member_accept_control`).

The members before a member's turn do not start it: their entries add owes and waits at their own places alone
(`HandGroup.enterMember_adds`), so a member not started when the hand-off begins is not started at its turn.
-/

namespace Workflow

open AwaitAgentRepeat

set_option linter.unusedSimpArgs false

/-! ## The hand-off at a group -/

/-- Where the guard passes at a task in a group of joined steps and no valid core-owned wait of the handed start
stands, an `AwaitAgent` hands the start to the group's members (`handGroup`). -/
theorem awaitAgent_hands (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (hT : AwaitAgentRepeat.Takes s start ti step) (hg : grouped (s.tasks.getD ti default) = true)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = start.task → w.place = start.place →
      w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    awaitAgent s at_ start = (handGroup { s, effects := [], «at» := at_ } ti start).out := by
  have hid : (s.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hT.1])
    rw [hT.1] at h
    exact h
  exact awaitAgent_group s at_ start ti step hT hg fun w hw hgen ht hp he =>
    hn w hw hgen (ht.trans hid) (hp.trans hT.2.2.1) he

/-! ## The starts a member's entry makes at its place -/

set_option maxHeartbeats 2000000 in
/-- An entry at a step that is no merge owes exactly one start: its task's, at its place. -/
theorem count_startAt_enterReady_eq (k : String × Int64) (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool)
    (failed : FailedInput) (hm : step.phase ≠ Merging) :
    Rows.count (startAt k) (enterReady st t step claim mb c reason ended fromAgent failed) =
      Rows.count (startAt k) st + (if (t.id == k.1 && t.«at» == k.2) then 1 else 0) := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have hmo := startAt_moot k
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, hm', Bool.false_and, Bool.false_eq_true,
    ↓reduceIte, Rows.count_ite, Rows.count_ite', Rows.count_emit, Rows.count_tellEnded, Rows.count_forget,
    Rows.count_remember, Rows.count_rememberHeld, Rows.count_mootOwed _ hmo, Rows.count_mootAgentTask _ hmo,
    Rows.count_mootAgentMember _ hmo, Rows.count_mk, count_startAt_owe, ite_self]
  simp (config := { decide := true }) only [startAt, EffectAwaitAgent, EffectOweTask, EffectNotice, EffectOpen,
    EffectTellCloseHolds, String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and, Bool.false_eq_true,
    and_false, ↓reduceIte, Nat.add_zero, ite_self]
  repeat' split
  all_goals first | omega | (simp_all; done) | rfl

/-- A member's entry at a step that is no merge never lowers the starts at a place, and owes or holds one more at
its own place unless its step is an acceptance. -/
theorem count_startAt_enterMember_ge (k : String × Int64) (st : Stepping) (t : Task) (p : Int64) (mb : Bool)
    (c : Handoff) (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput)
    (hm : (stepAt t p).1.phase ≠ Merging) :
    Rows.count (startAt k) st + (if ((stepAt t p).1.phase == Accepting) = true then 0 else
        (if (t.id == k.1 && p == k.2) = true then 1 else 0)) ≤
      Rows.count (startAt k) (enterMember st t p mb c reason told fa fd) := by
  have hr : ∀ (x : Stepping) (claim : String),
      Rows.count (startAt k) (enterReady x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd) =
        Rows.count (startAt k) x + (if (t.id == k.1 && p == k.2) then 1 else 0) := fun x claim =>
    count_startAt_enterReady_eq k x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd hm
  have hmo := fun x m b => Rows.count_mootOwed (startAt k) (startAt_moot k) x m b
  have hwm := fun x step start since => count_startAt_waitMember k x t p step start since
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  simp only [Rows.count_ite, Rows.count_ite', Rows.count_emit, Rows.count_tellEnded, Rows.count_mk, hmo, hwm, hr,
    Rows.count_mootAgentMember _ (startAt_moot k)]
  simp (config := { decide := true }) only [startAt, EffectAwaitAgent, EffectOweTask, EffectNotice,
    String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and, Bool.false_eq_true, and_false, ↓reduceIte,
    Nat.add_zero]
  repeat' split
  all_goals first | omega | (simp_all; done)

theorem count_startAt_enterMember_mono (k : String × Int64) (st : Stepping) (t : Task) (p : Int64) (mb : Bool)
    (c : Handoff) (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput)
    (hm : (stepAt t p).1.phase ≠ Merging) :
    Rows.count (startAt k) st ≤ Rows.count (startAt k) (enterMember st t p mb c reason told fa fd) :=
  Nat.le_trans (Nat.le_add_right _ _) (count_startAt_enterMember_ge k st t p mb c reason told fa fd hm)

theorem count_startAt_enterMember_hit (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (ha : (stepAt t p).1.phase ≠ Accepting)
    (hm : (stepAt t p).1.phase ≠ Merging) :
    Rows.count (startAt (t.id, p)) st + 1 ≤
      Rows.count (startAt (t.id, p)) (enterMember st t p mb c reason told fa fd) := by
  have h := count_startAt_enterMember_ge (t.id, p) st t p mb c reason told fa fd hm
  have ha' : ((stepAt t p).1.phase == Accepting) = false := by simpa using ha
  simpa [ha'] using h

/-- An accepting member's run is already present or put by the entry. -/
theorem enterMember_accept_run (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (ha : (stepAt t p).1.phase = Accepting) :
    ∃ r ∈ (enterMember st t p mb c reason told fa fd).s.runs,
      r.task = t.id ∧ r.place = p ∧ r.role = (stepAt t p).1.role := by
  let run : Run := { (default : Run) with
    task := t.id, place := p, role := (stepAt t p).1.role, claim := claimOf st.s (memberView t p) p }
  rw [HandGroup.enterMember_accepting st t p mb c reason told fa fd ha]
  dsimp only
  refine ⟨run, ?_, rfl, rfl, rfl⟩
  split
  · rename_i hc
    have hr := of_decide_eq_true (Bool.and_eq_true_iff.mp hc).2
    unfold tellEnded
    split <;> exact hr
  · unfold tellEnded
    split <;> exact mem_putRun_self _ _

/-! ## Each member the hand-off has not started -/

/-- A hand-off to members at places other than `r`'s keeps `r`, a run of the task. -/
theorem handMembers_keeps_run (ti : Nat) (start : Owe) (r : Run) :
    ∀ (ps : List Int64) (st : Stepping), (∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true) →
      r.task = (st.s.tasks.getD ti default).id → r.place ∉ ps → r ∈ st.s.runs →
      r ∈ (handMembers ti start ps st).s.runs
  | [], _, _, _, _, hr => hr
  | q :: ps, st, hsp, ht, hp, hr => by
    have hsp' : ∀ x ∈ ps, isStepPlace (st.s.tasks.getD ti default) x = true :=
      fun x hx => hsp x (List.mem_cons_of_mem _ hx)
    have hp' : r.place ∉ ps := fun h => hp (List.mem_cons_of_mem _ h)
    simp only [handMembers]
    split
    · exact handMembers_keeps_run ti start r ps st hsp' ht hp' hr
    · have hm := Rows.enterMember_tasks st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
        default true start.failed (hsp q List.mem_cons_self)
      have hA := HandGroup.enterMember_adds st (st.s.tasks.getD ti default) q start.movedBack start.report
        start.reason default true start.failed (hsp q List.mem_cons_self)
      refine handMembers_keeps_run ti start r ps _ (by rw [hm]; exact hsp') (by rw [hm]; exact ht) hp'
        (hA.2.2.2.2.2 r hr fun h => hp ?_)
      rw [show r.place = q from h.2]
      exact List.mem_cons_self

/-- A hand-off's entries never lower the starts at a place. -/
theorem handMembers_count_mono (k : String × Int64) (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping), (∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true) →
      Rows.count (startAt k) st ≤ Rows.count (startAt k) (handMembers ti start ps st)
  | [], _, _ => Nat.le_refl _
  | q :: ps, st, hsp => by
    have hsp' : ∀ x ∈ ps, isStepPlace (st.s.tasks.getD ti default) x = true :=
      fun x hx => hsp x (List.mem_cons_of_mem _ hx)
    simp only [handMembers]
    split
    · exact handMembers_count_mono k ti start ps st hsp'
    · have hm := Rows.enterMember_tasks st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
        default true start.failed (hsp q List.mem_cons_self)
      exact Nat.le_trans (count_startAt_enterMember_mono k st _ q _ _ _ _ _ _
        (isStepPlace_eq_true (hsp q List.mem_cons_self)).2.2)
        (handMembers_count_mono k ti start ps _ (by rw [hm]; exact hsp'))

/-- A hand-off owes or holds a start at the place of each member it has not started whose step is no acceptance. -/
theorem handMembers_starts_member (ti : Nat) (start : Owe) (p : Int64) :
    ∀ (ps : List Int64) (st : Stepping), p ∈ ps →
      (∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true) →
      memberStarted st.s (st.s.tasks.getD ti default) p = false →
      (stepAt (st.s.tasks.getD ti default) p).1.phase ≠ Accepting →
      Rows.count (startAt ((st.s.tasks.getD ti default).id, p)) st + 1 ≤
        Rows.count (startAt ((st.s.tasks.getD ti default).id, p)) (handMembers ti start ps st)
  | [], _, hp, _, _, _ => by simp at hp
  | q :: ps, st, hp, hsp, hf, ha => by
    have hsp' : ∀ x ∈ ps, isStepPlace (st.s.tasks.getD ti default) x = true :=
      fun x hx => hsp x (List.mem_cons_of_mem _ hx)
    have hm := Rows.enterMember_tasks st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
      default true start.failed (hsp q List.mem_cons_self)
    have hmq := (isStepPlace_eq_true (hsp q List.mem_cons_self)).2.2
    by_cases hpq : p = q
    · subst q
      simp only [handMembers, hf, Bool.false_eq_true, ↓reduceIte]
      exact Nat.le_trans (count_startAt_enterMember_hit st _ p _ _ _ _ _ _ ha hmq)
        (handMembers_count_mono _ ti start ps _ (by rw [hm]; exact hsp'))
    · have hp' : p ∈ ps := (List.mem_cons.1 hp).resolve_left hpq
      simp only [handMembers]
      split
      · exact handMembers_starts_member ti start p ps st hp' hsp' hf ha
      · have hA := HandGroup.enterMember_adds st (st.s.tasks.getD ti default) q start.movedBack start.report
          start.reason default true start.failed (hsp q List.mem_cons_self)
        have hf' := HandGroup.Adds.memberStarted hA rfl hpq hf
        have ih := handMembers_starts_member ti start p ps (enterMember st (st.s.tasks.getD ti default) q
          start.movedBack start.report start.reason default true start.failed) hp' (by rw [hm]; exact hsp')
          (by rw [hm]; exact hf') (by rw [hm]; exact ha)
        rw [hm] at ih
        exact Nat.le_trans (Nat.add_le_add_right (count_startAt_enterMember_mono _ st _ q _ _ _ _ _ _ hmq) 1) ih

/-- A hand-off puts the run of each acceptance member it has not started, and keeps it. -/
theorem handMembers_runs_member (ti : Nat) (start : Owe) (p : Int64) :
    ∀ (ps : List Int64) (st : Stepping), ps.Nodup → p ∈ ps →
      (∀ q ∈ ps, isStepPlace (st.s.tasks.getD ti default) q = true) →
      memberStarted st.s (st.s.tasks.getD ti default) p = false →
      (stepAt (st.s.tasks.getD ti default) p).1.phase = Accepting →
      ∃ r ∈ (handMembers ti start ps st).s.runs, r.task = (st.s.tasks.getD ti default).id ∧ r.place = p ∧
        r.role = (stepAt (st.s.tasks.getD ti default) p).1.role
  | [], _, _, hp, _, _, _ => by simp at hp
  | q :: ps, st, hnd, hp, hsp, hf, ha => by
    obtain ⟨hq, hnd'⟩ := List.nodup_cons.mp hnd
    have hsp' : ∀ x ∈ ps, isStepPlace (st.s.tasks.getD ti default) x = true :=
      fun x hx => hsp x (List.mem_cons_of_mem _ hx)
    have hm := Rows.enterMember_tasks st (st.s.tasks.getD ti default) q start.movedBack start.report start.reason
      default true start.failed (hsp q List.mem_cons_self)
    by_cases hpq : p = q
    · subst q
      simp only [handMembers, hf, Bool.false_eq_true, ↓reduceIte]
      obtain ⟨r, hr, hrt, hrp, hrr⟩ := enterMember_accept_run st (st.s.tasks.getD ti default) p start.movedBack
        start.report start.reason default true start.failed ha
      refine ⟨r, handMembers_keeps_run ti start r ps _ (by rw [hm]; exact hsp') (by rw [hm]; exact hrt)
        (by rw [hrp]; exact hq) hr, hrt, hrp, hrr⟩
    · have hp' : p ∈ ps := (List.mem_cons.1 hp).resolve_left hpq
      simp only [handMembers]
      split
      · exact handMembers_runs_member ti start p ps st hnd' hp' hsp' hf ha
      · have hA := HandGroup.enterMember_adds st (st.s.tasks.getD ti default) q start.movedBack start.report
          start.reason default true start.failed (hsp q List.mem_cons_self)
        have hf' := HandGroup.Adds.memberStarted hA rfl hpq hf
        have ih := handMembers_runs_member ti start p ps (enterMember st (st.s.tasks.getD ti default) q
          start.movedBack start.report start.reason default true start.failed) hnd' hp' (by rw [hm]; exact hsp')
          (by rw [hm]; exact hf') (by rw [hm]; exact ha)
        rw [hm] at ih
        exact ih

theorem handGroup_starts_member (st : Stepping) (ti : Nat) (start : Owe) (p : Int64)
    (hp : p ∈ groupOf (st.s.tasks.getD ti default))
    (hsp : ∀ q ∈ groupOf (st.s.tasks.getD ti default), isStepPlace (st.s.tasks.getD ti default) q = true)
    (hf : memberStarted st.s (st.s.tasks.getD ti default) p = false)
    (ha : (stepAt (st.s.tasks.getD ti default) p).1.phase ≠ Accepting) :
    Rows.count (startAt ((st.s.tasks.getD ti default).id, p)) st + 1 ≤
      Rows.count (startAt ((st.s.tasks.getD ti default).id, p)) (handGroup st ti start) := by
  let t := st.s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  have hpre := HandGroup.handGroupPreflight_retires st t places
  have ht : pre.s.tasks = st.s.tasks := by simpa only using congrArg State.tasks hpre.state
  have hc : Rows.count (startAt (t.id, p)) pre = Rows.count (startAt (t.id, p)) st :=
    hpre.count _ (startAt_moot _) (fun f h => by simp [startAt, h, EffectEndStep, EffectAwaitAgent, EffectOweTask])
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      Rows.count (startAt (t.id, p)) st + 1 ≤
        Rows.count (startAt (t.id, p)) (handMembers ti start' places { pre with carry := cy }) := by
    intro start' cy
    let launch := { pre with carry := cy }
    have ht' : launch.s.tasks = st.s.tasks := ht
    have hh := handMembers_starts_member ti start' p places launch hp (by rw [ht']; exact hsp)
      (by rw [ht']; exact hpre.notStarted t p hf) (by rw [ht']; exact ha)
    rw [ht'] at hh
    change Rows.count (startAt (t.id, p)) pre + 1 ≤
      Rows.count (startAt (t.id, p)) (handMembers ti start' places launch) at hh
    rwa [hc] at hh
  simp only [handGroup, Rows.count, HandGroup.clearOwedHandOffWait_effects]
  exact key _ _

theorem handGroup_runs_member (st : Stepping) (ti : Nat) (start : Owe) (p : Int64)
    (hp : p ∈ groupOf (st.s.tasks.getD ti default))
    (hsp : ∀ q ∈ groupOf (st.s.tasks.getD ti default), isStepPlace (st.s.tasks.getD ti default) q = true)
    (hf : memberStarted st.s (st.s.tasks.getD ti default) p = false)
    (ha : (stepAt (st.s.tasks.getD ti default) p).1.phase = Accepting) :
    ∃ r ∈ (handGroup st ti start).s.runs, r.task = (st.s.tasks.getD ti default).id ∧ r.place = p ∧
      r.role = (stepAt (st.s.tasks.getD ti default) p).1.role := by
  let t := st.s.tasks.getD ti default
  let places := groupOf t
  let pre := handGroupPreflight st t places
  have hpre := HandGroup.handGroupPreflight_retires st t places
  have ht : pre.s.tasks = st.s.tasks := by simpa only using congrArg State.tasks hpre.state
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      ∃ r ∈ (handMembers ti start' places { pre with carry := cy }).s.runs,
        r.task = t.id ∧ r.place = p ∧ r.role = (stepAt t p).1.role := by
    intro start' cy
    let launch := { pre with carry := cy }
    have ht' : launch.s.tasks = st.s.tasks := ht
    have hh := handMembers_runs_member ti start' p places launch (groupOf_nodup t) hp
      (by rw [ht']; exact hsp) (by rw [ht']; exact hpre.notStarted t p hf) (by rw [ht']; exact ha)
    rwa [ht'] at hh
  unfold handGroup
  dsimp only
  unfold clearOwedHandOffWait
  dsimp only
  split <;> exact key _ _

/-! ## The statement -/

/-- (b') No lost start at a group of joined steps: where the guard passes at a task in a group and no valid core-owned
wait of the handed start stands, each member the group has not started gets a start at its own place, an `owe_task`
or an `await_agent`, or, where its step is an acceptance, its run there. -/
def NoLostMemberStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step →
      grouped (s.tasks.getD ti default) = true →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      ∀ p ∈ groupOf (s.tasks.getD ti default), memberStarted s (s.tasks.getD ti default) p = false →
        (∃ g ∈ (stepFn s e).2, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧
          g.owe.task = (s.tasks.getD ti default).id ∧ g.owe.place = p) ∨
        ((stepAt (s.tasks.getD ti default) p).1.phase = Accepting ∧
          ∃ r ∈ (stepFn s e).1.runs, r.task = (s.tasks.getD ti default).id ∧ r.place = p ∧
            r.role = (stepAt (s.tasks.getD ti default) p).1.role)

theorem no_lost_member_start : NoLostMemberStart step := by
  intro s e he ti stp hT hg hn p hp hf
  rw [step_awaitAgent_eq he, awaitAgent_hands s e.«at» e.agentStart ti stp hT hg hn]
  have hsp : ∀ q ∈ groupOf (s.tasks.getD ti default), isStepPlace (s.tasks.getD ti default) q = true :=
    fun q hq => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hq
  by_cases ha : (stepAt (s.tasks.getD ti default) p).1.phase = Accepting
  · exact Or.inr ⟨ha, handGroup_runs_member { s, effects := [], «at» := e.«at» } ti e.agentStart p hp hsp hf ha⟩
  · left
    have h1 := handGroup_starts_member { s, effects := [], «at» := e.«at» } ti e.agentStart p hp hsp hf ha
    have h2 : 0 < (handGroup { s, effects := [], «at» := e.«at» } ti e.agentStart).effects.countP
        (startAt ((s.tasks.getD ti default).id, p)) := by
      simp only [Rows.count, List.countP_nil] at h1
      omega
    obtain ⟨g, hgm, hgk⟩ : ∃ g ∈ (handGroup { s, effects := [], «at» := e.«at» } ti e.agentStart).effects,
        startAt ((s.tasks.getD ti default).id, p) g = true := by
      first | exact List.countP_pos_iff.mp h2 | exact List.countP_pos.mp h2
    simp only [startAt, Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hgk
    obtain ⟨hk, ht, hpl⟩ := hgk
    exact ⟨g, hgm, hk.symm, ht, hpl⟩

/-- (b) and (b') cover every hand-off whose guard passes: at a task in no group (b) holds, and at a task in a group
(b') holds. -/
theorem no_lost_start_covers (s : State) (e : Event) (he : e.kind = EventAwaitAgent) (ti : Nat) (stp : LineStep)
    (hT : AwaitAgentRepeat.Takes s e.agentStart ti stp) (hm : stp.phase ≠ Merging)
    (hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
      w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") :
    (grouped (s.tasks.getD ti default) = false ∧
      (¬ AwaitAgentRepeat.Owing s e.agentStart ti stp →
        ∃ g ∈ (step s e).2, g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent)) ∨
    (grouped (s.tasks.getD ti default) = true ∧
      ∀ p ∈ groupOf (s.tasks.getD ti default), memberStarted s (s.tasks.getD ti default) p = false →
        (∃ g ∈ (step s e).2, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧
          g.owe.task = (s.tasks.getD ti default).id ∧ g.owe.place = p) ∨
        ((stepAt (s.tasks.getD ti default) p).1.phase = Accepting ∧
          ∃ r ∈ (step s e).1.runs, r.task = (s.tasks.getD ti default).id ∧ r.place = p ∧
            r.role = (stepAt (s.tasks.getD ti default) p).1.role)) := by
  cases hg : grouped (s.tasks.getD ti default)
  · exact Or.inl ⟨rfl, fun hO => no_lost_start s e he ti stp hT hm hg hn hO⟩
  · exact Or.inr ⟨rfl, fun p hp hf => no_lost_member_start s e he ti stp hT hg hn p hp hf⟩

/-! ## (b') without its acceptance case, refuted, beside its control -/

/-- (b') without its acceptance case: each member the group has not started gets a start effect at its place. -/
def MemberStartsOnly (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step →
      grouped (s.tasks.getD ti default) = true →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      ∀ p ∈ groupOf (s.tasks.getD ti default), memberStarted s (s.tasks.getD ti default) p = false →
        ∃ g ∈ (stepFn s e).2, (g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∧
          g.owe.task = (s.tasks.getD ti default).id ∧ g.owe.place = p

namespace S2Witness

open C5Witness

/-- Planning, then a group of a tester's step for agent `x` and an owner's acceptance (places 2 and 3, joined). -/
def acceptMemberLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" },
    { (default : LineStep) with
      phase := Accepting, role := "owner", claim := "o", owner := true, together := true } ]

/-- Task `a` at the group's first member, nothing owed, held or running. -/
def groupAccept : State :=
  { groupFree with
    tasks := [{ (default : Task) with id := "a", line := acceptMemberLine, «at» := 2, state := TaskRunning }] }

theorem takes_accept : AwaitAgentRepeat.Takes groupAccept memberStart2 0 testerStep := by
  unfold AwaitAgentRepeat.Takes
  decide +kernel

/-- The owner's acceptance at place 3, which the group has not started, gets no start effect at its place; its run is
put there. -/
theorem member_accept_witness :
    grouped (groupAccept.tasks.getD 0 default) = true ∧
    memberStarted groupAccept (groupAccept.tasks.getD 0 default) 3 = false ∧
    (step groupAccept handOff).2.all
      (fun f => !((f.kind == EffectOweTask || f.kind == EffectAwaitAgent) && f.owe.place == 3)) = true ∧
    (step groupAccept handOff).1.runs.any (fun r => r.task == "a" && r.place == 3 && r.role == "owner") = true ∧
    (3 : Int64) ∈ groupOf (groupAccept.tasks.getD 0 default) ∧ groupAccept.agentWaiters = [] := by
  decide +kernel

/-- The control: `groupFree`'s checker at place 3, which the group has not started, is owed its start there. -/
theorem member_accept_control :
    memberStarted groupFree (groupFree.tasks.getD 0 default) 3 = false ∧
    (step groupFree handOff).2.any
      (fun f => f.kind == EffectOweTask && f.owe.task == "a" && f.owe.place == 3) = true := by
  decide +kernel

end S2Witness

open S2Witness

theorem member_starts_only_refuted : ¬ MemberStartsOnly step := fun h => by
  obtain ⟨g, hg, hk, -, hp⟩ := h groupAccept handOff rfl 0 testerStep takes_accept member_accept_witness.1
    (fun w hw => by rw [member_accept_witness.2.2.2.2.2] at hw; cases hw) 3 member_accept_witness.2.2.2.2.1
    member_accept_witness.2.1
  have h3 := List.all_eq_true.1 member_accept_witness.2.2.1 g hg
  rcases hk with hk | hk <;> simp [hk, hp, EffectOweTask, EffectAwaitAgent] at h3

/-- info: 'Workflow.no_lost_member_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_lost_member_start
/-- info: 'Workflow.no_lost_start_covers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_lost_start_covers
/-- info: 'Workflow.member_starts_only_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_starts_only_refuted
/-- info: 'Workflow.S2Witness.member_accept_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.member_accept_witness
/-- info: 'Workflow.S2Witness.member_accept_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.member_accept_control

end Workflow
