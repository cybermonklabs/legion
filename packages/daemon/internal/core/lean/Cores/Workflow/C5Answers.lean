import Cores.Workflow.C5

/-!
# C5: what an `AwaitAgent` and a `Delivered` must emit

`C5.lean` states, of these two events, only what they may not do: `OpenOnce` pairs each `Open` with a trigger,
`CloseOnlyAtOutcome` lets a `Close` come only at an outcome, and `AwaitAgentOpensOneStart` lets an `AwaitAgent` open at
most one obligation. A step that does nothing at both events meets all three. This module states what they must do,
from `doc.go`:

- `AwaitAgentHoldsStart` (`await_agent_holds_start`, `doc.go:389-398`): where the start's task runs at the start's
  place on the start's step and claim, and no held start of that task, place and generation is still valid, the step
  holds the start: an `await_agent` of the start's task, place, role, claim and phase, and exactly one `Open`, that
  `await_agent`'s start obligation for the issue's architect, with the start bound.
- `DeliveredCloses` (`delivered_closes`, `doc.go:372-373`): a `Delivered` closes, as delivered, the step obligation of
  the owed task its `Effect` names and drops the task from `Owed`; an `Effect` no owed task holds changes nothing.

`Faults/SilentAnswers.lean` refutes both with the step that is silent at these two events.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- C5 at an `AwaitAgent` (`doc.go:389-398`, and "await_agent", `doc.go:280-284,301-305`): where the start's task runs
at the start's place, its step there is the start's role and phase on the start's claim, and no core-owned held start
of that task, place and generation is still valid, the step holds the start: one `await_agent` of the start's task,
place, role, claim and phase, and exactly one `Open`, the start obligation of that `await_agent` (kind `start`, its
episode the `await_agent`'s id), for the issue's architect, with the start bound. The state's task ids are distinct
(`C5Frames.DistinctTasks`, the State's input contract). -/
def AwaitAgentHoldsStart (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventAwaitAgent → C5Frames.DistinctTasks s →
    ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place → t.state = TaskRunning →
      (stepAt t t.«at»).2 = true → (stepAt t t.«at»).1.role = e.agentStart.role →
      (stepAt t t.«at»).1.phase = e.agentStart.phase → claimOf s t t.«at» = e.agentStart.claim →
      (∀ w ∈ s.agentWaiters, w.generation = s.generation → w.task = t.id → w.place = t.«at» →
        w.episode = 0 ∨ staleWait s w ≠ "") →
      ((stepFn s e).2.filter (·.kind == EffectOpen)).length = 1 ∧
      ∃ g ∈ (stepFn s e).2, ∃ f ∈ (stepFn s e).2, g.kind = EffectAwaitAgent ∧ g.owe.task = t.id ∧
        g.owe.place = t.«at» ∧ g.owe.role = e.agentStart.role ∧ g.owe.claim = e.agentStart.claim ∧
        g.owe.phase = e.agentStart.phase ∧ f.kind = EffectOpen ∧ f.open.kind = "start" ∧ f.open.episode = g.id ∧
        f.open.owner = s.owner ∧ f.open.workLimit = Core.StartBound

/-- A busy agent's wait, after effects that open nothing, opens exactly one obligation: the start obligation of its
`await_agent`, which holds the start. -/
theorem waitAgent_holds (q : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) {R P C O}
    (hR : step.role = R) (hC : start.claim = C) (hP : step.phase = P) (hO : q.s.owner = O)
    (hq : ∀ x ∈ q.effects, x.kind = EffectMoot) :
    ((waitAgent q t step start since).effects.filter (·.kind == EffectOpen)).length = 1 ∧
    ∃ g ∈ (waitAgent q t step start since).effects, ∃ f ∈ (waitAgent q t step start since).effects,
      g.kind = EffectAwaitAgent ∧ g.owe.task = t.id ∧ g.owe.place = t.«at» ∧ g.owe.role = R ∧ g.owe.claim = C ∧
      g.owe.phase = P ∧ f.kind = EffectOpen ∧ f.open.kind = "start" ∧ f.open.episode = g.id ∧ f.open.owner = O ∧
      f.open.workLimit = Core.StartBound := by
  have hsm := startMoots_mootAgentTask q t.id Core.EntrySuperseded
  generalize hmid : mootAgentTask q t.id Core.EntrySuperseded = mid at hsm
  obtain ⟨l, hl, hlk⟩ := hsm.effects
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  rw [hl]
  refine ⟨?_, _, List.mem_append_left _ (List.mem_append_right _ (List.mem_singleton_self _)), _,
    List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl, rfl, hR, hC, hP, rfl, rfl, rfl,
    hsm.owner.trans hO, rfl⟩
  have h0 : (q.effects ++ l).filter (·.kind == EffectOpen) = [] := by
    rw [List.filter_eq_nil_iff]
    intro x hx
    rcases List.mem_append.mp hx with hx | hx
    · rw [hq x hx]; decide
    · rw [(hlk x hx).1]; decide
  rw [List.filter_append, List.filter_append, h0]
  simp [EffectAwaitAgent, EffectOpen]

/-- A loop with an early return whose every pass from nothing hands on nothing returns nothing. -/
theorem forIn_never_some {α β γ : Type} : ∀ (l : List α) (b0 : β) (f : α → Option γ × β → Id (ForInStep (Option γ × β))),
    (∀ a ∈ l, ∀ b, ∃ b', f a (none, b) = ForInStep.yield (none, b')) →
    (forIn (m := Id) l ((none : Option γ), b0) f).1 = none
  | [], _, _, _ => rfl
  | a :: l, b0, f, hf => by
    rw [List.forIn_cons]
    obtain ⟨b', hb'⟩ := hf a List.mem_cons_self b0
    rw [hb']
    exact forIn_never_some l b' f fun x hx b => hf x (List.mem_cons_of_mem _ hx) b

theorem await_agent_holds_start : AwaitAgentHoldsStart step := by
  intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  rw [step_awaitAgent_eq he]
  obtain ⟨n, hn, htn⟩ := List.getElem_of_mem ht
  have hgetD : s.tasks.getD n default = t := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, htn]
    rfl
  have hti : taskIndex s.tasks e.agentStart.task = (n, true) := by
    have := C5Frames.taskIndex_nodup hd hn
    rw [hgetD, hid] at this
    exact this
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  rw [hti]
  dsimp only
  rw [hgetD, ← hat]
  simp only [hok, hrun, hrole, hphase, hclaim, bne_self_eq_false, Bool.not_true, Bool.false_or, Bool.or_false,
    Bool.false_eq_true, ↓reduceIte]
  split
  · rename_i r hr
    rw [forIn_never_some _ _ _ ?_] at hr
    · cases hr
    intro w hw b
    dsimp only
    split
    · exact ⟨_, rfl⟩
    rename_i hg
    simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hg
    obtain ⟨⟨hgen, htask⟩, hplace⟩ := hg
    have hv : (w.episode != 0 && invalidAgentWait s w == "") = false := by
      rcases hfree w hw hgen htask hplace with h0 | hs
      · simp [h0]
      · rw [← staleWait_eq] at *
        simp [hs]
    rw [hv]
    simp only [Bool.false_eq_true, ↓reduceIte]
    split <;> exact ⟨_, rfl⟩
  · apply waitAgent_holds
    · exact hrole
    · rfl
    · exact hphase
    · exact (keeps_forgetRunningAgent _ _).owner.trans (by rw [mootOwed_eq])
    · intro x hx
      rw [(keeps_forgetRunningAgent _ _).effects, mootOwed_eq] at hx
      simp only [List.nil_append] at hx
      exact (mem_emitted_moot hx).1

/-- C5 at a `Delivered` (`doc.go:372-373`, and "close", `doc.go:308-310`): where an owed task holds the delivered
`Effect`, the step closes, as delivered, that task's step obligation (its subject, its episode the `Effect`) and drops
it from `Owed`; where none holds it, the step changes nothing. -/
def DeliveredCloses (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventDelivered →
    (∀ o ∈ s.owed, o.effect = e.effect →
      (∃ f ∈ (stepFn s e).2, f.kind = EffectClose ∧ f.close.kind = ObligationStep ∧ f.close.episode = o.effect ∧
        f.close.outcome = Core.Delivered ∧ f.close.subject = subjectOf s.issue o.task o.place o.role o.entry) ∧
      ∀ o' ∈ (stepFn s e).1.owed, o'.effect ≠ e.effect) ∧
    ((∀ o ∈ s.owed, o.effect ≠ e.effect) → stepFn s e = (s, []))

theorem step_delivered_eq {s : State} {e : Event} (he : e.kind = EventDelivered) :
    step s e = ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered).effects) := by
  simp [step, he, EventReport, EventDelivered]

theorem delivered_closes : DeliveredCloses step := by
  intro s e he
  rw [step_delivered_eq he, closeOwed_eq]
  dsimp only
  refine ⟨fun o ho hoe => ⟨?_, fun o' ho' => ?_⟩, fun hno => ?_⟩
  · have hm : o ∈ s.owed.filter (fun o => o.effect == e.effect) := List.mem_filter.mpr ⟨ho, by simp [hoe]⟩
    obtain ⟨f, hf, hfe⟩ := emitted_mem (mk := closeOf s.issue Core.Delivered) (last := s.lastEffect) hm
    refine ⟨f, by simpa using hf, ?_⟩
    rw [hfe]
    exact ⟨rfl, rfl, rfl, rfl, rfl⟩
  · have := (List.mem_filter.mp ho').2
    simpa using this
  · have hf : s.owed.filter (fun o => o.effect == e.effect) = [] :=
      List.filter_eq_nil_iff.mpr fun o ho => by simp [hno o ho]
    have hf' : s.owed.filter (fun o => !(o.effect == e.effect)) = s.owed :=
      List.filter_eq_self.mpr fun o ho => by simp [hno o ho]
    simp only [hf, hf', emitted, lastAfter, List.append_nil]

namespace C5Witness

/-- Task `a`'s owed implementer step, effect 9, delivered. -/
def deliveredNine : Event := NewDelivered 300 9

end C5Witness

/-- The hypotheses of `AwaitAgentHoldsStart` hold of the copy's coverage state: task `a` runs its implementer step at
place 2 on claim `i`, and no start is held. -/
theorem await_agent_holds_coverage :
    C5Frames.DistinctTasks (C5Witness.at_ 2) ∧
    ((C5Witness.at_ 2).tasks.getD 0 default).id = C5Witness.implStart.task ∧
    ((C5Witness.at_ 2).tasks.getD 0 default).«at» = C5Witness.implStart.place ∧
    ((C5Witness.at_ 2).tasks.getD 0 default).state = TaskRunning ∧
    (stepAt ((C5Witness.at_ 2).tasks.getD 0 default) ((C5Witness.at_ 2).tasks.getD 0 default).«at»).1.role =
      C5Witness.implStart.role ∧
    claimOf (C5Witness.at_ 2) ((C5Witness.at_ 2).tasks.getD 0 default)
      ((C5Witness.at_ 2).tasks.getD 0 default).«at» = C5Witness.implStart.claim ∧
    (C5Witness.at_ 2).agentWaiters = [] := by
  unfold C5Frames.DistinctTasks
  decide +kernel

/-- The hypothesis of `DeliveredCloses`' first clause holds of the copy's coverage state: the implementer's step is
owed by effect 9. -/
theorem delivered_closes_coverage :
    ∃ o ∈ (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")).owed,
      o.effect = C5Witness.deliveredNine.effect := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.await_agent_holds_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms await_agent_holds_start
/-- info: 'Workflow.delivered_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivered_closes
/-- info: 'Workflow.await_agent_holds_coverage' depends on axioms: [propext] -/
#guard_msgs in #print axioms await_agent_holds_coverage
/-- info: 'Workflow.delivered_closes_coverage' does not depend on any axioms -/
#guard_msgs in #print axioms delivered_closes_coverage

end Workflow
