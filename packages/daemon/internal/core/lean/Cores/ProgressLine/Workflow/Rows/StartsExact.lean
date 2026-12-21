import Cores.ProgressLine.Workflow.Rows.Effects

namespace ProgressLine
open _root_.Workflow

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

theorem beq_of_one (t i : String) : (if (t == i) = true then 1 else 0) = one t i := by sorry

/-! ## Upper bounds on the starts -/

theorem starts_waitAgent_le (i : String) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) : starts i (waitAgent st t step start since) ≤ starts i st + one t.id i := by sorry

theorem starts_awaitChildren_le (i : String) (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff)
    (ended : Notice) : starts i (awaitChildren st ti t mb c ended) ≤ starts i st + one t.id i := by sorry

theorem starts_takeMerge_le (i : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : starts i (takeMerge st t step claim ended) ≤ starts i st := by sorry

theorem count_ite_emit' (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (if c then (emit X E).2 else X) = count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) := by sorry

theorem count_ite_emit_id' (p : Effect → Bool) {c : Prop} [Decidable c] (X : Stepping) (E : Effect) :
    count p (@ite (Id Stepping) c _ (emit X E).2 X) =
      count p X + (if c ∧ p { E with id := X.s.lastEffect + 1 } = true then 1 else 0) := by sorry

set_option maxHeartbeats 4000000 in
theorem starts_enterReady_le (i : String) (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    starts i (enterReady st t step claim mb c reason ended fromAgent failed) ≤ starts i st + one t.id i := by sorry

theorem holdsStart_le (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    ((holdsStart st t mb c ended).1 = true ∧ starts i (holdsStart st t mb c ended).2 ≤ starts i st + one t.id i) ∨
      ((holdsStart st t mb c ended).1 = false ∧ starts i (holdsStart st t mb c ended).2 = starts i st) := by sorry

/-- Entering `t` at a step place that is neither its retro nor its merge adds at most one start of `t`
and none of any other task. -/
theorem starts_enter_le (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts i (enter st t mb c reason ended) ≤ starts i st + one t.id i := by sorry

/-- Entering `t` at a step place that is neither its acceptance, its retro nor its merge adds exactly one
start of `t` and none of any other task. -/
theorem starts_enter_exact (i : String) (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    starts i (enter st t mb c reason ended) = starts i st + one t.id i := by sorry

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

theorem moot_not_wrong (sp : StartSpec) : ∀ e : Effect, e.kind = EffectMoot → wrongStart sp e = false := by sorry

/-- The next entry of `role` in `s`, which an `owe_task` there gives. -/
def nextEntry (s : State) (role : String) : Int64 := max (highestEntry s.runs role) (roleEntry s.entries role) + 1

/-- The spec of the start owed for `t` entered at its place from state `s`. -/
def specOf (s : State) (t : Task) (c : Handoff) (reason : String) : StartSpec :=
  { task := t.id, place := t.«at», role := (stepAt t t.«at»).1.role, claim := (stepAt t t.«at»).1.claim,
    phase := (stepAt t t.«at»).1.phase, entry := nextEntry s (stepAt t t.«at»).1.role, report := c, reason }

theorem claimOf_working (s : State) (t : Task) (p : Int64) (h : (stepAt t p).1.phase ≠ Retro) :
    claimOf s t p = (stepAt t p).1.claim := by sorry

/-! ### What keeps the runs and the entries -/

theorem mootOwed_runs (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.runs = st.s.runs ∧ (mootOwed st m by_).s.entries = st.s.entries := by sorry

theorem mootAgentTask_runs (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.runs = st.s.runs ∧ (mootAgentTask st task by_).s.entries = st.s.entries := by sorry

theorem forget_runs (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.runs = st.s.runs ∧ (forgetRunningAgent st task).s.entries = st.s.entries := by sorry

theorem holdsStart_runs (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (h : (holdsStart st t mb c ended).1 = false) :
    (holdsStart st t mb c ended).2.s.runs = st.s.runs ∧ (holdsStart st t mb c ended).2.s.entries = st.s.entries := by sorry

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
      count (wrongStart sp) st + (if wrongStart sp { (default : Effect) with kind, owe := o } then 1 else 0) := by sorry

theorem wrong_takeMerge (sp : StartSpec) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) : count (wrongStart sp) (takeMerge st t step claim ended) = count (wrongStart sp) st := by sorry

theorem wrong_waitAgent (sp : StartSpec) (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (hp : sp.place = t.«at») (hro : sp.role = step.role) (hc : sp.claim = start.claim)
    (hph : sp.phase = step.phase) (hmb : start.movedBack = true) (hrep : sp.report = start.report)
    (hrea : sp.reason = start.reason) :
    count (wrongStart sp) (waitAgent st t step start since) = count (wrongStart sp) st := by sorry

theorem wrong_awaitChildren (sp : StartSpec) (st : Stepping) (ti : Nat) (t : Task) (c : Handoff) (ended : Notice)
    (hret : (stepAt t t.«at»).1.phase ≠ Retro) (hp : sp.place = t.«at») (hro : sp.role = (stepAt t t.«at»).1.role)
    (hc : sp.claim = (stepAt t t.«at»).1.claim) (hph : sp.phase = (stepAt t t.«at»).1.phase)
    (hrep : sp.report = c) :
    count (wrongStart sp) (awaitChildren st ti t true c ended) = count (wrongStart sp) st := by sorry

theorem wrong_holdsStart (sp : StartSpec) (st : Stepping) (t : Task) (c : Handoff) (ended : Notice)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) (hp : sp.place = t.«at»)
    (hro : sp.role = (stepAt t t.«at»).1.role) (hc : sp.claim = (stepAt t t.«at»).1.claim)
    (hph : sp.phase = (stepAt t t.«at»).1.phase) (hrep : sp.report = c) :
    count (wrongStart sp) (holdsStart st t true c ended).2 = count (wrongStart sp) st := by sorry

theorem wrong_enterReady (sp : StartSpec) (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (c : Handoff) (reason : String) (ended : Notice) (failed : FailedInput) (hp : sp.place = t.«at»)
    (hro : sp.role = step.role) (hc : sp.claim = claim) (hph : sp.phase = step.phase) (hrep : sp.report = c)
    (hrea : sp.reason = reason) (he : sp.entry = nextEntry st.s step.role) :
    count (wrongStart sp) (enterReady st t step claim true c reason ended false failed) =
      count (wrongStart sp) st := by sorry

/-- Entering `t` at a step place that is neither its acceptance, its retro nor its merge, moved back,
adds no start of `t` that does not carry the spec of the rule. -/
theorem wrong_enter (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    count (wrongStart (specOf st.s t c reason)) (enter st t true c reason ended) =
      count (wrongStart (specOf st.s t c reason)) st := by sorry

/-! ## Each owed start is followed at once by the open of its obligation -/

/-- Every `owe_task` and `await_agent` in `l` is followed at once by the `open` of its obligation. -/
def OpensAfter (l : List Effect) : Prop :=
  ∀ k e, l[k]? = some e → (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) →
    ∃ o, l[k+1]? = some o ∧ o.kind = EffectOpen ∧ o.«open».episode = e.id

theorem opensAfter_append (l : List Effect) (e : Effect) (h : OpensAfter l)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) : OpensAfter (l ++ [e]) := by sorry

theorem opensAfter_append_open (l : List Effect) (e o : Effect) (h : OpensAfter l) (ho : o.kind = EffectOpen)
    (hep : o.«open».episode = e.id) : OpensAfter (l ++ [e] ++ [o]) := by sorry

theorem opensAfter_set (l : List Effect) (a : Nat) (x : Effect) (h : OpensAfter l)
    (hx : ∀ y, l[a]? = some y → x.id = y.id ∧ x.kind = y.kind ∧ x.«open» = y.«open») :
    OpensAfter (l.set a x) := by sorry

/-- Writing why the last start of a task failed changes neither the kind, the id nor the `open` of an
effect, so it keeps `OpensAfter`. -/
theorem opensAfter_oweFailedFrom (l : List Effect) (fr : Nat) (id : String) (why : FailedInput)
    (h : OpensAfter l) : OpensAfter (oweFailedFrom l fr id why) := by sorry

theorem countP_set_same {α : Type} [Inhabited α] (p : α → Bool) :
    ∀ (l : List α) (i : Nat) (v : α), p v = p (l.getD i default) → (l.set i v).countP p = l.countP p
  := by sorry

theorem opensAfter_emit (st : Stepping) (e : Effect) (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent))
    (h : OpensAfter st.effects) : OpensAfter (emit st e).2.effects := by sorry

theorem opensAfter_owe (st : Stepping) (kind : EffectKind) (o : Owe) (h : OpensAfter st.effects) :
    OpensAfter (owe st kind o).effects := by sorry

theorem opensAfter_tellEnded (st : Stepping) (n : Notice) (h : OpensAfter st.effects) :
    OpensAfter (tellEnded st n).effects := by sorry

theorem opensAfter_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) (h : OpensAfter st.effects) :
    OpensAfter (mootOwed st m by_).effects := by sorry

theorem opensAfter_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal)
    (h : OpensAfter st.effects) : OpensAfter (mootAgentTask st task by_).effects := by sorry

theorem opensAfter_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time)
    (h : OpensAfter st.effects) : OpensAfter (waitAgent st t step start since).effects := by sorry

theorem opensAfter_forget (st : Stepping) (task : String) (h : OpensAfter st.effects) :
    OpensAfter (forgetRunningAgent st task).effects := by sorry

theorem opensAfter_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (h : OpensAfter st.effects) : OpensAfter (rememberRunningAgent st t step claim).effects := by sorry

theorem opensAfter_rememberHeld (st : Stepping) (task : String) (h : OpensAfter st.effects) :
    OpensAfter (rememberHeldRetroAgent st task).effects := by sorry

theorem opensAfter_ite {c : Prop} [Decidable c] {a b : Stepping} (ha : OpensAfter a.effects)
    (hb : OpensAfter b.effects) : OpensAfter (if c then a else b).effects := by sorry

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
    | with_reducible refine opensAfter_waitAgent _ _ _ _ _ ?_
    | with_reducible refine opensAfter_remember _ _ _ _ ?_
    | with_reducible refine opensAfter_rememberHeld _ _ ?_
    | dsimp only))

theorem opensAfter_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (takeMerge st t step claim ended).effects := by sorry

theorem opensAfter_awaitChildren (st : Stepping) (ti : Nat) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (awaitChildren st ti t mb c ended).effects := by sorry

theorem opensAfter_holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (holdRetro st ti t hold ended).effects := by sorry

theorem opensAfter_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (holdsStart st t mb c ended).2.effects := by sorry

theorem opensAfter_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (h : OpensAfter st.effects) : OpensAfter (enterReady st t step claim mb c reason ended fromAgent failed).effects := by sorry

/-- Entering a task keeps every `owe_task` and `await_agent` followed at once by the `open` of its
obligation. -/
theorem opensAfter_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : OpensAfter st.effects) : OpensAfter (enter st t mb c reason ended).effects := by sorry

/-! ## The start a return owes, in the rule's words -/

/-- A task with no start before, entered moved back at a step place that is neither its acceptance, its
retro nor its merge: the effects then hold exactly one start of it, that start carries the spec of the
rule, and where it is an `owe_task` or an `await_agent` the effect right after it is its `open`. -/
theorem start_of_enter (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (hk : key t = key (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default))
    (ha : (stepAt t t.«at»).1.phase ≠ Accepting) (hr : (stepAt t t.«at»).1.phase ≠ Retro)
    (hm : (stepAt t t.«at»).1.phase ≠ Merging) (h0 : starts t.id st = 0) (ho : OpensAfter st.effects) :
    starts t.id (enter st t true c reason ended) = 1 ∧
      ∀ k e, (enter st t true c reason ended).effects[k]? = some e → isStart t.id e = true →
        goodStart (specOf st.s t c reason) e = true ∧
          (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent →
            ∃ o, (enter st t true c reason ended).effects[k+1]? = some o ∧ o.kind = EffectOpen ∧
              o.«open».episode = e.id) := by sorry

end Workflow.Rows

end ProgressLine
