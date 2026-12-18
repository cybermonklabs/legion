import Cores.Workflow.Proofs

/-!
# B1's class: every valid report on an attesting plan falls under a clause that pins an outcome

The earlier acceptance's B1 was that a valid report on an attesting plan had no required outcome. `partition` shows
that every report falls under one of the hypotheses of the attesting clauses of `ValidReportAdvancesOn`
(`Proofs.lean`): `PassingStep` (clauses 24 and 34, split by `GateLets` and its negation `GateHoldsAny`),
`HeldImplementation` (27), `StillAttest` (28), a stuck round at reviewing (29), `FailedAttest` (31 to 33, split by
`NormalReturnAttest` and `EmptyFailedAttest`, `fail_split`), `ReviewAttestRefused` (35), `ReviewRejectRefused` (36), a
rejected round of a task whose work is on main (37, `MergedRejected`, read here on the round rule 17's taken step
reads), and since S3 the report of a stale step that runs again in place at its task's merge (38, `Case.rerun`).
`partition_valid` reads the rejected round on main as clause 37's own `MergedRejected` for a valid report on an
attesting plan. With `LateReviewed` (clause 20) this covers every valid report on an attesting plan. What each clause
pins is the frame question of `StuckForgesApproval.lean`, `StillDropsMergerOwed.lean` and `StuckForgetsHeldStart.lean`.
-/

namespace AccWf.AttestingPartition

open Workflow

theorem partition (s : State) (t : Core.Time) (r : Report) :
    PassingStep s t r ∨ HeldImplementation s r ∨ StillAttest s t r ∨
    (Case.stands s r = Reviewing ∧
      (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome = .roundStuck) ∨
    FailedAttest s t r ∨ ReviewAttestRefused s t r ∨ ReviewRejectRefused s t r ∨
    (Case.stands s r = Reviewing ∧
      (RoundRules.roundRule (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).1 = .roundRejected ∧
      (reviewRejects s t r).1 = false ∧ onMain (Case.task s r) = true) ∨
    Case.rerun s r = true := by
  by_cases hP : Case.stands s r = Planning ∨ Case.stands s r = Retro
  · rcases hP with h | h
    · exact Or.inl (Or.inl h)
    · exact Or.inl (Or.inr (Or.inl h))
  by_cases hI : Case.stands s r = Implementing
  · by_cases hh : r.gitHubUnread = true ∧ s.pullRequest.state = PullRequestOpen ∧ s.pullRequest.head ≠ r.commit
    · exact Or.inr (Or.inl ⟨hI, hh.1, hh.2.1, hh.2.2⟩)
    · cases hl : letsImplementationMove s.pullRequest
      · exact Or.inr (Or.inr (Or.inl (Or.inl ⟨hI, hl, hh⟩)))
      · exact Or.inl (Or.inr (Or.inr (Or.inl ⟨hI, hl, hh⟩)))
  by_cases hT : Case.stands s r = Testing ∨ Case.stands s r = StepPhase
  · by_cases hp : r.verdict = VerdictPass
    · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inl ⟨hT, hp⟩))))
    by_cases hf : r.verdict = VerdictFail
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (Or.inl ⟨hT, hf⟩)))))
    · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inl ⟨hT, hp, hf⟩))))
  by_cases hR : Case.stands s r = Reviewing
  · cases ho : (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome
    · exact Or.inr (Or.inr (Or.inl (Or.inr (Or.inr (Or.inl ⟨hR, RoundRules.rule_outcome ho⟩)))))
    · cases ha : (reviewApproves s t r).1
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hR, RoundRules.rule_outcome ho, ha⟩)))))
      · exact Or.inl (Or.inr (Or.inr (Or.inr (Or.inr ⟨hR, RoundRules.rule_outcome ho, ha⟩))))
    · cases hj : (reviewRejects s t r).1
      · cases hm : onMain (Case.task s r)
        · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨hR, RoundRules.rule_outcome ho, hj, hm⟩))))))
        · -- `cases` put `false` and `true` for the two reads in the inline disjunct.
          exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
            ⟨hR, RoundRules.rule_outcome ho, rfl, rfl⟩)))))))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (Or.inr ⟨hR, RoundRules.rule_outcome ho, hj⟩)))))
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hR, rfl⟩)))
  · cases hrr : Case.rerun s r
    · refine Or.inr (Or.inr (Or.inl (Or.inr (Or.inr (Or.inr ?_)))))
      exact ⟨fun h => hP (Or.inl h), fun h => hP (Or.inr h), hI, fun h => hT (Or.inl h), fun h => hT (Or.inr h), hR,
        hrr⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr rfl)))))))

/-- `partition` for a valid report on an attesting plan, the rejected round of a task whose work is on main read as
clause 37's `MergedRejected`: the round rule 17's taken step reads is the report's own (`roundRule_taken`). -/
theorem partition_valid {s : State} {t : Core.Time} {r : Report} (hv : Valid s r) (ha : s.attests = true) :
    PassingStep s t r ∨ HeldImplementation s r ∨ StillAttest s t r ∨
    (Case.stands s r = Reviewing ∧
      (reviewRound (takenSt s t r).s (reviewTask s t r) (completedRow s t r) t).outcome = .roundStuck) ∨
    FailedAttest s t r ∨ ReviewAttestRefused s t r ∨ ReviewRejectRefused s t r ∨ MergedRejected s t r ∨
    Case.rerun s r = true := by
  rcases partition s t r with h | h | h | h | h | h | h | ⟨hR, ho, -, hm⟩ | h
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr (Or.inl h))
  · exact Or.inr (Or.inr (Or.inr (Or.inl h)))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h)))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h))))))
  · refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hR, ?_, hm⟩)))))))
    rw [← roundRule_taken (t := t) hv ha]
    exact ho
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h)))))))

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
#print axioms partition_valid
#print axioms fail_split
#print axioms gate_split

end AccWf.AttestingPartition
