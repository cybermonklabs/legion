import Engine.Proofs.R9ADelivery.AbortServiceGuards
import Engine.WakeCutoverControl

namespace Engine.V7.Contracts.Proofs.R9ADelivery

/-- A real late check and covered abort leave the current run with no lawful
reader. The only possible omitted actions are not among the required recurring
service selectors. The actual nudge and grant delivery occur in the prefix. -/
theorem staleAbortFairCounterexample (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, ∃ input : InputTrace, Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ LiveDelivery r (project r input) := by
  have fair : Temporal (staleAbortRun merge) :=
    (staleAbortPrefix merge).temporalJoin (staleAbortTail merge) rfl (staleAbortJoinState merge) rfl
      (staleAbortPrefixCarriesRelease merge) (staleAbortTailTemporal merge)
  exact ⟨staleAbortRun merge, staleAbortInputs merge, staleAbortBoots merge,
    staleAbortInputFits merge, fair, staleAbortRefutesLiveDelivery merge _⟩

/-- A different boundary case: a check can open after the covered A1
installation, while the old attempt still satisfies run-key authority. -/
theorem legacyCheckCanTriggerLiveDelivery (merge : OpaqueMerge.State) :
    ∃ s key,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      DutyExecutable s key (.work 7) ∧ (world s).currentArchitect key 3 ∧
      ((s.native.drain.ledger (timed s) key.issue).phase = .active .a1) ∧
      ¬ ActiveDeliveryReader s key 3 := by
  have witness := R9.staleLegacySilenceControl merge
  refine ⟨_, ⟨0, 0⟩, witness.1, ?_, witness.2.1, rfl, ?_⟩
  · refine ⟨witness.2.2.1, ⟨_, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, witness.2.1⟩⟩
    rintro ⟨_, _, unregistered, _⟩
    cases unregistered
  · rintro (noLimits | ⟨⟨_, _, _, _, notA1, _⟩, _⟩)
    · cases noLimits
    · cases notA1

#print axioms legacyCheckCanTriggerLiveDelivery

#print axioms staleAbortFairCounterexample

end Engine.V7.Contracts.Proofs.R9ADelivery
