import Cores.Notice.Carrier
import Cores.Notice.Cases

namespace Notice.Faults.C5ControllerStarts

open Notice.Cases

private def rules : Rules :=
  { Rules.model with
    raise := fun l s x =>
      if x.target = .controller ∧ x.kind = .plain ∧ s.controller.startable = true then
        (some (bump x), sendTo l s (bump x) ++ [.start x.id .controller])
      else publish l s x }

private def plantedStep (l : Limits) (s : State) (e : Event) : State × List Effect :=
  match e with
  | .holder .controller h _ =>
    let (s', effects) := Notice.step l s e
    ({ s' with controller := h }, effects)
  | _ => rules.step l s e

private def told : Event := .holder .controller startable 0
private def raise : Event := .raise 1 .controller .plain 0
private def before : State := (plantedStep l State.init told).1

/-- A direct notice cannot make the controller into a launchable role. -/
theorem refutes : ¬ ControllerNotStartable plantedStep := by
  intro h
  exact h.2.1 l before raise 1 (by decide +kernel)

theorem control :
    (after [told]).controller.state = .notStartable ∧
    lastEffects [told, raise] = [.issue 1, .alert 1] ∧
    (plantedStep l before raise).2 = [.escalate 1 1 10, .start 1 .controller] := by
  decide +kernel

end Notice.Faults.C5ControllerStarts
