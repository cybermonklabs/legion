import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.directWorking activeRules := ControlProofs.directWorkingCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
