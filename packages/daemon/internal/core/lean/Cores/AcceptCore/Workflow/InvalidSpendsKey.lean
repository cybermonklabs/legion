import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance at 4426a10b6bae: an invalid report's refusal may spend its key, and so refuse its own correction

doc.go rule 15 (lines 511-512): "reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
HANDOFF_REPORT_REQUIRED ... Unspent." doc.go:400-402: "an unspent one does not [add (r.Key, r.Body) to Applied], so the
same report is judged again"; rule 1 (lines 427-428): a key Applied holds "with another body, refuse 409
HANDOFF_RETRY_CHANGED". R9: "an invalid report change[s] nothing".

Clause 10 of `ValidReportAdvances` (`Proofs.lean:7217`) answers every `Invalid` report (`ProofsBase.lean:165-169`:
the write failure, the architect, no task, a passed task, and every refusal of rules 10 to 16) with `RefusedAny`
(`Proofs.lean:410-411`): a refusal of any status and any code, spent or not. Only rules 14a and 14c have clauses of their
own (11, 12). So the statement fixes neither the code, nor the status, nor whether the key is spent, for rules 2 (write
failed), 4, 5, 6 and 10 to 16.

`broken` is `Workflow.step` with one change: the planner's report on `Witness.at_ 1` with no body (rule 15) is refused
with the copy's code but status 409, and its key is spent. `satisfies_all` proves the registered `ValidReportAdvances`
and all fifteen `AccWf.Transport.AllC5` statements hold of it. `correction_refused`: after the copy's refusal the same
report with its body is taken (the planner's task moves on, `owe_task`); after `broken`'s it is refused
HANDOFF_RETRY_CHANGED, so the planner can never complete under that key.
-/

namespace AccCoreWf.InvalidSpendsKey

open Workflow Workflow.Witness

def r0 : Report := { planner with body := "" }
def e0 : Event := NewReport 200 r0

def spentOut (s : State) (e : Event) : State × List Effect :=
  ({ (step s e).1 with applied := putApplied s.applied { key := e.report.key, report := e.report.body } },
    (step s e).2.map fun f => { f with refuse := { f.refuse with status := 409 } })

def broken (s : State) (e : Event) : State × List Effect :=
  if s = at_ 1 ∧ e = e0 then spentOut s e else step s e

/-- The case: the report is invalid (rule 15), the copy refuses it 400 HANDOFF_REPORT_REQUIRED unspent, and `broken`
refuses it 409 with the same code, spent; it is no other clause's case. -/
theorem case_facts :
    Invalid (at_ 1) r0 ∧ ¬ Taken (at_ 1) r0 ∧
    Refused (at_ 1) 400 "HANDOFF_REPORT_REQUIRED" (step (at_ 1) e0) ∧
    RefusedSpent (at_ 1) r0 "HANDOFF_REPORT_REQUIRED" (spentOut (at_ 1) e0) ∧
    (step (at_ 1) e0).1.applied = (at_ 1).applied ∧ (spentOut (at_ 1) e0).1.applied ≠ (at_ 1).applied := by
  refine ⟨by decide +kernel, by decide +kernel,
    ⟨by decide +kernel, (step (at_ 1) e0).2.getD 0 default, by decide +kernel, by unfold RefusalAfter; decide +kernel⟩,
    ⟨by decide +kernel, (spentOut (at_ 1) e0).2.getD 0 default, by decide +kernel, by unfold RefusalAfter; decide +kernel⟩,
    by decide +kernel, by decide +kernel⟩

theorem broken_other {s : State} {e : Event} (h : ¬ (s = at_ 1 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem planted : broken (at_ 1) e0 = spentOut (at_ 1) e0 := by
  simp only [broken, and_self, ↓reduceIte]

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = at_ 1 ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = r0 := congrArg Event.report he
    subst hs ht hr
    unfold ValidReportAdvancesAt
    rw [show NewReport 200 r0 = e0 from rfl, planted]
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | skip
    -- clause 10, the invalid report: any refusal, spent or not; clause 23, the allocator
    · exact fun _ => Or.inr ⟨_, case_facts.2.2.2.1⟩
    · decide +kernel
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem broken_kind {s : State} {e : Event} (h : ¬ e.kind = EventReport) : broken s e = step s e :=
  broken_other fun h' => h (by rw [h'.2]; rfl)

theorem kinds_ne (k : EventKind) :
    k = EventWorkPoint ∨ k = EventRestart ∨ k = EventSettleStart ∨ k = EventSettle ∨
      k = EventAwaitAgent ∨ k = EventDelivered → ¬ k = EventReport := by
  intro hk
  rcases hk with h | h | h | h | h | h <;> rw [h] <;> decide

/-- The one effect of the planted answer: the refusal, 409. -/
def f0 : Effect := (spentOut (at_ 1) e0).2.getD 0 default

theorem out_one : (spentOut (at_ 1) e0).2 = [f0] := by decide +kernel

theorem f0_facts : f0.kind = EffectRefuse ∧ expects (at_ 1) f0 = none := by decide +kernel

theorem paired : Paired (at_ 1) [f0] := by
  simp only [Paired]
  exact ⟨by rw [f0_facts.1]; decide, f0_facts.2⟩

theorem f0_only {f : Effect} (hf : f ∈ (broken (at_ 1) e0).2) : f.kind = EffectRefuse := by
  rw [planted, out_one] at hf
  simp only [List.mem_cons, List.not_mem_nil, or_false] at hf
  rw [hf]; exact f0_facts.1

theorem satisfies_c5 : AccWf.Transport.AllC5 broken := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro s e
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [planted, out_one]
      exact ⟨paired_next _ _ paired, paired_prev _ _ paired, fun _ ha => absurd ha (by decide +kernel),
        fun _ ht => absurd ht (by decide +kernel)⟩
    · dsimp only; rw [broken_other h]; exact open_once s e
  · intro s e
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      dsimp only
      rw [planted, out_one]
      intro i hi hk
      have key : ∀ x ∈ [f0], ¬ (x.kind = EffectOweTask ∨ x.kind = EffectOweEntry) := by
        intro x hx
        simp only [List.mem_cons, List.not_mem_nil, or_false] at hx
        rw [hx, f0_facts.1]; decide
      exact absurd hk (key _ (List.getElem_mem hi))
    · dsimp only; rw [broken_other h]; exact resend_opens_nothing s e
  · intro s e f hf hk
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [f0_only hf] at hk; exact absurd hk (by decide)
    · rw [broken_other h] at hf ⊢; exact close_only_at_outcome s e f hf hk
  · intro s e f hf hk
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [f0_only hf] at hk; exact absurd hk (by decide)
    · rw [broken_other h] at hf ⊢; exact moot_only_at_withdrawal s e f hf hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inl hk))]; exact work_point_closes_nothing s e hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inl hk)))]; exact restart_changes_nothing s e hk
  · intro s e hk ha f hf
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      rw [planted] at ha
      exact absurd ha case_facts.2.2.2.2.2
    · rw [broken_other h] at ha hf
      by_cases h2 : (step s e).1 = at_ 1 ∧ e = e0
      · rw [h2.1, h2.2] at hf
        rw [f0_only hf]; decide
      · rw [broken_other h2] at hf
        exact refused_again_opens_nothing s e hk ha f hf
  · intro s e hk f hf
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inl hk))))] at hf
    exact settle_start_only_ends s e hk f hf
  · intro s e hk g hg hend hpos o ho
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inl hk))))] at hg ho
    exact settle_start_leaves_nothing_owed s e hk g hg hend hpos o ho
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))]
    exact await_agent_opens_one_start s e hk
  · intro s e hk hw
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))]
    exact await_agent_held_changes_nothing s e hk hw
  · intro s e hk hid
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk)))))),
      broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))]
    exact await_agent_again_changes_nothing s e hk hid
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inl hk)))))]
    exact settle_run_end_owes s e hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hk))))))]
    exact await_agent_holds_start s e hk
  · intro s e hk
    rw [broken_kind (kinds_ne _ (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr hk))))))]
    exact delivered_closes s e hk

/-- After the copy's refusal the same report with its body is taken and the planner's task moves on; after `broken`'s,
it is refused HANDOFF_RETRY_CHANGED. -/
theorem correction_refused :
    ((step (step (at_ 1) e0).1 (NewReport 300 planner)).2.any (·.kind == EffectOweTask)) = true ∧
    (step (broken (at_ 1) e0).1 (NewReport 300 planner)).2.map (·.refuse.code) = ["HANDOFF_RETRY_CHANGED"] := by
  decide +kernel

/-- info: 'AccCoreWf.InvalidSpendsKey.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccCoreWf.InvalidSpendsKey.satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_report
/-- info: 'AccCoreWf.InvalidSpendsKey.satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_c5
/-- info: 'AccCoreWf.InvalidSpendsKey.correction_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms correction_refused

end AccCoreWf.InvalidSpendsKey
