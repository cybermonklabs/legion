import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance defect (B3, the taken half): a valid report that moves nothing may clear `MergerOwed`

The earlier acceptance's B3 said refusals and taken outcomes leave the merger's wait and receipts free. Refusals are
pinned now (`Refused`, `RefusedSpent`). A taken outcome is not: `Stays` (`Proofs.lean:963-965`), clause 16's outcome
for a valid report that moves nothing, pins tasks, runs, rows, owed tasks and effects, and leaves `mergerOwed` and
`receipts` free. doc.go rule 17 changes MergerOwed only at the merger's completion in verifying.

`twoTasks`: task `a` verifies, its merger owed (`Witness.verifying`); task `b` is at its tester's step. `broken` is
`Workflow.step` except on one input: `b`'s tester's valid report with no verdict, which it takes as the copy does and
then clears `mergerOwed`. `broken` satisfies `ValidReportAdvances` and every other step-function statement of the
entry. The merger's completion of `a` then asks no `judge_close` and writes no receipt (`merger_completion_lost`):
the issue's close is never judged.
-/

namespace AccWf.StillDropsMergerOwed

open Workflow Workflow.Witness

def taskB : Task :=
  { (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := [stepOf Testing Tester "t"] }

def twoTasks : State :=
  { verifying with tasks := verifying.tasks ++ [taskB], runs := verifying.runs ++ [{ run 1 Tester "t" 2 with task := "b" }] }

def stillB : Report := { tester "" with key := "tester-b", task := "b", entry := 2 }

def e0 : Event := NewReport 200 stillB

def broken (s : State) (e : Event) : State × List Effect :=
  if s = twoTasks ∧ e = e0 then ({ (step s e).1 with mergerOwed := false }, (step s e).2) else step s e

/-- The case: `b`'s tester's report is valid and moves nothing; the plan does not attest; the issue waits for its
merger; the report spends its key. -/
theorem case_facts : Valid twoTasks stillB ∧ Still twoTasks 200 stillB ∧ twoTasks.attests = false ∧
    twoTasks.mergerOwed = true ∧ (step twoTasks e0).1.applied ≠ twoTasks.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = twoTasks ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = twoTasks ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = stillB := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances twoTasks 200 stillB
    have hb : broken twoTasks (NewReport 200 stillB) =
        ({ (step twoTasks e0).1 with mergerOwed := false }, (step twoTasks e0).2) := by
      simp only [broken, e0, and_self, ↓reduceIte]
    unfold ValidReportAdvancesAt at hc ⊢
    rw [hb]
    obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22,
      c23, c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := hc
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | skip
    -- clause 16, a valid report that moves nothing, and clause 23, the allocator: neither reads `mergerOwed`
    · intro hv hst
      refine ⟨fun ha => ?_, fun ha => absurd ha (by decide)⟩
      exact (c16 hv hst).1 ha
    · exact c23
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem satisfies_c5 : Transport.AllC5 broken := by
  refine Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_)
  · by_cases h : s = twoTasks ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = twoTasks ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.2 ha

/-- After `broken`, the merger's completion of `a` asks no `judge_close` and keeps no receipt; after the copy's step
it does both. -/
theorem merger_completion_lost :
    (step (step twoTasks e0).1 (NewReport 300 merger)).2.any (·.kind == EffectJudgeClose) = true ∧
    (step (step twoTasks e0).1 (NewReport 300 merger)).1.receipts ≠ [] ∧
    (step (broken twoTasks e0).1 (NewReport 300 merger)).2.any (·.kind == EffectJudgeClose) = false ∧
    (step (broken twoTasks e0).1 (NewReport 300 merger)).1.receipts = [] := by
  decide +kernel

#print axioms case_facts
#print axioms satisfies_report
#print axioms satisfies_c5
#print axioms merger_completion_lost

end AccWf.StillDropsMergerOwed
