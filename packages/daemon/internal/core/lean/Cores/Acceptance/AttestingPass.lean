import Cores.Workflow.Proofs
import Cores.Workflow.C5

/-!
# Acceptance defect: an attesting plan's valid pass has no required outcome

`broken` is `Workflow.step` except on one input: the tester's valid passing report on the attesting
plan `Witness.gated`, which it takes (the key spent, `movedAt` the time) and then drops: the task
neither moves nor waits for its attestation, and nothing is emitted. Every theorem the entry
`step-workflow` registers still holds of `broken`: `ValidReportAdvances` (its clauses 7 to 10 take
`s.attests = false`, and `Valid` excludes every refusal clause), and the five C5 statements.

So no registered statement rejects a step that commits a valid passing report and opens no next
step on an attesting plan, the stall the valid-report rule exists to reject. Once the statement
states the attesting outcome, `satisfies_report` stops building and `broken` belongs in `Faults/`
with a `refutes`.
-/

namespace Acceptance.AttestingPass

open Workflow Workflow.Witness

def broken (s : State) (e : Event) : State × List Effect :=
  if s = gated ∧ e = NewReport 200 (tester VerdictPass) then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = gated ∧ NewReport t r = NewReport 200 (tester VerdictPass)
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = tester VerdictPass := congrArg Event.report he
    subst s; subst t; subst r
    simp only [broken, and_self, ↓reduceIte]
    simp only [
      show ¬ InvalidReturnTo (tester VerdictPass) by decide,
      show ¬ AppliedSame gated (tester VerdictPass) by decide,
      show ¬ ChangedRetry gated (tester VerdictPass) by decide,
      show ¬ NoRun gated (tester VerdictPass) by decide,
      show ¬ StaleAttempt gated (tester VerdictPass) by decide,
      show ¬ AnotherAuthor gated (tester VerdictPass) by decide,
      show ¬ StaleEntryAhead gated (tester VerdictPass) by decide,
      show ¬ StaleEntryBehind gated (tester VerdictPass) by decide,
      show ¬ Invalid gated (tester VerdictPass) by decide,
      show ¬ Fenced gated (tester VerdictPass) by decide,
      show ¬ AttestRefused gated (tester VerdictPass) by decide,
      show gated.attests = true by rfl, Bool.true_eq_false, false_implies, implies_true, and_self]
  · simpa only [broken, h, ↓reduceIte] using valid_report_advances s t r

theorem satisfies_open : OpenOnce broken := by
  intro s e
  by_cases h : s = gated ∧ e = NewReport 200 (tester VerdictPass)
  · obtain ⟨rfl, rfl⟩ := h
    simp only [broken, and_self, ↓reduceIte]
    refine ⟨by simp, by simp, ?_, ?_⟩
    · intro _ ha
      exact absurd ha (by decide)
    · intro _ _
      decide +kernel
  · simpa only [broken, h, ↓reduceIte] using open_once s e

theorem satisfies_close : CloseOnlyAtOutcome broken := by
  intro s e f hf
  by_cases h : s = gated ∧ e = NewReport 200 (tester VerdictPass)
  · obtain ⟨rfl, rfl⟩ := h
    simp only [broken, and_self, ↓reduceIte, List.not_mem_nil] at hf
  · simpa only [broken, h, ↓reduceIte] using close_only_at_outcome s e f (by simpa only [broken, h, ↓reduceIte] using hf)

theorem satisfies_moot : MootOnlyAtWithdrawal broken := by
  intro s e f hf
  by_cases h : s = gated ∧ e = NewReport 200 (tester VerdictPass)
  · obtain ⟨rfl, rfl⟩ := h
    simp only [broken, and_self, ↓reduceIte, List.not_mem_nil] at hf
  · simpa only [broken, h, ↓reduceIte] using moot_only_at_withdrawal s e f (by simpa only [broken, h, ↓reduceIte] using hf)

theorem satisfies_point : WorkPointClosesNothing broken := by
  intro s e he
  have h : ¬ (s = gated ∧ e = NewReport 200 (tester VerdictPass)) := by
    intro h
    have hk := congrArg Event.kind h.2
    rw [he] at hk
    exact absurd hk (by decide)
  simpa only [broken, h, ↓reduceIte] using work_point_closes_nothing s e he

theorem satisfies_refused_again : RefusedAgainOpensNothing broken := by
  intro s e he ha f hf
  by_cases h : s = gated ∧ e = NewReport 200 (tester VerdictPass)
  · obtain ⟨rfl, rfl⟩ := h
    exact absurd ha (by decide +kernel)
  · have heq : broken s e = step s e := by simp only [broken, h, ↓reduceIte]
    rw [heq] at ha hf
    by_cases h2 : (step s e).1 = gated ∧ e = NewReport 200 (tester VerdictPass)
    · rw [h2.1, h2.2] at hf
      simp only [broken, and_self, ↓reduceIte, List.not_mem_nil] at hf
    · have hf' : f ∈ (step (step s e).1 e).2 := by simpa only [broken, h2, ↓reduceIte] using hf
      exact refused_again_opens_nothing s e he ha f hf'

/-- The report `broken` drops is valid and passing, and the copy's step does something else with
it: it leaves the task waiting for attestation (`attesting_pass_waits`). -/
theorem drops_a_valid_pass :
    Valid gated (tester VerdictPass) ∧ Passing gated 200 (tester VerdictPass) ∧
    (broken gated (NewReport 200 (tester VerdictPass))).1.tasks = gated.tasks ∧
    (broken gated (NewReport 200 (tester VerdictPass))).2 = [] ∧
    (broken gated (NewReport 200 (tester VerdictPass))).1.tasks ≠
      (step gated (NewReport 200 (tester VerdictPass))).1.tasks := by
  decide +kernel

/-- info: 'Acceptance.AttestingPass.satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_report
/-- info: 'Acceptance.AttestingPass.satisfies_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_open
/-- info: 'Acceptance.AttestingPass.satisfies_close' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_close
/-- info: 'Acceptance.AttestingPass.satisfies_moot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_moot
/-- info: 'Acceptance.AttestingPass.satisfies_point' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_point
/--
info: 'Acceptance.AttestingPass.satisfies_refused_again' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_refused_again
/-- info: 'Acceptance.AttestingPass.drops_a_valid_pass' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms drops_a_valid_pass

end Acceptance.AttestingPass
