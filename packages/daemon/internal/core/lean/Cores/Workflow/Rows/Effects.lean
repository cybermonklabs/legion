import Cores.Workflow.Rows.Frame

/-!
# What entering a task emits: the defects it records and the starts it owes

The proofs of the design rows count two kinds of effect in a step's effects: `record_defect`
(`defects`) and the start of a task's step (`starts id`: an `owe_task`, an `await_agent` or an
`await_children` naming task `id`). `enter_defects` says that `enter` records no defect, and
`enter_starts` that entering a task at a step place that is neither its acceptance, its retro nor its
merge owes or holds that task's start: one more start of it among the effects. Every function here only
appends effects, so a start or a defect once emitted stays.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- How many effects of the stepping `p` selects. -/
def count (p : Effect → Bool) (st : Stepping) : Nat := st.effects.countP p

def isDefect (e : Effect) : Bool := e.kind == EffectRecordDefect

def isStart (id : String) (e : Effect) : Bool :=
  (e.kind == EffectOweTask || e.kind == EffectAwaitAgent || e.kind == EffectAwaitChildren) && e.owe.task == id

abbrev defects (st : Stepping) : Nat := count isDefect st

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

theorem count_forget (p : Effect → Bool) (st : Stepping) (task : String) :
    count p (forgetRunningAgent st task) = count p st := by
  unfold forgetRunningAgent
  split
  · rfl
  · dsimp only
    split <;> rfl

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

theorem count_mk (p : Effect → Bool) (s' : State) (st : Stepping) (a : Core.Time) :
    count p { s := s', effects := st.effects, «at» := a } = count p st := rfl

theorem moot_not_defect : ∀ e : Effect, e.kind = EffectMoot → isDefect e = false := by
  intro e h; simp [isDefect, h, EffectMoot, EffectRecordDefect]

theorem moot_not_start (id : String) : ∀ e : Effect, e.kind = EffectMoot → isStart id e = false := by
  intro e h; simp [isStart, h, EffectMoot, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]

/-- The kinds `enter` emits, by name, so `simp` can read `isDefect` and `isStart` of a literal effect. -/
macro "kinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [isDefect, isStart, defects, starts, EffectNotice, EffectMoot,
    EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds,
    EffectRecordDefect, EffectEndStep, EffectPost, EffectTell, EffectClose, EffectJoin, String.reduceBEq, count_mk,
    beq_self_eq_true, Bool.or_true, Bool.true_or, Bool.and_true, Bool.or_false, Bool.false_or, Bool.and_false,
    Bool.false_and, Bool.true_and, Bool.false_eq_true, ↓reduceIte, Nat.add_zero, and_false, false_and, and_true,
    true_and, ite_self])

/-! ## `enter` records no defect -/

theorem defects_owe (st : Stepping) (kind : EffectKind) (o : Owe) (hk : (kind == EffectRecordDefect) = false) :
    defects (owe st kind o) = defects st := by
  simp only [defects, count, owe, emit, List.countP_append, List.countP_singleton, isDefect, hk]
  simp [EffectOpen, EffectRecordDefect]

theorem defects_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    defects (waitAgent st t step start since) = defects st := by
  have := count_mootAgentTask isDefect moot_not_defect st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, defects, count, emit, List.countP_append,
    List.countP_singleton, isDefect]
  simp only [count] at this
  simp [EffectOpen, EffectAwaitAgent, EffectRecordDefect, this]

theorem defects_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    defects (mootOwed st m by_) = defects st := count_mootOwed isDefect moot_not_defect st m by_

theorem defects_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    defects (mootAgentTask st task by_) = defects st := count_mootAgentTask isDefect moot_not_defect st task by_

theorem defects_oweTask (st : Stepping) (o : Owe) : defects (owe st EffectOweTask o) = defects st :=
  defects_owe st EffectOweTask o (by decide)

/-- Rewrites a goal's `defects` through each function that records no defect, and reads the literal
effects the rest emit. -/
macro "defects_kept" : tactic =>
  `(tactic| (simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
      count_tellEnded, count_forget, count_remember, count_rememberHeld, defects_mootOwed, defects_mootAgentTask,
      defects_oweTask, defects_waitAgent]; kinds))

theorem defects_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    defects (holdRetro st ti t hold ended) = defects st := by
  unfold holdRetro
  defects_kept

theorem defects_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    defects (awaitChildren st ti t mb c ended) = defects st := by
  unfold awaitChildren
  defects_kept

theorem defects_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    defects (holdsStart st t mb c ended).2 = defects st := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first | rfl | exact defects_holdRetro _ _ _ _ _ | exact defects_awaitChildren _ _ _ _ _ _

theorem defects_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    defects (takeMerge st t step claim ended) = defects st := by
  unfold takeMerge
  defects_kept

set_option maxHeartbeats 2000000 in
theorem defects_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    defects (enterReady st t step claim mb c reason ended fromAgent failed) = defects st := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit,
    count_tellEnded, count_forget, count_remember, count_rememberHeld, defects_mootOwed, defects_mootAgentTask,
    defects_oweTask, defects_waitAgent, defects_takeMerge, count_mk]
  kinds

/-- `enter` records no defect. -/
theorem defects_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) :
    defects (enter st t mb c reason ended) = defects st := by
  have h1 := defects_holdsStart (forgetRunningAgent st t.id) t mb c ended
  rw [show defects (forgetRunningAgent st t.id) = defects st from count_forget _ _ _] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  rw [← h1]
  simp only [count_ite, count_ite', count_emit, count_tellEnded, count_rememberHeld, defects_mootOwed,
    defects_waitAgent, defects_enterReady, count_mk]
  kinds

/-! ## `enter` owes or holds the start of the task it enters -/

theorem starts_mootOwed (id : String) (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    starts id (mootOwed st m by_) = starts id st := count_mootOwed _ (moot_not_start id) st m by_

theorem starts_mootAgentTask (id : String) (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    starts id (mootAgentTask st task by_) = starts id st := count_mootAgentTask _ (moot_not_start id) st task by_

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

theorem starts_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    starts t.id (awaitChildren st ti t mb c ended) = starts t.id st + 1 := by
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
    starts_owe, count_mk, hm', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
  kinds
  repeat' split
  all_goals omega

/-- The holds of a start at a step place that is neither the retro nor the merge: none, or the wait on
open children, which holds the start of `t` (`await_children`). -/
theorem holdsStart_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    ((holdsStart st t mb c ended).1 = true ∧ starts t.id (holdsStart st t mb c ended).2 = starts t.id st + 1) ∨
      ((holdsStart st t mb c ended).1 = false ∧ starts t.id (holdsStart st t mb c ended).2 = starts t.id st) := by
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
  · exact Or.inl ⟨rfl, starts_awaitChildren _ _ _ _ _ _⟩
  · exact Or.inr ⟨rfl, rfl⟩

/-- Entering a task at a step place that is neither its acceptance, its retro nor its merge owes or
holds the task's start. -/
theorem enter_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts t.id st < starts t.id (enter st t mb c reason ended) := by
  have hf := holdsStart_frame (forgetRunningAgent st t.id) t mb c ended
    (by rw [forgetRunningAgent_tasks]; exact hk)
  rw [forgetRunningAgent_tasks] at hf
  have hs := holdsStart_starts (forgetRunningAgent st t.id) t mb c ended hr hm
  rw [show starts t.id (forgetRunningAgent st t.id) = starts t.id st from count_forget _ _ _] at hs
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = p at hf hs ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at hf hs ⊢
  -- the task `enter` finds again is `t`'s id, place and line
  have hi : taskIndex st2.s.tasks t.id = taskIndex st.s.tasks t.id := hf.taskIndex t.id
  have hkey : key (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default) = key t := by
    rw [hi, hf.key_eq, hk]
  have hid : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id := congrArg Prod.fst hkey
  have hstep : stepAt (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default)
      (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).«at» = stepAt t t.«at» := by
    have hat := congrArg (fun k => k.2.1) hkey
    have hline := congrArg (fun k => k.2.2.2.2) hkey
    simp only [key] at hat hline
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
    (ended : Notice) : starts id st ≤ starts id (awaitChildren st ti t mb c ended) := by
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

theorem starts_holdsStart_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    starts id st ≤ starts id (holdsStart st t mb c ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first | exact Nat.le_refl _ | exact starts_holdRetro_ge _ _ _ _ _ _ |
    exact starts_awaitChildren_ge _ _ _ _ _ _ _ | (simp only [starts, count_mk]; exact Nat.le_refl _)

theorem starts_takeMerge_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : starts id st ≤ starts id (takeMerge st t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, count_ite, count_ite', count_emit, count_mk,
    count_tellEnded]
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
    starts_owe, count_mk]
  kinds
  repeat' split
  all_goals first
    | omega
    | (refine Nat.le_trans ?_ (htm _)
       simp only [count_mootOwed _ (moot_not_start id), count_mootAgentTask _ (moot_not_start id), count_mk]
       omega)

theorem starts_waitAgent_eq (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts id (waitAgent st t step start since) = starts id st + (if t.id == id then 1 else 0) := by
  have := starts_mootAgentTask id st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, starts, count, emit, List.countP_append,
    List.countP_singleton, isStart]
  simp only [starts, count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

/-- `enter` removes no task's start from the effects. -/
theorem starts_enter_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : starts id st ≤ starts id (enter st t mb c reason ended) := by
  have h1 := starts_holdsStart_ge id (forgetRunningAgent st t.id) t mb c ended
  rw [show starts id (forgetRunningAgent st t.id) = starts id st from count_forget _ _ _] at h1
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  have hw := fun x a b c d => starts_waitAgent_eq id x a b c d
  have hr := fun a b c d e f g h i j => starts_enterReady_ge id a b c d e f g h i j
  have hmo := fun x m b => starts_mootOwed id x m b
  simp only [starts] at h1 hw hr hmo ⊢
  simp only [count_ite, count_ite', count_emit, count_tellEnded, count_rememberHeld, count_mk, hmo, hw]
  repeat' split
  all_goals
    first
      | omega
      | exact Nat.le_trans h1 (hr _ _ _ _ _ _ _ _ _ _)

/-- The agents the round cap tells read only the task's id and line, so a count of runs again changes none. -/
theorem capAgents_congr {s : State} {t u : Task} (hi : t.id = u.id) (hl : t.line = u.line) :
    capAgents s t = capAgents s u := by
  unfold capAgents isStepPlace stepAt
  rw [hi, hl]

end Workflow.Rows
