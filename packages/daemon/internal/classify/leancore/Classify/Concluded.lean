import Classify.Proofs

/-!
**A head's checks are concluded only where a settlement stands for it.** `ChecksConcludedOnHead`
(one of `MergeOutcomeOf`'s conditions for ending an approved round on `blocked`) reads the runs of
the fence reported on the current head; `Settled` says a settlement stands for that head. With
stamped fences the first implies the second, so after every sequence of facts from a stamped
record the daemon never reads a head's checks as concluded from another head's settlement.
-/
namespace Classify

theorem checksConcluded_settled {pr : PR} (h : Stamped pr) (hc : checksConcludedOnHead pr = true) :
    settled pr = true := by
  unfold checksConcludedOnHead headRuns at hc
  rw [items_grown] at hc
  obtain ⟨r, hr, hp⟩ : ∃ r ∈ items pr.checkRuns, (r.head != "" && r.head == pr.headSHA) = true := by
    cases hl : (items pr.checkRuns).filter (fun r => r.head != "" && r.head == pr.headSHA) with
    | nil => simp [hl] at hc
    | cons r rs =>
      have hm : r ∈ (items pr.checkRuns).filter (fun r => r.head != "" && r.head == pr.headSHA) := by
        rw [hl]; simp
      exact ⟨r, (List.mem_filter.mp hm).1, (List.mem_filter.mp hm).2⟩
  have hstamp := h.1.1 r hr
  simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hp
  unfold settled
  simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, beq_iff_eq]
  rw [← hstamp]
  exact ⟨hp.1, hp.2⟩

/-- After every sequence of facts from a stamped record, a head whose checks read as concluded is
a head a settlement stands for. -/
theorem concluded_only_where_settled (pr : PR) (facts : List Fact) (h : Stamped pr)
    (hc : checksConcludedOnHead (facts.foldl Fact.apply pr) = true) :
    settled (facts.foldl Fact.apply pr) = true :=
  checksConcluded_settled (stamped_after_every_sequence pr facts h) hc

end Classify
