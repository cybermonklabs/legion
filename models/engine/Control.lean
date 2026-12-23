import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.staleRelease activeRules := ControlProofs.staleReleaseCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
