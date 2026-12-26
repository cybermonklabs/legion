import Cores.AgentSession.Props

/-! Planted fault: the step without its lease check, so a driver that lost its lease still acts
(R3: "A driver that lost its lease can write nothing to the log and start no tool process"). -/

namespace AgentSession.Faults.NoLeaseCheck

open AgentSession

/-- `step` as if its `if s.lost` were deleted: every event is applied to a state with a lease. -/
def stepNoLeaseCheck (s : State) (e : Event) : State × List Effect :=
  step { s with lost := false } e

def run : List Event := [.leaseLost, .input 1 true]

theorem breaks_noEffectAfterLeaseLost : ¬ NoEffectAfterLeaseLost stepNoLeaseCheck := by
  intro h
  have := h default [] [.input 1 true]
  revert this
  decide

/-- The control: after the same `LeaseLost`, the copy emits nothing and the fault starts a turn. -/
theorem valid :
    (runWith step default run).2 = [] ∧
      (runWith stepNoLeaseCheck default run).2 = [.startTurn 1 [1]] := by
  decide

/--
info: 'AgentSession.Faults.NoLeaseCheck.breaks_noEffectAfterLeaseLost' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noEffectAfterLeaseLost
/-- info: 'AgentSession.Faults.NoLeaseCheck.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.NoLeaseCheck
