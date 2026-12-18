import Cores.Workflow.ProgressSettle
import Cores.Workflow.C5

/-!
# A delivery, a hand-off and a pull request keep the invariant within a fact

INFRA-6532. `EventKeeps step k` (`Progress.lean`) for three kinds of core event, each reduced to what a move keeps
(`ProgressEntry`); `ProgressEventsWhole.lean` instantiates them.

- `EventDelivered` (`Step.lean:973-975`): the delivered owe closes; its task's run is open (`EventOK`), so an idle task
  it covered keeps its open run (`eventKeeps_delivered`).
- `EventAwaitAgent` (`awaitAgent`, `Step.lean:779-804`): the hand-off names a task that stands at its place running,
  waiting for nothing or for its agent, at a step that is no merge (`StartMatches`); one that waits for its agent has
  its held start (`HandOffNotStale`, the exclusion this proof found, `ProgressEventsFindings.lean`), which the loop
  meets and changes nothing. A task that waits for nothing is owed already (nothing changes, its owe carried), or
  entered as the release of a wait enters it (`enterReady`), or waits for its busy agent (`waitAgent`), its start
  dropped from the starts the fact owes (`awaitAgent_keeps_of`).
- `EventPullRequest` (`pullRequestEvent`, `Step.lean:524-551`): the event carries the pull request the fact's write
  left (`EventOK`), so only the move on of the task that stands implementing (`moveOn`) and the tell of another head
  change what the invariant reads (`eventKeeps_pullRequest_of`).
-/

namespace Workflow.ProgressEvents

open Workflow Progress ProgressEntry ProgressSettle

set_option linter.unusedSimpArgs false

/-! ## A delivery -/

theorem step_delivered {s : State} {e : Event} (hk : e.kind = EventDelivered) :
    step s e = ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).effects) := by
  simp [step, hk, EventReport, EventDelivered]

/-- **A delivery keeps the invariant within a fact**: the owe it closes is of a task whose run is open (`EventOK`). -/
theorem eventKeeps_delivered : EventKeeps step EventDelivered := by
  intro e s P hk h hok hid
  rw [step_delivered hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventDelivered]
  rw [hpend]
  exact (closeOwed_keeps_runs (ProgressEntry.Keeps.start (st := { s, effects := [], «at» := 0 }) h) _ _
    fun o ho hm => hok.2.2.1 hk o ho (beq_iff_eq.mp hm)).invAt hid

/-! ## A hand-off -/

/-- With distinct ids, the task of an id `taskIndex` finds is every task of that id. -/
theorem task_of_id {s : State} (hN : (s.tasks.map (·.id)).Nodup) {id : String} {ti : Nat}
    (hti : taskIndex s.tasks id = (ti, true)) {u : Task} (hu : u ∈ s.tasks) (hid : u.id = id) :
    u = s.tasks.getD ti default := by
  obtain ⟨n, hn, rfl⟩ := List.mem_iff_getElem.mp hu
  have h1 := C5Frames.taskIndex_nodup hN hn
  rw [getD_of_lt hn, hid, hti] at h1
  cases h1
  exact (getD_of_lt hn).symm

/-- The state is unchanged: the invariant holds with the handed start dropped from the exemptions, where each task the
hand-off names at its place carries what it must. -/
theorem still_keeps {P : List (String × Int64)} {s : State} {start : Owe} (h : InvAt P s)
    (hc : ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place → Carried s t) :
    InvAt (P.filter fun p => !(p.1 == start.task && p.2 == start.place)) s := by
  refine ⟨h.1, h.2.1, fun t ht => ⟨(h.2.2.1 t ht).1, fun hq => ?_⟩, h.2.2.2⟩
  by_cases hp : (t.id, t.«at») ∈ P
  · cases hb : (t.id == start.task && t.«at» == start.place)
    · exact absurd (List.mem_filter.mpr ⟨hp, by simp only [hb, Bool.not_false]⟩) hq
    · simp only [Bool.and_eq_true, beq_iff_eq] at hb
      exact hc t ht hb.1 hb.2
  · exact (h.2.2.1 t ht).2 hp

theorem running_ne_passed : TaskRunning ≠ TaskPassed := by decide
theorem agent_ne_attestation : WaitAgent ≠ WaitAttestation := by decide
theorem empty_ne_attestation : ("" : String) ≠ WaitAttestation := by decide
theorem agent_ne_empty : WaitAgent ≠ "" := by decide

/-- A running task at a step, waiting for its agent on a held start, carries what it must. -/
theorem carried_held {s : State} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitAgent)
    (hs : (stepAt t t.«at»).2 = true) (hh : ∃ i, HeldStart s t i) : Carried s t := by
  refine ⟨Or.inl hr, Or.inr ⟨hr, Or.inl hw⟩, fun _ => Or.inl hs, ?_, ?_, ?_, ?_, ?_, fun _ _ => hh⟩
  · rintro (hp | hp)
    · exact absurd (hr.symm.trans hp) running_ne_passed
    · exact absurd (hw.symm.trans hp) agent_ne_attestation
  · intro hp; exact absurd (hr.symm.trans hp) running_ne_passed
  · intro hp; exact absurd (hw.symm.trans hp) agent_ne_attestation
  · intro hi; exact absurd (hw.symm.trans hi.2) agent_ne_empty
  · intro hi; exact absurd (hw.symm.trans hi.2) agent_ne_empty

/-- A running task at a step that is no merge, waiting for nothing and owed its start, carries what it must. -/
theorem carried_owed {s : State} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = "")
    (hs : (stepAt t t.«at»).2 = true) (hm : phaseAt t ≠ Merging) (ho : StartOwed s t) : Carried s t := by
  refine ⟨Or.inl hr, Or.inl hw, fun _ => Or.inl hs, ?_, ?_, ?_, fun _ hp => absurd hp hm, fun _ => Or.inl ho, ?_⟩
  · rintro (hp | hp)
    · exact absurd (hr.symm.trans hp) running_ne_passed
    · exact absurd (hw.symm.trans hp) empty_ne_attestation
  · intro hp; exact absurd (hr.symm.trans hp) running_ne_passed
  · intro hp; exact absurd (hw.symm.trans hp) empty_ne_attestation
  · intro _ hwa; exact absurd (hw.symm.trans hwa) (Ne.symm agent_ne_empty)

/-- A loop with an early return none of whose passes over the list returns hands back nothing. -/
theorem forIn_none {α β γ : Type} (l : List α) (b0 : β) (f : α → Option γ × β → Id (ForInStep (Option γ × β)))
    (hf : ∀ a ∈ l, ∀ b, ∃ b', f a (none, b) = ForInStep.yield (none, b')) :
    (forIn (m := Id) l ((none : Option γ), b0) f).1 = none := by
  induction l generalizing b0 with
  | nil => rfl
  | cons a l ih =>
    rw [List.forIn_cons]
    obtain ⟨b', hb⟩ := hf a List.mem_cons_self b0
    rw [hb]
    exact ih b' fun x hx b => hf x (List.mem_cons_of_mem _ hx) b

/-- The stale word of a wait of a task that waits for nothing. -/
theorem invalid_of_idle {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hw : t.wait = "") {w : AgentWaiter} (hwt : w.task = t.id) : invalidAgentWait s w ≠ "" := by
  rw [← staleWait_eq]
  unfold staleWait
  split
  · simp [Core.RunEnd]
  · rw [hwt, taskWithId_self hN ht]
    dsimp only
    have : ¬ KeepsWaitAt t w.place := fun hk => absurd (hw.symm.trans hk.1) (Ne.symm agent_ne_empty)
    simp only [this, not_false_eq_true, ↓reduceIte]
    simp [Core.EntrySuperseded]

/-- **A hand-off keeps the invariant within a fact**, given what the entry of a free start (`enterReady`) and the wait
of a busy one (`waitAgent`) keep. -/
theorem awaitAgent_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {start : Owe}
    (h : InvAt P s) (hSM : StartMatches s start) (hNS : ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place →
      t.wait = WaitAgent → ∃ i, HeldStart s t i)
    (hfree : ∀ (ti : Nat) (step : LineStep), ti < s.tasks.length → (s.tasks.getD ti default).id = start.task →
      (s.tasks.getD ti default).«at» = start.place → Idle (s.tasks.getD ti default) →
      stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (enterReady { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim start.movedBack
          start.report start.reason default true start.failed))
    (hbusy : ∀ (ti : Nat) (step : LineStep) (since : Core.Time), ti < s.tasks.length →
      (s.tasks.getD ti default).id = start.task → (s.tasks.getD ti default).«at» = start.place →
      Idle (s.tasks.getD ti default) → stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
            (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
              o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id)
          (s.tasks.getD ti default) step start since)) :
    ∃ st : Stepping, awaitAgent s at_ start = (st.s, st.effects) ∧
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place)) st := by
  have hN : (s.tasks.map (·.id)).Nodup := h.1.1.1
  have hstill : (∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place → Carried s t) →
      ∃ st : Stepping, (s, ([] : List Effect)) = (st.s, st.effects) ∧
        ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place)) st :=
    fun hc => ⟨{ s, effects := [], «at» := at_ }, rfl, ProgressEntry.Keeps.start (still_keeps h hc)⟩
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  generalize hti : taskIndex s.tasks start.task = p
  obtain ⟨ti, ok⟩ := p
  dsimp only
  split
  · -- no task of the start's id
    rename_i hok
    have hok' : ok = false := by simpa using hok
    rw [hok'] at hti
    have habs := C5Frames.taskIndex_absent (show (taskIndex s.tasks start.task).2 = false by rw [hti])
    exact hstill fun t ht hid _ => absurd hid (habs t ht)
  rename_i hok
  have hok' : ok = true := by simpa using hok
  rw [hok'] at hti
  obtain ⟨hlt, hmem, hid⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks start.task).2 = true by rw [hti])
  rw [hti] at hlt hmem hid
  dsimp only at hlt hmem hid
  have hsame : ∀ u ∈ s.tasks, u.id = start.task → u = s.tasks.getD ti default := fun u hu hu' =>
    task_of_id hN hti hu hu'
  -- what the hand-off's contract says of the task where it stands at the start's place
  have hSMt := fun (hat : (s.tasks.getD ti default).«at» = start.place) => hSM.2 _ hmem hid hat
  generalize hst : stepAt (s.tasks.getD ti default) start.place = q
  obtain ⟨step, ok2⟩ := q
  dsimp only
  split
  · -- the guard refuses: the task does not stand at the start's place
    rename_i hg
    refine hstill fun u hu hu' hat => ?_
    obtain rfl := hsame u hu hu'
    obtain ⟨hr, -, hok2, hrole, hph, hcl⟩ := hSMt hat
    rw [hst] at hok2 hrole hph
    exfalso
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true'] at hg
    rcases hg with ((((hg | hg) | hg) | hg) | hg) | hg
    · rw [hg] at hok2; simp at hok2
    · exact hg hat
    · exact hg hr
    · exact hg hrole
    · exact hg hph
    · exact hg hcl
  rename_i hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩ := hg
  have hok2 : ok2 = true := by revert hok2; cases ok2 <;> simp
  obtain ⟨-, hwait, -, -, -, -⟩ := hSMt hat
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hat, hst, hok2]
  have hnm : step.phase ≠ Merging := by rw [hph]; exact hSM.1
  -- a task that waits for its agent has its held start, so the state is unchanged
  have hheld : (s.tasks.getD ti default).wait = WaitAgent →
      ∀ u ∈ s.tasks, u.id = start.task → u.«at» = start.place → Carried s u := by
    intro hw u hu hu' _
    obtain rfl := hsame u hu hu'
    exact carried_held hrun hw (by rw [hstep]) (hNS _ hmem hid hat hw)
  -- a task that waits for nothing meets no held start of its own in the loop
  have hloop : (s.tasks.getD ti default).wait = "" → ∀ b0 (f : AgentWaiter → Option (State × List Effect) × Core.Time →
      Id (ForInStep (Option (State × List Effect) × Core.Time))),
      (∀ w ∈ s.agentWaiters, ∀ b, w.task = (s.tasks.getD ti default).id →
        f w (none, b) = ForInStep.yield (none, b) ∨ f w (none, b) = ForInStep.yield (none, w.since)) →
      (∀ w ∈ s.agentWaiters, ∀ b, w.task ≠ (s.tasks.getD ti default).id → f w (none, b) = ForInStep.yield (none, b)) →
      (forIn (m := Id) s.agentWaiters ((none : Option (State × List Effect)), b0) f).1 = none := by
    intro _ b0 f h1 h2
    refine forIn_none _ _ _ fun w hw b => ?_
    by_cases hwt : w.task = (s.tasks.getD ti default).id
    · rcases h1 w hw b hwt with he | he
      · exact ⟨_, he⟩
      · exact ⟨_, he⟩
    · exact ⟨_, h2 w hw b hwt⟩
  split
  · -- the loop met a valid held start of the task: nothing changes
    rename_i r hr
    rcases hwait with hw | hw
    · exfalso
      rw [hloop hw at_ _ ?_ ?_] at hr
      · cases hr
      · intro w _ b hwt
        have hinv := invalid_of_idle hN hmem hw hwt
        have hc' : (w.episode != 0 && invalidAgentWait s w == "") = false := by simp [hinv]
        try dsimp only
        by_cases h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
            w.place != (s.tasks.getD ti default).«at») = true
        · exact Or.inl (by simp only [h1, ↓reduceIte])
        · by_cases h3 : (w.episode == 0) = true
          · exact Or.inr (by simp only [h1, hc', h3, Bool.false_eq_true, ↓reduceIte])
          · exact Or.inl (by simp only [h1, hc', h3, Bool.false_eq_true, ↓reduceIte])
      · intro w _ b hwt
        try dsimp only
        have : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
            w.place != (s.tasks.getD ti default).«at») = true := by
          simp only [Bool.or_eq_true, bne_iff_ne, ne_eq]
          exact Or.inl (Or.inr hwt)
        simp only [this, ↓reduceIte]
    · have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
            Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
          (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
          (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), at_) f)).1 = some r → r = (s, []) := by
        intro f r hf hr
        rcases forIn_none_or s.agentWaiters at_ (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
      have hrs := key _ r (fun w b => by
        dsimp only [Id.run, pure, bind]
        repeat' split
        all_goals dsimp only [ForInStep.value]
        all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
      subst hrs
      exact hstill (hheld hw)
  · -- the main path: the task waits for nothing
    rename_i hr
    have hw : (s.tasks.getD ti default).wait = "" := by
      rcases hwait with hw | hw
      · exact hw
      · exfalso
        obtain ⟨w, hwm, hwt, hwp, hwg, hwe, hwi, -⟩ := heldStart_iff.mp (hNS _ hmem hid hat hw)
        have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
              Id (ForInStep (Option (State × List Effect) × Core.Time))),
            (∀ a b, (∃ b', f a (none, b) = ForInStep.yield (none, b')) ∨
              (∃ b', f a (none, b) = ForInStep.done (some (s, []), b'))) →
            (∀ b, ∃ b', f w (none, b) = ForInStep.done (some (s, []), b')) →
            (forIn (m := Id) s.agentWaiters ((none : Option (State × List Effect)), at_) f).1 = none → False := by
          intro f hf hfire hnone
          have := forIn_some ((s, []) : State × List Effect) f w hf hfire s.agentWaiters at_ hwm
          simp only [Id.run] at this
          rw [hnone] at this
          cases this
        refine key _ (fun a b => ?_) (fun b => ?_) hr
        · try dsimp only
          by_cases h1 : (a.generation != s.generation || a.task != (s.tasks.getD ti default).id ||
              a.place != (s.tasks.getD ti default).«at») = true
          · exact Or.inl ⟨b, by simp only [h1, ↓reduceIte]⟩
          · by_cases h2 : (a.episode != 0 && invalidAgentWait s a == "") = true
            · exact Or.inr ⟨b, by simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]⟩
            · by_cases h3 : (a.episode == 0) = true
              · exact Or.inl ⟨a.since, by simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]⟩
              · exact Or.inl ⟨b, by simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]⟩
        · refine ⟨b, ?_⟩
          have h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
              w.place != (s.tasks.getD ti default).«at») = false := by simp [hwg, hwt, hwp]
          have h2 : (w.episode != 0 && invalidAgentWait s w == "") = true := by simp [hwe, hwi]
          try dsimp only
          simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    have hidle : Idle (s.tasks.getD ti default) := ⟨hrun, hw⟩
    split
    · split
      · -- an owe of the start stands: nothing changes
        rename_i _ hany
        refine hstill fun u hu hu' _ => ?_
        obtain rfl := hsame u hu hu'
        obtain ⟨o, ho, hm⟩ := List.any_eq_true.mp hany
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        refine carried_owed hrun hw (by rw [hstep]) ?_ ⟨o, ho, hm.1.1.1, hm.1.1.2⟩
        unfold phaseAt; rw [hstep]; exact hnm
      · exact ⟨_, rfl, hfree ti step hlt hid hat hidle (by rw [hst, hok2]) hcl hnm⟩
    · exact ⟨_, rfl, hbusy ti step _ hlt hid hat hidle (by rw [hst, hok2]) hcl hnm⟩

/-- The busy hand-off's withdrawal of the owes and of the occupant keeps the tasks and what `claimOf` reads. -/
theorem moot_forget_fields (st : Stepping) (m : Owed → Bool) (b : Core.Withdrawal) (id : String) :
    (forgetRunningAgent (mootOwed st m b) id).s.tasks = st.s.tasks ∧
      (forgetRunningAgent (mootOwed st m b) id).s.ownArchitect = st.s.ownArchitect ∧
      (mootOwed st m b).s.runningAgents = st.s.runningAgents ∧
      (mootOwed st m b).s.runningAgentsKnown = st.s.runningAgentsKnown := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed st m b) id
  rw [hra, mootOwed_eq]
  exact ⟨rfl, rfl, rfl, rfl⟩

/-! ## A pull request -/

theorem step_pullRequest {s : State} {e : Event} (hk : e.kind = EventPullRequest) :
    step s e = pullRequestEvent s e.«at» e.pullRequest := by
  simp [step, hk, EventReport, EventDelivered, EventPullRequest]

/-- A task that stands implementing runs or passed, at a step of its line. -/
theorem standing_implementing {t : Task} (h : standing t = Implementing) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true := by
  unfold standing at h
  by_cases hs : (t.state == TaskRunning || t.state == TaskPassed) = true
  · simp only [hs, ↓reduceIte] at h
    refine ⟨by simpa using hs, ?_⟩
    generalize hq : stepAt t t.«at» = q at h
    obtain ⟨step, ok⟩ := q
    cases ok
    · simp [Admitted, Implementing] at h
    · rfl
  · simp only [hs, Bool.false_eq_true, ↓reduceIte] at h
    exfalso
    split at h
    · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · split at h
        · exact absurd h (by decide)
        · exact absurd h (by decide)

/-- **A pull request keeps the invariant within a fact**, given what the move on of a task that stands implementing
keeps. The event carries the pull request the fact's write left (`EventOK`), so the state's pull request reads as
before; the move on (`moveOn`) and the tell of another head (`tellPullRequestAtAnotherHead`) do the rest. -/
theorem eventKeeps_pullRequest_of
    (hmove : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ProgressEntry.Keeps P st → ti < st.s.tasks.length → standing (st.s.tasks.getD ti default) = Implementing →
      ProgressEntry.Keeps P (moveOn st ti c n w)) :
    EventKeeps step EventPullRequest := by
  intro e s P hk h hok hid
  rw [step_pullRequest hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventPullRequest]
  rw [hpend]
  have hpr := hok.2.2.2.2.2 hk
  suffices H : ∃ st : Stepping, pullRequestEvent s e.«at» e.pullRequest = (st.s, st.effects) ∧
      ProgressEntry.Keeps P st by
    obtain ⟨st, heq, hK⟩ := H
    rw [heq] at hid ⊢
    exact hK.invAt hid
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  unfold pullRequestEvent
  dsimp only [Id.run, pure, bind]
  split
  · exact ⟨_, rfl, h0⟩
  rename_i hown
  have hown' : e.pullRequest.own = true := by simpa using hown
  obtain ⟨hps, hpb⟩ := hpr hown'
  have h1 : ProgressEntry.Keeps P
      { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := e.«at» } :=
    h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
  have h2 : ProgressEntry.Keeps P
      { s := { s with pullRequest := e.pullRequest.pullRequest, movedAt := e.«at» }, effects := [], «at» := e.«at» } :=
    h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
  generalize hti : taskIndex s.tasks e.pullRequest.task = q
  obtain ⟨ti, found⟩ := q
  dsimp only
  split
  · exact ⟨_, rfl, h1⟩
  rename_i hg
  have hst : standing (s.tasks.getD ti default) = Implementing := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hg
    exact hg.2
  have hfound : found = true := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hg
    simpa using hg.1
  rw [hfound] at hti
  have hlt : ti < s.tasks.length := by
    have := (C5Frames.taskIndex_found (show (taskIndex s.tasks e.pullRequest.task).2 = true by rw [hti])).1
    rwa [hti] at this
  split
  · exact ⟨_, rfl, h1⟩
  split
  · exact ⟨_, rfl, h1⟩
  split
  · split
    · exact ⟨_, rfl, hmove P _ ti _ _ _ h2 hlt hst⟩
    · exact ⟨_, rfl, h1⟩
  · split
    · exact ⟨_, rfl, tellPullRequestAtAnotherHead_keeps h1 _ _ _⟩
    · exact ⟨_, rfl, h1⟩

/-- info: 'Workflow.ProgressEvents.eventKeeps_delivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_delivered

/-- info: 'Workflow.ProgressEvents.awaitAgent_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps_of
/-- info: 'Workflow.ProgressEvents.eventKeeps_pullRequest_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_pullRequest_of

end Workflow.ProgressEvents
