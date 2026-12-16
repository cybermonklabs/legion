import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance (R2): an invalid report's refusal that spends its key, and so refuses its own correction, is refused

doc.go rule 15 (lines 514-515): "reported ends with a handoff record its writer is r.Role: no r.Body, refuse 400
HANDOFF_REPORT_REQUIRED ... Unspent." doc.go:402-404: "an unspent one does not [add (r.Key, r.Body) to Applied], so the
same report is judged again"; rule 1 (lines 429-430): a key Applied holds "with another body, refuse 409
HANDOFF_RETRY_CHANGED". R9: "an invalid report change[s] nothing".

Clause 10 of `ValidReportAdvances` answers every `Invalid` report with `InvalidOutcome`: the refusal the first rule
that answers it names, its status, its code, and whether its key is spent. At 4426a10b6bae it answered with
`RefusedAny`, a refusal of any status and any code, spent or not, and this planted step met it.

`broken` is `Workflow.step` with one change: the planner's report on `Witness.at_ 1` with no body (rule 15) is refused
with the copy's code but status 409, and its key is spent. `refutes` shows the registered `ValidReportAdvances` rejects
it, by clause 10's rule 15 arm (400, unspent); it still satisfies every other step-function statement of the entry
(`satisfies_c5`). `correction_refused`: after the copy's refusal the same report with its body is taken (the planner's
task moves on, `owe_task`); after `broken`'s it is refused HANDOFF_RETRY_CHANGED, so the planner can never complete
under that key.
-/

namespace AccWf.InvalidSpendsKey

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

/-- Rule 15's case, as clause 10's rule 15 arm reads it: judged, current, the tree not lingering, no return, fence or
attestation refusing it first, and the body the reported phase asks missing. -/
theorem rule15_case :
    Judged (at_ 1) r0 ∧ (Current (at_ 1) r0 ∨ Left (at_ 1) r0) ∧ (at_ 1).lingers = false ∧
    ¬ ReturnRefused (at_ 1) r0 ∧ ¬ ForwardFenced (at_ 1) r0 ∧ ¬ AttestationRefused (at_ 1) r0 ∧
    BodyMismatch (at_ 1) r0 := by
  decide +kernel

/-- Clause 10 rejects the planted answer: rule 15 refuses unspent, the state as it was but for the allocator, and the
planted answer spends the key. -/
theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h.at (at_ 1) 200 r0
  unfold ValidReportAdvancesAt at hc
  rw [show NewReport 200 r0 = e0 from rfl, planted] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, c10, -⟩ := hc
  obtain ⟨hJ, hcl, hl, hRet, hF, hAt, hB⟩ := rule15_case
  obtain ⟨-, -, -, -, -, -, -, -, -, h15, -⟩ := c10 case_facts.1
  have hr := (h15 hJ hcl hl hRet hF hAt hB).1
  have ha : (spentOut (at_ 1) e0).1.applied = (at_ 1).applied := by rw [hr]
  exact case_facts.2.2.2.2.2 ha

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
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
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
  · intro s e hk hw w hm hep hg
    rw [broken_kind (by rw [hk]; decide)]
    exact withdrawal_moots_starts s e hk hw w hm hep hg
  · intro s e hk hg
    rw [broken_kind (by rw [hk]; decide)]
    exact stale_agent_available_is_quiet s e hk hg
  · intro s e hids hroom w hw hep hmiss
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      have h0 : (at_ 1).agentWaiters = [] := by decide +kernel
      rw [h0] at hw
      exact absurd hw List.not_mem_nil
    · rw [broken_other h] at hroom hmiss ⊢
      exact held_starts_kept s e hids hroom w hw hep hmiss
  · intro s e hk hp
    rw [broken_kind (by rw [hk]; decide)]
    exact start_point_rule s e hk hp
  · intro s e hk hg
    rw [broken_kind (by rw [hk]; decide)]
    exact agent_available_rule s e hk hg
  · intro s e ho
    by_cases h : s = at_ 1 ∧ e = e0
    · obtain ⟨rfl, rfl⟩ := h
      decide +kernel
    · rw [broken_other h]
      exact waiters_keep_order s e ho
  · intro s e he hN
    rw [broken_kind (by rw [he]; decide)]
    exact settle_passes_step s e he hN

/-- After the copy's refusal the same report with its body is taken and the planner's task moves on; after `broken`'s,
it is refused HANDOFF_RETRY_CHANGED. -/
theorem correction_refused :
    ((step (step (at_ 1) e0).1 (NewReport 300 planner)).2.any (·.kind == EffectOweTask)) = true ∧
    (step (broken (at_ 1) e0).1 (NewReport 300 planner)).2.map (·.refuse.code) = ["HANDOFF_RETRY_CHANGED"] := by
  decide +kernel

/-- The statement with its cases read from doc.go rejects it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule broken := fun h => refutes ((validReportAdvancesRule_iff broken).1 h)

/-- info: 'AccWf.InvalidSpendsKey.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.InvalidSpendsKey.rule15_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule15_case
/-- info: 'AccWf.InvalidSpendsKey.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'AccWf.InvalidSpendsKey.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule
/-- info: 'AccWf.InvalidSpendsKey.satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_c5
/-- info: 'AccWf.InvalidSpendsKey.correction_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms correction_refused

end AccWf.InvalidSpendsKey
