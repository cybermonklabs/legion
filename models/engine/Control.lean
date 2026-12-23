import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.deadlineReset activeRules := ControlProofs.deadlineResetCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
