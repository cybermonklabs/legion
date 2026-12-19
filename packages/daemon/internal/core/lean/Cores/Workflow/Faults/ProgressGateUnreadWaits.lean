import Cores.Workflow.ProgressStated

/-!
# ProgressGateUnreadWaits: row 5 (a task at its merge's gate with no run) as a plant of the whole step

INFRA-6532 R12, row 5 of the model-coverage report, its second plant (the draft's section 5): before LEGION's decision
of 2026-12-17 08:05Z the settle's last pass returned a task it cannot read only where it passed (`passedUnreadPass`,
`Faults/GateUnreadWaits.lean:26-41`, the copy at 258c61b6). A task that merges, waiting for attestation at its merge's
gate, its own pull request not merged, with no run in the current generation, keeps the gate shut (no read of its head
stands), its read is never asked (`queueAttestationRead` finds no run), and the pass does not return it: it waited at
the gate forever.

The plant undoes that decision alone, in the whole step. `returnLackingWith returns rejoins` is the settle's last pass
`returnLacking` (`Step.lean:1095-1106`) over its return case and its rejoin case, and `stepPass pass` is the copy's
`step` with the settle's last pass a parameter; over the copy's cases (`returnsLacking`, `rejoinsUnread`) they are the
copy's step (`stepPass_copy`, by `rfl`; `returnLacking` is called only in `settle`, `Step.lean:1111`). The plant
`stepWith` is the copy's step whose return case takes a task that cannot be read only where it passed
(`returnsPassedUnread`); every other case of the pass is kept.

The fact, on `Witnesses/UnreadReturn.lean`'s `gateNoRun` before its re-admission (copied here with the running steps
known): `a` done at `head-a`; `m` implements, needs `a`, merges, waits for attestation at its merge's gate at place 1,
its implementer's row completed, its pull request open at `h`, no read of `h`, its run at place 1 standing, so its read
is due (M4, `before_read`). The fact's one act is the engine's re-admission of the orphan into the next generation,
which carries the plan and no run (`EngineWrite.readmitCarried`); then its close.

- `refutes : ¬ FactKeepsProgress stepWith`: the fact leaves `m` open with no next move (`stuck`): waiting at the gate,
  no run, so no read can be asked, and every other task done.
- `refutes_excluded : ¬ FactKeepsProgressExcluded stepWith`: the registered guarantee, the close's stated exclusions
  carried (`ProgressStated.lean`), fails on the same fact from `before`, which also keeps `KeptAll` (`before_keptAll`),
  under the fact's loads (`acts_loads`): its result holds none of the exclusions (`planted_excluded`).
- `control`: the copy's `step` on the same fact returns `m` to its implementation step, its start owed (M1).
-/

namespace Workflow.Faults.ProgressGateUnreadWaits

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

/-- The return case before LEGION's decision of 2026-12-17 08:05Z: the copy's `returnsLacking` (`Step.lean:1050-1053`),
whose case of a task that implements and cannot be read takes it only where it passed (`t.state == TaskPassed`), not
waiting at its merge's gate, the case that decision added. -/
def returnsPassedUnread (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    (readLacksInput s t || implements t && unreadable s t && t.state == TaskPassed ||
      implements t && pullMovedAfterPass t)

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

/-- The planted step: the copy's step whose last pass returns a task that cannot be read only where it passed. -/
def stepWith : State → Event → State × List Effect := stepPass (returnLackingWith returnsPassedUnread rejoinsUnread)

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

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: done at `head-a`. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- `m`: merges, needs `a`, waits for attestation at the merge's gate, its pull request open at `h`, no read of `h`. -/
def mTask : Task :=
  { (default : Task) with
    id := "m", «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"], passedHead := "h",
    joinedHead := "h", pullState := PullRequestOpen, pullHead := "h", line := [implStep, mergeStep] }

/-- `m`'s implementer's run at place 1, the run its read names. -/
def mRun : Run :=
  { (default : Run) with task := "m", place := 1, role := Implementer, claim := "impl-m", entry := 1, given := true }

/-- Before the fact: `m` at the gate, its implementer's row completed, its run standing in generation 0. -/
def before : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, tasks := [aTask, mTask],
    rows := [{ (default : Row) with task := "m", place := 1, role := Implementer, completed := 1 }], runs := [mRun] }

/-- The re-admission into generation 1: the plan carried, no run (`Witnesses/UnreadReturn.lean`'s `gateNoRun`). -/
def readmitted : State := { before with generation := 1, runs := [] }

/-- The re-admission is the engine's carried re-admission of an orphan (`EngineWrite.readmitCarried`): nothing lingers,
the generation is new, each task stands as it stood, the rows are carried, the old generation has no open run or owe
to carry (`carriedRuns`, `carriedOwes`), and the record is the old one in the new generation with no run, no told mark
and no merger owed. -/
theorem readmit_write : EngineWrite before readmitted (handOffs readmitted) [] :=
  .readmitCarried before readmitted [] (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by unfold RowsCarried; decide +kernel) (by unfold OpenRunsRemapped; decide +kernel) (by decide +kernel) rfl
    (by decide)

def acts : List Act := [.write readmitted]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 []

/-- The plan's needs: `a` below `m`. -/
def rank (id : String) : Nat := if id == "m" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

/-- `before` has no evidence and no passed task, so it keeps `Kept`. -/
theorem before_kept : Progress.Kept before :=
  Progress.kept_empty rfl (by unfold Progress.PassedNoMerge; decide +kernel)

/-- `before` keeps every invariant of the evidence and the plan (`KeptAll`), decided. -/
theorem before_keptAll : Progress.KeptAll before :=
  ⟨before_kept, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- Before the fact `m` has a next move: its read is due (M4). -/
theorem before_read (reaches : Notice → Prop) : NextMove reaches before (before.tasks.getD 1 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- The fact meets its contract for a step whose effects on these states carry ids above 0: the re-admission is a write
of the engine that hands no start (`m` waits for attestation), and leaves the loader's contract, no hold and the
running steps as they were. -/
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

/-- With the plant, `m` is open and has no next move, whatever notices reach: it waits for attestation, so it is
neither idle nor waiting for its agent or a join; no run of it stands in the generation, so no read is due; `a` is done
and no task attests. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ planted.tasks.getD 1 default ∈ planted.tasks ∧
      Finished (planted.tasks.getD 1 default) = false ∧
      (planted.tasks.getD 1 default).id = "m" ∧ (planted.tasks.getD 1 default).wait = WaitAttestation ∧
      ¬ NextMove reaches planted (planted.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Row 5's second rule refutes progress: one fact from a state that keeps the invariant leaves `m` with no next
move. -/
theorem refutes : ¬ FactKeepsProgress stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_of before_inv (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) hout hm hf hn

/-- The planted result holds none of the close's exclusions (`Close.Excluded`): its stall is none of the configurations
the guarantee leaves out. -/
theorem planted_excluded : Close.Excluded planted := by
  constructor <;> first | decide +kernel | exact not_finishedAttesterUncovered (by decide +kernel)

/-- Row 5's second rule refutes the registered guarantee, the close's stated exclusions carried
(`FactKeepsProgressExcluded`, `ProgressStated.lean`): the same fact from `before`, which keeps `KeptAll`, under its
loads, whose result is not excluded. -/
theorem refutes_excluded : ¬ FactKeepsProgressExcluded stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_excluded_of before_inv before_keptAll (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) acts_loads
    ⟨planted_excluded.mergeAtClosedPull, planted_excluded.finishedAttesterUncovered, planted_excluded.workNotStanding⟩
    hout hm hf hn

/-- The control: the copy's step meets the same fact's contract, and returns `m` to its implementation step, running
and waiting for nothing, its count of returns raised and its start owed (M1). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 100 [] before [] acts ∧ (copied.tasks.getD 1 default).id = "m" ∧
      (copied.tasks.getD 1 default).pass = 1 ∧ NextMove reaches copied (copied.tasks.getD 1 default) :=
  ⟨acts_ok step (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    by decide +kernel, by decide +kernel, .owed (by decide +kernel) (by decide +kernel)⟩

/-- info: 'Workflow.Faults.ProgressGateUnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressGateUnreadWaits.refutes_excluded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_excluded
/-- info: 'Workflow.Faults.ProgressGateUnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressGateUnreadWaits
