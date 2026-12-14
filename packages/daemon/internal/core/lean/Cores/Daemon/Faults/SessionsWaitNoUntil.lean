import Cores.Daemon.SessionsC5
import Cores.Sessions.Faults.Common

/-!
# Planted fault: a declared wait opened with no end

The sessions core opens a declared wait's obligation with no bound (`workLimit = ""`), so the wait's
end (`until`) is the only work limit the table can read. `stepF` is the copy's step with each Open's
`until` set to 0: the table answers such an Open `refuse_open` and makes no entry, so no work point,
owner notice or outage item ever comes of the wait. At the declaration of a wait by a known agent it
refutes `sessions_opens_valid`; the unchanged step opens the wait until its end there, which the
table takes.
-/

namespace Daemon.Faults.SessionsWaitNoUntil

open Sessions Sessions.Faults

def stepF : Sessions.StepFn := fun l s e =>
  let r := Sessions.step l s e
  (r.1, r.2.map fun x =>
    if x.kind == EffectOpen then { x with «open» := { x.«open» with «until» := 0 } } else x)

/-- An agent of issue `I`. -/
def prefix_ : List Event := [want 1 "w" "I" stepWant]

/-- The agent's wait of 15 minutes. -/
def declared : Event :=
  { kind := EventWaitDeclared, «at» := 2,
    waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } }

set_option maxRecDepth 100000 in
theorem refutes : ¬ SessionsOpensValid stepF := by
  intro h
  have := h defaultLimits lf _ declared (reach_of_events stepF lf prefix_)
  revert this
  unfold OpenValid
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid :
    let r := Sessions.step lf (runState Sessions.step lf {} prefix_) declared
    (opens r.2).length = 1 ∧ ∀ x ∈ r.2, x.kind = EffectOpen → OpenValid defaultLimits x.«open» := by
  unfold OpenValid
  decide +kernel

/-- info: 'Daemon.Faults.SessionsWaitNoUntil.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsWaitNoUntil.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsWaitNoUntil
