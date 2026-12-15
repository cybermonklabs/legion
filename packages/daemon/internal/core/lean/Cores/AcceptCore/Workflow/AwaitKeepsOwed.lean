import Cores.AcceptCore.Workflow.AwaitTransport

/-!
# An `AwaitAgent` that holds the start but leaves the superseded owed task owed

doc.go:393-395: where an `AwaitAgent` takes its start, "each task Owed still holds at that place and role is mooted as
entry superseded (the start the busy agent kept from being made)". `AwaitAgentHoldsStart` (`C5Answers.lean:31-42`)
states the `await_agent` and its `Open`; `MootOnlyAtWithdrawal` lets a moot come at an `AwaitAgent` but asks none.
No statement of the entry asks that moot, or that the task leave `Owed`.

`s0`: task `a` runs its implementer step at place 2, owed to claim `i` by effect 9 (entry 1). The engine hands the
core `a`'s implementer start at place 2 (`e0`). The copy moots effect 9 as entry superseded, emits `await_agent` and
its `Open`, and leaves nothing owed. `keepsOwed` is `Workflow.step` except at `(s0, e0)`: it emits the copy's
`await_agent` and `Open` without the moot, and keeps effect 9 owed. It satisfies `ValidReportAdvances` and all fifteen
statements of `Transport.AllC5` (`satisfies_all`). After it, the delivery of effect 9, the start the busy agent kept
from being made, closes as `delivered` (`superseded_delivered`); after the copy, that delivery changes nothing.
-/

namespace AccCoreWf.AwaitKeepsOwed

open Workflow AwaitAgentRepeat AccCoreWf.Await

def s0 : State := C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")

def e0 : Event := NewAwaitAgent 300 C5Witness.implStart

/-- The copy's `await_agent` at `(s0, e0)`. -/
def g0 : Effect := (step s0 e0).2.getD 1 default

/-- The copy's `Open` at `(s0, e0)`. -/
def f0 : Effect := (step s0 e0).2.getD 2 default

/-- The copy, but at `(s0, e0)` no moot, and effect 9 stays owed. -/
def keepsOwed (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with owed := s.owed }, [g0, f0]) else step s e

theorem other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : keepsOwed s e = step s e := by
  simp only [keepsOwed, h, ↓reduceIte]

theorem at_point : keepsOwed s0 e0 = ({ (step s0 e0).1 with owed := s0.owed }, [g0, f0]) := by
  simp only [keepsOwed, and_self, ↓reduceIte]

/-- The case: the copy moots effect 9 as entry superseded, then `await_agent` and its `Open`, and owes nothing;
`keepsOwed` emits the same `await_agent` and `Open` alone and keeps effect 9. -/
theorem case_facts :
    (step s0 e0).2.map (·.kind) = [EffectMoot, EffectAwaitAgent, EffectOpen] ∧
    ((step s0 e0).2.getD 0 default).moot.episode = 9 ∧
    ((step s0 e0).2.getD 0 default).moot.by_ = Core.EntrySuperseded ∧
    (step s0 e0).1.owed = [] ∧ (keepsOwed s0 e0).1.owed = s0.owed ∧
    (keepsOwed s0 e0).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] := by
  rw [at_point]
  decide +kernel

theorem satisfies_all : ValidReportAdvances keepsOwed ∧ AccWf.Transport.AllC5 keepsOwed := by
  have hk0 : PointKind e0 := Or.inl rfl
  have hne : (step s0 e0).2 ≠ [] := by decide +kernel
  have H1 : ∀ s e, ¬ (s = s0 ∧ e = e0) → keepsOwed s e = step s e := fun s e h => other h
  have hother : ∀ s e, e.kind ≠ EventAwaitAgent → keepsOwed s e = step s e := fun s e hk =>
    H1 s e fun h => hk (by rw [h.2]; rfl)
  have hp : Paired s0 [g0, f0] :=
    paired_pair (by decide +kernel) (o := f0.open) (by decide +kernel) (by decide +kernel) rfl trivial
  have hkinds : ∀ f ∈ [g0, f0], f.kind = EffectAwaitAgent ∨ f.kind = EffectOpen := by decide +kernel
  refine ⟨vra_of_point keepsOwed s0 e0 (pointKind_not_report hk0) H1, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_⟩
  · -- OpenOnce
    intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [at_point]
      exact ⟨paired_next _ _ hp, paired_prev _ _ hp, fun hk => absurd hk (by decide),
        fun hk => absurd hk (by decide)⟩
    · have hc := open_once s e
      dsimp only at hc ⊢
      rw [H1 s e h]
      exact hc
  · -- ResendOpensNothing
    intro s e
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [at_point]
      intro i hi hk
      rcases hkinds _ (List.getElem_mem hi) with h' | h' <;> rw [h'] at hk <;> exact absurd hk (by decide)
    · have hc := resend_opens_nothing s e
      dsimp only at hc ⊢
      rw [H1 s e h]
      exact hc
  · -- CloseOnlyAtOutcome
    intro s e f hf hk
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [at_point] at hf
      rcases hkinds f hf with h' | h' <;> rw [h'] at hk <;> exact absurd hk (by decide)
    · rw [H1 s e h] at hf ⊢
      exact close_only_at_outcome s e f hf hk
  · -- MootOnlyAtWithdrawal
    intro s e f hf hk
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [at_point] at hf
      rcases hkinds f hf with h' | h' <;> rw [h'] at hk <;> exact absurd hk (by decide)
    · rw [H1 s e h] at hf ⊢
      exact moot_only_at_withdrawal s e f hf hk
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact work_point_closes_nothing s e he
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact restart_changes_nothing s e he
  · intro s e he ha f hf
    rw [hother s e (by rw [he]; decide)] at ha hf
    rw [hother _ e (by rw [he]; decide)] at hf
    exact refused_again_opens_nothing s e he ha f hf
  · intro s e he f hf
    rw [hother s e (by rw [he]; decide)] at hf
    exact settle_start_only_ends s e he f hf
  · intro s e he g hg hend hpos o ho
    rw [hother s e (by rw [he]; decide)] at hg ho
    exact settle_start_leaves_nothing_owed s e he g hg hend hpos o ho
  · -- AwaitAgentOpensOneStart
    intro s e he
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [at_point]
      decide +kernel
    · rw [H1 s e h]
      exact await_agent_opens_one_start s e he
  · -- AwaitAgentHeldChangesNothing
    intro s e he hw
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      exact absurd (congrArg Prod.snd (await_agent_held_changes_nothing s0 e0 he hw)) hne
    · rw [H1 s e h]
      exact await_agent_held_changes_nothing s e he hw
  · -- AwaitAgentAgainChangesNothing
    refine again_of_point keepsOwed s0 e0 H1 hne fun _ _ => ?_
    rw [at_point, other (by decide +kernel)]
    decide +kernel
  · intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact settle_run_end_owes s e he
  · -- AwaitAgentHoldsStart
    intro s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
    by_cases h : s = s0 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [at_point, hid, hat]
      decide +kernel
    · rw [H1 s e h]
      exact await_agent_holds_start s e he hd t ht hid hat hrun hok hrole hphase hclaim hfree
  · -- DeliveredCloses
    intro s e he
    rw [hother s e (by rw [he]; decide)]
    exact delivered_closes s e he

/-- After `keepsOwed`, the delivery of effect 9 (the start the busy agent kept from being made) closes it
`delivered`; after the copy it changes nothing, since the copy withdrew it. -/
theorem superseded_delivered :
    step (step s0 e0).1 (NewDelivered 400 9) = ((step s0 e0).1, []) ∧
    (step (keepsOwed s0 e0).1 (NewDelivered 400 9)).2.any
      (fun f => f.kind == EffectClose && f.close.episode == 9 && f.close.outcome == Core.Delivered) = true := by
  rw [at_point]
  decide +kernel

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitKeepsOwed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.AwaitKeepsOwed.satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_all
/-- info: 'AccCoreWf.AwaitKeepsOwed.superseded_delivered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms superseded_delivered

end AccCoreWf.AwaitKeepsOwed
