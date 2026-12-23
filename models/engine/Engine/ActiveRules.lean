import Engine.RuleRunner
import Engine.Proofs.R12b.StopRaceCertificate

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { admission := .commitsStoppedGrant }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

theorem counterexample : Contracts.r12_16_stopRace activeRules :=
  Proofs.R12b.certifiedStopRace

#print axioms counterexample

end Control

end Engine.V7.RuleRunner
