import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.unapprovedLateReport activeRules := ControlProofs.unapprovedLateReportCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
