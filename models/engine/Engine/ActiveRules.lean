import Engine.RuleRunner
import Engine.Proofs.R12b.WorkerCertificate

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .startsUnrequestedWorker }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

theorem counterexampleOfProgress
    (progress : Contracts.CertifiedOriginal Contracts.Temporal Contracts.r9B) :
    Contracts.r12_14_unsolicitedWorker :=
  Proofs.R12b.unsolicitedWorkerOfProgress progress

#print axioms counterexampleOfProgress

end Control

end Engine.V7.RuleRunner
