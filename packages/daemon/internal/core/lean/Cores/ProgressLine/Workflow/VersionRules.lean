import Cores.ProgressLine.Workflow.RejoinMono

namespace ProgressLine
open _root_.Workflow

/-!
# A version of the plan over an issue in verifying, out of the workflow, or at its work (INFRA-6532)

LEGION's rules of 2026-12-19 05:54:34Z, on ProgressProof's FactNext (`infra-6532/progress-b`, scratch/FactNext,
section D) and ClassifyB's engine test `TestAVersionAfterANextChangeEndedStartsNoTask`
(origin/infra-6532/classify-version-after-end 1b780a5b). Before them the engine took every version that compares and
started its tasks (`planGiven`, `workflow/plan_given.go:39-59` on main f7f1fd03: `versionRefusal` refuses only a
lingering tree, `:226-231`; `compareVersion` takes an added task, `:323-327`; `writeVersion` marks the run started,
`:508`; `afterVersion` starts each ready task, `:644-695`, through `startReady`, `workflow/tasks.go:95-221`, which reads
no phase). After a next change ended with no pull request (`endChange`, `next_change.go:651-704`) the issue stands in
verifying, the merging task done at an empty passed head, and a version that adds a task needing it started that task
at the old generation, its join reading nothing of the need (`takeToday`).

The copy has no model of a version or a next change: they are the engine's writes, not the core's events. This module
models the acts the rules need, each cited to the Go it changes, over the copy's `State` as the loader gives it:
- (1) a version over a recorded issue in verifying that adds a task starts one next change of it (`openChange`): the
  version written, one change started through the door of a request for new work (`StartRequestedChange`,
  `merge_read.go:334-356`; `RouteRequest` answers `RequestStartsChange` in verifying, `:144-147`), the issue's own
  generation raised (`StartNextChange`, `next_change.go:90-204`), the plan carried to it with its run state
  (`CarryPlan(g, g+1, carried)`, `record/plan.go:1523-1587`), each kept task marked carried from the ended change
  (`fromEndedChange`). The added tasks start only at the change's gate (`gate`), at its generation.
- (2) a version identical to the plan in force writes nothing (`sameVersion`, `plan_given.go:792-794`; `given.taken`,
  `:44-46`).
- (3) a version over an issue out of the workflow is written and starts nothing (`afterVersion`).
- Every other version is taken and started as today.

The join's carried-need case (LEGION 2026-12-19 06:25:46Z) is the copy's own `joinInputs` (`Attest.lean`): a need carried
from an ended change joins only as what of it merged. The copy knows "merged" for a carried task by its one on-main fact,
`onMain`: its own pull request merged to main, or its passed head stands on main. `in_change_join` states that every
join with no carried need is the join as it was (`joinInputsBefore`), so the in-change statements that read it
(LackingRules, PullHeadRules, `OwnHeadRead.ReadFound`) are unchanged.
-/

namespace Workflow

namespace VersionRules

open RejoinMono

/-! ## The acts -/

/-- A version an owner gives (`intake.PlanGiven.Plan`): its number within the plan's document and its tasks in the
plan's order, each with its id, its line and its needs (the block's steps and needs). -/
structure Version where
  number : Int64
  tasks : List Task
  deriving DecidableEq, Repr, Inhabited

/-- What `planGiven` reads: the copy's state as the loader gives it, the number of the version in force
(`record.PlanVersion.Version`; a version of another document is refused, `laterVersionRefusal`, `plan_given.go:803-811`,
so one document is read), and whether the issue starts a change in place (`RequestInPlace`, `merge_read.go:267-283`: a
root that is not re-admittable, a child of a tree that runs; a child of a tree that is not live keeps its request for the
judge of its close). -/
structure Given where
  s : State
  inForce : Int64
  inPlace : Bool := true
  deriving DecidableEq, Repr, Inhabited

/-- A task that waits at no act: the loader's running task at no place with no wait. A task new to a generation waits
there (`givenRows`, `plan_given.go:838-864`; `PutPlan`). -/
def unstarted (t : Task) : Bool :=
  t.state == TaskRunning && t.wait == "" && t.«at» == 0

/-- The issue stands in verifying: the loader reads the done merging task as verifying while the issue's own state is
verifying (`corerun/workflowcore/line.go:211-216`; on main, `issue.Phase == phase.Verifying`). -/
def verifying (s : State) : Bool :=
  s.tasks.any (·.state == TaskVerifying)

/-- Each task of the version the plan in force does not hold (`addedTasks`, `plan_given.go:866-878`). -/
def added (s : State) (v : Version) : List Task :=
  v.tasks.filter fun t => !s.tasks.any (·.id == t.id)

/-- The plan the version writes (`writeVersion`, `plan_given.go:496-541`; `givenRows`, `:838-864`): each task of the
version in its order. A task the plan in force holds keeps where it stands, and once started its steps
(`compareVersion` takes a started task's text alone, `:322-357`); one that waits takes the version's steps and needs. A
new task waits at no act. A task the version drops goes (`DeleteTasks`, `:528-531`). -/
def written (s : State) (v : Version) : List Task :=
  v.tasks.map fun t =>
    match s.tasks.find? (·.id == t.id) with
    | some u => if unstarted u then { u with line := t.line, needs := t.needs } else u
    | none => { (default : Task) with id := t.id, line := t.line, needs := t.needs, state := TaskRunning }

/-- A need done as `startReady` reads it (`needsDone`, `workflow/tasks.go:16-23`): record done, the loader's done or
verifying, or passed on a plan that attests. -/
def needDone (s : State) (u : Task) : Bool :=
  u.state == TaskDone || u.state == TaskVerifying || s.attests && u.state == TaskPassed

/-- A task `startReady` starts (`tasks.go:99-104`): it waits, each need is done, and its line has a first step
(`:156-159`). -/
def ready (s : State) (t : Task) : Bool :=
  unstarted t && t.needs.all (fun n => (taskOf s.tasks n).2 && needDone s (taskOf s.tasks n).1) && (stepAt t 1).2

/-- A ready task's start (`startTaskCopy`, `task_copy.go:35-52`, then `arrive`): at its first step, running; a task that
needs others waits for their join (`joinsNeeds`), its attempt raised, whose row the start queues
(`effects_starts.go:229-232`). -/
def started (s : State) (t : Task) : Task :=
  if ready s t then
    if t.needs = [] then { t with «at» := 1 }
    else { t with «at» := 1, wait := WaitJoin, joinAttempt := t.joinAttempt + 1 }
  else t

/-- `startReady` (`tasks.go:95-221`): each task ready on the plan as its caller read it starts. -/
def startReady (s : State) : State :=
  { s with tasks := s.tasks.map (started s) }

/-- The run's work started: a task of the plan in force stood at an act of its line (`writeVersion`'s `started`,
`plan_given.go:508`, `record.TaskPlace.Started`). -/
def workStarted (s : State) : Bool :=
  s.tasks.any fun t => !unstarted t

/-- Rule (1)'s next change: the plan `w` the version wrote at the issue's generation, then one next change started
(`StartRequestedChange`, `merge_read.go:334-356`, into `StartNextChange`, `next_change.go:90-204`): the issue's own
generation raised (`nextGeneration`, `:209-211`), the merger owed nothing (`:147`), the run's rows and runs cleared
(`ClearChangeGeneration`, `record/store_generation.go:296-311`). The plan is then carried to the new generation with its
run state (`CarryPlan(g, g+1, carried)`, `record/plan.go:1523-1587`): a done task stays done, and the merging task the
loader read as verifying is done at admitted (`line.go:211-216`). Each task whose steps passed in the ended change is
marked where its work did not merge there (`endedUnmerged`: its passed head empty, or not on main, `onMain`), read before
the change's clear deletes the merged pull request rows; a task that never ran there is the change's own work and is
not marked. Each added task waits at no act, and nothing starts until the change's gate (`gate`). -/
def openChange (s : State) (w : List Task) : State :=
  { s with generation := s.generation + 1, rows := [], runs := [], mergerOwed := false,
           tasks := w.map fun t =>
             { t with endedUnmerged := stepsPassed t && (t.passedHead == "" || !onMain t),
                      state := if t.state == TaskVerifying then TaskDone else t.state } }

/-- The change's gate (`StartFirstPhase` → `gateOpened`, `engine_phase_start.go:402-405`): its first step keeps the plan
rows its generation holds (`planFirstStep`, `plan.go:115-146`; `takeFirstPlan`, `:164-190`) and starts each ready task
(`startReady`, on the trigger gate opened). -/
def gate (s : State) : State :=
  startReady s

/-- What the engine does with a version. -/
inductive Taken where
  /-- The version in force given again: answered taken, nothing written (`given.taken`, `plan_given.go:44-46`). -/
  | same
  /-- Refused: the tree lingers (`versionRefusal`, `:226-231`). -/
  | refused
  /-- Written at the issue's generation, as the state shows it after `afterVersion`. -/
  | written (s : State)
  /-- Written, and one next change opened (rule (1)), its gate not yet open. -/
  | change (s : State)
  /-- Written, and the request kept for the judge of the close (`KeepRequest`, `merge_read.go:383-390`): the issue does
  not start its change in place, so nothing starts now. -/
  | kept (s : State)
  deriving DecidableEq, Repr

/-- The engine's take under LEGION's rules (the Go note's patch of `planGiven`, `versionChange` and `afterVersion`). While
a kept request of a version stands (the issue in verifying, a task of the plan in force waiting at no act), a later
version that adds no task is written and starts nothing (LEGION 2026-12-19 09:17:15Z, on ProgressProof's FactNext
`KeptRequest.md`; `afterVersion` returns before its starts): the change the judge opens carries the plan then in force
(`judgeStart`), so the later version joins it. -/
def take (g : Given) (v : Version) : Taken :=
  if v.number = g.inForce then .same
  else if g.s.lingers then .refused
  else
    let w := written g.s v
    if g.s.outOfWorkflow then .written { g.s with tasks := w }
    else if verifying g.s && !(added g.s v).isEmpty then
      if g.inPlace then .change (openChange g.s w) else .kept { g.s with tasks := w }
    else if verifying g.s && g.s.tasks.any unstarted then .written { g.s with tasks := w }
    else if workStarted g.s then .written (startReady { g.s with tasks := w })
    else .written { g.s with tasks := w }

/-- Today's start of a kept request by the judge of the close (`startChangeIfDue`, `next_change.go:778-809`, into
`StartNextChange`): one next change, its plan not carried, so the change's architect plans it anew and no task of the
plan in force runs in it. -/
def judgeToday (k : State) : State :=
  { k with generation := k.generation + 1, rows := [], runs := [], mergerOwed := false, tasks := [] }

/-- The judge's start under LEGION's ruling (A) of 2026-12-19 07:25:55Z (`startChangeIfDue` then `carryVersion`): where
the plan in force holds a task that waits at no act, the version written while the issue stood in verifying added it, and
the change carries that plan exactly as rule (1) would have (`openChange`); else as today. -/
def judgeStart (k : State) : State :=
  if k.tasks.any unstarted then openChange k k.tasks else judgeToday k

/-- Today's take (main f7f1fd03): the version written, and every ready task started once the work started, whatever the
issue's phase. -/
def takeToday (g : Given) (v : Version) : Taken :=
  if v.number = g.inForce then .same
  else if g.s.lingers then .refused
  else
    let w := written g.s v
    if workStarted g.s then .written (startReady { g.s with tasks := w })
    else .written { g.s with tasks := w }

/-- The take as the copy read it before LEGION's ruling of 09:17:15Z (6e619847), word for word: a later version over a
kept request, adding no task, started every ready task once the work started. -/
def takeBefore (g : Given) (v : Version) : Taken :=
  if v.number = g.inForce then .same
  else if g.s.lingers then .refused
  else
    let w := written g.s v
    if g.s.outOfWorkflow then .written { g.s with tasks := w }
    else if verifying g.s && !(added g.s v).isEmpty then
      if g.inPlace then .change (openChange g.s w) else .kept { g.s with tasks := w }
    else if workStarted g.s then .written (startReady { g.s with tasks := w })
    else .written { g.s with tasks := w }

/-- The join as the copy read it before LEGION's ruling of 06:25:46Z (1921529e), word for word: every need and
implementation input at its passed head. -/
def joinInputsBefore (tasks : List Task) (t : Task) : List Input × Bool := Id.run do
  let mut inputs : List Input := []
  for id in t.needs ++ implementationInputs tasks t do
    let (need, ok) := taskOf tasks id
    if !ok || !stepsPassed need || need.passedHead == "" then
      return ([], false)
    inputs := putInput inputs { key := id, head := need.passedHead }
    if t.needs.contains id && need.joinedHead != "" && need.joinedHead != need.passedHead then
      inputs := putInput inputs { key := "work:" ++ id, head := need.joinedHead }
  return (inputs, true)

/-- What an attesting step attested before LEGION's ruling (B) of 07:25:55Z (3cfe2c74), word for word: every
implementation input of a task that implements nothing. -/
def attestedInputsBefore (s : State) (t : Task) (place : Int64) : List String :=
  if !s.attests then []
  else
    let (step, ok) := stepAt t place
    if !ok || !step.attests then []
    else if implements t then
      if place < lastImplementation t then [] else [t.id]
    else implementationInputs s.tasks t

/-! ## Rules (2) and (3) -/

/-- **(2) An identical version writes nothing**: the version in force given again is answered taken. -/
theorem identical_writes_nothing (g : Given) (v : Version) (h : v.number = g.inForce) : take g v = .same := by
  simp [take, h]

/-- **(3) A version over an issue out of the workflow starts nothing**: it is written at the issue's generation, and no
start runs: each task stands as the version wrote it. -/
theorem out_of_workflow_starts_nothing (g : Given) (v : Version) (hv : v.number ≠ g.inForce)
    (hl : g.s.lingers = false) (ho : g.s.outOfWorkflow = true) :
    take g v = .written { g.s with tasks := written g.s v } := by
  simp [take, hv, hl, ho]

/-! ## Rule (1) -/

/-- A task the version writes whose id the plan in force does not hold waits at no act. -/
theorem written_new (s : State) (v : Version) (u : Task) (hu : u ∈ written s v)
    (hn : s.tasks.any (·.id == u.id) = false) : unstarted u = true := by
  unfold written at hu
  obtain ⟨t, -, rfl⟩ := List.mem_map.mp hu
  dsimp only at hn ⊢
  cases hf : s.tasks.find? (fun u => u.id == t.id) with
  | none => rfl
  | some x =>
    exfalso
    rw [hf] at hn
    have hxm := List.mem_of_find?_eq_some hf
    have hany : s.tasks.any (·.id == x.id) = true := List.any_eq_true.mpr ⟨x, hxm, by simp⟩
    dsimp only at hn
    split at hn
    · rw [hany] at hn; exact Bool.noConfusion hn
    · rw [hany] at hn; exact Bool.noConfusion hn

/-- The next change's tasks: each task the version added waits at no act, and no task is verifying. -/
theorem openChange_tasks (s : State) (v : Version) :
    (∀ u ∈ (openChange s (written s v)).tasks, s.tasks.any (·.id == u.id) = false → unstarted u = true) ∧
      verifying (openChange s (written s v)) = false := by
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
  unfold verifying
  rw [List.any_eq_false]
  intro u hu
  simpa using (key u hu).2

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
  simp only [hf]
  rfl

/-- **(1) A version over an issue in verifying that adds a task opens exactly one next change** where the issue starts
its change in place, and starts its added tasks only inside it: the take is one change at the next generation, where each
added task waits at no act and no task is verifying; the change's gate, which starts them, runs at that generation; the
same version given again there writes nothing, and no later version over it opens or keeps another change. -/
theorem opens_one_change (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : verifying g.s = true) (ha : added g.s v ≠ []) (hp : g.inPlace = true) :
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
  refine ⟨?_, rfl, hnew, rfl, identical_writes_nothing _ _ rfl, fun v' s' => ?_⟩
  · simp [take, hv, hl, ho, hver, hne, hp]
  · unfold take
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

/-- **(A) The kept request, when the judge starts it, carries the plan in force**: where the issue does not start its
change in place (a child of a tree that is not live), the version is written and its request kept, nothing started;
the judge's start of that kept state is the change rule (1) would have opened, the version's plan carried at the next
generation (LEGION 2026-12-19 07:25:55Z). -/
theorem kept_starts_as_change (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : verifying g.s = true) (ha : added g.s v ≠ []) (hp : g.inPlace = false) :
    take g v = .kept { g.s with tasks := written g.s v } ∧
      judgeStart { g.s with tasks := written g.s v } = openChange g.s (written g.s v) := by
  have hne : (added g.s v).isEmpty = false := by
    cases h : added g.s v with
    | nil => exact absurd h ha
    | cons _ _ => rfl
  refine ⟨by simp [take, hv, hl, ho, hver, hne, hp], ?_⟩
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
    (ho : g.s.outOfWorkflow = false) (hver : verifying g.s = true) (ha : added g.s v ≠ []) :
    (take g v = .change (openChange g.s (written g.s v)) ∨
      take g v = .kept { g.s with tasks := written g.s v } ∧
        judgeStart { g.s with tasks := written g.s v } = openChange g.s (written g.s v)) ∧
      (openChange g.s (written g.s v)).generation = g.s.generation + 1 ∧
      ∀ u ∈ (openChange g.s (written g.s v)).tasks, g.s.tasks.any (·.id == u.id) = false → unstarted u = true := by
  refine ⟨?_, rfl, (openChange_tasks g.s v).1⟩
  cases hp : g.inPlace
  · exact Or.inr (kept_starts_as_change g v hv hl ho hver ha hp)
  · exact Or.inl (opens_one_change g v hv hl ho hver ha hp).1

/-- **Control of (A)**: a kept request over a plan that holds no task waiting at no act (a person's request for new work)
starts as today. -/
theorem judge_as_today (k : State) (h : k.tasks.any unstarted = false) : judgeStart k = judgeToday k := by
  simp [judgeStart, h]

/-- **Control: a version at the issue's work is taken and started as today**: in the workflow, not in verifying, or adding
no task over a plan with no kept request (no task waiting at no act), the take is today's. The case this leaves out, a
later version over a kept request, is `later_over_kept_starts_nothing`. -/
theorem at_work_as_today (g : Given) (v : Version) (ho : g.s.outOfWorkflow = false)
    (h : verifying g.s = false ∨ added g.s v = [] ∧ g.s.tasks.any unstarted = false) : take g v = takeToday g v := by
  have hc : (verifying g.s && !(added g.s v).isEmpty) = false := by
    rcases h with h | ⟨h, -⟩ <;> simp [h]
  have hk : (verifying g.s && g.s.tasks.any unstarted) = false := by
    rcases h with h | ⟨-, h⟩ <;> simp [h]
  simp only [take, takeToday, ho, hc, hk, Bool.false_eq_true, ↓reduceIte]

/-- **A later version over a kept request starts nothing** (LEGION 2026-12-19 09:17:15Z): over an issue in verifying whose
plan in force holds a task waiting at no act, a version that adds no task is written and starts nothing; the change the
judge opens later carries the plan then in force, the later version's among it, where a task still waits there. -/
theorem later_over_kept_starts_nothing (g : Given) (v : Version) (hv : v.number ≠ g.inForce) (hl : g.s.lingers = false)
    (ho : g.s.outOfWorkflow = false) (hver : verifying g.s = true) (hk : g.s.tasks.any unstarted = true)
    (ha : added g.s v = []) :
    take g v = .written { g.s with tasks := written g.s v } ∧
      ((written g.s v).any unstarted = true →
        judgeStart { g.s with tasks := written g.s v } = openChange g.s (written g.s v)) := by
  refine ⟨by simp [take, hv, hl, ho, hver, hk, ha], fun hu => ?_⟩
  unfold judgeStart
  split
  · rfl
  · rename_i hn
    exact absurd hu hn

/-- **The amendment moves only the kept case**: every take but a later version over a kept request (in verifying, adding
no task, a task waiting at no act) is the take as it was before LEGION's ruling of 09:17:15Z. -/
theorem as_before_but_kept (g : Given) (v : Version)
    (h : (verifying g.s && (added g.s v).isEmpty && g.s.tasks.any unstarted) = false) : take g v = takeBefore g v := by
  unfold take takeBefore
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
          have hk : (verifying g.s && g.s.tasks.any unstarted) = false := by
            cases hv : verifying g.s <;> cases he : (added g.s v).isEmpty <;> cases hu : g.s.tasks.any unstarted <;>
              simp_all
          simp only [hk, Bool.false_eq_true, ↓reduceIte]

/-! ## The join's carried-need case -/

/-- `taskOf` answers a task of the list or the empty task. -/
theorem taskOf_mem (tasks : List Task) (id : String) :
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

/-- **The in-change join is unchanged**: where no task is a carried need marked unmerged, the join reads every need and
implementation input at its passed head, as before LEGION's ruling. The in-change statements that read `joinInputs` —
LackingRules (`returnLacking_spec`, `joinedCurrent_of`), PullHeadRules (`moved_read_cases`) and OwnHeadRead
(`ReadFound`, `finishAttested_reads_own_head`) — keep their text. -/
theorem in_change_join (tasks : List Task) (t : Task) (h : ∀ u ∈ tasks, u.endedUnmerged = false) :
    joinInputs tasks t = joinInputsBefore tasks t := by
  have hf : ∀ id, (taskOf tasks id).1.endedUnmerged = false := fun id => by
    rcases taskOf_mem tasks id with hm | hm
    · exact h _ hm
    · rw [hm]; rfl
  have hids : joinIds tasks t = t.needs ++ implementationInputs tasks t := by
    unfold joinIds
    refine List.filter_eq_self.mpr fun id _ => ?_
    simp [carriedUnmerged, hf id]
  unfold joinInputs joinInputsBefore
  rw [hids]

/-- The carry keeps whether a task's steps passed: the merging task the loader read as verifying is done. -/
theorem stepsPassed_carry (t : Task) (e : Bool) :
    stepsPassed { t with endedUnmerged := e,
                         state := if t.state == TaskVerifying then TaskDone else t.state } = stepsPassed t := by
  unfold stepsPassed
  by_cases h : t.state = TaskVerifying
  · simp only [h, beq_self_eq_true, ↓reduceIte]
    decide
  · have h' : (t.state == TaskVerifying) = false := by simpa using h
    simp only [h', Bool.false_eq_true, ↓reduceIte]
    all_goals rfl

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

/-- **(B) An attester attests no carried unmerged need**: an attesting step of a task that implements nothing attests
no task carried from an ended change whose work did not merge (LEGION 2026-12-19 07:25:55Z). -/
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

/-- **(B) The attesters agree with the join on carried needs**: where the join of `t` is ready, the implementation
inputs its attesting steps attest (those not carried unmerged, `attestedInputs`) are exactly those its join reads (those
not skipped as carried unmerged needs, `joinIds`). So a tester the version adds attests what it joined. -/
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
      have hp := joinIds_passed s.tasks t hr id hmem
      rw [hs] at hp
      exact Bool.false_ne_true hp
    · simp [carriedUnmerged, he, hs]

/-! ## The probe's case (ClassifyB's test, ProgressProof's FactNext) -/

def implStep : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl",
                                                        implements := true }
def reviewStep : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "rev",
                                                          attests := true }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merge" }

/-- `a` as `endChange` left it: the merging task, ended where it stood, at its first step, its passed head `head` (empty
where it never passed); the loader reads it verifying while the issue is. -/
def aEnded (head : String) : Task :=
  { (default : Task) with id := "a", line := [implStep, reviewStep, mergeStep], «at» := 1, state := TaskVerifying,
                          passedHead := head }

/-- `a` ended with its own pull request merged to main at `h1`. -/
def aMerged : Task := { aEnded "h1" with pullState := PullRequestMerged, pullHead := "h1" }

/-- The issue in verifying at generation 4, its one task `a`, no change open, the plan attesting. -/
def endedState (a : Task) : State :=
  { (default : State) with issue := "LEGION-208", generation := 4, attests := true, tasks := [a] }

/-- `x`, which the owner's version 2 adds: it needs `a`, and is the version's new sink. -/
def xGiven : Task := { (default : Task) with id := "x", line := [implStep, mergeStep], needs := ["a"] }

/-- Version 2: `a` kept, `x` added. -/
def version2 : Version :=
  { number := 2, tasks := [{ (default : Task) with id := "a", line := [implStep, reviewStep] }, xGiven] }

def endedGiven (a : Task) : Given := { s := endedState a, inForce := 1 }

/-- The change version 2 opens. -/
def changed (a : Task) : State := openChange (endedState a) (written (endedState a) version2)

/-- `x` at the change's gate. -/
def xAtGate (a : Task) : Task := (gate (changed a)).tasks.getD 1 default

/-- **The probe's case**: `a` ended at an empty head, and version 2 adds `x`, which needs it. One next change opens, at
generation 5; `a` is carried marked unmerged, and `x` waits at no act there until the gate; the gate starts `x` at its
first step, waiting for its join, and that join is ready with no input: `x` joins the base. -/
theorem probe_case :
    take (endedGiven (aEnded "")) version2 = .change (changed (aEnded "")) ∧ (changed (aEnded "")).generation = 5 ∧
      unstarted ((changed (aEnded "")).tasks.getD 1 default) = true ∧
      ((changed (aEnded "")).tasks.getD 0 default).endedUnmerged = true ∧
      (gate (changed (aEnded ""))).generation = 5 ∧ (xAtGate (aEnded "")).«at» = 1 ∧
      (xAtGate (aEnded "")).wait = WaitJoin ∧
      joinInputs (gate (changed (aEnded ""))).tasks (xAtGate (aEnded "")) = ([], true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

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

/-- **The in-change control**: `x` needing `a` of the running change joins `a`'s passed head, as before the ruling. -/
theorem in_change_control :
    joinInputs inChange (inChange.getD 1 default) = ([{ key := "a", head := "h1" }], true) ∧
      joinInputs inChange (inChange.getD 1 default) = joinInputsBefore inChange (inChange.getD 1 default) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ## The axioms check -/

/-- info: 'ProgressLine.Workflow.VersionRules.identical_writes_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms identical_writes_nothing
/--
info: 'ProgressLine.Workflow.VersionRules.out_of_workflow_starts_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms out_of_workflow_starts_nothing
/-- info: 'ProgressLine.Workflow.VersionRules.opens_one_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms opens_one_change
/-- info: 'ProgressLine.Workflow.VersionRules.at_work_as_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms at_work_as_today
/-- info: 'ProgressLine.Workflow.VersionRules.kept_starts_as_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_starts_as_change
/-- info: 'ProgressLine.Workflow.VersionRules.starts_one_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms starts_one_change
/-- info: 'ProgressLine.Workflow.VersionRules.judge_as_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judge_as_today
/--
info: 'ProgressLine.Workflow.VersionRules.later_over_kept_starts_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms later_over_kept_starts_nothing
/-- info: 'ProgressLine.Workflow.VersionRules.as_before_but_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms as_before_but_kept
/-- info: 'ProgressLine.Workflow.VersionRules.in_change_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms in_change_join
/-- info: 'ProgressLine.Workflow.VersionRules.openChange_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openChange_marks
/-- info: 'ProgressLine.Workflow.VersionRules.kept_joined_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_joined_merged
/-- info: 'ProgressLine.Workflow.VersionRules.carried_unmerged_base' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms carried_unmerged_base
/-- info: 'ProgressLine.Workflow.VersionRules.attested_not_carried' depends on axioms: [propext] -/
#guard_msgs in #print axioms attested_not_carried
/-- info: 'ProgressLine.Workflow.VersionRules.attested_agrees_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attested_agrees_join
/-- info: 'ProgressLine.Workflow.VersionRules.probe_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_case
/-- info: 'ProgressLine.Workflow.VersionRules.unmerged_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_control
/-- info: 'ProgressLine.Workflow.VersionRules.merged_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_control
/-- info: 'ProgressLine.Workflow.VersionRules.in_change_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms in_change_control

end VersionRules

end Workflow

end ProgressLine
