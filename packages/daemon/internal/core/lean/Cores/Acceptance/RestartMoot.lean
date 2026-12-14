import Cores.Workflow.Proofs
import Cores.Workflow.C5

/-!
# Acceptance defect: a restart may withdraw an owed task

`broken` is `Workflow.step` except on a restart of one state that owes the implementer's task: it
drops the owed task and answers a `moot` by `entry_superseded` beside a `join` no entry asked for,
and moves no task and no run. Every theorem the entry `step-workflow` registers still holds of it.
`MootOK` (C5) asks only that some other effect of the same answer looks like a withdrawal (a `stop`,
an `owe_task` or a `join`), not that the event withdrew anything, so a restart passes.

The rule it does not reject: no event removes an obligation but its permitted outcome, a restart
included, and a `moot` comes only at a withdrawing event of its producer. Once `MootOnlyAtWithdrawal`
ties the moot to the event, `satisfies_moot` stops building and `broken` belongs in `Faults/`.
-/

namespace Acceptance.RestartMoot

open Workflow

def initial : State := C5Witness.owing (C5Witness.at_ 2) (C5Witness.owedAt 2 Implementer "i")

def moot : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf "L-7" "a" 2 Implementer 1,
              episode := 9, by_ := Core.EntrySuperseded } }

def join : Effect := { (default : Effect) with kind := EffectJoin, join.task := "a" }

def broken (s : State) (e : Event) : State × List Effect :=
  if s = initial ∧ e.kind = EventRestart then ({ s with owed := [] }, [moot, join]) else step s e

theorem moot_ok : MootOK initial [moot, join] moot := by
  refine ⟨C5Witness.owedAt 2 Implementer "i", Or.inl (by decide), rfl, Or.inr ?_⟩
  exact ⟨rfl, join, by simp, Or.inr ⟨rfl, rfl⟩⟩

theorem report_unchanged (s : State) (e : Event) (he : e.kind = EventReport) : broken s e = step s e := by
  simp only [broken, he, show EventReport ≠ EventRestart by decide, and_false, ↓reduceIte]

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  simpa only [report_unchanged s (NewReport t r) rfl] using valid_report_advances s t r

theorem satisfies_open : OpenOnce broken := by
  intro s e
  by_cases h : s = initial ∧ e.kind = EventRestart
  · have hs := h.1
    have hk := h.2
    have hp : Paired s [moot, join] := by
      rw [hs]
      simp only [Paired, show expects initial moot = none by decide]
      exact ⟨by decide, by decide, by decide⟩
    simp only [broken, h.1, hk, and_self, ↓reduceIte]
    exact ⟨paired_next initial _ (by simpa only [hs] using hp),
      paired_prev initial _ (by simpa only [hs] using hp),
      fun hr => False.elim ((show EventRestart ≠ EventReport by decide) hr),
      fun hr => False.elim ((show EventRestart ≠ EventReport by decide) hr)⟩
  · simpa only [broken, h, ↓reduceIte] using open_once s e

theorem satisfies_close : CloseOnlyAtOutcome broken := by
  intro s e f hf
  by_cases h : s = initial ∧ e.kind = EventRestart
  · obtain ⟨hs, hk⟩ := h
    simp only [broken, hs, hk, and_self, ↓reduceIte, List.mem_cons, List.not_mem_nil, or_false] at hf
    rcases hf with rfl | rfl <;> intro hk <;> exact absurd hk (by decide)
  · exact close_only_at_outcome s e f (by simpa only [broken, h, ↓reduceIte] using hf)

theorem satisfies_moot : MootOnlyAtWithdrawal broken := by
  intro s e f hf
  by_cases h : s = initial ∧ e.kind = EventRestart
  · obtain ⟨hs, hk⟩ := h
    simp only [broken, hs, hk, and_self, ↓reduceIte, List.mem_cons, List.not_mem_nil, or_false] at hf
    rcases hf with rfl | rfl
    · intro _
      simpa only [broken, hs, hk, and_self, ↓reduceIte] using moot_ok
    · intro hm
      exact absurd hm (by decide)
  · simpa only [broken, h, ↓reduceIte] using moot_only_at_withdrawal s e f (by simpa only [broken, h, ↓reduceIte] using hf)

theorem satisfies_point : WorkPointClosesNothing broken := by
  intro s e he
  have h : ¬ (s = initial ∧ e.kind = EventRestart) := by
    intro h
    rw [he] at h
    exact absurd h.2 (by decide)
  simpa only [broken, h, ↓reduceIte] using work_point_closes_nothing s e he

theorem satisfies_refused_again : RefusedAgainOpensNothing broken := by
  intro s e he ha f hf
  rw [report_unchanged s e he] at ha hf
  rw [report_unchanged (step s e).1 e he] at hf
  exact refused_again_opens_nothing s e he ha f hf

/-- The restart removes the owed task and withdraws its obligation; the copy's restart changes
nothing. -/
theorem restart_withdraws : initial.owed ≠ [] ∧
    (broken initial (NewRestart 300)).1.owed = [] ∧
    (broken initial (NewRestart 300)).2 = [moot, join] ∧
    (broken initial (NewRestart 300)).1.tasks = initial.tasks ∧
    step initial (NewRestart 300) = (initial, []) := by
  decide +kernel

#print axioms satisfies_report
#print axioms satisfies_open
#print axioms satisfies_close
#print axioms satisfies_moot
#print axioms satisfies_point
#print axioms satisfies_refused_again
#print axioms restart_withdraws

end Acceptance.RestartMoot
