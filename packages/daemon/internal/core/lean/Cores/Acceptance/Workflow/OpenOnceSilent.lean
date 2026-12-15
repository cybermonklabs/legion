import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# OpenOnceSilent, ported, and the same gap at the events `ValidReportAdvances` does not read

1. `spendOnly` is the earlier acceptance's step (16c6d286, `Cores/Acceptance/OpenOnceSilent.lean`), unchanged: it
   spends the key of each taken report and emits nothing for any event. Today it satisfies all thirteen C5-side
   step-function statements (`spend_only_satisfies_c5`: the five of then and the eight added since). OPEN for C5
   alone. `ValidReportAdvances` rejects it (`spend_only_rejected`, clause 1: a `returnTo` below 0 is refused with one
   effect), so at a report it is no entry failure, as the earlier acceptance said.
2. `silentAt` is `Workflow.step` except that an `AwaitAgent` and a `Delivered` change nothing and emit nothing. It
   satisfies every step-function statement the entry registers, `ValidReportAdvances` included
   (`silent_satisfies_all`). doc.go: an `AwaitAgent` that takes its start holds it (`await_agent` and its `open`,
   "the engine writes no wait of its own"), and a `Delivered` closes, as delivered, the wait of the task it names.
   `silent_differs` shows the copy does both on the entry's own coverage states and `silentAt` does neither: a lost
   start and an owed task whose obligation never closes. C5's "each triggering input emits `Open` once" and "`Close`
   emitted by the step that applies the work outcome" are stated only as "at most" and "only at" for these events.
-/

namespace AccWf.OpenOnceSilent

open Workflow Workflow.Witness

def spendOnly (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport ∧ Taken s e.report then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body } }, [])
  else (s, [])

theorem spend_only_satisfies_c5 : Transport.AllC5 spendOnly := by
  have hnil : ∀ s e, (spendOnly s e).2 = [] := by
    intro s e; unfold spendOnly; split <;> rfl
  have hrest : ∀ s e, e.kind ≠ EventReport → spendOnly s e = (s, []) := by
    intro s e hk; simp only [spendOnly, hk, false_and, ↓reduceIte]
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    dsimp only
    rw [hnil]
    refine ⟨fun i hi => absurd hi (Nat.not_lt_zero _), fun i hi => absurd hi (Nat.not_lt_zero _), fun _ _ => rfl,
      fun he ht => ?_⟩
    have hp := appliedOf_putApplied (b := e.report.body) ht.1.1.1.1.1.2.1
    unfold spendOnly
    split
    · exact ⟨ht.1.1.1.1.1.1, by rw [hp], by rw [hp]⟩
    · rename_i hn
      exact False.elim (hn ⟨he, ht⟩)
  · intro s e
    dsimp only
    intro i hi
    rw [hnil] at hi
    exact absurd hi (Nat.not_lt_zero _)
  · intro s e f hf; rw [hnil] at hf; exact absurd hf List.not_mem_nil
  · intro s e f hf; rw [hnil] at hf; exact absurd hf List.not_mem_nil
  · intro s e hk
    rw [hrest s e (by rw [hk]; decide)]
    exact ⟨fun _ => rfl, fun f hf => absurd hf List.not_mem_nil⟩
  · intro s e hk; exact hrest s e (by rw [hk]; decide)
  · intro s e _ _ f hf; rw [hnil] at hf; exact absurd hf List.not_mem_nil
  · intro s e _ f hf; rw [hnil] at hf; exact absurd hf List.not_mem_nil
  · intro s e _ g hg; rw [hnil] at hg; exact absurd hg List.not_mem_nil
  · intro s e _
    rw [hnil]
    exact ⟨by simp, fun f hf => absurd hf List.not_mem_nil⟩
  · intro s e hk _; exact hrest s e (by rw [hk]; decide)
  · intro s e hk _
    rw [hrest s e (by rw [hk]; decide), hrest s e (by rw [hk]; decide)]
  · intro s e _ i g hg
    rw [hnil] at hg
    simp at hg

theorem spend_only_rejected : ¬ ValidReportAdvances spendOnly := by
  intro h
  have hc := (h (at_ 1) 200 { planner with returnTo := -1 }).1 (by decide)
  obtain ⟨_, f, hf, _⟩ := hc
  have hn : (spendOnly (at_ 1) (NewReport 200 { planner with returnTo := -1 })).2 = [] := by
    unfold spendOnly; split <;> rfl
  rw [hn] at hf
  exact absurd hf (by simp)

/-- The copy, but an `AwaitAgent` and a `Delivered` change nothing. -/
def silentAt (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAwaitAgent ∨ e.kind = EventDelivered then (s, []) else step s e

theorem silent_other {s : State} {e : Event} (h : ¬ (e.kind = EventAwaitAgent ∨ e.kind = EventDelivered)) :
    silentAt s e = step s e := by
  simp only [silentAt, h, ↓reduceIte]

theorem silent_satisfies_all : ValidReportAdvances silentAt ∧ Transport.AllC5 silentAt := by
  have hq : ∀ s e, e.kind = EventAwaitAgent ∨ e.kind = EventDelivered → silentAt s e = (s, []) := by
    intro s e h; simp only [silentAt, h, ↓reduceIte]
  have hne : ∀ k : EventKind,
      k = EventReport ∨ k = EventWorkPoint ∨ k = EventRestart ∨ k = EventSettleStart ∨ k = EventSettle →
      ¬ (k = EventAwaitAgent ∨ k = EventDelivered) := by
    intro k hk
    rcases hk with h | h | h | h | h <;> rw [h] <;> decide
  refine ⟨fun s t r => ?_, ?_⟩
  · have heq : silentAt s (NewReport t r) = step s (NewReport t r) :=
      silent_other (hne _ (Or.inl rfl))
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    by_cases h : e.kind = EventAwaitAgent ∨ e.kind = EventDelivered
    · dsimp only
      rw [hq s e h]
      refine ⟨fun i hi => absurd hi (Nat.not_lt_zero _), fun i hi => absurd hi (Nat.not_lt_zero _),
        fun _ _ => rfl, fun hk _ => absurd h (hne _ (Or.inl hk))⟩
    · dsimp only; rw [silent_other h]; exact open_once s e
  · intro s e
    by_cases h : e.kind = EventAwaitAgent ∨ e.kind = EventDelivered
    · dsimp only; rw [hq s e h]; intro i hi; exact absurd hi (Nat.not_lt_zero _)
    · dsimp only; rw [silent_other h]; exact resend_opens_nothing s e
  · intro s e f hf
    by_cases h : e.kind = EventAwaitAgent ∨ e.kind = EventDelivered
    · rw [hq s e h] at hf; exact absurd hf List.not_mem_nil
    · rw [silent_other h] at hf ⊢; exact close_only_at_outcome s e f hf
  · intro s e f hf
    by_cases h : e.kind = EventAwaitAgent ∨ e.kind = EventDelivered
    · rw [hq s e h] at hf; exact absurd hf List.not_mem_nil
    · rw [silent_other h] at hf ⊢; exact moot_only_at_withdrawal s e f hf
  · intro s e hk
    rw [silent_other (hne _ (Or.inr (Or.inl hk)))]; exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [silent_other (hne _ (Or.inr (Or.inr (Or.inl hk))))]; exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    have h1 := silent_other (s := s) (hne _ (Or.inl hk))
    rw [h1] at ha hf
    rw [silent_other (s := (step s e).1) (hne _ (Or.inl hk))] at hf
    exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk f hf
    rw [silent_other (hne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))] at hf; exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos o ho
    rw [silent_other (hne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos o ho
  · intro s e hk
    rw [hq s e (Or.inl hk)]
    exact ⟨by simp, fun f hf => absurd hf List.not_mem_nil⟩
  · intro s e hk _; exact hq s e (Or.inl hk)
  · intro s e hk _
    rw [hq s e (Or.inl hk), hq s e (Or.inl hk)]
  · intro s e hk
    rw [silent_other (hne _ (Or.inr (Or.inr (Or.inr (Or.inr hk)))))]
    exact settle_run_end_owes s e hk

/-- On the entry's own coverage states (`await_agent_coverage`, `close_only_at_outcome_coverage`), the copy holds
the busy agent's start and closes the delivered task's wait; `silentAt` does neither. -/
theorem silent_differs :
    (step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart)).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] ∧
    silentAt (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart) = (C5Witness.at_ 2, []) ∧
    (step (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")) (NewDelivered 300 9)).2.any
      (fun f => f.kind == EffectClose && f.close.outcome == Core.Delivered) = true ∧
    (silentAt (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")) (NewDelivered 300 9)).2 = [] ∧
    (silentAt (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")) (NewDelivered 300 9)).1.owed ≠ [] := by
  decide +kernel

#print axioms spend_only_satisfies_c5
#print axioms spend_only_rejected
#print axioms silent_satisfies_all
#print axioms silent_differs

end AccWf.OpenOnceSilent
