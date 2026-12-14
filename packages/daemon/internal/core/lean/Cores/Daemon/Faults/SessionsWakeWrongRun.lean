import Cores.Daemon.Faults.SessionsWokenWithoutWake

/-!
# Planted fault: a wake names a run the woken wait does not have

A sessions step that rewrites each wake's run to `other`. At the wait's work point, on the sessions
core's state of `Cores.Daemon.SessionsRuns`, the wake of `ctl/w1` names run `other` while the stored
wait's run is `r1`, which refutes `wake_run`; the unchanged step's wake names `r1`.
-/

namespace Daemon.Faults.SessionsWakeWrongRun

open Core Runs Wake
open Daemon.Faults.SessionsWokenWithoutWake (point)

/-- `wake_run`, stated for a step function of the sessions core. -/
def WakeRunOf (f : Sessions.StepFn) : Prop :=
  ∀ l s e, WakesStored s (f l s e).2

theorem holds : WakeRunOf Sessions.step := wake_run

def otherRun (x : Sessions.Effect) : Sessions.Effect :=
  if x.kind = Sessions.EffectWake then { x with wake := { x.wake with run := "other" } } else x

def stepF : Sessions.StepFn := fun l s e =>
  let r := Sessions.step l s e
  (r.1, r.2.map otherRun)

set_option maxRecDepth 100000 in
theorem refutes : ¬ WakeRunOf stepF := by
  intro h
  have := h lim.sessions waiting.sessions point
  revert this
  unfold WakesStored
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    (Sessions.step lim.sessions waiting.sessions point).2.any (fun y =>
      y.kind == Sessions.EffectWake && y.wake.agent == "ctl" && y.wake.wait == "w1" && y.wake.run == "r1") = true ∧
    waiting.sessions.waits.any (fun w => w.agent == "ctl" && w.id == "w1" && w.run == "r1") = true := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsWakeWrongRun.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsWakeWrongRun.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsWakeWrongRun
