import Cores.Daemon.SessionsRuns

/-!
# Planted fault: a request is applied but its call is not logged

The faulted drain takes each request from the queue, logs it applied and applies it, but leaves its
core's call out of the log (the entries the call owes stay). At the wait's work point of
`Cores.Daemon.SessionsRuns` the state and effects are the unchanged step's, the requests made are the
requests applied, but an `applied` entry is not followed by the call it names, so the log does not
replay, which refutes `routed_requests`. The unchanged step logs every call.
-/

namespace Daemon.Faults.SessionsUnloggedCall

open Core Runs

/-- `Traced.drain` with each call's own entry left out of the log. -/
def drain (l : SessionsLimits) : Nat → Traced → Traced × Option Nat
  | 0, t => match t.c.queue with
    | [] => (t, some 0)
    | _ :: _ => (t, none)
  | n + 1, t => match t.c.queue with
    | [] => (t, some (n + 1))
    | r :: rs =>
      let u := Traced.apply Rules.exact l ⟨{ t.c with queue := rs }, []⟩ r
      drain l n ⟨u.c, t.log ++ .applied r :: u.log.tail⟩

def stepF : TracedStep := fun l s e =>
  let (t, checks) := Traced.start Rules.exact l s e
  match drain l (l.fuel s) t with
  | (t, none) => ((s, [overflowEffect l s]), t.log)
  | (t, some f) => match Traced.checksThen Rules.exact l checks t f with
    | (t, none) => ((s, [overflowEffect l s]), t.log)
    | (t, some _) => ((t.c.s, t.c.out), t.log)

set_option maxRecDepth 100000 in
theorem refutes : ¬ RoutedRequestsOf stepF :=
  not_routed (l := lim) (s := waiting) (e := workPoint) (by decide +kernel)

set_option maxRecDepth 100000 in
theorem valid :
    RoutedStep lim waiting workPoint (stepSessionsTraced lim waiting workPoint).1
      (stepSessionsTraced lim waiting workPoint).2 ∧
    (stepF lim waiting workPoint).1 = stepSessions lim waiting workPoint := by
  decide +kernel

/-- info: 'Daemon.Faults.SessionsUnloggedCall.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Daemon.Faults.SessionsUnloggedCall.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Daemon.Faults.SessionsUnloggedCall
