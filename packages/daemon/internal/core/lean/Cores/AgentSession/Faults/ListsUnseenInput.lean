import Cores.AgentSession.Props

/-! Planted fault: a cancelled turn returns the inputs of its aborted model call to the waiting
list instead of listing them. The next turn then sends the cancelled request again, and a failed
compaction loops: each new turn compacts and fails on the same input. -/

namespace AgentSession.Faults.ListsUnseenInput

open AgentSession

def stepCancelReturnsInputs (s : State) (e : Event) : State × List Effect :=
  ((step s e).1, (step s e).2.map fun x =>
    match x with
    | .endTurn code ins b =>
      if code == .cancelled then .endTurn code ((step s e).1.started ++ (step s e).1.taken) b
      else .endTurn code ins b
    | _ => x)

/-- A running turn: input 1 started it, input 6 joined the model call of step 2, whose reply never
comes, and a cancel stands. -/
def running : State :=
  { (default : State) with
    seq := 7, turn := 1, phase := .running, step := 2, calling := true, cancel := .cancelling,
    code := .cancelled, started := [1], joined := [6] }

theorem breaks_noLostInput : ¬ NoLostInput stepCancelReturnsInputs := by
  intro h
  have := h.2 running (.cancelApplied 8 1 .cancelled) .cancelled [1] ""
  revert this
  decide

/-- The control: at the same record the copy lists inputs 1 and 6; the fault lists 1 alone. -/
theorem valid :
    (step running (.cancelApplied 8 1 .cancelled)).2 = [.endTurn .cancelled [1, 6] ""] ∧
      (stepCancelReturnsInputs running (.cancelApplied 8 1 .cancelled)).2 =
        [.endTurn .cancelled [1] ""] := by
  decide

/--
info: 'AgentSession.Faults.ListsUnseenInput.breaks_noLostInput' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noLostInput
/-- info: 'AgentSession.Faults.ListsUnseenInput.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.ListsUnseenInput
