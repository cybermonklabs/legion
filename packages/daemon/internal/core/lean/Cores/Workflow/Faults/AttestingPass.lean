import Cores.Workflow.Proofs
import Cores.Workflow.C5

/-!
# B1: an attesting plan's valid pass dropped

From the acceptance of c82171ed (`Cores/Acceptance/AttestingPass.lean`, 16c6d286), renamed into this namespace.
`broken` is `Workflow.step` except on one input: the tester's valid passing report on the attesting plan `gated`,
which it takes (the key spent, `movedAt` the time) and then drops: the task neither moves nor waits for its
attestation, and nothing is emitted. The five C5 statements still hold of `broken`.

Clause 14 of `ValidReportAdvances` states the attesting outcome: the pass the merge's gate holds leaves T waiting for
its attestation, and once the attestations settle T still waits or is done unless the settle emitted something. So
`refutes` shows that `ValidReportAdvances` does not hold of `broken`, at the acceptance's case.
-/

namespace Workflow.Faults.AttestingPass

open Workflow Workflow.Witness

def broken (s : State) (e : Event) : State × List Effect :=
  if s = gated ∧ e = NewReport 200 (tester VerdictPass) then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

/-- The report `broken` drops is valid and passing, and the copy's step does something else with
it: it leaves the task waiting for attestation (`attesting_pass_waits`). -/
theorem drops_a_valid_pass :
    Valid gated (tester VerdictPass) ∧ Passing gated 200 (tester VerdictPass) ∧
    (broken gated (NewReport 200 (tester VerdictPass))).1.tasks = gated.tasks ∧
    (broken gated (NewReport 200 (tester VerdictPass))).2 = [] ∧
    (broken gated (NewReport 200 (tester VerdictPass))).1.tasks ≠
      (step gated (NewReport 200 (tester VerdictPass))).1.tasks := by
  decide +kernel

/-- Clause 14 fails at the acceptance's case: the pass is valid, the plan attests, the merge's gate holds it, and
`broken` leaves the task neither waiting nor done and emits nothing. -/
theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, h14, -, -, -, -, -, -, -⟩ := h gated 200 (tester VerdictPass) (by decide +kernel)
  have hcase : Valid gated (tester VerdictPass) ∧ gated.attests = true ∧ ¬ LateReviewed gated (tester VerdictPass) ∧
      (Case.stands gated (tester VerdictPass) = Testing ∨ Case.stands gated (tester VerdictPass) = StepPhase) ∧
      (tester VerdictPass).verdict = VerdictPass ∧ GateHolds gated 200 (tester VerdictPass) := by
    decide
  obtain ⟨hv, ha, hnl, hT, hp, hg⟩ := hcase
  obtain ⟨st, -, -, -, -, -, -, -, -, m, hm, hK⟩ := h14 hv ha hnl hT hp hg
  obtain ⟨-, -, htasks, heffs, -⟩ := drops_a_valid_pass
  rw [heffs] at hm
  rw [htasks] at hK
  have hm0 : m = [] := (List.append_eq_nil_iff.mp hm.symm).2
  have hK' := hK.resolve_left (by simp [hm0])
  exact absurd hK' (by decide)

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

/-- info: 'Workflow.Faults.AttestingPass.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.AttestingPass.satisfies_open' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_open
/--
info: 'Workflow.Faults.AttestingPass.satisfies_close' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_close
/--
info: 'Workflow.Faults.AttestingPass.satisfies_moot' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_moot
/--
info: 'Workflow.Faults.AttestingPass.satisfies_point' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_point
/--
info: 'Workflow.Faults.AttestingPass.satisfies_refused_again' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms satisfies_refused_again
/--
info: 'Workflow.Faults.AttestingPass.drops_a_valid_pass' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drops_a_valid_pass

end Workflow.Faults.AttestingPass
