import Cores.AgentSession.Props

/-! Planted fault: a `cancel_applied` applies only under a standing cancel. A cost limit leaves no
standing cancel, since it applies at its own `cancel_applied`, so under this fault a limit never
stops its turn, and a replay that reads the record stops nothing either. -/

namespace AgentSession.Faults.CancelAppliedNeedsCancel

open AgentSession

def stepNeedsCancel (s : State) (e : Event) : State × List Effect :=
  match e with
  | .cancelApplied q _ _ => if s.cancel != .cancelling then ({ s with seq := q }, []) else step s e
  | _ => step s e

/-- A running turn whose only call is done, and a limit's `cancel_applied` at seq 7. -/
def running : State :=
  { (default : State) with
    seq := 6, turn := 1, phase := .running, step := 1, taken := [1],
    calls := [⟨"a", .executor, 1, .done, 3, 5, false⟩] }

theorem breaks_limitKillsRunning : ¬ LimitKillsRunning stepNeedsCancel := by
  intro h
  have := (h.2.2 running 7 .costLimit (by decide) (by decide) (by decide) (by decide)).1
  revert this
  decide

/-- The control: at the same record the copy stops the turn with `cost_limit` and ends it; the
fault leaves the turn running. -/
theorem valid :
    (step running (.cancelApplied 7 1 .costLimit)).2 = [.endTurn .costLimit [1] ""] ∧
      (step running (.cancelApplied 7 1 .costLimit)).1.cancel = .cancelled ∧
      (stepNeedsCancel running (.cancelApplied 7 1 .costLimit)).2 = [] ∧
      (stepNeedsCancel running (.cancelApplied 7 1 .costLimit)).1.cancel = .none := by
  decide

/--
info: 'AgentSession.Faults.CancelAppliedNeedsCancel.breaks_limitKillsRunning' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_limitKillsRunning
/--
info: 'AgentSession.Faults.CancelAppliedNeedsCancel.valid' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CancelAppliedNeedsCancel
