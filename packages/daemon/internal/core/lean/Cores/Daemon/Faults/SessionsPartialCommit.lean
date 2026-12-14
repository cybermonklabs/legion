import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a refused step commits what it applied

When the requests outrun the step's budget, the faulted step answers the state and effects of the
requests it applied, with the refusal added, in place of the state it started from and the refusal
alone. Under one request per agent (`tight`) the wait's work point of `Cores.Daemon.SessionsRuns`
needs more requests than its budget of 3: the faulted step is not the refusal and does not replay,
which refutes `routed_requests`. The unchanged step refuses it whole.
-/

namespace Daemon.Faults.SessionsPartialCommit

open Core Runs

def stepF : TracedStep := fun l s e =>
  let (t, checks) := Traced.start Rules.exact l s e
  match Traced.drain Rules.exact l (l.fuel s) t with
  | (t, none) => ((t.c.s, t.c.out ++ [overflowEffect l s]), t.log)
  | (t, some f) => match Traced.checksThen Rules.exact l checks t f with
    | (t, none) => ((t.c.s, t.c.out ++ [overflowEffect l s]), t.log)
    | (t, some _) => ((t.c.s, t.c.out), t.log)

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := tight) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    stepSessions tight waiting workPoint = (waiting, [overflowEffect tight waiting]) ∧
    RoutedStep tight waiting workPoint (stepSessionsTraced tight waiting workPoint).1
      (stepSessionsTraced tight waiting workPoint).2 := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsPartialCommit.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsPartialCommit.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsPartialCommit
