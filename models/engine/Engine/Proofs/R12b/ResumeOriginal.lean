import Engine.Proofs.R9.R9B
import Engine.Proofs.R12b.ReplayCertificate

namespace Engine.V7.Proofs.R12b

open Contracts

theorem certifiedStopResume : r12_18_stopResume :=
  stopResumeOfProgress Contracts.Proofs.R9.certifiedR9BProgress

#print axioms certifiedStopResume

end Engine.V7.Proofs.R12b
