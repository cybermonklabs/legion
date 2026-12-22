import Cores.Workflow.Rows.StartsExact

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
      issue ++ "/" ++ task ++ "/" ++ toString place ++ "/" ++ role ++ "/" ++ toString entry := rfl

theorem agentWaitSubject_doc (issue : String) (w : AgentWaiter) :
    agentWaitSubject issue w = issue ++ "/" ++ w.task ++ "/" ++ toString w.place ++ "/" ++ w.role ++ "/agent-wait" :=
  rfl

/-! ## Lists of effects -/

theorem opensRight_append (issue owner : String) (l : List Effect) (e : Effect) (h : OpensRight issue owner l)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) : OpensRight issue owner (l ++ [e]) := by
  intro k x hx hkx
  by_cases hlt : k < l.length
  · rw [List.getElem?_append_left hlt] at hx
    obtain ⟨o, ho, hr⟩ := h k x hx hkx
    obtain ⟨hlt', -⟩ := List.getElem?_eq_some_iff.1 ho
    exact ⟨o, by rw [List.getElem?_append_left hlt']; exact ho, hr⟩
  · obtain ⟨n, rfl⟩ : ∃ n, k = l.length + n := ⟨k - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at hx
    rcases n with _ | n
    · obtain rfl := Option.some.inj hx
      exact absurd hkx hk
    · simp at hx

theorem opensRight_append_open (issue owner : String) (l : List Effect) (e o : Effect) (h : OpensRight issue owner l)
    (ho : OpenRight issue owner e o) : OpensRight issue owner (l ++ [e] ++ [o]) := by
  rw [List.append_assoc, List.singleton_append]
  intro k x hx hkx
  by_cases hlt : k < l.length
  · rw [List.getElem?_append_left hlt] at hx
    obtain ⟨o', ho', hr⟩ := h k x hx hkx
    obtain ⟨hlt', -⟩ := List.getElem?_eq_some_iff.1 ho'
    exact ⟨o', by rw [List.getElem?_append_left hlt']; exact ho', hr⟩
  · obtain ⟨n, rfl⟩ : ∃ n, k = l.length + n := ⟨k - l.length, by omega⟩
    rw [List.getElem?_append_right (by omega), Nat.add_sub_cancel_left] at hx
    rcases n with _ | _ | n
    · obtain rfl := Option.some.inj hx
      refine ⟨o, ?_, ho⟩
      rw [List.getElem?_append_right (by omega), show l.length + 0 + 1 - l.length = 1 by omega]
      rfl
    · simp only [Nat.zero_add, List.getElem?_cons_succ, List.getElem?_cons_zero, Option.some.injEq] at hx
      subst hx
      rw [ho.1] at hkx
      simp [EffectOpen, EffectOweTask, EffectAwaitAgent] at hkx
    · simp at hx

/-- What `OpenRight` reads of an owe or held start and of its open. -/
theorem openRight_congr {issue owner : String} {e e' o o' : Effect} (h : OpenRight issue owner e o)
    (he : e'.id = e.id ∧ e'.kind = e.kind ∧ e'.owe.task = e.owe.task ∧ e'.owe.place = e.owe.place ∧
      e'.owe.role = e.owe.role ∧ e'.owe.entry = e.owe.entry)
    (ho : o'.kind = o.kind ∧ o'.«open» = o.«open») : OpenRight issue owner e' o' := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := h
  obtain ⟨i1, i2, i3, i4, i5, i6⟩ := he
  obtain ⟨j1, j2⟩ := ho
  refine ⟨j1 ▸ h1, by rw [j2, i1]; exact h2, by rw [j2]; exact h3, by rw [j2]; exact h4, fun hk => ?_, fun hk => ?_⟩
  · rw [j2, i3, i4, i5, i6]
    exact h5 (i2 ▸ hk)
  · rw [j2, i3, i4, i5]
    exact h6 (i2 ▸ hk)

theorem opensRight_set (issue owner : String) (l : List Effect) (a : Nat) (x : Effect) (h : OpensRight issue owner l)
    (hx : ∀ y, l[a]? = some y → x.id = y.id ∧ x.kind = y.kind ∧ x.«open» = y.«open» ∧ x.owe.task = y.owe.task ∧
      x.owe.place = y.owe.place ∧ x.owe.role = y.owe.role ∧ x.owe.entry = y.owe.entry) :
    OpensRight issue owner (l.set a x) := by
  intro k e he hke
  rw [List.getElem?_set] at he
  by_cases hka : a = k
  · subst hka
    rw [ite_eq_left rfl] at he
    split at he
    · rename_i hlt
      obtain rfl := Option.some.inj he
      obtain ⟨i1, i2, -, i4, i5, i6, i7⟩ := hx l[a] (List.getElem?_eq_getElem hlt)
      obtain ⟨o, ho, hr⟩ := h a l[a] (List.getElem?_eq_getElem hlt) (by rw [← i2]; exact hke)
      refine ⟨o, ?_, openRight_congr hr ⟨i1, i2, i4, i5, i6, i7⟩ ⟨rfl, rfl⟩⟩
      rw [List.getElem?_set, ite_eq_right (by omega)]
      exact ho
    · cases he
  · rw [ite_eq_right hka] at he
    obtain ⟨o, ho, hr⟩ := h k e he hke
    by_cases hka1 : a = k + 1
    · subst hka1
      obtain ⟨-, hkind, hop, -⟩ := hx o ho
      refine ⟨x, ?_, openRight_congr hr ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩ ⟨hkind, hop⟩⟩
      rw [List.getElem?_set, ite_eq_left rfl, ite_eq_left (List.getElem?_eq_some_iff.1 ho).1]
    · exact ⟨o, by rw [List.getElem?_set, ite_eq_right hka1]; exact ho, hr⟩

/-- Writing why the last start of a task failed changes neither the id, the kind, the open nor the task, place,
role and entry of an effect, so it keeps `OpensRight`. -/
theorem opensRight_oweFailedFrom (issue owner : String) (l : List Effect) (fr : Nat) (id : String) {place : Int64}
    (why : FailedInput) (h : OpensRight issue owner l) : OpensRight issue owner (oweFailedFrom l fr id place why) := by
  unfold oweFailedFrom
  simp only [Id.run_bind]
  split
  · exact h
  · refine opensRight_set _ _ _ _ _ h ?_
    intro y hy
    rw [List.getD_eq_getElem?_getD, hy]
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- info: 'Workflow.Rows.opensRight_oweFailedFrom' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opensRight_oweFailedFrom

theorem opensRight_emit (issue owner : String) (st : Stepping) (e : Effect)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) (h : OpensRight issue owner st.effects) :
    OpensRight issue owner (emit st e).2.effects :=
  opensRight_append _ _ _ _ h hk

/-- info: 'Workflow.Rows.opensRight_emit' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms opensRight_emit

/-! ## Through `enter` -/

/-- `st` is of issue `issue` and Owner `owner`, and its effects open each owed or held start as doc.go says. Each
function `enter` calls keeps the issue and the Owner, so the opens it emits name them. -/
abbrev OpensIn (issue owner : String) (st : Stepping) : Prop :=
  st.s.issue = issue ∧ st.s.owner = owner ∧ OpensRight issue owner st.effects

theorem opensIn_emit {issue owner : String} (st : Stepping) (e : Effect)
    (hk : ¬(e.kind = EffectOweTask ∨ e.kind = EffectAwaitAgent)) (h : OpensIn issue owner st) :
    OpensIn issue owner (emit st e).2 :=
  ⟨h.1, h.2.1, opensRight_append _ _ _ _ h.2.2 hk⟩

theorem opensIn_owe {issue owner : String} (st : Stepping) (o : Owe) (h : OpensIn issue owner st) :
    OpensIn issue owner (owe st EffectOweTask o) := by
  obtain ⟨rfl, rfl, hr⟩ := h
  exact ⟨rfl, rfl, opensRight_append_open _ _ _ _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun _ => ⟨rfl, rfl, rfl⟩,
      fun hk => absurd hk (show EffectOweTask ≠ EffectAwaitAgent by decide)⟩⟩

theorem opensIn_tellEnded {issue owner : String} (st : Stepping) (n : Notice) (h : OpensIn issue owner st) :
    OpensIn issue owner (tellEnded st n) := by
  unfold tellEnded
  split
  · exact opensIn_emit _ _ (by simp [EffectNotice, EffectOweTask, EffectAwaitAgent]) h
  · exact h

theorem opensIn_mootOwed {issue owner : String} (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal)
    (h : OpensIn issue owner st) : OpensIn issue owner (mootOwed st m by_) := by
  unfold mootOwed
  simp only [Id.run_bind]
  split
  all_goals
    exact forIn_inv (β := Stepping × List Owed) _ _ _ (fun q => OpensIn issue owner q.1) h
      (fun o q hq => by
        split
        · exact hq
        · exact opensIn_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq)

theorem opensIn_mootAgentTask {issue owner : String} (st : Stepping) (task : String) (by_ : Core.Withdrawal)
    (h : OpensIn issue owner st) : OpensIn issue owner (mootAgentTask st task by_) := by
  unfold mootAgentTask
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensIn issue owner q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensIn issue owner (removeAgentWait (emit q.1 _).2 q.2)
      exact opensIn_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensIn_mootAgentWaits {issue owner : String} (st : Stepping) (of : AgentWaiter → Bool)
    (by_ : Core.Withdrawal) (h : OpensIn issue owner st) : OpensIn issue owner (mootAgentWaits st of by_) := by
  unfold mootAgentWaits
  simp only [Id.run_bind, Id.run_pure]
  refine forIn_inv (β := Stepping × Nat) _ _ _ (fun q => OpensIn issue owner q.1) h ?_
  intro _ q hq
  split
  · exact hq
  · split
    · exact hq
    · show OpensIn issue owner (removeAgentWait (emit q.1 _).2 q.2)
      exact opensIn_emit _ _ (by simp [EffectMoot, EffectOweTask, EffectAwaitAgent]) hq

theorem opensIn_mootAgentMember {issue owner : String} (st : Stepping) (task : String) (place : Int64)
    (by_ : Core.Withdrawal) (h : OpensIn issue owner st) : OpensIn issue owner (mootAgentMember st task place by_) :=
  opensIn_mootAgentWaits st _ by_ h

theorem opensIn_waitAgent {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (h : OpensIn issue owner st) : OpensIn issue owner (waitAgent st t step start since) := by
  have h1 := opensIn_mootAgentTask st t.id Core.EntrySuperseded h
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize mootAgentTask st t.id Core.EntrySuperseded = q at h1 ⊢
  obtain ⟨rfl, rfl, hr⟩ := h1
  exact ⟨rfl, rfl, opensRight_append_open _ _ _ _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩⟩

theorem opensIn_waitMember {issue owner : String} (st : Stepping) (t : Task) (place : Int64) (step : LineStep)
    (start : Owe) (since : Core.Time) (h : OpensIn issue owner st) :
    OpensIn issue owner (waitMember st t place step start since) := by
  have h1 := opensIn_mootAgentMember st t.id place Core.EntrySuperseded h
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize mootAgentMember st t.id place Core.EntrySuperseded = q at h1 ⊢
  obtain ⟨rfl, rfl, hr⟩ := h1
  exact ⟨rfl, rfl, opensRight_append_open _ _ _ _ _ hr
    ⟨rfl, rfl, rfl, rfl, fun hk => absurd hk (show EffectAwaitAgent ≠ EffectOweTask by decide),
      fun _ => ⟨rfl, rfl, rfl⟩⟩⟩

theorem opensIn_forget {issue owner : String} (st : Stepping) (task : String) (h : OpensIn issue owner st) :
    OpensIn issue owner (forgetRunningAgent st task) := by
  unfold forgetRunningAgent
  split
  · exact h
  · dsimp only
    split <;> exact h

theorem opensIn_clearSignOff {issue owner : String} (st : Stepping) (t : Task) (h : OpensIn issue owner st) :
    OpensIn issue owner (clearSignOff st t) := by
  obtain ⟨rows, hr⟩ := clearSignOff_eq st t
  rw [hr]
  exact h

theorem opensIn_remember {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (h : OpensIn issue owner st) : OpensIn issue owner (rememberRunningAgent st t step claim) := by
  unfold rememberRunningAgent
  split <;> exact h

theorem opensIn_rememberHeld {issue owner : String} (st : Stepping) (task : String) (h : OpensIn issue owner st) :
    OpensIn issue owner (rememberHeldRetroAgent st task) := by
  unfold rememberHeldRetroAgent
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first | exact h | exact opensIn_remember _ _ _ _ h

theorem opensIn_ite {issue owner : String} {c : Prop} [Decidable c] {a b : Stepping} (ha : OpensIn issue owner a)
    (hb : OpensIn issue owner b) : OpensIn issue owner (if c then a else b) := by
  split
  · exact ha
  · exact hb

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
    | with_reducible refine opensIn_mootAgentMember _ _ _ _ ?_
    | with_reducible refine opensIn_waitAgent _ _ _ _ _ ?_
    | with_reducible refine opensIn_waitMember _ _ _ _ _ _ ?_
    | with_reducible refine opensIn_remember _ _ _ _ ?_
    | with_reducible refine opensIn_rememberHeld _ _ ?_
    | dsimp only))

theorem opensIn_takeMerge {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (takeMerge st t step claim ended) := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_in
  exact opensIn_forget _ _ h

theorem opensIn_awaitChildren {issue owner : String} (st : Stepping) (ti : Nat) (t : Task) (mb : Bool)
    (c : Handoff) (reason : String) (ended : Notice) (h : OpensIn issue owner st) :
    OpensIn issue owner (awaitChildren st ti t mb c reason ended) := by
  unfold awaitChildren
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_in

theorem opensIn_holdRetro {issue owner : String} (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (holdRetro st ti t hold ended) := by
  unfold holdRetro
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_in

theorem opensIn_holdsStart {issue owner : String} (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h : OpensIn issue owner st) :
    OpensIn issue owner (holdsStart st t mb c reason ended).2 := by
  unfold holdsStart
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  repeat' split
  all_goals first
    | exact h
    | exact opensIn_holdRetro _ _ _ _ _ h
    | exact opensIn_awaitChildren _ _ _ _ _ _ _ h

theorem opensIn_enterReady {issue owner : String} (st : Stepping) (t : Task) (step : LineStep) (claim : String)
    (mb : Bool) (c : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput)
    (h : OpensIn issue owner st) :
    OpensIn issue owner (enterReady st t step claim mb c reason ended fromAgent failed) := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_in
  all_goals
    refine opensIn_takeMerge _ _ _ _ _ ?_
    opens_in

theorem opensIn_enterMember {issue owner : String} (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff)
    (reason : String) (told : Notice) (fa : Bool) (fd : FailedInput) (h : OpensIn issue owner st) :
    OpensIn issue owner (enterMember st t p mb c reason told fa fd) := by
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  opens_in
  · let q := mootOwed (mootAgentMember st t.id p Core.EntrySuperseded)
      (fun o => o.task == t.id && o.place == p) Core.EntrySuperseded
    change OpensIn issue owner (clearSignOff q (memberView t p))
    exact opensIn_clearSignOff q _ (opensIn_mootOwed _ _ _
      (opensIn_mootAgentMember st t.id p Core.EntrySuperseded h))
  · refine opensIn_enterReady _ _ _ _ _ _ _ _ _ _ ?_
    opens_in

theorem opensIn_enterMembers {issue owner : String} (t : Task) (mb : Bool) (c : Handoff) (reason : String) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), OpensIn issue owner st →
      OpensIn issue owner (enterMembers st t mb c reason ps told)
  | [], _, _, h => h
  | p :: ps, st, told, h => by
    simp only [enterMembers]
    exact opensIn_enterMembers t mb c reason ps _ default
      (opensIn_enterMember st t p mb c reason told false default h)

private theorem opensIn_endGroupEntryRuns {issue owner : String} (st : Stepping) (t : Task) (last : Int64)
    (h : OpensIn issue owner st) : OpensIn issue owner (endGroupEntryRuns st t last) := by
  have one (x : Stepping) (r : OpenRun) (hx : OpensIn issue owner x) :
      OpensIn issue owner (endUnnamedGroupRun st.effects.length x r) := by
    unfold endUnnamedGroupRun
    split
    · exact hx
    · unfold endRunStopped
      dsimp only
      split
      · exact opensIn_emit _ _ (by simp [EffectEndStep, EffectOweTask, EffectAwaitAgent])
          (opensIn_mootOwed _ _ _ hx)
      · exact opensIn_emit _ _ (by simp [EffectEndStep, EffectOweTask, EffectAwaitAgent]) hx
  have walk : ∀ (rs : List OpenRun) (x : Stepping), OpensIn issue owner x →
      OpensIn issue owner (rs.foldl (endUnnamedGroupRun st.effects.length) x) := by
    intro rs
    induction rs with
    | nil => exact fun _ h => h
    | cons r rs ih => exact fun _ h => ih _ (one _ r h)
  exact walk _ _ h

theorem opensIn_enterGroup {issue owner : String} (st : Stepping) (t : Task) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (h : OpensIn issue owner st) :
    OpensIn issue owner (enterGroup st t mb c reason ended) := by
  unfold enterGroup
  dsimp only
  exact opensIn_enterMembers _ mb c reason _ _ _
    (opensIn_mootAgentTask _ _ _ (opensIn_endGroupEntryRuns st t _ h))

/-- Entering a task keeps the issue and its Owner, and keeps every `owe_task` and `await_agent` followed at once
by its open as doc.go words it. -/
theorem opensIn_enter {issue owner : String} (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String)
    (ended : Notice) (h : OpensIn issue owner st) : OpensIn issue owner (enter st t mb c reason ended) := by
  have h1 := opensIn_holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended
    (opensIn_clearSignOff _ _ (opensIn_forget _ _ h))
  unfold enter
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  generalize holdsStart (clearSignOff (forgetRunningAgent st t.id) t) t mb c reason ended = p at h1 ⊢
  obtain ⟨holds, st2⟩ := p
  dsimp only at h1 ⊢
  opens_in
  all_goals first
    | ((with_reducible refine opensIn_enterGroup _ _ _ _ _ _ ?_); opens_in)
    | ((with_reducible refine opensIn_enterReady _ _ _ _ _ _ _ _ _ _ ?_); opens_in)

/-- Entering a task keeps every `owe_task` and `await_agent` followed at once by its open as doc.go words it. -/
theorem opensRight_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (h : OpensRight st.s.issue st.s.owner st.effects) :
    OpensRight st.s.issue st.s.owner (enter st t mb c reason ended).effects :=
  (opensIn_enter st t mb c reason ended ⟨rfl, rfl, h⟩).2.2

/-- info: 'Workflow.Rows.opensRight_enter' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opensRight_enter

end Workflow.Rows
