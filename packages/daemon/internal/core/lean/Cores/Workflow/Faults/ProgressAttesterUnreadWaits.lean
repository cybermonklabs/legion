import Cores.Workflow.ProgressStated

/-!
# ProgressAttesterUnreadWaits: row 5 (a passed attester with no run) as a plant of the whole step

INFRA-6532 R12, row 5 of the model-coverage report, its third plant (the draft's section 5): before LEGION's decision of
2026-12-17 08:05Z the settle's last pass did not rejoin a passed task it cannot read (`returnsOnlyPass`,
`Faults/AttesterUnreadWaits.lean:25-34`, only returned tasks). A passed task that implements nothing (an attester), with
no run in the current generation, has no implementation step to return to, its read is never asked
(`queueAttestationRead` finds no run), and it is not done (no read of its own head stands): it waited forever.

The plant undoes that decision alone, in the whole step. `returnLackingWith returns rejoins` is the settle's last pass
`returnLacking` (`Step.lean:1095-1106`) over its return case and its rejoin case, and `stepPass pass` is the copy's
`step` with the settle's last pass a parameter; over the copy's cases (`returnsLacking`, `rejoinsUnread`) they are the
copy's step (`stepPass_copy`, by `rfl`; `returnLacking` is called only in `settle`, `Step.lean:1111`). The plant
`stepWith` is the copy's step whose rejoin case takes a task that cannot be read only where it has not passed
(`rejoinsReadable`: the merge task at its gate, LEGION 2026-12-18 08:34Z, stays); every other case of the pass is kept.

The fact, on `Witnesses/UnreadReturn.lean`'s `attesterNoRun` before its re-admission (copied here with the running steps
known): `a` done at `head-a`; `t` implements nothing, attests at its one place, needs `a`, passed at `head-t` with no read
of `head-t`, its tester's run at place 1 standing, so its read is due (M4, `before_read`). The fact's one act is the
engine's re-admission of the orphan into the next generation, which carries the plan and no run
(`EngineWrite.readmitCarried`); then its close.

- `refutes : ¬ FactKeepsProgress stepWith`: the fact leaves `t` open with no next move (`stuck`): passed, no run, so no
  read can be asked, nothing it waits for.
- `refutes_excluded : ¬ FactKeepsProgressExcluded stepWith`: the registered guarantee, the close's stated exclusions
  carried (`ProgressStated.lean`), fails on the same fact from `before`, which also keeps `KeptAll` (`before_keptAll`:
  its one pass records a read head), under the fact's loads (`acts_loads`): its result holds none of the exclusions
  (`planted_excluded`). `t` carries its test's pass of `a` (`tPass`); without it
  the settle's pass, which the plant shares with the copy, rejoins `t` for its stale evidence (`ownEvidenceStale`,
  `Step.lean:505-509`), and nothing stalls.
- `control`: the copy's `step` on the same fact rejoins `t`: running at its attesting place, waiting for its join (M5).
-/

namespace Workflow.Faults.ProgressAttesterUnreadWaits

open Workflow Workflow.Progress

/-! ## The plant -/

/-- `returnLacking` (`Step.lean:1095-1106`) over its return case `returns` and its rejoin case `rejoins`. -/
def returnLackingWith (returns rejoins : State → Task → Bool) (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returns s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoins s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

/-- Over the copy's cases, `returnLackingWith` is the copy's last pass. -/
theorem returnLackingWith_copy : returnLackingWith returnsLacking rejoinsUnread = returnLacking := rfl

/-- The rejoin case before LEGION's decision of 2026-12-17 08:05Z: the copy's `rejoinsUnread` (`Step.lean:1067-1070`),
whose case of a task that cannot be read takes it only where it has not passed (`t.state != TaskPassed`), the case
that decision added. -/
def rejoinsReadable (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && (unreadable s t && t.state != TaskPassed || pullMovedAfterPass t || gateReadLacksHead s t)

/-- `settle` (`Step.lean:1109-1112`) with its last pass `pass`. -/
def settlePass (pass : Stepping → Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := pass (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))
  (st.s, st.effects)

/-- `step` (`Step.lean:1120-1131`) over `settlePass pass`. -/
def stepPass (pass : Stepping → Stepping) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settlePass pass s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else (s, [])

/-- Over the copy's cases, `stepPass` is the copy's step: it differs from it in the last pass's cases alone. -/
theorem stepPass_copy : stepPass (returnLackingWith returnsLacking rejoinsUnread) = step := by
  funext s e
  rfl

/-- The planted step: the copy's step whose last pass does not rejoin a passed task that cannot be read. -/
def stepWith : State → Event → State × List Effect := stepPass (returnLackingWith returnsLacking rejoinsReadable)

/-! ## Reading `Inv` -/

instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Decides a part of `Inv` of a concrete state: unfolds the parts that carry no `Decidable` instance. -/
local macro "inv_decide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  try unfold RowsCarried
  try unfold OpenRunsRemapped
  repeat' apply And.intro
  all_goals decide +kernel))

/-- A fact's close leaves an issue that wants agents with an open task that has no next move: `FactKeepsProgress`
fails for the step. -/
theorem refute_of {stepFn : State → Event → State × List Effect} {s : State} {acts : List Act} {at_ : Core.Time}
    {mid : List Act} (hI : Inv s) (hA : FactActs stepFn at_ mid s [] acts)
    (hout : (factOf stepFn s acts at_ mid).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid) t) : ¬ FactKeepsProgress stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid hI hA (fun _ _ _ => trivial)).2 hout t ⟨hm, hf⟩)

/-! ## The close's exclusions (`Close.Excluded`, `ProgressClose.lean`), read on a concrete state -/

instance (s : State) (t : Task) : Decidable (Close.MergeAtClosedPull s t) := by
  unfold Close.MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (Close.NoMergeAtClosedPull s) := by unfold Close.NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-- The finding that quantifies over any task reads only a task of the state (`OpenAttesting` names one), so it is
decided over the state's tasks. -/
instance (s : State) : Decidable (Close.HeadsRecorded s) :=
  decidable_of_iff (∀ t ∈ s.tasks, Close.OpenAttesting s t → ∀ u ∈ s.tasks,
      (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ stepsPassed u = true ∨ u.id ∈ attesterInputs s t ∧
        (stepsPassed u = true ∨ u.id = t.id)) → u.passedHead ≠ "")
    ⟨fun h t ho => h t ho.1 ho, fun h t _ ho => h t ho⟩

/-- `FinishedAttesterUncovered` reads a reach (`AttestReach`) that is not decided; it fails where no finished attester
other than an open attesting task leaves its inputs uncovered, whatever it reaches. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, Close.OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ Close.FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-- A fact's close leaves a result that holds none of the close's stated exclusions, in an issue that wants agents,
with an open task that has no next move: the guarantee with the stated exclusions carried fails for the step. -/
theorem refute_excluded_of {stepFn : State → Event → State × List Effect} {s : State} {acts : List Act}
    {at_ : Core.Time} {mid : List Act} (hI : Inv s) (hK : Progress.KeptAll s) (hA : FactActs stepFn at_ mid s [] acts)
    (hL : Progress.FactLoads stepFn s acts at_ mid) (hX : Close.StatedExcluded (factOf stepFn s acts at_ mid))
    (hout : (factOf stepFn s acts at_ mid).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid) t) : ¬ FactKeepsProgressExcluded stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid hI hK hA hL).2 hX (fun _ _ _ => trivial) hout t ⟨hm, hf⟩)

/-! ## The fact -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

/-- A testing step that attests its task's inputs. -/
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "tester", attests := true }

/-- `a`: done at `head-a`. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- `t`: implements nothing, attests at its one place, needs `a`, passed at `head-t` with its join's input `a@head-a`
and no read of `head-t`. -/
def tTask : Task :=
  { (default : Task) with
    id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "head-t",
    joinedHead := "head-t", joinedInputs := [{ key := "a", head := "head-a" }] }

/-- `t`'s tester's run at place 1, the run its read names. -/
def tRun : Run :=
  { (default : Run) with task := "t", place := 1, role := Tester, claim := "tester-t", entry := 1, given := true }

/-- What `t`'s test kept when it passed: a pass of `a` at `head-a`, read at `head-t` (`attestationsKept`), so `t`'s
own attestation covers its input. Without it `t`'s own evidence for `a` is stale (`ownEvidenceStale`): the settle's
pass (`settlePass`, `Step.lean:505-509`), which the plant keeps as the copy has it, rejoins `t` before the planted last
pass runs, and the fact leaves `t` waiting for its join, the next move M5. -/
def tPass : Attestation :=
  { task := "a", attester := "t", position := 1, entry := 1, attempt := 0, sourceHead := "head-a",
    readHead := "head-t", verdict := VerdictPass, report := "rec-t" }

/-- Before the fact: `t` passed, its test's pass of `a` kept, no read of `head-t`, its run standing in generation 0. -/
def before : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, tasks := [aTask, tTask], runs := [tRun], evidence := [tPass] }

/-- The re-admission into generation 1: the plan carried, no run (`Witnesses/UnreadReturn.lean`'s `attesterNoRun`). -/
def readmitted : State := { before with generation := 1, runs := [] }

/-- The re-admission is the engine's carried re-admission of an orphan (`EngineWrite.readmitCarried`): nothing lingers,
the generation is new, each task stands as it stood, its evidence and the rows are carried, the old generation has no
open run or owe to carry (`carriedRuns`, `carriedOwes`), and the record is the old one in the new generation with no
run, no told mark and no merger owed. -/
theorem readmit_write : EngineWrite before readmitted (handOffs readmitted) [] :=
  .readmitCarried before readmitted [] (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by unfold RowsCarried; decide +kernel) (by unfold OpenRunsRemapped; decide +kernel) (by decide +kernel) rfl
    (by decide)

def acts : List Act := [.write readmitted]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 []

/-- The plan's needs: `a` below `t`. -/
def rank (id : String) : Nat := if id == "t" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

/-- `before` keeps `Kept`: its one pass, `tPass`, records the read head `head-t` (`PassReadHead`), and its one passed
task, `t`, does not merge (`PassedNoMerge`). -/
theorem before_kept : Progress.Kept before :=
  ⟨by unfold Progress.PassReadHead; decide +kernel, by unfold Progress.PassedNoMerge; decide +kernel⟩

/-- `before` keeps every invariant of the evidence and the plan (`KeptAll`), decided. -/
theorem before_keptAll : Progress.KeptAll before :=
  ⟨before_kept, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- Before the fact `t` has a next move: its read is due (M4). -/
theorem before_read (reaches : Notice → Prop) : NextMove reaches before (before.tasks.getD 1 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- The fact meets its contract for a step whose effects on these states carry ids above 0: the re-admission is a write
of the engine that hands no start (no task runs at a step), and leaves the loader's contract, no hold and the running
steps as they were. -/
theorem acts_ok (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn readmitted (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn readmitted (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn readmitted (NewSettle 100)).1.generation)).2) :
    FactActs stepFn 100 [] before [] acts := by
  refine ⟨trivial, handOffs readmitted, [], readmit_write,
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, h1, ?_, h2⟩ <;> inv_decide

/-- The fact meets `FactActsN` (`FactActs` with the loader's frame after its write; no report). -/
theorem acts_okN (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn readmitted (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn readmitted (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn readmitted (NewSettle 100)).1.generation)).2) :
    FactActsN stepFn 100 [] before [] acts := by
  refine ⟨trivial, handOffs readmitted, [], readmit_write,
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, ?_, h1, ?_, h2⟩ <;> inv_decide

/-- The fact's loads (`FactLoads`) with the plant: its acts as `FactActsN` admits them, its write narrowed
(`Progress.WriteNarrowed`: no end of every task) with the rows sorted, no act inside its close, and its result's lines
of the shape. -/
theorem acts_loads : Progress.FactLoads stepWith before acts 100 [] :=
  ⟨acts_okN stepWith (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    ⟨Progress.writeNarrowed_of (by decide +kernel), by decide +kernel, trivial⟩, trivial, by decide +kernel⟩

/-- With the plant, `t` is open and has no next move, whatever notices reach: passed, so neither idle nor waiting for
its agent or a join; no run of it stands in the generation, so no read is due; `a` is done and no other task attests. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ planted.tasks.getD 1 default ∈ planted.tasks ∧
      Finished (planted.tasks.getD 1 default) = false ∧
      (planted.tasks.getD 1 default).id = "t" ∧ (planted.tasks.getD 1 default).state = TaskPassed ∧
      ¬ NextMove reaches planted (planted.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Row 5's third rule refutes progress: one fact from a state that keeps the invariant leaves `t` with no next move. -/
theorem refutes : ¬ FactKeepsProgress stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_of before_inv (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) hout hm hf hn

/-- The planted result holds none of the close's exclusions (`Close.Excluded`): its stall is none of the configurations
the guarantee leaves out (`t`'s own attestation covers `a`, `tPass`). -/
theorem planted_excluded : Close.Excluded planted := by
  constructor <;> first | decide +kernel | exact not_finishedAttesterUncovered (by decide +kernel)

/-- Row 5's third rule refutes the registered guarantee, the close's stated exclusions carried
(`FactKeepsProgressExcluded`, `ProgressStated.lean`): the same fact from `before`, which keeps `KeptAll`, under its
loads, whose result is not excluded. -/
theorem refutes_excluded : ¬ FactKeepsProgressExcluded stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_excluded_of before_inv before_keptAll (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) acts_loads
    ⟨planted_excluded.mergeAtClosedPull, planted_excluded.finishedAttesterUncovered, planted_excluded.workNotStanding⟩
    hout hm hf hn

/-- The control: the copy's step meets the same fact's contract, and rejoins `t`: running at its attesting place,
waiting for the join of its next attempt (M5). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 100 [] before [] acts ∧ (copied.tasks.getD 1 default).id = "t" ∧
      (copied.tasks.getD 1 default).joinAttempt = 1 ∧ NextMove reaches copied (copied.tasks.getD 1 default) :=
  ⟨acts_ok step (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    by decide +kernel, by decide +kernel, .join (by decide +kernel) (by decide +kernel)⟩

/--
info: 'Workflow.Faults.ProgressAttesterUnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressAttesterUnreadWaits.refutes_excluded' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms refutes_excluded
/--
info: 'Workflow.Faults.ProgressAttesterUnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressAttesterUnreadWaits
