import Cores.Workflow.StartHandedOff
import Cores.Workflow.HandGroupFacts

/-!
# One decider of a start: no double start, no lost start, an owed start not checked again

S2 of the one-decider plan (INFRA-3570). The engine hands the core every start it makes; these are the statements the
hand-off must meet, over every state, beside the repeat rule (`AwaitAgentAgainChangesNothing`, `AwaitAgentRepeat.lean`)
and the two answers themselves (`AwaitAgentHoldsStart`, `AwaitAgentOwesFreeStart`, `C5Answers.lean`). A task that
stands in a group of joined steps hands its start to each member the group has not started this round (`handGroup`),
so CHECK restated three of them for groups (2026-12-21 02:54Z):

- `NoDoubleStart` (a): a hand-off makes at most one start of its task at each place: one `owe_task` where the agent is
  free, one `await_agent` where it is busy, never one of each; a group's hand-off one at each member's place.
  `NoDoubleStartAlone` is the statement as it was before groups, for a task in no group: one start in total.
- `NoLostStart` (b): at a task in no group, a hand-off whose task runs at its place, on its step, that the core neither
  owes nor holds a wait for, is answered: it owes the start or it holds it. The step is silent only in the three cases
  the rule names (the guard refuses it, a valid wait of it stands, or the core owes it already). The group's companion
  (b'), and the lemma that the pair covers every hand-off, are `StartMemberNotLost.lean`'s.
- `OwedStartNotCheckedAgain` (d): at a task in no group, a hand-off of a start the core already owes, on that claim,
  changes nothing. In a group, a valid owned waiter still makes the hand-off quiet; otherwise (d') identifies the
  result after retirement when every member is still started. `owed_start_covers` gives the two cases.

Each restatement has its counterexample to the statement before groups, kernel-checked, beside its control at a task in
no group (`S2Witness`, `old_no_double_start_refuted`, `old_no_lost_start_refuted`,
`old_owed_start_not_checked_again_refuted`).

The merge is left out of (a) and (b): a start at a merge place reserves no agent (`agentBusyUnder`), and what the
core does with a merge already made is row 5's rule (`takeMerge`), not this one's.
-/

namespace Workflow

open AwaitAgentRepeat

set_option linter.unusedSimpArgs false

/-- The starts of `task` a step emits: its `owe_task`s and `await_agent`s (`Rows.isStart`). -/
abbrev startsOf (task : String) (out : State × List Effect) : Nat :=
  out.2.countP (Rows.isStart task)

/-! ## The statements -/

/-- (a) No double start: a hand-off whose guard passes makes at most one start of its task at each place — the
`owe_task` of a free agent's start, or the `await_agent` of a busy one — and the effects hold no second one there. A
group's hand-off makes one at each member's place it enters (`handGroup`). -/
def NoDoubleStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      ∀ p : Int64,
        (stepFn s e).2.countP (fun f => Rows.isStart (s.tasks.getD ti default).id f && f.owe.place == p) ≤ 1

/-- (a) at a task in no group of joined steps, as it was stated before groups: one start of the task in total. -/
def NoDoubleStartAlone (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      grouped (s.tasks.getD ti default) = false → startsOf (s.tasks.getD ti default).id (stepFn s e) ≤ 1

/-- (b) No lost start, at a task in no group of joined steps: where the guard passes, no valid core-owned wait of that
task, place and generation stands and the core owes no start of it there, the step answers with a start of its own:
an `owe_task` where the agent is free, an `await_agent` where it is busy. -/
def NoLostStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      grouped (s.tasks.getD ti default) = false →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      ¬ AwaitAgentRepeat.Owing s e.agentStart ti step →
      ∃ g ∈ (stepFn s e).2, g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent

/-- (d) An owed start is not checked again, at a task in no group of joined steps: where the core owes a start of
that task at that place and role on that claim and the agent is free, the hand-off changes nothing. -/
def OwedStartNotCheckedAgain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step →
      grouped (s.tasks.getD ti default) = false →
      AwaitAgentRepeat.Free s e.agentStart ti step → AwaitAgentRepeat.Owing s e.agentStart ti step →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      stepFn s e = (s, [])

/-- A valid wait takes precedence over grouped retirement. Otherwise, once preparation leaves every member
started, the hand-off returns that prepared state and its effects without entering another member. -/
def OwedGroupNotCheckedAgain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step →
      grouped (s.tasks.getD ti default) = true →
      let t := s.tasks.getD ti default
      let places := groupOf t
      let pre := handGroupPreflight { s, effects := [], «at» := e.«at» } t places
      (∀ p ∈ places, memberStarted pre.s t p = true) →
      stepFn s e = if s.agentWaiters.any (fun w => w.generation == s.generation && w.task == t.id &&
          w.place == t.«at» && w.episode != 0 && invalidAgentWait s w == "") then (s, []) else pre.out

/-! ## An `AwaitAgent` makes no `await_children`

`Rows.isStart` counts an `await_children` as a start; a hand-off makes none, so its starts at a place are the
`owe_task`s and `await_agent`s that `await_agent_starts` (`C5.lean`) bounds by one. -/

/-- An `await_children` effect. -/
def awaitsChildren (f : Effect) : Bool := f.kind == EffectAwaitChildren

theorem awaitsChildren_moot : ∀ f : Effect, f.kind = EffectMoot → awaitsChildren f = false := by
  intro f h; simp [awaitsChildren, h, EffectMoot, EffectAwaitChildren]

theorem count_ac_owe (st : Stepping) (o : Owe) :
    Rows.count awaitsChildren (owe st EffectOweTask o) = Rows.count awaitsChildren st := by
  simp only [Rows.count, owe, emit, List.countP_append, List.countP_singleton, awaitsChildren]
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitChildren]

theorem count_ac_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    Rows.count awaitsChildren (waitAgent st t step start since) = Rows.count awaitsChildren st := by
  have := Rows.count_mootAgentTask awaitsChildren awaitsChildren_moot st t.id Core.EntrySuperseded
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, Rows.count, emit, List.countP_append,
    List.countP_singleton, awaitsChildren]
  simp only [Rows.count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

theorem count_ac_waitMember (st : Stepping) (t : Task) (place : Int64) (step : LineStep) (start : Owe)
    (since : Core.Time) :
    Rows.count awaitsChildren (waitMember st t place step start since) = Rows.count awaitsChildren st := by
  have := Rows.count_mootAgentMember awaitsChildren awaitsChildren_moot st t.id place Core.EntrySuperseded
  unfold waitMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, Rows.count, emit, List.countP_append,
    List.countP_singleton, awaitsChildren]
  simp only [Rows.count] at this
  simp (config := { decide := true }) [EffectOpen, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren, this]

theorem count_ac_takeMerge (x : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    Rows.count awaitsChildren (takeMerge x t step claim ended) = Rows.count awaitsChildren x := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, Rows.count_ite, Rows.count_ite', Rows.count_emit,
    Rows.count_forget, Rows.count_mk, Rows.count_tellEnded]
  simp (config := { decide := true }) only [awaitsChildren, EffectAwaitAgent, EffectOweTask, EffectNotice,
    EffectTakeMerge, EffectAwaitChildren, String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and,
    Bool.false_eq_true, and_false, ↓reduceIte, Nat.add_zero, ite_self]
  all_goals simp

set_option maxHeartbeats 2000000 in
/-- An entry makes no `await_children`. -/
theorem count_ac_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    Rows.count awaitsChildren (enterReady st t step claim mb c reason ended fromAgent failed) ≤
      Rows.count awaitsChildren st := by
  have hm := awaitsChildren_moot
  have htm := fun x => count_ac_takeMerge x t step claim ended
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind, Rows.count_ite, Rows.count_ite', Rows.count_emit,
    Rows.count_tellEnded, Rows.count_forget, Rows.count_remember, Rows.count_rememberHeld, Rows.count_mootOwed _ hm,
    Rows.count_mootAgentTask _ hm, Rows.count_mootAgentMember _ hm, Rows.count_mk, htm, count_ac_owe, ite_self]
  simp (config := { decide := true }) only [awaitsChildren, EffectAwaitAgent, EffectOweTask, EffectNotice, EffectOpen,
    EffectTellCloseHolds, EffectAwaitChildren, String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and,
    Bool.false_eq_true, and_false, ↓reduceIte, Nat.add_zero, ite_self]
  repeat' split
  all_goals first
    | omega
    | (simp_all; done)
    | (simp only [htm, Rows.count_mootOwed _ hm, Rows.count_mootAgentTask _ hm, Rows.count_mootAgentMember _ hm,
        Rows.count_mk, ite_self]; omega)
    | (simp; omega)

/-- A member's entry makes no `await_children`. -/
theorem count_ac_enterMember (st : Stepping) (t : Task) (p : Int64) (mb : Bool) (c : Handoff) (reason : String)
    (told : Notice) (fa : Bool) (fd : FailedInput) :
    Rows.count awaitsChildren (enterMember st t p mb c reason told fa fd) ≤ Rows.count awaitsChildren st := by
  have hr : ∀ (x : Stepping) (claim : String),
      Rows.count awaitsChildren (enterReady x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd) ≤
        Rows.count awaitsChildren x := fun x claim =>
    count_ac_enterReady x (memberView t p) (stepAt t p).1 claim mb c reason told fa fd
  have hmo := fun x m b => Rows.count_mootOwed awaitsChildren awaitsChildren_moot x m b
  have hwm := fun x step start since => count_ac_waitMember x t p step start since
  unfold enterMember
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run]
  simp only [Rows.count_ite, Rows.count_ite', Rows.count_emit, Rows.count_tellEnded, Rows.count_mk, hmo, hwm,
    Rows.count_mootAgentMember _ awaitsChildren_moot]
  simp (config := { decide := true }) only [awaitsChildren, EffectAwaitAgent, EffectOweTask, EffectNotice,
    EffectAwaitChildren, String.reduceBEq, Bool.false_or, Bool.or_false, Bool.false_and, Bool.false_eq_true,
    and_false, ↓reduceIte, Nat.add_zero]
  repeat' split
  all_goals first | omega | exact hr _ _ | (simp_all; done)

/-- A group's hand-off to its members makes no `await_children`. -/
theorem count_ac_handMembers (ti : Nat) (start : Owe) :
    ∀ (ps : List Int64) (st : Stepping),
      Rows.count awaitsChildren (handMembers ti start ps st) ≤ Rows.count awaitsChildren st
  | [], _ => Nat.le_refl _
  | _ :: ps, st => by
    simp only [handMembers]
    split
    · exact count_ac_handMembers ti start ps st
    · exact Nat.le_trans (count_ac_handMembers ti start ps _) (count_ac_enterMember _ _ _ _ _ _ _ _ _)

theorem count_ac_handGroup (st : Stepping) (ti : Nat) (start : Owe) :
    Rows.count awaitsChildren (handGroup st ti start) ≤ Rows.count awaitsChildren st := by
  let t := st.s.tasks.getD ti default
  let pre := handGroupPreflight st t (groupOf t)
  have hpre := (HandGroup.handGroupPreflight_retires st t (groupOf t)).count awaitsChildren awaitsChildren_moot
    (fun f h => by simp [awaitsChildren, h, EffectEndStep, EffectAwaitChildren])
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      Rows.count awaitsChildren (handMembers ti start' (groupOf t) { pre with carry := cy }) ≤
        Rows.count awaitsChildren st :=
    fun _ _ => Nat.le_trans (count_ac_handMembers ti _ _ _) hpre.le
  simp only [handGroup, Rows.count, HandGroup.clearOwedHandOffWait_effects]
  exact key _ _

theorem awaitAgent_main_ac (s : State) (at_ : Core.Time) (t : Task) (step : LineStep) (start : Owe)
    (since : Core.Time) (m : Owed → Bool) :
    (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m Core.EntrySuperseded) t.id) t step
        start since).effects.countP awaitsChildren = 0 := by
  have h := count_ac_waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ } m
    Core.EntrySuperseded) t.id) t step start since
  rw [Rows.count_forget, Rows.count_mootOwed _ awaitsChildren_moot] at h
  simpa [Rows.count] using h

/-- An `AwaitAgent` makes no `await_children`: it changes nothing, owes the start (`enterReady`), holds it in a wait
(`waitAgent`), or hands it to a group's members (`handGroup`). -/
theorem await_agent_no_children (s : State) (at_ : Core.Time) (start : Owe) :
    (awaitAgent s at_ start).2.countP awaitsChildren = 0 := by
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with h | ⟨ti, step', -, -, -, -, h⟩ |
      ⟨ti, step', since, -, -, -, h⟩ | ⟨ti, step', -, -, h⟩
  · simp [h]
  · rw [h]
    simp only [AwaitAgentRepeat.owes, Stepping.out, HandGroup.clearOwedHandOffWait_effects]
    exact Nat.le_zero.mp (count_ac_enterReady { s, effects := [], «at» := at_, carry := start.groupReports }
      (s.tasks.getD ti default) step' start.claim start.movedBack start.report start.reason default true start.failed)
  · rw [h]
    exact awaitAgent_main_ac s at_ (s.tasks.getD ti default) step' start since _
  · rw [h]
    exact Nat.le_zero.mp (count_ac_handGroup { s, effects := [], «at» := at_ } ti start)

/-- An `AwaitAgent` holds or owes at most one start (`Rows.isStart`) of each task at each place. -/
theorem await_agent_starts_at (id : String) (p : Int64) (s : State) (at_ : Core.Time) (start : Owe) :
    (awaitAgent s at_ start).2.countP (fun f => Rows.isStart id f && f.owe.place == p) ≤ 1 := by
  have hac := List.countP_eq_zero.1 (await_agent_no_children s at_ start)
  refine Nat.le_trans (List.countP_mono_left fun f hf h1 => ?_) (await_agent_starts s at_ start (id, p))
  have h1' : (Rows.isStart id f && f.owe.place == p) = true := h1
  have h2 : (f.kind == EffectAwaitChildren) = false := Bool.eq_false_iff.mpr (hac f hf)
  show startAt (id, p) f = true
  unfold Rows.isStart at h1'
  unfold startAt
  clear h1 hf hac
  revert h1' h2
  cases (f.kind == EffectOweTask) <;> cases (f.kind == EffectAwaitAgent) <;>
    cases (f.kind == EffectAwaitChildren) <;> intro h1 h2 <;> simp_all

/-! ## The proofs -/

/-- A taken start makes one start of its task and none of any other. -/
theorem held_starts_le (id : String) (s : State) (at_ : Core.Time) (start : Owe) (ti : Nat) (step : LineStep)
    (since : Core.Time) : Rows.starts id (AwaitAgentRepeat.held s at_ start ti step since) ≤ 1 := by
  unfold AwaitAgentRepeat.held
  rw [Rows.starts_waitAgent_eq]
  have h1 : Rows.starts id (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
      (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
        o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id) = 0 := by
    simp only [Rows.starts, Rows.count_forget, Rows.starts_mootOwed]
    rfl
  rw [h1]
  split <;> omega

theorem no_double_start : NoDoubleStart step := by
  intro s e he ti step hT hm p
  rw [step_awaitAgent_eq he]
  exact await_agent_starts_at (s.tasks.getD ti default).id p s e.«at» e.agentStart

/-- Two guards that pass on one hand-off read one task. -/
theorem takes_index_eq {s : State} {start : Owe} {ti ti' : Nat} {step step' : LineStep}
    (h : AwaitAgentRepeat.Takes s start ti step) (h' : AwaitAgentRepeat.Takes s start ti' step') : ti' = ti :=
  (Prod.mk.inj (h'.1.symm.trans h.1)).1

theorem no_double_start_alone : NoDoubleStartAlone step := by
  intro s e he ti step hT hm hg
  rw [step_awaitAgent_eq he]
  rcases AwaitAgentRepeat.awaitAgent_cases s e.«at» e.agentStart with h | ⟨ti', step', hT', -, hF', hO', h⟩ |
    ⟨ti', step', since, hT', -, hb', h⟩ | ⟨ti', step', hT', hg', h⟩ <;> rw [h]
  · simp [startsOf]
  · simp only [AwaitAgentRepeat.owes, Stepping.out, HandGroup.clearOwedHandOffWait_effects]
    refine Nat.le_trans (Rows.starts_enterReady_le _ _ _ _ _ _ _ _ _ _ _) ?_
    simp only [Rows.starts, Rows.count, Rows.one]
    split <;> simp
  · exact held_starts_le _ s e.«at» e.agentStart ti' step' since
  · rw [takes_index_eq hT hT', hg] at hg'
    exact absurd hg' (by decide)

theorem owed_start_not_checked_again : OwedStartNotCheckedAgain step := by
  intro s e he ti step hT hg hF hO hn
  rw [step_awaitAgent_eq he]
  exact AwaitAgentRepeat.awaitAgent_owing s e.«at» e.agentStart ti step hT hg hF hO hn

theorem no_lost_start : NoLostStart step := by
  intro s e he ti step hT hm hg hn hO
  rw [step_awaitAgent_eq he]
  by_cases hF : AwaitAgentRepeat.Free s e.agentStart ti step
  · rw [AwaitAgentRepeat.awaitAgent_owes s e.«at» e.agentStart ti step hT hg hF hO hn]
    obtain ⟨g, hgm, hgk⟩ := owes_owe_task s e.«at» e.agentStart ti step hm
    exact ⟨g, hgm, Or.inl hgk⟩
  · obtain ⟨since, h2⟩ := AwaitAgentRepeat.awaitAgent_takes s e.«at» e.agentStart ti step hT hg hF hn
    obtain ⟨-, -, -, -, -, -, -, ⟨g, hgm, hgk⟩, -⟩ := AwaitAgentRepeat.held_holds s e.«at» e.agentStart ti step since hT
    rw [h2]
    exact ⟨g, hgm, Or.inr hgk⟩

theorem owed_group_not_checked_again : OwedGroupNotCheckedAgain step := by
  intro s e he ti step hT hg t places pre hall
  rw [step_awaitAgent_eq he]
  by_cases hv : (s.agentWaiters.any (fun w => w.generation == s.generation && w.task == t.id &&
      w.place == t.«at» && w.episode != 0 && invalidAgentWait s w == "")) = true
  · rw [if_pos hv]
    obtain ⟨w, hw, hk⟩ := List.any_eq_true.1 hv
    simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, and_assoc] at hk
    exact AwaitAgentRepeat.awaitAgent_held_valid s e.«at» e.agentStart ti step hT ⟨w, hw, hk⟩
  · rw [if_neg hv]
    have hn : ∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = t.id →
        w.place = t.«at» → w.episode ≠ 0 → invalidAgentWait s w ≠ "" := by
      intro w hw hGen hTask hPlace hEpisode hValid
      exact hv (List.any_eq_true.2 ⟨w, hw, by simp [hGen, hTask, hPlace, hEpisode, hValid]⟩)
    exact (AwaitAgentRepeat.awaitAgent_group s e.«at» e.agentStart ti step hT hg hn).trans
      (HandGroup.handGroup_started_id { s, effects := [], «at» := e.«at» } ti e.agentStart hall)

/-- (d) and (d') cover every hand-off whose guard passes: at a task in no group (d) holds as it was stated before
groups, and at a task in a group (d') holds. -/
theorem owed_start_covers (s : State) (e : Event) (he : e.kind = EventAwaitAgent) (ti : Nat) (stp : LineStep)
    (hT : AwaitAgentRepeat.Takes s e.agentStart ti stp) :
    (grouped (s.tasks.getD ti default) = false ∧
      (AwaitAgentRepeat.Free s e.agentStart ti stp → AwaitAgentRepeat.Owing s e.agentStart ti stp →
        (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
          w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
        step s e = (s, []))) ∨
    (grouped (s.tasks.getD ti default) = true ∧
      (let t := s.tasks.getD ti default
       let places := groupOf t
       let pre := handGroupPreflight { s, effects := [], «at» := e.«at» } t places
       (∀ p ∈ places, memberStarted pre.s t p = true) →
       step s e = if s.agentWaiters.any (fun w => w.generation == s.generation && w.task == t.id &&
           w.place == t.«at» && w.episode != 0 && invalidAgentWait s w == "") then (s, []) else pre.out)) := by
  cases hg : grouped (s.tasks.getD ti default)
  · exact Or.inl ⟨rfl, fun hF hO hn => owed_start_not_checked_again s e he ti stp hT hg hF hO hn⟩
  · exact Or.inr ⟨rfl, owed_group_not_checked_again s e he ti stp hT hg⟩

/-! ## The statements before groups, refuted at a group, each beside its control at a task in no group -/

/-- (a) as stated before groups: one start of the task in total. -/
def OldNoDoubleStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      startsOf (s.tasks.getD ti default).id (stepFn s e) ≤ 1

/-- (b) as stated before groups: with no premise on groups. -/
def OldNoLostStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step → step.phase ≠ Merging →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      ¬ AwaitAgentRepeat.Owing s e.agentStart ti step →
      ∃ g ∈ (stepFn s e).2, g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent

/-- (d) as stated before groups: with no premise on groups. -/
def OldOwedStartNotCheckedAgain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent →
    ∀ (ti : Nat) (step : LineStep), AwaitAgentRepeat.Takes s e.agentStart ti step →
      AwaitAgentRepeat.Free s e.agentStart ti step → AwaitAgentRepeat.Owing s e.agentStart ti step →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = e.agentStart.task →
        w.place = e.agentStart.place → w.episode ≠ 0 → invalidAgentWait s w ≠ "") →
      stepFn s e = (s, [])

namespace S2Witness

open C5Witness

/-- Task `a` at the first member of the group [2, 3] of `C5Witness.turnLineY`: a tester's step for agent `x`, then a
checker's step for agent `y`, joined. Nothing is owed, held or running, so both members are free. -/
def groupFree : State :=
  { at_ 2 with
    tasks := [{ (default : Task) with id := "a", line := turnLineY, «at» := 2, state := TaskRunning }],
    runs := [run 1 Planner "p" 1] }

/-- The controls' line: planning, then the tester's step for agent `x`, joined to no step. -/
def soloLine : List LineStep :=
  [ { (default : LineStep) with phase := Planning, role := Planner, claim := "p" },
    { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "x" } ]

/-- The controls' state: task `a` at place 2 of a line that joins no step. -/
def soloFree : State :=
  { groupFree with tasks := [{ (default : Task) with id := "a", line := soloLine, «at» := 2, state := TaskRunning }] }

/-- An open run of generation 3 of task `a`'s step at `place`. -/
def openAt (place : Int64) (role claim : String) : OpenRun :=
  { generation := 3, task := "a", place, role, claim, entry := 1, retroOpen := false }

/-- (b)'s counterexample: both members run (open runs of generation 3), and nothing is owed. -/
def groupRunning : State := { groupFree with openRuns := [openAt 2 Tester "t", openAt 3 "checker" "c"] }

/-- (b)'s control: the task in no group, its step's run open, nothing owed. -/
def soloRunning : State := { soloFree with openRuns := [openAt 2 Tester "t"] }

/-- (d)'s counterexample: the core owes the tester's start at place 2 on its claim; the checker at place 3 is not
started. -/
def groupOwed : State := owing groupFree (owedAt 2 Tester "t")

/-- (d)'s control: the task in no group, its start owed. -/
def soloOwed : State := owing soloFree (owedAt 2 Tester "t")

/-- The hand-off of the tester's start at place 2 (`C5Witness.memberStart2`). -/
def handOff : Event := NewAwaitAgent 200 memberStart2

/-- The tester's step at place 2, which the hand-off's guard reads. -/
def testerStep : LineStep := (stepAt (groupFree.tasks.getD 0 default) 2).1

theorem takes_all :
    AwaitAgentRepeat.Takes groupFree memberStart2 0 testerStep ∧
    AwaitAgentRepeat.Takes soloFree memberStart2 0 testerStep ∧
    AwaitAgentRepeat.Takes groupRunning memberStart2 0 testerStep ∧
    AwaitAgentRepeat.Takes soloRunning memberStart2 0 testerStep ∧
    AwaitAgentRepeat.Takes groupOwed memberStart2 0 testerStep ∧
    AwaitAgentRepeat.Takes soloOwed memberStart2 0 testerStep := by
  unfold AwaitAgentRepeat.Takes
  decide +kernel

/-- (a)'s counterexample: at the group both free members start, two starts of task `a`, one at each member's place. -/
theorem double_start_witness :
    grouped (groupFree.tasks.getD 0 default) = true ∧
    startsOf "a" (step groupFree handOff) = 2 ∧
    (step groupFree handOff).2.countP (fun f => Rows.isStart "a" f && f.owe.place == 2) = 1 ∧
    (step groupFree handOff).2.countP (fun f => Rows.isStart "a" f && f.owe.place == 3) = 1 := by
  decide +kernel

/-- (a)'s control: the same hand-off at a task in no group makes one start. -/
theorem double_start_control :
    grouped (soloFree.tasks.getD 0 default) = false ∧ startsOf "a" (step soloFree handOff) = 1 := by
  decide +kernel

/-- (b)'s counterexample: at the group whose both members run, the hand-off changes nothing. -/
theorem lost_start_witness :
    grouped (groupRunning.tasks.getD 0 default) = true ∧ step groupRunning handOff = (groupRunning, []) := by
  decide +kernel

/-- (b)'s control: the same hand-off at a task in no group owes the start. -/
theorem lost_start_control :
    grouped (soloRunning.tasks.getD 0 default) = false ∧
      (step soloRunning handOff).2.map (·.kind) = [EffectOweTask, EffectOpen] := by
  decide +kernel

/-- (d)'s counterexample: at the group whose first member's start is owed, the hand-off owes the checker's start at
place 3. -/
theorem owed_start_witness :
    grouped (groupOwed.tasks.getD 0 default) = true ∧
      (step groupOwed handOff).2.any
        (fun f => f.kind == EffectOweTask && f.owe.task == "a" && f.owe.place == 3) = true := by
  decide +kernel

/-- (d)'s control: the same hand-off at a task in no group changes nothing. -/
theorem owed_start_control :
    grouped (soloOwed.tasks.getD 0 default) = false ∧ step soloOwed handOff = (soloOwed, []) := by
  decide +kernel

theorem no_waiters :
    groupRunning.agentWaiters = [] ∧ soloRunning.agentWaiters = [] ∧ groupOwed.agentWaiters = [] ∧
      soloOwed.agentWaiters = [] := by
  decide +kernel

end S2Witness

open S2Witness

theorem old_no_double_start_refuted : ¬ OldNoDoubleStart step := fun h =>
  absurd (h groupFree handOff rfl 0 testerStep takes_all.1 (by decide +kernel)) (by decide +kernel)

theorem old_no_lost_start_refuted : ¬ OldNoLostStart step := fun h => by
  obtain ⟨g, hg, -⟩ := h groupRunning handOff rfl 0 testerStep takes_all.2.2.1 (by decide +kernel)
    (fun w hw => by rw [no_waiters.1] at hw; cases hw)
    (by unfold AwaitAgentRepeat.Owing; decide +kernel)
  rw [lost_start_witness.2] at hg
  simp at hg

theorem old_owed_start_not_checked_again_refuted : ¬ OldOwedStartNotCheckedAgain step := fun h => by
  have h1 := h groupOwed handOff rfl 0 testerStep takes_all.2.2.2.2.1
    (by unfold AwaitAgentRepeat.Free; decide +kernel) (by unfold AwaitAgentRepeat.Owing; decide +kernel)
    (fun w hw => by rw [no_waiters.2.2.1] at hw; cases hw)
  have h2 := owed_start_witness.2
  rw [h1] at h2
  simp at h2

/-- The controls meet the restated statements' premises: they are not vacuous at a task in no group. -/
theorem controls_by_theorem :
    startsOf "a" (step soloFree handOff) ≤ 1 ∧ step soloOwed handOff = (soloOwed, []) := by
  refine ⟨no_double_start_alone soloFree handOff rfl 0 testerStep takes_all.2.1 (by decide +kernel)
    double_start_control.1, ?_⟩
  exact owed_start_not_checked_again soloOwed handOff rfl 0 testerStep takes_all.2.2.2.2.2 owed_start_control.1
    (by unfold AwaitAgentRepeat.Free; decide +kernel) (by unfold AwaitAgentRepeat.Owing; decide +kernel)
    (fun w hw => by rw [no_waiters.2.2.2] at hw; cases hw)

/-- info: 'Workflow.no_double_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_double_start
/-- info: 'Workflow.no_double_start_alone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_double_start_alone
/-- info: 'Workflow.owed_start_not_checked_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_start_not_checked_again
/-- info: 'Workflow.owed_group_not_checked_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_group_not_checked_again
/-- info: 'Workflow.owed_start_covers' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_start_covers
/-- info: 'Workflow.no_lost_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_lost_start
/-- info: 'Workflow.await_agent_starts_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_starts_at
/-- info: 'Workflow.old_no_double_start_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_no_double_start_refuted
/-- info: 'Workflow.old_no_lost_start_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_no_lost_start_refuted
/--
info: 'Workflow.old_owed_start_not_checked_again_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_owed_start_not_checked_again_refuted
/-- info: 'Workflow.controls_by_theorem' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls_by_theorem
/-- info: 'Workflow.S2Witness.double_start_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.double_start_witness
/-- info: 'Workflow.S2Witness.double_start_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.double_start_control
/-- info: 'Workflow.S2Witness.lost_start_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.lost_start_witness
/-- info: 'Workflow.S2Witness.lost_start_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.lost_start_control
/-- info: 'Workflow.S2Witness.owed_start_witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.owed_start_witness
/-- info: 'Workflow.S2Witness.owed_start_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms S2Witness.owed_start_control

end Workflow

namespace Workflow.HandGroupRetirementWitness

private def front : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", agent := "tester" }

private def tail : LineStep :=
  { front with role := "checker", claim := "c", agent := "checker", together := true }

private def task : Task :=
  { (default : Task) with id := "a", line := [front, tail], «at» := 1, state := TaskRunning }

private def start : Owe :=
  { (default : Owe) with task := "a", place := 1, phase := Testing, role := Tester, claim := "t" }

private def currentFront : OpenRun :=
  { (default : OpenRun) with task := "a", place := 1, role := Tester, claim := "t", entry := 8, generation := 2 }

private def currentTail : OpenRun :=
  { currentFront with place := 2, role := "checker", claim := "c", entry := 9 }

private def staleFront : OpenRun :=
  { currentFront with entry := 7, generation := 1 }

private def clean : State :=
  { (default : State) with tasks := [task], openRuns := [currentFront, currentTail], generation := 2, lastEffect := 30 }

private def staleBesideCurrent : State :=
  { clean with openRuns := [staleFront, currentFront, currentTail] }

private def startsOnlyByRetiredOwe : State :=
  { clean with
    openRuns := [staleFront, currentTail]
    owed := [{ effect := 4, claim := "t", task := "a", place := 1, role := Tester, entry := 7 }] }

private def liveOwe : State := { startsOnlyByRetiredOwe with openRuns := [currentTail] }

private def heldOwe : State :=
  { liveOwe with tasks := [{ task with wait := WaitAttestation, groupTaken := [2] }], openRuns := [] }

private def heldOtherRoleOwe : State :=
  { heldOwe with owed := [{ effect := 4, claim := "p", task := "a", place := 1, role := Planner, entry := 7 }] }

private def otherTaskStale : State :=
  { clean with openRuns := [{ staleFront with task := "b" }, currentFront, currentTail] }

private def output (s : State) := step s (NewAwaitAgent 100 start)

private def alreadyStarted (s : State) : Bool :=
  let T := s.tasks.getD 0 default
  decide (taskIndex s.tasks start.task = (0, true)) &&
    decide (stepAt T start.place = (front, true)) &&
    T.«at» == start.place && T.state == TaskRunning &&
    front.role == start.role && front.phase == start.phase && claimOf s T start.place == start.claim &&
    T.wait != WaitJoin && grouped T && (groupOf T).all (memberStarted s T)

private def stoppedStaleFront (f : Effect) : Bool :=
  f.kind == EffectEndStep && f.step.task == "a" && f.step.place == 1 && f.step.entry == 7 && f.step.generation == 1

theorem started_group_can_retire : alreadyStarted staleBesideCurrent = true ∧
    (output staleBesideCurrent).2.any stoppedStaleFront = true ∧
    (output staleBesideCurrent).1.openRuns = [currentFront, currentTail] ∧
    (output staleBesideCurrent).2.all (fun f => !(f.kind == EffectOweTask || f.kind == EffectAwaitAgent)) = true := by
  decide +kernel

theorem retiring_can_require_a_fresh_start : alreadyStarted startsOnlyByRetiredOwe = true ∧
    (output startsOnlyByRetiredOwe).2.any stoppedStaleFront = true ∧
    (output startsOnlyByRetiredOwe).2.any (fun f => f.kind == EffectMoot) = true ∧
    (output startsOnlyByRetiredOwe).2.any (fun f => f.kind == EffectOweTask && f.owe.task == "a" && f.owe.place == 1) = true := by
  decide +kernel

theorem held_owe_can_require_a_fresh_start : alreadyStarted heldOwe = true ∧
    (output heldOwe).2.all (fun f => f.kind != EffectEndStep) = true ∧
    (output heldOwe).2.any (fun f => f.kind == EffectMoot) = true ∧
    (output heldOwe).2.any (fun f => f.kind == EffectOweTask && f.owe.task == "a" && f.owe.place == 1) = true := by
  decide +kernel

theorem current_runs_and_foreign_stale_control : alreadyStarted clean = true ∧
    output clean = (clean, []) ∧ output otherTaskStale = (otherTaskStale, []) := by
  decide +kernel

theorem unheld_and_other_role_owe_control : alreadyStarted liveOwe = true ∧ alreadyStarted heldOtherRoleOwe = true ∧
    output liveOwe = (liveOwe, []) ∧ output heldOtherRoleOwe = (heldOtherRoleOwe, []) := by
  decide +kernel

/-- info: 'Workflow.HandGroupRetirementWitness.started_group_can_retire' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms started_group_can_retire
/-- info: 'Workflow.HandGroupRetirementWitness.retiring_can_require_a_fresh_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms retiring_can_require_a_fresh_start
/-- info: 'Workflow.HandGroupRetirementWitness.current_runs_and_foreign_stale_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms current_runs_and_foreign_stale_control
/-- info: 'Workflow.HandGroupRetirementWitness.held_owe_can_require_a_fresh_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms held_owe_can_require_a_fresh_start
/-- info: 'Workflow.HandGroupRetirementWitness.unheld_and_other_role_owe_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs (whitespace := lax) in #print axioms unheld_and_other_role_owe_control

end Workflow.HandGroupRetirementWitness
