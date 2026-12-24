import Engine.Proofs.R12a2.ReadyFork
import Engine.Proofs.R9AReady.Service

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet

/-- The original ready-control arm satisfies the full configured service
premises and exercises the theorem on an actual timely runtime input. -/
theorem readyFrameServiceWitness :
    ∃ (r : Runner Original) (input : InputTrace) (send id : Nat) (ticket : StartClock),
      Boots r ∧ CausalInputs r input ∧ Temporal r ∧ RuntimeAvailable r (project r input) send id ticket ∧
      ∃ settled > send, Seen r settled (.connected id) ∨ StartNoLongerOwed r (project r input) settled id ticket.key := by
  obtain ⟨r, input, send, id, ticket, boot, causal, temporal, written, sent, arrival, later, ready, timely,
    unanswered, current⟩ := R12a2.configuredTimelyReadyWitness
  obtain ⟨settled, bound, selected, _⟩ :=
    readyFrameService r input boot causal temporal send arrival id ticket written sent later ready timely unanswered current
  exact ⟨r, input, send, id, ticket, boot, causal, temporal,
    ⟨written, sent, arrival, later, timely, ready, unanswered, current⟩, settled, Nat.lt_of_lt_of_le later bound, selected⟩

#print axioms readyFrameServiceWitness

end Engine.V7.Contracts.Proofs.R9AReady
