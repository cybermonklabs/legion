import Cores.Workflow.NoObsoleteHold
import Cores.Workflow.Progress

/-!
# The boot's conversion of a merge held for its children (INFRA-6532 t-g1-ho)

A release before INFRA-3570's hold removal held a task for its children at its merge: `plan_tasks` holds it
`state = 'held'`, `hold_reason = 'children'`, `running_kind = 'merge'`. Migration `20261219223719_children_holds`
converts every other row held for children and leaves these rows (`and t.running_kind <> 'merge'`). Main and LEGION
agreed the merge's conversion is a boot event (2026-12-20): each boot, and each later fact of the issue, takes every
such row of the issue's current generation, per row, in its own transaction:

1. the engine writes the row running at its merge, its step waiting for nothing (`Progress.EngineWrite.releaseLegacyMerge`,
   `Fact.lean`), which leaves the fact the merger's start to give;
2. the core applies `EventConvertLegacyMerge` of that task and the core's place of its merge (`convertLegacyMerge`,
   `Step.lean`; Go's `convertLegacyMerge`, `core/workflow/step.go`, applied by `workflowcore.Events.ConvertLegacyMerge`,
   `corerun/workflowcore/events.go`). It enters the merge as a live move into it does, through the same function
   (`enter`): the merger's `owe_task` and its `open`, the run of the raised entry beside the owe, and nothing else the
   live entry would not emit;
3. the carriers make the rest as for any entry: the `owe_task`'s start carrier opens the run and queues the merger's
   start (`corerun/workflowcore/carry.go`, `oweTask`), and a merge GitHub already made is taken through the engine's
   own move into merging (`take_merge`, which Save leaves to its carrier, `save.go`'s `deferMove`). The parallel retro
   is the engine's `giveRetroBesideMerge` (`workflow/retro.go`), outside the core's line
   (`corerun/workflowcore/line.go:40-42`), as on every entry into a merge.

The event emits nothing where it does not apply (`convertsLegacyMerge`): a converted row (the merger's start owed, or
its run open in the generation), and a row the boot left held. So it is safe to apply at every boot.

A row the boot cannot convert is skipped individually: it stays in the issue's tasks, held, its cause unknown
(`StopUnknown`, the loader's reading of a `(held, children, merge)` row the boot has not converted; G1HOChildren's
loader guard), its needs and the tasks that need it unchanged, and the controller is told once
(`NoObsoleteHold.UnknownStopped`: "exactly one controller notice and a log, and never restarts itself"). That reading
is faithful only while the boot's per-row retry converts every convertible row: the contract that G1HOChildren's
idempotent per-row boot test backs.

The statements:

- `convert_is_live_entry` (`ConvertIsLiveEntry`): where the conversion applies, the step is the live entry of its task
  at its merge, state and effects (`liveEntry`).
- `convert_noop`, `converts_false_of_owed`, `converts_false_of_openRun`, `converts_false_of_not_running`,
  `convert_again_of_owed`, `skipped_row_kept`: where it does not apply it changes nothing; in particular a second
  conversion after an owe, and the conversion of a row the boot left held.
- `pendAfter_convert`: the event gives the start the release left to the fact.
- The witnesses, kernel-checked: `release_is_write` (the release is the engine's write), `convert_owes_merger`
  (exactly `owe_task` and `open`, the owe of entry 1 beside its run, equal to the live entry), `convert_twice`,
  `convert_entries_below` (the contract's `EntriesBelow` before and after), `skipped_kept` (the skipped row stays,
  with its needs, under `NoObsoleteHold`, and is a hold `Progress.NoHolds` refuses), and `await_is_not_the_conversion`
  (a hand-off of the merger's start breaks `StartMatches` and is not the conversion: the merge is never handed to the
  core as an agent's start).

`Faults/LegacyMergeUnmatched.lean` plants a conversion that owes the merger without its matching entry, and refutes
`ConvertIsLiveEntry` and `ConvertKeepsEntriesBelow` with it.

The progress guarantee reads a skipped row at a fact's first state as a held task: `ProgressFinal.lean`'s named `sorry`
for a hold at the fact's first state covers it until the unknown cause's move, the controller's notice, is proved.
-/

namespace Workflow.LegacyMerge

open Workflow

instance (s : State) : Decidable (Progress.NoHolds s) := by unfold Progress.NoHolds; infer_instance
instance (s : State) : Decidable (Progress.EntriesBelow s) := by unfold Progress.EntriesBelow; infer_instance
instance (s : State) (o : Owe) : Decidable (Progress.StartMatches s o) := by
  unfold Progress.StartMatches; infer_instance
instance (s : State) (e : Event) : Decidable (Progress.EventOK s e) := by unfold Progress.EventOK; infer_instance

/-! ## The conversion is the live entry -/

/-- The live entry into the merge of `t`, as a move into the merge makes it (`moveOn`'s `enter`), with no report
carried, no reason and no step's end told: no step ended in the boot's event. -/
def liveEntry (s : State) (at_ : Core.Time) (t : Task) : State × List Effect :=
  let st := enter { s, effects := [], «at» := at_ } t false default "" default
  (st.s, st.effects)

theorem step_convert {s : State} {e : Event} (he : e.kind = EventConvertLegacyMerge) :
    step s e = convertLegacyMerge s e.«at» e.starting := by
  simp [step, he, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAwaitAgent,
    EventSettle, EventSettleStart, EventWorkPoint]

theorem step_newConvert (s : State) (at_ : Core.Time) (task : String) (place : Int64) :
    step s (NewConvertLegacyMerge at_ task place) = convertLegacyMerge s at_ { task, place } :=
  step_convert (e := NewConvertLegacyMerge at_ task place) rfl

/-- The copy statement: where the conversion applies, the boot's event is the live entry of its task at its merge,
state and effects. -/
def ConvertIsLiveEntry (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (task : String) (place : Int64), convertsLegacyMerge s { task, place } = true →
    stepFn s (NewConvertLegacyMerge at_ task place) =
      liveEntry s at_ (s.tasks.getD (taskIndex s.tasks task).1 default)

theorem convert_is_live_entry : ConvertIsLiveEntry step := by
  intro s at_ task place h
  rw [step_newConvert]
  unfold convertLegacyMerge
  rw [if_pos h]
  rfl

/-! ## Where it does not apply, nothing changes -/

theorem convert_noop {s : State} {e : Event} (he : e.kind = EventConvertLegacyMerge)
    (h : convertsLegacyMerge s e.starting = false) : step s e = (s, []) := by
  rw [step_convert he]
  simp only [convertLegacyMerge, h, Bool.false_eq_true, ↓reduceIte]

/-- A start of the task owed at the place: the task is converted. -/
theorem converts_false_of_owed {s : State} {p : StartPlace} {o : Owed} (ho : o ∈ s.owed)
    (ht : o.task = (s.tasks.getD (taskIndex s.tasks p.task).1 default).id) (hp : o.place = p.place) :
    convertsLegacyMerge s p = false := by
  have hany : s.owed.any (fun o => o.task == (s.tasks.getD (taskIndex s.tasks p.task).1 default).id &&
      o.place == p.place) = true :=
    List.any_eq_true.mpr ⟨o, ho, by simp [ht, hp]⟩
  unfold convertsLegacyMerge
  simp only [hany, Bool.not_true, Bool.and_false, Bool.false_and]

/-- A run of the task at the place open in the generation: the task is converted, and its merger's start runs. -/
theorem converts_false_of_openRun {s : State} {p : StartPlace} {r : OpenRun} (hr : r ∈ s.openRuns)
    (ht : r.task = (s.tasks.getD (taskIndex s.tasks p.task).1 default).id) (hp : r.place = p.place)
    (hg : r.generation = s.generation) : convertsLegacyMerge s p = false := by
  have hany : s.openRuns.any (fun r => r.task == (s.tasks.getD (taskIndex s.tasks p.task).1 default).id &&
      r.place == p.place && r.generation == s.generation) = true :=
    List.any_eq_true.mpr ⟨r, hr, by simp [ht, hp, hg]⟩
  unfold convertsLegacyMerge
  simp only [hany, Bool.not_true, Bool.and_false]

/-- A task that does not run: a row the boot left held, among others. -/
theorem converts_false_of_not_running {s : State} {p : StartPlace}
    (h : (s.tasks.getD (taskIndex s.tasks p.task).1 default).state ≠ TaskRunning) :
    convertsLegacyMerge s p = false := by
  have hb : ((s.tasks.getD (taskIndex s.tasks p.task).1 default).state == TaskRunning) = false :=
    beq_eq_false_iff_ne.mpr h
  unfold convertsLegacyMerge
  simp only [hb, Bool.and_false, Bool.false_and]

/-- Idempotence per row: once the merger's start is owed at the merge, the conversion again changes nothing. -/
theorem convert_again_of_owed {s : State} {e : Event} (he : e.kind = EventConvertLegacyMerge) {o : Owed}
    (ho : o ∈ s.owed) (ht : o.task = (s.tasks.getD (taskIndex s.tasks e.starting.task).1 default).id)
    (hp : o.place = e.starting.place) : step s e = (s, []) :=
  convert_noop he (converts_false_of_owed ho ht hp)

/-- 8a: the conversion of a row the boot skipped, still held, changes nothing. The task stays in the issue's tasks with
its needs, every other task stays, and the core owes, opens and tells nothing. -/
theorem skipped_row_kept {s : State} {e : Event} (he : e.kind = EventConvertLegacyMerge)
    (hheld : (s.tasks.getD (taskIndex s.tasks e.starting.task).1 default).state = TaskHeld) :
    (step s e).1 = s ∧ (step s e).2 = [] := by
  have hne : (s.tasks.getD (taskIndex s.tasks e.starting.task).1 default).state ≠ TaskRunning := by
    rw [hheld]; decide
  rw [convert_noop he (converts_false_of_not_running hne)]
  exact ⟨rfl, rfl⟩

/-- The event gives the start that the release of its task left to the fact (`EngineWrite.releaseLegacyMerge`). -/
theorem pendAfter_convert (P : List (String × Int64)) (at_ : Core.Time) (task : String) (place : Int64) :
    Progress.pendAfter P (NewConvertLegacyMerge at_ task place) =
      P.filter fun p => !(p.1 == task && p.2 == place) := by
  simp [Progress.pendAfter, NewConvertLegacyMerge, EventAwaitAgent, EventSettleStart]

/-! ## The contract's entries -/

/-- The conversion keeps the contract's `EntriesBelow`: every entry it owes is one whose run it writes beside the owe,
so the next entry a move raises stays above every owed entry (`enterReady`'s `putRun`, `Step.lean`). -/
def ConvertKeepsEntriesBelow (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventConvertLegacyMerge → Progress.EntriesBelow s →
    Progress.EntriesBelow (stepFn s e).1

/-! ## Witnesses -/

/-- The line of `m`, the task that merges: its implementation step, then its merge (the line of the retro beside the
merge, `corerun/workflowcore/line.go:40-42`). -/
def mergeLine : List LineStep :=
  [{ (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/impl-m",
                               implements := true },
   { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }]

/-- `m` at its merge, running, its own pull request #32 in state `pull`. -/
def mTask (pull : String) : Task :=
  { (default : Task) with id := "m", line := mergeLine, «at» := 2, state := TaskRunning, needs := ["x"],
                          passedHead := "m1", joinedHead := "m1", pullState := pull, pullHead := "m1",
                          pullRepo := "o/r", pullNumber := 32 }

/-- `x`, the task `m` needs, done. -/
def xTask : Task :=
  { (default : Task) with id := "x",
                          line := [{ (default : LineStep) with phase := Implementing, role := Implementer,
                                                               claim := "LEG-7/impl-x", implements := true }],
                          «at» := 1, state := TaskDone, passedHead := "x1", pullState := PullRequestMerged,
                          pullHead := "x1", pullRepo := "o/r", pullNumber := 31 }

/-- The issue at the boot, before the release: `m` loaded held for an unknown cause at its merge, `x` done. -/
def skipped : State :=
  { (default : State) with issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect",
                           attests := true, movedAt := 100, lastEffect := 4, runningAgentsKnown := true,
                           tasks := [{ mTask PullRequestOpen with state := TaskHeld, stopCause := StopUnknown }, xTask],
                           runs := [{ (default : Run) with task := "m", place := 1, role := Implementer,
                                                           claim := "LEG-7/impl-m", entry := 1, given := true }] }

/-- The issue after the release: `m` running at its merge, waiting for nothing. -/
def released : State :=
  Progress.withTask skipped 0
    { skipped.tasks.getD 0 default with state := TaskRunning, wait := "", stopCause := "" }

/-- The boot's conversion of `m` at its merge. -/
def conv : Event := NewConvertLegacyMerge 300 "m" 2

/-- The merger's start, as a hand-off would name it. -/
def mergerStart : Owe :=
  { (default : Owe) with claim := "LEG-7/merger", role := Merger, task := "m", place := 2, phase := Merging }

/-- The release is the engine's write, and it leaves the fact `m`'s start at its merge. -/
theorem release_is_write :
    Progress.EngineWrite skipped released
      [((skipped.tasks.getD 0 default).id, (skipped.tasks.getD 0 default).«at»)] [] :=
  Progress.EngineWrite.releaseLegacyMerge skipped 0 (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)

/-- The release leaves the start of `m` at place 2, which the conversion gives. -/
theorem release_owes_and_convert_gives :
    [((skipped.tasks.getD 0 default).id, (skipped.tasks.getD 0 default).«at»)] = [("m", (2 : Int64))] ∧
      Progress.pendAfter [("m", 2)] conv = [] := by
  decide +kernel

/-- The conversion of `m` owes the merger, exactly: its `owe_task` and that owe's `open`, the start not one of an
agent's wait, the core owing entry 1 beside the merge's run of that entry, the tasks as they stood; and it is the live
entry of `m` at its merge. -/
theorem convert_owes_merger :
    (step released conv).2.map (·.kind) = [EffectOweTask, EffectOpen] ∧
      ((step released conv).2.getD 0 default).owe.fromAgentWait = false ∧
      (step released conv).1.owed =
        [{ effect := 5, claim := "LEG-7/merger", task := "m", place := 2, role := Merger, entry := 1 }] ∧
      (entryRun (step released conv).1.runs "m" 2 Merger).1.entry = 1 ∧
      (step released conv).1.tasks = released.tasks ∧
      step released conv = liveEntry released 300 (released.tasks.getD 0 default) := by
  decide +kernel

/-- Idempotence per row: the same conversion again changes nothing. -/
theorem convert_twice : step (step released conv).1 conv = ((step released conv).1, []) := by
  decide +kernel

/-- The control of `Faults/LegacyMergeUnmatched.lean`: the contract's `EntriesBelow` holds before the conversion and
after it, since the merge's run of the owed entry stands beside the owe. -/
theorem convert_entries_below :
    Progress.EntriesBelow released ∧ Progress.EntriesBelow (step released conv).1 := by
  decide +kernel

/-- 8a, the skipped row: the conversion of `m` still held changes nothing; `m` stays in the tasks with its need of
`x`, stopped for an unknown cause (the controller's to resolve, `UnknownStopped`), so no obsolete hold stands; and
the progress statement reads it as a hold (`Progress.NoHolds` false), under `ProgressFinal.lean`'s named `sorry`. -/
theorem skipped_kept :
    step skipped conv = (skipped, []) ∧ skipped.tasks.map (·.id) = ["m", "x"] ∧
      skipped.tasks.map (·.needs) = [["x"], []] ∧
      NoObsoleteHold.UnknownStopped (skipped.tasks.getD 0 default) ∧ NoObsoleteHold.NoObsoleteHold skipped ∧
      ¬ Progress.NoHolds skipped := by
  decide +kernel

/-- The merge is never an agent's start: a hand-off of the merger's start breaks `StartMatches` (the contract on a
fact's events, `EventOK`), and is not the conversion (it owes the start as one an agent's wait kept). -/
theorem await_is_not_the_conversion :
    ¬ Progress.StartMatches released mergerStart ∧ ¬ Progress.EventOK released (NewAwaitAgent 300 mergerStart) ∧
      step released (NewAwaitAgent 300 mergerStart) ≠ step released conv := by
  decide +kernel

end Workflow.LegacyMerge
