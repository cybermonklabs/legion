import Cores.AgentSession.Props

namespace AgentSession

theorem ackAfterCommit : AckAfterCommit admit := fun _ => ⟨rfl, rfl⟩
/-- info: 'AgentSession.ackAfterCommit' does not depend on any axioms -/
#guard_msgs in #print axioms ackAfterCommit
end AgentSession
