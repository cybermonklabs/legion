import Engine.Proofs.R9ADelivery.FreshReady
import Engine.Proofs.R9A.SendOrigin

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem configuredFromCausal (r : Runner Original) (input : InputTrace)
    (causal : CausalInputs r input) (n : Nat) : (r.state n).native.limits = some input.limits := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  exact (r.configurationIsImmutable n).trans configured

private theorem noCancelSentTicket (r : Runner Original) (input : InputTrace) {send m id : Nat}
    {key : EscalationKey} (before : send < m) (sent : StartSent r send id key) :
    ¬ (project r input).cancelledStart m id := by
  rintro ⟨issue, taken⟩
  have step := r.nativeStepAt m _ taken (by intro _ h; cases h)
  have unsent := step.drainEffect.cancelledStartUnsent
  have persists := R9A.sentBitPersists r (send + 1) id sent.2.1 m (Nat.succ_le_of_lt before)
  exact Option.noConfusion (unsent.symm.trans persists)

/-- An available ready frame either establishes authority on its own sent architect
or resolves on a real invalidation of that ticket. An unsent-start cancellation
cannot excuse a sent frame. -/
theorem freshReadyConnectsOrInvalidates (r : Runner Original) (input : InputTrace)
    (causal : CausalInputs r input) {send id : Nat} {ticket : StartClock}
    (service : ReadyFrameService r (project r input)) (ticketRole : ticket.role = .architect)
    (available : RuntimeAvailable r (project r input) send id ticket) :
    ∃ m > send,
      (Seen r m (.connected id) ∧ (world (r.state (m + 1))).currentArchitect ticket.key id) ∨
      ¬ (timed (r.state m)).current ticket.key ∨
      ∃ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row ∧
        row.modeEpoch ≠ (project r input).attemptMode id := by
  obtain ⟨arrival, m, afterSend, afterArrival, resolution, _⟩ := availableReadyResolution service available
  have later := Nat.lt_of_lt_of_le afterSend afterArrival
  refine ⟨m, later, ?_⟩
  rcases resolution with ready | (runChanged | modeChanged | cancelled)
  · have atM := R9A.startTicketPersists r send id ticket available.1 m (Nat.le_of_lt later)
    exact Or.inl ⟨ready, configuredConnectionMakesExactArchitect r m id input.limits
      (configuredFromCausal r input causal m) ticket atM ticketRole ready⟩
  · exact Or.inr (Or.inl runChanged)
  · exact Or.inr (Or.inr modeChanged)
  · exact (noCancelSentTicket r input later available.2.1 cancelled).elim

#print axioms freshReadyConnectsOrInvalidates

end Engine.V7.Contracts.Proofs.R9ADelivery
