import Cores.AgentSession.Wire.Event
import Cores.AgentSession.Wire.Effect

namespace AgentSession

open Codec

theorem state_get_put (v : State) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

theorem event_get_put (v : Event) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

theorem effect_get_put (v : Effect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

/-- info: 'AgentSession.state_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms state_get_put
/-- info: 'AgentSession.event_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms event_get_put
/-- info: 'AgentSession.effect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_get_put

end AgentSession
