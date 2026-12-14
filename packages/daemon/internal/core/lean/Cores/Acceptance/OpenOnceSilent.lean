import Cores.Workflow.C5
import Cores.Workflow.Proofs

/-!
# Acceptance defect: C5's `open_once` holds of a step that opens nothing

`spendOnly` spends the key of each taken report and emits nothing for any event: it never owes a
task, never stops one, never opens an obligation. All five C5 statements hold of it. `OpenOnce`
pairs each `open` with the `owe_*` or `stop` effect beside it, in both directions, so a step that
emits neither passes; it does not state that an event that owes a task or stops one emits its
`open`, which contract C5 asks ("each triggering input emits `Open` once").

On a plan that does not attest, `ValidReportAdvances` supplies the trigger; on an attesting plan, or
at a stuck review round, nothing does (`AttestingPass.lean`, `StuckReview.lean`).
-/

namespace Acceptance.OpenOnceSilent

open Workflow Workflow.Witness

def spendOnly (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventReport ∧ Taken s e.report then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body } }, [])
  else (s, [])

theorem satisfies_open : OpenOnce spendOnly := by
  intro s e
  refine ⟨?_, ?_, ?_, ?_⟩
  · simp [spendOnly]; split <;> simp_all
  · simp [spendOnly]; split <;> simp_all
  · intro he ha; simp [spendOnly]; split <;> rfl
  · intro he ht
    have hp := appliedOf_putApplied (b := e.report.body) ht.1.1.1.1.1.2.1
    unfold spendOnly
    split
    · exact ⟨ht.1.1.1.1.1.1, by rw [hp], by rw [hp]⟩
    · rename_i hn
      exact False.elim (hn ⟨he, ht⟩)

theorem satisfies_close : CloseOnlyAtOutcome spendOnly := by
  intro s e f hf
  unfold spendOnly at hf
  split at hf <;> simp at hf

theorem satisfies_moot : MootOnlyAtWithdrawal spendOnly := by
  intro s e f hf
  unfold spendOnly at hf
  split at hf <;> simp at hf

theorem satisfies_point : WorkPointClosesNothing spendOnly := by
  intro s e he
  simp only [spendOnly, he, show EventWorkPoint ≠ EventReport by decide, false_and, ↓reduceIte]

theorem satisfies_refused_again : RefusedAgainOpensNothing spendOnly := by
  intro s e he ha f hf
  have hempty (ss : State) : (spendOnly ss e).2 = [] := by
    unfold spendOnly
    split <;> rfl
  rw [hempty] at hf
  contradiction

/-- A valid passing planner report owes no task and opens nothing under `spendOnly`. -/
theorem misses_the_trigger :
    Valid (at_ 1) planner ∧ Passing (at_ 1) 200 planner ∧
    (spendOnly (at_ 1) (NewReport 200 planner)).2 = [] ∧
    (spendOnly (at_ 1) (NewReport 200 planner)).1.tasks = (at_ 1).tasks := by
  decide +kernel

#print axioms satisfies_open
#print axioms satisfies_close
#print axioms satisfies_moot
#print axioms satisfies_point
#print axioms satisfies_refused_again
#print axioms misses_the_trigger

end Acceptance.OpenOnceSilent
