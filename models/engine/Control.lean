import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.missingReportDuty activeRules := ControlProofs.missingReportDutyCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
