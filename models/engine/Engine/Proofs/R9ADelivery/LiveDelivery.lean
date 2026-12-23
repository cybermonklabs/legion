import Engine.Proofs.R9ADelivery.AbortServiceGuards

namespace Engine.V7.Contracts.Proofs.R9ADelivery

/-- A real late check and covered abort leave the current run with no lawful
reader. The only possible omitted actions are not among the required recurring
service selectors. The actual nudge and grant delivery occur in the prefix. -/
theorem staleAbortFairCounterexample (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) input, Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ LiveDelivery r (project r input) := by
  have fair : Temporal (staleAbortRun merge) :=
    (staleAbortPrefix merge).temporalJoin (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl
      (staleAbortPrefixCarriesRelease merge) (staleAbortTailTemporal merge)
  exact ⟨staleAbortRun merge, staleAbortInputs merge, staleAbortBoots merge,
    staleAbortInputFits merge, fair, staleAbortRefutesLiveDelivery merge _⟩

#print axioms staleAbortFairCounterexample

end Engine.V7.Contracts.Proofs.R9ADelivery
