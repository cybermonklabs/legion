import Engine.Proofs.Ownership.Authority
import Engine.Proofs.R12a.ForeignRank

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6

theorem originalForeignRank : CertifiedOriginal Temporal (fun r _ => singleOwnership r) :=
  fun r input boot causal _ => Ownership.r9Ownership r input boot causal trivial

theorem foreignRankExactControl : r12_04_foreignFact :=
  foreignRankControlOfOwnership Ownership.r9Ownership

def ForeignRankCounterexample (mutant : Rules) : Prop :=
  ∃ (r : Runner mutant) (input : InputTrace) (n : Nat) (issue : IssueId) (rank : Nat),
    Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      (world (r.state n)).controller.proposedRank issue = some rank ∧
      (world (r.state n)).dispatch.rank issue ≠ some rank ∧ r.owner n ≠ .dispatch ∧
      (world (r.state (n + 1))).dispatch.rank issue = some rank ∧ ¬ singleOwnership r

theorem foreignRankSelectedCounterexample : ForeignRankCounterexample { fleet := .writesForeignRank } := by
  obtain ⟨original, mutant, input, _, boot, _, causal, _, fair, shared, _, proposed, old,
    _, _, owner, written, breaks⟩ := foreignRankConfiguredCounterexample
  refine ⟨mutant, input, 2, 0, 1, boot, causal, fair, ?_, ?_, ?_, written, breaks⟩
  · rw [← shared 2]
    exact proposed
  · rw [← shared 2, old]
    decide
  · rw [owner]
    decide

#print axioms originalForeignRank
#print axioms foreignRankExactControl
#print axioms foreignRankSelectedCounterexample

end Engine.V7.Contracts.Proofs.R12a
