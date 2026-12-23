import Engine.Proofs.R12a2.DirectWorking
import Engine.Proofs.R12b.AdmissionCertificate

namespace Engine.V7.Proofs.R12b

open Contracts

theorem certifiedNoReservation : r12_16_noReservation :=
  Contracts.Proofs.R12a2.unreservedTurnOfSafety admission certifiedAdmission
    (fun _ _ safe => safe.2.2.1)

#print axioms certifiedNoReservation

end Engine.V7.Proofs.R12b
