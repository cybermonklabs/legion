import Cores.Daemon.SessionsWake
import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the sessions core closes a wait as `woken` without its wake

A sessions step that drops its `wake` effects. At the wait's work point, on the sessions core's state
of `Cores.Daemon.SessionsRuns`, its wakes and Closes as `woken` are the one Close, with no wake right
before it, which refutes `wake_first`; the unchanged step emits the `wake` of task `wait:ctl/w1:1`
right before that Close.
-/

namespace Daemon.Faults.SessionsWokenWithoutWake

open Core Runs Wake

/-- `wake_first`, stated for a step function of the sessions core. -/
def WakeFirstOf (f : Sessions.StepFn) : Prop :=
  ∀ l s e, WakeFirst ((f l s e).2.filter wakeOrWoken)

theorem holds : WakeFirstOf Sessions.step := wake_first

def stepF : Sessions.StepFn := fun l s e =>
  let r := Sessions.step l s e
  (r.1, r.2.filter (·.kind != Sessions.EffectWake))

/-- The wait's work point, as the sessions core hears it. -/
def point : Sessions.Event := sessionsWorkPoint 3000 ⟨Sessions.KindWait, "ctl/w1", 1⟩

set_option maxRecDepth 100000 in
theorem refutes : ¬ WakeFirstOf stepF := by
  intro h
  have hb := h lim.sessions waiting.sessions point
  have hs : (stepF lim.sessions waiting.sessions point).2.filter wakeOrWoken =
      [] ++ ((stepF lim.sessions waiting.sessions point).2.filter wakeOrWoken).headD default :: [] := by
    decide +kernel
  have hc : WokenClose (((stepF lim.sessions waiting.sessions point).2.filter wakeOrWoken).headD default) := by
    unfold WokenClose; decide +kernel
  obtain ⟨l0, y, hl, -⟩ := hb _ _ _ hs hc
  cases l0 <;> simp at hl

set_option maxRecDepth 100000 in
theorem valid :
    let fx := (Sessions.step lim.sessions waiting.sessions point).2.filter wakeOrWoken
    fx.length = 2 ∧ WokenClose (fx.getD 1 default) ∧ WakeOf (fx.getD 0 default) (fx.getD 1 default) ∧
      (fx.getD 0 default).wake.task = "wait:ctl/w1:1" := by
  unfold WokenClose WakeOf
  decide +kernel

/-- info: 'Daemon.Faults.SessionsWokenWithoutWake.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsWokenWithoutWake.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsWokenWithoutWake
