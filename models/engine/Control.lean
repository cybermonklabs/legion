import Engine.ActiveRules
import Engine.ControlProofs

namespace Engine.V7.RuleRunner.Control

theorem counterexample : ControlProofs.lastSlot activeRules := ControlProofs.lastSlotCounterexample
#print axioms counterexample

end Engine.V7.RuleRunner.Control
