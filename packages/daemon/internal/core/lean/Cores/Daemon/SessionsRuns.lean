import Cores.Daemon.SessionsRequests
import Cores.Daemon.DeliveryWitnesses
import Cores.Sessions.Proofs.Witness

/-!
# A run of `StepSessions` where a declared wait is woken

The controller (`ctl`, no issue) is desired with a controller want and declares the wait `w1` for
1000 ms. At the wait's work point the table hands the sessions core the work point, the core wakes
the wait (a `wake`, then the Close as `woken`) and tells the facts; the wake's `task_ready` goes to
the delivery core, which opens the task's deliver obligation, ends the agent's wait with cause `task`
and tells the work; then the owner check runs. The witness of `wake_passes` and the planted faults of
`routed_requests` and `wake_passes` read this run. The limits are the sessions core's witness limits,
`delivery.Defaults()` and the table's `defaultLimits`, with 8 requests per agent.

The log of the work point (`pointLog`): 0 the table's point step, 1 the work point made, 2 applied,
3 the sessions call, 4 the wake's `task_ready` made, 5 the Close as `woken`, 6 the facts made, 7 the
`task_ready` applied, 8 the delivery call, …
-/

namespace Daemon.Runs

open Core

def lim : SessionsLimits := ⟨Sessions.Witness.l, DeliveryWitness.limits, 8⟩

def desired : SessionsEvent := sessionsCoreEvent
  { kind := Sessions.EventDesired, «at» := 1000,
    desired := { agent := "ctl", issue := "", wants := [{ reason := Sessions.ReasonController }] } }

def declared : SessionsEvent := sessionsCoreEvent
  { kind := Sessions.EventWaitDeclared, «at» := 2000,
    waitDeclared := { wait := "w1", agent := "ctl", run := "r1", «for» := 1000 } }

/-- The state with the wait declared. -/
def waiting : SessionsState := runSessions lim default [desired, declared]

/-- The wait's work point. -/
def workPoint : SessionsEvent := sessionsPointEvent 3000 ⟨Sessions.KindWait, "ctl/w1", 1⟩ pointWork

/-- One request per agent: a budget of 3 at the work point, which needs 5. -/
def tight : SessionsLimits := { lim with requests := 1 }

/-- The wake's `task_ready`, as the routing makes it: its task names the episode 1 it closes. -/
def wakeReady : Delivery.Event :=
  { DeliveryWitness.coreEvent Delivery.EventTaskReady 3000 with
    taskReady := { (default : Delivery.TaskReady) with
      task := "wait:ctl/w1:1", agent := "ctl", run := "r1", wait := "w1" } }

/-- The state before the delivery call at `j` of `L`. -/
def deliveryBefore (L : List Call) (j : Nat) : DeliveryState :=
  match L[j]? with
  | some (.delivery d _) => d
  | _ => default

end Daemon.Runs
