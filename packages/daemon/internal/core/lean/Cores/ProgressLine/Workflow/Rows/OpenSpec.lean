import Cores.ProgressLine.Workflow.Rows.StartsExact

namespace ProgressLine
open _root_.Workflow

/-!
# The open that follows each owed or held start, read from doc.go

doc.go lines 302-307: "open: Open tells the composed step a wait began: Kind "step" for an owed task, Subject
"<issue>/<task>/<place>/<role>/<entry>" of the run it is for, Episode the owe effect's id, WorkLimit
core.DeliverBound; or Kind "start" for a busy agent's held start, Subject "<issue>/<task>/<place>/<role>/agent-wait",
Episode the await_agent effect's id, WorkLimit core.StartBound. Owner is the issue's Owner; Until is 0. Each new owe
and held start is followed by its open, but an owe_entry of a task Owed still holds (rule 8c)."

`OpenRight` states that open, field by field, from those words, and `OpensRight` that every `owe_task` and
`await_agent` is followed at once by it. The exception of rule 8c is an `owe_entry`, a kind `OpensRight` asks
nothing of. `opensRight_enter` says entering a task keeps `OpensRight`; `opensRight_emit` and
`opensRight_oweFailedFrom` say the same of an emitted effect of another kind and of the write of why a start
failed. The subjects are the copy's `subjectOf` and `agentWaitSubject`, which `subjectOf_doc` and
`agentWaitSubject_doc` write in doc.go's form.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-! ## The words -/

/-- doc.go lines 302-307: `o` is the open of the owed task or held start `e`, of issue `issue` whose Owner is
`owner`. -/
def OpenRight (issue owner : String) (e o : Effect) : Prop :=
  o.kind = EffectOpen ∧ o.«open».episode = e.id ∧ o.«open».owner = owner ∧ o.«open».«until» = 0 ∧
  (e.kind = EffectOweTask →
    o.«open».kind = "step" ∧
    o.«open».subject = issue ++ "/" ++ e.owe.task ++ "/" ++ toString e.owe.place ++ "/" ++ e.owe.role ++ "/" ++
      toString e.owe.entry ∧
    o.«open».workLimit = Core.DeliverBound) ∧
  (e.kind = EffectAwaitAgent →
    o.«open».kind = "start" ∧
    o.«open».subject = issue ++ "/" ++ e.owe.task ++ "/" ++ toString e.owe.place ++ "/" ++ e.owe.role ++
      "/agent-wait" ∧
    o.«open».workLimit = Core.StartBound)

/-- doc.go: each `owe_task` and `await_agent` in `l` is followed at once by its open. -/
def OpensRight (issue owner : String) (l : List Effect) : Prop :=
  ∀ k e, l[k]? = some e → (e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent) →
    ∃ o, l[k+1]? = some o ∧ OpenRight issue owner e o

theorem subjectOf_doc (issue task role : String) (place entry : Int64) :
    subjectOf issue task place role entry =
      issue ++ "/" ++ task ++ "/" ++ toString place ++ "/" ++ role ++ "/" ++ toString entry := by sorry

theorem agentWaitSubject_doc (issue : String) (w : AgentWaiter) :
    agentWaitSubject issue w = issue ++ "/" ++ w.task ++ "/" ++ toString w.place ++ "/" ++ w.role ++ "/agent-wait" := by sorry

/-! ## Lists of effects -/

theorem opensRight_append (issue owner : String) (l : List Effect) (e : Effect) (h : OpensRight issue owner l)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) : OpensRight issue owner (l ++ [e]) := by sorry

theorem opensRight_append_open (issue owner : String) (l : List Effect) (e o : Effect) (h : OpensRight issue owner l)
    (ho : OpenRight issue owner e o) : OpensRight issue owner (l ++ [e] ++ [o]) := by sorry

/-- What `OpenRight` reads of an owe or held start and of its open. -/
theorem openRight_congr {issue owner : String} {e e' o o' : Effect} (h : OpenRight issue owner e o)
    (he : e'.id = e.id ∧ e'.kind = e.kind ∧ e'.owe.task = e.owe.task ∧ e'.owe.place = e.owe.place ∧
      e'.owe.role = e.owe.role ∧ e'.owe.entry = e.owe.entry)
    (ho : o'.kind = o.kind ∧ o'.«open» = o.«open») : OpenRight issue owner e' o' := by sorry

theorem opensRight_set (issue owner : String) (l : List Effect) (a : Nat) (x : Effect) (h : OpensRight issue owner l)
    (hx : ∀ y, l[a]? = some y → x.id = y.id ∧ x.kind = y.kind ∧ x.«open» = y.«open» ∧ x.owe.task = y.owe.task ∧
      x.owe.place = y.owe.place ∧ x.owe.role = y.owe.role ∧ x.owe.entry = y.owe.entry) :
    OpensRight issue owner (l.set a x) := by sorry

/-- Writing why the last start of a task failed changes neither the id, the kind, the open nor the task, place,
role and entry of an effect, so it keeps `OpensRight`. -/
theorem opensRight_oweFailedFrom (issue owner : String) (l : List Effect) (fr : Nat) (id : String)
    (why : FailedInput) (h : OpensRight issue owner l) : OpensRight issue owner (oweFailedFrom l fr id why) := by sorry

theorem opensRight_emit (issue owner : String) (st : Stepping) (e : Effect)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) (h : OpensRight issue owner st.effects) :
    OpensRight issue owner (emit st e).2.effects := by sorry

/-! ## Through `enter` -/

/-- `st` is of issue `issue` and Owner `owner`, and its effects open each owed or held start as doc.go says. Each
function `enter` calls keeps the issue and the Owner, so the opens it emits name them. -/
abbrev OpensIn (issue owner : String) (st : Stepping) : Prop :=
  st.s.issue = issue ∧ st.s.owner = owner ∧ OpensRight issue owner st.effects

theorem opensIn_emit {issue owner : String} (st : Stepping) (e : Effect)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) (h : OpensIn issue owner st) :
    OpensIn issue owner (emit st e).2 := by sorry

theorem opensIn_owe {issue owner : String} (st : Stepping) (o : Owe) (h : OpensIn issue owner st) :
    OpensIn issue owner (owe st EffectOweTask o) := by sorry

theorem opensIn_tellEnded {issue owner : String} (st : Stepping) (n : Notice) (h : OpensIn issue owner st) :
    OpensIn issue owner (tellEnded st n) := by sorry

theorem opensIn_mootOwed {issue owner : String} (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal)
    (h : OpensIn issue owner st) : OpensIn issue owner (mootOwed st m by_) := by sorry

theorem opensIn_mootAgentTask {issue owner : String} (st : Stepping) (task : String) (by_ : Core.Withdrawal)
    (h : OpensIn issue owner st) : OpensIn issue owner (mootAgentTask st task by_) := by sorry

theorem opensIn_waitAgent {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (h : OpensIn issue owner st) : OpensIn issue owner (waitAgent st t step start since) := by sorry

theorem opensIn_forget {issue owner : String} (st : Stepping) (task : String) (h : OpensIn issue owner st) :
    OpensIn issue owner (forgetRunningAgent st task) := by sorry

theorem opensIn_remember {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (h : OpensIn issue owner st) : OpensIn issue owner (rememberRunningAgent st t step claim) := by sorry

theorem opensIn_rememberHeld {issue owner : String} (st : Stepping) (task : String) (h : OpensIn issue owner st) :
    OpensIn issue owner (rememberHeldRetroAgent st task) := by sorry

theorem opensIn_ite {issue owner : String} {c : Prop} [Decidable c] {a b : Stepping} (ha : OpensIn issue owner a)
    (hb : OpensIn issue owner b) : OpensIn issue owner (if c then a else b) := by sorry

/-- `opens` (`StartsExact.lean`) for `OpensIn`: peels off a goal `OpensIn issue owner (f …)` each function that
keeps it, at reducible transparency. -/
macro "opens_in" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible refine opensIn_ite ?_ ?_
    | with_reducible refine opensIn_emit _ _ (by simp [EffectNotice, EffectMoot, EffectTakeMerge,
        EffectTellCloseHolds, EffectAwaitChildren, EffectOweTask, EffectAwaitAgent]) ?_
    | with_reducible refine opensIn_tellEnded _ _ ?_
    | with_reducible refine opensIn_owe _ _ ?_
    | with_reducible refine opensIn_mootOwed _ _ _ ?_
    | with_reducible refine opensIn_mootAgentTask _ _ _ ?_
    | with_reducible refine opensIn_waitAgent _ _ _ _ _ ?_
    | with_reducible refine opensIn_remember _ _ _ _ ?_
    | with_reducible refine opensIn_rememberHeld _ _ ?_
    | dsimp only))

theorem opensIn_takeMerge {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (takeMerge st t step claim ended) := by sorry

theorem opensIn_awaitChildren {issue owner : String} (st : Stepping) (ti : Nat) (t : Task) (mb : Bool)
    (c : Handoff) (ended : Notice) (h : OpensIn issue owner st) :
    OpensIn issue owner (awaitChildren st ti t mb c ended) := by sorry

theorem opensIn_holdRetro {issue owner : String} (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (holdRetro st ti t hold ended) := by sorry

theorem opensIn_holdsStart {issue owner : String} (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (holdsStart st t mb c ended).2 := by sorry

theorem opensIn_enterReady {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (h : OpensIn issue owner st) :
    OpensIn issue owner (enterReady st t step claim mb c reason ended fromAgent failed) := by sorry

/-- Entering a task keeps the issue and its Owner, and keeps every `owe_task` and `await_agent` followed at once
by its open as doc.go words it. -/
theorem opensIn_enter {issue owner : String} (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (enter st t mb c reason ended) := by sorry

/-- Entering a task keeps every `owe_task` and `await_agent` followed at once by its open as doc.go words it. -/
theorem opensRight_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : OpensRight st.s.issue st.s.owner st.effects) :
    OpensRight st.s.issue st.s.owner (enter st t mb c reason ended).effects := by sorry

end Workflow.Rows

end ProgressLine
