import Engine.Proofs.R12b.AdmissionReserve
import Engine.Proofs.R12b.AdmissionFirstTurn
import Engine.Proofs.R12b.AdmissionDischarge

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

theorem certifiedAdmission : CertifiedOriginal Temporal admission := by
  intro r input boot causal temporal
  exact ⟨originalReserveSafe r boot input causal.1, originalGrantSafe r boot input causal.1,
    originalFirstTurnSafe r boot input causal.1, originalSlotRetention r boot,
    originalSlotDischarge r boot input causal.1 temporal⟩

#print axioms certifiedAdmission

end Engine.V7.Proofs.R12b
