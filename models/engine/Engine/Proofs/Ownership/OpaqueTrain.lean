import Engine.Proofs.Ownership.Delivery
import Engine.Proofs.R9.ModeEpoch
import Engine.Proofs.R9.QuietSample

namespace Engine.V7.Contracts.Ownership

/-- The external result supplies the outcome, not the engine's own
recording or publication. Those two steps follow from exact Dispatch service. -/
theorem opaqueTrain (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r) : OpaqueTrain r (project r input) := by
  have fits := causal.1
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := fits
  have configured : ∀ n, (r.state n).native.limits = some input.limits :=
    fun n => (r.configurationIsImmutable n).trans initial
  refine ⟨independentPass r input, finalizedDelivery r input boot causal.1, ?_⟩
  exact trainProgress r input boot dispatch
    (fun k => Proofs.R9.nextQuietSample r input.limits k configured)
    (fun k i x known m later =>
      let ⟨y, saved, _⟩ := Proofs.R9.issueModeEpochNeverBackwards r input.limits initial k i x known m later
      ⟨y, saved⟩)

#print axioms opaqueTrain

end Engine.V7.Contracts.Ownership
