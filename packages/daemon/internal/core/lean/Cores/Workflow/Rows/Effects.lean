import Cores.Workflow.Rows.Frame

/-!
# What entering a task emits: the starts it owes

The proofs of the design rows count the starts of a task's step in a step's effects (`starts id`: an
`owe_task`, an `await_agent` or an `await_children` naming task `id`). `enter_starts` says that
entering a task at a step place that is neither its acceptance, its retro nor its merge owes or holds
that task's start: one more start of it among the effects. Every function here only appends effects,
so a start once emitted stays.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- How many effects of the stepping `p` selects. -/
def count (p : Effect → Bool) (st : Stepping) : Nat := st.effects.countP p

def isStart (id : String) (e : Effect) : Bool :=
  (e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) && e.owe.task == id

abbrev starts (id : String) (st : Stepping) : Nat := count (isStart id) st

theorem count_emit (p : Effect → Bool) (st : Stepping) (e : Effect) :
    count p (emit st e).2 = count p st + (if p { e with id := st.s.lastEffect + 1 } then 1 else 0) := by
  simp only [count, emit, List.countP_append, List.countP_singleton]

theorem count_mootOwed (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : count p (mootOwed st m by_) = count p st := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => count p q.1 = count p st) rfl
      (fun o q hq => by
        split
        · exact hq
        · show count p (emit q.1 _).2 = _
          rw [count_emit, hm _ rfl]
          exact hq)

theorem count_mootAgentTask (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (task : String) (by_ : Core.Withdrawal) : count p (mootAgentTask st task by_) = count p st := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => count p q.1 = count p st) rfl ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show count p (removeAgentWait (emit q.1 _).2 q.2) = _
      unfold removeAgentWait
      show count p (emit q.1 _).2 = _
      rw [count_emit, hm _ rfl]
      exact hq

theorem count_mootAgentWaits (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) :
    count p (mootAgentWaits st of by_) = count p st := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => count p q.1 = count p st) rfl ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show count p (removeAgentWait (emit q.1 _).2 q.2) = _
      unfold removeAgentWait
      show count p (emit q.1 _).2 = _
      rw [count_emit, hm _ rfl]
      exact hq

theorem count_mootAgentMember (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    count p (mootAgentMember st task place by_) = count p st :=
  count_mootAgentWaits p hm st _ by_

theorem count_forget (p : Effect → Bool) (st : Stepping) (task : String) :
    count p (forgetRunningAgent st task) = count p st := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

theorem count_clearSignOff (p : Effect → Bool) (st : Stepping) (t : Task) :
    count p (clearSignOff st t) = count p st := by
  simp only [count, clearSignOff_effects]

/-- The first step of `enter` emits nothing. -/
theorem count_enterFirst (p : Effect → Bool) (st : Stepping) (t : Task) :
    count p (clearSignOff (forgetRunningAgent st t.id) t) = count p st :=
  (count_clearSignOff _ _ _).trans (count_forget _ _ _)

theorem count_remember (p : Effect → Bool) (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    count p (rememberRunningAgent st t step claim) = count p st := by
  unfold rememberRunningAgent
  split <;> rfl

theorem count_rememberHeld (p : Effect → Bool) (st : Stepping) (task : String) :
    count p (rememberHeldRetroAgent st task) = count p st := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | rfl | exact count_remember _ _ _ _ _

theorem count_tellEnded (p : Effect → Bool) (st : Stepping) (n : Notice) :
    count p (tellEnded st n) =
      count p st + (if n.kind != "" ∧
        p { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectNotice, notice := n } then 1 else 0) := by
  unfold tellEnded
  split
  · rename_i h
    rw [count_emit]
    simp only [h, true_and]
  · rename_i h
    simp [h]

theorem count_ite {c : Prop} [Decidable c] (p : Effect → Bool) (a b : Id Stepping) :
    count p (@ite (Id Stepping) c _ a b) = if c then count p a else count p b := by
  split <;> rfl

theorem count_ite' {c : Prop} [Decidable c] (p : Effect → Bool) (a b : Stepping) :
    count p (if c then a else b) = if c then count p a else count p b := by
  split <;> rfl

theorem count_mk (p : Effect → Bool) (s' : State) (st : Stepping) (a : Core.Time) (g : Option GroupTake)
    (c : List GroupReport) :
    count p { s := s', effects := st.effects, «at» := a, group := g, carry := c } = count p st := rfl

theorem moot_not_start (id : String) : ∀ e : Effect, e.kind = EffectMoot → isStart id e = false := by
  intro e h; simp [isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

/-- The kinds `enter` emits, by name, so `simp` can read `isStart` of a literal effect. -/
macro "kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [isStart, starts, EffectNotice, EffectMoot,
    EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds,
    EffectEndStep, EffectPost, EffectTell, EffectClose, EffectJoin, String.reduceBEq, count_mk,
    beq_self_eq_true, Bool.or_true, Bool.true_or, Bool.and_true, Bool.or_false, Bool.false_or, Bool.and_false,
    Bool.false_and, Bool.true_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, and_false, false_and, and_true,
    true_and, ite_self])

/-! ## `enter` owes or holds the start of the task it enters -/

theorem starts_mootOwed (id : String) (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    starts id (mootOwed st m by_) = starts id st := count_mootOwed _ (moot_not_start id) st m by_

theorem starts_mootAgentTask (id : String) (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    starts id (mootAgentTask st task by_) = starts id st := count_mootAgentTask _ (moot_not_start id) st task by_

theorem starts_mootAgentMember (id : String) (st : Stepping) (task : String) (place : Int64)
    (by_ : Core.Withdrawal) : starts id (mootAgentMember st task place by_) = starts id st :=
  count_mootAgentMember _ (moot_not_start id) st task place by_

theorem starts_owe (id : String) (st : Stepping) (o : Owe) :
    starts id (owe st EffectOweTask o) = starts id st + (if o.task == id then 1 else 0) := by
  simp only [starts, count, owe, emit, List.countP_append, List.countP_singleton, isStart]
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

theorem starts_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    starts t.id (waitAgent st t step start since) = starts t.id st + 1 := by
  have := starts_mootAgentTask t.id st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, starts, count, emit, List.countP_append,
    List.countP_singleton, isStart]
  simp only [starts, count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

theorem starts_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : starts t.id (awaitChildren st ti t mb c reason ended) = starts t.id st + 1 := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk]
  kinds

theorem starts_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    starts t.id st + 1 ≤ starts t.id (enterReady st t step claim mb c reason ended fromAgent failed) := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, starts_mootOwed, starts_mootAgentTask,
    starts_mootAgentMember, starts_owe, count_mk, hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte, ite_self]
  kinds
  repeat' split
  all_goals omega

/-- The holds of a start at a step place that is neither the retro nor the merge: none, or the wait on
open children, which holds the start of `t` (`await_children`). -/
theorem holdsStart_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    ((holdsStart st t mb c reason ended).1 = true ∧
        starts t.id (holdsStart st t mb c reason ended).2 = starts t.id st + 1) ∨
      ((holdsStart st t mb c reason ended).1 = false ∧
        starts t.id (holdsStart st t mb c reason ended).2 = starts t.id st) := by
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
  · exact Or.inl ⟨rfl, starts_awaitChildren _ _ _ _ _ _ _⟩
  · exact Or.inr ⟨rfl, rfl⟩

/-! ## `enter` removes no task's start -/

theorem starts_waitAgent_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts id st ≤ starts id (waitAgent st t step start since) := by
  have := starts_mootAgentTask id st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, starts, count, emit, List.countP_append,
    List.countP_singleton, isStart]
  simp only [starts, count] at this
  omega

theorem starts_awaitChildren_ge (id : String) (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) : starts id st ≤ starts id (awaitChildren st ti t mb c reason ended) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk]
  kinds
  repeat' split
  all_goals omega

theorem starts_holdRetro_ge (id : String) (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    starts id st ≤ starts id (holdRetro st ti t hold ended) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk,
    count_tellEnded]
  kinds
  repeat' split
  all_goals omega

theorem starts_holdsStart_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : starts id st ≤ starts id (holdsStart st t mb c reason ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first | exact Nat.le_refl _ | exact starts_holdRetro_ge _ _ _ _ _ _ |
    exact starts_awaitChildren_ge _ _ _ _ _ _ _ _ | (simp only [starts, count_mk]; exact Nat.le_refl _)

theorem starts_takeMerge_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : starts id st ≤ starts id (takeMerge st t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk,
    count_tellEnded, count_forget]
  kinds
  repeat' split
  all_goals omega

set_option maxHeartbeats 2000000 in
theorem starts_enterReady_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    starts id st ≤ starts id (enterReady st t step claim mb c reason ended fromAgent failed) := by
  have htm := fun x => starts_takeMerge_ge id x t step claim ended
  simp only [starts] at htm
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, starts_mootOwed, starts_mootAgentTask,
    starts_mootAgentMember, starts_owe, count_mk, ite_self]
  kinds
  repeat' split
  all_goals first
    | omega
    | (refine Nat.le_trans ?_ (htm _)
       simp only [count_mootOwed _ (moot_not_start id), count_mootAgentTask _ (moot_not_start id),
         count_mootAgentMember _ (moot_not_start id), count_mk, ite_self]
       omega)

theorem starts_waitAgent_eq (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts id (waitAgent st t step start since) = starts id st + (if t.id == id then 1 else 0) := by
  have := starts_mootAgentTask id st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, starts, count, emit, List.countP_append,
    List.countP_singleton, isStart]
  simp only [starts, count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

/-- A member's wait holds its start: one `await_agent` of the member's task. -/
theorem starts_waitMember_eq (id : String) (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    starts id (waitMember st t place step start since) = starts id st + (if t.id == id then 1 else 0) := by
  have := starts_mootAgentMember id st t.id place Core.EntrySuperseded
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, starts, count, emit, List.countP_append,
    List.countP_singleton, isStart]
  simp only [starts, count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

/-! ## A group's entry removes no task's start -/

private theorem starts_endUnnamedGroupRun (id : String) (named : Nat) (st : Stepping) (r : OpenRun) :
    starts id (endUnnamedGroupRun named st r) = starts id st := by
  unfold endUnnamedGroupRun
  split
  · rfl
  · unfold endRunStopped
    dsimp only
    split <;> simp only [starts, count_emit, count_mootOwed _ (moot_not_start id)] <;> kinds

/-- Retirement emits only withdrawals and stopped run ends, not starts. -/
theorem starts_endGroupEntryRuns (id : String) (st : Stepping) (t : Task) (last : Int64) :
    starts id (endGroupEntryRuns st t last) = starts id st := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping),
      starts id (rs.foldl (endUnnamedGroupRun st.effects.length) x) = starts id x := by
    intro rs
    induction rs with
    | nil => intro x; rfl
    | cons r rs ih =>
      intro x
      exact (ih _).trans (starts_endUnnamedGroupRun id _ x r)
  exact walk _ _


theorem starts_enterMember_ge (id : String) (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) :
    starts id st ≤ starts id (enterMember st t p mb c reason told fa fd) := by
  have hr := fun a b c d e f g h i j => starts_enterReady_ge id a b c d e f g h i j
  have hmo := fun x m b => starts_mootOwed id x m b
  have hwm := fun x a b c d e => starts_waitMember_eq id x a b c d e
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  simp only [starts] at hr hmo hwm ⊢
  simp only [count_ite, count_ite', count_emit, count_tellEnded, count_mk, hmo, hwm,
    count_mootAgentMember _ (moot_not_start id), count_clearSignOff]
  kinds
  repeat' split
  all_goals first | omega | exact hr _ _ _ _ _ _ _ _ _ _

theorem starts_enterMembers_ge (id : String) (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice),
      starts id st ≤ starts id (enterMembers st t mb c reason ps told)
  | [], _, _ => Nat.le_refl _
  | p :: ps, st, told => by
    simp only [enterMembers]
    exact Nat.le_trans (starts_enterMember_ge id st t p mb c reason told false default)
      (starts_enterMembers_ge id t mb c reason ps _ _)

theorem starts_enterGroup_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : starts id st ≤ starts id (enterGroup st t mb c reason ended) := by
  unfold enterGroup
  dsimp only
  refine Nat.le_trans ?_ (starts_enterMembers_ge id _ _ _ _ _ _ _)
  rw [starts_mootAgentTask]
  exact Nat.le_of_eq (starts_endGroupEntryRuns id st t _).symm

/-- A member's entry at a step that is neither its acceptance nor its merge owes or holds the task's start: a held
start where its agent is busy (`waitMember`), else the start `enterReady` owes. -/
theorem starts_enterMember_lt (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) (ha : (stepAt t p).1.phase ≠ Accepting)
    (hm : (stepAt t p).1.phase ≠ Merging) : starts t.id st < starts t.id (enterMember st t p mb c reason told fa fd) := by
  have ha' : ((stepAt t p).1.phase == Accepting) = false := by simpa using ha
  have hr := fun x claim => starts_enterReady x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd hm
  have hmo := fun x m b => starts_mootOwed t.id x m b
  have hwm := fun x a b c d e => starts_waitMember_eq t.id x a b c d e
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, ha', Bool.false_eq_true, ↓reduceIte]
  simp only [starts] at hr hmo hwm ⊢
  simp only [count_ite, count_ite', count_tellEnded, count_mk, hmo, hwm, beq_self_eq_true, ↓reduceIte]
  repeat' split
  all_goals first | omega | exact Nat.lt_of_lt_of_le (Nat.lt_succ_self _) (hr _ _)

/-- A group's entry owes or holds the task's start: its first member is the task's own place (`groupOf`), which, at a
step that is neither its acceptance nor its merge, owes or holds it (`starts_enterMember_lt`); the withdrawals before
it remove no start, and the members after it remove none (`starts_enterMembers_ge`). -/
theorem starts_enterGroup_lt (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts t.id st < starts t.id (enterGroup st t mb c reason ended) := by
  obtain ⟨ps, hps⟩ := groupOf_head t
  unfold enterGroup
  simp only [hps, enterMembers]
  refine Nat.lt_of_lt_of_le ?_ (starts_enterMembers_ge _ _ _ _ _ _ _ _)
  let B := endGroupEntryRuns st t ((t.«at» :: ps).getLastD t.«at»)
  have h := starts_enterMember_lt
    (mootAgentTask { B with
      s.tasks := putTask B.s.tasks (taskIndex B.s.tasks t.id).1 { t with groupTaken := [], groupReturnTo := 0 } }
      t.id Core.EntrySuperseded)
    { t with groupTaken := [], groupReturnTo := 0 } t.«at» mb c reason ended false default ha hm
  rw [starts_mootAgentTask] at h
  change starts t.id B < _ at h
  rw [starts_endGroupEntryRuns] at h
  exact h

/-- Entering a task at a step place that is neither its acceptance, its retro nor its merge owes or holds the task's
start: the wait on its open children, a held start, the start owed, or, where it stands in a group of joined steps,
the start of its own place among its members' (`starts_enterGroup_lt`). -/
theorem enter_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts t.id st < starts t.id (enter st t mb c reason ended) := by
  have hf := holdsStart_frame (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
    (by rw [clearSignOff_tasks, forgetRunningAgent_tasks]; exact hk)
  rw [clearSignOff_tasks, forgetRunningAgent_tasks] at hf
  have hs := holdsStart_starts (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended hr hm
  rw [show starts t.id (clearSignOff (forgetRunningAgent st t.id) t) = starts t.id st from count_enterFirst _ _ _] at hs
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at hf hs ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hs ⊢
  -- the task `enter` finds again is `t`'s id, place and line
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := hf.taskIndex t.id
  have hkey : key (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = key t := by
    rw [hi, hf.key_eq, hk]
  have hid : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id := congrArg Prod.fst hkey
  have hat := congrArg (fun k => k.2.1) hkey
  have hline := congrArg (fun k => k.2.2.2) hkey
  simp only [key] at hat hline
  have hstep : stepAt (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default)
      (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).«at» = stepAt t t.«at» := by
    unfold stepAt
    rw [hat, hline]
  generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = u at hid hstep ⊢
  rcases hs with ⟨hh, hc⟩ | ⟨hh, hc⟩
  · subst hh
    simp only [↓reduceIte, count_rememberHeld]
    simp only [starts] at hc ⊢
    omega
  · subst hh
    have ha' : ((stepAt u u.«at»).1.phase == Accepting) = false := by rw [hstep]; simpa using ha
    simp only [Bool.false_eq_true, ↓reduceIte, ha']
    rw [← hid] at hc ⊢
    by_cases hg : (grouped u && isStepPlace u u.«at») = true
    · simp only [hg, ↓reduceIte]
      have := starts_enterGroup_lt st2 u mb c reason ended (by rw [hstep]; exact ha) (by rw [hstep]; exact hm)
      simp only [starts] at this hc ⊢
      omega
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    split
    · have hw := fun x => starts_waitAgent x u (stepAt u u.«at»).1
      have hmo := fun x => starts_mootOwed u.id x
      simp only [starts] at hw hmo hc ⊢
      simp only [count_ite, count_ite', count_tellEnded, hw, hmo, count_mk]
      kinds
      first | omega | (split <;> omega)
    · have := starts_enterReady st2 u (stepAt u u.«at»).1 (claimOf st2.s u u.«at») mb c reason ended false default
        (by rw [hstep]; exact hm)
      simp only [starts] at this hc ⊢
      omega

/-- `enter` removes no task's start from the effects. -/
theorem starts_enter_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : starts id st ≤ starts id (enter st t mb c reason ended) := by
  have h1 := starts_holdsStart_ge id (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
  rw [show starts id (clearSignOff (forgetRunningAgent st t.id) t) = starts id st from count_enterFirst _ _ _] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have hw := fun x a b c d => starts_waitAgent_eq id x a b c d
  have hr := fun a b c d e f g h i j => starts_enterReady_ge id a b c d e f g h i j
  have hg := fun a b c d e f => starts_enterGroup_ge id a b c d e f
  have hmo := fun x m b => starts_mootOwed id x m b
  simp only [starts] at h1 hw hr hg hmo ⊢
  simp only [count_ite, count_ite', count_emit, count_tellEnded, count_rememberHeld, count_mk, hmo, hw]
  repeat' split
  all_goals
    first
      | omega
      | exact Nat.le_trans h1 (hr _ _ _ _ _ _ _ _ _ _)
      | exact Nat.le_trans h1 (hg _ _ _ _ _ _)


/-! ## An entry opens at most one obligation -/

/-- How many obligations the effects of `st` open. -/
abbrev opens (st : Stepping) : Nat := count (fun e => e.kind == EffectOpen) st

theorem moot_not_open : ∀ e : Effect, e.kind = EffectMoot → (fun e : Effect => e.kind == EffectOpen) e = false := by
  intro e h
  simp [h, EffectMoot, EffectOpen]

theorem opens_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    opens (mootOwed st m by_) = opens st := count_mootOwed _ moot_not_open st m by_

theorem opens_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    opens (mootAgentTask st task by_) = opens st := count_mootAgentTask _ moot_not_open st task by_

theorem opens_mootAgentMember (st : Stepping) (task : String) (place : Int64) (by_ : Core.Withdrawal) :
    opens (mootAgentMember st task place by_) = opens st := count_mootAgentMember _ moot_not_open st task place by_

/-- The kinds an entry emits, by name, so `simp` can read `(kind == EffectOpen)` of a literal effect. -/
macro "openKinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [opens, count_mk, EffectNotice, EffectMoot, EffectOpen,
    EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectEndStep,
    EffectPost, EffectTell, EffectClose, EffectJoin, String.reduceBEq, beq_self_eq_true, Bool.false_eq_true,
    ↓reduceIte, Nat.add_zero, ite_self])

/-- An owed task opens its one step obligation. -/
theorem opens_owe (st : Stepping) (o : Owe) : opens (owe st EffectOweTask o) = opens st + 1 := by
  simp only [opens, count, owe, emit, List.countP_append, List.countP_singleton]
  simp (config := { decide := true }) [EffectOpen, EffectOweTask]

/-- Taking a merge already made opens nothing. -/
theorem opens_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    opens (takeMerge st t step claim ended) = opens st := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk,
    count_tellEnded, count_forget]
  openKinds
  simp

set_option maxHeartbeats 2000000 in
/-- An entry opens at most one obligation: the step obligation of the task it owes. Its moots, the merge it may
take and the notices it tells open none. -/
theorem opens_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (fresh : Bool := false) :
    opens (enterReady st t step claim mb c reason ended fromAgent failed fresh) ≤ opens st + 1 := by
  have htm : ∀ x : Stepping, count (fun e => e.kind == EffectOpen) (takeMerge x t step claim ended) =
      count (fun e => e.kind == EffectOpen) x := fun x => opens_takeMerge x t step claim ended
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, opens_mootOwed, opens_mootAgentTask,
    opens_mootAgentMember, opens_owe, count_mk, htm, ite_self]
  openKinds
  repeat' split
  all_goals first
    | omega
    | (simp only [htm, count_mootOwed _ moot_not_open, count_mootAgentTask _ moot_not_open,
        count_mootAgentMember _ moot_not_open, count_mk, ite_self]; omega)
    | (simp; omega)
    | (exfalso; simp_all)

/-- An owed task writes no `await_agent`. -/
theorem awaits_owe (st : Stepping) (o : Owe) :
    count (fun e => e.kind == EffectAwaitAgent) (owe st EffectOweTask o) =
      count (fun e => e.kind == EffectAwaitAgent) st := by
  simp only [count, owe, emit, List.countP_append, List.countP_singleton]
  simp (config := { decide := true }) [EffectAwaitAgent, EffectOweTask, EffectOpen]


/-- An owed task writes one `owe_task`. -/
theorem owes_owe (st : Stepping) (o : Owe) :
    count (fun e => e.kind == EffectOweTask) (owe st EffectOweTask o) =
      count (fun e => e.kind == EffectOweTask) st + 1 := by
  simp only [count, owe, emit, List.countP_append, List.countP_singleton]
  simp (config := { decide := true }) [EffectOweTask, EffectOpen]

set_option maxHeartbeats 2000000 in
/-- An entry at a step that is no merge owes its task: one `owe_task` more than it was handed. -/
theorem owes_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging)
    (fresh : Bool := false) :
    count (fun e => e.kind == EffectOweTask) (enterReady st t step claim mb c reason ended fromAgent failed fresh) =
      count (fun e => e.kind == EffectOweTask) st + 1 := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  have hmo : ∀ e : Effect, e.kind = EffectMoot → (fun e : Effect => e.kind == EffectOweTask) e = false := by
    intro e h
    simp [h, EffectMoot, EffectOweTask]
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, count_mootOwed _ hmo,
    count_mootAgentTask _ hmo, count_mootAgentMember _ hmo, count_mk, owes_owe, hm', Bool.false_and,
    Bool.false_eq_true, ↓reduceIte, ite_self]
  simp (config := { decide := true }) only [EffectOweTask, EffectNotice, EffectOpen, EffectTellCloseHolds,
    count_mk, String.reduceBEq, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, ite_self]
  repeat' split
  all_goals first
    | rfl
    | omega
    | (simp; omega)
    | (simp_all; done)

set_option maxHeartbeats 2000000 in
/-- An entry at a step that is no merge opens one obligation: the step obligation of the task it owes. -/
theorem opens_enterReady_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging)
    (fresh : Bool := false) : opens (enterReady st t step claim mb c reason ended fromAgent failed fresh) = opens st + 1 := by
  have hm' : (step.phase == Merging) = false := by simpa using hm
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, opens_mootOwed, opens_mootAgentTask,
    opens_mootAgentMember, opens_owe, count_mk, hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte, ite_self]
  openKinds
  repeat' split
  all_goals first
    | rfl
    | omega
    | (simp; omega)
    | (simp_all; done)

set_option maxHeartbeats 2000000 in
/-- An entry writes no `await_agent`: it owes the start, or takes a merge already made, or tells the phase; it
never holds the start in a wait. -/
theorem awaits_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (fresh : Bool := false) :
    count (fun e => e.kind == EffectAwaitAgent) (enterReady st t step claim mb c reason ended fromAgent failed fresh) =
      count (fun e => e.kind == EffectAwaitAgent) st := by
  have hm : ∀ e : Effect, e.kind = EffectMoot → (fun e : Effect => e.kind == EffectAwaitAgent) e = false := by
    intro e h
    simp [h, EffectMoot, EffectAwaitAgent]
  have htm : ∀ x : Stepping, count (fun e => e.kind == EffectAwaitAgent) (takeMerge x t step claim ended) =
      count (fun e => e.kind == EffectAwaitAgent) x := by
    intro x
    unfold takeMerge
    simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk,
      count_tellEnded, count_forget]
    simp (config := { decide := true }) only [EffectAwaitAgent, EffectNotice, EffectTakeMerge, count_mk,
      String.reduceBEq, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, ite_self]
    simp
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, count_mootOwed _ hm,
    count_mootAgentTask _ hm, count_mootAgentMember _ hm, count_mk, htm, awaits_owe, ite_self]
  simp (config := { decide := true }) only [EffectAwaitAgent, EffectNotice, EffectOpen, EffectOweTask,
    EffectTellCloseHolds, count_mk, String.reduceBEq, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, ite_self]
  repeat' split
  all_goals first
    | rfl
    | omega
    | (simp only [htm, count_mootOwed _ hm, count_mootAgentTask _ hm, count_mootAgentMember _ hm, count_mk,
        ite_self]; omega)
    | (simp; omega)
    | (simp_all; done)
end Workflow.Rows
