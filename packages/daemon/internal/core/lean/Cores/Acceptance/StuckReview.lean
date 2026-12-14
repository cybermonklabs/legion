import Cores.Workflow.Proofs

/-!
# Acceptance defect: a valid report at a stuck review round has no required outcome

On a plan that does not attest, a valid current report is `Passing`, `Failed`, `HeldImplementation`,
`Stuck` or `Still` (`outcomes_partition`), and `Valid` excludes every refusal clause
(`valid_excludes_refusals`). `ValidReportAdvances` states an outcome for each case but `Stuck`.
`stuck_unconstrained` is a concrete valid, stuck reviewer's report that no clause constrains, so
any answer to it satisfies the statement.

Once the statement states the stuck round's outcome, the clause list covers the partition and this
module's `stuck_unconstrained` documents a covered case.
-/

namespace Acceptance.StuckReview

open Workflow Workflow.Witness

theorem outcomes_partition (s : State) (t : Core.Time) (r : Report) :
    Passing s t r ∨ Failed s t r ∨ HeldImplementation s r ∨ Stuck s t r ∨ Still s t r := by
  by_cases hp : Passing s t r
  · exact Or.inl hp
  · by_cases hf : Failed s t r
    · exact Or.inr (Or.inl hf)
    · by_cases hh : HeldImplementation s r
      · exact Or.inr (Or.inr (Or.inl hh))
      · by_cases hst : Stuck s t r
        · exact Or.inr (Or.inr (Or.inr (Or.inl hst)))
        · exact Or.inr (Or.inr (Or.inr (Or.inr ⟨hp, hf, hh, hst⟩)))

theorem valid_excludes_refusals (s : State) (r : Report) (hV : Valid s r) :
    ¬ InvalidReturnTo r ∧ ¬ AppliedSame s r ∧ ¬ ChangedRetry s r ∧ ¬ NoRun s r ∧
    ¬ StaleAttempt s r ∧ ¬ AnotherAuthor s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧
    ¬ Invalid s r ∧ ¬ Fenced s r ∧ ¬ AttestRefused s r := by
  have hJ := hV.1.1
  have hNR := hV.1.2
  have hWorker := hJ.1.2
  have hTask := hJ.1.1
  have hServes := hTask.1
  have hFresh := hServes.1
  have hf := Fresh.bools hServes.1
  rcases hFresh with ⟨h0, h1, h2, h3⟩
  refine ⟨hf.1, ?_, ?_, ?_, ?_, ?_, hJ.2.1, hJ.2.2, ?_, ?_, ?_⟩
  · intro h; exact Bool.false_ne_true (h1.symm.trans h.2.1)
  · intro h
    rcases h.2 with h | h
    · exact Bool.false_ne_true (h1.symm.trans h.1)
    · exact h2 h.2
  · intro h
    rcases hServes.2 with hS | hS
    · exact Bool.false_ne_true (hS.2.symm.trans h.2.2)
    · exact hS.1 h.2.1
  · intro h
    rcases hServes.2 with hS | hS
    · exact h.2.1 hS.1
    · exact h.2.2.elim (fun h => h hS.2.1) (fun h => h hS.2.2)
  · intro h
    rcases hWorker with hW | hW | hW | hW
    · exact h.2.1 hW
    · exact h.2.2.1 hW
    · exact h.2.2.2.1 hW
    · exact h.2.2.2.2 hW
  · intro h
    rcases h with h | h | h
    · exact h3 h.2.2.2
    · rcases h.2 with hA | hN | hP
      · exact hTask.2.1 hA
      · exact Bool.false_ne_true (hN.symm.trans hTask.2.2.1)
      · exact hTask.2.2.2 hP
    · exact hNR h.2
  · intro h
    exact hNR (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h.2.2.2.2)))))
  · intro h
    exact hNR (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h.2.2.2.2.2))))))

/-- A valid reviewer's report at an undecided, stuck round on a plan that does not attest: it is
none of the cases the statement constrains. -/
theorem stuck_unconstrained :
    Valid (reviewing default) reviewer ∧ (reviewing default).attests = false ∧
    Stuck (reviewing default) 200 reviewer ∧
    ¬ Passing (reviewing default) 200 reviewer ∧ ¬ Failed (reviewing default) 200 reviewer ∧
    ¬ HeldImplementation (reviewing default) reviewer ∧ ¬ Still (reviewing default) 200 reviewer := by
  decide +kernel

#print axioms outcomes_partition
#print axioms valid_excludes_refusals
#print axioms stuck_unconstrained

end Acceptance.StuckReview
