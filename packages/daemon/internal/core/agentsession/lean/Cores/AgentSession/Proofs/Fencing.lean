import Cores.AgentSession.Props

namespace AgentSession

theorem noStaleWrite : NoStaleWrite accept := by
  intro h w now
  simp [accept]
/-- info: 'AgentSession.noStaleWrite' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noStaleWrite
end AgentSession
