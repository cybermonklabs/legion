import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.overdueParent activeRules := ControlProofs.overdueParentCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
