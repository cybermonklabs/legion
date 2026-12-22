import Cores.Workflow.Proofs

/-!
# WaitingRerunUnlisted: the loader drops the agent of a waiting task's running rerun

CHECK's S3OnMain finding A2, as Main ruled it (INFRA-3570 one decider S3; Go red ca6501ca, green c0164aad): the reset
lets the first stale step of a task at its merge run again in place while the task waits there for its join
(`resetApproval`, `oweRerun`: the task stands at its merge, `standing`), and the rerun's start remembers its agent
(`rememberRunningAgent`, at the rerun's place). The loader before c0164aad read the running steps from the running column
alone (`pods.RunningColumn`, a step that waits for nothing), so it gave that rerun no occupant: after a restart the core
read the rerun's agent free, and a hand-off of another start under that agent started it, two live starts of one agent.
Since c0164aad the loader lists a waiting task's running rerun at the rerun's place, under the agent that step runs as
(Go `corerun/workflowcore/load.go:136-165` at c0164aad; `rerunAt`, `settle_inputs.go:92-102`). The attestation wait at
the merge is no case: the loader's merge contract refuses that row (Go `rerun_load_test.go` at a4be3a50 drops it).

The loader is Go's; the copy reads its snapshot (`State.runningAgents`). `loadReruns` writes the part of the snapshot
this finding changed, the occupants of running reruns, under a rule `lists` for the task's own wait: the old rule
`listsOld` (waits for nothing), the loader's since c0164aad `listsNew` (or for its join).

- `ListsWaitingRerun`: every task that stands at its merge waiting for its join while its first stale step runs again
  in place has an occupant at that step's place.
- `fires`: on task `x`, waiting at its merge (2) for its join with its implementation step (1) running again under
  agent `A`, the old rule lists no occupant, and the copy's hand-off of `y`'s start under `A` starts it (`owe_task`).
- `refutes`: the old rule breaks `ListsWaitingRerun`; `control`: the loader's rule since c0164aad meets it.
- `control_here`: on the same state the new rule lists `x` at 1 under `A`, and the copy's hand-off of `y` waits for its
  agent (`await_agent`, `y` waiting for `A`); and where `x` waits for nothing at its merge (Go's two earlier cases) both
  rules list it.
-/

namespace Workflow.Faults.WaitingRerunUnlisted

open Workflow

/-- The occupant of task `t`'s first stale step at `p`, running again in place: at `p`, under the agent the step runs as
on the task as it stood there (`startIdentity`), which the core's start remembers (`rememberRunningAgent`). -/
def occupantAt (s : State) (t : Task) (p : Int64) : AgentOccupant :=
  let a := startIdentity s { t with «at» := p } (stepAt t p).1 (claimOf s t p)
  { task := t.id, place := p, agent := a.planned, claimAgent := a.claim, childrenHeld := false }

/-- The occupant the loader gives task `t` where its first stale step runs again in place while it stands at its merge
(Go `rerunAt`), and `t` runs, waiting for what `lists` reads. -/
def rerunOccupant (s : State) (lists : String → Bool) (t : Task) : Option AgentOccupant :=
  match t.reruns.head? with
  | none => none
  | some p =>
    if t.state == TaskRunning && lists t.wait && (stepAt t t.«at»).1.phase == Merging && p != t.«at» &&
        (stepAt t p).2 then some (occupantAt s t p)
    else none

/-- The loader before c0164aad: the running column lists a task's running step only where the task waits for
nothing. -/
def listsOld (w : String) : Bool := w == ""

/-- The loader since c0164aad: also where the task waits at its merge for its join. -/
def listsNew (w : String) : Bool := w == "" || w == WaitJoin

/-- The occupants of running reruns the loader gives, under the rule `lists`. -/
def loadReruns (lists : String → Bool) (s : State) : List AgentOccupant := s.tasks.filterMap (rerunOccupant s lists)

/-- A2 over a loader rule: every task that stands at its merge waiting for its join while its first stale step runs
again in place has an occupant at that step's place. -/
def ListsWaitingRerun (lists : String → Bool) : Prop :=
  ∀ (s : State) (t : Task) (p : Int64), t ∈ s.tasks → t.state = TaskRunning → t.wait = WaitJoin →
    (stepAt t t.«at»).1.phase = Merging → t.reruns.head? = some p → p ≠ t.«at» → (stepAt t p).2 = true →
    ∃ a ∈ loadReruns lists s, a.task = t.id ∧ a.place = p

theorem rerunOccupant_some {s : State} {lists : String → Bool} {t : Task} {p : Int64}
    (hp : t.reruns.head? = some p)
    (hc : (t.state == TaskRunning && lists t.wait && (stepAt t t.«at»).1.phase == Merging && p != t.«at» &&
      (stepAt t p).2) = true) :
    rerunOccupant s lists t = some (occupantAt s t p) := by
  unfold rerunOccupant
  rw [hp]
  exact if_pos hc

def implStep (agent claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true, agent }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := "merger" }

/-- `x` waits at its merge (place 2) for its join, its implementation step (place 1), under agent `A`, stale. -/
def taskX (wait : String) : Task :=
  { (default : Task) with
    id := "x", line := [implStep "A" "cx", mergeStep], «at» := 2, state := TaskRunning, wait, reruns := [1] }

/-- `y` stands at its implementation step under agent `A`, waiting for nothing: its start is handed to the core. -/
def taskY : Task :=
  { (default : Task) with id := "y", line := [implStep "A" "cy"], «at» := 1, state := TaskRunning, wait := "" }

/-- The issue before the load, with `x` waiting for `wait`. -/
def base (wait : String) : State :=
  { (default : State) with
    issue := "L-1", tree := "L-1", generation := 3, owner := "L-1/architect", runningAgentsKnown := true,
    tasks := [taskX wait, taskY], lastEffect := 2 }

/-- The state the loader gives under the rule `lists`. -/
def loaded (lists : String → Bool) (wait : String) : State :=
  { base wait with runningAgents := loadReruns lists (base wait) }

/-- The engine hands the core `y`'s start. -/
def handOff : Event :=
  NewAwaitAgent 300 { (default : Owe) with claim := "cy", role := Implementer, task := "y", place := 1,
                                           phase := Implementing }

/-- The fault fires: `x` waits at its merge for its join with its stale step at 1 running again; the old rule lists no
occupant of it, so the copy's hand-off of `y` under the same agent starts `y` (`owe_task`), beside `x`'s rerun. -/
theorem fires :
    ¬ (∃ a ∈ loadReruns listsOld (base WaitJoin), a.task = "x" ∧ a.place = 1) ∧
      ((step (loaded listsOld WaitJoin) handOff).2.headD default).kind = EffectOweTask ∧
      (step (loaded listsOld WaitJoin) handOff).1.agentWaiters = [] := by
  decide +kernel

/-- CLOSED: `ListsWaitingRerun` refuses the old rule. -/
theorem refutes : ¬ ListsWaitingRerun listsOld := fun h =>
  fires.1 (h (base WaitJoin) (taskX WaitJoin) 1 (List.Mem.head _) rfl rfl (by decide +kernel) rfl
    (by decide +kernel) (by decide +kernel))

/-- The control: the loader's rule since c0164aad meets `ListsWaitingRerun`. -/
theorem control : ListsWaitingRerun listsNew := by
  intro s t p ht hs hw hm hp hne hok
  have hc : (t.state == TaskRunning && listsNew t.wait && (stepAt t t.«at»).1.phase == Merging && p != t.«at» &&
      (stepAt t p).2) = true := by
    rw [hs, hw, hm, hok]
    simp [listsNew, hne]
  exact ⟨occupantAt s t p, List.mem_filterMap.mpr ⟨t, ht, rerunOccupant_some hp hc⟩, rfl, rfl⟩

/-- The control on the same state: the new rule lists `x` at 1 under `A`, and the copy's hand-off of `y` waits for its
agent (`await_agent`, `y` held for `A`). Where `x` waits for nothing at its merge (Go's two earlier cases), both rules
list it. -/
theorem control_here :
    (loadReruns listsNew (base WaitJoin)).map (fun a => (a.task, a.place, a.agent)) = [("x", 1, "A")] ∧
      ((step (loaded listsNew WaitJoin) handOff).2.headD default).kind = EffectAwaitAgent ∧
      (step (loaded listsNew WaitJoin) handOff).1.agentWaiters.map (·.task) = ["y"] ∧
      loadReruns listsOld (base "") = loadReruns listsNew (base "") ∧
      (loadReruns listsOld (base "")).map (fun a => (a.task, a.place)) = [("x", 1)] := by
  decide +kernel

/-- info: 'Workflow.Faults.WaitingRerunUnlisted.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.WaitingRerunUnlisted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.WaitingRerunUnlisted.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.WaitingRerunUnlisted.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.WaitingRerunUnlisted
