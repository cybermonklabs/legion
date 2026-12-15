import Cores.Delivery.Witnesses

/-!
# Planted fault L14: a send held behind another claim

Today's rule (`adoptionHeld`, `supervise/adoption_background.go` before 9b74e457) holds the send of a
phase task while another claim of the agent's issue is in a turn (an architect's live turn holds
nothing, `ClaimView.TurnIn`), has a send in flight, or reports background work, or while the agent's
own session reports background work; a "running" report arms no deadline. `stepHeld` is the copy's
step with that rule put back in `send`. On the witness sequence (the reviewer of the same issue in a
turn, its background job running), the step that makes the worker's phase task ready sends nothing,
so `send_not_held_by_other_claim` fails for it; the unchanged copy sends on the same sequence
(`valid`). Behind another issue's agent in a turn, or behind an architect of the same issue in a
turn, the rule holds nothing, and the faulted step leaves the copy's state.
-/

namespace Delivery.Faults.L14

open Delivery Delivery.Witness

/-- The issue of an agent named `<issue>/<role>`: the text before the first `/`. -/
def issueOf (a : String) : List Char := a.toList.takeWhile (· != '/')

/-- The role of an agent named `<issue>/<role>`: the text after the first `/`. -/
def roleOf (a : String) : List Char := (a.toList.dropWhile (· != '/')).drop 1

/-- Today's hold of a phase task of `agent`: another agent of its issue is in a turn and is not the
architect, has a task past the queue, or reports background work; or `agent`'s own session reports
background work. -/
def heldToday (st : St) (agent : String) : Bool :=
  st.s.sessions.any (fun y => y.agent != agent && issueOf y.agent == issueOf agent &&
      (y.activity == ActivityTurn && roleOf y.agent != "architect".toList || y.background)) ||
    st.s.tasks.any (fun u => u.agent != agent && issueOf u.agent == issueOf agent && u.phase != TaskQueued) ||
    (st.sess agent).background

/-- `send` with today's rule put back: the task `send` would take, when it is a phase task, is held
while `heldToday`. -/
def sendHeld (st : St) (agent : String) : St × Bool :=
  let due := fun (u : Task) => u.agent == agent && u.withdrawn == "" && (u.sendAt == 0 || u.sendAt <= st.s.now)
  match firstIdx due st.s.tasks 0 with
  | some (_, u) => if u.assignment.phase != "" && heldToday st agent then (st, false) else st.send agent
  | none => st.send agent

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

/-- A task of `agent` ready at `at_`, of an implement phase. -/
def phaseTaskReady (at_ : Core.Time) (task agent : String) : Event :=
  { (default : Event) with
    kind := EventTaskReady, «at» := at_,
    taskReady := { (default : TaskReady) with
      task := task, agent := agent, assignment := { (default : Assignment) with phase := "implement" } } }

def phaseTask : Event := phaseTaskReady 3000 "T1" worker
def phaseTask2 : Event := phaseTaskReady 3000 "T2" worker

/-- The worker up and told; `x` up, told and in a turn of its own, with no background report. -/
def inTurn (x : String) : List Event :=
  [factsOf 1000 worker readyFacts, upOf 1000 worker, factsOf 1000 x readyFacts, upOf 1000 x,
   connectedOf 1000 x, turnStartedOf 2000 x 1]

set_option maxRecDepth 100000 in
/-- The reviewer's turn and background report hold the worker's phase task: after the step that
makes it ready, the worker may be sent to and holds the task ready, and no send of its is under
way. -/
theorem refutes : ¬ SendNotHeld stepHeld := by
  intro h
  have := (h defaults (runOf stepHeld defaults default otherBusy) phaseTask
    (reach_runOf _ _ _ _ Reach.init)).1 worker
  revert this
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy on the same sequence, from the state the refutation starts from: the step that
makes the phase task ready sends it. -/
theorem valid :
    runOf stepHeld defaults default otherBusy = busyState ∧
      (let r := step defaults busyState phaseTask
       Free r.1 worker ∧ ReadyTask (step defaults r.1 phaseTask2).1 worker ∧ InFlight r.1 worker) := by
  decide +kernel

set_option maxRecDepth 100000 in
/-- Behind an agent of another issue in a turn, the faulted step leaves the copy's state, and the
copy sends the worker's phase task. -/
theorem not_held_behind_other_issue :
    let r := runOf step defaults default (inTurn "LEG-8/reviewer" ++ [phaseTask])
    runOf stepHeld defaults default (inTurn "LEG-8/reviewer" ++ [phaseTask]) = r ∧ InFlight r worker := by
  decide +kernel

set_option maxRecDepth 100000 in
/-- Behind the architect of the worker's issue in a turn, the faulted step leaves the copy's state,
and the copy sends the worker's phase task. -/
theorem not_held_behind_architect_turn :
    let r := runOf step defaults default (inTurn "LEG-7/architect" ++ [phaseTask])
    runOf stepHeld defaults default (inTurn "LEG-7/architect" ++ [phaseTask]) = r ∧ InFlight r worker := by
  decide +kernel

/-- info: 'Delivery.Faults.L14.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.L14.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid
/-- info: 'Delivery.Faults.L14.not_held_behind_other_issue' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_held_behind_other_issue
/-- info: 'Delivery.Faults.L14.not_held_behind_architect_turn' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_held_behind_architect_turn

end Delivery.Faults.L14
