import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a step the budget refuses runs under a larger one

The faulted step runs the routing with 8 requests per agent and answers that run when it is accepted,
the unchanged step only when that run is refused too. Under one request per agent (`tight`) the wait's
work point of `Cores.Daemon.SessionsRuns` has a budget of 3 and needs 5: the faulted step accepts it,
its log replays and applies each request once in order, but applies 5 under a budget of 3, which
refutes `routed_requests`. The unchanged step refuses it whole.
-/

namespace Daemon.Faults.SessionsBudgetBypass

open Core Runs

def stepF : TracedStep := fun l s e =>
  let wide : SessionsLimits := { l with requests := 8 }
  let r := stepSessionsTraced wide s e
  if r.1 = (s, [overflowEffect wide s]) then stepSessionsTraced l s e else r

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := tight) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    RoutedStep tight waiting workPoint (stepSessionsTraced tight waiting workPoint).1
      (stepSessionsTraced tight waiting workPoint).2 ∧
    (appliedOf (stepF tight waiting workPoint).2).length = 5 ∧ tight.fuel waiting = 3 := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsBudgetBypass.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsBudgetBypass.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsBudgetBypass
