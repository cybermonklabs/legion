import Cores.Workflow.ProgressFact

/-!
# ProgressLackingWaits: row 3 as a plant of the whole step, refuted by one fact

INFRA-6532 R12, row 3 of the model-coverage report (the draft's section 5): before LEGION's decision of 2026-12-16
22:36Z the settle had no return pass, so a passed task whose own head's read lacks an input was neither done nor
returned, and the read of the same head cannot change: it waited forever (`Faults/LackingWaits.lean:20`, `waitsPass`).

The plant puts that rule back as a whole step: `stepPass pass` is the copy's `step` with the settle's last pass a
parameter; over the copy's pass `returnLacking` it is the copy's step (`stepPass_copy`, by `rfl`; `returnLacking` is
called only in `settle`, `Step.lean:928`), and the plant `stepWith` is `stepPass waitsPass`.

The fact, on #9982's fixture (`Witnesses/OwnHeadRead.lean`, copied here with the running steps known, which the loader's
contract asks): `a` done at `head-a`; `c` implements, needs `a`, passed at `head-c`, its pull request open, its run at
place 1 standing and no read of `head-c`, so its read is due (M4, `before_read`). The fact's one act is the engine's
write of that read's answer, which lacks `a` (`EngineWrite.readAnswer`); then its close (`Settle`, `AgentAvailable`).

- `refutes : ¬ FactKeepsProgress stepWith`: from `before`, which keeps `Inv`, the fact meets `FactActs` and leaves `c`
  open with no next move (`stuck`): passed, its head's read standing, nothing it waits for.
- `refutes_excluded : ¬ FactKeepsProgressExcluded stepWith`: the registered guarantee, the close's exclusions carried
  (`ProgressFact.lean`), fails on the same fact: its result holds none of them (`planted_excluded`).
- `control`: the copy's `step` on the same fact returns `c` to its implementation step, running, its start owed (M1).
-/

namespace Workflow.Faults.ProgressLackingWaits

open Workflow Workflow.Progress

/-! ## The plant -/

/-- The settle's last pass before LEGION's decision of 2026-12-16 22:36Z: none (`Faults/LackingWaits.lean:20`). -/
def waitsPass (st : Stepping) : Stepping := st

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

/-- The planted step: the copy's step with the settle's last pass `returnLacking` replaced by `waitsPass`. -/
def stepWith : State → Event → State × List Effect := stepPass waitsPass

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

/-- `a`: done at `head-a`. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- What `c`'s pass carried to `head-c`: its join's input `a@head-a`, which no read of `head-c` found. -/
def carried : List Input := [{ key := "a", head := "head-a" }]

/-- The read of `head-c` that found `a` missing. -/
def lacking : List Input := [{ key := "head:c", head := "head-c" }]

/-- `c`: needs `a`, passed at `head-c`, with the record `inputs`, its pull request open at `head-c`. -/
def cTask (inputs : List Input) : Task :=
  { (default : Task) with
    id := "c", line := [implStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "head-c",
    joinedHead := "head-c", joinedInputs := inputs, pullState := PullRequestOpen, pullHead := "head-c" }

/-- `c`'s implementer's run at place 1, the run its read names. -/
def cRun : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c", entry := 1, given := true }

/-- Before the fact: `c` passed, no read of `head-c`, its run standing. -/
def before : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, tasks := [aTask, cTask carried], runs := [cRun] }

/-- The engine's write of the read's answer, lacking `a`. -/
def answered : State := withTask before 1 { (before.tasks.getD 1 default) with joinedInputs := lacking }

def acts : List Act := [.write answered]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 []

/-- The plan's needs: `a` below `c`. -/
def rank (id : String) : Nat := if id == "c" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

/-- Before the fact `c` has a next move: its read is due (M4). -/
theorem before_read (reaches : Notice → Prop) : NextMove reaches before (before.tasks.getD 1 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- The fact meets its contract for a step whose effects on these states carry ids above 0: the read's answer is a
write of the engine, which leaves the loader's contract, no hold and the running steps as they were. -/
theorem acts_ok (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn answered (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn answered (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn answered (NewSettle 100)).1.generation)).2) :
    FactActs stepFn 100 [] before [] acts := by
  refine ⟨trivial, [], [], .readAnswer before 1 lacking (by decide +kernel) (by decide +kernel) (by decide +kernel),
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, h1, ?_, h2⟩ <;> inv_decide

/-- With the plant, `c` is open and has no next move, whatever notices reach: passed, so neither idle nor waiting for
its agent or a join; its head's read stands, so none is due; `a` is done and no task attests. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ planted.tasks.getD 1 default ∈ planted.tasks ∧
      Finished (planted.tasks.getD 1 default) = false ∧
      (planted.tasks.getD 1 default).id = "c" ∧ (planted.tasks.getD 1 default).state = TaskPassed ∧
      ¬ NextMove reaches planted (planted.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Row 3's rule refutes progress: one fact from a state that keeps the invariant leaves `c` with no next move. -/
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

/-- Row 3's rule refutes the registered guarantee, the close's exclusions carried (`FactKeepsProgressExcluded`,
`ProgressFact.lean`): the same fact, whose result is not excluded. -/
theorem refutes_excluded : ¬ FactKeepsProgressExcluded stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_excluded_of before_inv (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) planted_excluded hout hm hf hn

/-- The control: the copy's step meets the same fact's contract, and returns `c` to its implementation step, running
and waiting for nothing, its count of returns raised and its start owed (M1). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 100 [] before [] acts ∧ (copied.tasks.getD 1 default).id = "c" ∧
      (copied.tasks.getD 1 default).pass = 1 ∧ NextMove reaches copied (copied.tasks.getD 1 default) :=
  ⟨acts_ok step (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    by decide +kernel, by decide +kernel, .owed (by decide +kernel) (by decide +kernel)⟩

/-- info: 'Workflow.Faults.ProgressLackingWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.ProgressLackingWaits.refutes_excluded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_excluded
/-- info: 'Workflow.Faults.ProgressLackingWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressLackingWaits
