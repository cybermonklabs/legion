import Engine.WakeCutoverControl

namespace Engine.V7.Contracts.Proofs.R9ADelivery

/-- A check can create new work after the covered A1 installation, even
while the old attempt still has authority by run key alone. -/
theorem legacyCheckCanTriggerLiveDelivery (merge : OpaqueMerge.State) :
    ∃ s key,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      DutyExecutable s key (.work 7) ∧ (world s).currentArchitect key 3 ∧
      (s.native.drain.ledger (timed s) key.issue).phase = .active .a1 ∧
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

end Engine.V7.Contracts.Proofs.R9ADelivery
