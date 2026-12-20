import Cores.Workflow.Proofs

/-!
# B1's class: every valid report on an attesting plan falls under a clause that pins an outcome

The earlier acceptance's B1 was that a valid report on an attesting plan had no required outcome. `partition` shows
that every report falls under one of the hypotheses of the clauses of `ValidReportAdvancesAt` that read an attesting
plan: `PassingStep` (split by `GateLets` and its negation `GateHoldsAny`), `HeldImplementation`, `StillAttest`, a stuck
round at reviewing, `FailedAttest` (split by `NormalReturnAttest` and `EmptyFailedAttest`, `fail_split`),
`ReviewAttestRefused`, `ReviewRejectRefused`, and, since INFRA-3570 spec v129 R7, the failure every task of which is on
main (`MergedFailed`), the failure of a task whose own work is on main (`OwnMainFailed`), and, since spec v135 ("A review
round"), the review GitHub does not decide (`githubDecidesOf` false: the task's own work, or every input its step
attests, is on main), whose failure names no task, decided by its report alone (`ReviewOnMain`). Each case but the last
three holds work not on main whose failure does not go on (`mergedOf` false and, at a review, GitHub deciding the step).
With `LateReviewed` this covers every valid report on an attesting plan. What each clause pins
is the frame question of `StuckForgesApproval.lean`, `StillDropsMergerOwed.lean` and `StuckForgetsHeldStart.lean`.
-/

namespace AccWf.AttestingPartition

open Workflow

theorem onMain_of_ownReturns {s : State} {t : Core.Time} {r : Report} (h : ownReturns s t r = true) :
    onMain (Case.task s r) = true := by
  simp only [ownReturns, Bool.and_eq_true] at h
  exact h.1

theorem partition (s : State) (t : Core.Time) (r : Report) :
    PassingStep s t r ∨ HeldImplementation s r ∨ StillAttest s t r ∨
    (Case.stands s r = Reviewing ∧
      (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome = .roundStuck ∧
      mergedOf s t r = false ∧ githubDecidesOf s t r = true) ∨
    FailedAttest s t r ∨ ReviewAttestRefused s t r ∨ ReviewRejectRefused s t r ∨
    MergedFailed s t r ∨ OwnMainFailed s t r ∨ ReviewOnMain s t r := by
  by_cases hP : Case.stands s r = Planning ∨ Case.stands s r = Retro
  · rcases hP with h | h
    · exact Or.inl (Or.inl h)
    · exact Or.inl (Or.inr (Or.inl h))
  by_cases hI : Case.stands s r = Implementing
  · by_cases hh : r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit
    · exact Or.inr (Or.inl ⟨hI, hh.1, hh.2.1, hh.2.2⟩)
    · cases hl : appliesImplementation s.pullRequest
      · exact Or.inr (Or.inr (Or.inl (Or.inl ⟨hI, hl, hh⟩)))
      · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨hI, hl, hh⟩)))
  by_cases hT : Case.stands s r = Testing ∨ Case.stands s r = StepPhase
  · by_cases hp : r.verdict = VerdictPass
    · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨hT, hp⟩))))
    by_cases hf : r.verdict = VerdictFail
    · cases hm : mergedOf s t r
      · cases ho : onMain (Case.task s r)
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨Or.inl ⟨hT, hf, ho⟩, hm⟩))))
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨ho, hm, Or.inl ⟨hT, hf⟩⟩))))))))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨Or.inl ⟨hT, hf⟩, hm⟩)))))))
    · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inl ⟨hT, hp, hf⟩))))
  by_cases hR : Case.stands s r = Reviewing
  · cases hm : mergedOf s t r
    case true => exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨Or.inr hR, hm⟩)))))))
    cases hw : ownReturns s t r
    case true => exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
      ⟨onMain_of_ownReturns hw, hm, Or.inr ⟨hR, hw⟩⟩))))))))
    cases hon : githubDecidesOf s t r
    case false => exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr
      ⟨hR, hon, hm, hw⟩))))))))
    cases ho : (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome
    · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inr (Or.inl ⟨hR, RoundRules.rule_outcome ho, hm, hon⟩)))))
    · cases ha : (reviewApproves s t r).1
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hR, RoundRules.rule_outcome ho, ha, hm, hon⟩)))))
      · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr ⟨hR, RoundRules.rule_outcome ho, ha, hm, hon⟩))))
    · cases hj : (reviewRejects s t r).1
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
          ⟨hR, RoundRules.rule_outcome ho, hj, hm, hon⟩))))))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨Or.inr ⟨hR, RoundRules.rule_outcome ho, hj, hon⟩, hm⟩))))
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hR, rfl, rfl, rfl⟩)))
  · refine Or.inr (Or.inr (Or.inl (Or.inr (Or.inr (Or.inr ?_)))))
    exact ⟨fun h => hP (Or.inl h), fun h => hP (Or.inr h), hI, fun h => hT (Or.inl h), fun h => hT (Or.inr h), hR⟩

/-- A fail on an attesting plan falls under clause 31 (a normal return: the task implements, or its step attests no
input), 32 (the inputs it returns, wherever some input failed: LEGION's decision of 2026-12-16 16:46Z) or 33. -/
theorem fail_split (s : State) (t : Core.Time) (r : Report) :
    NormalReturnAttest s t r ∨
    (implements (failTask s t r) = false ∧
      attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» ≠ [] ∧
      failedOf (failBase s t r) (Case.index s r) ≠ []) ∨
    EmptyFailedAttest s t r := by
  cases hi : implements (failTask s t r)
  · by_cases hn : attestedInputs (failBase s t r).s (failTask s t r) (failTask s t r).«at» = []
    · exact Or.inl (Or.inr hn)
    · by_cases hf : failedOf (failBase s t r) (Case.index s r) = []
      · exact Or.inr (Or.inr ⟨hi, hn, hf⟩)
      · exact Or.inr (Or.inl ⟨rfl, hn, hf⟩)
  · exact Or.inl (Or.inl hi)

/-- `PassingStep` falls under clause 24 or 34. -/
theorem gate_split (s : State) (t : Core.Time) (r : Report) : GateLets s t r ∨ GateHoldsAny s t r :=
  Classical.em _

#print axioms partition
#print axioms fail_split
#print axioms gate_split

end AccWf.AttestingPartition
