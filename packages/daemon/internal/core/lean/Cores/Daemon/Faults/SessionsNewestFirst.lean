import Cores.Daemon.SessionsRuns

/-!
# Planted fault: the queue is a stack

Each request goes to the head of the queue, so the newest request is applied first. At the wait's
work point of `Cores.Daemon.SessionsRuns` the sessions call makes the wake's `task_ready` and then the
facts, and the stack applies the facts first: the requests applied are not the requests made in that
order, which refutes `routed_requests`. The unchanged queue applies them in the order made.
-/

namespace Daemon.Faults.SessionsNewestFirst

open Core Runs

def rules : Rules := { Rules.exact with request := fun t r =>
  { c := { t.c with queue := r :: t.c.queue }, log := t.log ++ [.made r] } }

def stepF : TracedStep := stepSessionsTracedBy rules

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := lim) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    RoutedStep lim waiting workPoint (stepSessionsTraced lim waiting workPoint).1
      (stepSessionsTraced lim waiting workPoint).2 := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsNewestFirst.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsNewestFirst.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsNewestFirst
