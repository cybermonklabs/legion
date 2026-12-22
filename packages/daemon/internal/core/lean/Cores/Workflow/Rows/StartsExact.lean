import Cores.Workflow.Rows.Effects

/-!
# Entering a task owes exactly one start, carrying every field the rule names, and opens it

A return enters the task it moves back. `starts_enter_exact` says that entering adds exactly one start
of the entered task and none of any other task. `wrong_enter` says that every start of the task it adds
carries the spec of the rule (`specOf`): place, role, claim, phase, move back, report, an `owe_task`'s
entry and the reason of the move. `opensAfter_enter` says that each `owe_task` and `await_agent` is
followed at once by the `open` of its obligation. `start_of_enter` puts the three together for a task
that had no start before.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- The `if` a start of task `t` adds to the count of starts of `i`. -/
abbrev one (t i : String) : Nat := if t = i then 1 else 0

theorem beq_of_one (t i : String) : (if (t == i) = true then 1 else 0) = one t i := by
  by_cases h : t = i <;> simp [one, h]

/-! ## Upper bounds on the starts -/

theorem starts_waitAgent_le (i : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts i (waitAgent st t step start since) ≤ starts i st + one t.id i := by
  have := starts_mootAgentTask i st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, starts, count, emit, List.countP_append,
    List.countP_singleton, isStart]
  simp only [starts, count] at this
  by_cases h : t.id = i
  · subst h
    simp (config := { decide := true }) [one, EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]
  · simp (config := { decide := true }) [one, h, EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

theorem starts_awaitChildren_le (i : String) (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) :
    starts i (awaitChildren st ti t mb c reason ended) ≤ starts i st + one t.id i := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk]
  by_cases h : t.id = i
  · subst h; kinds; repeat' split
    all_goals simp [one]
  · have h' : (t.id == i) = false := by simpa using h
    kinds
    simp only [h', Bool.and_false, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    repeat' split
    all_goals simp [one, h]

theorem starts_takeMerge_le (i : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : starts i (takeMerge st t step claim ended) ≤ starts i st := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk,
    count_tellEnded, count_forget]
  kinds
  repeat' split
  all_goals omega

theorem count_ite_emit' (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (if c then (emit X E).2 else X) = count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte, true_and, count_emit]
  · simp only [hc, ↓reduceIte, false_and, Nat.add_zero]

theorem count_ite_emit_id' (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (@ite (Id Stepping) c _ (emit X E).2 X) =
      count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) :=
  count_ite_emit' p X E

set_option maxHeartbeats 4000000 in
theorem starts_enterReady_le (i : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (fresh : Bool := false) :
    starts i (enterReady st t step claim mb c reason ended fromAgent failed fresh) ≤ starts i st + one t.id i := by
  have htm := fun x => starts_takeMerge_le i x t step claim ended
  cases fromAgent
  all_goals
    unfold enterReady
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite_emit', count_ite_emit_id', count_ite,
      count_ite', count_emit, count_tellEnded, count_forget, count_remember, count_rememberHeld, starts_mootOwed,
      starts_mootAgentTask, starts_mootAgentMember, starts_owe, count_mk, Bool.not_false, Bool.not_true,
      Bool.false_eq_true, ↓reduceIte, ite_self]
    kinds
    simp only [beq_of_one]
    repeat' split
    all_goals first
      | omega
      | (refine Nat.le_trans (htm _) ?_
         try simp only [starts_mootOwed, starts_mootAgentTask, starts_mootAgentMember, count_mk, ite_self]
         try simp only [starts]
         omega)

theorem holdsStart_le (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    ((holdsStart st t mb c reason ended).1 = true ∧
        starts i (holdsStart st t mb c reason ended).2 ≤ starts i st + one t.id i) ∨
      ((holdsStart st t mb c reason ended).1 = false ∧ starts i (holdsStart st t mb c reason ended).2 = starts i st) := by
  have hheld : (heldBefore t).2 = false := by
    unfold heldBefore
    have hr' : ((stepAt t t.«at»).1.phase == Retro) = false := by simpa using hr
    have hm' : ((stepAt t t.«at»).1.phase == Merging) = false := by simpa using hm
    simp [hr', hm']
  have hretro : (retroHoldOf st.s t).2 = false := by
    unfold retroHoldOf
    simp [hheld]
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, hretro, Bool.false_eq_true, ↓reduceIte, hheld,
    Bool.false_and]
  split
  · exact Or.inl ⟨rfl, starts_awaitChildren_le _ _ _ _ _ _ _ _⟩
  · exact Or.inr ⟨rfl, rfl⟩

/-- Entering `t`, which stands in no group, at a step place that is neither its retro nor its merge adds at most one
start of `t` and none of any other task. -/
theorem starts_enter_le (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (hG : grouped t = false) (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts i (enter st t mb c reason ended) ≤ starts i st + one t.id i := by
  have hf := holdsStart_frame (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
    (by rw [clearSignOff_tasks, forgetRunningAgent_tasks]; exact hk)
  rw [clearSignOff_tasks, forgetRunningAgent_tasks] at hf
  have hs := holdsStart_le i (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended hr hm
  rw [show starts i (clearSignOff (forgetRunningAgent st t.id) t) = starts i st from count_enterFirst _ _ _] at hs
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at hf hs ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hs ⊢
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := hf.taskIndex t.id
  have hkey : key (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = key t := by
    rw [hi, hf.key_eq, hk]
  have hid : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id := congrArg Prod.fst hkey
  have hat := congrArg (fun k => k.2.1) hkey
  have hline := congrArg (fun k => k.2.2.2) hkey
  simp only [key] at hat hline
  have hgu : grouped (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = false := by
    rw [grouped_congr hline hat]; exact hG
  generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = u at hid hgu ⊢
  rcases hs with ⟨rfl, hc⟩ | ⟨rfl, hc⟩
  · simp only [↓reduceIte, count_rememberHeld]
    exact hc
  · simp only [Bool.false_eq_true, ↓reduceIte, hgu, Bool.false_and]
    rw [← hid]
    split
    · simp only [starts, count_tellEnded, count_mk]
      kinds
      simp only [starts] at hc
      omega
    · split
      · simp only [starts]
        split
        all_goals
          simp only [count_tellEnded]
          try kinds
          refine Nat.le_trans (starts_waitAgent_le i _ u _ _ _) ?_
          simp only [starts_mootOwed]
          try simp only [count_mk]
          simp only [starts] at hc ⊢
          omega
      · have := starts_enterReady_le i st2 u (stepAt u u.«at»).1 (claimOf st2.s u u.«at») mb c reason ended false default
        rw [hc] at this
        exact this

/-- Entering `t`, which stands in no group, at a step place that is neither its acceptance, its retro nor its merge
adds exactly one start of `t` and none of any other task. -/
theorem starts_enter_exact (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (hG : grouped t = false) (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts i (enter st t mb c reason ended) = starts i st + one t.id i := by
  have hle := starts_enter_le i st t mb c reason ended hk hG hr hm
  by_cases h : t.id = i
  · subst h
    have hlt := enter_starts st t mb c reason ended hk ha hr hm
    simp only [one, ite_true] at hle ⊢
    omega
  · have hge := starts_enter_ge i st t mb c reason ended
    simp only [one, h, ite_false] at hle ⊢
    omega

/-- info: 'Workflow.Rows.starts_enter_exact' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms starts_enter_exact

/-! ## A group's entry: one start for each member that is not its acceptance -/

/-- A member's entry adds at most one start of its task and none of any other. -/
theorem starts_enterMember_le (i : String) (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) :
    starts i (enterMember st t p mb c reason told fa fd) ≤ starts i st + one t.id i := by
  have hr := fun x step claim => starts_enterReady_le i x (memberView t p) step claim mb c reason told fa fd
  have hmo := fun x m b => starts_mootOwed i x m b
  have hwm := fun x a b c d e => starts_waitMember_eq i x a b c d e
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  simp only [starts] at hr hmo hwm ⊢
  simp only [count_ite, count_ite', count_emit, count_tellEnded, count_mk, hmo, hwm,
    count_mootAgentMember _ (moot_not_start i), count_clearSignOff]
  kinds
  simp only [beq_of_one]
  repeat' split
  all_goals first | omega | exact hr _ _ _

/-- A member's entry at a step that is not the merge: one start of its task, unless the step is its acceptance, which
puts a run and starts nothing; none of any other task. -/
theorem starts_enterMember_exact (i : String) (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (hm : (stepAt t p).1.phase ≠ Merging) :
    starts i (enterMember st t p mb c reason told fa fd) =
      starts i st + (if (stepAt t p).1.phase = Accepting then 0 else one t.id i) := by
  by_cases ha : (stepAt t p).1.phase = Accepting
  · have ha' : ((stepAt t p).1.phase == Accepting) = true := by simpa using ha
    simp only [ha, ↓reduceIte, Nat.add_zero]
    unfold enterMember
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, ha', ↓reduceIte]
    simp only [starts, count_ite, count_ite', count_emit, count_tellEnded, count_mk,
      count_mootOwed _ (moot_not_start i), count_mootAgentMember _ (moot_not_start i), count_clearSignOff]
    kinds
  · simp only [ha, ↓reduceIte]
    have hle := starts_enterMember_le i st t p mb c reason told fa fd
    by_cases h : t.id = i
    · subst h
      have hlt := starts_enterMember_lt st t p mb c reason told fa fd ha hm
      simp only [one, ite_true] at hle ⊢
      omega
    · have hge := starts_enterMember_ge i st t p mb c reason told fa fd
      simp only [one, h, ite_false] at hle ⊢
      omega

/-- The members of `ps` whose step is not the acceptance: each owes or holds a start of its task. -/
def activeMembers (t : Task) (ps : List Int64) : Nat := ps.countP (fun q => (stepAt t q).1.phase != Accepting)

/-- The members' entries add one start of the task for each member that is not its acceptance, and none of any other
task. -/
theorem starts_enterMembers_exact (i : String) (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), (∀ q ∈ ps, (stepAt t q).1.phase ≠ Merging) →
      starts i (enterMembers st t mb c reason ps told) = starts i st + (if t.id = i then activeMembers t ps else 0)
  | [], _, _, _ => by simp [enterMembers, activeMembers]
  | p :: ps, st, told, hm => by
    simp only [enterMembers]
    rw [starts_enterMembers_exact i t mb c reason ps _ _ (fun q hq => hm q (List.mem_cons_of_mem _ hq)),
      starts_enterMember_exact i st t p mb c reason told false default (hm p List.mem_cons_self)]
    unfold activeMembers
    by_cases ha : (stepAt t p).1.phase = Accepting <;> by_cases h : t.id = i <;>
      simp [List.countP_cons, ha, h, one] <;> omega

/-- A group's entry (`enterGroup`): its withdrawals remove no start, and each active member that is not its
acceptance owes or holds one start of the task; no other task gains a start. This is Go's `enterGroup`
(`core/workflow/group.go:180-192`): it withdraws the task's held starts (`:184`) and enters each member of `groupOf`
(`:185-190`). A member at its acceptance puts a run and starts nothing (`:203-206`). A busy member holds its start in
the agent queue (`:208-214`, `waitMember`, `:228`). Any other member owes its start (`:218`, `enterReady`). Each member
is a step place (`mem_groupOf_isStepPlace`), so none is the merge. -/
theorem starts_enterGroup_exact (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hs : isStepPlace t t.«at» = true) :
    starts i (enterGroup st t mb c reason ended) =
      starts i st + (if t.id = i then activeMembers t (groupOf t) else 0) := by
  let U := { t with groupTaken := [], groupReturnTo := 0 }
  have hm : ∀ q ∈ groupOf t, (stepAt U q).1.phase ≠ Merging := fun q hq =>
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (t := t) hs hq)).2.2
  have ha : activeMembers U (groupOf t) = activeMembers t (groupOf t) := by
    unfold activeMembers
    simp only [Workflow.stepAt_congr (u := U) (t := t) rfl]
  unfold enterGroup
  dsimp only
  rw [starts_enterMembers_exact i U mb c reason _ _ ended hm, starts_mootAgentTask, ha]
  exact congrArg (fun n => n + _) (starts_endGroupEntryRuns i st t _)

/-- Each member after a group's first stands at another place: the chain after the task's place starts one place on
(`groupAfter`), at a step place, so it does not wrap round to the least `Int64`. -/
theorem mem_groupAfter_ne {t : Task} {q : Int64} (hq : q ∈ groupAfter t t.«at») : q ≠ t.«at» := by
  intro he
  unfold groupAfter at hq
  have h1 := le_of_mem_groupAfterLoop hq
  have h2 := (isStepPlace_toInt (head_of_mem_groupAfterLoop hq)).1
  rw [he] at h1
  rcases toInt_add_one_cases t.«at» with h | ⟨-, h⟩ <;> omega

/-! ## The start a return owes, field by field -/

/-- What the rule names of the start owed for a task entered at a working step: its task, place, role,
claim, phase, the entry an `owe_task` gives it, the report it carries and the reason of the move. -/
structure StartSpec where
  task : String
  place : Int64
  role : String
  claim : String
  phase : Phase
  entry : Int64
  report : Handoff
  reason : String

/-- The start carries the spec: every field it names, moved back, an `owe_task`'s entry, and the reason of
an `owe_task` or `await_agent`. -/
def goodStart (sp : StartSpec) (e : Effect) : Bool :=
  e.owe.place == sp.place && e.owe.role == sp.role && e.owe.claim == sp.claim && e.owe.phase == sp.phase &&
    e.owe.movedBack && e.owe.report == sp.report && (e.kind != EffectOweTask || e.owe.entry == sp.entry) &&
    (e.kind == EffectAwaitChildren || e.owe.reason == sp.reason)

/-- A start of `sp.task` that does not carry the spec. -/
def wrongStart (sp : StartSpec) (e : Effect) : Bool := isStart sp.task e && !goodStart sp e

theorem moot_not_wrong (sp : StartSpec) : ∀ e : Effect, e.kind = EffectMoot → wrongStart sp e = false := by
  intro e h; simp [wrongStart, isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

/-- The next entry of `role` in `s`, which an `owe_task` there gives. -/
def nextEntry (s : State) (role : String) : Int64 := max (highestEntry s.runs role) (roleEntry s.entries role) + 1

/-- The spec of the start owed for `t` entered at its place from state `s`. -/
def specOf (s : State) (t : Task) (c : Handoff) (reason : String) : StartSpec :=
  { task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := (stepAt t t.«at»).1.claim,
    phase := (stepAt t t.«at»).1.phase, entry := nextEntry s (stepAt t t.«at»).1.role, report := c, reason }

theorem claimOf_working (s : State) (t : Task) (p : Int64) (h : (stepAt t p).1.phase ≠ Retro) :
    claimOf s t p = (stepAt t p).1.claim := by
  unfold claimOf
  have h' : ((stepAt t p).1.phase == Retro) = false := by simpa using h
  simp [h']

/-! ### What keeps the runs and the entries -/

theorem mootOwed_runs (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.runs = st.s.runs ∧ (mootOwed st m by_).s.entries = st.s.entries := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _
      (fun q => q.1.s.runs = st.s.runs ∧ q.1.s.entries = st.s.entries) ⟨rfl, rfl⟩
      (fun o q hq => by split <;> exact hq)

theorem mootAgentTask_runs (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.runs = st.s.runs ∧ (mootAgentTask st task by_).s.entries = st.s.entries := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => q.1.s.runs = st.s.runs ∧ q.1.s.entries = st.s.entries)
    ⟨rfl, rfl⟩ ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · exact hq

theorem mootAgentWaits_runs (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    (mootAgentWaits st of by_).s.runs = st.s.runs ∧ (mootAgentWaits st of by_).s.entries = st.s.entries := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => q.1.s.runs = st.s.runs ∧ q.1.s.entries = st.s.entries)
    ⟨rfl, rfl⟩ ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · exact hq

theorem mootAgentMember_runs (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    (mootAgentMember st task place by_).s.runs = st.s.runs ∧
      (mootAgentMember st task place by_).s.entries = st.s.entries :=
  mootAgentWaits_runs st _ by_

theorem ite_s_runs {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.runs = if c then a.s.runs else b.s.runs := by
  split <;> rfl

theorem ite_s_entries {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.entries = if c then a.s.entries else b.s.entries := by
  split <;> rfl

theorem forget_runs (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.runs = st.s.runs ∧ (forgetRunningAgent st task).s.entries = st.s.entries := by
  unfold forgetRunningAgent
  split
  · exact ⟨rfl, rfl⟩
  · dsimp only
    split <;> exact ⟨rfl, rfl⟩

theorem holdsStart_runs (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : (holdsStart st t mb c reason ended).1 = false) :
    (holdsStart st t mb c reason ended).2.s.runs = st.s.runs ∧
      (holdsStart st t mb c reason ended).2.s.entries = st.s.entries := by
  revert h
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first | (intro _; exact ⟨rfl, rfl⟩) | (intro h; cases h)

/-! ### What each start `enter` emits carries -/

/-- Reads `wrongStart` of a literal effect field by field. -/
macro "wrong_kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [wrongStart, goodStart, isStart, EffectNotice, EffectMoot,
    EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds,
    String.reduceBEq, String.reduceBNe, count_mk, beq_self_eq_true, Bool.or_true, Bool.true_or, Bool.and_true,
    Bool.or_false, Bool.false_or, Bool.and_false, Bool.false_and, Bool.true_and, Bool.false_eq_true, Bool.not_true,
    Bool.not_false, ↓reduceIte, Nat.add_zero, and_false, false_and, and_true, true_and, ite_self])

theorem wrong_owe (sp : StartSpec) (st : Stepping) (kind : EffectKind) (o : Owe) :
    count (wrongStart sp) (owe st kind o) =
      count (wrongStart sp) st + (if wrongStart sp { (default : Effect) with kind, owe := o } then 1 else 0) := by
  simp only [count, owe, emit, List.countP_append, List.countP_singleton]
  wrong_kinds
  rfl

theorem wrong_takeMerge (sp : StartSpec) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : count (wrongStart sp) (takeMerge st t step claim ended) = count (wrongStart sp) st := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_emit, count_mk, count_tellEnded, count_forget]
  wrong_kinds

theorem wrong_waitAgent (sp : StartSpec) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (hp : sp.place = t.«at») (hro : sp.role = step.role) (hc : sp.claim = start.claim)
    (hph : sp.phase = step.phase) (hmb : start.movedBack = true) (hrep : sp.report = start.report)
    (hrea : sp.reason = start.reason) :
    count (wrongStart sp) (waitAgent st t step start since) = count (wrongStart sp) st := by
  have := count_mootAgentTask (wrongStart sp) (moot_not_wrong sp) st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, count_emit, count_mk, this]
  simp only [wrongStart, goodStart, isStart]
  simp only [hp, hro, hc, hph, hmb, hrep, hrea]
  wrong_kinds

theorem wrong_awaitChildren (sp : StartSpec) (st : Stepping) (ti : Nat) (t : Task) (c : Handoff) (reason : String)
    (ended : Notice) (hret : (stepAt t t.«at»).1.phase ≠ Retro) (hp : sp.place = t.«at»)
    (hro : sp.role = (stepAt t t.«at»).1.role)
    (hc : sp.claim = (stepAt t t.«at»).1.claim) (hph : sp.phase = (stepAt t t.«at»).1.phase)
    (hrep : sp.report = c) :
    count (wrongStart sp) (awaitChildren st ti t true c reason ended) = count (wrongStart sp) st := by
  have hcl : ∀ s, claimOf s { t with state := TaskAwaitingChildren } t.«at» = (stepAt t t.«at»).1.claim :=
    fun s => claimOf_working s _ _ hret
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk]
  simp only [wrongStart, goodStart, isStart]
  simp only [hcl, hp, hro, hc, hph, hrep]
  wrong_kinds

theorem wrong_holdsStart (sp : StartSpec) (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hp : sp.place = t.«at»)
    (hro : sp.role = (stepAt t t.«at»).1.role) (hc : sp.claim = (stepAt t t.«at»).1.claim)
    (hph : sp.phase = (stepAt t t.«at»).1.phase) (hrep : sp.report = c) :
    count (wrongStart sp) (holdsStart st t true c reason ended).2 = count (wrongStart sp) st := by
  have hheld : (heldBefore t).2 = false := by
    unfold heldBefore
    have hr' : ((stepAt t t.«at»).1.phase == Retro) = false := by simpa using hr
    have hm' : ((stepAt t t.«at»).1.phase == Merging) = false := by simpa using hm
    simp [hr', hm']
  have hretro : (retroHoldOf st.s t).2 = false := by
    unfold retroHoldOf
    simp [hheld]
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, hretro, Bool.false_eq_true, ↓reduceIte, hheld,
    Bool.false_and]
  split
  · exact wrong_awaitChildren sp st _ t c reason ended hr hp hro hc hph hrep
  · rfl

theorem wrong_enterReady (sp : StartSpec) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (c : Handoff) (reason : String) (ended : Notice) (failed : FailedInput) (hp : sp.place = t.«at»)
    (hro : sp.role = step.role) (hc : sp.claim = claim) (hph : sp.phase = step.phase) (hrep : sp.report = c)
    (hrea : sp.reason = reason) (he : sp.entry = nextEntry st.s step.role) :
    count (wrongStart sp) (enterReady st t step claim true c reason ended false failed) =
      count (wrongStart sp) st := by
  have hmr := fun x m b => (mootOwed_runs x m b).1
  have hme := fun x m b => (mootOwed_runs x m b).2
  have har := fun b => (mootAgentTask_runs st t.id b).1
  have hae := fun b => (mootAgentTask_runs st t.id b).2
  have hgr := fun b => (mootAgentMember_runs st t.id t.«at» b).1
  have hge := fun b => (mootAgentMember_runs st t.id t.«at» b).2
  have htm := fun x => wrong_takeMerge sp x t step claim ended
  unfold nextEntry at he
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_remember, count_mootOwed _ (moot_not_wrong sp), count_mootAgentTask _ (moot_not_wrong sp),
    count_mootAgentMember _ (moot_not_wrong sp), wrong_owe, htm, count_mk, Bool.not_false, ↓reduceIte, hmr, hme,
    ite_s_runs, ite_s_entries, har, hae, hgr, hge, ite_self]
  simp only [wrongStart, goodStart, isStart]
  simp only [hp, hro, hc, hph, hrep, hrea, he]
  wrong_kinds

/-- Entering `t`, which stands in no group, at a step place that is neither its acceptance, its retro nor its merge,
moved back, adds no start of `t` that does not carry the spec of the rule. -/
theorem wrong_enter (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    count (wrongStart (specOf st.s t c reason)) (enter st t true c reason ended) =
      count (wrongStart (specOf st.s t c reason)) st := by
  have e1 : (specOf st.s t c reason).place = t.«at» := rfl
  have e2 : (specOf st.s t c reason).role = (stepAt t t.«at»).1.role := rfl
  have e3 : (specOf st.s t c reason).claim = (stepAt t t.«at»).1.claim := rfl
  have e4 : (specOf st.s t c reason).phase = (stepAt t t.«at»).1.phase := rfl
  have e5 : (specOf st.s t c reason).entry = nextEntry st.s (stepAt t t.«at»).1.role := rfl
  have e6 : (specOf st.s t c reason).report = c := rfl
  have e7 : (specOf st.s t c reason).reason = reason := rfl
  generalize specOf st.s t c reason = sp at e1 e2 e3 e4 e5 e6 e7 ⊢
  have hf := holdsStart_frame (clearSignOff (forgetRunningAgent st t.id) t) t true c reason ended
    (by rw [clearSignOff_tasks, forgetRunningAgent_tasks]; exact hk)
  rw [clearSignOff_tasks, forgetRunningAgent_tasks] at hf
  have hs := wrong_holdsStart sp (clearSignOff (forgetRunningAgent st t.id) t) t c reason ended hr hm e1 e2 e3 e4 e6
  rw [count_enterFirst] at hs
  have hrun := holdsStart_runs (clearSignOff (forgetRunningAgent st t.id) t) t true c reason ended
  rw [clearSignOff_runs, clearSignOff_entries, (forget_runs st t.id).1, (forget_runs st t.id).2] at hrun
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t true c reason ended = p at hf hs hrun ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hs hrun ⊢
  cases holds
  · obtain ⟨hruns, hentries⟩ := hrun rfl
    -- the task `enter` finds again is at `t`'s place, on `t`'s line
    have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := hf.taskIndex t.id
    have hkey : key (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = key t := by
      rw [hi, hf.key_eq, hk]
    have hat : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).«at» = t.«at» :=
      congrArg (fun k => k.2.1) hkey
    have hline : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).line = t.line :=
      congrArg (fun k => k.2.2.2) hkey
    have hgu : grouped (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = false := by
      rw [grouped_congr hline hat]; exact hG
    generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = u at hat hline hgu ⊢
    have hstep : stepAt u u.«at» = stepAt t t.«at» := by
      unfold stepAt
      rw [hat, hline]
    have ha' : ((stepAt u u.«at»).1.phase == Accepting) = false := by rw [hstep]; simpa using ha
    have hclaim : claimOf st2.s u u.«at» = (stepAt t t.«at»).1.claim := by
      rw [claimOf_working _ _ _ (by rw [hstep]; exact hr), hstep]
    have hp : sp.place = u.«at» := by rw [e1, hat]
    have hro : sp.role = (stepAt u u.«at»).1.role := by rw [e2, hstep]
    have hc : sp.claim = claimOf st2.s u u.«at» := by rw [e3, hclaim]
    have hph : sp.phase = (stepAt u u.«at»).1.phase := by rw [e4, hstep]
    simp only [Bool.false_eq_true, ↓reduceIte, ha', hgu, Bool.false_and]
    split
    · split
      all_goals
        simp only [count_tellEnded]
        rw [wrong_waitAgent sp _ u _ _ _ hp hro hc hph rfl e6 e7, count_mootOwed _ (moot_not_wrong sp)]
        simp only [count_mk, hs]
        wrong_kinds
    · rw [wrong_enterReady sp st2 u _ _ c reason ended default hp hro hc hph e6 e7
        (by unfold nextEntry; rw [e5, hstep, hruns, hentries]; rfl)]
      exact hs
  · simp only [↓reduceIte, count_rememberHeld]
    exact hs

/-- info: 'Workflow.Rows.wrong_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_enter

/-! ## Each owed start is followed at once by the open of its obligation -/

/-- Every `owe_task` and `await_agent` in `l` is followed at once by the `open` of its obligation. -/
def OpensAfter (l : List Effect) : Prop :=
  ∀ k e, l[k]? = some e → (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) →
    ∃ o, l[k+1]? = some o ∧ o.kind = EffectOpen ∧ o.«open».episode = e.id

theorem opensAfter_append (l : List Effect) (e : Effect) (h : OpensAfter l)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) : OpensAfter (l ++ [e]) := by
  intro k x hx hkx
  by_cases hlt : k < l.length
  · rw [List.getElem?_append_left hlt] at hx
    obtain ⟨o, ho, hok, hoe⟩ := h k x hx hkx
    obtain ⟨hlt', -⟩ := List.getElem?_eq_some_iff.1 ho
    exact ⟨o, by rw [List.getElem?_append_left hlt']; exact ho, hok, hoe⟩
  · obtain ⟨n, rfl⟩ : ∃ n, k = l.length + n := ⟨k - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at hx
    rcases n with _ | n
    · obtain rfl := Option.some.inj hx
      exact absurd hkx hk
    · simp at hx

theorem opensAfter_append_open (l : List Effect) (e o : Effect) (h : OpensAfter l) (ho : o.kind = EffectOpen)
    (hep : o.«open».episode = e.id) : OpensAfter (l ++ [e] ++ [o]) := by
  rw [List.append_assoc, List.singleton_append]
  intro k x hx hkx
  by_cases hlt : k < l.length
  · rw [List.getElem?_append_left hlt] at hx
    obtain ⟨o', ho', hok, hoe⟩ := h k x hx hkx
    obtain ⟨hlt', -⟩ := List.getElem?_eq_some_iff.1 ho'
    exact ⟨o', by rw [List.getElem?_append_left hlt']; exact ho', hok, hoe⟩
  · obtain ⟨n, rfl⟩ : ∃ n, k = l.length + n := ⟨k - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at hx
    rcases n with _ | _ | n
    · obtain rfl := Option.some.inj hx
      refine ⟨o, ?_, ho, hep⟩
      rw [List.getElem?_append_right (by omega), show l.length + 0 + 1 - l.length = 1 by omega]
      rfl
    · simp only [Nat.zero_add, List.getElem?_cons_succ, List.getElem?_cons_zero, Option.some.injEq] at hx
      subst hx
      rw [ho] at hkx
      simp [EffectOpen, EffectOweTask, EffectAwaitAgent] at hkx
    · simp at hx

theorem opensAfter_set (l : List Effect) (a : Nat) (x : Effect) (h : OpensAfter l)
    (hx : ∀ y, l[a]? = some y → x.id = y.id ∧ x.kind = y.kind ∧ x.«open» = y.«open») :
    OpensAfter (l.set a x) := by
  intro k e he hke
  rw [List.getElem?_set] at he
  by_cases hka : a = k
  · subst hka
    rw [ite_eq_left rfl] at he
    split at he
    · rename_i hlt
      obtain rfl := Option.some.inj he
      obtain ⟨hid, hkind, -⟩ := hx l[a] (List.getElem?_eq_getElem hlt)
      obtain ⟨o, ho, hok, hoe⟩ := h a l[a] (List.getElem?_eq_getElem hlt) (by rw [← hkind]; exact hke)
      refine ⟨o, ?_, hok, hoe.trans hid.symm⟩
      rw [List.getElem?_set, ite_eq_right (by omega)]
      exact ho
    · cases he
  · rw [ite_eq_right hka] at he
    obtain ⟨o, ho, hok, hoe⟩ := h k e he hke
    by_cases hka1 : a = k + 1
    · subst hka1
      obtain ⟨-, hkind, hop⟩ := hx o ho
      refine ⟨x, ?_, hkind.trans hok, (congrArg Core.Open.episode hop).trans hoe⟩
      rw [List.getElem?_set, ite_eq_left rfl, ite_eq_left (List.getElem?_eq_some_iff.1 ho).1]
    · exact ⟨o, by rw [List.getElem?_set, ite_eq_right hka1]; exact ho, hok, hoe⟩

/-- Writing why the last start of a task failed changes neither the kind, the id nor the `open` of an
effect, so it keeps `OpensAfter`. -/
theorem opensAfter_oweFailedFrom (l : List Effect) (fr : Nat) (id : String) {place : Int64} (why : FailedInput)
    (h : OpensAfter l) : OpensAfter (oweFailedFrom l fr id place why) := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · exact h
  · refine opensAfter_set _ _ _ h ?_
    intro y hy
    rw [List.getD_eq_getElem?_getD, hy]
    exact ⟨rfl, rfl, rfl⟩

/-- info: 'Workflow.Rows.opensAfter_oweFailedFrom' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opensAfter_oweFailedFrom

theorem countP_set_same {α : Type} [Inhabited α] (p : α → Bool) :
    ∀ (l : List α) (i : Nat) (v : α), p v = p (l.getD i default) → (l.set i v).countP p = l.countP p
  | [], _, _, _ => rfl
  | x :: xs, 0, v, h => by
    simp only [List.set_cons_zero, List.countP_cons]
    simp only [List.getD_cons_zero] at h
    rw [h]
  | x :: xs, i + 1, v, h => by
    simp only [List.set_cons_succ, List.countP_cons]
    simp only [List.getD_cons_succ] at h
    rw [countP_set_same p xs i v h]

theorem opensAfter_emit (st : Stepping) (e : Effect) (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent))
    (h : OpensAfter st.effects) : OpensAfter (emit st e).2.effects :=
  opensAfter_append _ _ h hk

/-- info: 'Workflow.Rows.opensAfter_emit' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms opensAfter_emit

theorem opensAfter_owe (st : Stepping) (kind : EffectKind) (o : Owe) (h : OpensAfter st.effects) :
    OpensAfter (owe st kind o).effects :=
  opensAfter_append_open _ _ _ h rfl rfl

theorem opensAfter_tellEnded (st : Stepping) (n : Notice) (h : OpensAfter st.effects) :
    OpensAfter (tellEnded st n).effects := by
  unfold tellEnded
  split
  · exact opensAfter_emit _ _ (by simp [EffectNotice, EffectOweTask, EffectAwaitAgent]) h
  · exact h

theorem opensAfter_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) (h : OpensAfter st.effects) :
    OpensAfter (mootOwed st m by_).effects := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => OpensAfter q.1.effects) h
      (fun o q hq => by
        split
        · exact hq
        · exact opensAfter_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq)

theorem opensAfter_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal)
    (h : OpensAfter st.effects) : OpensAfter (mootAgentTask st task by_).effects := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensAfter q.1.effects) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensAfter (removeAgentWait (emit q.1 _).2 q.2).effects
      exact opensAfter_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensAfter_mootAgentWaits (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal)
    (h : OpensAfter st.effects) : OpensAfter (mootAgentWaits st of by_).effects := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensAfter q.1.effects) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensAfter (removeAgentWait (emit q.1 _).2 q.2).effects
      exact opensAfter_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensAfter_mootAgentMember (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal)
    (h : OpensAfter st.effects) : OpensAfter (mootAgentMember st task place by_).effects :=
  opensAfter_mootAgentWaits st _ by_ h

theorem opensAfter_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (h : OpensAfter st.effects) : OpensAfter (waitAgent st t step start since).effects := by
  have h1 := opensAfter_mootAgentTask st t.id Core.EntrySuperseded h
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  exact opensAfter_append_open _ _ _ h1 rfl rfl

theorem opensAfter_waitMember (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) (h : OpensAfter st.effects) : OpensAfter (waitMember st t place step start since).effects := by
  have h1 := opensAfter_mootAgentMember st t.id place Core.EntrySuperseded h
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  exact opensAfter_append_open _ _ _ h1 rfl rfl

theorem opensAfter_forget (st : Stepping) (task : String) (h : OpensAfter st.effects) :
    OpensAfter (forgetRunningAgent st task).effects := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split <;> exact h

theorem opensAfter_clearSignOff (st : Stepping) (t : Task) (h : OpensAfter st.effects) :
    OpensAfter (clearSignOff st t).effects := by
  rw [clearSignOff_effects]
  exact h

theorem opensAfter_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (h : OpensAfter st.effects) : OpensAfter (rememberRunningAgent st t step claim).effects := by
  unfold rememberRunningAgent
  split <;> exact h

theorem opensAfter_rememberHeld (st : Stepping) (task : String) (h : OpensAfter st.effects) :
    OpensAfter (rememberHeldRetroAgent st task).effects := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact opensAfter_remember _ _ _ _ h

theorem opensAfter_ite {c : Prop} [Decidable c] {a b : Stepping} (ha : OpensAfter a.effects)
    (hb : OpensAfter b.effects) : OpensAfter (if c then a else b).effects := by
  split
  · exact ha
  · exact hb

/-- Peels off a goal `OpensAfter (f …).effects` each function that keeps `OpensAfter`. Matching stays
at reducible transparency, and an `if` is taken branch by branch rather than by `split`: unfolding a
step function to compare it with another, or splitting all of `enterReady` at once, times out. -/
macro "opens" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible refine opensAfter_ite ?_ ?_
    | with_reducible refine opensAfter_emit _ _ (by simp [EffectNotice, EffectMoot, EffectTakeMerge,
        EffectTellCloseHolds, EffectAwaitChildren, EffectOweTask, EffectAwaitAgent]) ?_
    | with_reducible refine opensAfter_tellEnded _ _ ?_
    | with_reducible refine opensAfter_owe _ _ _ ?_
    | with_reducible refine opensAfter_mootOwed _ _ _ ?_
    | with_reducible refine opensAfter_mootAgentTask _ _ _ ?_
    | with_reducible refine opensAfter_mootAgentMember _ _ _ _ ?_
    | with_reducible refine opensAfter_waitAgent _ _ _ _ _ ?_
    | with_reducible refine opensAfter_waitMember _ _ _ _ _ _ ?_
    | with_reducible refine opensAfter_remember _ _ _ _ ?_
    | with_reducible refine opensAfter_rememberHeld _ _ ?_
    | with_reducible refine opensAfter_clearSignOff _ _ ?_
    | dsimp only))

theorem opensAfter_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (takeMerge st t step claim ended).effects := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens
  unfold forgetRunningAgent
  split
  · exact h
  · split <;> exact h

theorem opensAfter_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (h : OpensAfter st.effects) : OpensAfter (awaitChildren st ti t mb c reason ended).effects := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens

theorem opensAfter_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (holdRetro st ti t hold ended).effects := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens

theorem opensAfter_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (holdsStart st t mb c reason ended).2.effects := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact h
    | exact opensAfter_holdRetro _ _ _ _ _ h
    | exact opensAfter_awaitChildren _ _ _ _ _ _ _ h

theorem opensAfter_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (h : OpensAfter st.effects) : OpensAfter (enterReady st t step claim mb c reason ended fromAgent failed).effects := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens
  all_goals
    refine opensAfter_takeMerge _ _ _ _ _ ?_
    opens

theorem opensAfter_enterMember (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (h : OpensAfter st.effects) :
    OpensAfter (enterMember st t p mb c reason told fa fd).effects := by
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens
  all_goals
    refine opensAfter_enterReady _ _ _ _ _ _ _ _ _ _ ?_
    opens

theorem opensAfter_enterMembers (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), OpensAfter st.effects →
      OpensAfter (enterMembers st t mb c reason ps told).effects
  | [], _, _, h => h
  | p :: ps, st, told, h => by
    simp only [enterMembers]
    exact opensAfter_enterMembers t mb c reason ps _ default
      (opensAfter_enterMember st t p mb c reason told false default h)

private theorem opensAfter_endGroupEntryRuns (st : Stepping) (t : Task) (last : Int64) (h : OpensAfter st.effects) :
    OpensAfter (endGroupEntryRuns st t last).effects := by
  have one (x : Stepping) (r : OpenRun) (hx : OpensAfter x.effects) :
      OpensAfter (endUnnamedGroupRun st.effects.length x r).effects := by
    unfold endUnnamedGroupRun
    split
    · exact hx
    · unfold endRunStopped
      dsimp only
      split
      · exact opensAfter_emit _ _ (by simp [EffectEndStep, EffectOweTask, EffectAwaitAgent])
          (opensAfter_mootOwed _ _ _ hx)
      · exact opensAfter_emit _ _ (by simp [EffectEndStep, EffectOweTask, EffectAwaitAgent]) hx
  have walk : ∀ (rs : List OpenRun) (x : Stepping), OpensAfter x.effects →
      OpensAfter (rs.foldl (endUnnamedGroupRun st.effects.length) x).effects := by
    intro rs
    induction rs with
    | nil => exact fun _ h => h
    | cons r rs ih => exact fun _ h => ih _ (one _ r h)
  exact walk _ _ h

theorem opensAfter_enterGroup (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (h : OpensAfter st.effects) : OpensAfter (enterGroup st t mb c reason ended).effects := by
  unfold enterGroup
  dsimp only
  exact opensAfter_enterMembers _ mb c reason _ _ _
    (opensAfter_mootAgentTask _ _ _ (opensAfter_endGroupEntryRuns st t _ h))

/-- Entering a task keeps every `owe_task` and `await_agent` followed at once by the `open` of its
obligation. -/
theorem opensAfter_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (enter st t mb c reason ended).effects := by
  have h1 := opensAfter_holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
    (opensAfter_clearSignOff _ _ (opensAfter_forget _ _ h))
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  opens
  all_goals first
    | ((with_reducible refine opensAfter_enterGroup _ _ _ _ _ _ ?_); opens)
    | ((with_reducible refine opensAfter_enterReady _ _ _ _ _ _ _ _ _ _ ?_); opens)

/-- info: 'Workflow.Rows.opensAfter_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opensAfter_enter

/-! ## The start a return owes, in the rule's words -/

/-- A task that stands in no group, with no start before, entered moved back at a step place that is neither its
acceptance, its retro nor its merge: the effects then hold exactly one start of it, that start carries the spec of the
rule, and where it is an `owe_task` or an `await_agent` the effect right after it is its `open`. -/
theorem start_of_enter (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) (hG : grouped t = false)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (h0 : starts t.id st = 0) (ho : OpensAfter st.effects) :
    starts t.id (enter st t true c reason ended) = 1 ∧
      ∀ k e, (enter st t true c reason ended).effects[k]? = some e → isStart t.id e = true →
        goodStart (specOf st.s t c reason) e = true ∧
          (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent →
            ∃ o, (enter st t true c reason ended).effects[k+1]? = some o ∧ o.kind = EffectOpen ∧
              o.«open».episode = e.id) := by
  -- a start that does not carry the spec is still a start of `t`, and `t` had none
  have hw0 : count (wrongStart (specOf st.s t c reason)) st = 0 := by
    have : count (wrongStart (specOf st.s t c reason)) st ≤ starts t.id st :=
      List.countP_mono_left fun e _ he => by
        simp only [wrongStart, Bool.and_eq_true] at he
        exact he.1
    omega
  refine ⟨?_, fun k e he hs => ⟨?_, opensAfter_enter st t true c reason ended ho k e he⟩⟩
  · rw [starts_enter_exact t.id st t true c reason ended hk hG ha hr hm, h0]
    simp [one]
  · have hw := wrong_enter st t c reason ended hk hG ha hr hm
    rw [hw0] at hw
    have hne := List.countP_eq_zero.1 hw e (List.mem_iff_getElem?.2 ⟨k, he⟩)
    change ¬(isStart t.id e && !goodStart (specOf st.s t c reason) e) = true at hne
    rw [hs] at hne
    simpa using hne

/-- info: 'Workflow.Rows.start_of_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms start_of_enter

end Workflow.Rows
