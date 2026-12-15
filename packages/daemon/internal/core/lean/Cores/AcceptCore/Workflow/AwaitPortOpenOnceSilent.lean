import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport
import Cores.Acceptance.Workflow.OpenOnceSilent
import Cores.Workflow.Faults.SilentAnswers

/-!
# W2 `OpenOnceSilent`, ported to 4426a10b6bae with only its arity fixed

The original (`Cores/Acceptance/Workflow/OpenOnceSilent.lean` at 6ec23e15) proved `Transport.AllC5` of `spendOnly` and
of `silentAt` with a 13-way `refine`. At the head `Transport.AllC5` has 15 conjuncts, the 13 of 6ec23e15 in the same
order (`Old13`, `allC5_iff`) then `AwaitAgentHoldsStart` and `DeliveredCloses`, so the original fails at its 13th
bullet for arity alone. Here the original's 13 bullets, their text unchanged, prove `Old13` of both steps at the head
(`spend_only_old13`, `silent_old13`), and the two new conjuncts reject both (`spend_only_new2`, `silent_new2`): the
port fails at the new conjuncts, not elsewhere. `spendOnly` and `silentAt` are the original's text; `same_steps` shows
they are the head's `AccWf.OpenOnceSilent.spendOnly`, `AccWf.OpenOnceSilent.silentAt` and
`Workflow.Faults.SilentAnswers.silentAt`.
-/

namespace AccCoreWf.AwaitPort

open Workflow Workflow.Witness AwaitAgentRepeat

/-- The thirteen step-function statements of 6ec23e15 (`Transport.AllC5` then). -/
def Old13 (b : State → Event → State × List Effect) : Prop :=
  OpenOnce b ∧ ResendOpensNothing b ∧ CloseOnlyAtOutcome b ∧ MootOnlyAtWithdrawal b ∧ WorkPointClosesNothing b ∧
    RestartChangesNothing b ∧ RefusedAgainOpensNothing b ∧ SettleStartOnlyEnds b ∧ SettleStartLeavesNothingOwed b ∧
    AwaitAgentOpensOneStart b ∧ AwaitAgentHeldChangesNothing b ∧ AwaitAgentAgainChangesNothing b ∧
    SettleRunEndOwes b

/-- The head's fifteen are the thirteen, then the two of `C5Answers.lean`. -/
theorem allC5_iff (b : State → Event → State × List Effect) :
    AccWf.Transport.AllC5 b ↔ Old13 b ∧ AwaitAgentHoldsStart b ∧ DeliveredCloses b := by
  unfold AccWf.Transport.AllC5 Old13
  constructor
  · rintro ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12, h13, h14, h15⟩
    exact ⟨⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12, h13⟩, h14, h15⟩
  · rintro ⟨⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12, h13⟩, h14, h15⟩
    exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, h11, h12, h13, h14, h15⟩

def spendOnly (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport ∧ Taken s e.report then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body } }, [])
  else (s, [])

/-- The original's 13 bullets, unchanged. -/
theorem spend_only_old13 : Old13 spendOnly := by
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

/-- The two new conjuncts reject `spendOnly`: it opens nothing at the coverage `AwaitAgent` and closes nothing at the
coverage `Delivered`. -/
theorem spend_only_new2 : ¬ AwaitAgentHoldsStart spendOnly ∧ ¬ DeliveredCloses spendOnly := by
  have hnil : ∀ s e, (spendOnly s e).2 = [] := by
    intro s e; unfold spendOnly; split <;> rfl
  refine ⟨fun h => ?_, fun h => ?_⟩
  · obtain ⟨hd, hid, hat, hrun, hrole, hclaim, hw⟩ := await_agent_holds_coverage
    have hone := (h (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart) rfl hd
      ((C5Witness.at_ 2).tasks.getD 0 default) (by decide +kernel) hid hat hrun (by decide +kernel) hrole
      (by decide +kernel) hclaim (by rw [hw]; simp)).1
    rw [hnil] at hone
    exact absurd hone (by decide)
  · obtain ⟨o, ho, hoe⟩ := delivered_closes_coverage
    obtain ⟨f, hf, -⟩ := ((h (C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i"))
      C5Witness.deliveredNine rfl).1 o ho hoe).1
    rw [hnil] at hf
    exact absurd hf List.not_mem_nil

def silentAt (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAwaitAgent ∨ e.kind = EventDelivered then (s, []) else step s e

theorem silent_other {s : State} {e : Event} (h : ¬ (e.kind = EventAwaitAgent ∨ e.kind = EventDelivered)) :
    silentAt s e = step s e := by
  simp only [silentAt, h, ↓reduceIte]

/-- The original's `silent_satisfies_all`, its 13 bullets unchanged, proving `Old13` with `ValidReportAdvances`. -/
theorem silent_old13 : ValidReportAdvances silentAt ∧ Old13 silentAt := by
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

/-- The original's steps are the head's: its acceptance's `spendOnly` and `silentAt`, and the planted step of
`Faults/SilentAnswers.lean`. -/
theorem same_steps : spendOnly = AccWf.OpenOnceSilent.spendOnly ∧ silentAt = AccWf.OpenOnceSilent.silentAt ∧
    silentAt = Workflow.Faults.SilentAnswers.silentAt :=
  ⟨rfl, rfl, rfl⟩

/-- The two new conjuncts reject `silentAt`: the head's fault `SilentAnswers`, on the same step. -/
theorem silent_new2 : ¬ AwaitAgentHoldsStart silentAt ∧ ¬ DeliveredCloses silentAt :=
  ⟨same_steps.2.2 ▸ Workflow.Faults.SilentAnswers.refutes_await,
    same_steps.2.2 ▸ Workflow.Faults.SilentAnswers.refutes_delivered⟩

/-- So the port fails at the head only at the two new conjuncts. -/
theorem port_fails_at_new2 : ¬ AccWf.Transport.AllC5 spendOnly ∧ ¬ AccWf.Transport.AllC5 silentAt :=
  ⟨fun h => spend_only_new2.1 ((allC5_iff _).mp h).2.1, fun h => silent_new2.1 ((allC5_iff _).mp h).2.1⟩

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitPort.allC5_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms allC5_iff
/-- info: 'AccCoreWf.AwaitPort.spend_only_old13' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms spend_only_old13
/-- info: 'AccCoreWf.AwaitPort.spend_only_new2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms spend_only_new2
/-- info: 'AccCoreWf.AwaitPort.silent_old13' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent_old13
/-- info: 'AccCoreWf.AwaitPort.same_steps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms same_steps
/-- info: 'AccCoreWf.AwaitPort.silent_new2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent_new2
/-- info: 'AccCoreWf.AwaitPort.port_fails_at_new2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms port_fails_at_new2

end AccCoreWf.AwaitPort
