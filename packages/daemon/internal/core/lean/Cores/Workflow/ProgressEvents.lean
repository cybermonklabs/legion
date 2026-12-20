import Cores.Workflow.ProgressSettle
import Cores.Workflow.C5

/-!
# A delivery, a hand-off and a pull request keep the invariant within a fact

INFRA-6532. `EventKeeps step k` (`Progress.lean`) for three kinds of core event, each reduced to what a move keeps
(`ProgressEntry`); `ProgressEventsWhole.lean` instantiates them.

- `EventDelivered` (`Step.lean:973-975`): the delivered owe closes; its task's run is open (`EventOK`), so an idle task
  it covered keeps its open run (`eventKeeps_delivered`).
- `EventAwaitAgent` (`awaitAgent`, `Step.lean`): the hand-off names a task that stands at its place running, waiting
  for nothing or for its agent, at a step that is no merge (`StartMatches`). Where the loop meets a valid held start of
  the task at its place in the generation, nothing changes, and that held start is the task's own: its validity reads
  the task waiting for its agent there, and no children hold it (`NoHolds`). Otherwise the task waits for nothing: a
  task waiting for its agent keeps its held start whether its start is exempt or not (`Ledger`; the classification's
  row "Hand-off ends the wait": #10082 reaches no hand-off of a task waiting with no held start of the generation), so
  #10082's free branch, which leaves the task's wait as it is, needs no hand-off rule: an owe of the start stands (it
  carries the task) or the start is entered as the release of a wait enters it (`enterReady`); where the agent is busy,
  the task waits for it on the held start `waitAgent` puts. Its start is dropped from the starts the fact owes
  (`awaitAgent_keeps_of`).
- `EventPullRequest` (`pullRequestEvent`, `Step.lean`): the event carries the pull request the fact's write left
  (`EventOK`), so only the move on of the task that stands implementing (`moveOn`), the held completion's end (LEGION
  2026-12-18 16:29Z, 17:48Z and 20:12Z: `applyOnMain`, a move on then the passed head written, and `endHold`, the task
  entered again at its place), the tell of another head, and rule 2 at a task's merge (INFRA-6532: the run end, which
  leaves the task carrying its merge into another issue's branch, the event's own pull request by `EventOK`; the tell;
  the merger's start) change what the invariant reads (`eventKeeps_pullRequest_of`, `atMergePull_keeps`).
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
    fun o ho hm => hok.2.1 hk o ho (beq_iff_eq.mp hm)).invAt hid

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
  refine ⟨h.1, h.2.1, fun t ht => ⟨(h.2.2.1 t ht).1, (h.2.2.1 t ht).2.1, fun hq => ?_⟩, h.2.2.2⟩
  by_cases hp : (t.id, t.«at») ∈ P
  · cases hb : (t.id == start.task && t.«at» == start.place)
    · exact absurd (List.mem_filter.mpr ⟨hp, by simp only [hb, Bool.not_false]⟩) hq
    · simp only [Bool.and_eq_true, beq_iff_eq] at hb
      exact hc t ht hb.1 hb.2
  · exact (h.2.2.1 t ht).2.2 hp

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

/-- A loop with an early return, one of whose passes over the list returns, hands back something. -/
theorem forIn_some {α β γ : Type} (l : List α) (b0 : β) (f : α → Option γ × β → Id (ForInStep (Option γ × β)))
    (p : α → Prop)
    (hy : ∀ a ∈ l, ∀ b, ¬ p a → ∃ b', f a (none, b) = ForInStep.yield (none, b'))
    (hd : ∀ a ∈ l, ∀ b, p a → ∃ r b', f a (none, b) = ForInStep.done (some r, b'))
    (hex : ∃ a ∈ l, p a) : (forIn (m := Id) l ((none : Option γ), b0) f).1 = none → False := by
  induction l generalizing b0 with
  | nil =>
    obtain ⟨a, ha, -⟩ := hex
    cases ha
  | cons a l ih =>
    rw [List.forIn_cons]
    by_cases hpa : p a
    · obtain ⟨r, b', hb⟩ := hd a List.mem_cons_self b0 hpa
      rw [hb]
      intro h
      cases h
    · obtain ⟨b', hb⟩ := hy a List.mem_cons_self b0 hpa
      rw [hb]
      obtain ⟨x, hx, hpx⟩ := hex
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd hpx hpa
      exact ih b' (fun x hx => hy x (List.mem_cons_of_mem _ hx)) (fun x hx => hd x (List.mem_cons_of_mem _ hx))
        ⟨x, hx, hpx⟩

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

/-- **A hand-off keeps the invariant within a fact**, given what the entry of a free start keeps (`enterReady` from
the wait, the task waiting for nothing) and what the wait of a busy one keeps (`waitAgent`). Where the loop meets a
valid held start of the task at its place in the generation, nothing changes. Otherwise the task waits for nothing:
a task waiting for its agent keeps its held start, exempt or not (`Ledger`), which the loop would have met. So the
free branch's owe of the start that stands carries it, and #10082's free branch, which leaves the task's wait as it
is, owes it the start of a task waiting for nothing. -/
theorem awaitAgent_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {start : Owe}
    (h : InvAt P s) (hSM : StartMatches s start)
    (hfree : ∀ (ti : Nat) (step : LineStep), ti < s.tasks.length → (s.tasks.getD ti default).id = start.task →
      (s.tasks.getD ti default).«at» = start.place → (s.tasks.getD ti default).state = TaskRunning →
      (s.tasks.getD ti default).wait = "" → stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (enterReady { s, effects := [], «at» := at_ } (s.tasks.getD ti default) step start.claim start.movedBack
          start.report start.reason default true start.failed))
    (hbusy : ∀ (ti : Nat) (step : LineStep) (since : Core.Time), ti < s.tasks.length →
      (s.tasks.getD ti default).id = start.task → (s.tasks.getD ti default).«at» = start.place →
      (s.tasks.getD ti default).state = TaskRunning → (s.tasks.getD ti default).wait = "" →
      stepAt (s.tasks.getD ti default) start.place = (step, true) →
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
  split
  · -- the loop met a valid held start of the task at its place in the generation: nothing changes, and that held
    -- start is the task's own (its validity reads the task waiting for its agent there; no children hold it, `NoHolds`)
    rename_i r hr
    have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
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
    have hfound : ∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = (s.tasks.getD ti default).id ∧
        w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = "" := by
      refine Classical.byContradiction fun hno => ?_
      rw [forIn_none s.agentWaiters at_ _ ?_] at hr
      · cases hr
      · intro w hw b
        try dsimp only
        by_cases h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
            w.place != (s.tasks.getD ti default).«at») = true
        · exact ⟨b, by simp only [h1, ↓reduceIte]⟩
        · have h2 : (w.episode != 0 && invalidAgentWait s w == "") = false := by
            simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
            cases h2 : (w.episode != 0 && invalidAgentWait s w == "")
            · rfl
            · simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at h2
              exact absurd ⟨w, hw, h1.1.1, h1.1.2, h1.2, h2.1, h2.2⟩ hno
          by_cases h3 : (w.episode == 0) = true
          · exact ⟨w.since, by simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]⟩
          · exact ⟨b, by simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]⟩
    obtain ⟨w, hwm, hwg, hwt, hwp, hwe, hwi⟩ := hfound
    have hw : (s.tasks.getD ti default).wait = WaitAgent := by
      rcases hwait with hw | hw
      · exact absurd hwi (invalid_of_idle hN hmem hw hwt)
      · exact hw
    refine hstill fun u hu hu' _ => ?_
    obtain rfl := hsame u hu hu'
    exact carried_held hrun hw (by rw [hstep])
      (heldStart_iff.mpr ⟨w, hwm, hwt, hwp, hwg, hwe, hwi, h.2.1.2.2.2.2.2 w hwm⟩)
  · -- the main path: no valid held start of the task stands at its place in the generation, so the task, which
    -- keeps a held start where it waits for its agent (`Ledger`, exempt or not), waits for nothing
    rename_i hr
    have hw : (s.tasks.getD ti default).wait = "" := by
      rcases hwait with hw | hw
      · exact hw
      · exfalso
        obtain ⟨w, hwm, hwt, hwp, hwg, hwe, hwi, -⟩ :=
          heldStart_iff.mp ((h.2.2.1 _ hmem).2.1 hrun hw)
        refine forIn_some s.agentWaiters at_ _ (fun w => w.generation = s.generation ∧
            w.task = (s.tasks.getD ti default).id ∧ w.place = (s.tasks.getD ti default).«at» ∧ w.episode ≠ 0 ∧
            invalidAgentWait s w = "") ?_ ?_ ⟨w, hwm, hwg, hwt, hwp, hwe, hwi⟩ hr
        · intro w _ b hpw
          try dsimp only
          by_cases h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
              w.place != (s.tasks.getD ti default).«at») = true
          · exact ⟨b, by simp only [h1, ↓reduceIte]⟩
          · have h2 : (w.episode != 0 && invalidAgentWait s w == "") = false := by
              simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h1
              cases h2 : (w.episode != 0 && invalidAgentWait s w == "")
              · rfl
              · simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at h2
                exact absurd ⟨h1.1.1, h1.1.2, h1.2, h2.1, h2.2⟩ hpw
            by_cases h3 : (w.episode == 0) = true
            · exact ⟨w.since, by simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]⟩
            · exact ⟨b, by simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]⟩
        · intro w _ b ⟨p1, p2, p3, p4, p5⟩
          try dsimp only
          have h1 : (w.generation != s.generation || w.task != (s.tasks.getD ti default).id ||
              w.place != (s.tasks.getD ti default).«at») = false := by simp [p1, p2, p3]
          have h2 : (w.episode != 0 && invalidAgentWait s w == "") = true := by simp [p4, p5]
          exact ⟨(s, []), b, by simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]⟩
    split
    · split
      · -- the agent is free and an owe of the start stands: nothing changes, and the owe carries the task
        rename_i _ hany
        obtain ⟨o, ho, hm⟩ := List.any_eq_true.mp hany
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        refine hstill fun u hu hu' _ => ?_
        obtain rfl := hsame u hu hu'
        refine carried_owed hrun hw (by rw [hstep]) ?_ ⟨o, ho, hm.1.1.1, hm.1.1.2⟩
        unfold phaseAt; rw [hstep]; exact hnm
      · exact ⟨_, rfl, hfree ti step hlt hid hat hrun hw (by rw [hst, hok2]) hcl hnm⟩
    · exact ⟨_, rfl, hbusy ti step _ hlt hid hat hrun hw (by rw [hst, hok2]) hcl hnm⟩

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

/-- The held completion's end as a refusal (`endHold`) of a running task at `ti`, at a step of its line: the task, its
wait cleared and its count of returns raised, is written exempt and entered again at its place (`enter_keeps`); its
exemption leaves the list. -/
theorem endHold_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hlt : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (reason : String) (worked : StepRecord) : ProgressEntry.Keeps P (endHold st ti reason worked) := by
  unfold endHold
  dsimp only [Id.run, pure, bind]
  generalize hT : st.s.tasks.getD ti default = T at hrun hstep
  have hTm : T ∈ st.s.tasks := hT ▸ getD_mem hlt
  have K1 : ProgressEntry.Keeps ((T.id, T.«at») :: P)
      { st with s.tasks := putTask st.s.tasks ti { T with wait := "", pass := T.pass + 1 } } :=
    putTask_keeps h hlt _ (by rw [hT]) (by rw [hT]) (by rw [hT])
      (fun hI => (invAt_iff.mp hI).1.noHolds.2.2.2.2.1 T hTm)
      (fun hp => absurd (hrun.symm.trans hp) running_ne_passed)
      (fun _ _ _ _ => Or.inl ⟨⟨hrun, rfl⟩, hstep⟩) (fun x hx _ => List.mem_cons_of_mem _ hx)
      (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
  refine emit_keeps (enter_keeps K1 (by simpa [putTask] using hlt) (getD_putTask_self hlt _) hrun rfl hstep
    List.mem_cons_self ?_ true default reason default) _
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hx

/-- With distinct ids, two tasks of the state with one id are one task. -/
theorem eq_of_id {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t u : Task} (ht : t ∈ s.tasks) (hu : u ∈ s.tasks)
    (h : t.id = u.id) : t = u := by
  have h1 := taskWithId_self hN ht
  have h2 := taskWithId_self hN hu
  rw [h] at h1
  exact Option.some.inj (h1.symm.trans h2)

theorem grows_endMergeRun (A : Stepping) (r : OpenRun) : ProgressEntry.Grows A (endMergeRun A r) := by
  unfold endMergeRun
  dsimp only
  refine ProgressEntry.Grows.trans (ProgressEntry.Grows.trans ?_ (ProgressEntry.grows_emit _ _))
    (ProgressEntry.grows_of_eq rfl rfl)
  split
  · exact ProgressEntry.grows_mootOwed _ _ _
  · exact ProgressEntry.Grows.refl _

/-- Rule 2's run end keeps every owe of another task, and every open run but its own. -/
theorem endMergeRun_owed {A : Stepping} {r : OpenRun} {o : Owed} (ho : o ∈ A.s.owed) (hne : o.task ≠ r.task) :
    o ∈ (endMergeRun A r).s.owed := by
  unfold endMergeRun
  dsimp only
  split <;> simp only [emit_eq, mootOwed_eq]
  · exact List.mem_filter.mpr ⟨ho, by simp [hne]⟩
  · exact ho

theorem endMergeRun_openRuns {A : Stepping} {r x : OpenRun} (hx : x ∈ A.s.openRuns) (hne : x ≠ r) :
    x ∈ (endMergeRun A r).s.openRuns := by
  unfold endMergeRun
  dsimp only
  split <;> simp only [emit_eq, mootOwed_eq] <;> exact List.mem_filter.mpr ⟨hx, by simp [hne]⟩

/-- **Rule 2's run end keeps the invariant**, where the idle task of the run's id carries its merge into another issue's
branch (M7): its owe of the run is withdrawn and the run leaves `OpenRuns`, which only that task read. -/
theorem endMergeRun_keeps {P : List (String × Int64)} {A : Stepping} {r : OpenRun} (h : ProgressEntry.Keeps P A)
    (hM : ∀ t ∈ A.s.tasks, t.id = r.task → Idle t →
      phaseAt t = Merging ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true) :
    ProgressEntry.Keeps P (endMergeRun A r) := by
  refine ProgressEntry.Keeps.step h (grows_endMergeRun A r) fun hi => Or.inr ?_
  have hO : ∀ o ∈ (endMergeRun A r).s.owed, o ∈ A.s.owed := by
    intro o ho
    unfold endMergeRun at ho
    dsimp only at ho
    split at ho <;> simp only [emit_eq, mootOwed_eq] at ho
    · exact (List.mem_filter.mp ho).1
    · exact ho
  have hR : ∀ x ∈ (endMergeRun A r).s.openRuns, x ∈ A.s.openRuns := by
    intro x hx
    unfold endMergeRun at hx
    dsimp only at hx
    split at hx <;> simp only [emit_eq, mootOwed_eq] at hx <;> exact (List.mem_filter.mp hx).1
  have hgen : (endMergeRun A r).s.generation = A.s.generation := by
    unfold endMergeRun; dsimp only; split <;> simp only [emit_eq, mootOwed_eq]
  have hch : (endMergeRun A r).s.closeHeld = A.s.closeHeld := by
    unfold endMergeRun; dsimp only; split <;> simp only [emit_eq, mootOwed_eq]
  refine core_shrink hi (fun x hx => hx) ?_ ?_ ?_ hgen ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ ?_ hch hO hR ?_
  rotate_right
  · intro t ht _ hidle hic
    by_cases hid : t.id = r.task
    · exact Or.inr (Or.inr (Or.inr (Or.inl (hM t ht hid hidle))))
    rcases hic with ⟨o, ho, hot, hop⟩ | ⟨x, hx, hxt, hxp, hxg⟩ | hacc | hm7 | hm8 | hz
    · exact Or.inl ⟨o, endMergeRun_owed ho (by rw [hot]; exact hid), hot, hop⟩
    · exact Or.inr (Or.inl ⟨x, endMergeRun_openRuns hx (fun he => hid (by rw [← hxt, he])), hxt, hxp,
        by rw [hgen]; exact hxg⟩)
    · exact Or.inr (Or.inr (Or.inl hacc))
    · exact Or.inr (Or.inr (Or.inr (Or.inl hm7)))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (by rw [hch]; exact hm8)))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hz))))
  all_goals (unfold endMergeRun; dsimp only; split <;> simp only [emit_eq, mootOwed_eq])

/-- **Rule 2 at a task's merge keeps the invariant**: the run end (`endMergeRun_keeps`, the task carrying its merge
into another issue's branch, which the event's own pull request is, `EventOK`), the tell (two effects) and the
merger's start (`enter_keeps`, its place exempt while the entry runs). -/
theorem atMergePull_keeps {P : List (String × Int64)} {s : State} {at_ : Core.Time} {p : PullRequestEvent}
    (h1 : ProgressEntry.Keeps P { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ })
    (hN : (s.tasks.map (·.id)).Nodup) (hf : (taskIndex s.tasks p.task).2 = true)
    (hS : standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) = Merging)
    (hown : standing (s.tasks.getD (taskIndex s.tasks p.task).1 default) = Merging →
      (s.tasks.getD (taskIndex s.tasks p.task).1 default).pullState = p.pullRequest.state ∧
        (s.tasks.getD (taskIndex s.tasks p.task).1 default).pullMergedIntoIssueBase =
          p.pullRequest.mergedIntoIssueBase) :
    ProgressEntry.Keeps P (atMergePull { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ }
      (s.tasks.getD (taskIndex s.tasks p.task).1 default) p.pullRequest) := by
  obtain ⟨hlt, hTm, hTid⟩ := C5Frames.taskIndex_found hf
  generalize hT : s.tasks.getD (taskIndex s.tasks p.task).1 default = T at hS hTm hTid hown
  unfold atMergePull
  dsimp only
  rcases hr : openMergeRun { s with pullRequest := p.pullRequest } T with _ | r
  · dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      obtain ⟨⟨-, hrun⟩, hwait⟩ := hc
      have hstep : (stepAt T T.«at»).2 = true := by
        have hs := hS
        unfold standing at hs
        rw [hrun] at hs
        rcases hst : stepAt T T.«at» with ⟨step, ok⟩
        rw [hst] at hs
        cases ok
        · simp [Admitted, Merging] at hs
        · rfl
      exact ProgressEntry.enter_keeps (P := (T.id, T.«at») :: P) (Q := P)
        (h1.mono fun x hx => List.mem_cons_of_mem _ hx)
        hlt hT hrun hwait hstep List.mem_cons_self
        (fun x hx hne => (List.mem_cons.mp hx).resolve_left fun he => hne (by rw [he])) false default "" default
    · exact h1
  · obtain ⟨-, hrt, -, -, -⟩ := openMergeRun_some hr
    dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      refine endMergeRun_keeps h1 fun t ht hid hidle => ?_
      have htT : t = T := eq_of_id hN ht hTm (hid.trans hrt)
      subst htT
      obtain ⟨hps, hpb⟩ := hown hS
      exact ⟨phase_of_standing hS hidle.1, hps.trans hc.1, hpb.trans hc.2⟩
    · split
      · exact ProgressEntry.emit_keeps (ProgressEntry.emit_keeps h1 _) _
      · exact h1

/-- **A pull request keeps the invariant within a fact**, given what the move on of a task that stands implementing
keeps. The event carries the pull request the fact's write left (`EventOK`), so the state's pull request reads as
before; the move on (`moveOn`), the held completion's end as work on main (`applyOnMain`: the move on, then a passed
head written, which the invariant does not read) or as a refusal (`endHold_keeps`), and the tell of another head
(`tellPullRequestAtAnotherHead`) do the rest; at a task's merge, rule 2's answer (`atMergePull_keeps`). -/
theorem eventKeeps_pullRequest_of
    (hmove : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ProgressEntry.Keeps P st → ti < st.s.tasks.length → standing (st.s.tasks.getD ti default) = Implementing →
      ProgressEntry.Keeps P (moveOn st ti c n w)) :
    EventKeeps step EventPullRequest := by
  intro e s P hk h hok hid
  rw [step_pullRequest hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventPullRequest]
  rw [hpend]
  have hpr := hok.2.2.2.2 hk
  -- the predicate the event's answer meets, held opaque so that `split` does not reach under its binder
  obtain ⟨Q, hQ⟩ : ∃ Q : State × List Effect → Prop,
      ∀ R, Q R ↔ ∃ st : Stepping, R = (st.s, st.effects) ∧ ProgressEntry.Keeps P st := ⟨_, fun _ => Iff.rfl⟩
  have hK : ∀ st : Stepping, ProgressEntry.Keeps P st → Q (st.s, st.effects) := fun st hst => (hQ _).mpr ⟨st, rfl, hst⟩
  suffices H : Q (pullRequestEvent s e.«at» e.pullRequest) by
    obtain ⟨st, heq, hKs⟩ := (hQ _).mp H
    rw [heq] at hid ⊢
    exact hKs.invAt hid
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  unfold pullRequestEvent
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  by_cases hown : (!e.pullRequest.own) = true
  · rw [if_pos hown]
    try simp only [↓pairMatch]
    split
    · exact hK _ h0
    · rename_i hc
      have hf : (taskIndex s.tasks e.pullRequest.task).2 = true :=
        Classical.byContradiction fun hx => hc (by simp [hx])
      have hfin : mergeFinishes s (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) = true :=
        Classical.byContradiction fun hx => hc (by rw [Bool.eq_false_iff.mpr hx]; simp)
      have hm : ProgressEntry.Keeps P { s := { s with movedAt := e.«at» }, effects := [], «at» := e.«at» } :=
        h0.frame ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
          (ProgressEntry.grows_of_eq rfl rfl)
      exact hK _ (ProgressEntry.finishMerge_keeps hm (C5Frames.taskIndex_found hf).1
        (C5Reach.mergeFinishes_facts hfin).2.1 (fun x hx _ => hx) _)
  rw [if_neg hown]
  have hown' : e.pullRequest.own = true := by simpa using hown
  obtain ⟨hps, hpb, hmg⟩ := hpr hown'
  have h1 : ProgressEntry.Keeps P
      { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := e.«at» } :=
    h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
  have h2 : ProgressEntry.Keeps P
      { s := { s with pullRequest := e.pullRequest.pullRequest, movedAt := e.«at» }, effects := [], «at» := e.«at» } :=
    h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
  by_cases hm : ((taskIndex s.tasks e.pullRequest.task).snd &&
      standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).fst default) == Merging) = true
  · rw [if_pos hm]
    simp only [Bool.and_eq_true, beq_iff_eq] at hm
    exact hK _ (atMergePull_keeps h1 (invAt_iff.mp h).1.contract.nodup hm.1 hm.2 hmg)
  rw [if_neg hm]
  split
  · exact hK _ h1
  rename_i hg
  have hfound : (taskIndex s.tasks e.pullRequest.task).2 = true := by
    cases hb : (taskIndex s.tasks e.pullRequest.task).2
    · simp [hb] at hg
    · rfl
  have hst : standing (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) = Implementing := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hg
    exact hg.2
  have hlt : (taskIndex s.tasks e.pullRequest.task).1 < s.tasks.length := (C5Frames.taskIndex_found hfound).1
  split
  · exact hK _ h1
  split
  · exact hK _ h1
  split
  · split
    · split
      · -- the held completion's end as work on main: the move on, then the passed head written
        refine hK _ ?_
        unfold applyOnMain
        exact (hmove P _ _ _ _ _ h2 hlt hst).fr (fr_task _ _ _ rfl)
      · -- the held completion's end as a refusal of a task whose steps have not passed (held-end-on-gate 184676bd):
        -- the task, running, is entered again at its place
        rename_i hgate _
        refine hK _ ?_
        obtain ⟨hrp, hok⟩ := standing_implementing hst
        rcases hrp with hrun | hpass
        · exact endHold_keeps h1 hlt hrun hok _ _
        · have hsp : stepsPassed (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default) = true := by
            simp only [stepsPassed, hpass, beq_self_eq_true, Bool.true_or]
          rw [hsp] at hgate
          simp at hgate
    · exact hK _ h1
  · split
    · split
      · exact hK _ (hmove P _ _ _ _ _ h2 hlt hst)
      · exact hK _ h1
    · split
      · exact hK _ (tellPullRequestAtAnotherHead_keeps h1 _ _ _)
      · exact hK _ h1

/-- info: 'Workflow.ProgressEvents.eventKeeps_delivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_delivered

/-- info: 'Workflow.ProgressEvents.awaitAgent_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps_of
/-- info: 'Workflow.ProgressEvents.endHold_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endHold_keeps
/--
info: 'Workflow.ProgressEvents.eventKeeps_pullRequest_of' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest_of

end Workflow.ProgressEvents
