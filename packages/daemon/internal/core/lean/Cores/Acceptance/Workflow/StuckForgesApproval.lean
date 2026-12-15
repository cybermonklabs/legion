import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Acceptance defect: a valid report at a stuck review round may forge the reviewer's approval

`StuckOutcome` (`Proofs.lean:3452-3455`), clause 19 of `ValidReportAdvances`, pins the stuck round's applied keys,
`movedAt`, tasks, runs, owed tasks and effects, and leaves `rows` free. doc.go rule 17 says the row "takes r's
Claim, Commit, Verdict, Summary, Record, Version, Body, Session and FailedTasks"; a report never writes the
row's review `Decision` (that is GitHub's review, read in by other facts).

`broken` is `Workflow.step` except on one input: the reviewer's valid report at the undecided round of
`Witness.reviewing default` (stuck undecided, no plan attestation). It takes the report as the copy does and then
writes `approved` at the pull request's head into the reviewer's row. `broken` satisfies `ValidReportAdvances`
and every other step-function statement of the entry (`Transport.c5_of_report_state`). The same reviewer's next
report then finds an approved round and moves task `a` on to its retro, where the copy's step leaves it stuck at
reviewing (`forged_approval_moves_on`).
-/

namespace AccWf.StuckForgesApproval

open Workflow Workflow.Witness

def s0 : State := reviewing default
def e0 : Event := NewReport 200 reviewer

def forge (rows : List Row) : List Row :=
  rows.map (fun row => if row.role == Reviewer then { row with decision := approved } else row)

def broken (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = e0 then ({ (step s e).1 with rows := forge (step s e).1.rows }, (step s e).2) else step s e

/-- The case is a valid, stuck reviewer's report on a plan that does not attest. -/
theorem case_facts : Valid s0 reviewer ∧ Stuck s0 200 reviewer ∧ s0.attests = false ∧
    (step s0 e0).1.applied ≠ s0.applied := by
  decide +kernel

theorem broken_other {s : State} {e : Event} (h : ¬ (s = s0 ∧ e = e0)) : broken s e = step s e := by
  simp only [broken, h, ↓reduceIte]

theorem satisfies_report : ValidReportAdvances broken := by
  intro s t r
  by_cases h : s = s0 ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = reviewer := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances s0 200 reviewer
    have hb : broken s0 (NewReport 200 reviewer) =
        ({ (step s0 e0).1 with rows := forge (step s0 e0).1.rows }, (step s0 e0).2) := by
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
    -- clause 19, the stuck round, and clause 23, the allocator: the forged rows are read by neither
    · intro hv hst
      refine ⟨fun ha => ?_, fun ha => absurd ha (by decide)⟩
      exact (c19 hv hst).1 ha
    · exact c23
  · have heq : broken s (NewReport t r) = step s (NewReport t r) := broken_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem satisfies_c5 : Transport.AllC5 broken := by
  refine Transport.c5_of_report_state broken (fun s e hk => broken_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => broken_other fun h => ?_)
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · by_cases h : s = s0 ∧ e = e0
    · simp only [broken, h, and_self, ↓reduceIte]
    · rw [broken_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact case_facts.2.2.2 ha

/-- The forged approval moves task `a` on at the reviewer's next report; the copy keeps it at reviewing. -/
theorem forged_approval_moves_on :
    ((broken s0 e0).1.rows.map (·.decision.state)) = [DecisionApproved] ∧
    ((step s0 e0).1.rows.map (·.decision.state)) = [""] ∧
    ((step (broken s0 e0).1 (NewReport 300 { reviewer with key := "Reviewer-again" })).1.tasks.getD 0 default).«at» = 5 ∧
    ((step (step s0 e0).1 (NewReport 300 { reviewer with key := "Reviewer-again" })).1.tasks.getD 0 default).«at» = 4 := by
  decide +kernel

#print axioms case_facts
#print axioms satisfies_report
#print axioms satisfies_c5
#print axioms forged_approval_moves_on

end AccWf.StuckForgesApproval
