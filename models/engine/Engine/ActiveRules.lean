import Engine.RuleRunner
import Engine.Proofs.R12a.Row04

namespace Engine.V7.RuleRunner

/-- The selected relation uses the approved rules on the model branch. Each
    control branch selects one fault; the explicit original stays available
    as a reference for comparing the same history. -/
def activeRules : Rules := { fleet := .writesForeignRank }

abbrev ActiveStep := Step activeRules
abbrev ActivePath := Path activeRules
abbrev ActiveRun := Run activeRules

namespace Control

open Engine.V7.Contracts.Proofs.R12a

theorem row17Exact : Engine.V7.Contracts.r12_17_foreignMove :=
  foreignRankExactControl

theorem counterexample : ForeignRankCounterexample activeRules :=
  foreignRankSelectedCounterexample

#print axioms row17Exact
#print axioms counterexample

end Control

end Engine.V7.RuleRunner
