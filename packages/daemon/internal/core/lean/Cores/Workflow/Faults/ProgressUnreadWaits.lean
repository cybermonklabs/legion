import Cores.Workflow.ProgressStated

/-!
# ProgressUnreadWaits: row 5 (a passed task with no run) as a plant of the whole step, refuted by one fact

INFRA-6532 R12, row 5 of the model-coverage report, its first plant (the draft's section 5): before LEGION's decision of
2026-12-17 06:33Z the settle's last pass returned only a task whose own head's read lacks an input (`lackingPass`,
`UnreadRules.lean:178-187`, used by `Faults/UnreadWaits.lean:42`). A passed task with no run at its place in the current
generation, as a re-admission that carries the plan leaves it, is never read (`queueAttestationRead` names the read by
that run's entry), so it was neither done nor returned: it waited forever.

The plant puts that rule back as a whole step: `stepPass pass` is the copy's `step` with the settle's last pass a
parameter; over the copy's pass `returnLacking` it is the copy's step (`stepPass_copy`, by `rfl`; `returnLacking` is
called only in `settle`, `Step.lean:1810`), and the plant `stepWith` is `stepPass lackingPass` (`lackingPass` copied here
with its case `lackingCase`, `UnreadRules.lean:166-187`, since `UnreadRules` imports `Proofs`).

The fact, on #9982's fixture (`Witnesses/OwnHeadRead.lean`, copied here with the running steps known): `a` done at
`head-a`; `c` implements, needs `a`, passed at `head-c`, its pull request open, its run at place 1 standing and no read
of `head-c`, so its read is due (M4, `before_read`). The fact's one act is the engine's re-admission into the next
generation, which carries the plan and no run (`EngineWrite.readmit`, `Witnesses/UnreadReturn.lean`'s `noRun`) and on
#10082 leaves no start to the fact; then its close.

- `refutes : ¬ FactKeepsProgress stepWith`: from `before`, which keeps `Inv` and `Kept` (no evidence, `kept_empty`),
  the fact leaves `c` open with no next move (`stuck`): passed, no run, so no read can be asked (`unreadable`,
  `Attest.lean:820-821`), nothing it waits for.
- `control`: the copy's `step` on the same fact returns `c` to its implementation step, its start owed (M1).
-/

namespace Workflow.Faults.ProgressUnreadWaits

open Workflow Workflow.Progress

/-! ## The plant -/

/-- The case of the pass before the decisions of 2026-12-17 (`UnreadRules.lean:166-168`): the task's own head's read
stands and lacks an input. -/
def lackingCase (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && readLacksInput s t && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t)

/-- The settle's last pass before LEGION's decision of 2026-12-17 06:33Z (`UnreadRules.lean:178-187`): the returns of
`lackingCase`, and no rejoin. -/
def lackingPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if lackingCase s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
  return st

/-- `settle` (`Step.lean:2375-2379`) with its last pass `pass`. -/
def settlePass (pass : Stepping → Stepping) (s : State) (at_ : Core.Time) : State × List Effect :=
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := pass (oweCarriedReruns (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations
    (releaseVerifying st)) none))))
  (st.s, st.effects)

/-- `step` (`Step.lean:1819-1830`) over `settlePass pass`. -/
def stepPass (pass : Stepping → Stepping) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestStep s e.«at» e.pullRequest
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

/-- The planted step: the copy's step with the settle's last pass `returnLacking` replaced by `lackingPass`. -/
def stepWith : State → Event → State × List Effect := stepPass lackingPass

/-! ## Reading `Inv` -/

instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (s : State) (t : Task) (p : Int64) : Decidable (∃ i, MergeRerunHeld s t p i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ MergeRerunHeld s t p i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (s : State) (t : Task) (p : Int64) : Decidable (MergeRerunCarried s t p) := by
  unfold MergeRerunCarried; infer_instance

/-- `MergeRerunAt t p` names the first of `t`'s reruns, so `CarriedEx`'s merge-rerun clause reads that one place. -/
instance (P : List (String × Int64)) (s : State) (t : Task) :
    Decidable (∀ p, MergeRerunAt t p → (t.id, p) ∉ P → MergeRerunCarried s t p) :=
  decidable_of_iff (∀ p ∈ t.reruns.head?.toList, MergeRerunAt t p → (t.id, p) ∉ P → MergeRerunCarried s t p)
    ⟨fun h p hra => h p (by rw [hra.2.2]; exact List.mem_singleton_self p) hra, fun h p _ => h p⟩

set_option synthInstance.maxSize 1024 in
instance (P : List (String × Int64)) (s : State) (t : Task) : Decidable (CarriedEx P s t) := by
  unfold CarriedEx IdleCarried; infer_instance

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
    {mid post : List Act} (hI : Inv s) (hK : Progress.Kept s) (hA : FactActs stepFn at_ mid post s [] acts)
    (hout : (factOf stepFn s acts at_ mid post).outOfWorkflow = false)
    {t : Task} (hm : t ∈ (factOf stepFn s acts at_ mid post).tasks) (hf : Finished t = false)
    (hn : ¬ NextMove (fun _ => True) (factOf stepFn s acts at_ mid post) t) : ¬ FactKeepsProgress stepFn := by
  intro h
  exact hn ((h (fun _ => True) s acts at_ mid post (invL_of hI) hK (factActsL_of hA) (fun _ _ _ => trivial)).2.2
    hout t ⟨hm, hf⟩)

/-! ## The fact -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

/-- `a`: done at `head-a`. -/
def aTask : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "head-a" }

/-- What `c`'s pass carried to `head-c`: its join's input `a@head-a`, which no read of `head-c` found. -/
def carried : List Input := [{ key := "a", head := "head-a" }]

/-- `c`: needs `a`, passed at `head-c` with no read of `head-c`, its pull request open at `head-c`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [implStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "head-c",
    joinedHead := "head-c", joinedInputs := carried, pullState := PullRequestOpen, pullHead := "head-c" }

/-- `c`'s implementer's run at place 1, the run its read names. -/
def cRun : Run :=
  { (default : Run) with task := "c", place := 1, role := Implementer, claim := "impl-c", entry := 1, given := true }

/-- Before the fact: `c` passed, no read of `head-c`, its run standing in generation 0. -/
def before : State :=
  { (default : State) with attests := true, runningAgentsKnown := true, tasks := [aTask, cTask], runs := [cRun] }

/-- The re-admission into generation 1: the plan carried, no run (`Witnesses/UnreadReturn.lean`'s `noRun`). -/
def readmitted : State := { before with generation := 1, runs := [] }

def acts : List Act := [.write readmitted]

/-- The state the fact leaves with the plant, no engine act inside its close. -/
def planted : State := factOf stepWith before acts 100 [] []

/-- The state the same fact leaves with the copy's step. -/
def copied : State := factOf step before acts 100 [] []

/-- The plan's needs: `a` below `c`. -/
def rank (id : String) : Nat := if id == "c" then 1 else 0

theorem before_inv : Inv before := by
  refine ⟨⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_⟩ <;> inv_decide

/-- `before` has no evidence, so it keeps `Kept`. -/
theorem before_kept : Progress.Kept before := Progress.kept_empty rfl

/-- Before the fact `c` has a next move: its read is due (M4). -/
theorem before_read (reaches : Notice → Prop) : NextMove reaches before (before.tasks.getD 1 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- The fact meets its contract for a step whose effects on these states carry ids above 0: the re-admission is a write
of the engine that leaves no start to the fact, and leaves the loader's contract, no hold and the running steps as they
were. -/
theorem acts_ok (stepFn : State → Event → State × List Effect)
    (h1 : IdsPositive (stepFn readmitted (NewSettle 100)).2)
    (h2 : IdsPositive (stepFn (stepFn readmitted (NewSettle 100)).1
      (NewAgentAvailable 100 (stepFn readmitted (NewSettle 100)).1.generation)).2) :
    FactActs stepFn 100 [] [] before [] acts := by
  refine ⟨trivial, [], [], .readmit before readmitted (by inv_decide),
    ⟨?_, ?_, ?_, ⟨rank, ?_⟩, ?_⟩, ?_, ?_, ?_, h1, rfl, h2, rfl, trivial⟩ <;> inv_decide

/-- With the plant, `c` is open and has no next move, whatever notices reach: passed, so neither idle nor waiting for
its agent or a join; no run of it stands in the generation, so no read is due; `a` is done and no task attests. -/
theorem stuck (reaches : Notice → Prop) :
    planted.outOfWorkflow = false ∧ planted.tasks.getD 1 default ∈ planted.tasks ∧
      Finished (planted.tasks.getD 1 default) = false ∧
      (planted.tasks.getD 1 default).id = "c" ∧ (planted.tasks.getD 1 default).state = TaskPassed ∧
      ¬ NextMove reaches planted (planted.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- Row 5's first rule refutes guarantee 1 (`FactKeepsProgress`, `ProgressStated.lean`): one fact from a state that
keeps the invariant and `Kept` leaves `c` with no next move. -/
theorem refutes : ¬ FactKeepsProgress stepWith := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  exact refute_of before_inv before_kept (acts_ok stepWith (by unfold IdsPositive; decide +kernel)
    (by unfold IdsPositive; decide +kernel)) hout hm hf hn

/-- The control: the copy's step meets the same fact's contract, and returns `c` to its implementation step, running
and waiting for nothing, its count of returns raised and its start owed (M1). -/
theorem control (reaches : Notice → Prop) :
    FactActs step 100 [] [] before [] acts ∧ (copied.tasks.getD 1 default).id = "c" ∧
      (copied.tasks.getD 1 default).pass = 1 ∧ NextMove reaches copied (copied.tasks.getD 1 default) :=
  ⟨acts_ok step (by unfold IdsPositive; decide +kernel) (by unfold IdsPositive; decide +kernel),
    by decide +kernel, by decide +kernel, .owed (by decide +kernel) (by decide +kernel)⟩

/-- info: 'Workflow.Faults.ProgressUnreadWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ProgressUnreadWaits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressUnreadWaits
