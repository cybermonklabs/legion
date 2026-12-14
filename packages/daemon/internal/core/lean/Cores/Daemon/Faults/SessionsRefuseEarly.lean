import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a step is refused with budget left

The faulted routing drains the queue with half the step's budget. Under two requests per agent the
wait's work point of `Cores.Daemon.SessionsRuns` has a budget of 6 and needs 5: the faulted step
refuses it after applying 3, short of its budget, which refutes `routed_requests`. The unchanged
step accepts it.
-/

namespace Daemon.Faults.SessionsRefuseEarly

open Core Runs

/-- Two requests per agent: a budget of 6 at the work point, which needs 5. -/
def roomy : SessionsLimits := { lim with requests := 2 }

def stepF : TracedStep := fun l s e =>
  let (t, checks) := Traced.start Rules.exact l s e
  match Traced.drain Rules.exact l (l.fuel s / 2) t with
  | (t, none) => ((s, [overflowEffect l s]), t.log)
  | (t, some f) => match Traced.checksThen Rules.exact l checks t f with
    | (t, none) => ((s, [overflowEffect l s]), t.log)
    | (t, some _) => ((t.c.s, t.c.out), t.log)

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := roomy) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    RoutedStep roomy waiting workPoint (stepSessionsTraced roomy waiting workPoint).1
      (stepSessionsTraced roomy waiting workPoint).2 ∧
    stepSessions roomy waiting workPoint ≠ (waiting, [overflowEffect roomy waiting]) ∧
    (stepF roomy waiting workPoint).1 = (waiting, [overflowEffect roomy waiting]) := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsRefuseEarly.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsRefuseEarly.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsRefuseEarly
