import Cores.ProgressLine.Workflow.ProgressSettle
import Cores.ProgressLine.Workflow.C5

namespace ProgressLine
open _root_.Workflow

/-!
# A delivery, a hand-off and a pull request keep the invariant within a fact

INFRA-6532. `EventKeeps step k` (`Progress.lean`) for three kinds of core event, each reduced to what a move keeps
(`ProgressEntry`); `ProgressEventsWhole.lean` instantiates them.

- `EventDelivered` (`Step.lean:973-975`): the delivered owe closes; its task's run is open (`EventOK`), so an idle task
  it covered keeps its open run (`eventKeeps_delivered`).
- `EventAwaitAgent` (`awaitAgent`, `Step.lean:783-810`): the hand-off names a task that stands at its place running,
  waiting for nothing or for its agent, at a step that is no merge (`StartMatches`). Where the loop meets a valid held
  start of the task at its place in the generation, nothing changes, and that held start is the task's own: its
  validity reads the task waiting for its agent there, and no children hold it (`NoHolds`). Otherwise, where the agent
  is free, the hand-off ends the task's wait (LEGION's rule of 2026-12-18 08:34Z for #10082, which fixed the finding
  this proof made, planted as `Faults/HandOffKeepsWait.lean` and `Faults/OwedKeepsWait.lean`): an owe of the start
  stands (only the wait ends, the owe carried) or the start is entered as the release of a wait enters it
  (`enterReady`); where the agent is busy, the task waits for it on the held start `waitAgent` puts. Its start is
  dropped from the starts the fact owes (`awaitAgent_keeps_of`). No exclusion is read.
- `EventPullRequest` (`pullRequestEvent`, `Step.lean`): the event carries the pull request the fact's write left
  (`EventOK`), so only what it moves changes what the invariant reads; at a task that stands at its merge it may carry
  rule 2's answer instead, a new own pull request (open) or one merged into the issue's base. At a task that stands at
  its merge, rule 2 (`atMergePull`, LEGION 2026-12-18 23:44Z): the end of its open merge run where its pull request
  merged into the issue's base drops that run, and the task, idle there, is carried by that merge
  (`endMergeRun_keeps`); the tell of its merger; or the start of the merger on it, entered as any entry
  (`atMergePull_keeps`). A new pull request touches only the history of the one task that merges (`OneMerge`), which
  `atMergePull` leaves carried, entered or not idle (`atMergePull_keeps_new`). At a task that stands implementing, the
  move on (`moveOn`) and the tell of another head (`eventKeeps_pullRequest_of`).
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

/-- **A hand-off keeps the invariant within a fact**, given what the entry of a free start keeps (`enterReady`, after
the hand-off ends the task's wait) and what the wait of a busy one keeps (`waitAgent`). The task may wait for its agent
on no held start of the generation (a wait a re-admission carried): the free branch ends that wait, the busy branch
puts the task's held start, so no exclusion is read. -/
theorem awaitAgent_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {start : Owe}
    (h : InvAt P s) (hSM : StartMatches s start)
    (hfree : ∀ (ti : Nat) (step : LineStep), ti < s.tasks.length → (s.tasks.getD ti default).id = start.task →
      (s.tasks.getD ti default).«at» = start.place → (s.tasks.getD ti default).state = TaskRunning →
      stepAt (s.tasks.getD ti default) start.place = (step, true) →
      claimOf s (s.tasks.getD ti default) start.place = start.claim → step.phase ≠ Merging →
      ProgressEntry.Keeps (P.filter fun p => !(p.1 == start.task && p.2 == start.place))
        (enterReady
          { s := { s with tasks := putTask s.tasks ti { s.tasks.getD ti default with wait := "" } }, effects := [],
            «at» := at_ }
          { s.tasks.getD ti default with wait := "" } step start.claim start.movedBack start.report start.reason
          default true start.failed))
    (hbusy : ∀ (ti : Nat) (step : LineStep) (since : Core.Time), ti < s.tasks.length →
      (s.tasks.getD ti default).id = start.task → (s.tasks.getD ti default).«at» = start.place →
      (s.tasks.getD ti default).state = TaskRunning → stepAt (s.tasks.getD ti default) start.place = (step, true) →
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
  · -- the main path: no valid held start of the task stands; the task waits for nothing or on a wait of no use
    rename_i hr
    split
    · split
      · -- the agent is free and an owe of the start stands: the hand-off only ends the task's wait
        rename_i _ hany
        obtain ⟨o, ho, hm⟩ := List.any_eq_true.mp hany
        simp only [Bool.and_eq_true, beq_iff_eq] at hm
        have hstepU : stepAt { s.tasks.getD ti default with wait := "" }
            { s.tasks.getD ti default with wait := "" }.«at» = (step, true) := hstep
        refine ⟨{ ({ s, effects := [], «at» := at_ } : Stepping) with
          s.tasks := putTask s.tasks ti { s.tasks.getD ti default with wait := "" } }, rfl, ?_⟩
        refine putTask_keeps (ProgressEntry.Keeps.start h) hlt _ rfl rfl rfl
          (fun hI => hI.2.1.2.2.2.2.1 (s.tasks.getD ti default) hmem)
          (fun hp => absurd (hrun.symm.trans hp) running_ne_passed)
          (fun _ _ _ _ => Or.inl ⟨⟨hrun, rfl⟩, by rw [hstepU]⟩) (fun x hx hne => ?_) (Or.inr fun _ => ?_)
        · refine List.mem_filter.mpr ⟨hx, ?_⟩
          have : x.1 ≠ start.task := hid ▸ hne
          simp [this]
        · refine carried_owed hrun rfl (by rw [hstepU]) ?_ ⟨o, ho, hm.1.1.1, hm.1.1.2⟩
          unfold phaseAt; rw [hstepU]; exact hnm
      · exact ⟨_, rfl, hfree ti step hlt hid hat hrun (by rw [hst, hok2]) hcl hnm⟩
    · exact ⟨_, rfl, hbusy ti step _ hlt hid hat hrun (by rw [hst, hok2]) hcl hnm⟩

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

/-- A task that stands at its merge runs or passed, at a merge step of its line. -/
theorem standing_merging {t : Task} (h : standing t = Merging) :
    (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ (stepAt t t.«at»).2 = true ∧
      (stepAt t t.«at»).1.phase = Merging := by
  unfold standing at h
  by_cases hs : (t.state == TaskRunning || t.state == TaskPassed) = true
  · simp only [hs, ↓reduceIte] at h
    refine ⟨by simpa using hs, ?_⟩
    rcases hq : stepAt t t.«at» with ⟨step, ok⟩
    rw [hq] at h
    cases ok
    · simp [Admitted, Merging] at h
    · exact ⟨rfl, by simpa using h⟩
  · simp only [hs, Bool.false_eq_true, ↓reduceIte] at h
    exfalso
    split at h
    · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · split at h
        · exact absurd h (by decide)
        · exact absurd h (by decide)

/-- A change of the open runs alone, to a part of them: each idle task outside `P` that an open run carried is carried
in `b` (`IdleCarried`). The contract reads the open runs only through bounds that every open run meets. -/
theorem core_openRuns {P : List (String × Int64)} {a b : State} (h : ProgressEntry.Core P a)
    (hS : ProgressEntry.Same a { b with openRuns := a.openRuns }) (hsub : ∀ r ∈ b.openRuns, r ∈ a.openRuns)
    (htk : b.tasks = a.tasks)
    (hrun : ∀ u ∈ a.tasks, Idle u → (u.id, u.«at») ∉ P → OpenRunAt a u → IdleCarried b u) :
    ProgressEntry.Core P b := by
  obtain ⟨-, -, h6, h7, h8, h9⟩ := h.contract.parts
  have ht : b.tasks.map view = a.tasks.map view := hS.tasks
  have e0 : b.owed = a.owed := hS.owed
  have e2 : b.runs = a.runs := hS.runs
  have e3 : b.generation = a.generation := hS.generation
  have e4 : b.entries = a.entries := hS.entries
  refine ⟨contract0_tasks h.contract ht hS.known (hS.waiters ▸ h6) ?_ ?_ ?_, ?_, ?_, ?_⟩
  · intro o ho r hr h1 h2 h3 h4
    rw [e3]
    exact h7 o (e0 ▸ ho) r (hsub r hr) h1 h2 h3 h4
  · refine ⟨fun r hr hp => ?_, fun o ho => ?_⟩
    · rw [e2, e4]
      exact h8.1 r (hsub r hr) hp
    · rw [e2, e4]
      exact h8.2 o (e0 ▸ ho)
  · intro r hr u hu h1 h2 h3 h4
    rw [e3]
    exact h9 r (hsub r hr) u (e2 ▸ hu) h1 h2 h3 h4
  · exact noHolds_tasks ht hS.waiters hS.lingers hS.beneath hS.resting hS.children h.noHolds
  · refine ledger_mk (fun u hu => Ledger.always h.ledger u (htk ▸ hu)) fun u hu hp => ?_
    have hu' : u ∈ a.tasks := htk ▸ hu
    refine carried_of (Ledger.carried h.ledger u hu' hp) rfl hS.attests hS.prState hS.prBase hS.closeHeld ?_ ?_
    · intro hi hic
      exact idleCarried_of hic rfl hS.prState hS.prBase
        (fun ho => Or.inl (startOwed_of ho rfl fun o hm _ _ => e0 ▸ hm)) (fun hr => hrun u hu' hi hp hr)
    · intro _ _ hh
      rw [heldStart_iff] at hh ⊢
      obtain ⟨w, hw, hW⟩ := hh
      exact ⟨w, hS.waiters ▸ hw, heldW_of hW rfl hS.generation hS.architect ht⟩
  · exact occupants_tasks ht hS.running h.occupants

/-- The drop of the open run `r` keeps the invariant where each idle task of `r`'s task stands at a merge whose pull
request merged into the issue's base (`IdleCarried`'s merge case). -/
theorem dropRun_keeps {P : List (String × Int64)} {E : Stepping} (h : ProgressEntry.Keeps P E) (r : OpenRun)
    (hc : (E.s.tasks.map (·.id)).Nodup → ∀ u ∈ E.s.tasks, Idle u → u.id = r.task →
      phaseAt u = Merging ∧ u.pullState = PullRequestMerged ∧ u.pullMergedIntoIssueBase = true) :
    ProgressEntry.Keeps P { E with s.openRuns := E.s.openRuns.filter (· != r) } := by
  refine h.step (ProgressEntry.grows_of_eq rfl rfl) fun hI => Or.inr ?_
  have hC := (invAt_iff.mp hI).1
  refine core_openRuns hC (by same_rfl) (fun x hx => (List.mem_filter.mp hx).1) rfl ?_
  intro u hu hidle _ ⟨r', hr', h1, h2, h3⟩
  by_cases hrr : r' = r
  · subst hrr
    exact Or.inr (Or.inr (Or.inr (Or.inl (hc hC.contract.nodup u hu hidle h1.symm))))
  · exact Or.inr (Or.inl ⟨r', List.mem_filter.mpr ⟨hr', by simpa using hrr⟩, h1, h2, h3⟩)

theorem grows_endMergeRun (st : Stepping) (r : OpenRun) : ProgressEntry.Grows st (endMergeRun st r) := by
  unfold endMergeRun
  dsimp only
  have h1 : ProgressEntry.Grows st (if r.entry > 0 then
      mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry) Core.RunEnd else st) := by
    split
    · exact ProgressEntry.grows_mootOwed _ _ _
    · exact ProgressEntry.Grows.refl _
  exact (h1.trans (ProgressEntry.grows_emit _ _)).trans (ProgressEntry.grows_of_eq rfl rfl)

/-- A scalar merged pull request need not be the idle merge task's own pull request. -/
def scalarMergeTask : Task :=
  { (default : Task) with
    id := "merge", state := TaskRunning, «at» := 1,
    line := [{ (default : LineStep) with phase := Merging, role := Merger }],
    pullState := PullRequestOpen }

def scalarMergeState : State :=
  { (default : State) with
    tasks := [scalarMergeTask],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

/-- The scalar facts read by the old caller do not imply the merge task's own pull-request facts. -/
theorem endMergeRun_scalar_not_task_cx :
    scalarMergeTask ∈ scalarMergeState.tasks ∧ Idle scalarMergeTask ∧ phaseAt scalarMergeTask = Merging ∧
      scalarMergeState.pullRequest.state = PullRequestMerged ∧
      scalarMergeState.pullRequest.mergedIntoIssueBase = true ∧
      (scalarMergeTask.pullState ≠ PullRequestMerged ∨ scalarMergeTask.pullMergedIntoIssueBase = false) := by
  decide +kernel

/-- The end of the merge run `r` of the task `T` keeps the invariant where `T`, idle, stands at a merge whose pull
request merged into the issue's base: the owes it withdraws are of `r`'s task, role and entry, whose run is open
(`OwesApart`), and its drop of `r` leaves `T` carried by the merge (`dropRun_keeps`). -/
theorem endMergeRun_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {T : Task}
    {r : OpenRun} (hr : openMergeRun st.s T = some r) (hTm : T ∈ st.s.tasks)
    (hT : Idle T → phaseAt T = Merging ∧ T.pullState = PullRequestMerged ∧
      T.pullMergedIntoIssueBase = true) :
    ProgressEntry.Keeps P (endMergeRun st r) := by
  rcases h with hb | hI
  · exact Or.inl (hb.grows (grows_endMergeRun st r))
  have hc := (invAt_iff.mp hI).1
  have hrm : r ∈ st.s.openRuns := List.mem_of_find?_eq_some hr
  have hrp := List.find?_some hr
  simp only [Bool.and_eq_true, beq_iff_eq] at hrp
  obtain ⟨⟨⟨hrt, hrpl⟩, -⟩, hrg⟩ := hrp
  have hcT : (st.s.tasks.map (·.id)).Nodup → ∀ u ∈ st.s.tasks, Idle u → u.id = r.task →
      phaseAt u = Merging ∧ u.pullState = PullRequestMerged ∧
        u.pullMergedIntoIssueBase = true := by
    intro hN u hu hidle hid
    have hu : u = T := C5Frames.eq_of_ids_nodup hN hu hTm (hid.trans hrt)
    subst hu
    exact hT hidle
  unfold endMergeRun
  dsimp only
  split
  · rename_i hpos
    have h1 : ProgressEntry.Keeps P (mootOwed st (fun o => o.task == r.task && o.role == r.role && o.entry == r.entry)
        Core.RunEnd) := by
      refine mootOwed_keeps (Or.inr hI) _ _ ?_
      intro o ho hm u _ hid hat _
      right
      simp only [Bool.and_eq_true, beq_iff_eq] at hm
      obtain ⟨⟨hmt, hmr⟩, hme⟩ := hm
      have hap := hc.contract.apart o ho r hrm hmt.symm hmr.symm hme.symm hpos
      exact ⟨r, hrm, by rw [hid, hmt], by rw [hat, hap.1], hap.2⟩
    rw [mootOwed_eq] at h1 ⊢
    exact dropRun_keeps (emit_keeps h1 _) r hcT
  · exact dropRun_keeps (emit_keeps (Or.inr hI) _) r hcT

/-- Rule 2 at a pull request of a task that stands at its merge (`atMergePull`) keeps the invariant: the end of its open
merge run where the pull request merged into the issue's base (the task, idle, then carried by that merge), the tell
of its merger, or the start of the merger on it, entered as any entry (`enter_keeps`). -/
theorem atMergePull_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) {ti : Nat}
    (hi : ti < st.s.tasks.length) (hstand : standing (st.s.tasks.getD ti default) = Merging) (pr : PullRequest)
    (hpr : st.s.pullRequest = pr) :
    ProgressEntry.Keeps P (atMergePull st (st.s.tasks.getD ti default) pr) := by
  obtain ⟨-, hok, hph⟩ := standing_merging hstand
  have hTm : st.s.tasks.getD ti default ∈ st.s.tasks := ProgressEntry.getD_mem hi
  generalize hT : st.s.tasks.getD ti default = T at hok hph hTm ⊢
  unfold atMergePull
  split
  · rename_i r hr
    split
    · rename_i hmb
      simp only [Bool.and_eq_true, beq_iff_eq] at hmb
      refine endMergeRun_keeps h hr hTm fun _ => ⟨hph, by rw [hpr]; exact hmb.1, by rw [hpr]; exact hmb.2⟩
    · split
      · exact emit_keeps h _
      · exact h
  · split
    · rename_i hgo
      simp only [Bool.and_eq_true, beq_iff_eq] at hgo
      obtain ⟨⟨-, hrun⟩, hw⟩ := hgo
      refine enter_keeps (h.mono fun x hx => List.mem_cons_of_mem (T.id, T.«at») hx) hi hT hrun hw hok
        List.mem_cons_self ?_ false default "" default
      intro x hx hne
      rcases List.mem_cons.mp hx with rfl | hx
      · exact absurd rfl hne
      · exact hx
    · exact h

/-- A task at a merge step merges (`merges`): the step it stands at is a step of its line. -/
theorem merges_of_phaseAt {u : Task} (h : phaseAt u = Merging) : merges u = true := by
  unfold phaseAt stepAt at h
  split at h
  · exact absurd h (by decide)
  · unfold merges
    rw [List.any_eq_true]
    generalize (u.«at» - 1).toNatClampNeg = k at h
    rw [List.getD_eq_getElem?_getD] at h
    rcases hx : u.line[k]? with _ | x
    · rw [hx] at h
      exact absurd h (by decide)
    · rw [hx] at h
      exact ⟨x, List.mem_of_getElem? hx, by simpa using h⟩

/-- `Carried` in a state `b` that keeps the plan's attesting and the held starts, where an idle task meets the merge's
clause and stays carried. -/
theorem carried_with {a b : State} {u : Task} (h : Carried a u) (hat : b.attests = a.attests)
    (hheld : (∃ i, HeldStart a u i) → ∃ i, HeldStart b u i)
    (hidle : Idle u → IdleCarried a u →
      (phaseAt u = Merging → u.pullState = PullRequestMerged →
        u.pullMergedIntoIssueBase = true ∨ b.closeHeld = true) ∧ IdleCarried b u) : Carried b u := by
  obtain ⟨c1, c2, c3, c4, c5, c6, -, c8, c9⟩ := h
  exact ⟨c1, c2, c3, fun x => by rw [hat]; exact c4 x, c5, c6, fun hi => (hidle hi (c8 hi)).1,
    fun hi => (hidle hi (c8 hi)).2, fun hr hw => hheld (c9 hr hw)⟩

/-- A write of the state's pull request keeps the invariant where every task at a merge step is exempt: no other task's
history reads the pull request. -/
theorem core_pr {P Q : List (String × Int64)} {a : State} (h : ProgressEntry.Core P a) (pr : PullRequest)
    (hPQ : ∀ x ∈ P, x ∈ Q) (hm : ∀ u ∈ a.tasks, phaseAt u = Merging → (u.id, u.«at») ∈ Q) :
    ProgressEntry.Core Q { a with pullRequest := pr } where
  contract := contract0_of h.contract rfl rfl rfl rfl rfl rfl rfl rfl
  noHolds := noHolds_tasks rfl rfl rfl rfl rfl rfl h.noHolds
  ledger := by
    refine ledger_mk (fun u hu => Ledger.always h.ledger u hu) fun u hu hq => ?_
    have hnm : phaseAt u ≠ Merging := fun hp => hq (hm u hu hp)
    refine carried_with (Ledger.carried h.ledger u hu fun hp => hq (hPQ _ hp)) rfl (fun hh => ?_)
      (fun _ hic => ⟨fun hp => absurd hp hnm, ?_⟩)
    · rw [heldStart_iff] at hh ⊢
      obtain ⟨w, hw, hW⟩ := hh
      exact ⟨w, hw, heldW_of hW rfl rfl rfl rfl⟩
    · rcases hic with h1 | h1 | h1 | ⟨hp, -⟩ | h1
      · exact Or.inl h1
      · exact Or.inr (Or.inl h1)
      · exact Or.inr (Or.inr (Or.inl h1))
      · exact absurd hp hnm
      · exact Or.inr (Or.inr (Or.inr (Or.inr h1)))
  occupants := occupants_tasks rfl rfl h.occupants

/-- The end of a merge run writes the owed starts, the counter and the open runs alone. -/
theorem endMergeRun_s (st : Stepping) (r : OpenRun) :
    ∃ ow L ors, (endMergeRun st r).s = { st.s with owed := ow, lastEffect := L, openRuns := ors } := by
  unfold endMergeRun
  dsimp only
  split
  · rw [mootOwed_eq]
    exact ⟨_, _, _, rfl⟩
  · exact ⟨_, _, _, rfl⟩

/-- Rule 2 at a task that stands at its merge keeps the invariant also where the event carries a pull request the state
does not hold (LEGION 2026-12-18 23:44Z): a new own pull request (open), or one merged into the issue's base. The
write of the pull request touches only the history of the task at its merge, the one task that merges (`OneMerge`);
exempt while `atMergePull` runs, it is then carried: by its open merge run where the tell leaves it, by the merge into
the base where the run ends or no run stands, or it is entered (`enter_keeps`), or it is not idle. -/
theorem atMergePull_keeps_new {P : List (String × Int64)} {s : State} (hI : InvAt P s) {ti : Nat}
    (hi : ti < s.tasks.length) (hstand : standing (s.tasks.getD ti default) = Merging) (pr : PullRequest)
    (hpr : pr.state = PullRequestOpen ∨ pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = true)
    (at_ : Core.Time) :
    ProgressEntry.Keeps P
      (atMergePull { s := { s with pullRequest := pr }, effects := [], «at» := at_ } (s.tasks.getD ti default) pr) := by
  have hc := (invAt_iff.mp hI).1
  have hN := hc.contract.nodup
  obtain ⟨-, hok, hph⟩ := standing_merging hstand
  have hTm : s.tasks.getD ti default ∈ s.tasks := ProgressEntry.getD_mem hi
  generalize hT : s.tasks.getD ti default = T at hok hph hTm ⊢
  have hmT : merges T = true := merges_of_phaseAt hph
  -- the task at its merge exempt, the pull request written
  have hA : ProgressEntry.Keeps ((T.id, T.«at») :: P)
      { s := { s with pullRequest := pr }, effects := [], «at» := at_ } := by
    refine Or.inr (invAt_iff.mpr ⟨core_pr hc pr (fun x hx => List.mem_cons_of_mem _ hx) fun u hu hp => ?_,
      (invAt_iff.mp hI).2⟩)
    have hu' : u = T :=
      C5Frames.eq_of_ids_nodup hN hu hTm (hc.contract.parts.1.2.2.1.1 u hu T hTm (merges_of_phaseAt hp) hmT)
    subst hu'
    exact List.mem_cons_self
  by_cases hTP : (T.id, T.«at») ∈ P
  · have hK : ProgressEntry.Keeps P { s := { s with pullRequest := pr }, effects := [], «at» := at_ } :=
      hA.mono fun x hx => by
        rcases List.mem_cons.mp hx with rfl | hx
        · exact hTP
        · exact hx
    rw [← hT]
    exact atMergePull_keeps hK hi hstand pr rfl
  have hCT : Carried s T := Ledger.carried hc.ledger T hTm hTP
  have hPQ : ∀ x ∈ (T.id, T.«at») :: P, x.1 ≠ T.id → x ∈ P := fun x hx hne => by
    rcases List.mem_cons.mp hx with rfl | hx
    · exact absurd rfl hne
    · exact hx
  have hcar : ∀ b : State, b.attests = s.attests → b.agentWaiters = s.agentWaiters → b.generation = s.generation →
      b.ownArchitect = s.ownArchitect → b.tasks = s.tasks →
      (Idle T → (phaseAt T = Merging → T.pullState = PullRequestMerged →
        T.pullMergedIntoIssueBase = true ∨ b.closeHeld = true) ∧ IdleCarried b T) → Carried b T := by
    intro b ha hw hg ho ht hidle
    refine carried_with hCT ha (fun hh => ?_) (fun hi _ => hidle hi)
    rw [heldStart_iff] at hh ⊢
    obtain ⟨w, hwm, hW⟩ := hh
    exact ⟨w, by rw [hw]; exact hwm, heldW_of hW rfl hg ho (by rw [ht])⟩
  unfold atMergePull
  split
  · rename_i r hr
    have hrm : r ∈ s.openRuns := List.mem_of_find?_eq_some hr
    have hrp := List.find?_some hr
    simp only [Bool.and_eq_true, beq_iff_eq] at hrp
    obtain ⟨⟨⟨hrt, hrpl⟩, -⟩, hrg⟩ := hrp
    split
    · rename_i hmb
      simp only [Bool.and_eq_true, beq_iff_eq] at hmb
      have hE := endMergeRun_keeps hA hr hTm fun _ => ⟨hph, hmb.1, hmb.2⟩
      obtain ⟨ow, L, ors, hs⟩ := endMergeRun_s { s := { s with pullRequest := pr }, effects := [], «at» := at_ } r
      refine hE.discharge (by rw [hs]; exact hTm) (fun _ => ?_) hPQ
      rw [hs]
      exact hcar _ rfl rfl rfl rfl rfl fun _ =>
        ⟨fun _ _ => Or.inl hmb.2, Or.inr (Or.inr (Or.inr (Or.inl ⟨hph, hmb.1, hmb.2⟩)))⟩
    · split
      · rename_i hop
        have hop' : pr.state = PullRequestOpen := by simpa using hop
        refine emit_keeps (hA.discharge hTm (fun _ => hcar _ rfl rfl rfl rfl rfl fun _ =>
          ⟨fun _ hm => ?_, Or.inr (Or.inl ⟨r, hrm, hrt, hrpl, hrg⟩)⟩) hPQ) _
        exact absurd (hop'.symm.trans hm) (by decide)
      · rename_i hmb hop
        exfalso
        rcases hpr with h | h
        · exact hop (by simp [h])
        · exact hmb (by simp [h.1, h.2])
  · split
    · rename_i hgo
      simp only [Bool.and_eq_true, beq_iff_eq] at hgo
      obtain ⟨⟨-, hrun⟩, hw⟩ := hgo
      exact enter_keeps hA hi hT hrun hw hok List.mem_cons_self hPQ false default "" default
    · rename_i hgo
      refine hA.discharge hTm (fun _ => hcar _ rfl rfl rfl rfl rfl fun hidle => ?_) hPQ
      rcases hpr with hop | hmb
      · exfalso
        apply hgo
        simp [hop, hidle.1, hidle.2]
      · exact ⟨fun _ _ => Or.inl hmb.2, Or.inr (Or.inr (Or.inr (Or.inl ⟨hph, hmb.1, hmb.2⟩)))⟩

/-- **A pull request keeps the invariant within a fact**, given what the move on of a task that stands implementing
keeps. The event carries the pull request the fact's write left (`EventOK`), so the state's pull request reads as
before, but at a task that stands at its merge, where it may carry rule 2's answer, a new own pull request or one merged
into the issue's base. At a task at its merge, rule 2 (`atMergePull_keeps`, `atMergePull_keeps_new`); else the move on
(`moveOn`) and the tell of another head (`tellPullRequestAtAnotherHead`) do the rest. -/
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
  have hpr' := hpr hown'
  generalize hti : taskIndex s.tasks e.pullRequest.task = q at hpr' ⊢
  obtain ⟨ti, found⟩ := q
  dsimp only at hpr' ⊢
  split
  · rename_i hm
    have hm' : found = true ∧ standing (s.tasks.getD ti default) = Merging := by simpa using hm
    rw [hm'.1] at hti
    have hltm : ti < s.tasks.length := by
      have := (C5Frames.taskIndex_found (show (taskIndex s.tasks e.pullRequest.task).2 = true by rw [hti])).1
      rwa [hti] at this
    rcases hpr' with ⟨hps, hpb⟩ | ⟨-, hnew⟩
    · have h1 : ProgressEntry.Keeps P
          { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := e.«at» } :=
        h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
          (ProgressEntry.grows_of_eq rfl rfl)
      exact ⟨_, rfl, atMergePull_keeps h1 hltm hm'.2 _ rfl⟩
    · exact ⟨_, rfl, atMergePull_keeps_new h hltm hm'.2 _ hnew _⟩
  rename_i hnm
  obtain ⟨hps, hpb⟩ : e.pullRequest.pullRequest.state = s.pullRequest.state ∧
      e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase := by
    rcases hpr' with hq | ⟨hm2, -⟩
    · exact hq
    · exact absurd hm2 hnm
  have h1 : ProgressEntry.Keeps P
      { s := { s with pullRequest := e.pullRequest.pullRequest }, effects := [], «at» := e.«at» } :=
    h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
  have h2 : ProgressEntry.Keeps P
      { s := { s with pullRequest := e.pullRequest.pullRequest, movedAt := e.«at» }, effects := [], «at» := e.«at» } :=
    h0.frame ⟨rfl, rfl, rfl, rfl, hps, hpb, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
      (ProgressEntry.grows_of_eq rfl rfl)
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

/-- info: 'ProgressLine.Workflow.ProgressEvents.eventKeeps_delivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_delivered

/-- info: 'ProgressLine.Workflow.ProgressEvents.awaitAgent_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms awaitAgent_keeps_of
/--
info: 'ProgressLine.Workflow.ProgressEvents.eventKeeps_pullRequest_of' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms eventKeeps_pullRequest_of
/-- info: 'ProgressLine.Workflow.ProgressEvents.standing_merging' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms standing_merging
/-- info: 'ProgressLine.Workflow.ProgressEvents.core_openRuns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_openRuns
/-- info: 'ProgressLine.Workflow.ProgressEvents.dropRun_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms dropRun_keeps
/-- info: 'ProgressLine.Workflow.ProgressEvents.endMergeRun_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endMergeRun_keeps
/-- info: 'ProgressLine.Workflow.ProgressEvents.atMergePull_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms atMergePull_keeps
/-- info: 'ProgressLine.Workflow.ProgressEvents.merges_of_phaseAt' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms merges_of_phaseAt
/-- info: 'ProgressLine.Workflow.ProgressEvents.core_pr' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_pr
/-- info: 'ProgressLine.Workflow.ProgressEvents.atMergePull_keeps_new' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms atMergePull_keeps_new

end Workflow.ProgressEvents

end ProgressLine
