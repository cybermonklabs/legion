import Engine.Model

namespace Engine

structure WritesOnly (owner : Part) (before after : State) : Prop where
  dispatch : owner ≠ .dispatch → after.dispatch = before.dispatch
  daemon : owner ≠ .daemon → after.daemon = before.daemon
  agent : owner ≠ .agent → after.agent = before.agent
  controller : owner ≠ .controller → after.controller = before.controller

/-- The unchanged projections are compared in full, including event and receiver state. -/
theorem singleOwnership {before after : State} {owner : Part} {event : Action}
    (transition : Step before owner event after) : WritesOnly owner before after := by
  cases transition <;> constructor <;> first | (intro; rfl) | (intro h; exact (h rfl).elim)

end Engine
