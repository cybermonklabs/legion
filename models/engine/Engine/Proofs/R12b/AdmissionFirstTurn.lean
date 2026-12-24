import Engine.Proofs.R12b.AdmissionGrant
import Engine.Proofs.R12b.AdmissionTurnOrigin
import Engine.Proofs.R9A.StartOrigin

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

/-- The first-turn receipt consumes the actual ticket from the admitted
start, and an unchanged run epoch keeps that exact slot through receipt. -/
theorem originalFirstTurnSafe (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) : FirstTurnSafe r := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := fits
  intro n id key role before after
  have configured := (r.configurationIsImmutable n).trans initial
  obtain ⟨current, ticket, stored, sameKey, _⟩ := originalTurnHasCurrentTicket r n id key role configured before after
  obtain ⟨origin, earlier, written⟩ := Contracts.Proofs.R9A.startTicketOrigin r boot n id ticket stored
  have emitted := Contracts.Proofs.R9A.startWrittenHasLabel r origin id ticket written
  rw [sameKey] at emitted
  have staged := originalStageHasAdmittedSlot r origin key id emitted
  exact ⟨current, originalAdmittedSlotPersists r boot (Nat.le_of_lt earlier) staged current⟩

#print axioms originalFirstTurnSafe

end Engine.V7.Proofs.R12b
