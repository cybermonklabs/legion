import Cores.Workflow.Rows.ReturnRule
import Cores.Workflow.Rows.StartsExact
import Cores.Workflow.Rows.OpenSpec
import Cores.Workflow.Rows.EnterExact

/-!
# Row 5, whole: what the return adds, exactly and in order

The re-checks of `ReturnRule` (`Faults/ReviewReturnSol.lean`) and of the earlier `ReturnWhole`s
(`Faults/ReviewReturnWholeSol.lean`, `Faults/ReviewReturnExactRefused.lean`) built step functions that meet them while
owing a start at the wrong place, role, claim or entry, owing it twice, opening the start's obligation with the wrong
payload, withdrawing another task's obligation, or holding the start on children where none hold it.
`ReturnWhole` adds to `ReturnRule`:

- the return owes exactly one start of the task and none of any other task;
- that start carries every field the rule names (`specOf`: place, role, claim and phase of the destination's
  step, moved back, the carried report, the move's reason, an `owe_task`'s next entry of the role);
- the return keeps every effect before it, and each `owe_task` or `await_agent` it adds is followed at once by
  the open doc.go words for it (`OpensRight`, `Rows/OpenSpec.lean`): kind, subject, episode, owner, bound, until;
- the effects it adds are exactly, in doc.go's order: the withdrawal of the place the task leaves (`LeftAs`: to
  another place than its own, the moot of each start still owed to it at its place, by `no_longer_wanted`, LEGION's
  decision of 2026-12-19 04:37:14Z; to its own place, none); the entry of the task at its destination by the cause
  that answers first (`EnteredAs`, as `enter_exact` states it: the withdrawals the entry may emit, the start with its
  open or the wait on open children, the phase-finished notice); then one `end_step` of the failed run, naming the
  destination.

`return_whole` proves it of the copy's `returnWork`. `ReturnExactR3` and `ReturnExactR2` are the statements the
earlier re-checks read; `returnExact_r3` and `returnExact_r2` prove `ReturnExact` implies them, so every step
function they refused stays refused.
-/

namespace Workflow.Rows.ReturnRule

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

/-! ## The entry by its cause -/

/-- doc.go 349-352 and 602-654: what entering `t` moved back adds to the effects of `st`, by the cause that answers
first, as `enter_exact` (`Rows/EnterExact.lean`) states it. The causes are read on `st` before the return writes
`t` back at its own index, which changes none of them (`enteredAs_put`). -/
def EnteredAs (st : Stepping) (t : Task) (c : Handoff) (reason : String) (ended : Notice) (A : List Effect) : Prop :=
  let step := (stepAt t t.«at»).1
  (ChildrenHold st.s t ended.phase →
    ∃ aw n, A = [aw, n] ∧ aw.kind = EffectAwaitChildren ∧
      aw.owe = { (default : Owe) with
        claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        movedBack := true, report := c, reason, groupReports := st.carry } ∧
      n.kind = EffectNotice ∧ n.notice.kind = NoticeAwaitingChildren ∧ n.notice.to = st.s.owner) ∧
  (¬ ChildrenHold st.s t ended.phase → Busy st.s t →
    ∃ ms aa op tail, A = ms ++ [aa, op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧ aa.kind = EffectAwaitAgent ∧
      aa.owe = { (default : Owe) with
        claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        movedBack := true, report := c, reason, groupReports := st.carry } ∧
      OpenRight st.s.issue st.s.owner aa op ∧ EndedTail ended tail) ∧
  (¬ ChildrenHold st.s t ended.phase → ¬ Busy st.s t →
    ∃ ms ot op tail, A = ms ++ [ot, op] ++ tail ∧ (∀ x ∈ ms, MootOf st t step x) ∧ ot.kind = EffectOweTask ∧
      ot.owe = { (default : Owe) with
        claim := step.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
        entry := nextEntry st.s step.role, movedBack := true, report := c, reason, groupReports := st.carry } ∧
      OpenRight st.s.issue st.s.owner ot op ∧ EndedTail ended tail)

/-! ## The statement -/

/-- What `ReturnRule` leaves free of the start, of its open and of the order of what the return adds. `added` is
what the return adds to the effects. The last clause is the exact list: the withdrawal of the place the task leaves
(`LeftAs`), the entry (`EnteredAs`), then the `end_step`, up to its id. It is stated of a return outside a member's
report (`Stepping.group`, under which the group takes the failure and nothing moves) to a place that stands in no
group of joined steps (a return into a group starts each of its active members). -/
def ReturnExact (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (ended : Notice) (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    st.group = none →
    grouped { st.s.tasks.getD ti default with «at» := returnPlace (st.s.tasks.getD ti default) rt } = false →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason ended worked
    let d := (out.s.tasks.getD ti default).«at»
    let added := out.effects.drop st.effects.length
    (∀ i, starts i out = starts i st + one T.id i) ∧
    count (wrongStart (specOf st.s { T with «at» := d } c reason)) out =
      count (wrongStart (specOf st.s { T with «at» := d } c reason)) st ∧
    st.effects <+: out.effects ∧
    OpensRight st.s.issue st.s.owner added ∧
    ∃ M E rest, added = M ++ E ++ rest ∧ LeftAs st T d M ∧ EnteredAs st { T with «at» := d } c reason ended E ∧
      rest.map (fun e => { e with id := 0 }) =
        [{ (default : Effect) with
            kind := EffectEndStep, step := { worked with result := ResultFailed, returnedTo := d } }]

/-- Row 5 and R7, whole. -/
def ReturnWhole (rw : ReturnFn) : Prop := ReturnRule rw ∧ ReturnExact rw

/-- The statement before the exact list (commit d638ec77): `ReturnExact` without its last clause. -/
def ReturnExactR3 (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (ended : Notice) (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    st.group = none →
    grouped { st.s.tasks.getD ti default with «at» := returnPlace (st.s.tasks.getD ti default) rt } = false →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason ended worked
    let d := (out.s.tasks.getD ti default).«at»
    let added := out.effects.drop st.effects.length
    (∀ i, starts i out = starts i st + one T.id i) ∧
    count (wrongStart (specOf st.s { T with «at» := d } c reason)) out =
      count (wrongStart (specOf st.s { T with «at» := d } c reason)) st ∧
    st.effects <+: out.effects ∧
    OpensRight st.s.issue st.s.owner added

/-- Row 5 and R7 as the third re-check read them. -/
def ReturnWholeR3 (rw : ReturnFn) : Prop := ReturnRule rw ∧ ReturnExactR3 rw

/-- The statement the second re-check read (`review-model-sol.md`, "Rule 1 re-check 2"): each owed start followed
by an open of its episode. -/
def ReturnExactR2 (rw : ReturnFn) : Prop :=
  ∀ (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (ended : Notice) (worked : StepRecord),
    ti < st.s.tasks.length → (taskIndex st.s.tasks (st.s.tasks.getD ti default).id).1 = ti →
    implements (st.s.tasks.getD ti default) = true →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (st.s.tasks.getD ti default).line.length < 2 ^ 62 → ImplementsAtSteps (st.s.tasks.getD ti default) →
    Working (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at» →
    (0 < rt → Working (st.s.tasks.getD ti default) rt) →
    st.group = none →
    grouped { st.s.tasks.getD ti default with «at» := returnPlace (st.s.tasks.getD ti default) rt } = false →
    let T := st.s.tasks.getD ti default
    let out := rw st ti rt c reason ended worked
    let d := (out.s.tasks.getD ti default).«at»
    (∀ i, starts i out = starts i st + one T.id i) ∧
    count (wrongStart (specOf st.s { T with «at» := d } c reason)) out =
      count (wrongStart (specOf st.s { T with «at» := d } c reason)) st ∧
    (OpensAfter st.effects → OpensAfter out.effects)

/-- Row 5 and R7 as the second re-check read them. -/
def ReturnWholeR2 (rw : ReturnFn) : Prop := ReturnRule rw ∧ ReturnExactR2 rw

/-! ## The opens of what a return adds -/

/-- `l` is `pre` and more, each `owe_task` and `await_agent` among the more followed at once by its open as doc.go
words it. -/
def OpensPast (issue owner : String) (pre l : List Effect) : Prop :=
  ∃ m, l = pre ++ m ∧ OpensRight issue owner m

theorem opensPast_refl (issue owner : String) (pre : List Effect) : OpensPast issue owner pre pre :=
  ⟨[], (List.append_nil _).symm, fun _ _ he _ => by simp at he⟩

theorem opensPast_append {issue owner : String} {pre l : List Effect} (e : Effect) (h : OpensPast issue owner pre l)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) : OpensPast issue owner pre (l ++ [e]) := by
  obtain ⟨m, rfl, hm⟩ := h
  exact ⟨m ++ [e], List.append_assoc _ _ _, opensRight_append _ _ _ _ hm hk⟩

theorem opensPast_append_open {issue owner : String} {pre l : List Effect} (e o : Effect)
    (h : OpensPast issue owner pre l) (ho : OpenRight issue owner e o) :
    OpensPast issue owner pre (l ++ [e] ++ [o]) := by
  obtain ⟨m, rfl, hm⟩ := h
  exact ⟨m ++ [e] ++ [o], by simp only [List.append_assoc], opensRight_append_open _ _ _ _ _ hm ho⟩

/-- `st` is of issue `issue` and Owner `owner`, and its effects are `pre` and more whose starts are opened as doc.go
says. -/
abbrev OpensSince (issue owner : String) (pre : List Effect) (st : Stepping) : Prop :=
  st.s.issue = issue ∧ st.s.owner = owner ∧ OpensPast issue owner pre st.effects

theorem opensSince_emit {issue owner : String} {pre : List Effect} (st : Stepping) (e : Effect)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (emit st e).2 :=
  ⟨h.1, h.2.1, opensPast_append _ h.2.2 hk⟩

theorem opensSince_owe {issue owner : String} {pre : List Effect} (st : Stepping) (o : Owe)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (owe st EffectOweTask o) := by
  obtain ⟨rfl, rfl, hr⟩ := h
  exact ⟨rfl, rfl, opensPast_append_open _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩,
      fun hk => absurd hk (show EffectOweTask ≠ EffectAwaitAgent by decide)⟩⟩

theorem opensSince_tellEnded {issue owner : String} {pre : List Effect} (st : Stepping) (n : Notice)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (tellEnded st n) := by
  unfold tellEnded
  split
  · exact opensSince_emit _ _ (by simp [EffectNotice, EffectOweTask, EffectAwaitAgent]) h
  · exact h

theorem opensSince_mootOwed {issue owner : String} {pre : List Effect} (st : Stepping) (m : Owed → Bool)
    (by_ : Core.Withdrawal) (h : OpensSince issue owner pre st) : OpensSince issue owner pre (mootOwed st m by_) := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => OpensSince issue owner pre q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact opensSince_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq)

theorem opensSince_mootAgentTask {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (by_ : Core.Withdrawal) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (mootAgentTask st task by_) := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensSince issue owner pre q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensSince issue owner pre (removeAgentWait (emit q.1 _).2 q.2)
      exact opensSince_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensSince_mootAgentWaits {issue owner : String} {pre : List Effect} (st : Stepping)
    (of : AgentWaiter → Bool) (by_ : Core.Withdrawal) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (mootAgentWaits st of by_) := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensSince issue owner pre q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensSince issue owner pre (removeAgentWait (emit q.1 _).2 q.2)
      exact opensSince_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensSince_mootAgentMember {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (place : Int64) (by_ : Core.Withdrawal) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (mootAgentMember st task place by_) :=
  opensSince_mootAgentWaits st _ by_ h

theorem opensSince_waitAgent {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (start : Owe) (since : Core.Time) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (waitAgent st t step start since) := by
  have h1 := opensSince_mootAgentTask st t.id Core.EntrySuperseded h
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize mootAgentTask st t.id Core.EntrySuperseded = q at h1 ⊢
  obtain ⟨rfl, rfl, hr⟩ := h1
  exact ⟨rfl, rfl, opensPast_append_open _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩⟩

theorem opensSince_waitMember {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (place : Int64)
    (step : LineStep) (start : Owe) (since : Core.Time) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (waitMember st t place step start since) := by
  have h1 := opensSince_mootAgentMember st t.id place Core.EntrySuperseded h
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize mootAgentMember st t.id place Core.EntrySuperseded = q at h1 ⊢
  obtain ⟨rfl, rfl, hr⟩ := h1
  exact ⟨rfl, rfl, opensPast_append_open _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩⟩

theorem opensSince_forget {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (forgetRunningAgent st task) := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split <;> exact h

theorem opensSince_clearSignOff {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (clearSignOff st t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq st t
  rw [hr]
  exact h

theorem opensSince_remember {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  split <;> exact h

theorem opensSince_rememberHeld {issue owner : String} {pre : List Effect} (st : Stepping) (task : String)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact opensSince_remember _ _ _ _ h

theorem opensSince_ite {issue owner : String} {pre : List Effect} {c : Prop} [Decidable c] {a b : Stepping}
    (ha : OpensSince issue owner pre a) (hb : OpensSince issue owner pre b) :
    OpensSince issue owner pre (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- `opens_in` (`Rows/OpenSpec.lean`) for `OpensSince`. -/
macro "opens_since" : tactic =>
  `(tactic| repeat' (first
    | with_reducible assumption
    | with_reducible refine opensSince_ite ?_ ?_
    | with_reducible refine opensSince_emit _ _ (by simp [EffectNotice, EffectMoot, EffectTakeMerge,
        EffectTellCloseHolds, EffectAwaitChildren, EffectOweTask, EffectAwaitAgent]) ?_
    | with_reducible refine opensSince_tellEnded _ _ ?_
    | with_reducible refine opensSince_owe _ _ ?_
    | with_reducible refine opensSince_mootOwed _ _ _ ?_
    | with_reducible refine opensSince_mootAgentTask _ _ _ ?_
    | with_reducible refine opensSince_mootAgentMember _ _ _ _ ?_
    | with_reducible refine opensSince_waitAgent _ _ _ _ _ ?_
    | with_reducible refine opensSince_waitMember _ _ _ _ _ _ ?_
    | with_reducible refine opensSince_forget _ _ ?_
    | with_reducible refine opensSince_remember _ _ _ _ ?_
    | with_reducible refine opensSince_rememberHeld _ _ ?_
    | dsimp only))

theorem opensSince_takeMerge {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (takeMerge st t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since

theorem opensSince_awaitChildren {issue owner : String} {pre : List Effect} (st : Stepping) (ti : Nat) (t : Task)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (awaitChildren st ti t mb c reason ended) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since

theorem opensSince_holdRetro {issue owner : String} {pre : List Effect} (st : Stepping) (ti : Nat) (t : Task)
    (hold : RetroHold) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (holdRetro st ti t hold ended) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since

theorem opensSince_holdsStart {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (holdsStart st t mb c reason ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact h
    | exact opensSince_holdRetro _ _ _ _ _ h
    | exact opensSince_awaitChildren _ _ _ _ _ _ _ h

theorem opensSince_enterReady {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (step : LineStep)
    (claim : String) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool)
    (failed : FailedInput) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (enterReady st t step claim mb c reason ended fromAgent failed) := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since
  all_goals
    refine opensSince_takeMerge _ _ _ _ _ ?_
    opens_since

theorem opensSince_enterMember {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (p : Int64)
    (mb : Bool) (c : Handoff) (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput)
    (h : OpensSince issue owner pre st) : OpensSince issue owner pre (enterMember st t p mb c reason told fa fd) := by
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_since
  all_goals
    refine opensSince_enterReady _ _ _ _ _ _ _ _ _ _ ?_
    opens_since

theorem opensSince_enterMembers {issue owner : String} {pre : List Effect} (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), OpensSince issue owner pre st →
      OpensSince issue owner pre (enterMembers st t mb c reason ps told)
  | [], _, _, h => h
  | p :: ps, st, told, h => by
    simp only [enterMembers]
    exact opensSince_enterMembers t mb c reason ps _ default
      (opensSince_enterMember st t p mb c reason told false default h)

private theorem opensSince_endGroupEntryRuns {issue owner : String} {pre : List Effect} (st : Stepping)
    (t : Task) (last : Int64) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (endGroupEntryRuns st t last) := by
  have walk : ∀ (rs : List OpenRun) (x : Stepping), OpensSince issue owner pre x →
      OpensSince issue owner pre (rs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact fun _ hx => hx
    | cons r rs ih =>
      intro x hx
      apply ih
      unfold endUnnamedGroupRun
      split
      · exact hx
      · unfold endRunStopped
        dsimp only
        refine opensSince_emit _ _ (by simp [EffectEndStep, EffectOweTask, EffectAwaitAgent]) ?_
        split
        · exact opensSince_mootOwed _ _ _ hx
        · exact hx
  exact walk _ st h

theorem opensSince_enterGroup {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (enterGroup st t mb c reason ended) := by
  unfold enterGroup
  dsimp only
  exact opensSince_enterMembers _ mb c reason _ _ _
    (opensSince_mootAgentTask _ _ _ (opensSince_endGroupEntryRuns st t _ h))

/-- Entering a task keeps the issue, its Owner and the effects before it, and opens each start it adds as doc.go
words it. -/
theorem opensSince_enter {issue owner : String} {pre : List Effect} (st : Stepping) (t : Task) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (h : OpensSince issue owner pre st) :
    OpensSince issue owner pre (enter st t mb c reason ended) := by
  have h1 := opensSince_holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
    (opensSince_clearSignOff _ _ (opensSince_forget _ _ h))
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  opens_since
  all_goals first
    | ((with_reducible refine opensSince_enterGroup _ _ _ _ _ _ ?_); opens_since)
    | ((with_reducible refine opensSince_enterReady _ _ _ _ _ _ _ _ _ _ ?_); opens_since)

/-- info: 'Workflow.Rows.ReturnRule.opensSince_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opensSince_enter

/-! ## The entry, by its cause -/

/-- Entering `u`, written at its index, where it stands in no group, adds what `EnteredAs` says. -/
theorem entered_exact (st : Stepping) (u : Task) (c : Handoff) (reason : String) (ended : Notice) (k : Nat)
    (hkk : (taskIndex st.s.tasks u.id).1 = k) (hkl : k < st.s.tasks.length) (hget : st.s.tasks.getD k default = u)
    (hG : grouped u = false)
    (ha : (stepAt u u.«at»).1.phase ≠ Accepting) (hr : (stepAt u u.«at»).1.phase ≠ Retro)
    (hm : (stepAt u u.«at»).1.phase ≠ Merging) :
    ∃ A, (enter st u true c reason ended).effects = st.effects ++ A ∧ EnteredAs st u c reason ended A := by
  obtain ⟨-, -, -, -, hC, hB, hR⟩ := enter_exact st u c reason ended k hkk hkl hget hG ha hr hm
  by_cases hc : ChildrenHold st.s u ended.phase
  · obtain ⟨-, -, -, -, -, -, aw, n, he, h1, h2, -, h3, h4, h5⟩ := hC hc
    exact ⟨[aw, n], he, fun _ => ⟨aw, n, rfl, h1, h2, h3, h4, h5⟩, fun hn => absurd hc hn, fun hn => absurd hc hn⟩
  · by_cases hb : Busy st.s u
    · obtain ⟨-, ms, aa, op, tail, -, he, hms, h1, h2, h3, h4, -⟩ := hB hc hb
      exact ⟨ms ++ [aa, op] ++ tail, by rw [he]; simp, fun hn => absurd hn hc,
        fun _ _ => ⟨ms, aa, op, tail, rfl, hms, h1, h2, h3, h4⟩, fun _ hn => absurd hb hn⟩
    · obtain ⟨-, ms, ot, op, tail, he, hms, h1, h2, h3, h4, -⟩ := hR hc hb
      exact ⟨ms ++ [ot, op] ++ tail, by rw [he]; simp, fun hn => absurd hn hc, fun _ hn => absurd hn hb,
        fun _ _ => ⟨ms, ot, op, tail, rfl, hms, h1, h2, h3, h4⟩⟩

theorem mootOf_put (st : Stepping) (k : Nat) (u t : Task) (step : LineStep) (x : Effect) (hid : u.id = t.id)
    (hat : u.«at» = t.«at») : MootOf { st with s.tasks := putTask st.s.tasks k u } u step x ↔ MootOf st t step x := by
  unfold MootOf
  rw [hid, hat]

/-- Writing `u` back at its own index, with `t`'s id, line and place, changes no cause of the entry. -/
theorem enteredAs_put (st : Stepping) (k : Nat) (u t : Task) (c : Handoff) (reason : String) (ended : Notice)
    (A : List Effect) (hX : (st.s.tasks.getD k default).id = u.id) (hid : u.id = t.id)
    (hl : u.line = t.line) (hat : u.«at» = t.«at»)
    (h : EnteredAs { st with s.tasks := putTask st.s.tasks k u } u c reason ended A) :
    EnteredAs st t c reason ended A := by
  have hs : stepAt u u.«at» = stepAt t t.«at» := by rw [hat, stepAt_congr hl]
  have hCH : ChildrenHold { st.s with tasks := putTask st.s.tasks k u } u ended.phase ↔
      ChildrenHold st.s t ended.phase := by
    unfold ChildrenHold
    rw [hs]
    simp [putTask]
  have hB : Busy { st.s with tasks := putTask st.s.tasks k u } u ↔ Busy st.s t := by
    rw [EnterExact.busy_put st.s k u hX]
    unfold Busy
    rw [hid, hs]
  unfold EnteredAs at h ⊢
  simp only [mootOf_put st k u t _ _ hid hat] at h
  dsimp only at h ⊢
  rw [hCH, hB, hs, hid, hat] at h
  exact h

/-! ## The place a return leaves -/

/-- The entry's causes read on a stepping that owes less, the same but for `owed` and `lastEffect`, are its causes on
the stepping before: no cause reads `owed` but the withdrawals, which only name tasks owed. The start carries the
stepping's group reports (`Stepping.carry`), which the two share. -/
theorem enteredAs_owed_sub {X Y : Stepping} {t : Task} {c : Handoff} {reason : String} {ended : Notice}
    {A : List Effect} {ow : List Owed} {L : Core.EffectID} (hS : Y.s = { X.s with owed := ow, lastEffect := L })
    (hcy : Y.carry = X.carry) (hsub : ∀ o ∈ ow, o ∈ X.s.owed) (h : EnteredAs Y t c reason ended A) :
    EnteredAs X t c reason ended A := by
  unfold EnteredAs at h ⊢
  obtain ⟨hC, hB, hR⟩ := h
  rw [hS, hcy] at hC hB hR
  refine ⟨fun hc => hC hc, fun hc hb => ?_, fun hc hb => ?_⟩
  · obtain ⟨ms, aa, op, tail, h1, h2, h3, h4, h5, h6⟩ := hB hc hb
    exact ⟨ms, aa, op, tail, h1, fun x hx => mootOf_owed_sub hS hsub (h2 x hx), h3, h4, h5, h6⟩
  · obtain ⟨ms, ot, op, tail, h1, h2, h3, h4, h5, h6⟩ := hR hc hb
    exact ⟨ms, ot, op, tail, h1, fun x hx => mootOf_owed_sub hS hsub (h2 x hx), h3, h4, h5, h6⟩

/-! ## The theorem -/

theorem return_exact : ReturnExact returnWork := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt hg hG
  simp only []
  generalize hTdef : st.s.tasks.getD ti default = T at himp hok hN hsteps hw hwrt hfirst hG
  obtain ⟨hspec, hne⟩ := returnPlace_spec T rt hok hN
  have heq := returnWork_eq st ti rt c reason ended worked hg
    (returnAttested_implements c (by rw [hTdef]; exact himp)) (by rw [hTdef]; exact hne)
  rw [hTdef] at heq
  let P := returnPlace T rt
  obtain ⟨ow, M, hL, hsub, -, hM⟩ := leftFrom_shape st T P
  have heq' : returnWork st ti rt c reason ended worked =
      tailOf (leftFrom st T P) ti { T with wait := "", «at» := P, pass := T.pass + 1 } c reason ended
        { worked with result := ResultFailed, returnedTo := P } := heq
  rw [hL] at heq'
  let L : Stepping := leftShape st ow M
  have hLs : L.s = { st.s with owed := ow, lastEffect := st.s.lastEffect + Int64.ofNat M.length } := rfl
  let T2 : Task := { T with wait := "", «at» := P, pass := T.pass + 1 }
  let w : StepRecord := { worked with result := ResultFailed, returnedTo := P }
  let st1 : Stepping := { L with s.tasks := putTask L.s.tasks ti T2 }
  let E := enter st1 T2 true c reason ended
  let endE : Effect := { (default : Effect) with kind := EffectEndStep, step := w }
  have hG2 : grouped T2 = false := by
    rw [grouped_congr (u := T2) (t := { T with «at» := P }) rfl rfl]; exact hG
  have hout : returnWork st ti rt c reason ended worked = (emit E endE).2 := by
    change returnWork st ti rt c reason ended worked = tailOf L ti T2 c reason ended w at heq'
    simpa only [tailOf, hG2, Bool.and_false, Bool.false_eq_true, ↓reduceIte] using heq'
  rw [hout]
  have hwd : Working T P := working_dest T rt P hsteps hN hw hwrt hspec
  have hs : stepAt T2 T2.«at» = stepAt T P := rfl
  -- the task entered is the one written at its index
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
    ids_put (by show (st.s.tasks.getD ti default).id = _; rw [hTdef])
  have hidx : (taskIndex st1.s.tasks T2.id).1 = ti := by rw [taskIndex_of_ids _ hids]; exact hfirst
  have hget : st1.s.tasks.getD ti default = T2 := by
    show (putTask st.s.tasks ti T2).getD ti default = T2
    simp [putTask, List.getD_eq_getElem?_getD, hti]
  have hk : key T2 = key (st1.s.tasks.getD (taskIndex st1.s.tasks T2.id).1 default) := by rw [hidx, hget]
  have ha : (stepAt T2 T2.«at»).1.phase ≠ Accepting := by rw [hs]; exact hwd.1
  have hr : (stepAt T2 T2.«at»).1.phase ≠ Retro := by rw [hs]; exact hwd.2.1
  have hm : (stepAt T2 T2.«at»).1.phase ≠ Merging := by rw [hs]; exact hwd.2.2
  -- the destination the output names
  have hframe := enter_frame st1 T2 true c reason ended hk
  rw [hidx] at hframe
  have hd : ((emit E endE).2.s.tasks.getD ti default).«at» = P := by
    have := hframe.key_eq ti
    rw [hget] at this
    simp only [key, Prod.mk.injEq] at this
    rw [emit_tasks]
    exact this.2.1
  rw [hd]
  have hspecEq : specOf st.s { T with «at» := P } c reason = specOf st1.s T2 c reason := rfl
  rw [hspecEq]
  have hendStart : ∀ i, isStart i { endE with id := E.s.lastEffect + 1 } = false := fun i => by
    simp [isStart, endE, EffectEndStep, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren]
  have hMk : ∀ x ∈ M, x.kind = EffectMoot := fun x hx => by
    obtain ⟨o, -, -, -, hx'⟩ := hM.2 x hx
    rw [hx']
  have hcountL : ∀ p : Effect → Bool, (∀ e : Effect, e.kind = EffectMoot → p e = false) →
      count p st1 = count p st := fun p hp => by
    show (st.effects ++ M).countP p = st.effects.countP p
    rw [List.countP_append, (List.countP_eq_zero (l := M)).2 fun x hx => by rw [hp x (hMk x hx)]; decide,
      Nat.add_zero]
  have hS0 : OpensSince st.s.issue st.s.owner st.effects st1 :=
    ⟨rfl, rfl, ⟨M, rfl, fun k e he hk' => by
      exfalso
      have hmem : e ∈ M := List.mem_of_getElem? he
      rw [hMk e hmem] at hk'
      rcases hk' with hk' | hk' <;> simp [EffectMoot, EffectOweTask, EffectAwaitAgent] at hk'⟩⟩
  have hSE : OpensSince st.s.issue st.s.owner st.effects E := opensSince_enter st1 T2 true c reason ended hS0
  have hSO : OpensSince st.s.issue st.s.owner st.effects (emit E endE).2 :=
    opensSince_emit E endE (by simp [endE, EffectEndStep, EffectOweTask, EffectAwaitAgent]) hSE
  obtain ⟨-, -, mO, hmO, hrO⟩ := hSO
  refine ⟨fun i => ?_, ?_, ⟨mO, hmO.symm⟩, by rw [hmO, List.drop_left]; exact hrO, ?_⟩
  · -- exactly one start of the task, none of another
    have h1 := starts_enter_exact i st1 T2 true c reason ended hk hG2 ha hr hm
    show count (isStart i) (emit E endE).2 = count (isStart i) st + one T.id i
    rw [count_emit, hendStart, ← hcountL _ (moot_not_start i)]
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact h1
  · -- the start carries the spec
    have h1 := wrong_enter st1 T2 c reason ended hk hG2 ha hr hm
    rw [count_emit, ← hcountL _ (moot_not_wrong _)]
    have hw' : wrongStart (specOf st1.s T2 c reason) { endE with id := E.s.lastEffect + 1 } = false := by
      simp [wrongStart, hendStart]
    rw [hw']
    simp only [Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
    exact h1
  · -- the exact list, in doc.go's order
    have hkl : ti < st1.s.tasks.length := by simp [st1, L, putTask, hti]
    obtain ⟨A, hA, hEA⟩ := entered_exact st1 T2 c reason ended ti hidx hkl hget hG2 ha hr hm
    have hEA' := enteredAs_put L ti T2 { T with «at» := P } c reason ended A
      (by show (st.s.tasks.getD ti default).id = _; rw [hTdef]) rfl rfl rfl hEA
    have hEA'' := enteredAs_owed_sub (X := st) (Y := L) hLs rfl hsub hEA'
    refine ⟨M, A, [{ endE with id := E.s.lastEffect + 1 }], ?_, hM, hEA'', rfl⟩
    show (E.effects ++ [{ endE with id := E.s.lastEffect + 1 }]).drop st.effects.length = _
    rw [hA]
    show (st.effects ++ M ++ A ++ [_]).drop st.effects.length = _
    simp only [List.append_assoc]
    exact List.drop_left

theorem return_whole : ReturnWhole returnWork := ⟨return_rule, return_exact⟩

/-- info: 'Workflow.Rows.ReturnRule.return_whole' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_whole

/-! ## The earlier statements follow -/

/-- `ReturnExact` implies the statement before its exact list. -/
theorem returnExact_r3 {rw : ReturnFn} (h : ReturnExact rw) : ReturnExactR3 rw := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt hg hG
  have h' := h st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt hg hG
  exact ⟨h'.1, h'.2.1, h'.2.2.1, h'.2.2.2.1⟩

/-- info: 'Workflow.Rows.ReturnRule.returnExact_r3' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnExact_r3

/-- Every start of `l` opened by an open of its episode, and each one `m` adds opened as doc.go words it: every start
of `l ++ m` is opened by an open of its episode. -/
theorem opensAfter_append_right {issue owner : String} {l m : List Effect} (hl : OpensAfter l)
    (hm : OpensRight issue owner m) : OpensAfter (l ++ m) := by
  intro k e he hk
  by_cases hlt : k < l.length
  · rw [List.getElem?_append_left hlt] at he
    obtain ⟨o, ho, h1, h2⟩ := hl k e he hk
    obtain ⟨hlt', -⟩ := List.getElem?_eq_some_iff.1 ho
    exact ⟨o, by rw [List.getElem?_append_left hlt']; exact ho, h1, h2⟩
  · obtain ⟨n, rfl⟩ : ∃ n, k = l.length + n := ⟨k - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at he
    obtain ⟨o, ho, hr⟩ := hm n e he hk
    refine ⟨o, ?_, hr.1, hr.2.1⟩
    rw [show l.length + n + 1 = l.length + (n + 1) by omega, List.getElem?_append_right (by omega),
      Nat.add_sub_cancel_left]
    exact ho

/-- The statement before the exact list implies the statement the second re-check read. -/
theorem returnExactR3_r2 {rw : ReturnFn} (h : ReturnExactR3 rw) : ReturnExactR2 rw := by
  intro st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt hg hG
  have h' := h st ti rt c reason ended worked hti hfirst himp hok hN hsteps hw hwrt hg hG
  simp only [] at h' ⊢
  generalize rw st ti rt c reason ended worked = out at h' ⊢
  obtain ⟨hs, hwr, ⟨m, hm⟩, ho⟩ := h'
  have hdrop : out.effects.drop st.effects.length = m := by rw [← hm, List.drop_left]
  rw [hdrop] at ho
  exact ⟨hs, hwr, fun hA => by rw [← hm]; exact opensAfter_append_right hA ho⟩

/-- info: 'Workflow.Rows.ReturnRule.returnExactR3_r2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnExactR3_r2

/-- `ReturnExact` implies the statement the second re-check read. -/
theorem returnExact_r2 {rw : ReturnFn} (h : ReturnExact rw) : ReturnExactR2 rw := returnExactR3_r2 (returnExact_r3 h)

/-- info: 'Workflow.Rows.ReturnRule.returnExact_r2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnExact_r2

end Workflow.Rows.ReturnRule
