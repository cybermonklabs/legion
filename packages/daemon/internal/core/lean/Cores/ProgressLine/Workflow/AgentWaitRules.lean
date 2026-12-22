import Cores.Workflow.Step
import Cores.ProgressLine.StubMirror

namespace ProgressLine
open _root_.Workflow

/-!
# The rules of a held start: busy, ready and stale

doc.go's rules for an agent that is busy at an entry (lines 597-603, and 86-89 for the places that wait), a held start
that may start (333-336, 341-343) and a held start that is stale (339-340), stated from the rules and proved equal to
the copy's readings `agentBusy`, `agentWaitReady` and `invalidAgentWait`. Where a rule names "the task"
of a held start, it is the first task with the start's id (`taskWithId`), as the copy finds it.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- The task with id `id`: the first one in `s.tasks`. -/
def taskWithId (s : State) (id : String) : Option Task := s.tasks.find? (·.id == id)

/-- `t` still waits for an agent at `place`, in a state that keeps a held start. -/
def KeepsWaitAt (t : Task) (place : Int64) : Prop :=
  t.wait = WaitAgent ∧ t.«at» = place ∧
    (t.state = TaskRunning ∨ t.state = TaskAwaitingChildren ∨ t.state = TaskHeldForChildren ∨ t.state = TaskHeld)

instance (t : Task) (place : Int64) : Decidable (KeepsWaitAt t place) := by unfold KeepsWaitAt; infer_instance

/-- `t`'s step at `w`'s place still wants `w`: its role and claim, and for a held start the agents and the start
`w` records. -/
def WantsWait (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  (stepAt t w.place).2 = true ∧ (stepAt t w.place).1.role = w.role ∧ claimOf s t w.place = w.claim ∧
    (w.episode ≠ 0 → w.agent = (agentOfStep (stepAt t w.place).1 w.claim).planned ∧
      w.claimAgent = (agentOfStep (stepAt t w.place).1 w.claim).claim ∧ w.start.task = w.task ∧
      w.start.place = w.place ∧ w.start.role = w.role ∧ w.start.claim = w.claim ∧
      w.start.phase = (stepAt t w.place).1.phase)

instance (s : State) (t : Task) (w : AgentWaiter) : Decidable (WantsWait s t w) := by
  unfold WantsWait; infer_instance

/-- The word the held start `w` is stale by in `s` (doc.go 382-383), `""` where it is not stale: a prior
generation's by `RunEnd`; else, of the task with its id, none by `TaskWithdrawn`, one that no longer waits for an
agent at its place by `EntrySuperseded`, and one whose step there no longer wants it by `NoLongerWanted`. -/
def staleWait (s : State) (w : AgentWaiter) : Core.Withdrawal :=
  if w.generation ≠ s.generation then Core.RunEnd
  else match taskWithId s w.task with
    | none => Core.TaskWithdrawn
    | some t =>
      if ¬ KeepsWaitAt t w.place then Core.EntrySuperseded
      else if ¬ WantsWait s t w then Core.NoLongerWanted
      else ""

/-- `a` and `b` are one agent: the same logical agent or the same claim agent, not empty. -/
def SameAgent (a b : AgentIdentity) : Prop :=
  a.planned ≠ "" ∧ a.planned = b.planned ∨ a.claim ≠ "" ∧ a.claim = b.claim

instance (a b : AgentIdentity) : Decidable (SameAgent a b) := by unfold SameAgent; infer_instance

/-- The place whose step `u` runs: its own, or, for a task held for its children at the merge outside its owner's
retro, its last implementing place. -/
def runPlace (u : Task) : Int64 :=
  if (stepAt u u.«at»).2 = true ∧ u.state = TaskHeldForChildren ∧ (stepAt u u.«at»).1.phase = Merging ∧
      u.ownersRetro = false then lastImplementation u
  else u.«at»

/-- A task other than `except` runs a step under the agent `a`: one of the running agents, where `s` knows them, not
held by children; else a task running, held or held for its children, waiting for nothing and not held by its
children, at a step that is neither the owner's nor the merge. -/
def RunsUnder (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ o ∈ s.runningAgents, o.task ≠ except ∧ o.childrenHeld = false ∧ SameAgent a ⟨o.agent, o.claimAgent⟩
  else
    ∃ u ∈ s.tasks, (stepAt u (runPlace u)).2 = true ∧ u.id ≠ except ∧
      (u.state = TaskRunning ∨ u.state = TaskHeld ∨ u.state = TaskHeldForChildren) ∧ u.wait = "" ∧
      u.agentHeldByChildren = false ∧ (stepAt u (runPlace u)).1.owner = false ∧
      (stepAt u (runPlace u)).1.phase ≠ Merging ∧
      SameAgent a (agentOfStep (stepAt u (runPlace u)).1 (claimOf s u (runPlace u)))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (RunsUnder s except a) := by
  unfold RunsUnder; infer_instance

/-- A task other than `except` already waits for the agent `a`: where `s` knows its running agents, a held start of
the current generation, not held by children and not stale; else a running task waiting for its agent, not held by
its children. -/
def WaitsFor (s : State) (except : String) (a : AgentIdentity) : Prop :=
  if s.runningAgentsKnown = true then
    ∃ w ∈ s.agentWaiters, w.task ≠ except ∧ w.generation = s.generation ∧ w.childrenHeld = false ∧
      staleWait s w = "" ∧ SameAgent a ⟨w.agent, w.claimAgent⟩
  else
    ∃ u ∈ s.tasks, u.id ≠ except ∧ (stepAt u u.«at»).2 = true ∧ u.state = TaskRunning ∧ u.wait = WaitAgent ∧
      u.agentHeldByChildren = false ∧ SameAgent a (agentOfStep (stepAt u u.«at»).1 (claimOf s u u.«at»))

instance (s : State) (except : String) (a : AgentIdentity) : Decidable (WaitsFor s except a) := by
  unfold WaitsFor; infer_instance

/-- The agent `a` is busy for `t`'s step `step` under `claim` (doc.go 597-603, 86-89): a step or retro place, not
the owner's and not the merge, of a task with an id and a claim, waits for its agent where another task runs under
the same logical or claim agent, or already waits for one; never for another agent of the issue. A retro's agent is
the implementer (R13), who does one step at a time, so a retro waits like a step
(`retro_place_waits_for_its_own_busy_agent`). -/
def AgentBusyUnder (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) : Prop :=
  t.id ≠ "" ∧ claim ≠ "" ∧ step.phase ≠ Merging ∧ step.owner = false ∧
    (RunsUnder s t.id a ∨ WaitsFor s t.id a)

instance (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) :
    Decidable (AgentBusyUnder s t step claim a) := by unfold AgentBusyUnder; infer_instance

/-- The rule a move's own entry reads: the agents the line gives the step, since `enter` forgets the task's running
agent before it asks. -/
def AgentBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Prop :=
  AgentBusyUnder s t step claim (agentOfStep step claim)

/-- The rule a start handed to the core reads: the agent that start runs as (`startIdentity`), the stored claim of
the task's own open run at that place where the record holds one, since a run admitted before the upgrade that
moved a cross-role step onto its own role's claim keeps the agent-named claim it was stored with. -/
def StartBusy (s : State) (t : Task) (step : LineStep) (claim : String) : Prop :=
  AgentBusyUnder s t step claim (startIdentity s t step claim)

instance (s : State) (t : Task) (step : LineStep) (claim : String) : Decidable (AgentBusy s t step claim) := by
  unfold AgentBusy; infer_instance

instance (s : State) (t : Task) (step : LineStep) (claim : String) : Decidable (StartBusy s t step claim) := by
  unfold StartBusy; infer_instance

/-- The agent the held start `w` waits for: the one a start of its task at its place runs as now
(`startIdentity`, as `AgentBusy` reads it), and the names the wait recorded where the state holds no such task or
no step at that place. -/
def WaitAgentOf (s : State) (w : AgentWaiter) : AgentIdentity :=
  match taskWithId s w.task with
  | some t => if (stepAt t w.place).2 = true then startIdentity s t (stepAt t w.place).1 w.claim
              else ⟨w.agent, w.claimAgent⟩
  | none => ⟨w.agent, w.claimAgent⟩

/-- The held start `j` of `s` may start (doc.go 333-336, 341-343): the task with its id is running and not held by
its children, the start is not held by children, no other task runs under either of the agents its start runs as
(`WaitAgentOf`), and no earlier held start of the current generation, not held by children and not stale, whose task
is running and not held by its children, shares either of them by the names it recorded. -/
def WaitReady (s : State) (j : Nat) : Prop :=
  (taskWithId s (s.agentWaiters.getD j default).task).any
      (fun t => t.state == TaskRunning && !t.agentHeldByChildren) = true ∧
    (s.agentWaiters.getD j default).childrenHeld = false ∧
    ¬ RunsUnder s (s.agentWaiters.getD j default).task (WaitAgentOf s (s.agentWaiters.getD j default)) ∧
    ∀ e ∈ s.agentWaiters.take j, e.generation = s.generation → e.childrenHeld = false → staleWait s e = "" →
      (taskWithId s e.task).any (fun u => u.state == TaskRunning && !u.agentHeldByChildren) = true →
        ¬ SameAgent (WaitAgentOf s (s.agentWaiters.getD j default)) ⟨e.agent, e.claimAgent⟩

instance (s : State) (j : Nat) : Decidable (WaitReady s j) := by unfold WaitReady; infer_instance

/-! ## Each rule is the copy's reading -/

namespace AgentWaitRules

theorem findIdx_loop (id : String) : ∀ (l : List Task) (k : Nat),
    (Id.run (forIn l ((none : Option (Nat × Bool)), k) fun t (p : Option (Nat × Bool) × Nat) =>
      if (t.id == id) = true then pure (ForInStep.done (some (p.2, true), p.2))
      else pure (ForInStep.yield (none, p.2 + 1)))).1 =
      (l.findIdx? (fun t => t.id == id)).map (fun j => (k + j, true))
  := by sorry

theorem find?_findIdx? (id : String) : ∀ l : List Task,
    l.find? (·.id == id) = (l.findIdx? (fun t => t.id == id)).map (fun j => l.getD j default)
  := by sorry

theorem forIn_any {α : Type} (c : α → Bool) (r : Bool) : ∀ l : List α,
    (forIn (m := Id) l ((none : Option Bool), ()) fun a _ =>
      if c a = true then pure (ForInStep.done (some r, ())) else pure (ForInStep.yield (none, ()))) =
      if l.any c = true then (some r, ()) else (none, ())
  := by sorry

theorem forIn_congr {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a b, f a b = g a b) : forIn l init f = forIn l init g := by sorry

end AgentWaitRules

open AgentWaitRules

theorem taskWithId_eq (s : State) (id : String) :
    taskWithId s id = if (taskIndex s.tasks id).2 = true then some (s.tasks.getD (taskIndex s.tasks id).1 default)
      else none := by sorry

theorem sameAgent_iff (a b : AgentIdentity) : SameAgent a b ↔ agentsMatch a b = true := by sorry

/-- The stale rule is the copy's `invalidAgentWait`. -/
theorem staleWait_eq (s : State) (w : AgentWaiter) : staleWait s w = invalidAgentWait s w := by sorry

theorem taskWithId_any (s : State) (id : String) (f : Task → Bool) :
    (taskWithId s id).any f = ((taskIndex s.tasks id).2 && f (s.tasks.getD (taskIndex s.tasks id).1 default)) := by sorry

theorem skip_or_done {β : Type} (k m : Bool) (y d : β) :
    (if k = true then pure (ForInStep.yield y) else if m = true then pure (ForInStep.done d)
      else pure (ForInStep.yield y) : Id (ForInStep β)) =
      if (!k && m) = true then pure (ForInStep.done d) else pure (ForInStep.yield y) := by sorry

/-- The running rule is the copy's `agentRunning`. -/
theorem runsUnder_iff (s : State) (except : String) (a : AgentIdentity) :
    RunsUnder s except a ↔ agentRunning s except a = true := by sorry

/-- The busy rule under one agent is the copy's `agentBusyUnder`. -/
theorem agentBusyUnder_iff (s : State) (t : Task) (step : LineStep) (claim : String) (a : AgentIdentity) :
    AgentBusyUnder s t step claim a ↔ agentBusyUnder s t step claim a = true := by sorry

/-- The busy rule of a move's own entry is the copy's `agentBusy`. -/
theorem agentBusy_iff (s : State) (t : Task) (step : LineStep) (claim : String) :
    AgentBusy s t step claim ↔ agentBusy s t step claim = true := by sorry

/-- The busy rule of a start handed to the core is the copy's `startBusy`. -/
theorem startBusy_iff (s : State) (t : Task) (step : LineStep) (claim : String) :
    StartBusy s t step claim ↔ startBusy s t step claim = true := by sorry

/-- The ready rule is the copy's `agentWaitReady`. -/
theorem waitReady_iff (s : State) (j : Nat) : WaitReady s j ↔ agentWaitReady s j = true := by sorry

namespace RetroWait

def impl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/implementer", implements := true }
def retro : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-7/implementer" }
def review : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer" }

/-- Task `a` stands at its retro, place 2. -/
def a : Task := { (default : Task) with id := "a", line := [impl, retro], «at» := 2, state := TaskRunning }

/-- Another task running one step. -/
def b (step : LineStep) : Task := { (default : Task) with id := "b", line := [step], «at» := 1, state := TaskRunning }

/-- The implementer works task `b`. -/
def busy : State := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a, b impl] }
/-- No other task runs. -/
def idle : State := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a] }
/-- Only the reviewer, another agent of the issue, works. -/
def other : State := { (default : State) with issue := "LEG-7", generation := 3, tasks := [a, b review] }

end RetroWait

/-- doc.go 86-89 and 597-603 (`TestARetroPlaceWaitsForItsOwnBusyAgent`): a retro waits for its own agent while the
implementer works another task, goes at once where no task runs, and goes at once while only another agent of the
issue works. -/
theorem retro_place_waits_for_its_own_busy_agent :
    AgentBusy RetroWait.busy RetroWait.a RetroWait.retro "LEG-7/implementer" ∧
      ¬ AgentBusy RetroWait.idle RetroWait.a RetroWait.retro "LEG-7/implementer" ∧
      ¬ AgentBusy RetroWait.other RetroWait.a RetroWait.retro "LEG-7/implementer" := by sorry

end Workflow

end ProgressLine
