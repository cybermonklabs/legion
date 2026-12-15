import Cores.Delivery.Witnesses

/-!
# Planted fault L14: a send held behind another claim

Today's rule (`adoptionHeld`, `supervise/adoption_background.go`): the daemon holds a send while
another claim of the issue is in a turn or its background job reports running, and a "running"
report arms no deadline. `stepHeld` is the copy's step with that rule put back in `send`. On the
witness sequence (the reviewer in a turn with its background job running), the step that makes the
worker's task ready sends nothing, so `send_not_held_by_other_claim` fails for it; the unchanged copy
sends on the same sequence (`valid`).
-/

namespace Delivery.Faults.L14

open Delivery Delivery.Witness

/-- Another agent is in a turn or reports a background job running. -/
def heldByOther (st : St) (agent : String) : Bool :=
  st.s.sessions.any fun y => y.agent != agent && (y.activity == ActivityTurn || y.background)

/-- `send` with today's rule put back: held while another claim's turn or report runs. -/
def sendHeld (st : St) (agent : String) : St × Bool :=
  if heldByOther st agent then (st, false) else st.send agent

def roundSessionsHeld (st : St) (changed : Bool) : St × Bool :=
  let one := fun (acc : St × Bool) (agent : String) =>
    let (st, changed) := acc
    let (st, a) := st.ask agent
    let (st, r) := st.relaunchRecord agent
    let (st, s) := sendHeld st agent
    (st, changed || a || r || s)
  (st.s.sessions.map (·.agent)).foldl one (st, changed)

def roundHeld (st : St) : St × Bool :=
  let (st, changed) := roundSessionsHeld st false
  st.roundNotices changed

def dispatchNHeld : Nat → St → St
  | 0, st => st
  | n + 1, st =>
    let (st, changed) := roundHeld st
    if changed then dispatchNHeld n st else st

def stepHeld (l : Limits) (s : State) (e : Event) : State × List Effect :=
  let st : St := ⟨l, { s with now := max s.now e.at }, []⟩
  let st := st.expire
  let st := st.apply e
  let st := dispatchNHeld (3 * st.s.sessions.length + 3 * st.s.notices.length + 2) st
  let st := st.tellWork
  let st := st.updateAlarm
  (st.s, st.effects)

set_option maxRecDepth 100000 in
/-- The reviewer's turn and background report hold the worker's task: after the step that makes it
ready, the worker may be sent to and holds the task ready, and no send of its is under way. -/
theorem refutes : ¬ SendNotHeld stepHeld := by
  intro h
  have := h defaults (runOf stepHeld defaults default otherBusy) firstTask worker
    (reach_runOf _ _ _ _ Reach.init)
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy on the same sequence: the step that makes the task ready sends it. -/
theorem valid :
    let r := step defaults busyState firstTask
    Free r.1 worker ∧ ReadyTask (step defaults r.1 secondTask).1 worker ∧ InFlight r.1 worker := by
  decide +kernel

/-- info: 'Delivery.Faults.L14.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.L14.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.L14
