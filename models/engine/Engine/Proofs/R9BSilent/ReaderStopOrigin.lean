import Engine.Proofs.R9A.StopCausality
import Engine.Proofs.R9ADelivery.AuthorityExit

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A causal stop feed retires only older run keys. It cannot end the
architect still current for the run being checked. -/
theorem currentReaderCannotEndByCausalStop (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (n : Nat) (key : EscalationKey) (reader : SessionId) (receipt : StopReceipt)
    (current : (timed (r.state n)).current key)
    (running : (world (r.state n)).currentArchitect key reader)
    (selected : r.event n = .applyStop receipt) : (world (r.state (n+1))).currentArchitect key reader := by
  apply Classical.byContradiction
  intro lost
  have ended := R9ADelivery.architectLossEndsExactAttempt r boot n key reader running lost
  have native := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at native
  obtain ⟨_, _, applied, _⟩ := native.appliesStopReceipt
  have effect := NativeTiming.applyStopExactly (r.state n).fleet receipt reader ⟨key, .architect, .running⟩ running.2
  change (r.state (n+1)).fleet.fleet.engine.world.daemon.attempts reader = _ at ended
  rw [applied] at ended
  rw [ended] at effect
  split at effect <;> rename_i retired
  · exact (R9A.appliedStopAlreadyInvalidates r input boot causal n receipt _ selected retired) current
  · cases effect

#print axioms currentReaderCannotEndByCausalStop

end Engine.V7.Contracts.Proofs.R9BSilent
