import Cores.Daemon.Faults.SessionsWokenWithoutWake

/-!
# Planted fault: one wake serves two Closes as `woken`

A sessions step that emits each Close of a wait as `woken` twice. At the wait's work point, on the
sessions core's state of `Cores.Daemon.SessionsRuns`, its wakes and Closes as `woken` are the wake
and two Closes, and the second Close has no wake of its own right before it, which refutes
`wake_first`; the unchanged step emits one Close, right after its wake.
-/

namespace Daemon.Faults.SessionsDoubleWokenClose

open Core Runs Wake
open Daemon.Faults.SessionsWokenWithoutWake (WakeFirstOf point)

def twice (x : Sessions.Effect) : List Sessions.Effect :=
  if x.kind = Sessions.EffectClose ∧ x.close.outcome = "woken" then [x, x] else [x]

def stepF : Sessions.StepFn := fun l s e =>
  let r := Sessions.step l s e
  (r.1, r.2.flatMap twice)

set_option maxRecDepth 100000 in
theorem refutes : ¬ WakeFirstOf stepF := by
  intro h
  have hb := h lim.sessions waiting.sessions point
  generalize hfx : (stepF lim.sessions waiting.sessions point).2.filter wakeOrWoken = fx at hb
  have hs : fx = [fx.getD 0 default, fx.getD 1 default] ++ fx.getD 2 default :: [] := by
    rw [← hfx]; decide +kernel
  have hc : WokenClose (fx.getD 2 default) := by
    rw [← hfx]; unfold WokenClose; decide +kernel
  have hn : ¬ WakeOf (fx.getD 1 default) (fx.getD 2 default) := by
    rw [← hfx]; unfold WakeOf; decide +kernel
  obtain ⟨l0, y, hl, hq⟩ := hb _ _ _ hs hc
  have hy : y = fx.getD 1 default := by
    have := congrArg List.getLast? hl
    simpa using this.symm
  exact hn (hy ▸ hq)

set_option maxRecDepth 100000 in
theorem valid : ((Sessions.step lim.sessions waiting.sessions point).2.filter wakeOrWoken).length = 2 := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsDoubleWokenClose.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsDoubleWokenClose.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsDoubleWokenClose
