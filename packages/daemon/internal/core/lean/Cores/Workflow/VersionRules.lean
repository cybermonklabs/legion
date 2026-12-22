import Cores.Workflow.ProgressCloseRead

/-!
# A version of the plan over an issue in verifying, out of the workflow, or at its work

The copy has no model of a version, of a next change or of the end of one: they are the engine's writes, not the core's
events. This module models the acts the rules need over the copy's `State` as the loader gives it, each cited to the Go
it copies (`workflow/plan_given.go`'s `planGiven`, `versionChange` and `afterVersion`; `workflow/next_change.go`'s
`endChange`, `startChangeIfDue` and `StartNextChange`). While the issue verifies, a task of the loaded state reads
`TaskVerifying` (`aTaskVerifies`): the task the verifying stands over, which every route into verifying names
(`workflow/line.go` `verifyingOver`, `record.Store.MarkVerifyingOver`) and the loader reads as verifying whatever task
a later version makes the plan's sink (`corerun/workflowcore/line.go` `verifiesOver`).

- (1) A version over a recorded issue in verifying that adds a task opens one next change (`openChange`): the version
  written, the issue's generation raised, the plan carried with its run state, each kept task whose work did not merge
  in the ended change marked (`endedUnmerged`). The added tasks start only at the change's gate (`gate`). Where the
  issue does not start its change in place, the request is kept, and the judge's start carries the plan in force
  (`judgeStart`). While such a request is kept, a later version is written and starts nothing.
- (2) A version identical to the plan in force writes nothing.
- (3) A version over an issue out of the workflow is written and starts nothing.
- Every other version is taken as the unguarded take takes it (`takeUnguarded`): no task verifies, or no task waits to
  start.

The join's carried-need case is the copy's own `joinInputs` (`Attest.lean`, `joinIds`): a need carried from an ended
change joins only as what of it merged, until a return sends it back to its own work, which ends its mark
(`returnInput_unmarks`, `returned_pass_read`). Without carried marks, `in_change_join` reads each
candidate except a passed task without work, whether or not that task reported a head.
-/

namespace Workflow

namespace VersionRules

/-! ## The acts -/

/-- A version an owner gives (`intake.PlanGiven.Plan`): its number within the plan's document and its tasks in the
plan's order, each with its id, its line and its needs. -/
structure Version where
  number : Int64
  tasks : List Task
  deriving DecidableEq, Repr, Inhabited

/-- What `planGiven` reads: the copy's state as the loader gives it, the number of the version in force
(`record.PlanVersion.Version`; a version of another document is refused, `laterVersionRefusal`), and whether the issue
starts a change in place (`RequestInPlace`, `merge_read.go`: a root that is not re-admittable, a child of a tree that
runs; a child of a tree that is not live keeps its request for the judge of its close). -/
structure Given where
  s : State
  inForce : Int64
  inPlace : Bool := true
  deriving DecidableEq, Repr, Inhabited

/-- A task that waits at no act: the loader's running task at no place with no wait. A task new to a generation waits
there (`givenRows`). -/
def unstarted (t : Task) : Bool :=
  t.state == TaskRunning && t.wait == "" && t.«at» == 0

/-- Each task of the version the plan in force does not hold (`addedTasks`). -/
def added (s : State) (v : Version) : List Task :=
  v.tasks.filter fun t => !s.tasks.any (·.id == t.id)

/-- The task a version writes for its task `t` (`writeVersion`, `givenRows`), as the loader reads it back. A task the
plan in force holds keeps where it stands, and once started its steps (`compareVersion` takes a started task's text
alone); one that waits takes the version's steps and needs. A new task waits at no act. The task the issue's verifying
stands over keeps its state, line and place: the loader reads the record's name of it (`verifiesOver`) and keeps its
retro and merge (`linesOf`), whichever task the version makes the plan's sink. -/
def writtenTask (s : State) (t : Task) : Task :=
  match s.tasks.find? (·.id == t.id) with
  | some u => if unstarted u then { u with line := t.line, needs := t.needs } else u
  | none => { (default : Task) with id := t.id, line := t.line, needs := t.needs, state := TaskRunning }

/-- The plan the version writes: each task of the version in its order (`writtenTask`). A task the version drops goes
(`DeleteTasks`). -/
def written (s : State) (v : Version) : List Task :=
  v.tasks.map (writtenTask s)

/-- A need done as `startReady` reads it (`workflow/tasks.go` `needsDone`): record done, the loader's done or verifying,
or passed on a plan that attests. -/
def needDone (s : State) (u : Task) : Bool :=
  u.state == TaskDone || u.state == TaskVerifying || s.attests && u.state == TaskPassed

/-- A task `startReady` starts: it waits, each need is done, and its line has a first step. -/
def ready (s : State) (t : Task) : Bool :=
  unstarted t && t.needs.all (fun n => (taskOf s.tasks n).2 && needDone s (taskOf s.tasks n).1) && (stepAt t 1).2

/-- A ready task's start (`startTaskCopy`, then `arrive`): at its first step, running; a task that needs others waits
for their join, its attempt raised. -/
def started (s : State) (t : Task) : Task :=
  if ready s t then
    if t.needs = [] then { t with «at» := 1 }
    else { t with «at» := 1, wait := WaitJoin, joinAttempt := t.joinAttempt + 1 }
  else t

/-- `startReady` without its verifying guard: each task ready on the plan as its caller read it starts, whatever the
issue's phase. -/
def startReadyUnguarded (s : State) : State :=
  { s with tasks := s.tasks.map (started s) }

/-- `startReady` (`workflow/tasks.go:101-119`): where a task of the issue verifies (`CoreEvents.TaskVerifies`, the
copy's `aTaskVerifies` over the loaded tasks), it starts nothing, for every caller (the gate, a transition, a version,
the core's door); else each ready task starts (`startReadyUnguarded`). -/
def startReady (s : State) : State :=
  if aTaskVerifies s.tasks then s else startReadyUnguarded s

/-- The run's work started: a task of the plan in force stood at an act of its line (`writeVersion`'s `started`). -/
def workStarted (s : State) : Bool :=
  s.tasks.any fun t => !unstarted t

/-- Rule (1)'s next change: the plan `w` the version wrote, then one next change started (`StartRequestedChange` into
`StartNextChange`): the issue's own generation raised, the merger owed nothing, the run's rows and runs cleared
(`ClearChangeGeneration`). The plan is carried to the new generation with its run state (`record.Store.CarryPlan`): a
done task stays done, and the task the verifying stood over is done at the new generation, whose own verifying names its
own (`CarryPlan` copies no `VerifyingOver`). Each task whose steps passed in the ended change is marked where its work
did not merge there (`endedUnmerged`: its passed head empty, or not on main, `onMain`), read before the change's clear
deletes the merged pull request rows; a task that never ran there is the change's own work and is not marked. Each
added task waits at no act, and nothing starts until the change's gate (`gate`). -/
def openChange (s : State) (w : List Task) : State :=
  { s with generation := s.generation + 1, rows := [], runs := [], mergerOwed := [],
           tasks := w.map fun t =>
             { t with endedUnmerged := stepsPassed t && (t.passedHead == "" || !onMain t),
                      state := if t.state == TaskVerifying then TaskDone else t.state } }

/-- The change's gate (`StartFirstPhase` → `gateOpened`): its first step keeps the plan rows its generation holds and
starts each ready task (`startReady`, on the trigger gate opened). -/
def gate (s : State) : State :=
  startReady s

/-- What the engine does with a version. -/
inductive Taken where
  /-- The version in force given again: answered taken, nothing written (`planGiven`'s `given.taken`). -/
  | same
  /-- Refused: the tree lingers (`versionRefusal`). -/
  | refused
  /-- Written at the issue's generation, as the state shows it after `afterVersion`. -/
  | written (s : State)
  /-- Written, and one next change opened (rule (1)), its gate not yet open. -/
  | change (s : State)
  /-- Written, and the request kept for the judge of the close (`KeepRequest`): the issue does not start its change in
  place, so nothing starts now. -/
  | kept (s : State)
  deriving DecidableEq, Repr

/-- The engine's take of a version, the loader's reading of the version's write being `wr` (`versionChange`,
`afterVersion`, both reading `CoreEvents.TaskVerifies`, the copy's `aTaskVerifies` over the loaded tasks). While a
kept request of a version stands (a task verifies, a task of the plan in force waits at no act), a later version that
adds no task is written and starts nothing: the change the judge opens carries the plan then in force (`judgeStart`). -/
def takeWith (wr : State → Version → List Task) (g : Given) (v : Version) : Taken :=
  if v.number = g.inForce then .same
  else if g.s.lingers then .refused
  else
    let w := wr g.s v
    if g.s.outOfWorkflow then .written { g.s with tasks := w }
    else if aTaskVerifies g.s.tasks && !(added g.s v).isEmpty then
      if g.inPlace then .change (openChange g.s w) else .kept { g.s with tasks := w }
    else if aTaskVerifies g.s.tasks && g.s.tasks.any unstarted then .written { g.s with tasks := w }
    else if workStarted g.s then .written (startReady { g.s with tasks := w })
    else .written { g.s with tasks := w }

/-- The engine's take, over the loader's reading of a version's write (`written`). -/
def take (g : Given) (v : Version) : Taken :=
  takeWith written g v

/-- The no-carry judge: the judge of the close starts a kept request (`startChangeIfDue` into `StartNextChange`) as one
next change whose plan is not carried, so no task of the plan in force runs in it. -/
def judgeNoCarry (k : State) : State :=
  { k with generation := k.generation + 1, rows := [], runs := [], mergerOwed := [], tasks := [] }

/-- The judge's start (`startChangeIfDue` with `pendingVersion` and `carryVersion`): where the plan in force holds a task
that waits at no act, a version written while the issue verified added it, and the change carries that plan exactly as
rule (1) would have (`openChange`); else as the no-carry judge (`judgeNoCarry`). -/
def judgeStart (k : State) : State :=
  if k.tasks.any unstarted then openChange k k.tasks else judgeNoCarry k

/-- The unguarded take: the version written, and every ready task started once the work started (`startReadyUnguarded`),
whatever the issue's phase. -/
def takeUnguarded (g : Given) (v : Version) : Taken :=
  if v.number = g.inForce then .same
  else if g.s.lingers then .refused
  else
    let w := written g.s v
    if workStarted g.s then .written (startReadyUnguarded { g.s with tasks := w })
    else .written { g.s with tasks := w }

/-- The take with no hold on a later version: as `take`, but a later version over a kept request, adding no task, starts
every ready task once the work started (`startReadyUnguarded`). -/
def takeUnheld (g : Given) (v : Version) : Taken :=
  if v.number = g.inForce then .same
  else if g.s.lingers then .refused
  else
    let w := written g.s v
    if g.s.outOfWorkflow then .written { g.s with tasks := w }
    else if aTaskVerifies g.s.tasks && !(added g.s v).isEmpty then
      if g.inPlace then .change (openChange g.s w) else .kept { g.s with tasks := w }
    else if workStarted g.s then .written (startReadyUnguarded { g.s with tasks := w })
    else .written { g.s with tasks := w }

/-- The unfiltered join: every need and implementation input at its passed head, a carried need among them. -/
def joinInputsUnfiltered (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in t.needs ++ implementationInputs tasks t do
    let (need, ok) := taskOf tasks id
    if !ok || !stepsPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

/-- The unfiltered attested inputs: every implementation input of a task that implements nothing, a carried need among
them. -/
def attestedInputsUnfiltered (s : State) (t : Task) (place : Int64) : List String :=
  if !s.attests then []
  else
    let (step, ok) := stepAt t place
    if !ok || !step.attests then []
    else if implements t then
      if place < lastImplementation t then [] else [t.id]
    else implementationInputs s.tasks t

/-! ## The routes into verifying -/

/-- The task count of `tasks` that reads verifying. -/
def verifyingCount (tasks : List Task) : Nat :=
  tasks.countP fun t => t.state == TaskVerifying

/-- The final move owns verifying at its own merge. Away from its merge, it gives verifying to
the sole self-merging task if there is one (`workflow/line.go`, `verifyingOver`). -/
def overIndex (tasks : List Task) : Nat :=
  let last := tasks.length - 1
  let moved := tasks.getD last default
  let first := tasks.findIdx merges
  if (stepAt moved moved.«at»).1.phase ≠ Merging ∧ tasks.countP merges = 1 ∧ first < tasks.length then first else last

-- With two merging tasks, the final move keeps its task; with a sole merger, it names that task.
example :
    let merge : LineStep := { (default : LineStep) with phase := Merging }
    let a : Task := { (default : Task) with id := "a", line := [merge] }
    let b : Task := { a with id := "b" }
    overIndex [a, b] = 1 ∧ overIndex [a, { b with line := [] }] = 0 := by
  decide +kernel

/-- `endChange` (`workflow/next_change.go`): a next change ended with no pull request. Each task of the change's run
ends where it stands, done, its wait cleared (`endTasks`, `moveTask`), and the move that leaves the issue's own state
verifying names the task chosen by `verifyingOver` (`record.Store.MarkVerifyingOver`), which the loader
reads as verifying (`verifiesOver`). -/
def endChange (s : State) : State :=
  let over := (s.tasks.getD (overIndex s.tasks) default).id
  { s with tasks := s.tasks.map fun t =>
      { t with state := if t.id == over then TaskVerifying else TaskDone, wait := "" } }

/-- A route into verifying: the merge's (the core's `takeMerge`, the task that merges moved into verifying at its
merge) and the end of a next change with no pull request (`endChange`). -/
inductive Route where
  | merged (st : Stepping) (t : Task) (step : LineStep) (claim : String) (notice : Notice)
  | ended (s : State)

/-- The states a route runs on: the merge finds its task, with no task verifying (the issue at its work); the end runs
on a change's plan, whose tasks have distinct ids. -/
def Route.Runs : Route → Prop
  | .merged st t _ _ _ =>
    (taskIndex st.s.tasks t.id).2 = true ∧ aTaskVerifies st.s.tasks = false ∧ lastToFinish st.s.tasks t.id = true
  | .ended s => s.tasks ≠ [] ∧ (s.tasks.map (·.id)).Nodup

/-- The state a route leaves, the end's write being `endFn`. -/
def Route.entered (endFn : State → State) : Route → State
  | .merged st t step claim notice => (takeMerge st t step claim notice).s
  | .ended s => endFn s

/-! ## Rules (2) and (3) -/

/-- **(2) An identical version writes nothing**: the version in force given again is answered taken. -/
theorem identical_writes_nothing (g : Given) (v : Version) (h : v.number = g.inForce) : take g v = .same := by
  simp [take, takeWith, h]

/-- **(3) A version over an issue out of the workflow starts nothing**: it is written at the issue's generation, and no
start runs: each task stands as the version wrote it. -/
theorem out_of_workflow_starts_nothing (g : Given) (v : Version) (hv : v.number ≠ g.inForce)
    (hl : g.s.lingers = false) (ho : g.s.outOfWorkflow = true) :
    take g v = .written { g.s with tasks := written g.s v } := by
  simp [take, takeWith, hv, hl, ho]

/-! ## Rule (1) -/

theorem writtenTask_id (s : State) (t : Task) : (writtenTask s t).id = t.id := by
  unfold writtenTask
  cases hf : s.tasks.find? (·.id == t.id) with
  | none => rfl
  | some u =>
    have hu : (u.id == t.id) = true := by simpa using List.find?_some hf
    dsimp only
    split <;> simpa using hu

/-- A task the version writes whose id the plan in force does not hold waits at no act. -/
theorem written_new (s : State) (v : Version) (u : Task) (hu : u ∈ written s v)
    (hn : s.tasks.any (·.id == u.id) = false) : unstarted u = true := by
  unfold written at hu
  obtain ⟨t, -, rfl⟩ := List.mem_map.mp hu
  rw [writtenTask_id] at hn
  have hf : s.tasks.find? (·.id == t.id) = none := by
    rw [List.find?_eq_none]
    intro x hx hxe
    have hany : s.tasks.any (·.id == t.id) = true := List.any_eq_true.mpr ⟨x, hx, hxe⟩
    rw [hany] at hn
    exact Bool.noConfusion hn
  unfold writtenTask
  simp only [hf]
  rfl

/-- The next change's tasks: each task the version added waits at no act, and no task verifies. -/
theorem openChange_tasks (s : State) (v : Version) :
    (∀ u ∈ (openChange s (written s v)).tasks, s.tasks.any (·.id == u.id) = false → unstarted u = true) ∧
      aTaskVerifies (openChange s (written s v)).tasks = false := by
  have key : ∀ u ∈ (openChange s (written s v)).tasks,
      (s.tasks.any (·.id == u.id) = false → unstarted u = true) ∧ u.state ≠ TaskVerifying := by
    intro u hu
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    refine ⟨fun hk => ?_, ?_⟩
    · have hun := written_new s v t ht hk
      have hs : t.state = TaskRunning := by
        unfold unstarted at hun; simp only [Bool.and_eq_true, beq_iff_eq] at hun; exact hun.1.1
      have hw : t.wait = "" ∧ t.«at» = 0 := by
        unfold unstarted at hun; simp only [Bool.and_eq_true, beq_iff_eq] at hun; exact ⟨hun.1.2, hun.2⟩
      simp [unstarted, hs, hw.1, hw.2, TaskRunning, TaskVerifying]
    · dsimp only
      split
      · show TaskDone ≠ TaskVerifying; decide
      · rename_i hs; simpa using hs
  refine ⟨fun u hu => (key u hu).1, ?_⟩
  rw [aTaskVerifies_eq_false]
  intro u hu
  exact (key u hu).2

/-- A version that adds a task writes a task that waits at no act. -/
theorem written_has_unstarted (s : State) (v : Version) (ha : added s v ≠ []) : (written s v).any unstarted = true := by
  obtain ⟨t, ht⟩ := List.exists_mem_of_ne_nil _ ha
  obtain ⟨htv, hn⟩ := List.mem_filter.mp ht
  have hf : s.tasks.find? (·.id == t.id) = none := by
    rw [List.find?_eq_none]
    intro x hx hxe
    have hany : s.tasks.any (·.id == t.id) = true := List.any_eq_true.mpr ⟨x, hx, hxe⟩
    simp [hany] at hn
  refine List.any_eq_true.mpr ⟨_, List.mem_map.mpr ⟨t, htv, rfl⟩, ?_⟩
  unfold writtenTask
  simp only [hf]
  rfl

/-- **`startReady` starts nothing while a task verifies**: for every caller, the state it is given. -/
theorem startReady_holds {s : State} (h : aTaskVerifies s.tasks = true) : startReady s = s := by
  simp only [startReady, h, ↓reduceIte]

/-- Where no task verifies, `startReady` starts each ready task. -/
theorem startReady_free {s : State} (h : aTaskVerifies s.tasks = false) : startReady s = startReadyUnguarded s := by
  simp only [startReady, h, Bool.false_eq_true, ↓reduceIte]

theorem startReady_generation (s : State) : (startReady s).generation = s.generation := by
  unfold startReady
  split <;> rfl

/-- Where no task waits at no act, no task is ready, and the unguarded start writes nothing. -/
theorem startReadyUnguarded_idle {s : State} (h : ∀ t ∈ s.tasks, unstarted t = false) : startReadyUnguarded s = s := by
  have hm : s.tasks.map (started s) = s.tasks.map id :=
    List.map_congr_left fun t ht => by simp [started, ready, h t ht]
  rw [List.map_id] at hm
  unfold startReadyUnguarded
  rw [hm]

/-- Where no task waits at no act, `startReady` writes nothing, a task verifying or not. -/
theorem startReady_idle {s : State} (h : ∀ t ∈ s.tasks, unstarted t = false) :
    startReady s = startReadyUnguarded s := by
  rw [startReadyUnguarded_idle h]
  unfold startReady
  split
  · rfl
  · exact startReadyUnguarded_idle h

/-- A version writes no task verifying where none of the plan in force does: a task it writes is one the plan holds,
in its state, or a new one, running. -/
theorem written_verifying_of (s : State) (v : Version) (h : aTaskVerifies s.tasks = false) :
    aTaskVerifies (written s v) = false := by
  rw [aTaskVerifies_eq_false] at h ⊢
  intro u hu
  unfold written at hu
  obtain ⟨t, -, rfl⟩ := List.mem_map.mp hu
  unfold writtenTask
  cases hf : s.tasks.find? (·.id == t.id) with
  | none => show TaskRunning ≠ TaskVerifying; decide
  | some u' =>
    have hu' := h u' (List.mem_of_find?_eq_some hf)
    dsimp only
    split
    · exact hu'
    · exact hu'

/-- A version that adds no task over a plan where no task waits at no act writes no task that waits at no act. -/
theorem written_idle (s : State) (v : Version) (hk : s.tasks.any unstarted = false) (ha : added s v = []) :
    ∀ u ∈ written s v, unstarted u = false := by
  intro u hu
  unfold written at hu
  obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
  unfold writtenTask
  cases hf : s.tasks.find? (·.id == t.id) with
  | none =>
    exfalso
    have hany : s.tasks.any (·.id == t.id) = false := by
      cases hq : s.tasks.any (·.id == t.id)
      · rfl
      · obtain ⟨x, hx, hxe⟩ := List.any_eq_true.mp hq
        exact absurd hxe (List.find?_eq_none.mp hf x hx)
    have hin : t ∈ added s v := List.mem_filter.mpr ⟨ht, by simp [hany]⟩
    rw [ha] at hin
    exact List.not_mem_nil hin
  | some u' =>
    have hu' : unstarted u' = false := by
      cases hq : unstarted u'
      · rfl
      · exact absurd (List.any_eq_true.mpr ⟨u', List.mem_of_find?_eq_some hf, hq⟩) (by rw [hk]; decide)
    dsimp only
    rw [hu']
    simp only [Bool.false_eq_true, ↓reduceIte]
    exact hu'

/-- **(1) A version over an issue in verifying that adds a task opens exactly one next change** where the issue starts
its change in place, and starts its added tasks only inside it: the take is one change at the next generation, where each
added task waits at no act and no task verifies; the change's gate, which starts them, runs at that generation; the same
version given again there writes nothing, and no later version over it opens or keeps another change. -/
theorem opens_one_change (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : aTaskVerifies g.s.tasks = true) (ha : added g.s v ≠ [])
    (hp : g.inPlace = true) :
    take g v = .change (openChange g.s (written g.s v)) ∧
      (openChange g.s (written g.s v)).generation = g.s.generation + 1 ∧
      (∀ u ∈ (openChange g.s (written g.s v)).tasks, g.s.tasks.any (·.id == u.id) = false → unstarted u = true) ∧
      (gate (openChange g.s (written g.s v))).generation = g.s.generation + 1 ∧
      take { s := openChange g.s (written g.s v), inForce := v.number } v = .same ∧
      ∀ v' : Version, ∀ s' : State, take { s := openChange g.s (written g.s v), inForce := v.number } v' ≠ .change s' ∧
        take { s := openChange g.s (written g.s v), inForce := v.number } v' ≠ .kept s' := by
  have hne : (added g.s v).isEmpty = false := by
    cases h : added g.s v with
    | nil => exact absurd h ha
    | cons _ _ => rfl
  obtain ⟨hnew, hnv⟩ := openChange_tasks g.s v
  refine ⟨?_, rfl, hnew, (startReady_generation _).trans rfl, identical_writes_nothing _ _ rfl, fun v' s' => ?_⟩
  · simp [take, takeWith, hv, hl, ho, hver, hne, hp]
  · unfold take takeWith
    dsimp only
    rw [hnv]
    simp only [Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    split
    · exact ⟨Taken.noConfusion, Taken.noConfusion⟩
    · split
      · exact ⟨Taken.noConfusion, Taken.noConfusion⟩
      · split
        · exact ⟨Taken.noConfusion, Taken.noConfusion⟩
        · split <;> exact ⟨Taken.noConfusion, Taken.noConfusion⟩

/-- **The kept request, when the judge starts it, carries the plan in force**: where the issue does not start its change
in place (a child of a tree that is not live), the version is written and its request kept, nothing started; the judge's
start of that kept state is the change rule (1) would have opened, the version's plan carried at the next generation. -/
theorem kept_starts_as_change (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : aTaskVerifies g.s.tasks = true) (ha : added g.s v ≠ [])
    (hp : g.inPlace = false) :
    take g v = .kept { g.s with tasks := written g.s v } ∧
      judgeStart { g.s with tasks := written g.s v } = openChange g.s (written g.s v) := by
  have hne : (added g.s v).isEmpty = false := by
    cases h : added g.s v with
    | nil => exact absurd h ha
    | cons _ _ => rfl
  refine ⟨by simp [take, takeWith, hv, hl, ho, hver, hne, hp], ?_⟩
  have hu := written_has_unstarted g.s v ha
  unfold judgeStart
  split
  · rfl
  · rename_i hn
    exact absurd hu hn

/-- **Rule (1) either way**: a version over an issue in verifying that adds a task opens the one change of
`opens_one_change`, now where the issue starts its change in place, else at the judge's start of its kept request
(`kept_starts_as_change`): the same change at the next generation, each added task waiting at no act in it. -/
theorem starts_one_change (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : aTaskVerifies g.s.tasks = true) (ha : added g.s v ≠ []) :
    (take g v = .change (openChange g.s (written g.s v)) ∨
      take g v = .kept { g.s with tasks := written g.s v } ∧
        judgeStart { g.s with tasks := written g.s v } = openChange g.s (written g.s v)) ∧
      (openChange g.s (written g.s v)).generation = g.s.generation + 1 ∧
      ∀ u ∈ (openChange g.s (written g.s v)).tasks, g.s.tasks.any (·.id == u.id) = false → unstarted u = true := by
  refine ⟨?_, rfl, (openChange_tasks g.s v).1⟩
  cases hp : g.inPlace
  · exact Or.inr (kept_starts_as_change g v hv hl ho hver ha hp)
  · exact Or.inl (opens_one_change g v hv hl ho hver ha hp).1

/-- **Control of the kept request**: a kept request over a plan that holds no task waiting at no act (a person's request
for new work) starts as the no-carry judge starts it. -/
theorem judge_as_no_carry (k : State) (h : k.tasks.any unstarted = false) : judgeStart k = judgeNoCarry k := by
  simp [judgeStart, h]

/-- **Control: a version at the issue's work is taken as the unguarded take takes it**: in the workflow, no task
verifying, or adding no task over a plan with no kept request (no task waiting at no act, so no task to start), the take
is the unguarded take. The case this leaves out, a later version over a kept request, is
`later_over_kept_starts_nothing`. -/
theorem at_work_as_unguarded (g : Given) (v : Version) (ho : g.s.outOfWorkflow = false)
    (h : aTaskVerifies g.s.tasks = false ∨ added g.s v = [] ∧ g.s.tasks.any unstarted = false) :
    take g v = takeUnguarded g v := by
  have hc : (aTaskVerifies g.s.tasks && !(added g.s v).isEmpty) = false := by
    rcases h with h | ⟨h, -⟩ <;> simp [h]
  have hk : (aTaskVerifies g.s.tasks && g.s.tasks.any unstarted) = false := by
    rcases h with h | ⟨-, h⟩ <;> simp [h]
  have hs : ∀ s' : State, s'.tasks = written g.s v → startReady s' = startReadyUnguarded s' := by
    intro s' hst
    rcases h with h | ⟨ha, hu⟩
    · exact startReady_free (by rw [hst]; exact written_verifying_of g.s v h)
    · exact startReady_idle (by rw [hst]; exact written_idle g.s v hu ha)
  simp only [take, takeWith, takeUnguarded, ho, hc, hk, hs, Bool.false_eq_true, ↓reduceIte]

/-- **A later version over a kept request starts nothing**: over an issue in verifying whose plan in force holds a task
waiting at no act, a version that adds no task is written and starts nothing; the change the judge opens later carries
the plan then in force, the later version's among it, where a task still waits there. -/
theorem later_over_kept_starts_nothing (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : aTaskVerifies g.s.tasks = true) (hk : g.s.tasks.any unstarted = true)
    (ha : added g.s v = []) :
    take g v = .written { g.s with tasks := written g.s v } ∧
      ((written g.s v).any unstarted = true →
        judgeStart { g.s with tasks := written g.s v } = openChange g.s (written g.s v)) := by
  refine ⟨by simp [take, takeWith, hv, hl, ho, hver, hk, ha], fun hu => ?_⟩
  unfold judgeStart
  split
  · rfl
  · rename_i hn
    exact absurd hu hn

/-- **The rule on a later version moves only the kept case**: every take but a later version over a kept request (a
task verifying, adding no task, a task waiting at no act) is the take with no hold on a later version (`takeUnheld`):
outside that case either no task verifies or no task waits to start. -/
theorem as_unheld_but_kept (g : Given) (v : Version)
    (h : (aTaskVerifies g.s.tasks && (added g.s v).isEmpty && g.s.tasks.any unstarted) = false) :
    take g v = takeUnheld g v := by
  unfold take takeWith takeUnheld
  split
  · rfl
  · split
    · rfl
    · dsimp only
      split
      · rfl
      · split
        · rfl
        · rename_i hc
          have hk : (aTaskVerifies g.s.tasks && g.s.tasks.any unstarted) = false := by
            cases hv : aTaskVerifies g.s.tasks <;> cases he : (added g.s v).isEmpty <;>
              cases hu : g.s.tasks.any unstarted <;> simp_all
          have hs : startReady { g.s with tasks := written g.s v } =
              startReadyUnguarded { g.s with tasks := written g.s v } := by
            cases hv : aTaskVerifies g.s.tasks
            · exact startReady_free (written_verifying_of g.s v hv)
            · have he : (added g.s v).isEmpty = true := by
                cases he : (added g.s v).isEmpty
                · simp [hv, he] at hc
                · rfl
              have hu : g.s.tasks.any unstarted = false := by simpa [hv, he] using h
              exact startReady_idle (written_idle g.s v hu (List.isEmpty_iff.mp he))
          simp only [hk, hs, Bool.false_eq_true, ↓reduceIte]

/-! ## The task the verifying stands over -/

/-- **A version keeps the task the issue's verifying stands over**: the task of the plan in force that reads verifying,
which a version's task names, is written as it stood, verifying, with its line and place: the loader reads the record's
name of it and keeps its merge line whichever task the version makes the plan's sink. -/
theorem written_keeps_verifying (s : State) (v : Version) (t u : Task) (ht : t ∈ v.tasks)
    (hf : s.tasks.find? (·.id == t.id) = some u) (hv : u.state = TaskVerifying) :
    writtenTask s t = u ∧ u ∈ written s v := by
  have hw : writtenTask s t = u := by
    unfold writtenTask
    simp only [hf]
    have hn : unstarted u = false := by simp [unstarted, hv, TaskRunning, TaskVerifying]
    simp only [hn, Bool.false_eq_true, ↓reduceIte]
  exact ⟨hw, List.mem_map.mpr ⟨t, ht, hw⟩⟩

/-- With distinct ids, the first task of a list with a task's id is that task. -/
theorem find?_id_of_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {u : Task} (hu : u ∈ l) :
    l.find? (·.id == u.id) = some u := by
  induction l with
  | nil => cases hu
  | cons x xs ih =>
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.mp hu with he | hu'
    · rw [he]; simp
    · have hne : x.id ≠ u.id := fun he => hN.1 (by rw [he]; exact List.mem_map.mpr ⟨u, hu', rfl⟩)
      rw [List.find?_cons_of_neg (by simpa using hne)]
      exact ih hN.2 hu'

/-- With distinct ids, one task of a list has a task's id. -/
theorem countP_id_of_nodup {l : List Task} (hN : (l.map (·.id)).Nodup) {u : Task} (hu : u ∈ l) :
    l.countP (fun t => t.id == u.id) = 1 := by
  induction l with
  | nil => cases hu
  | cons x xs ih =>
    rw [List.map_cons, List.nodup_cons] at hN
    rcases List.mem_cons.mp hu with he | hu'
    · rw [he, List.countP_cons_of_pos (by simp)]
      rw [List.countP_eq_zero.mpr fun a ha => by
        have hne : a.id ≠ x.id := fun h' => hN.1 (by rw [← h']; exact List.mem_map.mpr ⟨a, ha, rfl⟩)
        simpa using hne]
    · have hne : x.id ≠ u.id := fun he => hN.1 (by rw [he]; exact List.mem_map.mpr ⟨u, hu', rfl⟩)
      rw [List.countP_cons_of_neg (by simpa using hne)]
      exact ih hN.2 hu'

/-- One task written verifying over a list where none verifies leaves one task verifying. -/
theorem verifyingCount_set {l : List Task} {i : Nat} {x : Task} (hi : i < l.length) (hx : x.state = TaskVerifying)
    (hl : ∀ y ∈ l, y.state ≠ TaskVerifying) : verifyingCount (l.set i x) = 1 := by
  unfold verifyingCount
  induction l generalizing i with
  | nil => exact absurd hi (Nat.not_lt_zero _)
  | cons y ys ih =>
    cases i with
    | zero =>
      rw [List.set_cons_zero, List.countP_cons_of_pos (by simp [hx]),
        List.countP_eq_zero.mpr fun a ha => by simpa using hl a (List.mem_cons_of_mem _ ha)]
    | succ j =>
      rw [List.set_cons_succ, List.countP_cons_of_neg (by simpa using hl y List.mem_cons_self)]
      exact ih (by simpa using hi) fun a ha => hl a (List.mem_cons_of_mem _ ha)

theorem taskAt_mem {l : List Task} {i : Nat} (hi : i < l.length) : l.getD i default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi]
  exact List.getElem_mem hi

theorem overIndex_lt {tasks : List Task} (h : tasks ≠ []) : overIndex tasks < tasks.length := by
  have hpos : 0 < tasks.length := List.length_pos_iff.mpr h
  unfold overIndex
  split
  · rename_i hf
    exact hf.2.2
  · omega

/-- The end keeps each task's id. -/
theorem endChange_ids (s : State) : (endChange s).tasks.map (·.id) = s.tasks.map (·.id) := by
  simp only [endChange, List.map_map]
  rfl

/-- The task the end's verifying stands over is a task of the ended state, verifying. -/
theorem endChange_over (s : State) (h : s.tasks ≠ []) :
    ∃ m ∈ (endChange s).tasks, m.state = TaskVerifying := by
  refine ⟨_, List.mem_map.mpr ⟨_, taskAt_mem (overIndex_lt h), rfl⟩, ?_⟩
  simp

/-- Each route into verifying leaves exactly one task verifying. A merge enters verifying only
on the last take; the end of a next change with no pull request leaves its merging task verifying. -/
theorem one_verifying (e : Route) (h : e.Runs) : verifyingCount (e.entered endChange).tasks = 1 := by
  cases e with
  | merged st t step claim notice =>
    obtain ⟨hok, hnv, hlast⟩ := h
    show verifyingCount (takeMerge st t step claim notice).s.tasks = 1
    rw [Rows.takeMerge_tasks, hlast]
    exact verifyingCount_set (taskIndex_found_proof hok).1 rfl (aTaskVerifies_eq_false.mp hnv)
  | ended s =>
    obtain ⟨hne, hN⟩ := h
    show verifyingCount (endChange s).tasks = 1
    have hm : s.tasks.getD (overIndex s.tasks) default ∈ s.tasks := taskAt_mem (overIndex_lt hne)
    have h1 := countP_id_of_nodup hN hm
    unfold verifyingCount endChange
    dsimp only
    generalize (s.tasks.getD (overIndex s.tasks) default).id = o at h1 ⊢
    rw [List.countP_map, ← h1]
    congr 1
    funext t
    simp only [Function.comp_def]
    cases (t.id == o) <;> decide

/-- **The gap's sequence starts nothing**: a next change ends with no pull request (`endChange`); a version that adds a
task over a child that does not start its change in place is kept, the task the verifying stands over still verifying in
what it writes; a later version that adds no task is then written and starts nothing. -/
theorem gap_text_only_starts_nothing (s : State) (n : Int64) (v v' : Version) (hN : (s.tasks.map (·.id)).Nodup)
    (hne : s.tasks ≠ []) (hl : s.lingers = false) (ho : s.outOfWorkflow = false) (hvn : v.number ≠ n)
    (ha : added (endChange s) v ≠ []) (hkeep : ∀ u ∈ (endChange s).tasks, ∃ t ∈ v.tasks, t.id = u.id)
    (hv'n : v'.number ≠ v.number) (ha' : added { endChange s with tasks := written (endChange s) v } v' = []) :
    take { s := endChange s, inForce := n, inPlace := false } v = .kept { endChange s with tasks := written (endChange s) v } ∧
      aTaskVerifies (written (endChange s) v) = true ∧
      take { s := { endChange s with tasks := written (endChange s) v }, inForce := v.number, inPlace := false } v' =
        .written { endChange s with tasks := written { endChange s with tasks := written (endChange s) v } v' } := by
  obtain ⟨m, hm, hmv⟩ := endChange_over s hne
  have hver : aTaskVerifies (endChange s).tasks = true := List.any_eq_true.mpr ⟨m, hm, by simp [hmv]⟩
  have hN' : ((endChange s).tasks.map (·.id)).Nodup := by rw [endChange_ids]; exact hN
  obtain ⟨t, ht, hid⟩ := hkeep m hm
  have hf : (endChange s).tasks.find? (·.id == t.id) = some m := by rw [hid]; exact find?_id_of_nodup hN' hm
  have hw : aTaskVerifies (written (endChange s) v) = true :=
    List.any_eq_true.mpr ⟨m, (written_keeps_verifying _ v t m ht hf hmv).2, by simp [hmv]⟩
  have h1 := (kept_starts_as_change { s := endChange s, inForce := n, inPlace := false } v hvn hl ho hver ha rfl).1
  have h2 := (later_over_kept_starts_nothing
    { s := { endChange s with tasks := written (endChange s) v }, inForce := v.number, inPlace := false } v' hv'n hl ho
    hw (written_has_unstarted _ v ha) ha').1
  exact ⟨h1, hw, h2⟩

/-! ## The join's carried-need case -/

/-- `taskOf` answers a task of the list or the empty task. -/
theorem taskOf_cases (tasks : List Task) (id : String) :
    (taskOf tasks id).1 ∈ tasks ∨ (taskOf tasks id).1 = default := by
  unfold taskOf
  generalize taskIndex tasks id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · exact Or.inr rfl
  · show tasks.getD i default ∈ tasks ∨ tasks.getD i default = default
    rw [List.getD_eq_getElem?_getD]
    cases h : tasks[i]? with
    | none => exact Or.inr rfl
    | some x => exact Or.inl (List.mem_of_getElem? h)

/-- Go's `joinIds` (`attest.go:471–485`) skips passed no-work inputs even where no carried mark is set. -/
theorem in_change_join (tasks : List Task) (t : Task) (h : ∀ u ∈ tasks, u.endedUnmerged = false) :
    joinInputs tasks t = joinInputsAt tasks t ((t.needs ++ implementationInputs tasks t).filter fun id =>
      let (u, found) := taskOf tasks id
      !found || !(stepsPassed u && noWork tasks u)) := by
  have hf : ∀ id, (taskOf tasks id).1.endedUnmerged = false := fun id => by
    rcases taskOf_cases tasks id with hm | hm
    · exact h _ hm
    · rw [hm]; rfl
  unfold joinInputs joinIds
  congr 1
  exact List.filter_congr fun id _ => by simp [joinsAsNothing, carriedUnmerged, hf id]

/-- The carry keeps whether a task's steps passed: the task the verifying stood over is done. -/
theorem stepsPassed_carry (t : Task) (e : Bool) :
    stepsPassed { t with endedUnmerged := e,
                         state := if t.state == TaskVerifying then TaskDone else t.state } = stepsPassed t := by
  unfold stepsPassed
  by_cases h : t.state = TaskVerifying
  · simp only [h, beq_self_eq_true, ↓reduceIte]
    decide
  · have h' : (t.state == TaskVerifying) = false := by simpa using h
    simp only [h', Bool.false_eq_true, ↓reduceIte]

/-- The change marks each task by what of it merged on the ended change: a task whose steps passed there and whose work
did not merge (its passed head empty, or not on main) is marked; a task that never ran there is not. -/
theorem openChange_marks (s : State) (w : List Task) (u : Task) (hu : u ∈ (openChange s w).tasks) :
    u.endedUnmerged = (stepsPassed u && (u.passedHead == "" || !onMain u)) := by
  obtain ⟨t, -, rfl⟩ := List.mem_map.mp hu
  show (stepsPassed t && (t.passedHead == "" || !onMain t)) = _
  rw [stepsPassed_carry]
  rfl

/-- **At the change, a need joins only as what of it merged**: a task of the change that the join reads (no carried
unmerged need, which `joinIds` skips) and whose steps passed had its work on main at a passed head, and it joins at that
head. -/
theorem kept_joined_merged (s : State) (w : List Task) (u : Task) (hu : u ∈ (openChange s w).tasks)
    (hc : carriedUnmerged u = false) (hp : stepsPassed u = true) :
    onMain u = true ∧ u.passedHead ≠ "" := by
  have hm := openChange_marks s w u hu
  have he : u.endedUnmerged = false := by simpa [carriedUnmerged, hp] using hc
  rw [he, hp, Bool.true_and] at hm
  have hm' := hm.symm
  simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne, Bool.not_eq_false'] at hm'
  exact ⟨hm'.2, hm'.1⟩

/-- **A join whose every need was carried from an ended change and did not merge takes the base**: it is ready, with no
input. -/
theorem carried_unmerged_base (tasks : List Task) (t : Task)
    (h : ∀ id ∈ t.needs ++ implementationInputs tasks t, carriedUnmerged (taskOf tasks id).1 = true) :
    joinInputs tasks t = ([], true) := by
  have hids : joinIds tasks t = [] := by
    unfold joinIds
    exact List.filter_eq_nil_iff.mpr fun id hid => by simp [h id hid]
  unfold joinInputs
  rw [hids]
  rfl

/-- **An attester attests no carried unmerged need**: an attesting step of a task that implements nothing attests no
task carried from an ended change whose work did not merge. -/
theorem attested_not_carried (s : State) (t : Task) (p : Int64) (id : String) (hi : implements t = false)
    (h : id ∈ attestedInputs s t p) : (taskOf s.tasks id).1.endedUnmerged = false := by
  unfold attestedInputs at h
  split at h
  · simp at h
  · generalize hst : stepAt t p = st at h
    obtain ⟨step, ok⟩ := st
    dsimp only at h
    split at h
    · simp at h
    · simp only [hi, Bool.false_eq_true, ↓reduceIte, List.mem_filter, Bool.not_eq_true'] at h
      exact h.2

/-- **The attesters agree with the join on carried needs**: where the join of `t` is ready, the implementation inputs
its attesting steps attest (those not carried unmerged, `attestedInputs`) are exactly those its join reads (those not
skipped as carried unmerged needs, `joinIds`). So a tester a version adds attests what it joined. -/
theorem attested_agrees_join (s : State) (t : Task) (hr : (joinInputs s.tasks t).2 = true) :
    (implementationInputs s.tasks t).filter (fun id => !(taskOf s.tasks id).1.endedUnmerged) =
      (implementationInputs s.tasks t).filter (fun id => !carriedUnmerged (taskOf s.tasks id).1) := by
  refine List.filter_congr fun id hid => ?_
  cases he : (taskOf s.tasks id).1.endedUnmerged
  · simp [carriedUnmerged, he]
  · cases hs : stepsPassed (taskOf s.tasks id).1
    · exfalso
      have hc : carriedUnmerged (taskOf s.tasks id).1 = false := by simp [carriedUnmerged, hs]
      have hmem : id ∈ joinIds s.tasks t :=
        List.mem_filter.mpr ⟨List.mem_append_right _ hid, by simp [hc]⟩
      have hp := Progress.Close.joinIds_passed s.tasks t hr id hmem
      rw [hs] at hp
      exact Bool.false_ne_true hp
    · simp [carriedUnmerged, he, hs]

/-! ## A return to the task's own work ends the carried mark -/

/-- **A return ends the carried mark** (`attest.go` `returnInput`): the task `returnInput` sends back to its own work,
at a step that is no acceptance, retro or merge, stands unmarked after its entry. -/
theorem returnInput_unmarks (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (hf : (taskIndex st.s.tasks id).2 = true)
    (ha : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Merging) :
    ((returnInput st id place why carried).s.tasks.getD (taskIndex st.s.tasks id).1 default).endedUnmerged = false := by
  have heq := Rows.returnInput_eq st id place why carried
  dsimp only at heq
  have hid0 := SettleFrame.taskIndex_found hf
  have hlt0 := SettleFrame.taskIndex_bound hf
  generalize hX : st.s.tasks.getD (taskIndex st.s.tasks id).1 default = X at heq ha hr hm hid0
  have hLt := Rows.leftFrom_tasks st X place
  have hs : stepAt
      { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1, endedUnmerged := false } place =
      stepAt X place := rfl
  obtain ⟨-, -, -, -, hent⟩ := Rows.inputTail_spec (leftFrom st X place) id
    { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1, endedUnmerged := false } why carried
    (taskIndex st.s.tasks id).1 (by rw [hLt]) (by rw [hLt]; exact hlt0) (by rw [hLt, hX]; exact hid0) hid0
    (by rw [hs]; exact ha) (by rw [hs]; exact hr) (by rw [hs]; exact hm)
  rw [heq]
  exact hent.2.2.2

/-- **A rejoin ends the carried mark** (`attest.go` `rejoinAttester`): where no task verifies, the task that implements
nothing which `rejoinAttester` sends back to its first attesting step stands unmarked. -/
theorem rejoinAttester_unmarks (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false)
    (hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true)
    (hv : aTaskVerifies x.s.tasks = false) :
    ((rejoinAttester x n).s.tasks.getD n default).endedUnmerged = false := by
  rw [(SettleAttest.rejoin_exact x n hn hi hok hv).1]
  rfl

/-- An existing unmarked candidate joins unless it passed without work. -/
theorem joinIds_unmarked (tasks : List Task) (t : Task) (id : String)
    (hf : (taskOf tasks id).2 = true) (hm : (taskOf tasks id).1.endedUnmerged = false) :
    id ∈ joinIds tasks t ↔ id ∈ t.needs ++ implementationInputs tasks t ∧
      ¬ (stepsPassed (taskOf tasks id).1 = true ∧ noWork tasks (taskOf tasks id).1 = true) := by
  unfold joinIds
  simp [List.mem_filter, joinsAsNothing, carriedUnmerged, hm, hf, Bool.and_eq_true]

/-- An attesting step reads a task whose carried mark is unset as the unfiltered attested inputs read it. -/
theorem attested_unmarked (s : State) (X : Task) (p : Int64) (id : String)
    (hm : (taskOf s.tasks id).1.endedUnmerged = false) :
    id ∈ attestedInputs s X p ↔ id ∈ attestedInputsUnfiltered s X p := by
  unfold attestedInputs attestedInputsUnfiltered
  rcases stepAt X p with ⟨step, ok⟩
  dsimp only
  by_cases h1 : (!s.attests) = true
  · simp only [h1, ↓reduceIte]
  · simp only [h1, Bool.false_eq_true, ↓reduceIte]
    by_cases h2 : (!ok || !step.attests) = true
    · simp only [h2, ↓reduceIte]
    · simp only [h2, Bool.false_eq_true, ↓reduceIte]
      by_cases h3 : implements X = true
      · simp only [h3, ↓reduceIte]
      · simp only [h3, Bool.false_eq_true, ↓reduceIte]
        simp [List.mem_filter, hm]

/-- The state a return function `ret` leaves of the task `id` of `st`, then that task passed again at the head `h`: the
record's move of it to passed and its pass at `h` (`record.Store.MoveTask`, `SetPassedHead`). -/
def passedAgain (ret : Stepping → String → Int64 → FailedInput → Handoff → Stepping) (st : Stepping) (id : String)
    (place : Int64) (why : FailedInput) (carried : Handoff) (h : String) : State :=
  { (ret st id place why carried).s with
    tasks := putTask (ret st id place why carried).s.tasks (taskIndex st.s.tasks id).1
      { (ret st id place why carried).s.tasks.getD (taskIndex st.s.tasks id).1 default with
        state := TaskPassed, passedHead := h } }

/-- A returned task passes at `h` and loses its carried mark. A join skips it only if it has
no work, even if `h` is nonempty. The attestation reader still ignores the cleared mark. -/
theorem returned_pass_read (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (h : String) (hf : (taskIndex st.s.tasks id).2 = true)
    (ha : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Merging) :
    (taskOf (passedAgain returnInput st id place why carried h).tasks id).2 = true ∧
      (taskOf (passedAgain returnInput st id place why carried h).tasks id).1.passedHead = h ∧
      stepsPassed (taskOf (passedAgain returnInput st id place why carried h).tasks id).1 = true ∧
      carriedUnmerged (taskOf (passedAgain returnInput st id place why carried h).tasks id).1 = false ∧
      (∀ x : Task, id ∈ joinIds (passedAgain returnInput st id place why carried h).tasks x ↔
        id ∈ x.needs ++ implementationInputs (passedAgain returnInput st id place why carried h).tasks x ∧
          noWork (passedAgain returnInput st id place why carried h).tasks
            (taskOf (passedAgain returnInput st id place why carried h).tasks id).1 = false) ∧
      ∀ (X : Task) (p : Int64), id ∈ attestedInputs (passedAgain returnInput st id place why carried h) X p ↔
        id ∈ attestedInputsUnfiltered (passedAgain returnInput st id place why carried h) X p := by
  have hmark := returnInput_unmarks st id place why carried hf ha hr hm
  have hspec := Rows.returnInput_spec st id place why carried (taskIndex st.s.tasks id).1 rfl
    (SettleFrame.taskIndex_bound hf) (SettleFrame.taskIndex_found hf) ha hr hm
  dsimp only at hspec
  obtain ⟨hlen, hother, hkey, -, -, -⟩ := hspec
  have hrid : ((returnInput st id place why carried).s.tasks.getD (taskIndex st.s.tasks id).1 default).id = id := by
    have := congrArg Prod.fst hkey
    simp only [Rows.key] at this
    rw [this]
    exact SettleFrame.taskIndex_found hf
  have hids : (returnInput st id place why carried).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
    Rows.ids_of_getD hlen fun j _ => by
      by_cases hj : j = (taskIndex st.s.tasks id).1
      · rw [hj, hrid, SettleFrame.taskIndex_found hf]
      · rw [hother j hj]
  have hP : (passedAgain returnInput st id place why carried h).tasks.map (·.id) = st.s.tasks.map (·.id) :=
    (Rows.ids_put (a := (returnInput st id place why carried).s.tasks) (k := (taskIndex st.s.tasks id).1)
      (u := { (returnInput st id place why carried).s.tasks.getD (taskIndex st.s.tasks id).1 default with
        state := TaskPassed, passedHead := h }) rfl).trans hids
  have hti : taskIndex (passedAgain returnInput st id place why carried h).tasks id =
      ((taskIndex st.s.tasks id).1, true) := by
    rw [Rows.taskIndex_of_ids id hP]
    exact Prod.ext rfl hf
  have hlt : (taskIndex st.s.tasks id).1 < (returnInput st id place why carried).s.tasks.length := by
    rw [hlen]
    exact SettleFrame.taskIndex_bound hf
  have hT : taskOf (passedAgain returnInput st id place why carried h).tasks id =
      ({ (returnInput st id place why carried).s.tasks.getD (taskIndex st.s.tasks id).1 default with
          state := TaskPassed, passedHead := h }, true) := by
    unfold taskOf
    rw [hti]
    simp only [↓reduceIte, passedAgain]
    rw [Rows.putTask_getD_same hlt]
  have hTm : (taskOf (passedAgain returnInput st id place why carried h).tasks id).1.endedUnmerged = false := by
    rw [hT]
    exact hmark
  refine ⟨by rw [hT], by rw [hT], by rw [hT] <;> simp [stepsPassed],
    by unfold carriedUnmerged; rw [hTm, Bool.false_and],
    ?_, fun X p => attested_unmarked _ X p id hTm⟩
  intro x
  have hFound : (taskOf (passedAgain returnInput st id place why carried h).tasks id).2 = true := by rw [hT]
  have hPassed : stepsPassed (taskOf (passedAgain returnInput st id place why carried h).tasks id).1 = true := by
    rw [hT]
    simp [stepsPassed]
  rw [joinIds_unmarked _ x id hFound hTm]
  simp [hPassed]

/-! ## The probe's case -/

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl",
                                                        implements := true }
def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "rev",
                                                          attests := true }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merge" }

/-- `a` as `endChange` leaves it: the merging task, ended where it stood, at its first step, its passed head `head`
(empty where it never passed); the loader reads it verifying while the issue is. -/
def aEnded (head : String) : Task :=
  { (default : Task) with id := "a", line := [implStep, reviewStep, mergeStep], «at» := 1, state := TaskVerifying,
                          passedHead := head }

/-- `a` ended with its own pull request merged to main at `h1`. -/
def aMerged : Task := { aEnded "h1" with pullState := PullRequestMerged, pullHead := "h1" }

/-- The issue in verifying at generation 4, its one task `a`, no change open, the plan attesting. -/
def endedState (a : Task) : State :=
  { (default : State) with issue := "LEGION-208", generation := 4, attests := true, tasks := [a] }

/-- The change's run before its end: `a` running at its first step. -/
def working : State := { endedState (aEnded "") with tasks := [{ aEnded "" with state := TaskRunning }] }

/-- `x`, which the owner's version 2 adds: it needs `a`, and is the version's new sink. -/
def xGiven : Task := { (default : Task) with id := "x", line := [implStep, mergeStep], needs := ["a"] }

/-- Version 2: `a` kept, `x` added. -/
def version2 : Version :=
  { number := 2, tasks := [{ (default : Task) with id := "a", line := [implStep, reviewStep] }, xGiven] }

/-- Version 3: `a` kept, `x` kept with other steps; no task added. -/
def version3 : Version :=
  { number := 3, tasks := [{ (default : Task) with id := "a", line := [implStep, reviewStep] },
                           { xGiven with line := [implStep, reviewStep, mergeStep] }] }

def endedGiven (a : Task) : Given := { s := endedState a, inForce := 1 }

/-- The change version 2 opens. -/
def changed (a : Task) : State := openChange (endedState a) (written (endedState a) version2)

/-- `x` at the change's gate. -/
def xAtGate (a : Task) : Task := (gate (changed a)).tasks.getD 1 default

/-- **The probe's case**: the change's run ends with no pull request, `a` at an empty head; version 2 adds `x`, which
needs it. One next change opens, at generation 5; `a` is carried marked unmerged, and `x` waits at no act there until
the gate; the gate starts `x` at its first step, waiting for its join, and that join is ready with no input: `x` joins
the base. -/
theorem probe_case :
    endChange working = endedState (aEnded "") ∧
      take (endedGiven (aEnded "")) version2 = .change (changed (aEnded "")) ∧ (changed (aEnded "")).generation = 5 ∧
      unstarted ((changed (aEnded "")).tasks.getD 1 default) = true ∧
      ((changed (aEnded "")).tasks.getD 0 default).endedUnmerged = true ∧
      (gate (changed (aEnded ""))).generation = 5 ∧ (xAtGate (aEnded "")).«at» = 1 ∧
      (xAtGate (aEnded "")).wait = WaitJoin ∧
      joinInputs (gate (changed (aEnded ""))).tasks (xAtGate (aEnded "")) = ([], true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The gap's case**: the probe's issue as a child of a tree that is not live. The change's run ends, version 2 is kept
with `a` still verifying, and version 3 is written and starts nothing, `x` waiting at no act; the change the judge opens
is at generation 5, `x` with version 3's steps, and at its gate `x`'s join is ready at the base. -/
theorem gap_case :
    take { s := endChange working, inForce := 1, inPlace := false } version2 =
        .kept { endChange working with tasks := written (endChange working) version2 } ∧
      take { s := { endChange working with tasks := written (endChange working) version2 }, inForce := 2,
             inPlace := false } version3 =
        .written { endChange working with
          tasks := written { endChange working with tasks := written (endChange working) version2 } version3 } ∧
      (judgeStart { endChange working with
          tasks := written { endChange working with tasks := written (endChange working) version2 } version3 }).generation
        = 5 ∧
      joinInputs (gate (judgeStart { endChange working with
          tasks := written { endChange working with tasks := written (endChange working) version2 } version3 })).tasks
        ((gate (judgeStart { endChange working with
          tasks := written { endChange working with tasks := written (endChange working) version2 } version3 })).tasks.getD
          1 default) = ([], true) := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **The non-empty control**: `a` passed at `h1` before the change ended, its work unmerged. Its head is no join input:
`x` joins the base, not `h1`. -/
theorem unmerged_control :
    take (endedGiven (aEnded "h1")) version2 = .change (changed (aEnded "h1")) ∧
      joinInputs (gate (changed (aEnded "h1"))).tasks (xAtGate (aEnded "h1")) = ([], true) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- **The merged control**: where `a`'s work merged by its own pull request, `x` joins its merged head. -/
theorem merged_control :
    ((changed aMerged).tasks.getD 0 default).endedUnmerged = false ∧
      joinInputs (gate (changed aMerged)).tasks (xAtGate aMerged) = ([{ key := "a", head := "h1" }], true) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- The running change: `a` of the change itself passed at `h1`, `x` at its first step waiting for its join. -/
def inChange : List Task :=
  [{ aEnded "h1" with state := TaskPassed },
   { xGiven with «at» := 1, state := TaskRunning, wait := WaitJoin, joinAttempt := 1 }]

/-- **The in-change control**: `x` needing `a` of the running change joins `a`'s passed head, as the unfiltered join
does. -/
theorem in_change_control :
    joinInputs inChange (inChange.getD 1 default) = ([{ key := "a", head := "h1" }], true) ∧
      joinInputs inChange (inChange.getD 1 default) = joinInputsUnfiltered inChange (inChange.getD 1 default) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- `a` carried from the ended change, done at `old`, its work unmerged there: marked. -/
def aCarriedDone : Task := { aEnded "old" with state := TaskDone, endedUnmerged := true }

/-- `x` at its first step, waiting for its join of `a`. -/
def xJoining : Task := { xGiven with «at» := 1, state := TaskRunning, wait := WaitJoin, joinAttempt := 1 }

/-- `t`, a tester of `a`: a reviewing step that attests, needing `a`. -/
def tTesting : Task := { (default : Task) with id := "t", line := [reviewStep], needs := ["a"], state := TaskRunning }

/-- The change's run with its task `a`, `x` joining `a` and `t` testing it. -/
def reworkCase (a : Task) : Stepping :=
  { s := { endedState a with tasks := [a, xJoining, tTesting] }, effects := [], «at» := 100 }

/-- **The rework's case** (`record.TestACarriedTaskReworkedAtANewHeadIsAnInput`,
`workflow.TestAReturnedCarriedTaskIsItsChangesWork`): the change returns `a`, carried marked, to its implementation
(`returnInput`), which ends its mark; `a` passes again at `new-head`; `x`'s join takes `a` at `new-head`, and `t`
attests `a`. -/
theorem rework_case :
    ((returnInput (reworkCase aCarriedDone) "a" 1 default default).s.tasks.getD 0 default).endedUnmerged = false ∧
      joinInputs (passedAgain returnInput (reworkCase aCarriedDone) "a" 1 default default "new-head").tasks xJoining =
        ([{ key := "a", head := "new-head" }], true) ∧
      attestedInputs (passedAgain returnInput (reworkCase aCarriedDone) "a" 1 default default "new-head") tTesting 1 =
        ["a"] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.VersionRules.identical_writes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms identical_writes_nothing
/--
info: 'Workflow.VersionRules.out_of_workflow_starts_nothing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms out_of_workflow_starts_nothing
/-- info: 'Workflow.VersionRules.opens_one_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opens_one_change
/--
info: 'Workflow.VersionRules.at_work_as_unguarded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms at_work_as_unguarded
/-- info: 'Workflow.VersionRules.kept_starts_as_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_starts_as_change
/-- info: 'Workflow.VersionRules.starts_one_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms starts_one_change
/-- info: 'Workflow.VersionRules.judge_as_no_carry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judge_as_no_carry
/--
info: 'Workflow.VersionRules.later_over_kept_starts_nothing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms later_over_kept_starts_nothing
/-- info: 'Workflow.VersionRules.as_unheld_but_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms as_unheld_but_kept
/-- info: 'Workflow.VersionRules.written_keeps_verifying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms written_keeps_verifying
/-- info: 'Workflow.VersionRules.one_verifying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_verifying
/--
info: 'Workflow.VersionRules.gap_text_only_starts_nothing' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gap_text_only_starts_nothing
/-- info: 'Workflow.VersionRules.in_change_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms in_change_join
/-- info: 'Workflow.VersionRules.openChange_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openChange_marks
/-- info: 'Workflow.VersionRules.kept_joined_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_joined_merged
/-- info: 'Workflow.VersionRules.carried_unmerged_base' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_unmerged_base
/-- info: 'Workflow.VersionRules.attested_not_carried' depends on axioms: [propext] -/
#guard_msgs in #print axioms attested_not_carried
/-- info: 'Workflow.VersionRules.attested_agrees_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attested_agrees_join
/-- info: 'Workflow.VersionRules.probe_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_case
/-- info: 'Workflow.VersionRules.gap_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gap_case
/-- info: 'Workflow.VersionRules.unmerged_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_control
/-- info: 'Workflow.VersionRules.merged_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_control
/-- info: 'Workflow.VersionRules.in_change_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms in_change_control
/-- info: 'Workflow.VersionRules.startReady_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms startReady_holds
/-- info: 'Workflow.VersionRules.returnInput_unmarks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnInput_unmarks
/-- info: 'Workflow.VersionRules.rejoinAttester_unmarks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinAttester_unmarks
/-- info: 'Workflow.VersionRules.returned_pass_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returned_pass_read
/-- info: 'Workflow.VersionRules.rework_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rework_case

end VersionRules

end Workflow
