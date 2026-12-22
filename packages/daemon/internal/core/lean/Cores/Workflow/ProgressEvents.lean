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
  entered again at its place) and the tell of another head change what the invariant reads
  (`eventKeeps_pullRequest_of`).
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
  refine ⟨Or.inl hr, Or.inr (Or.inl ⟨hr, Or.inl hw⟩), fun _ => Or.inl hs, ?_, ?_, ?_, ?_, ?_, fun _ _ => hh⟩
  · rintro (hp | hp | hp)
    · exact absurd (hr.symm.trans hp) running_ne_passed
    · exact absurd (hw.symm.trans hp) agent_ne_attestation
    · exact absurd (hw.symm.trans hp) (by decide)
  · intro hp; exact absurd (hr.symm.trans hp) running_ne_passed
  · rintro (hp | ⟨-, hp⟩)
    · exact absurd (hw.symm.trans hp) agent_ne_attestation
    · exact absurd (hw.symm.trans hp) (by decide)
  · intro hi; exact absurd (hw.symm.trans hi.2) agent_ne_empty
  · intro hi; exact absurd (hw.symm.trans hi.2) agent_ne_empty

/-- A running task at a step that is no merge, waiting for nothing and owed its start, carries what it must. -/
theorem carried_owed {s : State} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = "")
    (hs : (stepAt t t.«at»).2 = true) (hm : phaseAt t ≠ Merging) (ho : StartOwed s t) : Carried s t := by
  refine ⟨Or.inl hr, Or.inl hw, fun _ => Or.inl hs, ?_, ?_, ?_, fun _ hp => absurd hp hm, fun _ => Or.inl ho, ?_⟩
  · rintro (hp | hp | hp)
    · exact absurd (hr.symm.trans hp) running_ne_passed
    · exact absurd (hw.symm.trans hp) empty_ne_attestation
    · exact absurd (hw.symm.trans hp) (by decide)
  · intro hp; exact absurd (hr.symm.trans hp) running_ne_passed
  · rintro (hp | ⟨-, hp⟩)
    · exact absurd (hw.symm.trans hp) empty_ne_attestation
    · exact absurd (hw.symm.trans hp) (by decide)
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

/-- At a task in no group, a wait of a task that waits for nothing is stale. -/
theorem invalid_of_idle {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hw : t.wait = "") (hg : grouped t = false) {w : AgentWaiter} (hwt : w.task = t.id) :
    invalidAgentWait s w ≠ "" := by
  rw [← staleWait_eq]
  unfold staleWait
  split
  · simp [Core.RunEnd]
  · rw [hwt, taskWithId_self hN ht]
    dsimp only
    have : ¬ KeepsWaitAt t w.place := fun hk => absurd (hw.symm.trans hk.1) (Ne.symm agent_ne_empty)
    have hm : memberStanding t w.place = false := by simp [memberStanding, hg]
    simp only [this, hm, Bool.false_eq_true, or_self, not_false_eq_true, ↓reduceIte]
    simp [Core.EntrySuperseded]

/-- **A hand-off keeps the invariant within a fact**, given what the entry of a free start keeps (`enterReady` from
the wait, the task waiting for nothing) and what the wait of a busy one keeps (`waitAgent`). Where the loop meets a
valid held start of the task at its place in the generation, nothing changes. Otherwise the task waits for nothing:
a task waiting for its agent keeps its held start, exempt or not (`Ledger`), which the loop would have met. The free
entry's wait clear therefore changes nothing. -/
theorem awaitAgent_keeps_with {P : List (String × Int64)} {s : State} {at_ : Core.Time} {start : Owe}
    (h : InvAt P s) (hSM : StartMatches s start)
    (hbusy : ∀ (ti : Nat) (step : LineStep) (since : Core.Time), ti < s.tasks.length →
      (s.tasks.getD ti default).id = start.task → (s.tasks.getD ti default).«at» = start.place →
      (s.tasks.getD ti default).state = TaskRunning → (s.tasks.getD ti default).wait = "" →
      stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (waitAgent (forgetRunningAgent (mootOwed { s, effects := [], «at» := at_ }
            (fun o => o.task == (s.tasks.getD ti default).id && o.place == (s.tasks.getD ti default).«at» &&
              o.role == step.role) Core.EntrySuperseded) (s.tasks.getD ti default).id)
          (s.tasks.getD ti default) step start since))
    (hgroup : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      (s.tasks.getD ti default).«at» = start.place → grouped (s.tasks.getD ti default) = true →
      ∃ st : Stepping, awaitAgent s at_ start = (st.s, st.effects) ∧
        ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place)) st) :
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
    obtain ⟨hr, hw, hok2, hrole, hph, hcl⟩ := hSMt hat
    rw [hst] at hok2 hrole hph
    exfalso
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', beq_iff_eq] at hg
    rcases hg with (((((hg | hg) | hg) | hg) | hg) | hg) | hg
    · rw [hg] at hok2; simp at hok2
    · exact hg hat
    · exact hg hr
    · exact hg hrole
    · exact hg hph
    · exact hg hcl
    · rcases hw with hw | hw
      · exact (by decide : ("" : String) ≠ WaitJoin) (hw.symm.trans hg)
      · exact (by decide : WaitAgent ≠ WaitJoin) (hw.symm.trans hg)
  rename_i hg
  have hguard := hg
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', beq_iff_eq, not_or, Decidable.not_not] at hg
  obtain ⟨⟨⟨⟨⟨⟨hok2, hat⟩, hrun⟩, hrole⟩, hph⟩, hcl⟩, -⟩ := hg
  have hok2 : ok2 = true := by revert hok2; cases ok2 <;> simp
  obtain ⟨-, hwait, -, -, -, -⟩ := hSMt hat
  have hstep : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = (step, true) := by
    rw [hat, hst, hok2]
  have hnm : step.phase ≠ Merging := by rw [hph]; exact hSM.1
  by_cases hgr : grouped (s.tasks.getD ti default) = true
  · have hgk := hgroup ti hti hat hgr
    unfold awaitAgent at hgk
    dsimp only [Id.run, pure, bind] at hgk
    simp only [hti, hst, Bool.not_true, Bool.false_eq_true, ↓reduceIte, hguard] at hgk
    exact hgk
  have hsolo : grouped (s.tasks.getD ti default) = false := Bool.eq_false_iff.mpr hgr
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
      · exact absurd hwi (invalid_of_idle hN hmem hw hsolo hwt)
      · exact hw
    refine hstill fun u hu hu' _ => ?_
    obtain rfl := hsame u hu hu'
    exact carried_held hrun hw (by rw [hstep])
      (heldStart_iff.mpr ⟨w, hwm, hwt, hwp, hwg, hwe, hwi, h.2.1.waiters w hwm⟩)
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
    simp only [hsolo, Bool.false_eq_true, ↓reduceIte]
    split
    · split
      · rename_i _ hany
        obtain ⟨o, ho, hm⟩ := List.any_eq_true.mp hany
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        refine hstill fun u hu hu' _ => ?_
        obtain rfl := hsame u hu hu'
        refine carried_owed hrun hw (by rw [hstep]) ?_ ⟨o, ho, hm.1.1.1, hm.1.1.2⟩
        unfold phaseAt; rw [hstep]; exact hnm
      · have h0 : ProgressEntry.Keeps ((start.task, start.place) :: P)
            { s, effects := [], «at» := at_, carry := start.groupReports } :=
          (ProgressEntry.Keeps.start h).mono fun x hx => List.mem_cons_of_mem _ hx
        have hx : ∀ x ∈ (start.task, start.place) :: P, x.1 ≠ (s.tasks.getD ti default).id →
            x ∈ P.filter (fun p => !(p.1 == start.task && p.2 == start.place)) := by
          intro x hm hn
          rcases List.mem_cons.mp hm with rfl | hm
          · exact absurd hid.symm hn
          · exact List.mem_filter.mpr ⟨hm, by simp [← hid, hn]⟩
        let st := enterReady { s, effects := [], «at» := at_, carry := start.groupReports }
          (s.tasks.getD ti default) step start.claim start.movedBack start.report start.reason default true start.failed
        have htasks : st.s.tasks = s.tasks := Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hnm
        have hwait : (st.s.tasks.getD ti default).wait = "" := by rw [htasks]; exact hw
        have hclear : clearOwedHandOffWait { st with carry := [] } ti 0 = { st with carry := [] } := by
          unfold clearOwedHandOffWait
          dsimp only
          simp only [hwait, bne_self_eq_false, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
        refine ⟨st, ?_, enterReady_agent_keeps h0 hlt rfl hrun hw (by rw [hstep]) (by rw [hstep])
          (by rw [hid, hat]; exact List.mem_cons_self) (fun hm _ => absurd hm hnm) hx _ _ _ _ _ _⟩
        change (clearOwedHandOffWait { st with carry := [] } ti 0).out = st.out
        rw [hclear]
    · exact ⟨_, rfl, hbusy ti step _ hlt hid hat hrun hw (by rw [hst, hok2]) hcl hnm⟩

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
  refine awaitAgent_keeps_with h hSM hbusy ?_
  intro ti hti hat hgr
  -- PROOF EXCEPTION (INFRA-3570 joins): t-progress-groups. A group head can wait for its agent without its own task
  -- waiting (`HeldChain.GH.reached`); a repeated hand-off then neither enters it nor gives it a move (`GH.cycle`).
  sorry

/-- info: 'Workflow.ProgressEvents.awaitAgent_keeps_with' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps_with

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

/-- The pull request's group settle needs a join in the affected task's line. -/
theorem groupEvent_has_join {s : State} {p : PullRequestEvent} (h : groupEvent s p = true) :
    ∃ lineStep ∈ (s.tasks.getD (taskIndex s.tasks p.task).1 default).line, lineStep.together = true := by
  unfold groupEvent at h
  exact grouped_has_join (Bool.and_eq_true_iff.mp h).2

/-- info: 'Workflow.ProgressEvents.groupEvent_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms groupEvent_has_join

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

/-- The serial refusal clears the task's wait before entering it again. A member refusal enters only the member and
cannot use this invariant. -/
private theorem endHold_keeps_with {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hlt : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hgroup : st.group = none)
    (reason : String) (worked : StepRecord) (hline : EntryLine (st.s.tasks.getD ti default).line) :
    ProgressEntry.Keeps P (endHold st ti reason worked) := by
  unfold endHold
  dsimp only [Id.run, pure, bind]
  simp only [hgroup, Option.isSome_none, Bool.false_eq_true, ↓reduceIte]
  generalize hT : st.s.tasks.getD ti default = T at hrun hstep hline ⊢
  have hTm : T ∈ st.s.tasks := hT ▸ getD_mem hlt
  have K1 : ProgressEntry.Keeps ((T.id, T.«at») :: P)
      { st with s.tasks := putTask st.s.tasks ti { T with wait := "", pass := T.pass + 1 } } :=
    putTask_keeps h hlt _ (by rw [hT]) (by rw [hT]) (by rw [hT])
      (fun hI => (invAt_iff.mp hI).1.noHolds.2.2.2.2.1 T hTm)
      (fun hp => absurd (hrun.symm.trans hp) running_ne_passed)
      (fun _ _ _ _ => ⟨⟨hrun, rfl⟩, hstep⟩) (fun x hx _ => List.mem_cons_of_mem _ hx)
      (Or.inl ⟨List.mem_cons_self, by dsimp only; decide⟩)
  refine emit_keeps (enter_keeps_with K1 (by simpa [putTask] using hlt) (getD_putTask_self hlt _) hrun rfl hstep
    List.mem_cons_self ?_ true default reason default hline) _
  intro x hx hne
  rcases List.mem_cons.mp hx with rfl | hx
  · exact absurd rfl hne
  · exact hx

theorem endHold_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hlt : ti < st.s.tasks.length) (hrun : (st.s.tasks.getD ti default).state = TaskRunning)
    (hstep : (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true)
    (hgroup : st.group = none)
    (reason : String) (worked : StepRecord) : ProgressEntry.Keeps P (endHold st ti reason worked) :=
  endHold_keeps_with h hlt hrun hstep hgroup reason worked (Or.inr groupEntry_keeps)

/-- **A pull request keeps the invariant within a fact**, given what the move on of a task that stands implementing
keeps. The event carries the pull request the fact's write left (`EventOK`), so the state's pull request reads as
before; the move on (`moveOn`), the held completion's end as work on main (`applyOnMain`: the move on, then a passed
head written, which the invariant does not read) or as a refusal (`endHold_keeps`), and the tell of another head
(`tellPullRequestAtAnotherHead`) do the rest. -/
theorem eventKeeps_pullRequest_with (e : Event) (s : State) (P : List (String × Int64))
    (hk : e.kind = EventPullRequest) (h : InvAt P s) (hok : EventOK s e) (hid : IdsPositive (step s e).2)
    (hmove : ∀ (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      st.s.tasks = s.tasks → ProgressEntry.Keeps P st → ti < st.s.tasks.length →
      standing (st.s.tasks.getD ti default) = Implementing → ProgressEntry.Keeps P (moveOn st ti c n w))
    (hscope : NoJoinedLines s ∨ GroupEntryKeeps)
    (hgroup : groupEvent s e.pullRequest = true → ∃ st : Stepping,
      pullRequestEvent s e.«at» e.pullRequest = (st.s, st.effects) ∧ ProgressEntry.Keeps P st) :
    InvAt (pendAfter P e) (step s e).1 := by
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
  split
  · rename_i hg
    have hq := (hQ _).mpr (hgroup hg)
    simpa only [pullRequestEvent, hg, ↓reduceIte, Id.run_bind, id_bind, id_pure, id_run] using hq
  split
  · exact hK _ h0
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
  rename_i hnotRun
  have hrun : (s.tasks.getD (taskIndex s.tasks e.pullRequest.task).1 default).state = TaskRunning := by
    simpa [bne_iff_ne] using hnotRun
  unfold releaseImplementation
  simp only [Id.run_bind, id_bind, id_pure, id_run, Stepping.out]
  split
  · exact hK _ h1
  split
  · split
    · split
      · -- the held completion's end as work on main: the move on, then the passed head written
        refine hK _ ?_
        unfold applyOnMain
        exact (hmove _ _ _ _ _ rfl h2 hlt hst).fr (fr_task _ _ _ rfl)
      · -- The serial gate already selected a running implementer.
        refine hK _ ?_
        exact endHold_keeps_with h1 hlt hrun (standing_implementing hst).2 rfl _ _
          (hscope.imp (fun hj => hj.getD _) id)
    · exact hK _ h1
  · split
    · split
      · exact hK _ (hmove _ _ _ _ _ rfl h2 hlt hst)
      · exact hK _ h1
    · split
      · exact hK _ (tellPullRequestAtAnotherHead_keeps h1 _ _ _)
      · exact hK _ h1

theorem eventKeeps_pullRequest_of
    (hmove : ∀ (P : List (String × Int64)) (st : Stepping) (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
      ProgressEntry.Keeps P st → ti < st.s.tasks.length → standing (st.s.tasks.getD ti default) = Implementing →
      ProgressEntry.Keeps P (moveOn st ti c n w)) :
    EventKeeps step EventPullRequest := by
  intro e s P hk h hok hid
  refine eventKeeps_pullRequest_with e s P hk h hok hid (fun st ti c n w _ => hmove P st ti c n w)
    (Or.inr groupEntry_keeps) ?_
  intro hg
  -- PROOF EXCEPTION (INFRA-3570 joins): t-progress-groups. `settleGroup` can enter a group whose first member waits
  -- for its agent (`HeldChain.GH.reached`). Reading only that place leaves no `IdleCarried`; widening `Carried` alone
  -- admits the cycle without a `NextMove` (`HeldChain.GH.cycle`).
  sorry

/--
info: 'Workflow.ProgressEvents.eventKeeps_pullRequest_with' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest_with

/-- info: 'Workflow.ProgressEvents.eventKeeps_delivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_delivered

/--
info: 'Workflow.ProgressEvents.awaitAgent_keeps_of' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms awaitAgent_keeps_of
/-- info: 'Workflow.ProgressEvents.endHold_keeps' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endHold_keeps
/--
info: 'Workflow.ProgressEvents.eventKeeps_pullRequest_of' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest_of

end Workflow.ProgressEvents
