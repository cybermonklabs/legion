import Engine.Proofs.Ownership.OpaqueTrain
import Engine.Proofs.R12a.SelfPass

namespace Engine.V7.Contracts.Proofs.R12a

theorem originalOpaqueTrain : CertifiedOriginal Temporal OpaqueTrain := by
  intro r input boot causal service
  exact Ownership.opaqueTrain r input boot causal service.2.1

theorem exactSelfPass : r12_05_selfPass { fleet := .acceptsSelfPass } :=
  selfPassControlOfTrain originalOpaqueTrain

#print axioms originalOpaqueTrain
#print axioms exactSelfPass

end Engine.V7.Contracts.Proofs.R12a
