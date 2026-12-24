import Engine.RuleRunner
import Engine.Proofs.R12b.WorkerOriginal

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .startsUnrequestedWorker }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

theorem counterexample : Contracts.r12_14_unsolicitedWorker :=
  Proofs.R12b.certifiedUnsolicitedWorker

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
