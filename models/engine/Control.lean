import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.missingCascade activeRules := ControlProofs.missingCascadeCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
