import Cores.Workflow.ProgressHeads

/-!
# HeadsRoutes: why the heads invariant's premises are what they are (INFRA-6532)

Each route is kernel-checked on a concrete state that keeps `Inv`, `HeadsKept` and `HeadsRecorded`, and shows the old
write break the heads invariant, or its sibling `StartsKept`, where the current one is refused by the premise or the
invariant named, or (`r1`, `r3`) that a route which broke the heads invariant no longer does:

- `r1`: a version that rewrites a task nobody started, from a state outside `StartsKept` (an attester reads it through a
  done task), keeps `HeadsKept`. It broke `HeadsKept` while `WaitOK` asked an attester that implements nothing and
  waits at no head for a fail of its own (`FailHeld`, which the version's walk lost); since 2026-12-20 `Good` and
  `WaitOK` exempt a task that implements nothing (the owner withdrew rule 16b, LEGION 18:28Z, so such a task may pass
  at ""), and `writeB_replan` reads no `StartsKept`. So `r1` no longer shows that `StartsKept` is needed; whether it
  still is, for the heads invariant or for the joined heads' version (`JHWalk.attested_replan` reads it), is open, and
  `KeptAll` keeps it.
- `r3`: the brief's form of the invariant (`NeedsStartedImpl`, over `implementationInputs`) holds, the closing form
  (`NeedsStarted`) does not, and the version keeps `HeadsKept`, as in `r1`: it no longer shows the closing form is
  needed.
- `r2`: the old engine move took a task nobody started to done where it stood, breaking `StartsKept`;
  `EngineWrite.engineMove`'s premise `isDone t = true → ¬ Unstarted (taskAt s i)` refuses it.
- `r4`: the old engine move started a task whose need had not started; `EngineWrite.engineMove`'s premise
  (`startReady`'s `needsDone`) refuses it.
- `endedRerun_route`: after the end of a change, the old close moved the verifying merge task to done in place, and the
  settle then reruns a done attester, out of the ended state and out of `HeadsKept`; `EngineWrite.engineMove` now moves
  no finished task (Go's close is `arrive` then `leave`, one transaction).
- `endChangeNoMerge_route`: the end of a change whose plan has no merging task leaves no task verifying, and the settle
  reruns; `EngineWrite.endTasks`' last premise (the change holds its merging task) refuses it.
- `keptRequest_stalls`: the kept request of a version that adds a task over an ended change
  (`EngineWrite.versionKept`, LEGION 2026-12-19 09:17:15Z): the engine's start of the added task at the ended
  generation would leave a join that never answers, so the copy refuses it while the issue verifies.
- `keptChange_moves`: the judge's change at the controller's next tick is that task's move (`EngineWrite.keptChange`,
  Main's classification of 2026-12-19, `ClassifyKeptChild`), so `keptRequest_stalls` is a refused start, not a stall
  of the guarantee. The old version over an ended change, which `EngineWrite.versionChange` replaced
  (LEGION 05:54:34Z), is planted in `Faults/ProgressVersionOverEnded.lean`.
-/

namespace Workflow
namespace Witnesses
namespace HeadsRoutes

open Progress Progress.Heads
open Close (HeadsRecorded)

/-- The tasks an attester's walk can reach from a task that has started have started: the brief's form, read through
`implementationInputs`. -/
def NeedsStartedImpl (s : State) : Prop :=
  ∀ t ∈ s.tasks, ¬ Unstarted t → ∀ id ∈ implementationInputs s.tasks t, ∀ u ∈ s.tasks, u.id = id → ¬ Unstarted u

instance (s : State) : Decidable (NeedsStartedImpl s) := by unfold NeedsStartedImpl; infer_instance
instance (s : State) (tasks : List Task) (rows : List Row) : Decidable (RowsOnLines s tasks rows) := by
  unfold RowsOnLines; infer_instance
instance (s : State) (i : Nat) : Decidable (ReadyAt s i) := by unfold ReadyAt; infer_instance
instance (s : State) (u : Task) : Decidable (NeedDone s u) := by unfold NeedDone; infer_instance

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/impl", implements := true }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true }
def stepZ : LineStep := { (default : LineStep) with phase := StepPhase, role := "z", claim := "LEG-7/z" }
def stepY : LineStep := { (default : LineStep) with phase := StepPhase, role := "y", claim := "LEG-7/y" }

def rankR (x : String) : Nat := if x = "t" then 3 else if x = "u" then 2 else if x = "w" then 1 else 0

/-! ## r1: a version rewrites an unstarted input an attester reads through a done task -/

/-- `u` implements nothing, needs `w`, and is done at place 0, its passed head `u1`. -/
def doneU : Task :=
  { (default : Task) with id := "u", line := [stepZ], «at» := 0, state := TaskDone, needs := ["w"], passedHead := "u1" }

/-- `w` implements and has not started. -/
def unstartedW : Task := { (default : Task) with id := "w", line := [implStep], «at» := 0, state := TaskRunning }

/-- `t` tests, needs `u`, and waits for its attestation on its own fail of `w`, with no passed head. -/
def waitingT : Task :=
  { (default : Task) with
    id := "t", line := [testStep], «at» := 1, state := TaskRunning, needs := ["u"], wait := WaitAttestation,
    joinedHead := "t1", joinAttempt := 1 }

def failOfW : Attestation :=
  { task := "w", attester := "t", position := 1, entry := 1, attempt := 1, sourceHead := "", readHead := "t1",
    verdict := VerdictFail, report := "r" }

def before1 : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [doneU, unstartedW, waitingT], evidence := [failOfW], runningAgentsKnown := true }

/-- The version's `w`: unstarted, its one step implementing nothing, needing the task `x` the version adds (a task with
no implementer needs a task: `noImplementer`, `plan/validate_steps.go:105-108`, the plan contract of
`EngineWrite.replan`; rebuilt 2026-12-19 when that contract was added). -/
def versionW : Task := { unstartedW with line := [stepY], needs := ["x"] }

/-- The task `x` the version adds: it implements, needs nothing, and has not started. -/
def addedX : Task := { (default : Task) with id := "x", line := [implStep], «at» := 0, state := TaskRunning }

def tasks1 : List Task := [doneU, versionW, waitingT, addedX]

def after1 : State := { before1 with tasks := tasks1, rows := before1.rows, planRoles := before1.planRoles }

/-- **r1**: the version is admitted from a state outside `StartsKept`, and keeps `HeadsKept`: the attester `t` waits at
no head and implements nothing, which `WaitOK` exempts. It no longer shows that `StartsKept` is needed. -/
theorem r1 :
    Inv before1 ∧ HeadsKept before1 ∧ HeadsRecorded before1 ∧ (∀ u ∈ before1.tasks, Shape u) ∧
      ¬ StartsKept before1 ∧ ¬ NeedsStartedImpl before1 ∧
      (∃ Q R, EngineWrite before1 after1 Q R) ∧ Contract after1 ∧ NoHolds after1 ∧ Occupants after1 ∧
      HeadsKept after1 := by
  refine ⟨by heads_inv_dec rankR, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ?_, ?_, by decide +kernel, by decide +kernel, by decide +kernel⟩
  · exact ⟨_, _, EngineWrite.replan before1 tasks1 before1.rows before1.planRoles (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (fun _ h => h)
      (by decide +kernel)⟩
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rankR, ?_⟩, ?_⟩ <;> decide +kernel

/-! ## r3: the brief's form holds, and a version rewrites an unstarted task on the walk -/

def passedA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1" }

/-- `v` implements nothing, needs `a`, and has not started. -/
def unstartedV : Task :=
  { (default : Task) with id := "v", line := [stepZ], «at» := 0, state := TaskRunning, needs := ["a"] }

/-- `t` tests, needs `v`, and waits on its own fail of `a`. -/
def waitingT3 : Task := { waitingT with needs := ["v"] }

def failOfA : Attestation := { failOfW with task := "a", sourceHead := "a1" }

def rank3 (x : String) : Nat := if x = "t" then 2 else if x = "v" then 1 else 0

def before3 : State := { before1 with tasks := [passedA, unstartedV, waitingT3], evidence := [failOfA] }

/-- The version's `v`: its need `a` replaced by the task `y` the version adds (a task with no implementer needs a task:
`noImplementer`, the plan contract of `EngineWrite.replan`; rebuilt 2026-12-19 when that contract was added). -/
def versionV : Task := { unstartedV with needs := ["y"] }

/-- The task `y` the version adds: it implements, needs nothing, and has not started. -/
def addedY : Task := { (default : Task) with id := "y", line := [implStep], «at» := 0, state := TaskRunning }

def tasks3 : List Task := [passedA, versionV, waitingT3, addedY]

def after3 : State := { before3 with tasks := tasks3, rows := before3.rows, planRoles := before3.planRoles }

/-- **r3**: the brief's form holds, the closing form (`StartsKept`) does not, and the version keeps `HeadsKept`. -/
theorem r3 :
    Inv before3 ∧ HeadsKept before3 ∧ HeadsRecorded before3 ∧ (∀ u ∈ before3.tasks, Shape u) ∧
      NeedsStartedImpl before3 ∧ ¬ StartsKept before3 ∧
      (∃ Q R, EngineWrite before3 after3 Q R) ∧ Contract after3 ∧ NoHolds after3 ∧ Occupants after3 ∧
      HeadsKept after3 := by
  refine ⟨by heads_inv_dec rank3, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ?_, ?_, by decide +kernel, by decide +kernel, by decide +kernel⟩
  · exact ⟨_, _, EngineWrite.replan before3 tasks3 before3.rows before3.planRoles (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (fun _ h => h)
      (by decide +kernel)⟩
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rank3, ?_⟩, ?_⟩ <;> decide +kernel

/-! ## r2: the move to done where an unstarted task stands, then the start of a task that needs it -/

def unstartedU : Task := { doneU with state := TaskRunning, passedHead := "" }

def unstartedT : Task :=
  { (default : Task) with id := "t", line := [testStep], «at» := 0, state := TaskRunning, needs := ["u"] }

def before2 : State := { before1 with tasks := [unstartedU, unstartedW, unstartedT], evidence := [] }

/-- `u` moved to done where it stands, its passed head `u1` written (it implements nothing). -/
def movedU : Task := { unstartedU with state := TaskDone, passedHead := "u1" }

def mid2 : State := { moveWrite before2 0 movedU false with runningAgents := before2.runningAgents }

def after2 : State := joinStart mid2 2

/-- **r2**: the old move of `u` to done where it stands breaks `StartsKept`, and the start of `t` after it reaches the
unstarted `w`; `EngineWrite.engineMove`'s premise `isDone t = true → ¬ Unstarted (taskAt s i)` refuses the move. -/
theorem r2 :
    Inv before2 ∧ HeadsKept before2 ∧ HeadsRecorded before2 ∧ StartsKept before2 ∧
      ¬ (isDone movedU = true → ¬ Unstarted (taskAt before2 0)) ∧ Contract mid2 ∧ NoHolds mid2 ∧ Occupants mid2 ∧
      HeadsKept mid2 ∧ ¬ StartsKept mid2 ∧
      (∃ Q R, EngineWrite mid2 after2 Q R) ∧ Contract after2 ∧ ¬ StartsKept after2 ∧ HeadsKept after2 := by
  refine ⟨by heads_inv_dec rankR, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_, ?_, by decide +kernel,
    by decide +kernel⟩
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rankR, ?_⟩, ?_⟩ <;> decide +kernel
  · exact ⟨_, _, EngineWrite.readyJoin mid2 2 (by decide +kernel) (by decide +kernel)⟩
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rankR, ?_⟩, ?_⟩ <;> decide +kernel

/-! ## r4: the engine's move starts an unstarted task whose need has not started -/

/-- `t4` implements nothing, needs `w`, and has not started. -/
def unstartedT4 : Task :=
  { (default : Task) with id := "t", line := [stepZ], «at» := 0, state := TaskRunning, needs := ["w"] }

def before4 : State := { before1 with tasks := [unstartedW, unstartedT4], evidence := [] }

/-- `t4` moved one place on from place 0 to its first step, running. -/
def startedT4 : Task := { unstartedT4 with «at» := 1 }

def after4 : State := { moveWrite before4 1 startedT4 false with runningAgents := before4.runningAgents }

def rank4 (x : String) : Nat := if x = "t" then 1 else 0

/-- **r4**: the old move that starts `t4` while its need `w` has not started breaks `StartsKept`;
`EngineWrite.engineMove`'s premise (`startReady`'s `needsDone`, `workflow/tasks.go:16-24`) refuses it. -/
theorem r4 :
    Inv before4 ∧ HeadsKept before4 ∧ HeadsRecorded before4 ∧ StartsKept before4 ∧
      ¬ (Unstarted (taskAt before4 1) → ¬ Unstarted startedT4 →
        ∀ n ∈ (taskAt before4 1).needs, ∃ u ∈ before4.tasks, u.id = n ∧ NeedDone before4 u) ∧
      Contract after4 ∧ NoHolds after4 ∧ Occupants after4 ∧ ¬ StartsKept after4 ∧ HeadsKept after4 := by
  refine ⟨by heads_inv_dec rank4, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rank4, ?_⟩, ?_⟩ <;> decide +kernel

/-! ## The end of a change: the old close's move, a plan with no merging task, the old version -/

def implStepC (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }
def testStepC (claim : String) : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim, attests := true }
def mergeStep : LineStep :=
  { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }

/-- `a` implements and passed at `a1`. -/
def passedAC : Task :=
  { (default : Task) with
    id := "a", line := [implStepC "LEG-7/impl"], «at» := 1, state := TaskPassed, passedHead := "a1",
    joinedHead := "a1" }

/-- `t` tests, needs `a`, implements nothing, and has not started. -/
def unstartedTC : Task :=
  { (default : Task) with
    id := "t", line := [testStepC "LEG-7/tester"], «at» := 0, state := TaskRunning, needs := ["a"] }

/-- `b` implements and has not started. -/
def unstartedB : Task :=
  { (default : Task) with id := "b", line := [implStepC "LEG-7/impl2"], «at» := 0, state := TaskRunning }

/-- `m` merges the change and is verifying at its merge, its passed head `m1`. -/
def verifyingM : Task :=
  { (default : Task) with
    id := "m", line := [mergeStep], «at» := 1, state := TaskVerifying, passedHead := "m1", joinedHead := "m1" }

def beforeE : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [passedAC, unstartedTC, unstartedB, verifyingM], runningAgentsKnown := true }

def rankE (x : String) : Nat := if x = "t" then 1 else 0

/-- The end of every task where the next change ends: `m` verifying, the others done, `t` and `b` at `""`. -/
def endedTasks : List Task :=
  [{ passedAC with state := TaskDone, wait := "" }, { unstartedTC with state := TaskDone, wait := "" },
   { unstartedB with state := TaskDone, wait := "" }, { verifyingM with state := TaskVerifying, wait := "" }]

def ended : State := { beforeE with tasks := endedTasks, outOfWorkflow := false || beforeE.outOfWorkflow }

/-- The old close's move of the verifying merge task to done where it stands. -/
def doneM : Task := { verifyingM with state := TaskDone, wait := "" }

def merged : State := { moveWrite ended 3 doneM false with runningAgents := ended.runningAgents }

def afterMerged : State := (step merged (NewSettle 300)).1

/-- **endedRerun_route**: the end of a change leaves it ended; the old close's move of `m` to done would leave no task
verifying in the workflow, and the settle's rerun (`rerunsDone`) rejoins `t`: neither `HeadsKept` (`b` done at `""`) nor
ended. `EngineWrite.engineMove` refuses the move (`isDone` of the task it would move). -/
theorem endedRerun_route :
    Inv beforeE ∧ HeadsKept beforeE ∧ StartsKept beforeE ∧ HeadsRecorded beforeE ∧
      (∃ Q R, EngineWrite beforeE ended Q R) ∧ Contract ended ∧ NoHolds ended ∧ Occupants ended ∧
      EndedState ended ∧ ¬ HeadsKept ended ∧
      isDone (taskAt ended 3) = true ∧ Contract merged ∧ NoHolds merged ∧ Occupants merged ∧
      merged.outOfWorkflow = false ∧ (∀ u ∈ merged.tasks, u.state ≠ TaskVerifying) ∧
      rerunsDone merged (merged.tasks.getD 1 default) = true ∧
      (afterMerged.tasks.getD 1 default).state = TaskRunning ∧ (afterMerged.tasks.getD 2 default).passedHead = "" ∧
      ¬ HeadsKept afterMerged ∧ ¬ EndedState afterMerged ∧ HeadsRecorded afterMerged := by
  refine ⟨by heads_inv_dec rankE, by decide +kernel, by decide +kernel, by decide +kernel, ?_, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  · exact ⟨_, _, EngineWrite.endTasks beforeE endedTasks false (by decide +kernel) (by decide +kernel)
      (by decide +kernel)⟩
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rankE, ?_⟩, ?_⟩ <;> decide +kernel
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rankE, ?_⟩, ?_⟩ <;> decide +kernel

def beforeN : State := { beforeE with tasks := [passedAC, unstartedTC, unstartedB] }

def endedTasksN : List Task :=
  [{ passedAC with state := TaskDone, wait := "" }, { unstartedTC with state := TaskDone, wait := "" },
   { unstartedB with state := TaskDone, wait := "" }]

def endedN : State := { beforeN with tasks := endedTasksN, outOfWorkflow := false || beforeN.outOfWorkflow }

def afterN : State := (step endedN (NewSettle 300)).1

/-- **endChangeNoMerge_route**: the end of a change whose plan has no merging task (which `OneMerge` admits) meets the
old premises of `EngineWrite.endTasks`, and leaves every task done in the workflow with none verifying; the settle's
rerun rejoins `t`, out of `HeadsKept`. `endTasks`' last premise (the run a next change ends holds its merging task)
refuses it. -/
theorem endChangeNoMerge_route :
    Inv beforeN ∧ HeadsKept beforeN ∧ StartsKept beforeN ∧ HeadsRecorded beforeN ∧
      (∀ u ∈ beforeN.tasks, merges u = false) ∧ endedTasksN.length = beforeN.tasks.length ∧
      (∀ k < beforeN.tasks.length, endedTasksN.getD k default =
        { taskAt beforeN k with
          state := (if false = false ∧ merges (taskAt beforeN k) = true then TaskVerifying else TaskDone),
          wait := "" }) ∧
      ¬ (false = false → ∃ t ∈ beforeN.tasks, merges t = true) ∧
      Contract endedN ∧ NoHolds endedN ∧ Occupants endedN ∧
      (∀ u ∈ endedN.tasks, isDone u = true ∧ u.wait = "") ∧ endedN.outOfWorkflow = false ∧
      (∀ u ∈ endedN.tasks, u.state ≠ TaskVerifying) ∧ rerunsDone endedN (endedN.tasks.getD 1 default) = true ∧
      (afterN.tasks.getD 1 default).state = TaskRunning ∧ (afterN.tasks.getD 2 default).passedHead = "" ∧
      ¬ HeadsKept afterN ∧ HeadsRecorded afterN := by
  refine ⟨by heads_inv_dec rankE, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, ?_, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankE, ?_⟩, ?_⟩ <;> decide +kernel

/-- `w` tests, needs `b` (done at `""`), and has not started: the version's added task. -/
def addedW : Task :=
  { (default : Task) with
    id := "w", line := [testStepC "LEG-7/tester2"], «at» := 0, state := TaskRunning, needs := ["b"] }

def versionTasks : List Task := endedTasks ++ [addedW]

def afterVersion : State := { ended with tasks := versionTasks, rows := ended.rows, planRoles := ended.planRoles }

def joined : State := joinStart afterVersion 4

def rankW (x : String) : Nat := if x = "t" ∨ x = "w" then 1 else 0

/-- The version that adds `w` over `ended`, as `VersionRules` reads it (the plan in force is version 1). -/
def v2 : VersionRules.Version := { number := 2, tasks := versionTasks }

/-- `ended` as a child of another root whose tree runs nothing: where Go keeps the version's request for the judge
(`RequestInPlace` false, `workflow/merge_read.go:267-276`; `VersionKeptPlace`). -/
def keptChild : State := { ended with issue := "LEG-8", treeWaits := true }

/-- The state the kept request leaves: the version written, nothing started. -/
def keptState : State := { keptChild with tasks := VersionRules.written keptChild v2 }

/-- **keptRequest_stalls**: where the issue does not start its change in place (`VersionKeptPlace`: a child whose tree
runs nothing), the version that adds `w` is written and its request kept for the judge (`VersionRules.take` answers
`.kept`; `EngineWrite.versionKept`), nothing started. The task it adds waits at no act with every need done, so the
engine would start it (`ReadyAt`) — and that start leaves a join that never answers (`joinInputs`: `b`, done at `""`,
is no carried need marked unmerged, since only the change marks them). The copy refuses that start while the issue
stands in verifying (`EngineWrite.readyJoin`'s and `engineMove`'s premise), and the judge's change at the controller's
next tick starts it instead (`keptChange_moves`, `EngineWrite.keptChange`; Main's classification of 2026-12-19,
`ClassifyKeptChild`, over LEGION 2026-12-19 09:17:15Z). -/
theorem keptRequest_stalls :
    Inv keptChild ∧ keptChild.outOfWorkflow = false ∧ keptChild.lingers = false ∧
      VersionRules.take { s := keptChild, inForce := 1, inPlace := false } v2 = .kept keptState ∧
      VersionKeptPlace keptChild ∧ VersionRules.verifying keptChild = true ∧ Inv keptState ∧
      ReadyAt keptState 4 ∧ ¬ HeadsKept keptState ∧
      (joinInputs (joinStart keptState 4).tasks ((joinStart keptState 4).tasks.getD 4 default)).2 = false := by
  refine ⟨by heads_inv_dec rankW, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by heads_inv_dec rankW, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- **The judge's change starts the kept request's task** (`EngineWrite.keptChange`, `startChangeIfDue`,
`workflow/next_change.go:737-777`): it carries the plan into the next generation, marking `b` carried unmerged, so the
added task's join reads nothing of it and answers at once, and the state keeps `HeadsKept`. -/
theorem keptChange_moves :
    (VersionRules.openChange keptState keptState.tasks).generation = keptChild.generation + 1 ∧
      ((VersionRules.openChange keptState keptState.tasks).tasks.getD 2 default).endedUnmerged = true ∧
      HeadsKept (VersionRules.openChange keptState keptState.tasks) ∧
      ReadyAt (VersionRules.openChange keptState keptState.tasks) 4 ∧
      joinInputs (joinStart (VersionRules.openChange keptState keptState.tasks) 4).tasks
        ((joinStart (VersionRules.openChange keptState keptState.tasks) 4).tasks.getD 4 default) = ([], true) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

end HeadsRoutes
end Witnesses
end Workflow

/-- info: 'Workflow.Witnesses.HeadsRoutes.r1' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.r1
/-- info: 'Workflow.Witnesses.HeadsRoutes.r2' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.r2
/-- info: 'Workflow.Witnesses.HeadsRoutes.r3' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.r3
/-- info: 'Workflow.Witnesses.HeadsRoutes.r4' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.r4
/--
info: 'Workflow.Witnesses.HeadsRoutes.endedRerun_route' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.endedRerun_route
/--
info: 'Workflow.Witnesses.HeadsRoutes.endChangeNoMerge_route' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.endChangeNoMerge_route
/--
info: 'Workflow.Witnesses.HeadsRoutes.keptRequest_stalls' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.keptRequest_stalls
/--
info: 'Workflow.Witnesses.HeadsRoutes.keptChange_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Workflow.Witnesses.HeadsRoutes.keptChange_moves
