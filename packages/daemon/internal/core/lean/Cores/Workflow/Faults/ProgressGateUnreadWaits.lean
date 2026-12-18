import Cores.Workflow.ProgressFact

/-!
# ProgressGateUnreadWaits: row 5 (a task at its merge's gate with no run) as a plant of the whole step

INFRA-6532 R12, row 5 of the model-coverage report, its second plant (the draft's section 5): before LEGION's decision
of 2026-12-17 08:05Z the settle's last pass returned only a passed task it cannot read (`passedUnreadPass`,
`Faults/GateUnreadWaits.lean:26-41`, the copy at 258c61b6). A task that merges, waiting for attestation at its merge's
gate, its own pull request not merged, with no run in the current generation, keeps the gate shut (no read of its head
stands), its read is never asked (`queueAttestationRead` finds no run), and the pass does not return it: it waited at
the gate forever.

The plant puts that rule back as a whole step: `stepPass pass` is the copy's `step` with the settle's last pass a
parameter; over the copy's pass `returnLacking` it is the copy's step (`stepPass_copy`, by `rfl`; `returnLacking` is
called only in `settle`, `Step.lean:928`), and the plant `stepWith` is `stepPass passedUnreadPass`.

The fact, on `Witnesses/UnreadReturn.lean`'s `gateNoRun` before its re-admission (copied here with the running steps
known): `a` done at `head-a`; `m` implements, needs `a`, merges, waits for attestation at its merge's gate at place 1,
its implementer's row completed, its pull request open at `h`, no read of `h`, its run at place 1 standing, so its read
is due (M4, `before_read`). The fact's one act is the engine's re-admission into the next generation, which carries the
plan and no run (`EngineWrite.readmit`); then its close.

- `refutes : ¬ FactKeepsProgress stepWith`: the fact leaves `m` open with no next move (`stuck`): waiting at the gate,
  no run, so no read can be asked, and every other task done.
- `refutes_excluded : ¬ FactKeepsProgressExcluded stepWith`: the registered guarantee, the close's exclusions carried
  (`ProgressFact.lean`), fails on the same fact: its result holds none of them (`planted_excluded`).
- `control`: the copy's `step` on the same fact returns `m` to its implementation step, its start owed (M1).
-/

namespace Workflow.Faults.ProgressGateUnreadWaits

open Workflow Workflow.Progress

/-! ## The plant -/

/-- The pass's return case at 06:33Z (`Faults/GateUnreadWaits.lean:26-29`): a task whose own head's read lacks an input,
passed or at the merge's gate, or a passed task that implements and that the settle cannot read. -/
def passedUnreadReturns (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMainByOwnPullRequest t &&
    (readLacksInput s t && (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) ||
      implements t && unreadable s t && t.state == TaskPassed)

/-- The settle's last pass at 06:33Z (`Faults/GateUnreadWaits.lean:32-41`): the returns of `passedUnreadReturns`, and
no rejoin. -/
def passedUnreadPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if passedUnreadReturns s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy t u) default
  return st

/-- `settle` (`Step.lean:926-929`) with its last pass `pass`. -/
def settlePass (pass : Stepping → Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := pass (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations st) none)))
  (st.s, st.effects)

/-- `step` (`Step.lean:937-948`) over `settlePass pass`. -/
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

/-- Over the copy's last pass, `stepPass` is the copy's step: it differs from it in that pass alone. -/
theorem stepPass_copy : stepPass returnLacking = step := by
  funext s e
  rfl

/-- The planted step: the copy's step with the settle's last pass `returnLacking` replaced by `passedUnreadPass`. -/
def stepWith : State → Event → State × List Effect := stepPass passedUnreadPass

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
  try unfold Readmitted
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
instance (s : State) (t : Task) : Decidable (Close.OpenAttesting s t) := by unfold Close.OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (Close.InputsHeaded s t) := by unfold Close.InputsHeaded; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) (t : Task) : Decidable (Close.GateOpens s t) := by unfold Close.GateOpens; infer_instance
instance (s : State) : Decidable (Close.FinishOwed s) := by unfold Close.FinishOwed; infer_instance
instance (s : State) : Decidable (Close.StaleJoinUnrejoined s) := by unfold Close.StaleJoinUnrejoined; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance
instance (s : State) : Decidable (Close.ApprovalNotAtHead s) := by unfold Close.ApprovalNotAtHead; infer_instance
instance (s : State) : Decidable (Close.AttestationReleasable s) := by
  unfold Close.AttestationReleasable; infer_instance
instance (s : State) : Decidable (Close.GateUnreadable s) := by unfold Close.GateUnreadable; infer_instance

/-- The findings that quantify over any task read only a task of the state (`OpenAttesting` names one), so each is
decided over the state's tasks. -/
instance (s : State) : Decidable (Close.PullMovedAfterPass s) :=
  decidable_of_iff (∃ t ∈ s.tasks, Close.OpenAttesting s t ∧ ownHeadCovered t = true ∧ t.pullState ≠ "" ∧
      t.pullHead ≠ t.joinedHead)
    ⟨fun ⟨t, _, h⟩ => ⟨t, h⟩, fun ⟨t, h⟩ => ⟨t, h.1.1, h⟩⟩
instance (s : State) : Decidable (Close.OwnAttestationStale s) :=
  decidable_of_iff (∃ t ∈ s.tasks, Close.OpenAttesting s t ∧ attesterCovered s t = false ∧ Close.InputsHeaded s t)
    ⟨fun ⟨t, _, h⟩ => ⟨t, h⟩, fun ⟨t, h⟩ => ⟨t, h.1.1, h⟩⟩
instance (s : State) : Decidable (Close.MissingAttestationHead s) :=
  decidable_of_iff
    (∃ t ∈ s.tasks, Close.OpenAttesting s t ∧ implements t = false ∧ containsAttestationHeads s t = false)
    ⟨fun ⟨t, _, h⟩ => ⟨t, h⟩, fun ⟨t, h⟩ => ⟨t, h.1.1, h⟩⟩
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
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/-- A fact's close leaves a result that holds none of the close's exclusions, in an issue that wants agents, with an
open task that has no next move: the guarantee with the exclusions carried fails for the step. -/
theorem refute_excluded_of {stepFn : State → Event → State × List Effect} {s : State} {acts : List Act}
    {at_ : Core.Time} {mid : List Act} (hI : Inv s) (hA : FactActs stepFn at_ mid s [] acts)
    (hX : Close.Excluded (factOf stepFn s acts at_ mid)) (hout : (factOf stepFn s acts at_ mid).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid) t) : ¬ FactKeepsProgressExcluded stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid hI hA).2 hX (fun _ _ _ => trivial) hout t ⟨hm, hf⟩)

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

def acts : List Act := [.write readmitted]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 []

/-- The plan's needs: `a` below `m`. -/
def rank (id : String) : Nat := if id == "m" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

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
  refine ⟨trivial, handOffs readmitted, [], .readmit before readmitted (by inv_decide),
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, h1, ?_, h2⟩ <;> inv_decide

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
theorem planted_excluded : Close.Excluded planted :=
  ⟨by decide +kernel, by decide +kernel, not_finishedAttesterUncovered (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- Row 5's second rule refutes the registered guarantee, the close's exclusions carried (`FactKeepsProgressExcluded`,
`ProgressFact.lean`): the same fact, whose result is not excluded. -/
theorem refutes_excluded : ¬ FactKeepsProgressExcluded stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_excluded_of before_inv (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) planted_excluded hout hm hf hn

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
