import Engine.Proofs.R9.R9B
import Engine.Proofs.R12b.WorkerCertificate

namespace Engine.V7.Proofs.R12b

open Contracts

theorem certifiedUnsolicitedWorker : r12_14_unsolicitedWorker :=
  unsolicitedWorkerOfProgress Contracts.Proofs.R9.certifiedR9BProgress

#print axioms certifiedUnsolicitedWorker

end Engine.V7.Proofs.R12b
