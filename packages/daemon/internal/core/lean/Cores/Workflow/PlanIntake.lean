import Cores.Workflow.Fact

/-!
# Plan intake and the owner's stop as engine writes of the shared fact (INFRA-6532, guarantee 8a)

Guarantee 8a: every task of an accepted plan stays (no task removed or its line changed) and has a next move; the
exception, a task removed with a recorded disposition, is not in any code yet. Plan intake is the first engine write
modelled as a cited act of the fact (`Fact.lean`, `Act.write`), so a random simulation (`PlanIntakeSim.lean`) can run
it beside the core's step before anything is proved.

Citations are at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`), read for this module in the trace
dispatch://INFRA-6532/artifact/plan-drop-check-2026-12-18-md.

- `register_plan` carries no disposition or reason (`api/plan.go:24-29`), and the single-version checks read the new
  version alone (`plan/validate.go:28-30, 253`).
- `compareVersion` (`workflow/plan_given.go:292-358`) lists each task the held plan has and the next version lacks,
  changes or adds (`plan.ChangedTasks`, `plan/blocks.go:339-360`) and acts on the record's state of each
  (`plan_given.go:323-344`): `done` and `left` are refused `TASK_DONE` (`:330-332`, `intake/facts.go:3437-3450`);
  `running`, `held` and `passed` are refused `PLAN_REFUSED` where the version removes them or changes more than their
  text (`:333-342`, `plan.RunningChange`, `plan/blocks.go:482-491`); `waiting` and `stopped` are taken with no check
  (`:335-338`). Nothing reads a run, a commit, a branch or a pull request.
- `writeVersion` (`plan_given.go:496-541`) deletes each removed task's row (`DeleteTasks`, `:528-530`,
  `record/plan.go:1623-1653`, which deletes only `waiting` and `stopped` rows), closes its open pull request and
  deletes that row (`:519-527`), and stores the version (`PutPlan`, `record/plan.go:878-958`: an existing task keeps
  its runtime state, a new one waits at no act). The step_starts and phases rows of a removed task stay (the trace's
  section 2, "Runs"). `afterVersion` (`plan_given.go:644-696`) ends the stops the version ends (`stopsEnded`,
  `:741-761`): where the work started (`record.TaskPlace.Started`, `record/plan.go:213-215`) the task starts again at
  its first step where its needs are done, or waits for them (`startAtFirstStep`, `plan_stop.go:455-500`), and
  before it waits for its first step (`waitForFirstStep`); then, once the work started, each task whose needs are done
  starts (`startReady`, `:695`).
- `stop_task` (`workflow/plan_stop.go:291-387`) carries no reason (`api/plan.go:346-350`): a task already stopped is
  answered with nothing written (`:339-340`), a `done` or `left` one `TASK_DONE` (`:347-349`); any other is stopped
  (`stopTask`, `:47-131`; `record.StopTask`, `record/plan.go:1708-1727`): stopped at the place it stands, its step
  wait ended, and the run of its step ended unless it passed (`endStoppedRun`, `:72-79, 129-131`). It is how a
  refused removal of a running, held or passed task gets through: stop it, then give the same version again.

Beside today's intake (`planVersion`) stands the decided intake (`planVersionDecided`): spec lines 590-592, as LEGION
decided them on 2026-12-18 05:03Z. Its one refusal is a version that removes a task with implementation work. A version
that changes the steps of a stopped task with implementation work is taken, as today: the task starts again at step 1,
so every step of its new attempt is unstarted, which R16 lets a version change, and the write keeps its row, branch and
attestations (`PutPlan`, `record/plan.go:915-930`).

The core keeps no stopped state: the loader reads a `stopped` task and a `held` one as `TaskHeld`, a `waiting` one as
running at place 0, and a `left` one as done (`corerun/workflowcore/line.go:191-224`). So the record's state of a task
is the core's state with the set of stopped tasks beside it (`World`), and each write here is an `Act.write` of the
core's state with that set and the step_starts rows beside it.

Known limits, each a refusal that only removes takings, or a write that touches no task row:
- A block is a task's id, line and needs; a version that changes only a task's text, which a running task takes, is
  not modelled, so every running, held or passed task the version changes is refused.
- The other refusals of a later version (`mergeMovedFromRunning`, `mergeMovedToPassed`, `startedTasksMoved`, the
  version, document and generation checks, `TREE_LINGERING`, the default-steps group) are not modelled: each refuses
  only a version that moves a running or passed task's merge, base or agent, or one of another document, generation
  or tree, none of which a version here does.
- `plan.Validate` is read for what a version here can break: distinct ids, a line, and needs that name another task of
  the version.
- Go names the first refused task in id order; the answer here names every refused task, and refuses the same
  versions (`TASK_DONE` wins over `PLAN_REFUSED` whatever the order, `plan_given.go:330-344, 354-356`).

The names are in namespace `Workflow.PlanIntake`.
-/

namespace Workflow
namespace PlanIntake

open Progress

/-! ## The record's state of a task -/

/-- `record.TaskState` (`record/plan.go:57-77`). -/
inductive RecordState
  | waiting | running | held | passed | done | stopped | left
  deriving DecidableEq, Repr, Inhabited

/-- `record.TaskState.RunningOrHeld` (`record/plan.go:79-82`). -/
def RecordState.runningOrHeld : RecordState → Bool
  | .running | .held => true
  | _ => false

/-- The core's state of an issue with what the record holds beside it that the core does not read: the tasks the
record holds stopped (the core reads them held, `line.go:209-210`) and the tasks with a step_starts row
(`record.StartRun`), which no removal deletes. -/
structure World where
  s : State
  stopped : List String
  starts : List String
  deriving DecidableEq, Inhabited

/-- The record's state of a task the core reads as `t` (`line.go:191-224`, read backwards): done or verifying is done
(a `left` task also reads as done, and both are refused alike, `intake/facts.go:3437-3450`), held is stopped where the
record holds it stopped and held otherwise, passed is passed, running at place 0 is waiting, and running elsewhere is
running. -/
def recordState (w : World) (t : Task) : RecordState :=
  if t.state == TaskDone || t.state == TaskVerifying then .done
  else if t.state == TaskHeld || t.state == TaskHeldForChildren then
    if w.stopped.contains t.id then .stopped else .held
  else if t.state == TaskPassed then .passed
  else if t.«at» == 0 then .waiting
  else .running

/-! ## Implementation work -/

/-- A task's implementation work as the record holds it: a run (a step_starts row, a run the core reads, an open run), a
commit (the head its steps passed at, its pull request's head, a commit a report gave), or an open pull request. -/
structure Work where
  started : Bool
  runs : List (Int64 × String)
  openRuns : List Int64
  commits : List String
  openPull : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `l` with each string once, at its first place. -/
def dedup (l : List String) : List String := l.foldl (fun seen x => if seen.contains x then seen else seen ++ [x]) []

/-- The work of `t` in `w`. -/
def workOf (w : World) (t : Task) : Work where
  started := w.starts.contains t.id
  runs := (w.s.runs.filter (·.task == t.id)).map fun r => (r.place, r.role)
  openRuns := (w.s.openRuns.filter (·.task == t.id)).map (·.place)
  commits := dedup (([t.passedHead, t.pullHead] ++ (w.s.rows.filter (·.task == t.id)).map (·.commit)).filter (· != ""))
  openPull := t.pullState == PullRequestOpen

/-- The task has implementation work. -/
def Work.any (k : Work) : Bool :=
  k.started || !k.runs.isEmpty || !k.openRuns.isEmpty || !k.commits.isEmpty || k.openPull

/-- `t` has implementation work in `w`. -/
def hasWork (w : World) (t : Task) : Bool := (workOf w t).any

/-! ## A version of the plan -/

/-- A task block of a version, as the core reads what it carries out: its id, its line and its needs. -/
structure Block where
  id : String
  line : List LineStep
  needs : List String
  deriving DecidableEq, Repr, Inhabited

/-- The block of a task of the plan in force. -/
def blockOf (t : Task) : Block := { id := t.id, line := t.line, needs := t.needs }

/-- `plan.ChangedTasks` (`plan/blocks.go:339-360`): each task of `next` that `held` lacks or holds another block of, then
each task of `held` that `next` lacks. -/
def changedTasks (held next : List Block) : List String :=
  (next.filter fun b => !held.contains b).map (·.id) ++ (held.filter fun h => !next.any (·.id == h.id)).map (·.id)

/-- Distinct strings. -/
def distinct : List String → Bool
  | [] => true
  | x :: xs => !xs.contains x && distinct xs

/-- What `plan.Validate` (`plan/validate.go:253`) refuses of a version here: two tasks of one id, a task with no step,
and a need that names the task itself or no task of the version. -/
def valid (next : List Block) : Bool :=
  distinct (next.map (·.id)) && next.all fun b =>
    !b.line.isEmpty && b.needs.all fun n => n != b.id && next.any (·.id == n)

/-- An answer of `register_plan` or `stop_task`: taken, with what it wrote, or refused with its code and tasks, which
writes nothing (`plan_given.go:40-43`). -/
inductive Answer
  | taken (w : World)
  | refused (code : String) (tasks : List String)
  deriving Inhabited

/-- The task of an id in the plan in force. -/
def taskOf (w : World) (id : String) : Option Task := w.s.tasks.find? (·.id == id)

/-- `compareVersion`'s loop (`plan_given.go:321-357`): the changed tasks, or the refusal. A changed task the plan does
not hold is added (`:324-327`); a `done` or `left` one refuses `TASK_DONE` (`:329-332`); a `waiting` or `stopped` one is
taken with no check (`:335-338`); a `running`, `held` or `passed` one is refused (`:339-342`): here every one the
version changes, since its block differs in what the core carries out. -/
def judge (w : World) (next : List Block) : Except (String × List String) (List String) :=
  let ids := changedTasks (w.s.tasks.map blockOf) next
  let stateOf (id : String) : Option RecordState := (taskOf w id).map (recordState w)
  let finished := ids.filter fun id => stateOf id == some .done || stateOf id == some .left
  let running := ids.filter fun id => match stateOf id with
    | some r => r.runningOrHeld || r == .passed
    | none => false
  if !finished.isEmpty then .error ("TASK_DONE", finished)
  else if !running.isEmpty then .error ("PLAN_REFUSED", running)
  else .ok ids

/-! ## The version's write -/

/-- `needsDone` (`workflow/tasks.go:16-24`): each need of `t` is done as the engine reads it (`NeedDone`). -/
def needsDone (s : State) (t : Task) : Bool :=
  t.needs.all fun n => s.tasks.any fun u => u.id == n && decide (NeedDone s u)

/-- The engine's start of the step a task stands at (`record.StartRun`, `EngineWrite.startRun`): its run opens in the
issue's generation, at the core's entry of that place where it holds one, and its step_starts row is written. -/
def startStep (w : World) (id : String) : World :=
  match taskOf w id with
  | none => w
  | some t =>
    let step := (stepAt t t.«at»).1
    let entry := ((w.s.runs.find? fun r => r.task == id && r.place == t.«at» && r.role == step.role).map (·.entry)).getD 0
    let r : OpenRun := { (default : OpenRun) with
      generation := w.s.generation, task := id, place := t.«at», role := step.role, claim := claimOf w.s t t.«at», entry }
    { w with s := { w.s with openRuns := w.s.openRuns ++ [r] },
             starts := if w.starts.contains id then w.starts else w.starts ++ [id] }

/-- The engine's move of a task to its first step, running and waiting for nothing, with its start (`startReady`,
`workflow/tasks.go:96`; `CloseAct.readyMove` then `CloseAct.startRun`). -/
def startFirst (w : World) (i : Nat) (t : Task) : World :=
  startStep { w with s := withTask w.s i { t with state := TaskRunning, «at» := 1, wait := "" } } t.id

/-- The end of the stop of task `id` by a version (`afterVersion`, `plan_given.go:664-682`): before the work started it
waits for its first step (`waitForFirstStep`); after, its pass is raised where its place started (`plan_stop.go:474-483`)
and it starts again at its first step where its needs are done, or waits at no act for them (`startAtFirstStep`,
`plan_stop.go:484-491`, `waitAtNoAct`, `:589-604`). -/
def endStop (started : Bool) (w : World) (id : String) : World :=
  match taskIndex w.s.tasks id with
  | (_, false) => w
  | (i, true) =>
    let w := { w with stopped := w.stopped.filter (· != id) }
    let t := w.s.tasks.getD i default
    let waiting := { t with state := TaskRunning, «at» := 0, wait := "" }
    if !started then { w with s := withTask w.s i waiting }
    else
      let t := if t.«at» != 0 then { t with pass := t.pass + 1 } else t
      if needsDone w.s t then startFirst w i t
      else { w with s := withTask w.s i { waiting with pass := t.pass } }

/-- `startReady` (`plan_given.go:695`): each task that waits at no act whose needs are done starts at its first step. -/
def startReady (w : World) : World :=
  (List.range w.s.tasks.length).foldl (fun w i =>
    let t := w.s.tasks.getD i default
    if decide (Unstarted t) && needsDone w.s t then startFirst w i t else w) w

/-- A task the version adds: waiting at no act (`givenRows`, `plan_given.go:853-856`, `record.TaskWaiting`), which the
loader reads running at place 0 (`line.go:224`). -/
def addedTask (b : Block) : Task :=
  { (default : Task) with id := b.id, line := b.line, needs := b.needs, state := TaskRunning }

/-- The tasks the version's rows give (`givenRows`, `PutPlan`): each task the version does not change as it stands, each
it changes with its new line and needs and its runtime state kept (`record/plan.go:875-876, 924-928`), and each it adds
waiting. A task the version removes has no row (`DeleteTasks`). -/
def writtenTasks (w : World) (next : List Block) (changed : List String) : List Task :=
  next.map fun b => match taskOf w b.id with
    | none => addedTask b
    | some t => if changed.contains b.id then { t with line := b.line, needs := b.needs } else t

/-- `stopsEnded` (`plan_given.go:741-761`): each stopped task the version changes and keeps; and where the version
removes a stopped task and keeps no task of the plan in force, every task it gives. -/
def stopsEnded (w : World) (next : List Block) (changed : List String) : List String :=
  let stoppedChanged := (w.s.tasks.filter fun t => recordState w t == .stopped && changed.contains t.id).map (·.id)
  let kept := stoppedChanged.filter fun id => next.any (·.id == id)
  let removed := stoppedChanged.filter fun id => !next.any (·.id == id)
  if !removed.isEmpty && !w.s.tasks.any (fun t => next.any (·.id == t.id)) then next.map (·.id) else kept

/-- `writeVersion` then `afterVersion` (`plan_given.go:54-58, 496-541, 644-696`) of a version taken with `changed`. -/
def writeVersion (w : World) (next : List Block) (changed : List String) : World :=
  let removed := (w.s.tasks.filter fun t => !next.any (·.id == t.id)).map (·.id)
  let started := w.s.tasks.any (·.«at» != 0)
  let ended := stopsEnded w next changed
  let w1 : World := { w with s := { w.s with tasks := writtenTasks w next changed },
                             stopped := w.stopped.filter fun id => !removed.contains id }
  let w2 := ended.foldl (endStop started) w1
  if started then startReady w2 else w2

/-! ## The intake of a version: today's, and the decided one -/

/-- Today's intake of a later version (`planGiven`, `plan_given.go:39-59`): the single-version checks, the comparison,
then the write. -/
def planVersion (w : World) (next : List Block) : Answer :=
  if !valid next then .refused "INVALID_PLAN" []
  else match judge w next with
    | .error (code, tasks) => .refused code tasks
    | .ok changed => .taken (writeVersion w next changed)

/-- The tasks of the plan in force a version removes that have implementation work. -/
def removedWithWork (w : World) (next : List Block) : List String :=
  (w.s.tasks.filter fun t => !next.any (·.id == t.id) && hasWork w t).map (·.id)

/-- The decided intake: spec lines 590-592 ("For each removed task with implementation work, plan selection records the
owner's cancellation reason and retained archival tags, or its original canonical work under a new binding. … A missing
required disposition or retained head leaves the selected plan unchanged."), as LEGION decided them on 2026-12-18
05:03Z. `register_plan` carries no disposition (`api/plan.go:24-29`), so its one refusal is a version that removes a
task with implementation work. Every other version is judged as today: a version that changes the steps of a stopped
task with implementation work is taken, since the task starts again at step 1 (`endStop`), every step of its new attempt
is unstarted, and the write keeps its row, branch and attestations (`record/plan.go:915-930`). -/
def planVersionDecided (w : World) (next : List Block) : Answer :=
  match removedWithWork w next with
  | [] => planVersion w next
  | tasks => .refused "WORK_REMOVED" tasks

/-! ## The owner's stop -/

/-- `stop_task` (`plan_stop.go:291-387`): a task the plan does not hold is refused (`:312-319`); a stopped one is answered
with nothing written (`:339-340`); a `done` or `left` one is refused `TASK_DONE` (`:347-349`); any other is stopped where it
stands, its step wait ended, and the run of its step ended unless it passed (`stopTask`, `:47-131`, `record.StopTask`,
`record/plan.go:1708-1727`); the core reads it held (`line.go:209-210`). -/
def stopTask (w : World) (id : String) : Answer :=
  match taskIndex w.s.tasks id with
  | (_, false) => .refused "TASK_NOT_FOUND" [id]
  | (i, true) =>
    let t := w.s.tasks.getD i default
    match recordState w t with
    | .stopped => .taken w
    | .done | .left => .refused "TASK_DONE" [id]
    | r =>
      let openRuns := if r == .passed then w.s.openRuns
        else w.s.openRuns.filter fun o => !(o.task == id && o.place == t.«at»)
      .taken { w with s := { withTask w.s i { t with state := TaskHeld, wait := "" } with openRuns },
                      stopped := if w.stopped.contains id then w.stopped else w.stopped ++ [id] }

/-- The act a taken answer is in the shared fact: the write of the core's state it leaves (`Act.write`). -/
def Answer.act : Answer → Option Act
  | .taken w => some (.write w.s)
  | .refused _ _ => none

/-! ## What the acts keep of the plan's tasks

The decided intake keeps every task with implementation work (`decided_keeps`) and gives the version's ids, which are
distinct (`decided_ids`); the owner's stop keeps every id (`stopTask_ids`). Today's intake does not: the counterexample
of `PlanIntakeRuns.lean` (`today_refutes`). -/

/-- The ids of a world's tasks. -/
def ids (w : World) : List String := w.s.tasks.map (·.id)

theorem map_id_set (l : List Task) (i : Nat) (x : Task) (h : (l.getD i default).id = x.id) :
    (l.set i x).map (·.id) = l.map (·.id) := by
  apply List.ext_getElem (by simp)
  intro k h1 h2
  simp only [List.getElem_map, List.getElem_set]
  split
  · next hik =>
    subst hik
    rw [← h]
    simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h2)]
  · rfl

theorem withTask_ids (s : State) (i : Nat) (t : Task) (h : (s.tasks.getD i default).id = t.id) :
    (withTask s i t).tasks.map (·.id) = s.tasks.map (·.id) :=
  map_id_set s.tasks i t h

theorem startStep_tasks (w : World) (id : String) : (startStep w id).s.tasks = w.s.tasks := by
  unfold startStep
  split <;> rfl

theorem startFirst_ids (w : World) (i : Nat) (t : Task) (h : (w.s.tasks.getD i default).id = t.id) :
    ids (startFirst w i t) = ids w := by
  unfold startFirst ids
  rw [startStep_tasks]
  exact withTask_ids _ _ _ h

theorem endStop_ids (started : Bool) (w : World) (id : String) : ids (endStop started w id) = ids w := by
  unfold endStop
  split
  · rfl
  · dsimp only
    repeat' split
    all_goals first
      | exact withTask_ids _ _ _ rfl
      | exact startFirst_ids _ _ _ rfl

theorem endStops_ids (started : Bool) (l : List String) (w : World) :
    ids (l.foldl (endStop started) w) = ids w := by
  induction l generalizing w with
  | nil => rfl
  | cons x xs ih => rw [List.foldl_cons, ih, endStop_ids]

theorem startReady_ids (w : World) : ids (startReady w) = ids w := by
  unfold startReady
  generalize List.range w.s.tasks.length = l
  induction l generalizing w with
  | nil => rfl
  | cons x xs ih =>
    rw [List.foldl_cons, ih]
    dsimp only
    split
    · exact startFirst_ids _ _ _ rfl
    · rfl

theorem find_id {l : List Task} {id : String} {t : Task} (h : l.find? (·.id == id) = some t) : t.id = id := by
  have := List.find?_some h
  simpa using this

theorem writtenTasks_ids (w : World) (next : List Block) (changed : List String) :
    (writtenTasks w next changed).map (·.id) = next.map (·.id) := by
  unfold writtenTasks
  rw [List.map_map]
  apply List.map_congr_left
  intro b _
  simp only [Function.comp_apply]
  unfold taskOf
  split
  · rfl
  · next t ht =>
    have h := find_id ht
    split <;> exact h

theorem writeVersion_ids (w : World) (next : List Block) (changed : List String) :
    ids (writeVersion w next changed) = next.map (·.id) := by
  unfold writeVersion
  dsimp only
  split
  · rw [startReady_ids, endStops_ids]; exact writtenTasks_ids w next changed
  · rw [endStops_ids]; exact writtenTasks_ids w next changed

/-- A version taken gives its own tasks, and it is valid. -/
theorem planVersion_ids {w w' : World} {next : List Block} (h : planVersion w next = .taken w') :
    ids w' = next.map (·.id) ∧ valid next = true := by
  unfold planVersion at h
  split at h
  · cases h
  · next hv =>
    split at h
    · cases h
    · cases h; exact ⟨writeVersion_ids _ _ _, by simpa using hv⟩

theorem distinct_nodup : ∀ {l : List String}, distinct l = true → l.Nodup
  | [], _ => List.nodup_nil
  | x :: xs, h => by
    simp only [distinct, Bool.and_eq_true, Bool.not_eq_true', List.contains_eq_any_beq] at h
    refine List.nodup_cons.mpr ⟨?_, distinct_nodup h.2⟩
    intro hx
    have : xs.any (fun a => x == a) = true := List.any_eq_true.mpr ⟨x, hx, by simp⟩
    rw [h.1] at this
    exact absurd this (by decide)

/-- The decided intake gives the version's tasks, whose ids are distinct. -/
theorem decided_ids {w w' : World} {next : List Block} (h : planVersionDecided w next = .taken w') :
    ids w' = next.map (·.id) ∧ (ids w').Nodup := by
  unfold planVersionDecided at h
  split at h
  · obtain ⟨hi, hv⟩ := planVersion_ids h
    refine ⟨hi, hi ▸ distinct_nodup ?_⟩
    unfold valid at hv
    exact (Bool.and_eq_true _ _ ▸ hv).1
  · cases h

/-- The decided intake keeps every task of the plan in force that has implementation work. -/
theorem decided_keeps {w w' : World} {next : List Block} (h : planVersionDecided w next = .taken w') :
    ∀ t ∈ w.s.tasks, hasWork w t = true → t.id ∈ ids w' := by
  intro t ht hw
  rw [(decided_ids h).1]
  unfold planVersionDecided at h
  split at h
  · next hr =>
    by_cases hany : next.any (·.id == t.id) = true
    · obtain ⟨b, hb, hbt⟩ := List.any_eq_true.mp hany
      exact List.mem_map.mpr ⟨b, hb, by simpa using hbt⟩
    · exfalso
      have hmem : t.id ∈ removedWithWork w next := by
        unfold removedWithWork
        refine List.mem_map.mpr ⟨t, ?_, rfl⟩
        refine (List.mem_filter (p := fun t => !next.any (·.id == t.id) && hasWork w t)).mpr ⟨ht, ?_⟩
        simpa [hw] using hany
      rw [hr] at hmem
      exact List.not_mem_nil hmem
  · cases h

/-- The owner's stop keeps every task's id. -/
theorem stopTask_ids {w w' : World} {id : String} (h : stopTask w id = .taken w') : ids w' = ids w := by
  unfold stopTask at h
  split at h
  · cases h
  · dsimp only at h
    split at h
    · cases h; rfl
    · cases h
    · cases h
    · cases h; exact withTask_ids _ _ _ rfl

/-- info: 'Workflow.PlanIntake.decided_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decided_ids
/-- info: 'Workflow.PlanIntake.decided_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms decided_keeps
/-- info: 'Workflow.PlanIntake.stopTask_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopTask_ids

end PlanIntake
end Workflow
