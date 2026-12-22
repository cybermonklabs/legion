import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance (B3, the taken half): a valid report that moves nothing and clears `MergerOwed` is refused

doc.go rule 17 clears the reporting task's merger debt at its merger's completion. `Stays` (clause 16's outcome for a
valid report that moves nothing) states the whole output state as rule 17's taken state (`TakenState`), so
`mergerOwed` and `receipts` keep their values.

`twoTasks`: task `a` is done, its merger owed for entry 1; task `b` is at its tester's step. `broken` is
`Workflow.step` except on one input: `b`'s tester's valid report with no verdict, which it takes as the copy does and
then clears `mergerOwed`. `refutes` shows `ValidReportAdvances` rejects it; it still satisfies every C5 statement of the
entry (`satisfies_c5`). The merger's completion of `a` then asks no `judge_close` and writes no receipt
(`merger_completion_lost`): the issue's close is never judged.
-/

namespace AccWf.StillDropsMergerOwed

open Workflow Workflow.Witness

def taskB : Task :=
  { (default : Task) with id := "b", «at» := 1, state := TaskRunning, line := [stepOf Testing Tester "t"] }

def twoTasks : State :=
  { verifying with tasks := [{ task with «at» := 6, state := TaskDone }, taskB],
                   runs := verifying.runs ++ [{ run 1 Tester "t" 2 with task := "b" }] }

def stillB : Report := { tester "" with key := "tester-b", task := "b", entry := 2 }

def e0 : Event := NewReport 200 stillB

def broken (s : State) (e : Event) : State × List Effect :=
  if s = twoTasks ∧ e = e0 then ({ (step s e).1 with mergerOwed := [] }, (step s e).2) else step s e

/-- The case: `b`'s tester's report is valid and moves nothing; the plan does not attest; the issue waits for its
merger; the report spends its key. -/
theorem case_facts : Valid twoTasks stillB ∧ Still twoTasks 200 stillB ∧ twoTasks.attests = false ∧
    twoTasks.mergerOwed = [{ task := "a", entry := 1 }] ∧ (step twoTasks e0).1.applied ≠ twoTasks.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = twoTasks ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  have hc := h.at twoTasks 200 stillB
  have hb : broken twoTasks (NewReport 200 stillB) =
      ({ (step twoTasks e0).1 with mergerOwed := [] }, (step twoTasks e0).2) := by
    simp only [broken, e0, and_self, ↓reduceIte]
  unfold ValidReportAdvancesAt at hc
  rw [hb] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, c16, -⟩ := hc
  obtain ⟨-, -, -, -, -, -, L, hs⟩ :=
    (c16 case_facts.1 case_facts.2.1).1 case_facts.2.2.1 (by decide +kernel) (by decide +kernel)
  have hm : [] = twoTasks.mergerOwed := congrArg State.mergerOwed hs
  rw [case_facts.2.2.2.1] at hm
  cases hm

theorem satisfies_c5 : Transport.AllC5 broken := by
  refine Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_) (fun s e => ?_)
  · by_cases h : s = twoTasks ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = twoTasks ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2.2 ha
  · by_cases h : s = twoTasks ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]

/-- After `broken`, the merger's completion of `a` asks no `judge_close` and keeps no receipt; after the copy's step
it does both. -/
theorem merger_completion_lost :
    (step (step twoTasks e0).1 (NewReport 300 merger)).2.any (·.kind == EffectJudgeClose) = true ∧
    (step (step twoTasks e0).1 (NewReport 300 merger)).1.receipts ≠ [] ∧
    (step (broken twoTasks e0).1 (NewReport 300 merger)).2.any (·.kind == EffectJudgeClose) = false ∧
    (step (broken twoTasks e0).1 (NewReport 300 merger)).1.receipts = [] := by
  decide +kernel

#print axioms case_facts
#print axioms refutes
#print axioms satisfies_c5
#print axioms merger_completion_lost

end AccWf.StillDropsMergerOwed
