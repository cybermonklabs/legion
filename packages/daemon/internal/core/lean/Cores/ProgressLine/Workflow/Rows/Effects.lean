import Cores.ProgressLine.Workflow.Rows.Frame

namespace ProgressLine
open _root_.Workflow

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
    count p (emit st e).2 = count p st + (if p { e with id := st.s.lastEffect + 1 } then 1 else 0) := by sorry

theorem count_mootOwed (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) : count p (mootOwed st m by_) = count p st := by sorry

theorem count_mootAgentTask (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (task : String) (by_ : Core.Withdrawal) : count p (mootAgentTask st task by_) = count p st := by sorry

theorem count_forget (p : Effect → Bool) (st : Stepping) (task : String) :
    count p (forgetRunningAgent st task) = count p st := by sorry

theorem count_remember (p : Effect → Bool) (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    count p (rememberRunningAgent st t step claim) = count p st := by sorry

theorem count_rememberHeld (p : Effect → Bool) (st : Stepping) (task : String) :
    count p (rememberHeldRetroAgent st task) = count p st := by sorry

theorem count_tellEnded (p : Effect → Bool) (st : Stepping) (n : Notice) :
    count p (tellEnded st n) =
      count p st + (if n.kind != "" ∧
        p { (default : Effect) with id := st.s.lastEffect + 1, kind := EffectNotice, notice := n } then 1 else 0) := by sorry

theorem count_ite {c : Prop} [Decidable c] (p : Effect → Bool) (a b : Id Stepping) :
    count p (@ite (Id Stepping) c _ a b) = if c then count p a else count p b := by sorry

theorem count_ite' {c : Prop} [Decidable c] (p : Effect → Bool) (a b : Stepping) :
    count p (if c then a else b) = if c then count p a else count p b := by sorry

theorem count_mk (p : Effect → Bool) (s' : State) (st : Stepping) (a : Core.Time) :
    count p { s := s', effects := st.effects, «at» := a } = count p st := by sorry

theorem moot_not_start (id : String) : ∀ e : Effect, e.kind = EffectMoot → isStart id e = false := by sorry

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
    starts id (mootOwed st m by_) = starts id st := by sorry

theorem starts_mootAgentTask (id : String) (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    starts id (mootAgentTask st task by_) = starts id st := by sorry

theorem starts_owe (id : String) (st : Stepping) (o : Owe) :
    starts id (owe st EffectOweTask o) = starts id st + (if o.task == id then 1 else 0) := by sorry

theorem starts_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    starts t.id (waitAgent st t step start since) = starts t.id st + 1 := by sorry

theorem starts_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    starts t.id (awaitChildren st ti t mb c ended) = starts t.id st + 1 := by sorry

theorem starts_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    starts t.id st + 1 ≤ starts t.id (enterReady st t step claim mb c reason ended fromAgent failed) := by sorry

/-- The holds of a start at a step place that is neither the retro nor the merge: none, or the wait on
open children, which holds the start of `t` (`await_children`). -/
theorem holdsStart_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    ((holdsStart st t mb c ended).1 = true ∧ starts t.id (holdsStart st t mb c ended).2 = starts t.id st + 1) ∨
      ((holdsStart st t mb c ended).1 = false ∧ starts t.id (holdsStart st t mb c ended).2 = starts t.id st) := by sorry

/-- Entering a task at a step place that is neither its acceptance, its retro nor its merge owes or
holds the task's start. -/
theorem enter_starts (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts t.id st < starts t.id (enter st t mb c reason ended) := by sorry

/-! ## `enter` removes no task's start -/

theorem starts_waitAgent_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts id st ≤ starts id (waitAgent st t step start since) := by sorry

theorem starts_awaitChildren_ge (id : String) (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff)
    (ended : Notice) : starts id st ≤ starts id (awaitChildren st ti t mb c ended) := by sorry

theorem starts_holdRetro_ge (id : String) (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) :
    starts id st ≤ starts id (holdRetro st ti t hold ended) := by sorry

theorem starts_holdsStart_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice) :
    starts id st ≤ starts id (holdsStart st t mb c ended).2 := by sorry

theorem starts_takeMerge_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : starts id st ≤ starts id (takeMerge st t step claim ended) := by sorry

set_option maxHeartbeats 2000000 in
theorem starts_enterReady_ge (id : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    starts id st ≤ starts id (enterReady st t step claim mb c reason ended fromAgent failed) := by sorry

theorem starts_waitAgent_eq (id : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts id (waitAgent st t step start since) = starts id st + (if t.id == id then 1 else 0) := by sorry

/-- `enter` removes no task's start from the effects. -/
theorem starts_enter_ge (id : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) : starts id st ≤ starts id (enter st t mb c reason ended) := by sorry

/-! ## An entry opens at most one obligation -/

/-- How many obligations the effects of `st` open. -/
abbrev opens (st : Stepping) : Nat := count (fun e => e.kind == EffectOpen) st

theorem moot_not_open : ∀ e : Effect, e.kind = EffectMoot → (fun e : Effect => e.kind == EffectOpen) e = false := by sorry

theorem opens_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    opens (mootOwed st m by_) = opens st := by sorry

theorem opens_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    opens (mootAgentTask st task by_) = opens st := by sorry

/-- The kinds an entry emits, by name, so `simp` can read `(kind == EffectOpen)` of a literal effect. -/
macro "openKinds" : tactic =>
  `(tactic| simp (config := { decide := true }) only [opens, count_mk, EffectNotice, EffectMoot, EffectOpen,
    EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, EffectTakeMerge, EffectTellCloseHolds, EffectEndStep,
    EffectPost, EffectTell, EffectClose, EffectJoin, String.reduceBEq, beq_self_eq_true, Bool.false_eq_true,
    ↓reduceIte, Nat.add_zero, ite_self])

/-- An owed task opens its one step obligation. -/
theorem opens_owe (st : Stepping) (o : Owe) : opens (owe st EffectOweTask o) = opens st + 1 := by sorry

/-- Taking a merge already made opens nothing. -/
theorem opens_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    opens (takeMerge st t step claim ended) = opens st := by sorry

set_option maxHeartbeats 2000000 in
/-- An entry opens at most one obligation: the step obligation of the task it owes. Its moots, the merge it may
take and the notices it tells open none. -/
theorem opens_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    opens (enterReady st t step claim mb c reason ended fromAgent failed) ≤ opens st + 1 := by sorry

/-- An owed task writes no `await_agent`. -/
theorem awaits_owe (st : Stepping) (o : Owe) :
    count (fun e => e.kind == EffectAwaitAgent) (owe st EffectOweTask o) =
      count (fun e => e.kind == EffectAwaitAgent) st := by sorry

/-- An owed task writes one `owe_task`. -/
theorem owes_owe (st : Stepping) (o : Owe) :
    count (fun e => e.kind == EffectOweTask) (owe st EffectOweTask o) =
      count (fun e => e.kind == EffectOweTask) st + 1 := by sorry

set_option maxHeartbeats 2000000 in
/-- An entry at a step that is no merge owes its task: one `owe_task` more than it was handed. -/
theorem owes_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    count (fun e => e.kind == EffectOweTask) (enterReady st t step claim mb c reason ended fromAgent failed) =
      count (fun e => e.kind == EffectOweTask) st + 1 := by sorry

set_option maxHeartbeats 2000000 in
/-- An entry at a step that is no merge opens one obligation: the step obligation of the task it owes. -/
theorem opens_enterReady_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    opens (enterReady st t step claim mb c reason ended fromAgent failed) = opens st + 1 := by sorry

set_option maxHeartbeats 2000000 in
/-- An entry writes no `await_agent`: it owes the start, or takes a merge already made, or tells the phase; it
never holds the start in a wait. -/
theorem awaits_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    count (fun e => e.kind == EffectAwaitAgent) (enterReady st t step claim mb c reason ended fromAgent failed) =
      count (fun e => e.kind == EffectAwaitAgent) st := by sorry

end Workflow.Rows

end ProgressLine
