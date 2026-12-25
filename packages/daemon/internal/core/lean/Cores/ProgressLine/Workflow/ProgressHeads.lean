import Cores.ProgressLine.Workflow.ProgressClose
import Cores.ProgressLine.Workflow.Rows.InputsOf
import Cores.ProgressLine.Workflow.Faults.HeadsUnrecorded
import Cores.ProgressLine.Workflow.DoneOnlyStep
import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.Rows.LastImpl
import Cores.ProgressLine.Workflow.C5Queue
import Cores.ProgressLine.Workflow.OutOfWorkflowFrame

namespace ProgressLine
open _root_.Workflow

/-!
# Every pass the plan reads records a head (`HeadsKept`, INFRA-6532)

`Close.HeadsRecorded` (`ProgressClose.lean`) is one of the configurations `Close.Excluded` names: every input an open
attesting task reads that passed has a non-empty passed head. LEGION's rule of 2026-12-18 08:34Z, item (8) (#10082),
refuses a completion whose taking would pass a step at no head (rule 16b, `passesHeadless`, `Step.lean`). This file
makes the exclusion an invariant the copy keeps, under the hypotheses it names.

`HeadsKept s`: the rows are sorted strictly by task, place and role (`RowsSorted`); on a plan that attests, each task
whose line has the shape `Shape` carries a passed head where its pass has recorded one (`Good`: its steps passed, or it
stands past every place whose pass records its head, `PastRecord`); and each task that waits for its attestation
carries a passed head, or implements nothing and holds a fail of its own (`WaitOK`).
`headsRecorded_of_kept` gives `HeadsRecorded` from it. Its sibling `StartsKept s`: each need of a task that has started
names a task, every task of that id has started (`NeedsStarted`), and a task waiting for its agent stands past place 0
(`AgentWaitsPlaced`); a version keeps an attester's fail through it (`replan_failHeld`).

`step_headsKept`: every core event keeps both, from a state whose tasks have distinct ids, where a report is of the
step its task stands at (`ReportOfStep`, the completion route's input contract) and an own pull request event that
moves an implementation names a head (`PullOfStep`). `write_headsKept`, `write_startsKept`: every engine write of
FactNext's `EngineWrite` keeps both but the end of every task (`HeadsNarrowed`), the rows after it the loader's
(`RowsSorted`) and the tasks of the loader's shape (`Rows.Contract`). The end of every task gives the ended state
(`EndedState`: every task done or verifying, or waiting at no act, each waiting for nothing — the task a version whose
request the judge places adds, `EngineWrite.versionKept`), which every core event (`step_endedK`) and every engine
write (`write_ended`) keeps or leaves for a state that keeps `HeadsKept`, and where `HeadsRecorded` holds
(`headsRecorded_of_ended`). `HeadsInv` carries the three: the issue out of the workflow, or `HeadsKept` or the ended
state with `StartsKept` (`write_out`, `write_headsInv`, `step_headsInv`; the issue leaves the workflow only by the
leave and returns only by a new generation, `step_outOfWorkflow` of `OutOfWorkflowFrame.lean`).
`acts_headsKept`, `close_headsKept`, `factOf_headsKept` and `runFacts_headsKept` carry `HeadsInv` through acts,
closes, facts and runs, with the tasks' distinct ids, every engine write admitted.

Routes, each kernel-checked:

- `cx_foreignRoleReport` (breaks `HeadsRecorded`): rule 16b checks the head a completion's taking records on the row
  of the reporting role (`rowAt s.rows t.id (rolePlace t r.role) r.role`), and `passAttested` records it from the row of
  the step the task stands at. A worker of role `y`, serving its own run on task `u`, completes naming task `t`, whose
  step is of role `x`: `t` passes at `""`. The Go core reads the worker the same way (`core/workflow/step.go:115-130` at
  1f57adef). `ReportOfStep` excludes it.
- `cx_engineMoveInPlace`, `cx_waitAttestHeadless` (break `HeadsRecorded`): the moves to done in place and the wait at
  the merge's gate with no head, which FactNext's premises on `EngineWrite.engineMove` and `EngineWrite.waitAttest` now
  refuse.
- `ownMergeOnMain_rejoins`: GitHub's write of a waiting attester's own pull request merged to main keeps `HeadsKept`,
  and the settle rejoins it (LEGION 2026-12-19 02:28:59Z); `Faults/ProgressWaitingOnMain.lean` plants the clause the
  rule removed.
- The review writes need no narrowing: the engine's return rejoins an attester whose own work is on main
  (review-handler 93e053b5); `reviewOnMain_rejoins` is the control, `Faults/ReviewOnMainWaits.lean` dec3528a's witness.
-/

namespace Workflow
namespace Progress
namespace Heads

open Close (HeadsRecorded OpenAttesting)

set_option linter.unusedSimpArgs false

/-! ## The invariant -/

/-- A step that stands at a step place (`isStepPlace`): neither the retro nor the merge. -/
def stepPlaced (step : LineStep) : Bool := step.phase != Retro && step.phase != Merging

/-- The step places of the line come before its retro and its merge: the line is the plan's steps, then the retro, then
the merge (`plan.Line`, `packages/daemon/internal/plan/plan.go:657-670`; `record.Line`, `record/plan.go:739-741`;
`corerun/workflowcore/line.go:34-43`). -/
def StepsFirst (u : Task) : Prop :=
  ∀ k < u.line.length, stepPlaced (u.line.getD k default) = true → ∀ j < k, stepPlaced (u.line.getD j default) = true

/-- The line holds a step place: a task of the plan has a step (`plan.Line` puts each of the task's steps first). -/
def HasStep (u : Task) : Prop := ∃ j < u.line.length, stepPlaced (u.line.getD j default) = true

/-- A step that attests stands at a step place: the adapter marks a step as attesting, as implementing, only at a step
place of the line (`corerun/workflowcore/line.go:174-176`: both only where `tp.Kind == record.PlaceStep`). -/
def AttestsAtSteps (u : Task) : Prop := ∀ step ∈ u.line, step.attests = true → stepPlaced step = true

/-- A step's phase is its role's: a step runs as the phase its role's name gives (`plan.RunsAs`,
`plan/plan.go:554-561`, over `builtinRoles`, `plan.go:506-511`; `plan.Line`, `plan.go:657-660`), so a step of the
implementation is the implementer's and a step of the review the reviewer's. -/
def PhaseRoles (u : Task) : Prop :=
  ∀ step ∈ u.line, (step.phase = Implementing → step.role = Implementer) ∧ (step.phase = Reviewing → step.role = Reviewer)

/-- The shape of a task's line the invariant reads: fewer than `2 ^ 62` steps and implementation only at a step place
(`Rows.Contract`), attestation only at a step place (`AttestsAtSteps`), the step places first (`StepsFirst`), a step
place at all (`HasStep`), and each step of its role's phase (`PhaseRoles`). Each is the adapter's or the plan's, and no
event or write changes a task's line. -/
def Shape (u : Task) : Prop :=
  u.line.length < 2 ^ 62 ∧ Rows.ImplementsAtSteps u ∧ AttestsAtSteps u ∧ StepsFirst u ∧ HasStep u ∧ PhaseRoles u

/-- Index `j` of `u`'s line is a place whose pass records `u`'s passed head (`passAttested`): a step of the type
implementation where `u` implements, else a step place. -/
def Records (u : Task) (j : Nat) : Prop :=
  (implements u = true → (u.line.getD j default).implements = true) ∧
    (implements u = false → stepPlaced (u.line.getD j default) = true)

/-- Every place of `u`'s line whose pass records its passed head is before `p`. -/
def PastRecord (u : Task) (p : Int64) : Prop :=
  ∀ j < u.line.length, Records u j → Int64.ofNat (j + 1) < p

/-- Where `u`'s passed head has been recorded: its steps passed, or it stands past every place whose pass records it. -/
def Prem (u : Task) : Prop := stepsPassed u = true ∨ PastRecord u u.«at»

/-- A done task carried into the issue's next change from the run before it, which ended, whose work did not merge
there (`endedUnmerged`, `VersionRules.openChange`): no join reads it (`joinIds`) and no attesting step attests it
(`attestedInputs`), so its passed head may be empty (LEGION 2026-12-19 06:25:46Z and 07:25:55Z). -/
def CarriedDone (u : Task) : Prop := isDone u = true ∧ u.endedUnmerged = true

instance (u : Task) : Decidable (CarriedDone u) := by unfold CarriedDone; infer_instance

/-- A task `T'` written from `T`, done where `T` is and of its mark, is carried done where `T` is: so the exemption of
`T'` gives `T`'s. -/
theorem notCarried_of {T T' : Task} (hd : isDone T = true → isDone T' = true)
    (he : T'.endedUnmerged = T.endedUnmerged) (h : ¬ CarriedDone T') : ¬ CarriedDone T := by sorry

/-- A running task is not done, so not carried done. -/
theorem notCarried_running {u : Task} (h : u.state = TaskRunning) : ¬ CarriedDone u := by sorry

/-- A task that stands at a phase other than `Verifying` and `Done` is not done, so not carried done. -/
theorem notCarried_of_standing {u : Task} {P : Phase} (h : standing u = P) (hd : P ≠ Done) (hv : P ≠ Verifying) :
    ¬ CarriedDone u := by sorry

/-- `u` keeps the rule on a plan whose attests is `a`. Restated 2026-12-19 (kind: copy change by a decided rule,
LEGION 06:25:46Z, a need carried from an ended change joins only as its merged work, `VersionRules.in_change_join`,
`VersionRules.attested_agrees_join`): a done task carried unmerged (`CarriedDone`) is exempt. -/
def Good (a : Bool) (u : Task) : Prop := a = true → Shape u → Prem u → ¬ CarriedDone u → u.passedHead ≠ ""

/-- `u` carries a passed head wherever it stands past every place whose pass records it: what a write that starts `u`
again (its steps not passed) reads of it. -/
def PastHead (a : Bool) (u : Task) : Prop := a = true → Shape u → PastRecord u u.«at» → u.passedHead ≠ ""

theorem pastHead_of_good {a : Bool} {u : Task} (hG : Good a u) (hn : ¬ CarriedDone u) : PastHead a u := by sorry

/-- A task that is not done is not carried done. -/
theorem notCarried_of_notDone {u : Task} (h : isDone u = false) : ¬ CarriedDone u := by sorry

/-- What a write of `T` from `U` reads of `U` where `T` is not carried done: `U` is not either, or `T`'s steps have
not passed and `U` carries a head past every recording place. -/
def NotCarriedFrom (a : Bool) (U T : Task) : Prop :=
  ¬ CarriedDone T → ¬ CarriedDone U ∨ (stepsPassed T = false ∧ PastHead a U)

/-- A write that starts `U` again (`T`'s steps not passed), from `U` not carried done or carrying a head past every
recording place. -/
theorem notCarriedFrom_started {a : Bool} {U T : Task} (hc : ¬ CarriedDone U ∨ PastHead a U)
    (hs : stepsPassed T = false) : NotCarriedFrom a U T := by sorry

/-- `u`'s own evidence at its place holds a verdict other than a pass of an input its step there attests: the fail
`returnAttested` reads before it makes `u` wait (`failedInputs`), or the one a rejected round writes
(`rejectedAttestation`). -/
def FailHeld (s : State) (u : Task) : Prop :=
  ∃ id ∈ attestedInputs s u u.«at», (evidenceOf s.evidence id u.id u.«at»).2 = true ∧
    (evidenceOf s.evidence id u.id u.«at»).1.verdict ≠ VerdictPass

/-- A task that waits for its attestation carries a passed head, or it implements nothing and waits on a fail of its own
(`returnAttested`): the settle rejoins such a task (its own evidence is stale, `ownEvidenceStale`), whether or not its
work is on main (LEGION 2026-12-19 02:28:59Z, `settlePass`, `Step.lean`), and a pass of a waiting task records no head
(`passAttested`). -/
def WaitOK (s : State) (u : Task) : Prop :=
  s.attests = true → Shape u → u.wait = WaitAttestation →
    u.passedHead ≠ "" ∨ (implements u = false ∧ FailHeld s u)

/-- Row `x` stands before row `y` in the order `putRow` keeps (`Stepping.lean`): by task, then place, then role. -/
def RowBefore (x y : Row) : Prop :=
  x.task < y.task ∨ x.task = y.task ∧ (x.place < y.place ∨ x.place = y.place ∧ x.role < y.role)

/-- The rows sorted strictly by task, place and role: the loader sorts them so (`corerun/workflowcore/load.go:439-441`,
at the workspace's base), one row per task, place and role (the key of the phases rows it reads, `load.go:393-438`). -/
def RowsSorted (rows : List Row) : Prop := rows.Pairwise RowBefore

/-- **The invariant.** -/
def HeadsKept (s : State) : Prop :=
  RowsSorted s.rows ∧ (∀ u ∈ s.tasks, Good s.attests u) ∧ ∀ u ∈ s.tasks, WaitOK s u

/-- **Each need of a task that has started names a task, and every task of that id has started** (`Unstarted`: the
loader's `record.TaskWaiting`, place 0). The engine starts a task only where each need is done (`startReady`'s
`needsDone`, `workflow/tasks.go:16-24, 101-105`: `ReadyAt`, and `EngineWrite.engineMove`'s premise), the core starts
none, and a version changes a started task in its text alone (`RunningChange`, `plan/blocks.go:474-498`, read by
`EngineWrite.replan`'s started-task clause) and gives every task it adds or changes no start (`record/plan.go:1554-1556`).
So an attester's walk over its needs (`implementationInputs`) reaches only tasks a version keeps, and a version keeps
the fail it waits on (`replan_keepsFails`). -/
def NeedsStarted (s : State) : Prop :=
  ∀ t ∈ s.tasks, ¬ Unstarted t → ∀ id ∈ t.needs, (∃ u ∈ s.tasks, u.id = id) ∧ ∀ u ∈ s.tasks, u.id = id → ¬ Unstarted u

/-- A task that waits for its agent stands at a step, not at place 0: the core waits for an agent only at the place of a
start it owes (`awaitAgent`, `Step.lean`), and `Inv`'s `Carried` says so of every task (`agentWaitsPlaced_of_inv`). The
re-admission that carries a run ends every such wait (`EngineWrite.readmitCarried`, `record/plan.go:1579-1583`), so it
makes no task `Unstarted` that a started task needs. -/
def AgentWaitsPlaced (s : State) : Prop := ∀ t ∈ s.tasks, t.wait = WaitAgent → t.«at» ≠ 0

/-- **The sibling invariant of `HeadsKept`**: `NeedsStarted` and `AgentWaitsPlaced`. -/
def StartsKept (s : State) : Prop := NeedsStarted s ∧ AgentWaitsPlaced s

/-- **The completion route's input contract the report case reads** (until StepOwnWorker's rule (b) lands): a report of
the phase its task stands at is of the role of the step it stands at, so the row rule 16b reads (`rolePlace t r.role`)
is the row `passAttested` reads. Neither engine's API sends any other: the completion names the task of the claim's own
run (`api/handoff.go:577`, `Task: position.task`, at 1f57adef; `api/handoff.go:598` through `handoff_position.go:290-336`
at main 689380f4). The core's own worker check does not hold it: where the task's line has no step of the role it reads
the run of that role of any task (`core/workflow/step.go:115-130` at 1f57adef; `report`, `Step.lean`), which
`cx_foreignRoleReport` takes. ProgressProof puts it in `EventOK` as `e.kind = EventReport → ReportOfStep s e.report`. -/
def ReportOfStep (s : State) (r : Report) : Prop :=
  let T := s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default
  T.state = TaskRunning → (stepAt T T.«at»).2 = true → reportedPhase s r (standing T) = standing T →
    (stepAt T T.«at»).1.role = r.role

instance (u : Task) : Decidable (Rows.ImplementsAtSteps u) := by unfold Rows.ImplementsAtSteps; infer_instance
instance (u : Task) : Decidable (StepsFirst u) := by unfold StepsFirst; infer_instance
instance (u : Task) : Decidable (HasStep u) := by unfold HasStep; infer_instance
instance (u : Task) : Decidable (AttestsAtSteps u) := by unfold AttestsAtSteps; infer_instance
instance (u : Task) : Decidable (PhaseRoles u) := by unfold PhaseRoles; infer_instance
instance (u : Task) : Decidable (Shape u) := by unfold Shape; infer_instance
instance (u : Task) (j : Nat) : Decidable (Records u j) := by unfold Records; infer_instance
instance (u : Task) (p : Int64) : Decidable (PastRecord u p) := by unfold PastRecord; infer_instance
instance (u : Task) : Decidable (Prem u) := by unfold Prem; infer_instance
instance (a : Bool) (u : Task) : Decidable (Good a u) := by unfold Good; infer_instance
instance (s : State) (u : Task) : Decidable (FailHeld s u) := by unfold FailHeld; infer_instance
instance (s : State) (u : Task) : Decidable (WaitOK s u) := by unfold WaitOK; infer_instance
instance (x y : Row) : Decidable (RowBefore x y) := by unfold RowBefore; infer_instance
instance (rows : List Row) : Decidable (RowsSorted rows) := by unfold RowsSorted; infer_instance
instance (s : State) : Decidable (HeadsKept s) := by unfold HeadsKept; infer_instance
instance (s : State) : Decidable (NeedsStarted s) := by unfold NeedsStarted; infer_instance
instance (s : State) : Decidable (AgentWaitsPlaced s) := by unfold AgentWaitsPlaced; infer_instance
instance (s : State) : Decidable (StartsKept s) := by unfold StartsKept; infer_instance
instance (s : State) (r : Report) : Decidable (ReportOfStep s r) := by unfold ReportOfStep; infer_instance

/-! ## The invariant gives `HeadsRecorded` -/

/-- **`HeadsKept` gives `HeadsRecorded`**, on a state whose tasks have distinct ids, whose every line has the shape
`Shape`, and where a task passed or waiting for its attestation stands on a plan that attests (each of `Inv`'s:
`Rows.Contract`, `Carried`). A task a join reads is not carried unmerged (`joinIds`), nor one an attester attests
(`attestedIds`), nor the attesting task itself (it is not done). -/
theorem headsRecorded_of_kept {s : State} (hk : HeadsKept s) (hshape : ∀ u ∈ s.tasks, Shape u)
    (hnd : (s.tasks.map (·.id)).Nodup) (hatt : ∀ t ∈ s.tasks, Attesting t → s.attests = true) :
    HeadsRecorded s := by sorry

/-- **`HeadsKept` gives `HeadsRecorded` on every state of the invariant `Inv`** whose lines have the shape `Shape`. -/
theorem headsRecorded_of_inv {s : State} (hI : Inv s) (hshape : ∀ u ∈ s.tasks, Shape u) (hk : HeadsKept s) :
    HeadsRecorded s := by sorry

/-! ## The controls -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/impl", implements := true }

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true }

/-- `u` implements and passed at `head`. -/
def inputAt (head : String) : Task :=
  { (default : Task) with
    id := "u", line := [implStep], «at» := 1, state := TaskPassed, passedHead := head }

/-- `t` tests `u`, which it needs, and passed. -/
def testerPassed : Task :=
  { (default : Task) with
    id := "t", line := [testStep], «at» := 1, state := TaskPassed, needs := ["u"], passedHead := "t1" }

def controlState (head : String) : State :=
  { (default : State) with attests := true, tasks := [inputAt head, testerPassed] }

/-- **The control**: a passed input at the head `""` fails `HeadsKept` and `HeadsRecorded`; the same input at a head
keeps both. -/
theorem control_emptyHead :
    ¬ HeadsKept (controlState "") ∧ ¬ HeadsRecorded (controlState "") ∧
      HeadsKept (controlState "u1") ∧ HeadsRecorded (controlState "u1") := by sorry

/-! ## The case rule 16b removes (`Faults/HeadsUnrecorded.lean`, e35f4e35) -/

open Faults.HeadsUnrecorded in
/-- **The planner's headless completion breaks `HeadsKept` without rule 16b, and the copy refuses it.** On
`before ""` (task `p` implements nothing, needs the done `u`, and runs its one step, the planner's, with no pull
request of its own), the report of e35f4e35 takes the planner's completion naming no commit and leaves `p` passed at
`""`, which `HeadsKept` refuses; the copy refuses the completion (`HANDOFF_HEAD_REQUIRED`) and keeps `HeadsKept`. -/
theorem headless_route :
    HeadsKept (before "") ∧ ¬ HeadsKept (Faults.HeadsUnrecorded.report (before "") 200 (planReport "")).1 ∧
      HeadsKept (step (before "") (NewReport 200 (planReport ""))).1 := by sorry

/-! ## Finding: a completion of another role's run passes a task at no head -/

def stepX : LineStep := { (default : LineStep) with phase := StepPhase, role := "x", claim := "LEG-7/x" }
def stepY : LineStep := { (default : LineStep) with phase := StepPhase, role := "y", claim := "LEG-7/y" }

/-- `t` implements nothing; its one step is of the step phase, role `x`, its last; it runs it, its run open. -/
def taskT : Task :=
  { (default : Task) with
    id := "t", line := [stepX], «at» := 1, state := TaskRunning, passedHead := "t0", joinedHead := "t0" }

/-- `u` runs its one step, of the step phase, role `y`. -/
def taskU : Task := { (default : Task) with id := "u", line := [stepY], «at» := 1, state := TaskRunning }

/-- `w` tests and needs `t`, and passed at `w1`. -/
def taskW : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskPassed, needs := ["t"], passedHead := "w1",
    joinedHead := "w1" }

def runT : Run :=
  { (default : Run) with
    task := "t", place := 1, role := "x", claim := "LEG-7/x", entry := 1, given := true }

def runU : Run :=
  { (default : Run) with
    task := "u", place := 1, role := "y", claim := "LEG-7/y", entry := 1, given := true }

def foreignState : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [taskT, taskU, taskW], runningAgentsKnown := true, runs := [runT, runU],
    openRuns := [{ (default : OpenRun) with
                   generation := 2, task := "t", place := 1, role := "x", claim := "LEG-7/x", entry := 1 },
                 { (default : OpenRun) with
                   generation := 2, task := "u", place := 1, role := "y", claim := "LEG-7/y", entry := 1 }] }

/-- The worker of role `y`, serving its own run (`runU`: its claim, role and entry, so `ReportHasRun` holds), completes
naming task `t`, at commit `c1`, verdict pass. `claim` is the claim it reports under. -/
def foreignReport (claim role : String) : Report := by sorry

def foreignFact (claim role : String) : List Act := [.event (NewReport 5 (foreignReport claim role))]

/-- The state the fact of `y`'s completion leaves: its report, then the close at time 6 with no engine acts. -/
def foreignResult : State := factOf step foreignState (foreignFact "LEG-7/y" "y") 6 [] []

/-- The rank of the need `w → t`. -/
def rankF (x : String) : Nat := if x = "w" then 1 else 0

instance (s : State) : Decidable (OneMerge s) := by unfold OneMerge; infer_instance
instance (s : State) : Decidable (OwesApart s) := by unfold OwesApart; infer_instance
instance (s : State) : Decidable (EntriesBelow s) := by unfold EntriesBelow; infer_instance
instance (s : State) : Decidable (RunsApart s) := by unfold RunsApart; infer_instance
instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance
instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance
instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance
instance (P : List (String × Int64)) (s : State) : Decidable (Ledger P s) := by unfold Ledger; infer_instance
instance (s : State) : Decidable (Occupants s) := by unfold Occupants; infer_instance
instance (s : State) : Decidable (NoHolds s) := by unfold NoHolds; infer_instance
instance (s : State) : Decidable (Rows.Contract s) := by unfold Rows.Contract; infer_instance

/-- `Inv` of a concrete state: the needs are acyclic under the rank `r`, and every other part is decided. -/
macro "heads_inv_dec " r:term : tactic =>
  `(tactic| (unfold Inv; exact ⟨by unfold Contract; refine ⟨?_, ?_, ?_, ⟨$r, ?_⟩, ?_⟩ <;> decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩))

/-- **Finding `cx_foreignRoleReport`: `HeadsRecorded` is not an invariant of the copy, rule 16b in place.** The start
state keeps `Inv`, `HeadsKept` and `HeadsRecorded`, and its lines have the shape `Shape`; the fact of `y`'s completion
naming `t` (the report, then the close) meets its contract (`FactActs`: the report meets `EventOK`) and keeps `Inv`.
The report is not of the role of the step `t` stands at (`ReportOfStep` fails). Its result passes `t` at the head
`""`, while `w`, passed, needs `t`: `HeadsRecorded` and `HeadsKept` fail.

What stalls: `t`'s pass wrote its joined head `""` too, so no read of its own head ever stands (`ownHeadCovered`
needs a joined head), its head is never current (`passedHeadCurrent`), and the finish never makes it done; `w`'s join
needs `t`'s passed head (`joinInputs`), so `w` is never done either. Each settle leaves it as it is (the second close
changes no task). `t`'s read stays due (M4 of `NextMove`), so `Progressing` does not see the stall.

The rows that make the head empty: the state holds no row at all, so `t`'s own row at its place (`rowAt s.rows "t" 1
"x"`, the row `passAttested` reads) is the zero row, with no commit, and `t` has no own pull request (`pullState = ""`),
so no pull request head stands in; the report writes its commit `c1` into `u`'s row (`rolePlace t "y" = 0`, so the
report's row is `rowAt s.rows "u" 1 "y"`, `roleEntryRun`'s run), which is the row 16b reads. -/
theorem cx_foreignRoleReport :
    Inv foreignState ∧ HeadsKept foreignState ∧ HeadsRecorded foreignState ∧
      (∀ u ∈ foreignState.tasks, Shape u) ∧ ¬ ReportOfStep foreignState (foreignReport "LEG-7/y" "y") ∧
      FactActs step 6 [] [] foreignState [] (foreignFact "LEG-7/y" "y") ∧
      Inv foreignResult ∧ ¬ HeadsRecorded foreignResult ∧ ¬ HeadsKept foreignResult ∧
      (foreignResult.tasks.getD 0 default).state = TaskPassed ∧ (foreignResult.tasks.getD 0 default).passedHead = "" ∧
      (foreignResult.tasks.getD 0 default).joinedHead = "" ∧ (foreignResult.tasks.getD 2 default).state = TaskPassed ∧
      (closeFact step foreignResult 7 [] []).tasks = foreignResult.tasks := by sorry

/-- **The controls of the finding.** The same completion from a claim that is not `y`'s worker is refused
`HANDOFF_NOT_THE_STEPS_WORKER` and moves nothing; the completion of `t`'s own worker (role `x`, `ReportOfStep`
holding) at `c1` passes `t` at `c1`, and its fact keeps `HeadsKept` and `HeadsRecorded`. -/
theorem cx_foreignRoleReport_controls :
    (step foreignState (NewReport 5 (foreignReport "LEG-7/z" "y"))).2.map (·.refuse.code) =
        ["HANDOFF_NOT_THE_STEPS_WORKER"] ∧
      (step foreignState (NewReport 5 (foreignReport "LEG-7/z" "y"))).1.tasks = foreignState.tasks ∧
      ReportOfStep foreignState (foreignReport "LEG-7/x" "x") ∧
      ((factOf step foreignState (foreignFact "LEG-7/x" "x") 6 [] []).tasks.getD 0 default).passedHead = "c1" ∧
      HeadsKept (factOf step foreignState (foreignFact "LEG-7/x" "x") 6 [] []) ∧
      HeadsRecorded (factOf step foreignState (foreignFact "LEG-7/x" "x") 6 [] []) := by sorry

/-! ## The walk: every function of the copy keeps `HeadsKept` (INFRA-6532)

The frame (`KpE`), the functions that keep it, the pass's head (`passed1_recorded`, `gate_head`), `passAttested`,
`moveOn`, the returns, the settle (`KpE.settlePass`, `KpE.settleAttestations`), the writers of evidence (`HK`), the
engine's writes, and the report's pieces (`HK.takenSt`, `headAt` lemmas, `reviewRound_approved`). -/

open DoneOnly (shape shape_eq)


/-! ## The invariant's reading of a task -/

theorem shape_congr {u v : Task} (h : u.line = v.line) : Shape u ↔ Shape v := by sorry

theorem implements_congr {u v : Task} (h : u.line = v.line) : implements u = implements v := by sorry

theorem records_congr {u v : Task} (h : u.line = v.line) (j : Nat) : Records u j ↔ Records v j := by sorry

theorem pastRecord_congr {u v : Task} (h : u.line = v.line) (p : Int64) : PastRecord u p ↔ PastRecord v p := by sorry

/-- `shape` keeps the mark of a carried task (`DoneOnly.shape`). -/
theorem shape_eu {u v : Task} (h : shape u = shape v) : u.endedUnmerged = v.endedUnmerged := by sorry

/-- A task written from `U`, of its line, place and passed head, whose steps passed only where `U`'s did, and which is
carried done only where `U` is, or which starts `U` again past its recording places (`NotCarriedFrom`). The default
closes the write that keeps `U`'s mark and state, and the one that makes it done or verifying. -/
theorem good_of {a : Bool} {U T : Task} (hU : Good a U) (hl : T.line = U.line) (hat : T.«at» = U.«at»)
    (hph : T.passedHead = U.passedHead) (hsp : stepsPassed T = true → stepsPassed U = true)
    (hcd : NotCarriedFrom a U T := by
      first
        | exact fun h => Or.inl (notCarried_of (fun h => h) rfl h)
        | exact fun h => Or.inl (notCarried_of
            (fun _ => by simp only [isDone, beq_self_eq_true, Bool.or_true, Bool.true_or]) rfl h)) :
    Good a T := by sorry

theorem failHeld_congr {s s' : State} (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests)
    (hsh : s'.tasks.map shape = s.tasks.map shape) {U T : Task} (htu : shape T = shape U) (hat : T.«at» = U.«at»)
    (h : FailHeld s U) : FailHeld s' T := by sorry

/-- A task written from `U`, of its shape, that waits for its attestation only where `U` did, at its place, with its
passed head as `U`'s; in a state of `s`'s evidence, plan and shapes. -/
theorem waitOK_of {s s' : State} (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests)
    (hsh : s'.tasks.map shape = s.tasks.map shape) {U T : Task} (hU : WaitOK s U) (htu : shape T = shape U)
    (hw : T.wait = WaitAttestation → U.wait = WaitAttestation ∧ T.«at» = U.«at» ∧ T.passedHead = U.passedHead) :
    WaitOK s' T := by sorry

/-- A task that does not wait for its attestation keeps `WaitOK` in any state. -/
theorem waitOK_noWait {s : State} {T : Task} (h : T.wait ≠ WaitAttestation) : WaitOK s T := by sorry

theorem good_default (a : Bool) : Good a default := by sorry

theorem waitOK_default (s : State) : WaitOK s default := by sorry

/-! ## The rows -/

theorem RowBefore.trans {a b c : Row} (h1 : RowBefore a b) (h2 : RowBefore b c) : RowBefore a c := by sorry

theorem RowBefore.congr {a a' b b' : Row} (ha : a'.task = a.task ∧ a'.place = a.place ∧ a'.role = a.role)
    (hb : b'.task = b.task ∧ b'.place = b.place ∧ b'.role = b.role) (h : RowBefore a b) : RowBefore a' b' := by sorry

/-- `putRow` keeps the rows sorted (`put_pairwise`). -/
theorem rowsSorted_putRow {rows : List Row} (h : RowsSorted rows) (row : Row) : RowsSorted (putRow rows row) := by sorry

/-! ## Places as numbers -/

theorem stepAt_inv {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ k < t.line.length, p = Int64.ofNat (k + 1) := by sorry

/-- `pastRecord` at a place past the line, or past every recording place. -/
theorem lt_ofNat {j k : Nat} (h : j < k) (hk : k < 2 ^ 62) : Int64.ofNat (j + 1) < Int64.ofNat (k + 1) := by sorry

/-- A recording place is a step place. -/
theorem records_placed {u : Task} (hS : Shape u) {j : Nat} (hj : j < u.line.length) (hr : Records u j) :
    stepPlaced (u.line.getD j default) = true := by sorry

/-- A task that stands at its merge stands past every place whose pass records its passed head: the step places come
first (`StepsFirst`), and the merge is none. -/
theorem pastRecord_merging {u : Task} (hS : Shape u) (hm : (stepAt u u.«at»).1.phase = Merging) :
    PastRecord u u.«at» := by sorry

theorem getD_shape' {a b : List Task} (h : a.map shape = b.map shape) (i : Nat) :
    shape (a.getD i default) = shape (b.getD i default) := by sorry

/-! ## The frame -/

/-- What the walk keeps of a task's start, from `o`, the task at its index in the walk's anchor: `T` has not started
exactly where `o` had not (the core starts no task and moves none back to place 0; the engine starts them,
`startReady`), and where `T` waits for its agent it stands at a step. -/
def StartOK (o T : Task) : Prop := (Unstarted T ↔ Unstarted o) ∧ (T.wait = WaitAgent → T.«at» ≠ 0)

/-- `T`, written at index `i` of a stepping from `a`: `a`'s task there in shape, keeping the rule on `a`'s plan,
waiting for its attestation only as `WaitOK` reads it in `a`, and started where `a`'s task was (`StartOK`). -/
def TOK (a : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (a.tasks.getD i default) ∧ Good a.attests T ∧ WaitOK a T ∧ StartOK (a.tasks.getD i default) T

/-- `b`, a stepping of the walk from `a` that writes no evidence: `a`'s tasks have distinct ids, and `b` keeps `a`'s
plan, evidence and task count, each task as `TOK` reads it, and its rows sorted; `a` keeps `NeedsStarted`. -/
def KpE (a b : Stepping) : Prop :=
  (a.s.tasks.map (·.id)).Nodup ∧ b.s.attests = a.s.attests ∧ b.s.evidence = a.s.evidence ∧
    b.s.tasks.length = a.s.tasks.length ∧ (∀ i, TOK a.s i (b.s.tasks.getD i default)) ∧ RowsSorted b.s.rows ∧
    NeedsStarted a.s

/-- A task the stepping from `a` enters: `a`'s task of its id in shape, as `TOK` reads it. -/
abbrev EnterK (a : Stepping) (t : Task) : Prop := TOK a.s (taskIndex a.s.tasks t.id).1 t

theorem getD_mem_or {l : List Task} (i : Nat) : l.getD i default ∈ l ∨ l.getD i default = default := by sorry

theorem KpE.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hK : HeadsKept a.s) (hS : StartsKept a.s) :
    KpE a a := by sorry

theorem KpE.task {a b : Stepping} (h : KpE a b) (i : Nat) : TOK a.s i (b.s.tasks.getD i default) := by sorry

theorem KpE.shapes {a b : Stepping} (h : KpE a b) : b.s.tasks.map shape = a.s.tasks.map shape := by sorry

theorem KpE.ids {a b : Stepping} (h : KpE a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) := by sorry

theorem KpE.index {a b : Stepping} (h : KpE a b) (id : String) : taskIndex b.s.tasks id = taskIndex a.s.tasks id := by sorry

theorem KpE.nodup {a b : Stepping} (h : KpE a b) : (b.s.tasks.map (·.id)).Nodup := by sorry

/-- A `TOK` task, read in a state of `a`'s evidence, plan and shapes. -/
theorem TOK.waitOK {a s : State} {i : Nat} {T : Task} (hT : TOK a i T) (he : s.evidence = a.evidence)
    (ha : s.attests = a.attests) (hsh : s.tasks.map shape = a.tasks.map shape) : WaitOK s T := by sorry

/-- A stepping of the walk keeps the invariant. -/
theorem KpE.kept {a b : Stepping} (h : KpE a b) : HeadsKept b.s := by sorry

/-- A write of the tasks that keeps each task's id and needs, index by index, and which of them have not started,
keeps `NeedsStarted`. -/
theorem needsStarted_ofAt {s s' : State} (hl : s'.tasks.length = s.tasks.length)
    (hidn : ∀ i, (s'.tasks.getD i default).id = (s.tasks.getD i default).id ∧
      (s'.tasks.getD i default).needs = (s.tasks.getD i default).needs)
    (hu : ∀ i, Unstarted (s'.tasks.getD i default) ↔ Unstarted (s.tasks.getD i default)) (h : NeedsStarted s) :
    NeedsStarted s' := by sorry

/-- A write of the tasks that keeps their shapes and which of them have not started keeps `NeedsStarted`. -/
theorem needsStarted_of {s s' : State} (hsh : s'.tasks.map shape = s.tasks.map shape)
    (hu : ∀ i, Unstarted (s'.tasks.getD i default) ↔ Unstarted (s.tasks.getD i default)) (h : NeedsStarted s) :
    NeedsStarted s' := by sorry

/-- A stepping of the walk keeps the sibling invariant `StartsKept`. -/
theorem KpE.started {a b : Stepping} (h : KpE a b) : StartsKept b.s := by sorry

/-- A stepping of the walk keeps the invariant and its sibling. -/
theorem KpE.both {a b : Stepping} (h : KpE a b) : HeadsKept b.s ∧ StartsKept b.s := by sorry

/-- `StartsKept` reads the tasks alone. -/
theorem startsKept_of_tasks {s s' : State} (ht : s'.tasks = s.tasks) (h : StartsKept s) : StartsKept s' := by sorry

/-- Two steppings of the walk from one anchor agree, task by task, on which tasks have started. -/
theorem KpE.started_at {a x y : Stepping} (hx : KpE a x) (hy : KpE a y) {i : Nat}
    (hs : ¬ Unstarted (x.s.tasks.getD i default)) : ¬ Unstarted (y.s.tasks.getD i default) := by sorry

/-- With distinct ids, the task of a member's id is the member. -/
theorem getD_index_of_mem {l : List Task} {t : Task} (hN : (l.map (·.id)).Nodup) (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by sorry

/-- A task of `x` that has started has, in a stepping of the walk from the same anchor, a started task at its id. -/
theorem KpE.started_of {a x y : Stepping} (hx : KpE a x) (hy : KpE a y) {t : Task} (ht : t ∈ x.s.tasks)
    (hs : ¬ Unstarted t) : ¬ Unstarted (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default) := by sorry

/-- A task passed, or running and waiting for its attestation, has started. -/
theorem started_of_passedOrWaiting {t : Task}
    (h : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true) :
    ¬ Unstarted t := by sorry

/-- A task of a state other than running, or waiting for something, has started. -/
theorem started_of_state {t : Task} (h : t.state ≠ TaskRunning) : ¬ Unstarted t := by sorry

theorem started_of_wait {t : Task} (h : t.wait ≠ "") : ¬ Unstarted t := by sorry

/-- A task written past place 0 from one that has started keeps `StartOK`. -/
theorem startOK_started {o T U : Task} (hT : StartOK o T) (hs : ¬ Unstarted T) (h0 : U.«at» ≠ 0) : StartOK o U := by sorry

/-- A task written from `U` at its place, which leaves it running and waiting for nothing exactly where `U` did, or puts
it at a step, has not started exactly where `U` had not. -/
theorem unstarted_congr {U T : Task} (hat : T.«at» = U.«at»)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0) :
    Unstarted T ↔ Unstarted U := by sorry

theorem startOK_congr {o U T : Task} (hU : StartOK o U) (hat : T.«at» = U.«at»)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0)
    (hag : T.wait = WaitAgent → U.wait = WaitAgent ∨ T.«at» ≠ 0) : StartOK o T := by sorry

/-- How a write of `T` from `U` meets the carried exemption: `T` is done where `U` is (with `U`'s mark, `shape`), or
`T` starts `U` again (its steps not passed) from `U` not carried done or carrying a head past its recording places. -/
def DoneFrom (a : Bool) (U T : Task) : Prop :=
  (isDone U = true → isDone T = true) ∨ (stepsPassed T = false ∧ (¬ CarriedDone U ∨ PastHead a U))

theorem notCarriedFrom_of {a : Bool} {U T : Task} (hsh : shape T = shape U) (h : DoneFrom a U T) :
    NotCarriedFrom a U T := by sorry

set_option hygiene false in
/-- Closes `DoneFrom` for a write that keeps the task's state, for one that makes it done or verifying, and for one
that starts it again from a task that is not carried done or carries its head (`hc` at the call site). Each
alternative works at the tactic level, so that a failure throws and the next is tried; the reducible check first, so
that a write of another term is not unfolded. -/
macro "done_from" : tactic => `(tactic| first
  | (with_reducible exact Or.inl fun h => h)
  | (refine Or.inl fun h => ?_; simpa only [isDone] using h)
  | (refine Or.inl fun _ => ?_; simp only [isDone, beq_self_eq_true, Bool.or_true, Bool.true_or]; done)
  | (refine Or.inr ⟨?_, hc⟩; simp only [stepsPassed]; decide))

theorem TOK.congr {a : State} {i : Nat} {U T : Task} (hU : TOK a i U) (hsh : shape T = shape U)
    (hat : T.«at» = U.«at») (hph : T.passedHead = U.passedHead) (hsp : stepsPassed T = true → stepsPassed U = true)
    (hw : T.wait = WaitAttestation → U.wait = WaitAttestation)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0)
    (hag : T.wait = WaitAgent → U.wait = WaitAgent ∨ T.«at» ≠ 0)
    (hdn : DoneFrom a.attests U T := by done_from) :
    TOK a i T := by sorry

/-- A record update that keeps the tasks, the evidence, the plan and the rows. -/
theorem KpE.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KpE a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests)
    (hr : S.rows = x.s.rows) : KpE a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that puts one row. -/
theorem KpE.putRow {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {row : Row} (h : KpE a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests)
    (hr : S.rows = putRow x.s.rows row) : KpE a { s := S, effects := E, «at» := t } := by sorry

/-- A record update that writes one task `TOK` holds of. -/
theorem KpE.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KpE a x) (ht : S.tasks = putTask x.s.tasks i T) (he : S.evidence = x.s.evidence)
    (hat : S.attests = x.s.attests) (hr : S.rows = x.s.rows) (hT : TOK a.s i T) :
    KpE a { s := S, effects := E, «at» := t } := by sorry

theorem KpE.fresh_id {a x : Stepping} (h : KpE a x) (id : String) :
    EnterK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by sorry

theorem KpE.fresh_at {a x : Stepping} (h : KpE a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterK a (x.s.tasks.getD ti default) := by sorry

theorem EnterK.congr {a : Stepping} {U T : Task} (hU : EnterK a U) (hsh : shape T = shape U)
    (hat : T.«at» = U.«at») (hph : T.passedHead = U.passedHead) (hsp : stepsPassed T = true → stepsPassed U = true)
    (hw : T.wait = WaitAttestation → U.wait = WaitAttestation)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0)
    (hag : T.wait = WaitAgent → U.wait = WaitAgent ∨ T.«at» ≠ 0)
    (hdn : DoneFrom a.s.attests U T := by done_from) :
    EnterK a T := by sorry

theorem EnterK.fresh {a y z : Stepping} (hy : KpE a y) (hz : KpE a z) (id : String) :
    EnterK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by sorry

theorem EnterK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) (id : String) :
    EnterK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) := by sorry

/-! ### The functions that keep the tasks -/

theorem KpE.emit {a x : Stepping} {f : Effect} (h : KpE a x) : KpE a (emit x f).2 := by sorry

theorem KpE.spend {a x : Stepping} {r : Report} (h : KpE a x) : KpE a (spend x r) := by sorry

theorem KpE.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KpE a x) : KpE a (owe x k o) := by sorry

theorem KpE.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KpE a x) :
    KpE a (mootOwed x m by_) := by sorry

theorem KpE.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KpE a x) :
    KpE a (closeOwed x m outcome) := by sorry

theorem KpE.tellEnded {a x : Stepping} {n : Notice} (h : KpE a x) : KpE a (tellEnded x n) := by sorry

theorem KpE.forgetRunningAgent {a x : Stepping} {task : String} (h : KpE a x) :
    KpE a (forgetRunningAgent x task) := by sorry

theorem KpE.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KpE a x) : KpE a (rememberRunningAgent x t step claim) := by sorry

theorem KpE.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KpE a x) :
    KpE a (rememberHeldRetroAgent x task) := by sorry

theorem KpE.removeAgentWait {a x : Stepping} {i : Nat} (h : KpE a x) : KpE a (removeAgentWait x i) := by sorry

theorem KpE.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KpE a x) :
    KpE a (mootAgentWait x i by_) := by sorry

theorem KpE.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KpE a x) : KpE a (setAgentWaitFailure x episode failed) := by sorry

theorem KpE.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KpE a q) : KpE a (markAgentWait q from_ id why) := by sorry

theorem KpE.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KpE a x) : KpE a { x with effects := oweFailedFrom x.effects «from» id why } := by sorry

/-! ### Through the copy's `do` blocks -/

def KpEP (a : Stepping) (p : Bool × Stepping) : Prop := KpE a p.2

def KpEStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KpE a y
  | .done y => KpE a y

def KpEStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KpE a z.1
  | .done z => KpE a z.1

def OptKpE (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KpEP a r

def OptKpEStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKpE a z.1
  | .done z => OptKpE a z.1

theorem kp_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KpE a x) (hy : KpE a y) :
    KpE a (if c then x else y) := by sorry

theorem kp_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KpE a m)
    (hk : ∀ y, KpE a y → KpE a (k y)) : KpE a (m >>= k) := by sorry

theorem kpP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KpE a m)
    (hk : ∀ y, KpE a y → KpEP a (k y)) : KpEP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem kp_pure {a x : Stepping} (h : KpE a x) : KpE a (Pure.pure x : Id Stepping) := by sorry

theorem kp_run {a : Stepping} {x : Id Stepping} (h : KpE a x) : KpE a (Id.run x) := by sorry

theorem kpP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KpEP a x) : KpEP a (Id.run x) := by sorry

theorem kpP_pure {a x : Stepping} {b : Bool} (h : KpE a x) : KpEP a (Pure.pure (b, x) : Id (Bool × Stepping)) := by sorry

theorem kpP_mk {a x : Stepping} {b : Bool} (h : KpE a x) : KpEP a (b, x) := by sorry

theorem kpP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KpEP a x)
    (hy : KpEP a y) : KpEP a (if c then x else y) := by sorry

theorem kp_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KpE a init) (hf : ∀ x ∈ l, ∀ y, KpE a y → KpEStep a (f x y)) : KpE a (forIn l init f) := by sorry

theorem kp_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KpE a init) (hf : ∀ x, ∀ y, KpE a y → KpEStep a (f x y)) : KpE a (forIn [:n] init f) := by sorry

theorem kp_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KpE a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KpE a y.1 → KpEStepM a (f x y)) : KpE a (Id.run (forIn l init f)).1 := by sorry

theorem kp_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KpE a (Id.run m).1) (hk : ∀ y : Stepping × β, KpE a y.1 → KpE a (k y)) : KpE a (m >>= k : Id Stepping) := by sorry

theorem kpStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KpE a x) :
    KpEStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := by sorry

theorem kpStepM_done {β : Type} {a x : Stepping} {b : β} (h : KpE a x) :
    KpEStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := by sorry

theorem kpStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KpE a y.1) :
    KpEStepM a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kpStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KpE a y.1) :
    KpEStepM a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kpStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KpE a m) (hk : ∀ y, KpE a y → KpEStep a (k y)) : KpEStep a (m >>= k : Id (ForInStep Stepping)) := by sorry

theorem kpStep_yield {a y : Stepping} (h : KpE a y) : KpEStep a (Pure.pure (ForInStep.yield y) : Id _) := by sorry

theorem kpStep_done {a y : Stepping} (h : KpE a y) : KpEStep a (Pure.pure (ForInStep.done y) : Id _) := by sorry

theorem kpStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KpEStep a x)
    (hy : KpEStep a y) : KpEStep a (if c then x else y) := by sorry

theorem optKp_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKpE a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKpE a y.1 → OptKpEStep a (f x y)) :
    OptKpE a (Id.run (forIn l init f)).1 := by sorry

theorem kpP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKpE a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKpE a y.1 → KpEP a (k y)) :
    KpEP a (m >>= k : Id (Bool × Stepping)) := by sorry

theorem optKpStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KpE a x) :
    OptKpEStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by sorry

theorem optKpStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKpEStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by sorry

theorem optKpStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKpE a o) : OptKpEStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := by sorry

theorem optKp_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKpE a o)
    (hr : o = some r) : KpEP a (Pure.pure r : Id (Bool × Stepping)) := by sorry

theorem optKp_none {a : Stepping} : OptKpE a none := by sorry

/-- Closes the side conditions `TOK.congr` and `EnterK.congr` leave on a task written from another. -/
macro "tok_side" : tactic => `(tactic| first
  | exact fun h => h
  | exact Or.inl Iff.rfl
  | exact fun h => Or.inl h
  | exact Or.inr (by assumption)
  | (right; dsimp only; assumption)
  | (intro _; right; dsimp only; assumption)
  | (intro h; simp only [WaitAttestation, WaitJoin, WaitAgent] at h; exact absurd h (by decide))
  | (intro h; simp [stepsPassed, TaskRunning, TaskPassed, TaskVerifying, TaskDone, TaskHeldForChildren,
      TaskAwaitingChildren, TaskHeld] at h))

open Lean Elab Tactic Meta in
/-- Runs `t`, then closes each goal it left tagged `hsp`, `hw`, `hu` or `hag` by `tok_side`, failing (and so restoring)
where one stays open; the other goals stay. It clears the tags of the holes it names (`hk`, `hy`, `hz`, `hsp`, `hw`,
`hu`, `hag`), so a later use in the same proof names fresh holes. -/
elab "side_congr " t:tactic : tactic => do
  evalTactic t
  let gs ← getGoals
  let mut rest : Array MVarId := #[]
  for g in gs do
    let tag ← g.getTag
    if tag == `hsp || tag == `hw || tag == `hu || tag == `hag then
      g.setTag .anonymous
      setGoals [g]
      evalTactic (← `(tactic| tok_side))
      unless (← getGoals).isEmpty do throwError "side_congr: a side goal stays"
    else
      if tag == `hk || tag == `hy || tag == `hz then g.setTag .anonymous
      rest := rest.push g
  setGoals rest.toList

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of the walk by the head of the term the goal names (`kd_step`'s dispatch, `DoneOnlyWalk.lean`), with the
lemma `KpE.f` for each function `f`. -/
elab "kp_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "kp_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.TOK then
    let T := tgt.appArg!.consumeMData
    let env ← getEnv
    let hd := T.getAppFn.constName?
    if T.isLet then
      evalTactic (← `(tactic| dsimp only))
      return
    if hd == some ``ite || hd == some ``dite || (hd.map (isMatcherCore env)).getD false then
      evalTactic (← `(tactic| split))
      return
    if hd == some ``List.getD then
      evalTactic (← `(tactic| refine KpE.task ?_ _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| side_congr (refine TOK.congr (KpE.task ?hk _) rfl rfl rfl ?hsp ?hw ?hu ?hag)))
      return
    throwError "kp_step: no closer for {T}"
  if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.EnterK then
    let T := tgt.appArg!.consumeMData
    let hd := T.getAppFn.constName?
    if hd == some ``List.getD then
      evalTactic (← `(tactic| first
        | refine EnterK.fresh ?_ ?_ _
        | exact EnterK.fresh_ref (by assumption) (by assumption) (by assumption) _))
      return
    if hd == some ``Workflow.Task.mk then
      evalTactic (← `(tactic| first
        | side_congr (refine EnterK.congr (EnterK.fresh ?hy ?hz _) rfl rfl rfl ?hsp ?hw ?hu ?hag)
        | side_congr (refine EnterK.congr (EnterK.fresh_ref (by assumption) (by assumption) (by assumption) _)
                        rfl rfl rfl ?hsp ?hw ?hu ?hag)))
      return
    throwError "kp_step: no closer for {T}"
  unless pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpE || pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEP ||
      pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEStep || pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEStepM ||
      pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.OptKpE || pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.OptKpEStep do
    throwError "kp_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.OptKpE then
    evalTactic (← `(tactic| first | exact optKp_none | apply optKp_forIn))
    return
  if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply kpStepM_done_var; assumption) | apply kpStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply kpStepM_yield_var; assumption) | apply kpStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.OptKpEStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKpStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKpStep_yield_none | apply optKpStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpE then `(tactic| first | split | apply kp_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEP then `(tactic| first | split | apply kpP_ite)
      else if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEStep then `(tactic| first | split | apply kpStep_ite)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEP then `(tactic| first | apply kpP_bind | apply kpP_bind_early)
        else if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEStep then `(tactic| apply kpStep_bind)
        else `(tactic| first | apply kp_bind | apply kp_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply kp_forIn | apply kp_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply kp_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEP then `(tactic| apply kpP_run) else `(tactic| apply kp_run)
      else if c == ``Pure.pure then
        if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply kpStep_yield)
          | _ => `(tactic| apply kpStep_done)
        else if pred == some ``_root_.ProgressLine.Workflow.Progress.Heads.KpEP then
          if x.appArg!.isFVar then `(tactic| (apply optKp_some <;> assumption)) else `(tactic| apply kpP_pure)
        else `(tactic| apply kp_pure)
      else if c == ``Prod.mk then `(tactic| apply kpP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KpE.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Progress.Heads.KpE c'.componentsRev.head!.toString)
          `(tactic| (show KpEP _ _; apply $lemma))
        | none => throwError "kp_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then
        `(tactic| first
          | refine KpE.mk ?_ rfl rfl rfl rfl
          | refine KpE.putRow ?_ rfl rfl rfl rfl
          | refine KpE.put ?_ rfl rfl rfl rfl ?_)
      else do
        let lemma := mkIdent (Name.str `_root_.ProgressLine.Workflow.Progress.Heads.KpE c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "kp_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KpE.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KpE a x) :
    KpE a (mootAgentTask x task by_) := by sorry

theorem KpE.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KpE a x) :
    KpE a (tellInputHead x input source verdict head) := by sorry

theorem KpE.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KpE a x) :
    KpE a (queueAttestationRead x s' t) := by sorry

theorem KpE.joinCarried {a x : Stepping} (h : KpE a x) : KpE a (joinCarried x) := by sorry

theorem KpE.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KpE a x) :
    KpE a (endOverRuns x starting) := by sorry

theorem KpE.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KpE a x) : KpE a (tellPullRequestAtAnotherHead x t c pr) := by sorry

theorem KpE.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KpE a x) :
    KpE a (tellStuckMergeState x t row r) := by sorry

theorem KpE.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KpE a x) :
    KpE a (openRound x ti w) := by sorry

theorem KpE.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KpE a x) :
    KpE a (stuckRound x t row before r) := by sorry

theorem KpE.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : KpE a x) : KpE a (tellReviewerOnce x t row other kind words) := by sorry

theorem KpE.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KpE a x) :
    KpE a (tellRejection x t row other) := by sorry

/-- The write that holds or awaits a task's children writes it from `t`, which is not carried done or carries a head
past its recording places (`hc`, which `done_from` reads). -/
macro "start_congr" ht:term : tactic =>
  `(tactic| exact TOK.congr $ht rfl rfl rfl (by tok_side) (by tok_side) (by tok_side) (by tok_side))

theorem KpE.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KpE a x) (ht : TOK a.s ti t) (h0 : t.«at» ≠ 0) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpE a (holdRetro x ti t hold n) := by sorry

theorem KpE.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KpE a x) (ht : TOK a.s ti t) (h0 : t.«at» ≠ 0) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpE a (awaitChildren x ti t mb c n) := by sorry

theorem KpE.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KpE a x) (ht : EnterK a t) (h0 : t.«at» ≠ 0) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpEP a (holdsStart x t mb c n) := by sorry

theorem KpE.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KpE a x) (ht : EnterK a t) (h0 : t.«at» ≠ 0) : KpE a (waitAgent x t step start since) := by sorry

/-! ### The merge, the entry, the finish -/

/-- A task at a merge stands at a step. -/
theorem stepOk_of_merging {u : Task} (hm : (stepAt u u.«at»).1.phase = Merging) : (stepAt u u.«at»).2 = true := by sorry

/-- A task at a review stands at a step. -/
theorem stepOk_of_reviewing {u : Task} (hm : (stepAt u u.«at»).1.phase = Reviewing) :
    (stepAt u u.«at»).2 = true := by sorry

/-- A task at a step stands past place 0. -/
theorem ne_zero_of_stepOk {u : Task} (h : (stepAt u u.«at»).2 = true) : u.«at» ≠ 0 := by sorry

/-- A place of a step is not place 0. -/
theorem ne_zero_of_stepAt {u : Task} {p : Int64} (h : (stepAt u p).2 = true) : p ≠ 0 := by sorry

/-- A task written from `U` at its place, which stands past place 0, keeps `StartOK`. -/
theorem startOK_placed {o U T : Task} (hU : StartOK o U) (hat : T.«at» = U.«at») (hne : T.«at» ≠ 0) :
    StartOK o T := by sorry

theorem tok_verifying {a : Stepping} {t : Task} (ht : EnterK a t) (hm : (stepAt t t.«at»).1.phase = Merging) :
    TOK a.s (taskIndex a.s.tasks t.id).1 { t with state := TaskVerifying } := by sorry

theorem merging_of_cond {p : Phase} {b : Bool} (h : (p == Merging && b) = true) : p = Merging := by sorry

theorem KpE.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KpE a x) (ht : EnterK a t) (hm : (stepAt t t.«at»).1.phase = Merging) :
    KpE a (takeMerge x t step claim n) := by sorry

theorem KpE.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KpE a x)
    (ht : EnterK a t) (hstep : step.phase = Merging → (stepAt t t.«at»).1.phase = Merging) :
    KpE a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by sorry

/-- `holdsStart` that holds nothing leaves the task at `t`'s index at `t`'s place, where `t` is the task there. -/
theorem holdsStart_enter_at {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KpE a x)
    (ht : EnterK a t) (h0 : t.«at» ≠ 0) (hti : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t)
    (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t)
    (hf : (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).1 = false) :
    ((Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2.s.tasks.getD
      (taskIndex (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2.s.tasks t.id).1
        default).«at» ≠ 0 := by sorry

/-- The entry of `t`, which stands past place 0 and is the task at its index (every caller writes it there first), and
which is not carried done or carries a head past its recording places (`hc`): the hold, the wait for an agent and the
ready entry each keep the frame. -/
theorem KpE.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KpE a x) (ht : EnterK a t) (h0 : t.«at» ≠ 0)
    (hti : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpE a (enter x t movedBack carried reason ended) := by sorry

theorem kp_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KpE a init) (hf : ∀ y t, KpE a y → KpE a (f y t)) : KpE a (l.foldl f init) := by sorry

theorem kp_foldl_mem {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KpE a init) (hf : ∀ y t, t ∈ l → KpE a y → KpE a (f y t)) : KpE a (l.foldl f init) := by sorry

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by sorry

theorem KpE.finishPass {a x : Stepping} (h : KpE a x) : KpE a (finishPass x) := by sorry

theorem KpE.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, KpE a x → KpE a (finishRounds n x)
  := by sorry

theorem KpE.finishAttested {a x : Stepping} (h : KpE a x) : KpE a (finishAttested x) := by sorry

theorem KpE.mergeAttested {a x : Stepping} {ti : Nat} (h : KpE a x) : KpEP a (mergeAttested x ti) := by sorry

/-! ### The wait for attestation -/

/-- The task at `ti` may wait for its attestation: it carries a passed head, or it implements nothing and holds a fail
of its own (`WaitOK`'s two cases). -/
def WaitReady (x : Stepping) (ti : Nat) : Prop :=
  x.s.attests = true → Shape (x.s.tasks.getD ti default) →
    (x.s.tasks.getD ti default).passedHead ≠ "" ∨
      (implements (x.s.tasks.getD ti default) = false ∧ FailHeld x.s (x.s.tasks.getD ti default))

/-- The wait for its attestation of the task at `ti`, which has started. -/
theorem tok_wait {a x : Stepping} {ti : Nat} (h : KpE a x) (hw : WaitReady x ti)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) :
    TOK a.s ti { x.s.tasks.getD ti default with wait := WaitAttestation } := by sorry

theorem KpE.waitAttestation {a x : Stepping} {ti : Nat} (h : KpE a x) (hw : WaitReady x ti)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) : KpE a (waitAttestation x ti) := by sorry

/-! ### The head a pass records -/

/-- Off the owner's sign-off of a task that implements nothing, the head a pass records (`passHead`, `Attest.lean`) is
the one `passHeadOf` reads: its step's head (`stepHead`), the chain both write. At that sign-off the head is the task's
joined head (LEGION 2026-12-19 06:55:33Z, `SignOffRules.passHead_signOff`). -/
theorem passHead_at_eq {T : Task} (row : Row)
    (h : (stepAt T T.«at»).1.phase ≠ Accepting ∨ implements T = true) :
    passHead T (stepAt T T.«at»).1 row = passHeadOf T row := by sorry

/-- The pass of the task at `ti`, of a line of the shape `Shape`, records a non-empty head wherever it records one (the
head `passAttested` records, `passHead`). -/
def HeadOK (st : Stepping) (ti : Nat) : Prop :=
  Shape (st.s.tasks.getD ti default) → passRecordsHead st.s (st.s.tasks.getD ti default) = true →
    passHead (st.s.tasks.getD ti default)
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1
      (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
        (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) ≠ ""

/-- A move of the task at `ti`: its pass records a non-empty head, where it waits for its attestation on a plan that
attests, its line of the shape `Shape`, it implements or it holds no fail of its own, and it stands at a step. -/
def MoveOK (st : Stepping) (ti : Nat) : Prop :=
  HeadOK st ti ∧ (st.s.attests = true → Shape (st.s.tasks.getD ti default) →
    (st.s.tasks.getD ti default).wait = WaitAttestation →
    implements (st.s.tasks.getD ti default) = true ∨ ¬ FailHeld st.s (st.s.tasks.getD ti default)) ∧
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true ∧
    ¬ CarriedDone (st.s.tasks.getD ti default)

theorem passRecords_iff (s : State) (t : Task) :
    (s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
      (t.«at» == lastImplementation t || (isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)))) =
      passRecordsHead s t := by sorry

/-- What `passAttested`'s first part writes: the task's passed and joined heads alone; the passed head stays, or is
the head `passHead` gives where the pass records one, and is that head where the pass records one at the task's last
implementation step or where it implements nothing. -/
theorem passRecorded_spec (st : Stepping) (ti : Nat) :
    ∃ p jh pm, (SettleFrame.passRecorded st ti).1 =
        { st.s.tasks.getD ti default with passedHead := p, joinedHead := jh, passedHeadOnMain := pm } ∧
      (p = (st.s.tasks.getD ti default).passedHead ∨
        p = passHead (st.s.tasks.getD ti default)
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1
          (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
            (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role) ∧
          passRecordsHead st.s (st.s.tasks.getD ti default) = true) ∧
      (passRecordsHead st.s (st.s.tasks.getD ti default) = true →
        ((st.s.tasks.getD ti default).«at» == lastImplementation (st.s.tasks.getD ti default) ||
          !implements (st.s.tasks.getD ti default)) = true →
        p = passHead (st.s.tasks.getD ti default)
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1
          (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
            (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role)) ∧
      (pm = (st.s.tasks.getD ti default).passedHeadOnMain ∨ passRecordsHead st.s (st.s.tasks.getD ti default) = true) ∧
      (pm = true → (st.s.tasks.getD ti default).passedHeadOnMain = true) := by sorry

/-! ### The last place whose pass records a head -/

theorem lastAux_max (line : List LineStep) {j : Nat} (himp : (line.getD j default).implements = true) :
    ∀ n, j < n → n ≤ line.length → (∀ k, j < k → k < n → (line.getD k default).implements = false) →
      Rows.lastAux (line.take n).reverse (Int64.ofNat n) = Int64.ofNat (j + 1)
  := by sorry

theorem lastImplementation_max {t : Task} {j : Nat} (hj : j < t.line.length)
    (himp : (t.line.getD j default).implements = true)
    (hmax : ∀ k, j < k → k < t.line.length → (t.line.getD k default).implements = false) :
    lastImplementation t = Int64.ofNat (j + 1) := by sorry

theorem toInt_ofNat_lt {k : Nat} (h : k < 2 ^ 62) : (Int64.ofNat k).toInt = k := by sorry

theorem le_of_lt_succ' {k : Nat} {x : Int64} (hk : k < 2 ^ 62) (h : Int64.ofNat k < x + 1) : Int64.ofNat k ≤ x := by sorry

theorem last_record {u : Task} (hS : Shape u) (hnp : ¬ PastRecord u u.«at»)
    (hp : PastRecord u (u.«at» + 1) ∨ Int64.ofNat u.line.length < u.«at» + 1) :
    ∃ j < u.line.length, Records u j ∧ u.«at» = Int64.ofNat (j + 1) ∧ ∀ k < u.line.length, Records u k → k ≤ j := by sorry

theorem isStepPlace_eq (t : Task) (p : Int64) : isStepPlace t p = ((stepAt t p).2 && stepPlaced (stepAt t p).1) := by sorry

theorem stepAt_past {t : Task} {k : Nat} (hk : t.line.length ≤ k) (hk2 : k < 2 ^ 62) :
    (stepAt t (Int64.ofNat (k + 1))).2 = false := by sorry

/-- At the last place whose pass records a head, a pass of a task that does not wait for its attestation, on a plan
that attests, records it, and where the task implements, this is its last implementation step. -/
theorem last_records_head {s : State} {u : Task} (hS : Shape u) {j : Nat} (hj : j < u.line.length)
    (hr : Records u j) (hat : u.«at» = Int64.ofNat (j + 1)) (hmax : ∀ k < u.line.length, Records u k → k ≤ j)
    (hw : u.wait ≠ WaitAttestation) (ha : s.attests = true) :
    passRecordsHead s u = true ∧ (u.«at» == lastImplementation u || !implements u) = true := by sorry

/-- `t`'s pass records its head where it moves past its last recording place: the head it then carries. -/
def Passed1 (a : Bool) (t : Task) : Prop :=
  a = true → Shape t → (PastRecord t (t.«at» + 1) ∨ Int64.ofNat t.line.length < t.«at» + 1) → t.passedHead ≠ ""

/-! ## The engine's writes -/

/-- A write that keeps the tasks, the rows, the evidence and the plan keeps the invariant. -/
theorem heads_update {s s' : State} (h : HeadsKept s) (hr : s'.rows = s.rows) (ht : s'.tasks = s.tasks)
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by sorry

theorem shapes_set {l : List Task} {i : Nat} {T : Task} (hsh : shape T = shape (l.getD i default)) :
    (l.set i T).map shape = l.map shape := by sorry

/-- A write of one task, of its shape, that keeps the rule and waits as `WaitOK` reads it. -/
theorem heads_withTask {s : State} {i : Nat} {T : Task} (h : HeadsKept s)
    (hsh : shape T = shape (s.tasks.getD i default)) (hG : Good s.attests T) (hW : WaitOK s T) :
    HeadsKept (withTask s i T) := by sorry

theorem good_getD {s : State} (h : HeadsKept s) (i : Nat) : Good s.attests (s.tasks.getD i default) := by sorry

theorem waitOK_getD {s : State} (h : HeadsKept s) (i : Nat) : WaitOK s (s.tasks.getD i default) := by sorry

/-- A line of the shape `Shape` holds a place whose pass records the task's passed head. -/
theorem records_exist {u : Task} (hS : Shape u) : ∃ j < u.line.length, Records u j := by sorry

/-- A task at place 1 or before stands past no recording place. -/
theorem not_pastRecord_low {u : Task} (hS : Shape u) {p : Int64} (hp : p.toInt ≤ 1) : ¬ PastRecord u p := by sorry

/-- A task that has not started keeps the rule and waits for nothing. -/
theorem good_unstarted {a : Bool} {u : Task} (hu : Unstarted u) : Good a u := by sorry

/-- The task a ready move puts at its first step keeps the rule (`CloseAct.readyMove`). -/
theorem good_ready {a : Bool} {u : Task} (hu : Unstarted u) : Good a { u with «at» := 1 } := by sorry

/-- The rows a GitHub write leaves: each the old row with its decision written, so in the same order. -/
theorem rowsSorted_decisions {old new : List Row} (h : RowsSorted old) (hl : new.length = old.length)
    (hk : ∀ k, k < new.length →
      new.getD k default = { old.getD k default with decision := (new.getD k default).decision }) :
    RowsSorted new := by sorry

/-! ### Each write -/












/-! ### Finding: the engine move's predicate breaks `HeadsRecorded` -/




/-! ### The pass's head -/

theorem passRecorded_same {st : Stepping} {ti : Nat} (h : (SettleFrame.passRecorded st ti).2 = false) :
    (SettleFrame.passRecorded st ti).1 = st.s.tasks.getD ti default := by sorry

/-- The task `passAttested`'s first part writes carries a passed head where its pass moves it past its last recording
place. -/
theorem passed1_recorded {x : Stepping} {ti : Nat} (hG : Good x.s.attests (x.s.tasks.getD ti default))
    (hW : WaitOK x.s (x.s.tasks.getD ti default)) (hm : MoveOK x ti) :
    Passed1 x.s.attests (SettleFrame.passRecorded x ti).1 := by sorry

/-- At the last step place of a line of the shape `Shape`: the place is step `k0`, and no later step is a step place. -/
theorem last_step_place {u : Task} (hS : Shape u) (h1 : isStepPlace u u.«at» = true)
    (h2 : isStepPlace u (u.«at» + 1) = false) :
    ∃ k0 < u.line.length, u.«at» = Int64.ofNat (k0 + 1) ∧ stepPlaced (u.line.getD k0 default) = true ∧
      ∀ k, k0 < k → k < u.line.length → stepPlaced (u.line.getD k default) = false := by sorry

/-- At the merge's gate (its task merges and stands at its last step place), the pass leaves a passed head. -/
theorem gate_head {x : Stepping} {ti : Nat} (hG : Good x.s.attests (x.s.tasks.getD ti default))
    (hW : WaitOK x.s (x.s.tasks.getD ti default)) (hm : MoveOK x ti) (ha : x.s.attests = true)
    (hS : Shape (x.s.tasks.getD ti default)) (hls : lastStepOf (x.s.tasks.getD ti default) = true) :
    (SettleFrame.passRecorded x ti).1.passedHead ≠ "" := by sorry

/-! ### The pass -/

theorem shape_not_default : ¬ Shape (default : Task) := by sorry

theorem passed1_default (a : Bool) : Passed1 a default := by sorry

theorem passed1_congr {a : Bool} {t u : Task} (h : Passed1 a t) (hl : u.line = t.line) (hat : u.«at» = t.«at»)
    (hph : u.passedHead = t.passedHead) : Passed1 a u := by sorry

theorem getD_put_self {l : List Task} {i : Nat} (hi : i < l.length) (u : Task) :
    (putTask l i u).getD i default = u := by sorry

theorem getD_put_out {l : List Task} {i : Nat} (hi : ¬ i < l.length) (u : Task) :
    (putTask l i u).getD i default = default := by sorry

/-- With distinct ids, a task written at an index, of the shape of the one there, is the task its id finds. -/
theorem put_index_self {l : List Task} {i : Nat} {T : Task} (hN : (l.map (·.id)).Nodup) (hi : i < l.length)
    (hsh : shape T = shape (l.getD i default)) :
    (putTask l i T).getD (taskIndex (putTask l i T) T.id).1 default = T := by sorry

theorem getD_view {a b : List Task} (h : a.map SettleAttest.view = b.map SettleAttest.view) (i : Nat) :
    SettleAttest.view (a.getD i default) = SettleAttest.view (b.getD i default) := by sorry

/-- The task `t1` written at `ti` of a stepping of the walk keeps `TOK` where `passAttested`'s first part wrote it. -/
theorem tok_recorded {a x : Stepping} {ti : Nat} (h : KpE a x) (hm : MoveOK x ti) :
    TOK a.s ti (SettleFrame.passRecorded x ti).1 := by sorry

/-- `passAttested` keeps the frame where its move is `MoveOK`, and where it does not hold the task, the task it leaves
carries a passed head wherever its pass moved it past its last recording place (`Passed1`). -/
theorem KpE.passAttested {a x : Stepping} {ti : Nat} (h : KpE a x) (hm : MoveOK x ti) :
    KpEP a (Workflow.passAttested x ti) ∧
      ((Workflow.passAttested x ti).1 = false →
        Passed1 a.s.attests ((Workflow.passAttested x ti).2.s.tasks.getD ti default)) := by sorry

/-! ### The move on -/

/-- A place at or past 1 stays past 0 one place on: `x + 1` wraps to 0 only from -1. -/
theorem succ_ne_zero_of_one_le {x : Int64} (h : ¬ x < 1) : x + 1 ≠ 0 := by sorry

theorem ne_zero_of_one_le {x : Int64} (h : ¬ x < 1) : x ≠ 0 := by sorry

/-- A task at a step stands at or past place 1. -/
theorem one_le_of_stepOk {u : Task} (h : (stepAt u u.«at»).2 = true) : ¬ u.«at» < 1 := by sorry

/-- A task moved past its line from `T`, which waits for nothing, stands past place 0 and carries its head past its last
recording place. -/
theorem tok_done {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T) (hw : T.wait = "")
    (h0 : T.«at» ≠ 0) (hc : Int64.ofNat T.line.length < T.«at» + 1) (st : TaskState) :
    TOK a i { T with state := st } := by sorry

/-- A task whose pass records its head past its last recording place (`Passed1`), moved one place on, carries a head
past every recording place before where it stands. -/
theorem pastHead_next {a : Bool} {T : Task} (hP : Passed1 a T) : PastHead a { T with «at» := T.«at» + 1 } := by sorry

/-- A task moved to its next place from `T`, which waits for nothing, stands at or past place 1 and carries its head
past its last recording place. -/
theorem tok_next {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T) (hw : T.wait = "")
    (h1 : ¬ T.«at» < 1) : TOK a i { T with «at» := T.«at» + 1 } := by sorry

theorem KpE.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KpE a x) (hm : MoveOK x ti) : KpE a (Workflow.moveOn x ti c n w) := by sorry

theorem line_getD_mem {l : List LineStep} {j : Nat} (hj : j < l.length) : l.getD j default ∈ l := by sorry

/-! ### The returns -/

theorem not_pastRecord_at {u : Task} {j : Nat} (hj : j < u.line.length) (hr : Records u j) :
    ¬ PastRecord u (Int64.ofNat (j + 1)) := by sorry

/-- A task written from `T`, which has started, of its shape, past place 0, that has not passed and stands past no
recording place keeps the rule; one that does not wait for its attestation waits as `WaitOK` reads it. -/
theorem tok_unpassed {a : State} {i : Nat} {T U : Task} (hT : TOK a i T) (hsh : shape U = shape T)
    (hsp : stepsPassed U = false) (hnp : Shape U → ¬ PastRecord U U.«at») (hw : U.wait ≠ WaitAttestation)
    (hs : ¬ Unstarted T) (h0 : U.«at» ≠ 0) : TOK a i U := by sorry

/-- A task does not stand past its last implementation step. -/
theorem not_pastRecord_lastImpl {u : Task} (hS : Shape u) (hne : lastImplementation u ≠ 0) :
    ¬ PastRecord u (lastImplementation u) := by sorry

/-- The task a return writes (`returnedInput`), from one that has started: running at its last implementation step. -/
theorem tok_returned {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hne : lastImplementation T ≠ 0)
    (hs : ¬ Unstarted T) :
    TOK a i { T with «at» := lastImplementation T, state := TaskRunning, wait := "", pass := T.pass + 1 } := by sorry

/-- A task whose steps passed has started. -/
theorem started_of_stepsPassed {t : Task} (h : stepsPassed t = true) : ¬ Unstarted t := by sorry

/-- An index whose task has an implementing place stands on the list. -/
theorem index_lt_of_lastImpl {l : List Task} {i : Nat} (h : lastImplementation (l.getD i default) ≠ 0) :
    i < l.length := by sorry

/-- The return of the input `id`, which has started, to its last implementing place, entered there. -/
theorem KpE.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KpE a p)
    (hne : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0)
    (hs : ¬ Unstarted (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) :
    KpE a (_root_.ProgressLine.Workflow.returnMoved p id why) := by sorry

/-- One return of `returnInputs`: a revocable input has passed its steps, so has started. -/
theorem KpE.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KpE a p) : KpE a (_root_.ProgressLine.Workflow.returnInputStep p t row carried id) := by sorry

/-- `firstAttesting`'s loop. -/
def firstStep (step : LineStep) (r : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if step.attests = true then pure (ForInStep.done (some r.snd, r.snd)) else pure (ForInStep.yield (none, r.snd + 1))

theorem firstAttesting_loop' (t : Task) : ∀ (l : List LineStep) (k : Nat),
    (∀ i < l.length, l.getD i default = t.line.getD (k + i) default) → k + l.length ≤ t.line.length →
    (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstStep).fst = none ∨
    ∃ j, j < t.line.length ∧ (t.line.getD j default).attests = true ∧
      (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstStep).fst =
        some (Int64.ofNat (j + 1)) := by sorry

/-- The first attesting place: place 1, or the place of a step that attests. -/
theorem firstAttesting_spec (t : Task) :
    firstAttesting t = 1 ∨ ∃ j, j < t.line.length ∧ (t.line.getD j default).attests = true ∧
      firstAttesting t = Int64.ofNat (j + 1) := by sorry

/-- A task that implements nothing does not stand past its first attesting place. -/
theorem not_pastRecord_firstAttesting {u : Task} (hS : Shape u) (himp : implements u = false) :
    ¬ PastRecord u (firstAttesting u) := by sorry

/-- The task a rejoin writes (`rejoinAttester`), from one that has started, where its first attesting place is a step:
running there, waiting for its join. -/
theorem tok_rejoined {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (himp : implements T = false)
    (hs : ¬ Unstarted T) (hok : (stepAt T (firstAttesting T)).2 = true) :
    TOK a i
      { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
               joinAttempt := T.joinAttempt + 1 } := by sorry

/-- The first attesting place of a line of the shape `Shape` stands on the line. -/
theorem firstAttesting_ok' {u : Task} (hS : Shape u) : (stepAt u (firstAttesting u)).2 = true := by sorry

/-- The rejoin of the task at `ti`, which has started: every caller rejoins a task passed, done, or running and
waiting for its attestation, or standing past place 0. -/
theorem KpE.rejoinAttester {a x : Stepping} {ti : Nat} (h : KpE a x)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) : KpE a (Workflow.rejoinAttester x ti) := by sorry

theorem KpE.returnLacking {a x : Stepping} (h : KpE a x) : KpE a (Workflow.returnLacking x) := by sorry

/-- The stale-pass rerun of a review (`reenterReview`) of a running task: it enters the task again where it stands. -/
theorem KpE.reenterReview {a x : Stepping} {ti : Nat} (h : KpE a x)
    (hr : (x.s.tasks.getD ti default).state = TaskRunning) : KpE a (Workflow.reenterReview x ti) := by sorry

/-- The release of a task held for its children at a step: it runs there again, past place 0, and is entered. -/
theorem KpE.releaseHeldRetro {a x : Stepping} (h : KpE a x) : KpE a (Workflow.releaseHeldRetro x) := by sorry

theorem failedInputs_fail (s : State) (t : Task) (place entry : Int64) :
    ∀ x ∈ failedInputs s t place entry, x ∈ attestedInputs s t place ∧
      (evidenceOf s.evidence x t.id place).2 = true ∧
      (evidenceOf s.evidence x t.id place).1.verdict = VerdictFail := by sorry

/-- A failed input of `t`'s own evidence at its place is a fail it holds. -/
theorem failHeld_of_failed {s : State} {t : Task} {e : Int64} (h : failedInputs s t t.«at» e ≠ []) : FailHeld s t := by sorry

/-- An id a step attests at `p` stands at a step of the line that attests. -/
theorem attestedInputs_step {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true := by sorry

/-- The return of attested work: an attester that implements nothing waits on the fail of its own it read
(`failedFor`), whether or not its work is on main. -/
theorem KpE.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KpE a x) :
    KpEP a (Workflow.returnAttested x ti c) := by sorry

/-! ### The return of a failed step -/

theorem pastRecord_mono {u : Task} {p q : Int64} (h : PastRecord u p) (hpq : p.toInt ≤ q.toInt) :
    PastRecord u q := by sorry

/-- A task written from `T`, which has started, back at a place no later than `T`'s but past place 0, its passed head
and state kept, waiting for nothing. -/
theorem tok_back {a : State} {i : Nat} {T U : Task} (hT : TOK a i T) (hsh : shape U = shape T)
    (hph : U.passedHead = T.passedHead) (hst : U.state = T.state) (hw : U.wait = "")
    (hat : Shape T → U.«at».toInt ≤ T.«at».toInt) (hs : ¬ Unstarted T) (h0 : U.«at» ≠ 0) : TOK a i U := by sorry

/-- The place a failed step returns its task to is no later than the task's place, where a place the report names is
before it (`returnRefusal`). -/
theorem returnPlace_le {t : Task} {rt : Int64} (hN : t.line.length < 2 ^ 62)
    (hrt : 0 < rt → rt.toInt < t.«at».toInt) : (returnPlace t rt).toInt ≤ t.«at».toInt := by sorry

/-- `returnAttested` that returns nothing leaves the stepping as it was. -/
theorem returnAttested_snd {x : Stepping} {ti : Nat} {c : Handoff}
    (h : (Workflow.returnAttested x ti c).1 = false) : (Workflow.returnAttested x ti c).2 = x := by sorry

/-- The return of the work of the task at `ti`, which has started and is not carried done, to a place before it. -/
theorem KpE.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KpE a x) (hti : ti < x.s.tasks.length)
    (hrt : 0 < rt → rt.toInt < (x.s.tasks.getD ti default).«at».toInt)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) (hnc : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    KpE a (Workflow.returnWork x ti rt c reason n w) := by sorry

/-! ### The settle of the attestations -/

/-- A task, of a line of the shape `Shape`, whose own evidence is stale nowhere on a list of `s`'s evidence, plan and
shapes holds no fail of its own in `s`. -/
theorem not_failHeld_of_fresh {s S : State} {T : Task} (hS : Shape T)
    (he : S.evidence = s.evidence) (ha : S.attests = s.attests) (hsh : S.tasks.map shape = s.tasks.map shape)
    (hf : ownEvidenceStale S T = false) : ¬ FailHeld s T := by sorry

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard' {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by sorry

/-- The pass's guard against a rejoin of a waiting task, where it moves the task on. The clause takes an attester that
implements nothing whether or not its work is on main (LEGION 2026-12-19 02:28:59Z, `Step.lean`), so the guard leaves
only a task that implements or whose own evidence is not stale. -/
theorem guard_move {T : Task} {S : State} {u r : Bool}
    (h : ¬ (!implements T && (u || r || !joinedCurrent S.tasks T || ownEvidenceStale S T)) = true) :
    implements T = true ∨ ownEvidenceStale S T = false := by sorry

/-- A task the pass moves on: it waits for its attestation at a step, so its pass records nothing, and the pass's guard
left it holding no fail of its own, or implementing. -/
theorem moveOK_settle {a y F : Stepping} {n : Nat} (hK : KpE a y) (hF : KpE a F)
    (hT : y.s.tasks.getD n default = F.s.tasks.getD n default)
    (hr : (F.s.tasks.getD n default).state = TaskRunning)
    (hw : (F.s.tasks.getD n default).wait = WaitAttestation)
    (hok : (stepAt (F.s.tasks.getD n default) (F.s.tasks.getD n default).«at»).2 = true)
    (hg : implements (F.s.tasks.getD n default) = true ∨
      ownEvidenceStale F.s (F.s.tasks.getD n default) = false) : MoveOK y n := by sorry

/-- One pass of the settle (`settlePass`, the walk of `ProgressReport.pass_keeps_of`) keeps the frame: each move on is
of a task that waits for its attestation, whose guard the pass read on the list the finish left. -/
theorem KpE.settlePass {a x : Stepping} (h : KpE a x) : KpE a (Workflow.settlePass x) := by sorry

/-- The rerun of the done attesters: each it rejoins is done, so has started. -/
theorem KpE.rerunDone {a x : Stepping} (h : KpE a x) : KpE a (Workflow.rerunDone x) := by sorry

theorem KpE.settleAttestations {a x : Stepping} (h : KpE a x) : KpE a (Workflow.settleAttestations x) := by sorry

/-! ### The writers of evidence

A writer of evidence leaves the frame `KpE` (its evidence changes), so the walk re-anchors after it: `HK` is the
frame's anchor, a stepping with distinct ids that keeps the invariant. -/

/-- A stepping the walk can anchor at: distinct task ids, the invariant, and its sibling `StartsKept`. -/
def HK (x : Stepping) : Prop := (x.s.tasks.map (·.id)).Nodup ∧ HeadsKept x.s ∧ StartsKept x.s

theorem KpE.hk {a x : Stepping} (h : KpE a x) : HK x := by sorry

theorem HK.kpe {x : Stepping} (h : HK x) : KpE x x := by sorry

/-- The row `evidenceOf` matches (`Attest.lean:165`). -/
def evMatchH (task attester : String) (position : Int64) (a : Attestation) : Bool :=
  a.task == task && a.attester == attester && a.position == position

theorem evidenceOf_findH (ev : List Attestation) (task attester : String) (position : Int64) :
    evidenceOf ev task attester position =
      ((ev.find? (evMatchH task attester position)).getD default,
        (ev.find? (evMatchH task attester position)).isSome) := by sorry

theorem find?_set_neH {α : Type} {p : α → Bool} {a : α} (ha : p a = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i a).find? p = l.find? p
  := by sorry

theorem find?_insert_neH {α : Type} {p : α → Bool} {a : α} (ha : p a = false) (l : List α) (i : Nat) :
    (l.take i ++ a :: l.drop i).find? p = l.find? p := by sorry

/-- `put` changes no first match of a key it does not write. -/
theorem find?_put_neH {α : Type} [Inhabited α] {l : List α} {v : α} {cmp : α → α → Ordering} {p : α → Bool}
    (hv : p v = false) (heq : ∀ x, cmp x v = .eq → p x = false) : (put l v cmp).find? p = l.find? p := by sorry

/-- The evidence's key order (`putAttestation`'s comparator, `Attest.lean:180-181`). -/
def evKeyH (a b : Attestation) : Ordering :=
  (compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))

theorem evKey_eqH {a b : Attestation} (h : evKeyH a b = .eq) :
    a.task = b.task ∧ a.attester = b.attester ∧ a.position = b.position := by sorry

theorem evMatch_keyH {x a : Attestation} {task att : String} {pos : Int64} (h : evKeyH x a = .eq) :
    evMatchH task att pos x = evMatchH task att pos a := by sorry

theorem putAttestation_eqH (ev : List Attestation) (a : Attestation) :
    putAttestation ev a =
      if ((evidenceOf ev a.task a.attester a.position).2 &&
          ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
            (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt)) = true then ev
      else put ev a evKeyH := by sorry

/-- `putAttestation` changes no row of another key, in any order of the evidence. -/
theorem evidenceOf_put_neH {ev : List Attestation} {a : Attestation} {task att : String} {pos : Int64}
    (h : evMatchH task att pos a = false) :
    evidenceOf (putAttestation ev a) task att pos = evidenceOf ev task att pos := by sorry

/-- A task keeps `WaitOK` where one attestation is put, unless the attestation is its own and it waits. -/
theorem waitOK_putAttestation {s : State} {u : Task} {a : Attestation} (hW : WaitOK s u)
    (h : a.attester = u.id → u.wait ≠ WaitAttestation) :
    WaitOK { s with evidence := putAttestation s.evidence a } u := by sorry

theorem heads_putAttestation {s : State} {a : Attestation} (h : HeadsKept s)
    (hw : ∀ u ∈ s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HeadsKept { s with evidence := putAttestation s.evidence a } := by sorry

/-- A stepping that puts one attestation, of no waiting task's own key, stays an anchor. -/
theorem HK.put {x : Stepping} {a : Attestation} (h : HK x)
    (hw : ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HK { x with s.evidence := putAttestation x.s.evidence a } := by sorry

/-- `keepAttestations`' first loop keeps the anchor where no row it puts is a waiting task's own. -/
theorem HK.keepEvidence {x : Stepping} {kept : List Attestation} (h : HK x)
    (hk : ∀ a ∈ kept, ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HK (_root_.ProgressLine.Workflow.keepEvidence x kept) ∧ (_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks = x.s.tasks := by sorry

theorem joinedOf_fields (u : Task) (r : Report) :
    shape (joinedOf u r) = shape u ∧ (joinedOf u r).«at» = u.«at» ∧ (joinedOf u r).passedHead = u.passedHead ∧
      (joinedOf u r).state = u.state ∧ (joinedOf u r).wait = u.wait := by sorry

/-- A report's evidence and joined head (`keepAttestations`) keep the anchor where no row it keeps is a waiting
task's own. -/
theorem HK.keepAttestations {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : HK x)
    (hk : ∀ a ∈ kept, ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HK (Workflow.keepAttestations x ti r kept) := by sorry

/-! ### The rows a report keeps -/

theorem mem_ite_nilH {α : Type} {c : Prop} [Decidable c] {a : α} {X : List α} (h : a ∈ (if c then [] else X)) :
    ¬ c ∧ a ∈ X := by sorry

theorem keptLoop {l : List Input}
    {f : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hf : ∀ x u, (∃ v : List Attestation × String × String, v.1 = [] ∧ f x u = pure (.done (some v, ()))) ∨
      f x u = pure (.yield (none, ()))) :
    ∀ v, (Id.run (forIn l (none, ()) f)).1 = some v → v.1 = [] := by sorry

theorem attestationsKept_attester (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.attester = t.id := by sorry

/-- Every row a report keeps is its task's own, and only a task that waits for nothing keeps rows: `attestationOf`
refuses ATTESTATION_WAITING before its rows (`Attest.lean:482-483`). -/
theorem attestationOf_kept (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    ∀ a ∈ (attestationOf s t row entry r current late).1, a.attester = t.id ∧ t.wait = "" := by sorry

/-- The step once rule 17 took a report (`takenSt`) is an anchor: its row is put in order, and the rows it keeps are
its task's own, kept only where that task waits for nothing. -/
theorem HK.takenSt {s : State} {t : Core.Time} {r : Report} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (hti : Case.index s r < s.tasks.length) : HK (_root_.ProgressLine.Workflow.takenSt s t r) := by sorry

/-! ### The head a report's pass records -/

/-- Two tasks that agree on what a pass reads of them. -/
def Agree (u v : Task) : Prop :=
  u.id = v.id ∧ u.«at» = v.«at» ∧ u.line = v.line ∧ u.wait = v.wait ∧ u.pullState = v.pullState ∧
    u.pullHead = v.pullHead ∧ u.state = v.state

theorem Agree.refl (u : Task) : Agree u u := by sorry

theorem stepAt_line {u v : Task} (h : u.line = v.line) (p : Int64) : stepAt u p = stepAt v p := by sorry

/-- A task that agrees with one at a step stands at a step. -/
theorem stepOk_of_agree {u v : Task} (hag : Agree u v) (h : (stepAt v v.«at»).2 = true) :
    (stepAt u u.«at»).2 = true := by sorry

theorem isStepPlace_line {u v : Task} (h : u.line = v.line) (p : Int64) : isStepPlace u p = isStepPlace v p := by sorry

theorem lastImplementation_line {u v : Task} (h : u.line = v.line) : lastImplementation u = lastImplementation v := by sorry

theorem passRecordsHead_agree {s s' : State} {u v : Task} (ha : s.attests = s'.attests) (h : Agree u v) :
    passRecordsHead s u = passRecordsHead s' v := by sorry

theorem passHeadOf_agree {u v : Task} (h : Agree u v) (row : Row) : passHeadOf u row = passHeadOf v row := by sorry

theorem passHeadOf_rows {T : Task} {a b : Row} (h1 : a.commit = b.commit) (h2 : a.decision.state = b.decision.state)
    (h3 : a.decision.head = b.decision.head) : passHeadOf T a = passHeadOf T b := by sorry

/-- The pass of `T`, on the plan and rows of `S`, records a non-empty head wherever it records one. -/
def HeadAt (S : State) (T : Task) : Prop :=
  Shape T → passRecordsHead S T = true → passHeadOf T (rowAt S.rows T.id T.«at» (stepAt T T.«at»).1.role) ≠ ""

/-- A task that agrees with `T`, whose pass `HeadAt` reads and which stands at no acceptance, records a non-empty head
wherever it records one: off the owner's sign-off the head is `passHeadOf`'s (`passHead_at_eq`). -/
theorem headOK_of_agree {x : Stepping} {ti : Nat} {S : State} {T : Task} (h : HeadAt S T)
    (ha : x.s.attests = S.attests) (hr : x.s.rows = S.rows) (hT : Agree (x.s.tasks.getD ti default) T)
    (hna : (stepAt T T.«at»).1.phase ≠ Accepting) :
    HeadOK x ti := by sorry

/-! ### The row a report writes -/

theorem rowBefore_ne {a b : Row} (h : RowBefore a b) : ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role) := by sorry

theorem rowOf_unique : ∀ {l : List Row} {x : Row}, RowsSorted l → x ∈ l →
    rowOf l x.task x.place x.role = (x, true)
  := by sorry

/-- The row `putRow` writes is the row of its key, where the rows are sorted. -/
theorem rowAt_putRow_self {rows : List Row} (hs : RowsSorted rows) (row : Row) :
    rowAt (putRow rows row) row.task row.place row.role = row := by sorry

theorem rolePlace_at {T : Task} {role : String} (hok : (stepAt T T.«at»).2 = true)
    (hr : (stepAt T T.«at»).1.role = role) : rolePlace T role = T.«at» := by sorry

/-- A task that stands at a phase of a step and has not passed runs at that step. -/
theorem standing_run {T : Task} {P : Phase} (hst : standing T = P) (hp : T.state ≠ TaskPassed)
    (h1 : P ≠ Admitted) (h2 : P ≠ Held) (h3 : P ≠ AwaitingChildren) (h4 : P ≠ Verifying) (h5 : P ≠ Done) :
    T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase = P := by sorry

/-! ### What rule 14c leaves of a waiting task -/

/-- Rule 14c (`attestCode`) passes a current report that is not a late review only where the step attests nothing on
the plan, or the task waits for nothing. -/
theorem code_cases {s : State} {t : Task} {row : Row} {entry : Run} {r : Report}
    (hc : AttestRules.attestCode s t row entry r true false = "") :
    ¬ (s.attests = true ∧ isStepPlace t t.«at» = true) ∨ attestedInputs s t t.«at» = [] ∨ t.wait = "" := by sorry

theorem attestedInputs_attests {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    s.attests = true := by sorry

theorem isStepPlace_of_attests {T : Task} {p : Int64} (hS : Shape T) (hok : (stepAt T p).2 = true)
    (hatt : (stepAt T p).1.attests = true) : isStepPlace T p = true := by sorry

/-- Where rule 14c let the report through, its task, waiting for its attestation, holds no fail of its own. -/
theorem no_failHeld_of_code {s S : State} {T T' : Task}
    (hcode : ¬ (s.attests = true ∧ isStepPlace T T.«at» = true) ∨ attestedInputs s T T.«at» = [] ∨ T.wait = "")
    (hS : Shape T') (ha : S.attests = s.attests) (hsh : S.tasks.map shape = s.tasks.map shape)
    (hT : shape T' = shape T) (hat : T'.«at» = T.«at») (hw : T'.wait = T.wait) :
    T'.wait = WaitAttestation → ¬ FailHeld S T' := by sorry

/-! ### Rule 16's place -/

theorem returnNoPlanWords_ne (n : Int64) (issue : String) : returnNoPlanWords n issue ≠ "" := by sorry

theorem returnNoStepWords_ne (n : Int64) (task issue : String) (reported : Phase) (roles : String) :
    returnNoStepWords n task issue reported roles ≠ "" := by sorry

theorem returnPastWords_ne (n steps : Int64) (task issue sent : String) :
    returnPastWords n task issue steps sent ≠ "" := by sorry

theorem returnNotBeforeWords_ne (n : Int64) (role task issue sent : String) :
    returnNotBeforeWords n role task issue sent ≠ "" := by sorry

theorem pure_neH {x : String} (hx : x ≠ "") : (pure x : Id String) ≠ "" := by sorry

/-- A place rule 16 lets a fail name is before the place of the step that failed (`ProgressReport.returnRefusal_lt`,
`ProgressReportFrame.lean`, copied: that module is not imported here). -/
theorem returnRefusal_lt (t : Task) (site : Int64) (issue : String) (rep : Phase) (n : Int64)
    (h : returnRefusal issue t site rep n = "") : n < site := by sorry

/-- A taken report of its task's current run returns, where it names a place, to one before its task's place
(`ProgressReport.returnTo_lt`, copied). -/
theorem returnTo_lt {s : State} {r : Report} (h : Taken s r) (hC : Case.current s r = true) (hp : 0 < r.returnTo) :
    r.returnTo < (Case.task s r).«at» := by sorry

/-! ### An approved round -/

theorem pullRound_approved {at_ : Core.Time} {row : Row} {d : ReviewDecision} {pr : Option PullRequest} {own : Bool}
    (h : (pullRound at_ row d pr own).outcome = .roundApproved) : d.state = DecisionApproved := by sorry

theorem bind_forIn_inv {α γ δ : Type} (P : γ → Prop) (Q : δ → Prop) (l : List α) (init : γ)
    (f : α → γ → Id (ForInStep γ)) (k : γ → Id δ) (h0 : P init) (hs : ∀ a b, P b → P (ForInStep.run (f a b)))
    (hk : ∀ p, P p → Q (Id.run (k p))) : Q (Id.run (forIn l init f >>= k)) := by sorry

/-- A review round approves only where the row's own decision approves (`reviewRound`'s own pull request's round; a
linked one replaces it only with a round stuck or open, or returns its rejection). -/
theorem reviewRound_approved {s : State} {t : Task} {row : Row} {at_ : Core.Time}
    (h : (reviewRound s t row at_).outcome = .roundApproved) : row.decision.state = DecisionApproved := by sorry

/-! ### A put of a fail keeps a waiting task's own fail -/

theorem find?_set_cases {α : Type} {p : α → Bool} {a : α} (ha : p a = true) :
    ∀ (l : List α) (i : Nat), (l.set i a).find? p = l.find? p ∨ (l.set i a).find? p = some a
  := by sorry

theorem find?_insert_cases {α : Type} {p : α → Bool} {a : α} (ha : p a = true) (l : List α) (i : Nat) :
    (l.take i ++ a :: l.drop i).find? p = l.find? p ∨ (l.take i ++ a :: l.drop i).find? p = some a := by sorry

theorem find?_put_cases {α : Type} [Inhabited α] {l : List α} {v : α} {cmp : α → α → Ordering} {p : α → Bool}
    (hv : p v = true) : (put l v cmp).find? p = l.find? p ∨ (put l v cmp).find? p = some v := by sorry

theorem evidenceOf_put_cases {ev : List Attestation} {a : Attestation} {task att : String} {pos : Int64}
    (h : evMatchH task att pos a = true) :
    evidenceOf (putAttestation ev a) task att pos = evidenceOf ev task att pos ∨
      evidenceOf (putAttestation ev a) task att pos = (a, true) := by sorry

/-- A task keeps `WaitOK` where one attestation is put, unless the attestation is its own pass and it waits. -/
theorem waitOK_putAttestation' {s : State} {u : Task} {a : Attestation} (hW : WaitOK s u)
    (h : a.attester = u.id → u.wait ≠ WaitAttestation ∨ a.verdict ≠ VerdictPass) :
    WaitOK { s with evidence := putAttestation s.evidence a } u := by sorry

theorem HK.put' {x : Stepping} {a : Attestation} (h : HK x)
    (hw : ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation ∨ a.verdict ≠ VerdictPass) :
    HK { x with s.evidence := putAttestation x.s.evidence a } := by sorry

/-! ### The tasks a report's taking leaves -/

/-- `x`'s tasks agree with `y`'s on their shapes and on what a pass reads of each. -/
def SameTasks (x y : List Task) : Prop :=
  x.map shape = y.map shape ∧ ∀ i, Agree (x.getD i default) (y.getD i default)

theorem SameTasks.refl (l : List Task) : SameTasks l l := by sorry

theorem SameTasks.length {x y : List Task} (h : SameTasks x y) : x.length = y.length := by sorry

theorem sameTasks_put (l : List Task) (i : Nat) (T : Task) (hsh : shape T = shape (l.getD i default))
    (hag : Agree T (l.getD i default)) : SameTasks (putTask l i T) l := by sorry

theorem keepEvidence_facts (x : Stepping) (kept : List Attestation) :
    (_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks = x.s.tasks ∧ (_root_.ProgressLine.Workflow.keepEvidence x kept).s.rows = x.s.rows ∧
      (_root_.ProgressLine.Workflow.keepEvidence x kept).s.attests = x.s.attests := by sorry

theorem joinedOf_more (u : Task) (r : Report) :
    (joinedOf u r).id = u.id ∧ (joinedOf u r).line = u.line ∧ (joinedOf u r).pullState = u.pullState ∧
      (joinedOf u r).pullHead = u.pullHead := by sorry

theorem keepAttestations_facts (x : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    SameTasks (Workflow.keepAttestations x ti r kept).s.tasks x.s.tasks ∧
      (Workflow.keepAttestations x ti r kept).s.rows = x.s.rows ∧
      (Workflow.keepAttestations x ti r kept).s.attests = x.s.attests := by sorry

theorem keep_facts_of {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} {L : List Task}
    {R : List Row} {a : Bool} (h1 : x.s.tasks = L) (h2 : x.s.rows = R) (h3 : x.s.attests = a) :
    SameTasks (Workflow.keepAttestations x ti r kept).s.tasks L ∧
      (Workflow.keepAttestations x ti r kept).s.rows = R ∧ (Workflow.keepAttestations x ti r kept).s.attests = a := by sorry

/-- What rule 17's taking leaves of the input: its tasks as `SameTasks` reads them, its row written, its plan. -/
theorem takenSt_facts (s : State) (t : Core.Time) (r : Report) :
    SameTasks (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks s.tasks ∧
      (_root_.ProgressLine.Workflow.takenSt s t r).s.rows = putRow s.rows (completedRow s t r) ∧
      (_root_.ProgressLine.Workflow.takenSt s t r).s.attests = s.attests := by sorry

theorem completedRow_fields (s : State) (t : Core.Time) (r : Report) :
    (completedRow s t r).task = (Case.row s r).task ∧ (completedRow s t r).place = (Case.row s r).place ∧
      (completedRow s t r).role = (Case.row s r).role ∧ (completedRow s t r).commit = r.commit ∧
      (completedRow s t r).decision.state = (Case.row s r).decision.state ∧
      (completedRow s t r).decision.head = (Case.row s r).decision.head := by sorry

theorem reviewedHead_fields (s : State) (row : Row) (entry : Run) (r : Report) :
    (reviewedHead s row entry r).task = row.task ∧ (reviewedHead s row entry r).place = row.place ∧
      (reviewedHead s row entry r).role = row.role ∧ (reviewedHead s row entry r).commit = row.commit ∧
      (reviewedHead s row entry r).decision = row.decision := by sorry

/-! ### Rule 16b's head -/

/-- The condition rule 16b reads of the taking's pass, at the place its report stands. -/
abbrev PassCond (s : State) (r : Report) : Bool :=
  Case.stands s r == Planning || Case.stands s r == Implementing ||
    (Case.stands s r == Testing || Case.stands s r == StepPhase) && r.verdict == VerdictPass ||
    Case.stands s r == Reviewing && ({ Case.row s r with commit := r.commit } : Row).decision.state == DecisionApproved

/-- **The head the taking's pass records is not empty**: rule 16b refused the report where the pass at its place
records a head and that head is empty; `ReportOfStep` puts the row it reads (`rolePlace t r.role`) at the key
`passAttested` reads, and the row the taking writes there is that row with the report's commit. -/
theorem headAt_report {s S : State} {t : Core.Time} {r : Report} (hT : Taken s r) (hR : ReportOfStep s r)
    (hc : Case.current s r = true) (ha : S.attests = s.attests)
    (hcond : PassCond s r = true ∨ Case.stands s r = Retro)
    (hrows : (completedRow s t r).task = (Case.task s r).id → (completedRow s t r).place = (Case.task s r).«at» →
      (completedRow s t r).role = r.role →
      (rowAt S.rows (Case.task s r).id (Case.task s r).«at» r.role).commit = r.commit ∧
      (rowAt S.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.state = (Case.row s r).decision.state ∧
      (rowAt S.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.head = (Case.row s r).decision.head) :
    HeadAt S (Case.task s r) := by sorry

/-- Rule 14c passed a current report that is not a late review. -/
theorem code_of_taken {s : State} {r : Report} (hT : Taken s r) (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false) :
    AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r true false = "" := by sorry

/-- **The move a taken report makes is `MoveOK`**: its head (rule 16b, `headAt_report`), and its task, where it waits
for its attestation, holds no fail of its own (rule 14c refused it otherwise). -/
theorem moveOK_report {s : State} {t : Core.Time} {r : Report} {X : Stepping} (hT : Taken s r)
    (hR : ReportOfStep s r) (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false)
    (hsame : SameTasks X.s.tasks s.tasks) (ha : X.s.attests = s.attests)
    (hcond : PassCond s r = true ∨ Case.stands s r = Retro)
    (hrows : (completedRow s t r).task = (Case.task s r).id → (completedRow s t r).place = (Case.task s r).«at» →
      (completedRow s t r).role = r.role →
      (rowAt X.s.rows (Case.task s r).id (Case.task s r).«at» r.role).commit = r.commit ∧
      (rowAt X.s.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.state =
        (Case.row s r).decision.state ∧
      (rowAt X.s.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.head =
        (Case.row s r).decision.head) :
    MoveOK X (Case.index s r) := by sorry

/-! ### The functions of a taken report -/

theorem KpE.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KpE a x) : KpE a (Workflow.tellLateReview x ti entry c row) := by sorry

theorem KpE.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KpE a x) :
    KpE a (Workflow.mergerCompleted x r entry) := by sorry

theorem HK.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : HK x) :
    HK (Workflow.rejectedAttestation x t row).2 := by sorry

theorem bind_forIn_optR {α γ δ : Type} {c : Bool × Stepping} {Q : δ → Prop} {R : γ → Prop}
    (l : List α) (init : Option (Bool × Stepping) × γ)
    (f : α → Option (Bool × Stepping) × γ → Id (ForInStep (Option (Bool × Stepping) × γ)))
    (k : Option (Bool × Stepping) × γ → Id δ)
    (h0 : (init.1 = none ∨ init.1 = some c) ∧ R init.2)
    (hs : ∀ a b, (b.1 = none ∨ b.1 = some c) ∧ R b.2 →
      ((ForInStep.run (f a b)).1 = none ∨ (ForInStep.run (f a b)).1 = some c) ∧ R (ForInStep.run (f a b)).2)
    (hk : ∀ p : Option (Bool × Stepping) × γ, (p.1 = none ∨ p.1 = some c) ∧ R p.2 → Q (k p)) :
    Q (Id.run (forIn l init f >>= k)) := by sorry

theorem HK.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : HK x) (ht : t ∈ x.s.tasks) :
    HK (Workflow.approveAttestation x t row).2 := by sorry

theorem approve_wait {x : Stepping} {t : Task} {row : Row} (h : (Workflow.approveAttestation x t row).1 = true)
    (hin : attestedInputs x.s t t.«at» ≠ []) : t.wait = "" := by sorry

/-- A review round's settle (`settleRound`) of a task at a step: its writers of evidence keep the anchor, and its move
on is `MoveOK` where its approval is (`hhead`). -/
theorem HK.settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : HK x) (hti : ti < x.s.tasks.length)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hhead : (reviewRound x.s (x.s.tasks.getD ti default) row at').outcome = .roundApproved → HeadOK x ti)
    (hnd : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    HK (Workflow.settleRound x ti row before at' c n w) := by sorry

/-! ## The report event -/

theorem KpE.readStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KpE a x) :
    KpE a (_root_.ProgressLine.Workflow.readStep s t r x) := by sorry

theorem KpE.rateStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KpE a x) :
    KpE a (_root_.ProgressLine.Workflow.rateStep s t r x) := by sorry

/-- A taken report's task stands in the state. -/
theorem taken_index {s : State} {r : Report} (hT : Taken s r) : Case.index s r < s.tasks.length := by sorry

theorem rowAt_put_key {R : List Row} {C : Row} (hs : RowsSorted R) {id : String} {p : Int64} {role : String}
    (h1 : C.task = id) (h2 : C.place = p) (h3 : C.role = role) : rowAt (putRow R C) id p role = C := by sorry

/-- The rows `R` hold, at the key of the row rule 17 writes, that row's commit and decision (`moveOK_report`'s
premise on the rows). -/
def RowsTaken (s : State) (t : Core.Time) (r : Report) (R : List Row) : Prop :=
  (completedRow s t r).task = (Case.task s r).id → (completedRow s t r).place = (Case.task s r).«at» →
    (completedRow s t r).role = r.role →
    (rowAt R (Case.task s r).id (Case.task s r).«at» r.role).commit = r.commit ∧
    (rowAt R (Case.task s r).id (Case.task s r).«at» r.role).decision.state = (Case.row s r).decision.state ∧
    (rowAt R (Case.task s r).id (Case.task s r).«at» r.role).decision.head = (Case.row s r).decision.head

theorem rowsTaken_put (s : State) (t : Core.Time) (r : Report) (hs : RowsSorted s.rows) :
    RowsTaken s t r (putRow s.rows (completedRow s t r)) := by sorry

theorem rowsTaken_step (s : State) (t : Core.Time) (r : Report) (hs : RowsSorted s.rows) :
    RowsTaken s t r (putRow (putRow s.rows (completedRow s t r))
      (reviewedHead s (completedRow s t r) (Case.entry s r) r)) := by sorry

/-- **A taken report's stepping before the settle is an anchor** (`afterTaken`, `Proofs.lean`): its writes of the
evidence (`takenSt`, `settleRound`) keep the invariant, and each move it makes is `MoveOK` (`moveOK_report`: rule
16b's head, read at the reporting role's row, which `ReportOfStep` puts at the task's own step). -/
theorem HK.afterTaken {s : State} {t : Core.Time} {r : Report} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (hT : Taken s r) (hR : ReportOfStep s r) : HK (_root_.ProgressLine.Workflow.afterTaken s t r) := by sorry

theorem kept_refuse {a X : Stepping} {status : Int64} {code w : String} (h : KpE a X) :
    HeadsKept (refuse X status code w).1 ∧ StartsKept (refuse X status code w).1 := by sorry

theorem kept_refuseSpent {a X : Stepping} {r : Report} {code w : String} (h : KpE a X) :
    HeadsKept (refuseSpent X r code w).1 ∧ StartsKept (refuseSpent X r code w).1 := by sorry

/-- **A report keeps the invariant and its sibling**, where its task has distinct ids and the report is of the step its
task stands at (`ReportOfStep`, the input contract `cx_foreignRoleReport` shows is needed): a refusal writes no task,
and a taken report's stepping is an anchor (`HK.afterTaken`) that the settle of the attestations keeps
(`KpE.settleAttestations`). -/
theorem heads_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (hR : ReportOfStep s r) : HeadsKept (report s t r).1 ∧ StartsKept (report s t r).1 := by sorry

/-! ## The other events -/

/-- A task that stands at a phase of a step stands at a step of that phase. -/
theorem standing_ok {T : Task} {P : Phase} (hst : standing T = P) (h1 : P ≠ Admitted) (h2 : P ≠ Held)
    (h3 : P ≠ AwaitingChildren) (h4 : P ≠ Verifying) (h5 : P ≠ Done) :
    (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase = P := by sorry

/-- The step a place of a line of fewer than `2 ^ 62` steps answers is a step of the line. -/
theorem stepAt_mem {T : Task} (hN : T.line.length < 2 ^ 62) {p : Int64} (h : (stepAt T p).2 = true) :
    (stepAt T p).1 ∈ T.line := by sorry

/-- **The pull request event's input contract the walk reads.** An own pull request event whose pull request lets an
implementation move (`appliesImplementation`) moves on the task it names where that task stands at its implementation
and its implementer's row holds the pull request's head (`pullRequestEvent`, `Step.lean`); the pass records that row's
commit (`passHeadOf`). The contract: such a pull request names a head, and the step of the implementation the task
stands at is of the type implementation (the implementer's role is of the type implementation, `plan.builtinRoles`,
`plan/plan.go:508`, and the adapter marks a step of that type as implementing, `corerun/workflowcore/line.go:172-173`),
so a task that waits for its attestation there implements (`MoveOK`'s second part). -/
def PullOfStep (s : State) (p : PullRequestEvent) : Prop :=
  p.own = true → appliesImplementation p.pullRequest = true →
    p.pullRequest.head ≠ "" ∧
      ((stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default)
          (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at»).1.phase = Implementing →
        (stepAt (s.tasks.getD (taskIndex s.tasks p.task).1 default)
          (s.tasks.getD (taskIndex s.tasks p.task).1 default).«at»).1.implements = true)

theorem passHeadOf_commit {T : Task} {row : Row} (hph : (stepAt T T.«at»).1.phase ≠ Reviewing)
    (hc : row.commit ≠ "") : passHeadOf T row ≠ "" := by sorry

/-- The move an own pull request event makes is `MoveOK`: the pass records the implementer's row's commit, the pull
request's head, and a task that waits there implements (`PullOfStep`). -/
theorem pull_moveOK {s : State} {X : Stepping} {p : PullRequestEvent} (hP : PullOfStep s p)
    (hown : ¬ (!p.own) = true)
    (hst : ¬ (!(taskIndex s.tasks p.task).snd ||
      standing (s.tasks.getD (taskIndex s.tasks p.task).fst default) != Implementing) = true)
    (hcm : ((rowAt s.rows (s.tasks.getD (taskIndex s.tasks p.task).fst default).id
      (rolePlace (s.tasks.getD (taskIndex s.tasks p.task).fst default) Implementer) Implementer).commit ==
      p.pullRequest.head) = true)
    (hlet : (!s.lingers && appliesImplementation p.pullRequest) = true)
    (ht : X.s.tasks = s.tasks) (hr : X.s.rows = s.rows) (ha : X.s.attests = s.attests) :
    MoveOK X (taskIndex s.tasks p.task).fst := by sorry

/-- The end of a merge run (`endMergeRun`): an owed task mooted, the end step emitted, the run dropped. -/
theorem KpE.openRuns {a x : Stepping} {l : List OpenRun} (h : KpE a x) : KpE a { x with s.openRuns := l } := by sorry

theorem KpE.endMergeRun {a x : Stepping} {r : OpenRun} (h : KpE a x) : KpE a (endMergeRun x r) := by sorry

/-- A task's own pull request while it stands at its merge (`atMergePull`): the merge run ended, the merger told, the
merger started on it (`enter`, of the task at its index, past place 0), or the state as it was. -/
theorem KpE.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KpE a x) (ht : EnterK a t)
    (h0 : t.«at» ≠ 0) (hti : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t) :
    KpE a (atMergePull x t pr) := by sorry

/-- The task an own pull request event finds at its merge stands past place 0 and is the task at its index. -/
theorem merging_found {s : State} {id : String} (hN : (s.tasks.map (·.id)).Nodup)
    (h : ((taskIndex s.tasks id).2 && standing (s.tasks.getD (taskIndex s.tasks id).1 default) == Merging) = true) :
    (s.tasks.getD (taskIndex s.tasks id).1 default).«at» ≠ 0 ∧
      s.tasks.getD (taskIndex s.tasks (s.tasks.getD (taskIndex s.tasks id).1 default).id).1 default =
        s.tasks.getD (taskIndex s.tasks id).1 default := by sorry

theorem heads_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s) (hP : PullOfStep s p) :
    HeadsKept (pullRequestEvent s at_ p).1 ∧ StartsKept (pullRequestEvent s at_ p).1 := by sorry

/-- A pass of `agentAvailable`'s first loop: an invalid wait mooted. -/
macro "heads_moot_body" : tactic => `(tactic| (
  split
  · split
    · exact KpE.mootAgentWait ‹_›
    · assumption
  · assumption))

/-- A wait for an agent that `invalidAgentWait` keeps names a task running, awaiting or held for its children, or
held: not done (`invalidAgentWait`, `Step.lean:94-95`). -/
theorem invalidAgentWait_notDone {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    isDone (s.tasks.getD (taskIndex s.tasks w.task).1 default) = false := by sorry

set_option hygiene false in
/-- A pass of `agentAvailable`'s starting loop, from `hb : KpE a b.1`: a waiter skipped, held (`holdsStart`), or its
task entered (`enterReady`) at the step it stood at, which `holdsStart` keeps (`holdsStart_task`). The task waits for
its agent (`invalidAgentWait`), so stands past place 0 (`StartOK`). -/
macro "heads_start_body" : tactic => `(tactic| (
  split
  · exact hb
  · rename_i hc
    simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
    obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, -⟩ := hc
    have h3' : invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := by simpa using h3
    have hz := (hb.task _).2.2.2.2 (Close.invalidAgentWait_keeps h3').2.2.1
    have hnd := invalidAgentWait_notDone h3'
    obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found (invalidAgentWait_found h3')
    split
    · try dsimp only [Id.run, ForInStep.value]
      repeat' kp_step
      all_goals first | exact hz | exact Or.inl (notCarried_of_notDone hnd)
    · rename_i hnh
      try dsimp only [Id.run, ForInStep.value]
      repeat' kp_step
      all_goals first
        | exact hz
        | exact Or.inl (notCarried_of_notDone hnd)
        | (obtain ⟨-, hl, ha⟩ := holdsStart_task (hf := Bool.eq_false_iff.mpr hnh)
            (ti := (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1)
            (by
              show (taskIndex (b.1.s.tasks.set _ _) _).1 = _
              rw [C5Frames.taskIndex_ids (C5Frames.map_id_set (l := b.1.s.tasks)
                (i := (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1)
                (x := { b.1.s.tasks.getD (taskIndex b.1.s.tasks (b.1.s.agentWaiters.getD b.2 default).task).1 default
                  with wait := "" }) rfl)]
              exact congrArg (fun x => (taskIndex b.1.s.tasks x).1) hid)
            (by
              show ((b.1.s.tasks.set _ _).getD _ default).id = _ ∧ ((b.1.s.tasks.set _ _).getD _ default).line = _ ∧
                ((b.1.s.tasks.set _ _).getD _ default).«at» = _
              rw [C5Frames.getD_set_self hlt]
              exact ⟨rfl, rfl, rfl⟩)
           rw [stepAt_line hl, ha]
           assumption)))

/-- `agentAvailable` keeps the invariant and its sibling: it moots waits, ends a wait and holds or enters its task at
the step it waited at. -/
theorem heads_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s) :
    HeadsKept (agentAvailable s at_ g point).1 ∧ StartsKept (agentAvailable s at_ g point).1 := by sorry

/-- An `AwaitAgent` keeps the invariant and its sibling (`AwaitAgentRepeat.awaitAgent_cases`): it changes nothing, ends
the task's wait, enters it at the step its start names (`enterReady`), or holds the start in a wait (`waitAgent`); the
start's place is a step of its task (`Takes`), so past place 0. -/
theorem heads_awaitAgent (s : State) (at_ : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) :
    HeadsKept (awaitAgent s at_ start).1 ∧ StartsKept (awaitAgent s at_ start).1 := by sorry

theorem heads_settle (s : State) (at_ : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) : HeadsKept (settle s at_).1 ∧ StartsKept (settle s at_).1 := by sorry

theorem heads_settleStart (s : State) (at_ : Core.Time) (p : StartPlace) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) :
    HeadsKept (settleStart s at_ p).1 ∧ StartsKept (settleStart s at_ p).1 := by sorry

/-- **Every core event keeps `HeadsKept` and `StartsKept`**, from a state whose tasks have distinct ids, where a report
is of the step its task stands at (`ReportOfStep`, `cx_foreignRoleReport`) and an own pull request event that moves an
implementation names a head (`PullOfStep`). -/
theorem step_headsKept (s : State) (e : Event) (hK : HeadsKept s) (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hR : e.kind = EventReport → ReportOfStep s e.report)
    (hP : e.kind = EventPullRequest → PullOfStep s e.pullRequest) :
    HeadsKept (step s e).1 ∧ StartsKept (step s e).1 := by sorry

/-- **Every core event keeps the tasks' ids distinct** (`DoneOnlyStep.step_doneOut`: a step keeps the tasks' shapes). -/
theorem step_nodup (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) :
    ((step s e).1.tasks.map (·.id)).Nodup := by sorry

/-! ## The engine's review writes (`ReviewHandler.lean`)

The engine's moves may err (`Option`): `OptH I o` says every result meets `I`. Its functions that write no evidence keep
the frame `KpE`; its writers of evidence keep the anchor `HK`. -/

/-- Every result of an `Option` computation meets `I`. -/
def OptH {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem optH_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : OptH I (pure a) := by sorry

theorem optH_failure {α : Type} {I : α → Prop} : OptH I (failure : Option α) := by sorry

theorem optH_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : OptH J m) (hk : ∀ a, J a → OptH I (k a)) : OptH I (m >>= k) := by sorry

theorem optH_dite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : c → OptH I a)
    (hb : ¬ c → OptH I b) : OptH I (if c then a else b) := by sorry

theorem optH_mono {α : Type} {I J : α → Prop} {o : Option α} (h : OptH I o) (hIJ : ∀ x, I x → J x) : OptH J o := by sorry

theorem optH_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : OptH I ((failure : Option α) >>= k) := by sorry

theorem optH_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → OptH (fun r => I r.value) (f a b)) : OptH I (forIn l init f) := by sorry

/-- A loop in `Option` whose state counts its passes: the pass over the element at index `j` starts at count `n + j`
and goes on at `n + j + 1` (`ProgressWrites.opt_forIn_count`, copied). -/
theorem optH_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Option (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      OptH (fun r => ∃ b'', r = ForInStep.yield (b'', n + j + 1) ∧ I b'') (f (l.getD j default) (b', n + j))) :
    OptH (fun r : β × Nat => I r.1) (forIn l (b, n) f) := by sorry

/-! ### Invariants of `Id` computations -/

/-- The result of an `Id` computation meets `I`. -/
def IdH {α : Type} (I : α → Prop) (m : Id α) : Prop := I (Id.run m)

theorem idH_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : IdH I (pure a) := by sorry

theorem idH_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Id α} {k : α → Id β}
    (hm : IdH J m) (hk : ∀ a, J a → IdH I (k a)) : IdH I (m >>= k) := by sorry

theorem idH_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → IdH (fun r => I r.value) (f a b)) : IdH I (forIn l init f) := by sorry

/-- A loop in `Id` whose state counts its passes (`optH_forIn_count`'s, in `Id`). -/
theorem idH_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Id (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      IdH (fun r => ∃ b'', r = ForInStep.yield (b'', n + j + 1) ∧ I b'') (f (l.getD j default) (b', n + j))) :
    IdH (fun r : β × Nat => I r.1) (forIn l (b, n) f) := by sorry

theorem optH_some {α : Type} {I : α → Prop} {a : α} (h : I a) : OptH I (some a) := by sorry

/-! ### The engine's functions that write no evidence -/

theorem KpE.keepCore {a b x : Stepping} (h : KpE a x) : KpE a (keepCore b x) := by sorry

theorem KpE.engineTell {a x : Stepping} {e : Effect} (h : KpE a x) : KpE a (engineTell x e) := by sorry

theorem KpE.arrived {a x : Stepping} (h : KpE a x) : KpE a (arrived x) := by sorry

theorem KpE.seeReview {a x : Stepping} {v : ReviewFact} (h : KpE a x) : KpE a (seeReview x v) := by sorry

theorem KpE.engineTellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KpE a x) : KpE a (engineTellStuckMergeState x t row r said) := by sorry

theorem KpE.engineStuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KpE a x) : KpE a (engineStuckRound x t row before r answered said) := by sorry

/-- A task made verifying at its merge keeps the rule: past every recording place, its passed head is recorded; it
stands at a step, so past place 0. -/
theorem tok_verifying' {a : State} {i : Nat} {T : Task} (hT : TOK a i T)
    (hm : (stepAt T T.«at»).1.phase = Merging) : TOK a i { T with state := TaskVerifying } := by sorry

theorem KpE.engineEnter {a x : Stepping} {ti : Nat} (h : KpE a x) : KpE a (engineEnter x ti) := by sorry

/-- The engine's wait for the attestation of the task at `ti`, which has started. -/
theorem KpE.engineWait {a x : Stepping} {ti : Nat} (h : KpE a x) (hw : WaitReady x ti)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) : KpE a (engineWait x ti) := by sorry

/-! ### The engine's finish of passed tasks -/

/-- What the engine's finish makes of a task: the task itself, or, where it passed, done waiting for nothing. -/
def FinT (t' t : Task) : Prop := t' = t ∨ t.state = TaskPassed ∧ t' = { t with state := TaskDone, wait := "" }

theorem FinT.trans {z y x : Task} (h1 : FinT z y) (h2 : FinT y x) : FinT z x := by sorry

/-- `y`, a stepping the engine's finish leaves from `x`: in the frame, each task `x`'s or `x`'s passed task made done. -/
def FinK (a x y : Stepping) : Prop := KpE a y ∧ ∀ k, FinT (y.s.tasks.getD k default) (x.s.tasks.getD k default)

theorem FinK.trans {a x y z : Stepping} (h1 : FinK a x y) (h2 : FinK a y z) : FinK a x z := by sorry

theorem finK_done {a x b : Stepping} {j : Nat} (hx : KpE a x) (hb : FinK a x b)
    (hp : (x.s.tasks.getD j default).state = TaskPassed) :
    FinK a x { b with s.tasks := (putTask b.s.tasks j
      { b.s.tasks.getD j default with state := TaskDone, wait := "" }) } := by sorry

theorem finK_finishPass' {a x : Stepping} (hx : KpE a x) : IdH (FinK a x) (engineFinishPass x) := by sorry

theorem finK_finishRounds' {a : Stepping} : ∀ {n : Nat} {x : Stepping}, KpE a x → FinK a x (engineFinishRounds n x)
  := by sorry

theorem finK_mergeAttested' {a x : Stepping} {ti : Nat} (hx : KpE a x) :
    IdH (fun p : Bool × Stepping => FinK a x p.2) (engineMergeAttested x ti) := by sorry

theorem finK_finishPass {a x : Stepping} (hx : KpE a x) : OptH (FinK a x) (engineFinishPass x) := by sorry

theorem finK_finishRounds {a : Stepping} {n : Nat} {x : Stepping} (hx : KpE a x) :
    OptH (FinK a x) (engineFinishRounds n x) := by sorry

theorem finK_mergeAttested {a x : Stepping} {ti : Nat} (hx : KpE a x) :
    OptH (fun p : Bool × Stepping => FinK a x p.2) (engineMergeAttested x ti) := by sorry

/-! ### `transition(TriggerReviewApproved)` (`engineMoveOn`) -/

/-- At its last step place a task stands past every place whose pass records its head, once it moves on. -/
theorem pastRecord_last {u : Task} (hS : Shape u) (h1 : isStepPlace u u.«at» = true)
    (h2 : isStepPlace u (u.«at» + 1) = false) : PastRecord u (u.«at» + 1) := by sorry

/-- **A pass's task carries its passed head past its last recording place** (`Passed1`), where the pass records `p` as
its head: kept, or not empty; and not empty wherever the pass records the head of a task at its last recording place
(`passed1_recorded`'s argument, for any pass so shaped: the engine's `engineMoveOn` as the copy's `passAttested`). -/
theorem passed1_spec {s : State} {T : Task} {p : String} (hG : Good s.attests T) (hW : WaitOK s T)
    (hWB : s.attests = true → Shape T → T.wait = WaitAttestation → implements T = true ∨ ¬ FailHeld s T)
    (hp : p = T.passedHead ∨ p ≠ "")
    (hp2 : passRecordsHead s T = true → (T.«at» == lastImplementation T || !implements T) = true → p ≠ "")
    (hnd : ¬ CarriedDone T)
    (U : Task) (hl : U.line = T.line) (hat : U.«at» = T.«at») (hph : U.passedHead = p) :
    Passed1 s.attests U := by sorry

/-- What the tail of `engineMoveOn` reads of the stepping `z` it runs on: the frame, and the task at `ti`, at `x`'s
task's place and line, carrying its passed head past its last recording place. -/
def MTail (a x : Stepping) (ti : Nat) (z : Stepping) : Prop :=
  KpE a z ∧ Passed1 a.s.attests (z.s.tasks.getD ti default) ∧
    (z.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line ∧
    (z.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at»

theorem mtail_put {a x : Stepping} {ti : Nat} {U : Task} (h : KpE a x) (hU : TOK a.s ti U)
    (hP : Passed1 a.s.attests U) (hl : U.line = (x.s.tasks.getD ti default).line)
    (hat : U.«at» = (x.s.tasks.getD ti default).«at») :
    MTail a x ti { x with s.tasks := putTask x.s.tasks ti U } := by sorry

/-- The pass recorded nothing (its condition, `passRecordsHead`, failed). -/
theorem mtail_none {a x : Stepping} {ti : Nat} (h : KpE a x)
    (hfw : x.s.attests = true → Shape (x.s.tasks.getD ti default) →
      (x.s.tasks.getD ti default).wait = WaitAttestation →
      implements (x.s.tasks.getD ti default) = true ∨ ¬ FailHeld x.s (x.s.tasks.getD ti default))
    (hC : ¬ (x.s.attests && isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
      (x.s.tasks.getD ti default).wait != WaitAttestation &&
      ((x.s.tasks.getD ti default).«at» == lastImplementation (x.s.tasks.getD ti default) ||
        isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
          !isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1))) = true)
    (hnd : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    MTail a x ti x := by sorry

/-- The pass recorded a non-empty head as the task's passed head. -/
theorem mtail_rec {a x : Stepping} {ti : Nat} {b : String} (h : KpE a x) (hb : b ≠ "") :
    MTail a x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := b, joinedHead := b }) } := by sorry

/-- The pass recorded the joined head alone: the task implements and stands past its last implementation step. -/
theorem mtail_keep {a x : Stepping} {ti : Nat} {b : String} (h : KpE a x)
    (hfw : x.s.attests = true → Shape (x.s.tasks.getD ti default) →
      (x.s.tasks.getD ti default).wait = WaitAttestation →
      implements (x.s.tasks.getD ti default) = true ∨ ¬ FailHeld x.s (x.s.tasks.getD ti default))
    (hI : ¬ ((x.s.tasks.getD ti default).«at» == lastImplementation (x.s.tasks.getD ti default) ||
      !implements (x.s.tasks.getD ti default)) = true)
    (hnd : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    MTail a x ti { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with joinedHead := b } } := by sorry

theorem mtail_gate {a x y : Stepping} {ti : Nat} (hT : MTail a x ti y) :
    OptH (fun p : Bool × Stepping => MTail a x ti p.2) (engineMergeAttested y ti) := by sorry

theorem tok_done' {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T)
    (hc : Int64.ofNat T.line.length < T.«at» + 1) (h0 : T.«at» ≠ 0) (st : TaskState) :
    TOK a i { T with state := st, wait := "" } := by sorry

theorem tok_next' {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T)
    (h1 : ¬ T.«at» < 1) : TOK a i { T with «at» := T.«at» + 1, wait := "" } := by sorry

theorem mtail_done {a x z : Stepping} {ti : Nat} (hT : MTail a x ti z)
    (h1 : ¬ (x.s.tasks.getD ti default).«at» < 1)
    (hc : (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    KpE a (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      state := doneState z.s (z.s.tasks.getD ti default), wait := "" } }) := by sorry

theorem mtail_next {a x z : Stepping} {ti : Nat} (hT : MTail a x ti z)
    (h1 : ¬ (x.s.tasks.getD ti default).«at» < 1) :
    KpE a (engineEnter (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      «at» := (z.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti) := by sorry

theorem mtail_wait {a x z : Stepping} {ti : Nat} {b0 b2 : Bool} {c : Task} (hT : MTail a x ti z)
    (h1x : ¬ (x.s.tasks.getD ti default).«at» < 1)
    (hg : (b0 && merges c && (isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
      !isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1)) && b2) = true) :
    KpE a (engineWait z ti) := by sorry

/-- The tail of `engineMoveOn` from a stepping `MTail` reads: the merge's gate, shut (the task waits) or open, then the
move past the line's end or to the next place; `H` puts the task at or past place 1. -/
macro "mtail_tac " T:term:max H:term:max : tactic => `(tactic| (
  refine optH_dite (fun hg => ?_) (fun _ => ?_)
  · refine optH_bind (mtail_gate $T) fun p hp => ?_
    refine optH_dite (fun _ => ?_) (fun _ => ?_)
    · exact optH_pure (mtail_wait hp $H hg)
    · refine optH_dite (fun hc => ?_) (fun _ => ?_)
      · exact optH_pure (mtail_done hp $H hc)
      · exact optH_pure (mtail_next hp $H)
  · refine optH_dite (fun hc => ?_) (fun _ => ?_)
    · have hD := mtail_done $T $H hc
      exact optH_pure hD
    · have hN := mtail_next $T $H
      exact optH_pure hN))

-- The unfolded transition carries its tail three times over; it needs the room.
set_option maxHeartbeats 2000000 in
/-- **`transition(TriggerReviewApproved)` keeps the frame**, where the reviewer's row holds a decision at a head (an
approved round's, `engineReviewRound_approved`) and its task, at a step and waiting for its attestation, holds no fail
of its own (or implements): the pass records the decision's head, and the move carries it (`MTail`). -/
theorem KpE.engineMoveOn {a x : Stepping} {ti : Nat} {row : Row} (h : KpE a x) (hrow : row.decision.head ≠ "")
    (hfw : x.s.attests = true → Shape (x.s.tasks.getD ti default) →
      (x.s.tasks.getD ti default).wait = WaitAttestation →
      implements (x.s.tasks.getD ti default) = true ∨ ¬ FailHeld x.s (x.s.tasks.getD ti default))
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hnd : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    OptH (KpE a) (engineMoveOn x ti row) := by sorry

/-! ### `transition(TriggerReviewRejected)` -/

/-- The engine's rejoin of an attester whose own work is on main (`engineRejoinAttester`, LEGION 2026-12-19
01:28:29Z), which has started: an attester that implements nothing goes back to its first attesting place, waiting for
its join (`SettleAttest.Rejoined`), which stands on a line of the shape `Shape`, so the wait for an attestation it
falls back to elsewhere is not reached there. -/
theorem KpE.engineRejoinAttester {a x : Stepping} {ti : Nat} (h : KpE a x)
    (himp : implements (x.s.tasks.getD ti default) = false) (hs : ¬ Unstarted (x.s.tasks.getD ti default)) :
    KpE a (engineRejoinAttester x ti) := by sorry

/-- The engine's return of the failed inputs of an attester that implements nothing and has started
(`engineReturnAttested`): it waits on its own fail where its own work is not on main, and is rejoined where it is
(`KpE.engineRejoinAttester`); each input it returns passed, so has started. -/
theorem KpE.engineReturnAttested {a x : Stepping} {ti : Nat} {row : Row} (h : KpE a x)
    (himp : implements (x.s.tasks.getD ti default) = false) (hs : ¬ Unstarted (x.s.tasks.getD ti default)) :
    OptH (KpE a) (engineReturnAttested x ti row) := by sorry

/-- The place a return with no named place gives a task past place 0 is past place 0. -/
theorem returnPlace_zero_ne {t : Task} (h0 : t.«at» ≠ 0) : returnPlace t 0 ≠ 0 := by sorry

/-- The engine's return of the work of the task at `ti`, which stands past place 0 (its round is open at a step). -/
theorem KpE.engineReturnWork {a x : Stepping} {ti : Nat} {row : Row} (h : KpE a x)
    (h0 : (x.s.tasks.getD ti default).«at» ≠ 0) : OptH (KpE a) (engineReturnWork x ti row) := by sorry

/-! ### The engine's writers of evidence and its round -/

theorem rjr_core (x : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    (engineRejectionReturnsWork x t row failed other).2.s.tasks = x.s.tasks ∧
    (engineRejectionReturnsWork x t row failed other).2.s.attests = x.s.attests ∧
    (engineRejectionReturnsWork x t row failed other).2.s.evidence = x.s.evidence ∧
    (engineRejectionReturnsWork x t row failed other).2.s.rows = x.s.rows := by sorry

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message alone
(`engineRejectionReturnsWork`), which keeps the anchor. -/
theorem HK.engineRejectionReturnsWork {x : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : HK x) : HK (engineRejectionReturnsWork x t row failed other).2 := by sorry

/-- The engine's rejection keeps the tasks and the plan (`engineRejectedAttestation`). -/
theorem rj_frame (x : Stepping) (t : Task) (row : Row) (other : Nat) :
    (engineRejectedAttestation x t row other).2.s.tasks = x.s.tasks ∧
      (engineRejectedAttestation x t row other).2.s.attests = x.s.attests := by sorry

/-- The engine's rejection writes one row, a fail, or the refusal's told mark and message
(`engineRejectedAttestation`), which keeps the anchor. -/
theorem HK.engineRejectedAttestation {x : Stepping} {t : Task} {row : Row} {other : Nat} (h : HK x) :
    HK (engineRejectedAttestation x t row other).2 := by sorry

theorem pullRound_approved' {at_ : Core.Time} {row : Row} {d : ReviewDecision} {pr : Option PullRequest}
    {own : Bool} (h : (pullRound at_ row d pr own).outcome = .roundApproved) :
    d.state = DecisionApproved ∧ d.head ≠ "" := by sorry

/-- An approved engine round approves on the reviewer's row's own decision, at a head. -/
theorem engineReviewRound_approved {s : State} {t : Task} {row : Row} {at_ : Core.Time}
    (h : (engineReviewRound s t row at_).outcome = .roundApproved) :
    row.decision.state = DecisionApproved ∧ row.decision.head ≠ "" := by sorry

/-- A loaded task whose engine round is open runs (`ProgressWrites.running_of_open`, copied). -/
theorem running_of_open {t : Task} (ho : reviewRoundOpen t = true) (hl : LoadedState t) :
    t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true := by sorry

/-- An engine round that rejects or approves is open (`ProgressWrites.open_of_outcome`, copied). -/
theorem open_of_outcome {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome = .roundRejected ∨
      (engineReviewRound s t row at').outcome = .roundApproved) : reviewRoundOpen t = true := by sorry

theorem lt_of_running {l : List Task} {i : Nat} (h : (l.getD i default).state = TaskRunning) : i < l.length := by sorry

/-- **The engine's settle of a review round keeps the anchor**, its task loaded: a rejection writes a fail and
returns the work (the task waits on its own fail off main, and is rejoined on main: `KpE.engineReturnWork`), an approval
writes passes and moves the task on at the decision's head (`KpE.engineMoveOn`), a stuck round writes rows, linked
decisions and the engine's tells. -/
theorem HK.engineSettleReview {x : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : HK x) (hl : LoadedState (x.s.tasks.getD ti default)) :
    OptH HK (engineSettleReview x ti row before said answered) := by sorry

theorem hk_fst_ite {P : State → Prop} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : P a.1)
    (hb : P b.1) : P (if c then a else b).1 := by sorry

theorem hk_settleMatch {P : State → Prop} {s : State} (hK : P s) {o : Option Stepping}
    (h : ∀ st, o = some st → P st.s) :
    P (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by sorry

theorem loaded_of {y : Stepping} {s : State} {ti : Nat} (he : y.s.tasks = s.tasks)
    (hl : LoadedState (s.tasks.getD ti default)) : LoadedState (y.s.tasks.getD ti default) := by sorry

/-- A stepping that keeps the tasks, the evidence and the plan of `s`, its rows sorted: what the handler's writes of
rows, linked pull requests and the move time leave (`ProgressSelfCoveredStep8.SameCore`'s reading for this invariant). -/
def HCore (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.evidence = s.evidence ∧ x.s.attests = s.attests ∧ RowsSorted x.s.rows

theorem HCore.of {x y : Stepping} {s : State} (h : HCore x s) (ht : y.s.tasks = x.s.tasks)
    (he : y.s.evidence = x.s.evidence) (ha : y.s.attests = x.s.attests) (hr : RowsSorted y.s.rows) : HCore y s := by sorry

theorem HCore.kept {x : Stepping} {s : State} (hK : HeadsKept s) (h : HCore x s) : HeadsKept x.s := by sorry

theorem HCore.both {x : Stepping} {s : State} (hK : HeadsKept s) (hS : StartsKept s) (h : HCore x s) :
    HeadsKept x.s ∧ StartsKept x.s := by sorry

theorem HCore.hk {x : Stepping} {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (h : HCore x s) : HK x := by sorry

/-- The settle of the round from a stepping of `s`'s core keeps the invariant and its sibling. -/
theorem settle_core {s : State} {x st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s) (hc : HCore x s)
    (hl : LoadedState (s.tasks.getD ti default))
    (hst : engineSettleReview x ti row before said answered = some st) : HeadsKept st.s ∧ StartsKept st.s := by sorry

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler keeps the invariant and its sibling** (`EngineWrite.reviewHandler`), its task
loaded: each exit is the state it read, a stepping its writes of rows, linked pull requests and the move time reach
(`HCore`), or the settle of the round from one (`HK.engineSettleReview`). The proof follows
`ProgressSelfCoveredStep8.reviewHandler_frame`. -/
theorem write_reviewHandler {s : State} {at_ : Core.Time} {v : ReviewFact} (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    HeadsKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 ∧ StartsKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by sorry

/-- **The engine's settle of a task's review round keeps the invariant** (`EngineWrite.roundSettle`), its task loaded;
where the settle errs it writes nothing. -/
theorem write_roundSettle {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    HeadsKept (roundSettle s at_ task before said answered).1 ∧
      StartsKept (roundSettle s at_ task before said answered).1 := by sorry

/-! ### The engine's rejection of an attester on main -/

/-- `ReviewHandler.mergedReviewing` with its running steps known (`Contract`): `m`, an attester that implements nothing,
stands at its review with no passed head, its own pull request merged to main. -/
def onMainReviewing : State := { ReviewHandler.mergedReviewing with runningAgentsKnown := true }

/-- **The route of dec3528a's handler, on the merged handler.** From `onMainReviewing` (which keeps `Inv`, `HeadsKept`
and `HeadsRecorded`), the reviewer's own request for changes (`ReviewHandler.changesRequested`) is a write the contract
admits. dec3528a's handler failed `a` and left `m`, on main by its own pull request, waiting for its attestation at no
passed head, which broke `HeadsKept` (`Faults/ReviewOnMainWaits.lean` is its witness). The merged handler
(review-handler 93e053b5, LEGION 2026-12-19 01:28:29Z) still fails `a` and rejoins `m` (`engineRejoinAttester`):
running at its first attesting place, waiting for its join, so `HeadsKept` holds after the write and after the fact's
close (`reviewFact`). -/
theorem reviewOnMain_rejoins :
    Inv onMainReviewing ∧ HeadsKept onMainReviewing ∧ HeadsRecorded onMainReviewing ∧
      EngineWrite onMainReviewing (_root_.ProgressLine.Workflow.reviewHandler onMainReviewing 200 ReviewHandler.changesRequested).1
        (handedOff onMainReviewing
          (_root_.ProgressLine.Workflow.reviewHandler onMainReviewing 200 ReviewHandler.changesRequested).1) [] ∧
      ((_root_.ProgressLine.Workflow.reviewHandler onMainReviewing 200 ReviewHandler.changesRequested).1.tasks.getD 1 default) =
        SettleAttest.Rejoined (onMainReviewing.tasks.getD 1 default) ∧
      HeadsKept (_root_.ProgressLine.Workflow.reviewHandler onMainReviewing 200 ReviewHandler.changesRequested).1 ∧
      HeadsKept (reviewFact onMainReviewing 200 ReviewHandler.changesRequested) := by sorry

/-! ## Every write, every act list, every fact and every run -/

/-! ## The engine's writes on `infra-6532/progress-b` (FactNext's `EngineWrite`)

Each write keeps the tasks' passed heads where they were recorded. The rows of a state after a write are the loader's,
sorted (`corerun/workflowcore/load.go:439-441`): every write lemma takes `RowsSorted s'.rows` as the loader contract
(ProgressProof's `LoaderContract`, to come). -/

/-- A write that keeps the tasks, the evidence and the plan keeps the invariant, its rows sorted. -/
theorem heads_rows {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows) (ht : s'.tasks = s.tasks)
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by sorry

/-- A write of one task at `i`, of its shape, that keeps the rule and waits as `WaitOK` reads it, its rows sorted. -/
theorem heads_setTask {s s' : State} {i : Nat} {T : Task} (h : HeadsKept s) (hr : RowsSorted s'.rows)
    (ht : s'.tasks = s.tasks.set i T) (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests)
    (hsh : shape T = shape (s.tasks.getD i default)) (hG : Good s.attests T) (hW : WaitOK s T) : HeadsKept s' := by sorry

/-- A write of the tasks that keeps each task's shape, place, state and passed head and makes no task wait for its
attestation, its evidence, plan and rows sorted. -/
theorem heads_carry {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, shape (s'.tasks.getD k default) = shape (s.tasks.getD k default) ∧
      (s'.tasks.getD k default).«at» = (s.tasks.getD k default).«at» ∧
      (s'.tasks.getD k default).state = (s.tasks.getD k default).state ∧
      (s'.tasks.getD k default).passedHead = (s.tasks.getD k default).passedHead ∧
      ((s'.tasks.getD k default).wait = WaitAttestation → (s.tasks.getD k default).wait = WaitAttestation)) :
    HeadsKept s' := by sorry

theorem clearHandoff_core (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).evidence = s.evidence ∧
      (clearHandoff s i).attests = s.attests := by sorry

theorem moveWrite_core (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (moveWrite s i t merger).tasks = s.tasks.set i t ∧ (moveWrite s i t merger).evidence = s.evidence ∧
      (moveWrite s i t merger).attests = s.attests := by sorry

/-! ### Each write -/

theorem writeB_readAnswer {s : State} (h : HeadsKept s) (i : Nat) (inputs : List Input) :
    HeadsKept (withTask s i { taskAt s i with
      joinedInputs := PullHeadRules.answered (taskAt s i) inputs,
      readCompared := (readInputs s (taskAt s i)).1, readComparedKnown := true }) := by sorry

theorem writeB_joinAnswer {s : State} (h : HeadsKept s) (i : Nat) (head : String) (inputs : List Input)
    (blocked : Bool) :
    HeadsKept (withTask s i { taskAt s i with
      wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }) := by sorry

theorem writeB_joinAgain {s : State} (h : HeadsKept s) (i : Nat) :
    HeadsKept (withTask s i { taskAt s i with joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) := by sorry

theorem writeB_joinUnqueue {s : State} (h : HeadsKept s) (i : Nat) :
    HeadsKept (withTask s i { taskAt s i with joinUnqueued := true }) := by sorry

/-- A step's pass records its head, never empty where it is the passed head (`EngineWrite.passHead`). -/
theorem writeB_passHead {s : State} (h : HeadsKept s) (i : Nat) (head : String) (passed : Bool)
    (hw : (taskAt s i).wait ≠ WaitAttestation) (hne : passed = true → head ≠ "") :
    HeadsKept (withTask s i { taskAt s i with
      joinedHead := head, passedHead := if passed then head else (taskAt s i).passedHead }) := by sorry

/-- A task's wait for its attestation, carrying a head or a fail of its own (`EngineWrite.waitAttest`). -/
theorem writeB_waitAttest {s : State} (h : HeadsKept s) (i : Nat) (ra : List AgentOccupant)
    (hn : (taskAt s i).passedHead ≠ "") :
    HeadsKept { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } := by sorry

/-- The start of a ready task that joins its needs (`EngineWrite.readyJoin`). -/
theorem writeB_readyJoin {s : State} (h : HeadsKept s) (i : Nat) (hR : ReadyAt s i)
    (hr : RowsSorted (joinStart s i).rows) : HeadsKept (joinStart s i) := by sorry

/-- The engine's move, keeping the head its pass recorded (`EngineWrite.engineMove`). -/
theorem writeB_engineMove {s : State} {i : Nat} {t : Task} {merger : Bool} {ra : List AgentOccupant}
    (h : HeadsKept s)
    (ht : t = { taskAt s i with
      «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
      passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hw : t.wait = "") (hn : Good s.attests t)
    (hr : RowsSorted { moveWrite s i t merger with runningAgents := ra }.rows) :
    HeadsKept { moveWrite s i t merger with runningAgents := ra } := by sorry

/-- GitHub's state (`EngineWrite.gitHub`): each task's shape, place, state, wait and passed head kept. -/
theorem writeB_gitHub {s s' : State} (h : HeadsKept s) (hG : GitHubWrite s s') (hr : RowsSorted s'.rows) :
    HeadsKept s' := by sorry

/-- The ancestry read (`EngineWrite.ancestry`): each task's shape, place, state, wait and passed head kept. -/
theorem writeB_ancestry {s : State} {tasks : List Task} (h : HeadsKept s) (hA : AncestryWrite s tasks) :
    HeadsKept { s with tasks } := by sorry

/-- The re-admission that carries its run (`EngineWrite.readmitCarried`): each task carried, a wait for its agent
ended. -/
theorem writeB_readmitCarried {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows)
    (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length →
        taskAt s' k = { taskAt s k with
          wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
          retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
          agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
          pullMergeForward := (taskAt s' k).pullMergeForward })
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by sorry

/-- A member's clear: each task's own pull request emptied or kept open (`EngineWrite.treeClear`). -/
theorem writeB_treeClear {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows)
    (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by sorry

/-- A new generation with no plan rows: the plan does not attest (`EngineWrite.newRun`). -/
theorem writeB_newRun {s' : State} (hr : RowsSorted s'.rows) (ha : s'.attests = false) : HeadsKept s' := by sorry

/-- The default plan a closed issue takes: one task at place 0 (`EngineWrite.defaultPlanAtClose`). -/
theorem writeB_defaultPlan {s : State} (line : List LineStep) (hr : RowsSorted s.rows) :
    HeadsKept { s with
      tasks := [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }] } := by sorry

/-- The run's start recorded, no task passed (`EngineWrite.runStarted`). -/
theorem writeB_runStarted {s : State} {tasks : List Task} (hr : RowsSorted s.rows)
    (htl : tasks.length = s.tasks.length)
    (htk' : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨ t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧
      phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging) : HeadsKept { s with attests := true, tasks } := by sorry

/-! ### A version of the plan -/

/-- The steps a version adds after a started task's line are its retro and its merge. -/
def AddsEnd (t t' : Task) : Prop :=
  t.line <+: t'.line ∧ ∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging

theorem addsEnd_getD {t t' : Task} (h : AddsEnd t t') {k : Nat} (hk : k < t.line.length) :
    t'.line.getD k default = t.line.getD k default := by sorry

theorem addsEnd_mem {t t' : Task} (h : AddsEnd t t') {st : LineStep} (hs : st ∈ t.line) : st ∈ t'.line := by sorry

/-- A step of the version's line past the started line stands at no step place. -/
theorem addsEnd_unplaced {t t' : Task} (h : AddsEnd t t') {k : Nat} (hk1 : t.line.length ≤ k)
    (hk2 : k < t'.line.length) : stepPlaced (t'.line.getD k default) = false := by sorry

theorem implements_addsEnd {t t' : Task} (h : AddsEnd t t') (hS : Shape t') : implements t' = implements t := by sorry

theorem shape_of_addsEnd {t t' : Task} (h : AddsEnd t t') (hS : Shape t') : Shape t := by sorry

theorem pastRecord_of_addsEnd {t t' : Task} (h : AddsEnd t t') (hS : Shape t') {p : Int64}
    (hp : PastRecord t' p) : PastRecord t p := by sorry

/-- A started task the version keeps, its line ending in its retro and merge alone, keeps the rule. -/
theorem good_of_addsEnd {a : Bool} {t t' : Task} (hG : Good a t) (h : AddsEnd t t')
    (he : t' = { t with line := t'.line }) : Good a t' := by sorry

/-! ### A version keeps the inputs an attester's walk reads

An attester that has started walks its needs (`implementationInputs`) only through tasks that started
(`NeedsStarted`), each of which a version keeps with its needs, and with its implementing (its added retro and merge
implement nothing, `Rows.ImplementsAtSteps`); so the walk over the version's tasks finds what it found. The walk's
fuel differs between the two lists; `unseen` bounds the depth either fuel has to cover. -/

/-- The list without its repeats. -/
def dedupS : List String → List String
  | [] => []
  | x :: xs => if x ∈ dedupS xs then dedupS xs else x :: dedupS xs

theorem mem_dedupS {l : List String} {x : String} : x ∈ dedupS l ↔ x ∈ l := by sorry

theorem nodup_dedupS (l : List String) : (dedupS l).Nodup := by sorry

/-- A list of distinct members of another is no longer. -/
theorem length_le_of_sub {l1 l2 : List String} (hnd : l1.Nodup) (hs : ∀ x ∈ l1, x ∈ l2) :
    l1.length ≤ l2.length := by sorry

theorem length_flatMap_needs (l : List Task) : (l.flatMap (·.needs)).length = (l.map fun u => u.needs.length).sum := by sorry

/-- The ids of `C` the walk has not seen. -/
def unseen (C seen : List String) : Nat := (C.filter (fun x => !seen.contains x)).length

theorem unseen_le (C seen : List String) : unseen C seen ≤ C.length := by sorry

theorem unseen_mono (C : List String) {s1 s2 : List String} (h : ∀ x ∈ s1, x ∈ s2) :
    unseen C s2 ≤ unseen C s1 := by sorry

theorem unseen_lt_of {C s1 s2 : List String} {id : String} (h : ∀ x ∈ s1, x ∈ s2) (hid : id ∈ C) (h1 : id ∉ s1)
    (h2 : id ∈ s2) : unseen C s2 < unseen C s1 := by sorry

/-- The walk only adds to the ids it has seen. -/
theorem visit_seen (a : List Task) : ∀ (fuel : Nat) (id : String) (acc : List String × List String),
    ∀ x ∈ acc.1, x ∈ (visitInputs a fuel id acc).1
  := by sorry

/-- **The walk over two lists agrees on a set `C` of ids** that both find, with the same needs and implementing, and
that is closed under the needs of a task of `C` the walk passes through, where both fuels cover the ids of `C` not yet
seen. -/
theorem visit_sim {a b : List Task} {C : List String}
    (hag : ∀ x ∈ C, ∃ ua ub, taskOf a x = (ua, true) ∧ taskOf b x = (ub, true) ∧ ub.needs = ua.needs ∧
      implements ub = implements ua)
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (fa fb : Nat) (id : String) (acc : List String × List String), id ∈ C → unseen C acc.1 < fa →
      unseen C acc.1 < fb → visitInputs a fa id acc = visitInputs b fb id acc
  := by sorry

/-- The first loop of `implementationInputs` over two lists agrees, as `visit_sim` reads them. -/
theorem forIn_visit_sim {a b : List Task} {C : List String}
    (hag : ∀ x ∈ C, ∃ ua ub, taskOf a x = (ua, true) ∧ taskOf b x = (ub, true) ∧ ub.needs = ua.needs ∧
      implements ub = implements ua)
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (l : List String) (fa fb : Nat) (c : List String × List String), (∀ n ∈ l, n ∈ C) → unseen C c.1 < fa →
      unseen C c.1 < fb →
      (forIn (m := Id) l c fun need r => (pure (ForInStep.yield (visitInputs a fa need r)) : Id _)) =
        (forIn (m := Id) l c fun need r => (pure (ForInStep.yield (visitInputs b fb need r)) : Id _))
  := by sorry

/-- **The walk finds only ids of a set `C` closed under the needs of a task of `C` that implements nothing.** -/
theorem visit_inC {a : List Task} {C : List String}
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String), id ∈ C → (∀ x ∈ acc.2, x ∈ C) →
      ∀ x ∈ (visitInputs a fuel id acc).2, x ∈ C
  := by sorry

/-- The first loop of `implementationInputs` finds only ids of such a set `C`. -/
theorem forIn_inC {a : List Task} {C : List String}
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (l : List String) (F : Nat) (c : List String × List String), (∀ n ∈ l, n ∈ C) → (∀ x ∈ c.2, x ∈ C) →
      ∀ x ∈ (forIn (m := Id) l c fun need r => (pure (ForInStep.yield (visitInputs a F need r)) : Id _)).2, x ∈ C
  := by sorry

/-- The walk's first loop finds only ids of tasks that implement. -/
theorem forIn_foundOK (l : List Task) (F : Nat) : ∀ (ns : List String) (c : List String × List String),
    Rows.FoundOK l c →
      Rows.FoundOK l (forIn (m := Id) ns c fun need r => (pure (ForInStep.yield (visitInputs l F need r)) : Id _))
  := by sorry

/-- What `implementationInputs` answers: the tasks' ids its first loop found. -/
theorem mem_implInputs {l : List Task} {t : Task} {x : String} :
    x ∈ implementationInputs l t ↔ (∃ u ∈ l, u.id = x) ∧
      x ∈ (forIn (m := Id) t.needs (([], []) : List String × List String) fun need r =>
        (pure (ForInStep.yield (visitInputs l (needsFuel l t) need r)) : Id _)).2 := by sorry

/-- With distinct ids, `taskOf` finds a task of the list by its id. -/
theorem taskOf_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {u : Task} (hu : u ∈ l) :
    taskOf l u.id = (u, true) := by sorry

/-- A version's started task implements as its old line did: its added retro and merge implement nothing. -/
theorem implements_addsEnd_at {t t' : Task} (h : AddsEnd t t') (hI : Rows.ImplementsAtSteps t') :
    implements t' = implements t := by sorry

/-- A version's started task stands at the step it stood at. -/
theorem stepAt_addsEnd {t t' : Task} (h : AddsEnd t t') (hN : t'.line.length < 2 ^ 62) {p : Int64}
    (hok : (stepAt t p).2 = true) : stepAt t' p = stepAt t p := by sorry

/-- **A version keeps the inputs a started attester's walk reads** (`EngineWrite.replan`, `plan/blocks.go:474-498`):
every task the walk passes through started, and the version keeps it with its needs, implementing and mark
(`endedUnmerged`, which the attested inputs read, `attestedInputs`). -/
theorem implInputs_replan {s : State} {tasks : List Task} (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsKept s)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnd : (tasks.map (·.id)).Nodup) (hI : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    {t t' : Task} (ht : t ∈ s.tasks) (hts : ¬ Unstarted t) (hneeds : t'.needs = t.needs) {x : String}
    (hx : x ∈ implementationInputs s.tasks t) :
    x ∈ implementationInputs tasks t' ∧ (taskOf tasks x).1.endedUnmerged = (taskOf s.tasks x).1.endedUnmerged := by sorry

/-- **A version keeps a started attester's fail** (`plan/blocks.go:474-498`): the attester keeps its place, id,
needs and step, it implements as it did (`implements_addsEnd`), and its walk finds what it found
(`implInputs_replan`); the evidence is untouched. -/
theorem replan_failHeld {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (hN : (s.tasks.map (·.id)).Nodup) (hSt : StartsKept s)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnd : (tasks.map (·.id)).Nodup) (hI : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    {t u : Task} (ht : t ∈ s.tasks) (hts : ¬ Unstarted t) (hae : AddsEnd t u) (he : u = { t with line := u.line })
    (hSu : Shape u) (himp : implements t = false) (hF : FailHeld s t) :
    FailHeld { s with tasks, rows, planRoles } u := by sorry

/-- **A version of the plan keeps `HeadsKept`** (`EngineWrite.replan`): a started task changes in its line alone, by an
added retro and merge, and keeps its fail (`replan_failHeld`); a task the version adds or changes has not started. -/
theorem writeB_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (h : HeadsKept s) (hSt : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup) (hr : RowsSorted rows)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hI : ∀ u ∈ tasks, Rows.ImplementsAtSteps u) :
    HeadsKept { s with tasks, rows, planRoles } := by sorry

/-- **Fact.lean's `HeadRecordedAt` gives `Prem`'s demand**: a task of the shape `Shape` that has passed its steps or
stands past every place whose pass records its head is a task `HeadRecordedAt` holds of, so the premise
`EngineWrite.engineMove` carries (`s.attests = true → HeadRecordedAt t → t.passedHead ≠ ""`) gives `Good s.attests t`.
The recording places are the same reading: `Records` here, `R` there. -/
theorem headRecordedAt_of_prem {u : Task} (hS : Shape u) (hP : Prem u) : HeadRecordedAt u := by sorry

theorem good_of_headRecordedAt {s : State} {t : Task}
    (h : s.attests = true → HeadRecordedAt t → t.passedHead ≠ "") : Good s.attests t := by sorry

/-! ### Findings: three writes whose predicates let a pass stand at no head -/

namespace Routes

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-7/impl", implements := true }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true }
def testStep2 : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-7/tester2", attests := true }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }

def rankR (x : String) : Nat := if x = "w" then 2 else if x = "m" then 1 else 0

/-! #### `engineMove` to done in place -/

/-- `u` implements and runs its implementation, not passed. -/
def runningU : Task :=
  { (default : Task) with id := "u", line := [implStep], «at» := 1, state := TaskRunning }

/-- `w` tests `u` and waits for its attestation, its head `w1`. -/
def waitingW : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskRunning, needs := ["u"], wait := WaitAttestation,
    passedHead := "w1", joinedHead := "w1" }

def moveBefore : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [runningU, waitingW], runningAgentsKnown := true,
    runs := [{ (default : Run) with
               task := "u", place := 1, role := Implementer, claim := "LEG-7/impl", entry := 1, given := true }],
    openRuns := [{ (default : OpenRun) with
                   generation := 2, task := "u", place := 1, role := Implementer, claim := "LEG-7/impl",
                   entry := 1 }] }

/-- The move to done where `u` stands, its passed head `""` kept. -/
def movedU : Task := { runningU with state := TaskDone }

def moveAfter : State := { moveWrite moveBefore 0 movedU false with runningAgents := moveBefore.runningAgents }

end Routes

open Routes in
/-- **Finding `cx_engineMoveInPlace`: the engine's move to done where the task stands breaks `HeadsRecorded`.**
`EngineWrite.engineMove` keeps the passed head the task had (`t.passedHead = (taskAt s i).passedHead`) and lets the
move stay at its place (`EngineMoveAhead`); a task that never passed moves to done at `""`. From `moveBefore` (which
keeps `Inv`, `HeadsKept` and `HeadsRecorded`, its lines of the shape `Shape`), the move of `u` to done is a write the
contract admits (`Contract`, `NoHolds`, `Occupants` after it), and `w`, waiting for its attestation, reads `u` done at
no head. Go's moves to done in place: the close (`close_wait.go:1473`) and a leave (`linger.go:461`, every task).
FactNext's `engineMove` now refuses it: its recorded-head premise fails here (`HeadRecordedAt movedU`, head `""`). -/
theorem cx_engineMoveInPlace :
    Inv moveBefore ∧ HeadsKept moveBefore ∧ HeadsRecorded moveBefore ∧ (∀ u ∈ moveBefore.tasks, Shape u) ∧
      Contract moveAfter ∧ NoHolds moveAfter ∧ Occupants moveAfter ∧
      moveBefore.attests = true ∧ HeadRecordedAt movedU ∧ movedU.passedHead = "" ∧
      ¬ HeadsRecorded moveAfter := by sorry

namespace Routes

/-! #### `waitAttest` at the merge's gate with no head -/

/-- `x` implements and merges; it runs its implementation, its last step place, not passed. -/
def gateX : Task :=
  { (default : Task) with id := "x", line := [implStep, mergeStep], «at» := 1, state := TaskRunning }

def gateBefore : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [gateX], runningAgentsKnown := true,
    runs := [{ (default : Run) with
               task := "x", place := 1, role := Implementer, claim := "LEG-7/impl", entry := 1, given := true }],
    openRuns := [{ (default : OpenRun) with
                   generation := 2, task := "x", place := 1, role := Implementer, claim := "LEG-7/impl",
                   entry := 1 }] }

def gateAfter : State :=
  { withTask gateBefore 0 { taskAt gateBefore 0 with wait := WaitAttestation } with
    runningAgents := gateBefore.runningAgents }

end Routes

open Routes in
/-- **Finding `cx_waitAttestHeadless`: the wait at the merge's gate with no head breaks `HeadsRecorded`.**
`EngineWrite.waitAttest` admits a task that merges at its last step place whether or not its pass recorded a head; Go
waits there only after the transition recorded it (`engine_transition.go:136-160`, then `:164-171`). From
`gateBefore` (keeping `Inv`, `HeadsKept` and `HeadsRecorded`), `x` waits for its attestation with no passed head, an
attesting task that reads itself. FactNext's `waitAttest` now refuses it (its passed-head premise). -/
theorem cx_waitAttestHeadless :
    Inv gateBefore ∧ HeadsKept gateBefore ∧ HeadsRecorded gateBefore ∧ (∀ u ∈ gateBefore.tasks, Shape u) ∧
      Contract gateAfter ∧ NoHolds gateAfter ∧ Occupants gateAfter ∧
      (taskAt gateBefore 0).passedHead = "" ∧ ¬ HeadsRecorded gateAfter := by sorry

namespace Routes

/-! #### `gitHub`: a waiting attester's own pull request merged -/

/-- `a` implements and passed at `a1`, its head read. -/
def passedA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }] }

/-- `m` tests `a`, implements nothing, and waits for its attestation on its own fail of `a`, with no passed head; its
own pull request is `pull` at `m1`. -/
def waitingM (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [testStep], «at» := 1, state := TaskRunning, needs := ["a"], wait := WaitAttestation,
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := pull, pullHead := "m1" }

/-- `w` tests `m`, and passed at `w1`. -/
def passedW : Task :=
  { (default : Task) with
    id := "w", line := [testStep2], «at» := 1, state := TaskPassed, needs := ["m"], passedHead := "w1",
    joinedHead := "w1", joinedInputs := [{ key := "m", head := "" }], joinAttempt := 1 }

/-- `m`'s tester completed its test with the verdict fail. -/
def failedRowM : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Tester, claim := "LEG-7/tester", commit := "m1", record := "rec-m",
    verdict := VerdictFail, completed := 5 }

def failOfA : Attestation :=
  { task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "a1",
    verdict := VerdictFail, report := "r" }

def mergeState (pull : String) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-7", generation := 2, owner := "LEG-7/architect", attests := true,
    tasks := [passedA, waitingM pull, passedW], evidence := [failOfA], runningAgentsKnown := true,
    rows := [failedRowM],
    runs := [{ (default : Run) with
               task := "m", place := 1, role := Tester, claim := "LEG-7/tester", entry := 1, given := true },
             { (default : Run) with
               task := "w", place := 1, role := Tester, claim := "LEG-7/tester2", entry := 1, given := true }] }

/-- The settle of the fact's close, from GitHub's write of `m`'s own pull request merged to main. -/
def mergeSettle : Stepping := { s := mergeState PullRequestMerged, effects := [], «at» := 300 }

end Routes

open Routes in
/-- **The control of GitHub's write of a waiting attester's own pull request merged to main** (the route
`cx_ownMergeOnMain` took before LEGION's rule of 2026-12-19 02:28:59Z). From `mergeState PullRequestOpen` (keeping
`Inv`, `HeadsKept` and `HeadsRecorded`), GitHub's write of `m`'s own pull request merged to main (`EngineWrite.gitHub`)
leaves `m` on main, waiting for its attestation on a fail of its own with no passed head, which `WaitOK` admits: the
write keeps `HeadsKept`. The settle's first pass rejoins `m` (`settlePass`, `Step.lean`: the waiting rejoin takes an
attester that implements nothing whether or not its work is on main), so the settle of the attestations leaves `m`
running. `Faults/ProgressWaitingOnMain.lean` plants the clause the rule removed. -/
theorem ownMergeOnMain_rejoins :
    Inv (mergeState PullRequestOpen) ∧ HeadsKept (mergeState PullRequestOpen) ∧
      HeadsRecorded (mergeState PullRequestOpen) ∧ (∀ u ∈ (mergeState PullRequestOpen).tasks, Shape u) ∧
      (∃ Q R, EngineWrite (mergeState PullRequestOpen) (mergeState PullRequestMerged) Q R) ∧
      Contract (mergeState PullRequestMerged) ∧ NoHolds (mergeState PullRequestMerged) ∧
      Occupants (mergeState PullRequestMerged) ∧ onMain ((mergeState PullRequestMerged).tasks.getD 1 default) = true ∧
      HeadsKept (mergeState PullRequestMerged) ∧ HeadsRecorded (mergeState PullRequestMerged) ∧
      ((settlePass mergeSettle).s.tasks.getD 1 default) =
        SettleAttest.Rejoined ((mergeState PullRequestMerged).tasks.getD 1 default) ∧
      HeadsKept (settlePass mergeSettle).s ∧ HeadsRecorded (settlePass mergeSettle).s ∧
      ((settleAttestations mergeSettle).s.tasks.getD 1 default).state = TaskRunning := by sorry

/-! ### The writes keep `StartsKept` -/

/-- A write of the tasks, keeping each index's id and needs, under which no task becomes unstarted, a task that starts
has started needs, and each task that waits for its agent stands past place 0, keeps `StartsKept`. -/
theorem startsKept_index {s s' : State} (hN : (s.tasks.map (·.id)).Nodup)
    (hl : s'.tasks.length = s.tasks.length)
    (hidn : ∀ j, (s'.tasks.getD j default).id = (s.tasks.getD j default).id ∧
      (s'.tasks.getD j default).needs = (s.tasks.getD j default).needs) (h : StartsKept s)
    (hdown : ∀ k, Unstarted (s'.tasks.getD k default) → Unstarted (s.tasks.getD k default))
    (hup : ∀ k < s.tasks.length, ¬ Unstarted (s'.tasks.getD k default) → Unstarted (s.tasks.getD k default) →
      ∀ n ∈ (s.tasks.getD k default).needs, ∃ u ∈ s.tasks, u.id = n ∧ ¬ Unstarted u)
    (hag : ∀ k < s.tasks.length, (s'.tasks.getD k default).wait = WaitAgent → (s'.tasks.getD k default).«at» ≠ 0) :
    StartsKept s' := by sorry

/-- The ids and needs, index by index, of a list of the shapes of another. -/
theorem idn_of_shapes {l l' : List Task} (hsh : l'.map shape = l.map shape) (j : Nat) :
    (l'.getD j default).id = (l.getD j default).id ∧ (l'.getD j default).needs = (l.getD j default).needs := by sorry

/-- A write of the tasks, index by index, keeping each task's id and needs, under which each task has started exactly
where it had and waits for its agent only past place 0, keeps `StartsKept`. -/
theorem startsKept_carry {s s' : State} (hN : (s.tasks.map (·.id)).Nodup) (h : StartsKept s)
    (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, (taskAt s' k).id = (taskAt s k).id ∧ (taskAt s' k).needs = (taskAt s k).needs ∧
      (Unstarted (taskAt s' k) ↔ Unstarted (taskAt s k)) ∧ ((taskAt s' k).wait = WaitAgent → (taskAt s' k).«at» ≠ 0)) :
    StartsKept s' := by sorry

theorem getD_set_ne {l : List Task} {i k : Nat} {T : Task} (h : i ≠ k) :
    (l.set i T).getD k default = l.getD k default := by sorry

/-- A task of a state keeping `StartsKept` that waits for its agent stands past place 0. -/
theorem placed_getD {s : State} (h : StartsKept s) (i : Nat) :
    (s.tasks.getD i default).wait = WaitAgent → (s.tasks.getD i default).«at» ≠ 0 := by sorry

/-- A write of one task, of its shape, that makes no task unstarted, starts it only where its needs have started, and
puts its wait for its agent past place 0, keeps `StartsKept`. -/
theorem startsKept_set {s s' : State} {i : Nat} {T : Task} (hN : (s.tasks.map (·.id)).Nodup) (h : StartsKept s)
    (ht : s'.tasks = s.tasks.set i T) (hsh : shape T = shape (s.tasks.getD i default))
    (hdown : Unstarted T → Unstarted (s.tasks.getD i default))
    (hup : ¬ Unstarted T → Unstarted (s.tasks.getD i default) →
      ∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ ¬ Unstarted u)
    (hag : T.wait = WaitAgent → T.«at» ≠ 0) : StartsKept s' := by sorry

/-- A write of one task that keeps its place, state and wait keeps `StartsKept`. -/
theorem startsKept_same {s s' : State} {i : Nat} {T : Task} (hN : (s.tasks.map (·.id)).Nodup) (h : StartsKept s)
    (ht : s'.tasks = s.tasks.set i T) (hsh : shape T = shape (s.tasks.getD i default))
    (hat : T.«at» = (s.tasks.getD i default).«at») (hst : T.state = (s.tasks.getD i default).state)
    (hw : T.wait = (s.tasks.getD i default).wait) : StartsKept s' := by sorry

/-- A need that is done has started. -/
theorem started_of_needDone {s : State} {u : Task} (h : NeedDone s u) : ¬ Unstarted u := by sorry

/-- Each task of a version is a started task it keeps, its line ending in its retro and merge alone, or a task that
has not started (`EngineWrite.replan`'s clauses). -/
theorem replan_case {s : State} {tasks : List Task}
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) :
    ∀ t' ∈ tasks, (∃ t ∈ s.tasks, ¬ Unstarted t ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧ t' = { t with line := t'.line }) ∨
      Unstarted t' := by sorry

/-- **A version of the plan keeps `StartsKept`** (`EngineWrite.replan`, `plan/blocks.go:474-498`): (i) a started task
changes in its line alone (`RunningChange`: the version's started-task clause), so it needs what it needed, all of
which started and are kept; (ii) every task the version adds or changes has not started (`record/plan.go:1554-1556`),
so no started task needs it. -/
theorem startsKept_replan {s : State} {tasks : List Task} (h : StartsKept s)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (rows : List Row) (planRoles : List String) :
    StartsKept { s with tasks, rows, planRoles } := by sorry

/-! ### The next change a version opens (`EngineWrite.versionChange`) -/

/-- A finished task (passed, verifying or done) has started. -/
theorem started_of_finished {t : Task} (h : t.state = TaskPassed ∨ isDone t = true) : ¬ Unstarted t := by sorry

/-- The change carries a finished task finished: it has started. -/
theorem carriedOf_started {t : Task} (h : t.state = TaskPassed ∨ isDone t = true) : ¬ Unstarted (carriedOf t) := by sorry

/-- Each task of the ended change is carried into the next change a version opens: the version keeps its id, the
plan's ids are distinct, and a started task keeps where it stands (`VersionRules.written`). -/
theorem carriedOf_mem {s : State} {v : VersionRules.Version}
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "") (hN : (s.tasks.map (·.id)).Nodup)
    (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) {y : Task} (hy : y ∈ s.tasks) :
    carriedOf y ∈ (VersionRules.openChange s (VersionRules.written s v)).tasks := by sorry

/-- **The next change the engine opens over a plan keeps `HeadsKept`** (`EngineWrite.versionChange`,
`EngineWrite.keptChange`, LEGION 2026-12-19 05:54:34Z and 06:25:46Z): a passed task it carries keeps its rule; a done
one carried unmerged is exempt (`CarriedDone`), and one whose work merged has a head; a task that waits at no act
(one a version adds, or one a kept request added before) has not started. The rows are cleared and no task waits for
its attestation. -/
theorem headsKept_openChange {s : State} {w : List Task} (hw : ∀ t ∈ w, t ∈ s.tasks ∨ Unstarted t)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hG : ∀ t ∈ s.tasks, t.state = TaskPassed → Good s.attests t) :
    HeadsKept (VersionRules.openChange s w) := by sorry

/-- **The next change the engine opens over a plan keeps `StartsKept`**: each task it carries that has started had
started, keeps its needs, and each need names a task the change carries (the plan keeps every started task); one that
waits at no act stays waiting there; no task waits for its agent. -/
theorem startsKept_openChange {s : State} {w : List Task} (hw : ∀ t ∈ w, t ∈ s.tasks ∨ Unstarted t)
    (hmem : ∀ t ∈ s.tasks, ¬ Unstarted t → t ∈ w) (hnd : (w.map (·.id)).Nodup)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hS : StartsKept s) : StartsKept (VersionRules.openChange s w) := by sorry

/-! ### A version whose request the judge places (`EngineWrite.versionKept`, `EngineWrite.keptChange`) -/

/-- A started task of the plan in force is a task the version writes: the version keeps it where it stands
(`VersionRules.written`'s started branch). -/
theorem written_mem_of {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup)
    (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) {y : Task} (hy : y ∈ s.tasks)
    (hun : VersionRules.unstarted y = false) : y ∈ VersionRules.written s v := by sorry

/-- A task that has started does not wait at no act (`VersionRules.unstarted`). -/
theorem unstarted_eq_false {y : Task} (hys : ¬ Unstarted y) : VersionRules.unstarted y = false := by sorry

/-- A task the version writes with a started task's id is that task: the plan's ids are distinct, so the version's
lookup finds the started task, and the version keeps it where it stands (`VersionRules.written`'s started branch). -/
theorem written_eq_of_started {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup)
    {y : Task} (hy : y ∈ s.tasks) (hun : VersionRules.unstarted y = false) {w : Task}
    (hw : w ∈ VersionRules.written s v) (hid : w.id = y.id) : w = y := by sorry

/-- **The version a kept request writes keeps `StartsKept`**: a started task keeps where it stands with its needs (the
version takes a started task's text alone). -/
theorem startsKept_versionKept {s : State} {v : VersionRules.Version} (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "") :
    StartsKept { s with tasks := VersionRules.written s v } := by sorry

/-! ### Every write -/

/-- **The writes `write_headsKept` and `write_startsKept` read**, indexed by the write (`EngineWrite`): every write
but the end of every task (`EngineWrite.endTasks`), which gives the ended state instead (`endTasks_ended`;
`narrowed_or_endTasks` splits the two). The review writes and the settle rejoin an attester on main
(`reviewOnMain_rejoins`, `ownMergeOnMain_rejoins`); a version keeps an attester's fail (`replan_failHeld`). -/
inductive HeadsNarrowed : {s s' : State} → {Q R : List (String × Int64)} → EngineWrite s s' Q R → Prop
  | readAnswer {s i inputs h1 h2 h3 h4 h5} : HeadsNarrowed (EngineWrite.readAnswer s i inputs h1 h2 h3 h4 h5)
  | joinAnswer {s i head inputs blocked h1 h2 h3} :
      HeadsNarrowed (EngineWrite.joinAnswer s i head inputs blocked h1 h2 h3)
  | startRun {s r run rows h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11} :
      HeadsNarrowed (EngineWrite.startRun s r run rows h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11)
  | retroStart {s r run h1 h2 h3 h4 h5 h6 h7 h8 h9} :
      HeadsNarrowed (EngineWrite.retroStart s r run h1 h2 h3 h4 h5 h6 h7 h8 h9)
  | retroRestart {s r run h1 h2 h3 h4 h5 h6 h7 h8 h9 h10} :
      HeadsNarrowed (EngineWrite.retroRestart s r run h1 h2 h3 h4 h5 h6 h7 h8 h9 h10)
  | runEnd {s r h1 h2} : HeadsNarrowed (EngineWrite.runEnd s r h1 h2)
  | gitHub {s s' h0 h1 h2} : HeadsNarrowed (EngineWrite.gitHub s s' h0 h1 h2)
  | snapshot {s ra h1} : HeadsNarrowed (EngineWrite.snapshot s ra h1)
  | ancestry {s tasks h1} : HeadsNarrowed (EngineWrite.ancestry s tasks h1)
  | engineMove {s i t merger ra h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12 h13 h14 h15 h16 h17} :
      HeadsNarrowed (EngineWrite.engineMove s i t merger ra h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12 h13 h14 h15 h16 h17)
  | wanted {s} : HeadsNarrowed (EngineWrite.wanted s)
  | reviewHandler {s t0 v h1 h2 h3} : HeadsNarrowed (EngineWrite.reviewHandler s t0 v h1 h2 h3)
  | roundSettle {s t0 task before said answered h1 h2 h3} :
      HeadsNarrowed (EngineWrite.roundSettle s t0 task before said answered h1 h2 h3)
  | moved {s m h1} : HeadsNarrowed (EngineWrite.moved s m h1)
  | closeHeldWrite {s held} : HeadsNarrowed (EngineWrite.closeHeldWrite s held)
  | tell {s m h1 h2} : HeadsNarrowed (EngineWrite.tell s m h1 h2)
  | waitAttest {s i ra h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11} :
      HeadsNarrowed (EngineWrite.waitAttest s i ra h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11)
  | passHead {s i head passed h1 h2 h3 h4 h5 h6 h7 h8 h9} :
      HeadsNarrowed (EngineWrite.passHead s i head passed h1 h2 h3 h4 h5 h6 h7 h8 h9)
  | joinAgain {s i h1 h2 h3 h4 h5} : HeadsNarrowed (EngineWrite.joinAgain s i h1 h2 h3 h4 h5)
  | readyJoin {s i h1 h2} : HeadsNarrowed (EngineWrite.readyJoin s i h1 h2)
  | runStarted {s tasks h1 h2 h3 h4 h5 h6} : HeadsNarrowed (EngineWrite.runStarted s tasks h1 h2 h3 h4 h5 h6)
  | signedOff {s i c h1 h2 h3 h4} : HeadsNarrowed (EngineWrite.signedOff s i c h1 h2 h3 h4)
  | signOffTaken {s i h1 h2} : HeadsNarrowed (EngineWrite.signOffTaken s i h1 h2)
  | retroOpens {s g b rs h1 h2} : HeadsNarrowed (EngineWrite.retroOpens s g b rs h1 h2)
  | rowWrite {s rows h1} : HeadsNarrowed (EngineWrite.rowWrite s rows h1)
  | replan {s tasks rows planRoles h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12} :
      HeadsNarrowed (EngineWrite.replan s tasks rows planRoles h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12)
  | versionChange {s v h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11} :
      HeadsNarrowed (EngineWrite.versionChange s v h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11)
  | versionKept {s v h1 h2 h3 h4 h5 h6 h7 h8 h9 h10} :
      HeadsNarrowed (EngineWrite.versionKept s v h1 h2 h3 h4 h5 h6 h7 h8 h9 h10)
  | keptChange {s h1 h2 h3 h4 h5} : HeadsNarrowed (EngineWrite.keptChange s h1 h2 h3 h4 h5)
  | newRun {s s' st t0 line rs h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11} :
      HeadsNarrowed (EngineWrite.newRun s s' st t0 line rs h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11)
  | readmitCarried {s s' rs h1 h2 h3 h4 h5 h6 h7 h8 h9} :
      HeadsNarrowed (EngineWrite.readmitCarried s s' rs h1 h2 h3 h4 h5 h6 h7 h8 h9)
  | treeClear {s s' h1 h2 h3 h4 h5 h6 h7 h8} : HeadsNarrowed (EngineWrite.treeClear s s' h1 h2 h3 h4 h5 h6 h7 h8)
  | owner {s o} : HeadsNarrowed (EngineWrite.owner s o)
  | tree {s tr o} : HeadsNarrowed (EngineWrite.tree s tr o)
  | treeWaits {s b} : HeadsNarrowed (EngineWrite.treeWaits s b)
  | childrenWaitEnd {s h1} : HeadsNarrowed (EngineWrite.childrenWaitEnd s h1)
  | defaultPlanAtClose {s st t0 old line h1 h2 h3 h4 h5} :
      HeadsNarrowed (EngineWrite.defaultPlanAtClose s st t0 old line h1 h2 h3 h4 h5)
  | joinUnqueue {s i h1 h2 h3} : HeadsNarrowed (EngineWrite.joinUnqueue s i h1 h2 h3)

/-- **Every engine write keeps `HeadsKept`**, narrowed as `HeadsNarrowed` reads it, from a state whose tasks have
distinct ids, the rows after it the loader's (`RowsSorted`): each write by its own lemma. -/
theorem write_headsKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hn : HeadsNarrowed hw) (h : HeadsKept s) (hS : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hr : RowsSorted s'.rows) (hC : Rows.Contract s') :
    HeadsKept s' := by sorry

/-- **Every engine write keeps `StartsKept`** but the end of every task (`HeadsNarrowed` reads which): a write of a
task keeps its id and needs; the engine starts a task only where its needs are done (`engineMove`'s premise,
`ReadyAt`); a version keeps every started task in its text alone and adds only unstarted tasks
(`startsKept_replan`); the re-admission ends every wait for an agent, which stood past place 0; a new generation's one
task needs nothing. -/
theorem write_startsKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hn : HeadsNarrowed hw) (h : HeadsKept s) (hS : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup) :
    StartsKept s' := by sorry

/-! ### An ended change (`EngineWrite.endTasks`) and a kept request (`EngineWrite.versionKept`)

The end of every task (`endTasks`) keeps each passed head, so a task that never passed ends done at `""` and
`HeadsKept` does not follow it. What follows it is the ended state: every task done or verifying, or waiting at no act
(`Unstarted`: the task a version whose request the judge places adds, `EngineWrite.versionKept`), each waiting for
nothing, and the issue out of the workflow or a task verifying, so the settle reruns no done attester (`rerunsDone`)
and nothing opens a task; an open attester (`OpenAttesting`) has none to read, so `HeadsRecorded` holds there. A task
waiting at no act attests nothing either, and no core event moves it: every guard that moves a task reads the step it
stands at, and it stands at none (`stepAt … 0` is no step). -/

/-- **The ended state**: the issue out of the workflow or a task verifying, every task done or verifying, or waiting
at no act, and each waiting for nothing. -/
def EndedState (s : State) : Prop :=
  (s.outOfWorkflow = true ∨ ∃ t ∈ s.tasks, t.state = TaskVerifying) ∧
    ∀ t ∈ s.tasks, (isDone t = true ∨ Unstarted t) ∧ t.wait = ""

instance (s : State) : Decidable (EndedState s) := by unfold EndedState; infer_instance

/-- A task of an ended state is not passed: it is done or verifying, or waits at no act. -/
theorem ended_not_passed {s : State} (h : EndedState s) {t : Task} (ht : t ∈ s.tasks) : t.state ≠ TaskPassed := by sorry

/-- **The version a kept request writes keeps the ended state** (`EngineWrite.versionKept`): each task it writes is a
task of the plan in force, done or verifying, or waits at no act (`written_mem_or_unstarted`); a task that waits at no
act waits for nothing, and the version keeps the task the issue stands verifying at. -/
theorem ended_versionKept {s : State} {v : VersionRules.Version} (h : EndedState s)
    (hN : (s.tasks.map (·.id)).Nodup) (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) :
    EndedState { s with tasks := VersionRules.written s v } := by sorry

/-- **A version over an ended change that adds no task keeps it ended** (`EngineWrite.replan` under `VersionAtWork`):
a task that has started keeps its state and wait, its line alone changed, and one waiting at no act keeps waiting
there (`replan`'s own premise). -/
theorem ended_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String} (h : EndedState s)
    (hadd : ∀ t' ∈ tasks, ∃ t ∈ s.tasks, t.id = t'.id)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hN : (s.tasks.map (·.id)).Nodup) :
    EndedState { s with tasks, rows, planRoles } := by sorry

/-- **`HeadsRecorded` holds in an ended state**: a task is done or verifying, or waits at no act, so none is passed or
waiting for its attestation, and none attests (`Attesting`). -/
theorem headsRecorded_of_ended {s : State} (h : EndedState s) : HeadsRecorded s := by sorry

/-- **The end of every task gives the ended state**: where the issue stays in the workflow, a task merges
(`EngineWrite.endTasks`'s last premise: the run a next change ends holds its merging task) and ends verifying; every
task ends done or verifying, waiting for nothing. -/
theorem endTasks_ended {s : State} {ts : List Task} {leave : Bool} (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" })
    (hm : leave = false → ∃ t ∈ s.tasks, merges t = true) :
    EndedState { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by sorry

/-- The end of every task keeps `StartsKept`, each need naming a task (`Contract`'s last clause): every task has
started, none waits for its agent. -/
theorem endTasks_startsKept {s : State} {ts : List Task} {leave : Bool} (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" })
    (hex : ∀ t ∈ ts, ∀ n ∈ t.needs, ∃ u ∈ ts, u.id = n) :
    StartsKept { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by sorry

/-- A state whose tasks, index by index, keep an ended state's states, waits and places, its issue out of the workflow
where that one's was, is ended. -/
theorem ended_carry {s s' : State} (h : EndedState s)
    (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, (taskAt s' k).state = (taskAt s k).state ∧ (taskAt s' k).wait = (taskAt s k).wait ∧
      (taskAt s' k).«at» = (taskAt s k).«at»)
    (ho : s.outOfWorkflow = true → s'.outOfWorkflow = true) : EndedState s' := by sorry

/-- A write that keeps the tasks and the issue's leave keeps the ended state. -/
theorem ended_same {s s' : State} (h : EndedState s) (ht : s'.tasks = s.tasks)
    (ho : s'.outOfWorkflow = s.outOfWorkflow) : EndedState s' := by sorry

/-- A state with no tasks and its rows sorted keeps `HeadsKept`. -/
theorem headsKept_of_nil {s : State} (hr : RowsSorted s.rows) (hn : s.tasks = []) : HeadsKept s := by sorry

/-! ### The ended walk: every core event from an ended state

From an ended state no core event moves a task: each task is done or verifying and waits for nothing, so every
guard that moves a task (a running, passed, held or waiting task, or one standing at a step) fails, the settle reruns
no done attester (`rerunsDone`: out of the workflow, or a task verifying), and no round is open. What the ended state
reads of each task (`endedView`) and the issue's leave stay. -/

/-- What the ended state reads of a task: its id, its state, its wait and its place (a task waiting at no act stands
at place 0, `Unstarted`). -/
def endedView (t : Task) : String × TaskState × String × Int64 := (t.id, t.state, t.wait, t.«at»)

/-- `x` keeps what the ended state reads of `a`: each task's view and the issue's leave. -/
def EW (a : State) (x : Stepping) : Prop :=
  x.s.tasks.map endedView = a.tasks.map endedView ∧ x.s.outOfWorkflow = a.outOfWorkflow

theorem EW.calm {a : State} {x y : Stepping} (h : EW a x) (ht : y.s.tasks = x.s.tasks)
    (ho : y.s.outOfWorkflow = x.s.outOfWorkflow) : EW a y := by sorry

theorem EW.ended {a : State} {x : Stepping} (ha : EndedState a) (h : EW a x) : EndedState x.s := by sorry

/-- In an ended state each task at an index, or the default past the list, is not passed, held or awaiting its
children, waits for nothing, and runs only where it waits at no act (`Unstarted`, at place 0). -/
theorem ended_getD {s : State} (h : EndedState s) (i : Nat) :
    ((s.tasks.getD i default).state ≠ TaskRunning ∨ (s.tasks.getD i default).«at» = 0) ∧
      (s.tasks.getD i default).state ≠ TaskPassed ∧
      (s.tasks.getD i default).state ≠ TaskHeldForChildren ∧ (s.tasks.getD i default).state ≠ TaskHeld ∧
      (s.tasks.getD i default).state ≠ TaskAwaitingChildren ∧ (s.tasks.getD i default).wait = "" := by sorry

/-- In an ended state a task at an index that stands at a step of its line does not run: one that runs waits at no
act, and place 0 is no step (`stepAt`). -/
theorem ended_not_running {s : State} (h : EndedState s) (i : Nat)
    (hok : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).2 = true) :
    (s.tasks.getD i default).state ≠ TaskRunning := by sorry

/-- A task not passed, held or awaiting its children, which runs only at place 0, stands verifying or done, or at no
step of its line (`Admitted`). -/
theorem standing_ended {t : Task} (h1 : t.state ≠ TaskRunning ∨ t.«at» = 0) (h2 : t.state ≠ TaskPassed)
    (h3 : t.state ≠ TaskHeldForChildren) (h4 : t.state ≠ TaskHeld) (h5 : t.state ≠ TaskAwaitingChildren) :
    standing t = Verifying ∨ standing t = Done ∨ standing t = Admitted := by sorry

theorem ended_standing {s : State} (h : EndedState s) (i : Nat) :
    standing (s.tasks.getD i default) = Verifying ∨ standing (s.tasks.getD i default) = Done ∨
      standing (s.tasks.getD i default) = Admitted := by sorry

/-- An ended state's settle reruns no done attester (`rerunsDone`): out of the workflow, or a task verifying. -/
theorem rerunsDone_ended {s : State} (h : EndedState s) (t : Task) : rerunsDone s t = false := by sorry

/-- A loop whose every pass from `b` leaves `b` leaves `b`. -/
theorem forIn_fix {α β : Type} (l : List α) (b : β) (f : α → β → Id (ForInStep β))
    (h : ∀ x ∈ l, f x b = pure (ForInStep.yield b)) : forIn l b f = pure b := by sorry

theorem EW.rerunDone {a : State} {x : Stepping} (ha : EndedState a) (h : EW a x)
    (hN : (x.s.tasks.map (·.id)).Nodup) : EW a (Workflow.rerunDone x) := by sorry

/-- The finish of the attestations leaves an ended state's tasks: none is passed. -/
theorem finishAttested_ended {x : Stepping} (hx : EndedState x.s) :
    (Workflow.finishAttested x).s.tasks = x.s.tasks ∧
      (Workflow.finishAttested x).s.outOfWorkflow = x.s.outOfWorkflow := by sorry

/-- One pass of the settle over an ended state leaves its tasks and its leave: the finish makes nothing done, and the
loop skips every task (not passed or running). -/
theorem settlePass_ended {x : Stepping} (hx : EndedState x.s) :
    (Workflow.settlePass x).s.tasks = x.s.tasks ∧ (Workflow.settlePass x).s.outOfWorkflow = x.s.outOfWorkflow := by sorry

theorem EW.settlePass {a : State} {x : Stepping} (ha : EndedState a) (h : EW a x) : EW a (Workflow.settlePass x) := by sorry

/-- An ended state's tasks and leave make an ended state. -/
theorem ended_of_eq {x y : State} (h : EndedState x) (ht : y.tasks = x.tasks) (ho : y.outOfWorkflow = x.outOfWorkflow) :
    EndedState y := by sorry

/-- The settle of the attestations over an ended state leaves its tasks and its leave: each pass reruns nothing and
moves nothing. -/
theorem settleAttestations_ended {x : Stepping} (hx : EndedState x.s) (hN : (x.s.tasks.map (·.id)).Nodup) :
    (Workflow.settleAttestations x).s.tasks = x.s.tasks ∧
      (Workflow.settleAttestations x).s.outOfWorkflow = x.s.outOfWorkflow := by sorry

/-- The release of tasks held for their children, the carried joins and the returns of lacking inputs skip every task
of an ended state. -/
theorem releaseHeldRetro_ended {x : Stepping} (hx : EndedState x.s) : Workflow.releaseHeldRetro x = x := by sorry

theorem joinCarried_ended {x : Stepping} (hx : EndedState x.s) : Workflow.joinCarried x = x := by sorry

theorem returnLacking_ended {x : Stepping} (hx : EndedState x.s) : Workflow.returnLacking x = x := by sorry

/-- The end of the runs that stand over leaves the tasks and the leave. -/
theorem endOverRuns_out (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s.outOfWorkflow = st.s.outOfWorkflow := by sorry

theorem EW.endOverRuns {a : State} {x : Stepping} {starting : Option StartPlace} (h : EW a x) :
    EW a (Workflow.endOverRuns x starting) := by sorry

/-- **`Settle` from an ended state leaves its tasks and its leave.** -/
theorem ended_settle {s : State} (at_ : Core.Time) (h : EndedState s) (hN : (s.tasks.map (·.id)).Nodup) :
    (settle s at_).1.tasks = s.tasks ∧ (settle s at_).1.outOfWorkflow = s.outOfWorkflow := by sorry

theorem ended_settleStart {s : State} (at_ : Core.Time) (p : StartPlace) :
    (settleStart s at_ p).1.tasks = s.tasks ∧ (settleStart s at_ p).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- What the ended state reads of a list of tasks, through `C5Reach.Places`. -/
theorem endedView_places (l : List Task) :
    l.map endedView = (C5Reach.Places l).map (fun p => (p.1, p.2.2.2.1, p.2.2.2.2, p.2.1)) := by sorry

/-- The evidence kept by a report leaves the tasks and the leave. -/
theorem keepEvidence_out (st : Stepping) (kept : List Attestation) :
    (keepEvidence st kept).s.tasks = st.s.tasks ∧ (keepEvidence st kept).s.outOfWorkflow = st.s.outOfWorkflow := by sorry

/-- A task written at an index with the view of the one there keeps the view of the list. -/
theorem view_put {l : List Task} {i : Nat} {T : Task} (h : endedView T = endedView (l.getD i default)) :
    (putTask l i T).map endedView = l.map endedView := by sorry

/-- Keeping a report's attestations keeps what the ended state reads of each task and the leave: it writes the
reported task's joined head and inputs alone (`joinedOf_fields`). -/
theorem keepAttestations_view (x : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (Workflow.keepAttestations x ti r kept).s.tasks.map endedView = x.s.tasks.map endedView ∧
      (Workflow.keepAttestations x ti r kept).s.outOfWorkflow = x.s.outOfWorkflow := by sorry

theorem keep_view_of {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} {L : List Task}
    {o : Bool} (h1 : x.s.tasks = L) (h2 : x.s.outOfWorkflow = o) :
    (Workflow.keepAttestations x ti r kept).s.tasks.map endedView = L.map endedView ∧
      (Workflow.keepAttestations x ti r kept).s.outOfWorkflow = o := by sorry

/-- Rule 17's taking keeps what the ended state reads of each task and the leave (`takenSt_facts`' reading). -/
theorem takenSt_view (s : State) (t : Core.Time) (r : Report) :
    (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.map endedView = s.tasks.map endedView ∧
      (_root_.ProgressLine.Workflow.takenSt s t r).s.outOfWorkflow = s.outOfWorkflow := by sorry

/-- The late review's tells leave the tasks and the leave. -/
theorem tellLateReview_calm (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    (tellLateReview st ti entry c row).s.tasks = st.s.tasks ∧
      (tellLateReview st ti entry c row).s.outOfWorkflow = st.s.outOfWorkflow := by sorry

/-- A taken report of a task of an ended state moves nothing: its task stands verifying or done, so no branch of rule
17 that moves a task runs (`afterTaken_left`, `afterTaken_late`, `afterTaken_other`). -/
theorem afterTaken_ended {s : State} (h : EndedState s) (t : Core.Time) (r : Report) :
    (_root_.ProgressLine.Workflow.afterTaken s t r).s.tasks.map endedView = s.tasks.map endedView ∧
      (_root_.ProgressLine.Workflow.afterTaken s t r).s.outOfWorkflow = s.outOfWorkflow := by sorry

/-- A report of an ended state moves nothing: a refusal writes no task, and a taken report's stepping keeps what the
ended state reads (`afterTaken_ended`), which the settle keeps (`settleAttestations_ended`). -/
theorem report_ended {s : State} (h : EndedState s) (hN : (s.tasks.map (·.id)).Nodup) (t : Core.Time) (r : Report) :
    (report s t r).1.tasks.map endedView = s.tasks.map endedView ∧ (report s t r).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- An own pull request event over an ended state moves nothing: no task stands at its merge or its implementation. -/
theorem pullRequestEvent_ended {s : State} (h : EndedState s) (at_ : Core.Time) (p : PullRequestEvent) :
    (pullRequestEvent s at_ p).1.tasks = s.tasks ∧ (pullRequestEvent s at_ p).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- `agentAvailable` over an ended state moves nothing: it moots waits, and no waiter's task waits for its agent. -/
theorem agentAvailable_ended {s : State} (h : EndedState s) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    (agentAvailable s at_ g point).1.tasks = s.tasks ∧
      (agentAvailable s at_ g point).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- `awaitAgent` over an ended state changes nothing: its start names the step its task stands at, and a task of an
ended state that stands at a step does not run (`AwaitAgentRepeat.Takes`, `ended_not_running`). -/
theorem awaitAgent_ended {s : State} (h : EndedState s) (at_ : Core.Time) (start : Owe) :
    (awaitAgent s at_ start).1 = s := by sorry

/-- A state that keeps an ended state's view of each task and its leave is ended. -/
theorem ended_of_view {a b : State} (ha : EndedState a) (hv : b.tasks.map endedView = a.tasks.map endedView)
    (ho : b.outOfWorkflow = a.outOfWorkflow) : EndedState b := by sorry

/-- A state that keeps an ended state's view of each task is ended wherever its own first clause holds: out of the
workflow, or holding a task of the ended state that verifies. -/
theorem ended_of_viewK {a b : State} (ha : EndedState a) (hv : b.tasks.map endedView = a.tasks.map endedView)
    (hf : b.outOfWorkflow = true ∨ ∃ t ∈ a.tasks, t.state = TaskVerifying) : EndedState b := by sorry

/-- **Every core event from an ended state keeps what it reads**: each task's id, state and wait, and the leave. -/
theorem step_ended (s : State) (e : Event) (h : EndedState s) (hN : (s.tasks.map (·.id)).Nodup) :
    (step s e).1.tasks.map endedView = s.tasks.map endedView ∧ (step s e).1.outOfWorkflow = s.outOfWorkflow := by sorry

/-- Two lists the ended state reads the same keep each task's state, index by index. -/
theorem endedView_state {a b : List Task} (h : b.map endedView = a.map endedView) (i : Nat) :
    (b.getD i default).state = (a.getD i default).state := by sorry

/-- In an ended state a task waits at no act exactly where it runs: a done or verifying task does not run, and a
running one stands at place 0 and waits for nothing. -/
theorem ended_unstarted_iff {s : State} (h : EndedState s) (i : Nat) :
    Unstarted (s.tasks.getD i default) ↔ (s.tasks.getD i default).state = TaskRunning := by sorry

/-- An ended state that keeps an earlier one's task shapes and what the ended state reads keeps its `StartsKept`:
each task that has started there had started, none waits for its agent, and each need names a task as it did. -/
theorem startsKept_ended {a b : State} (ha : EndedState a) (hb : EndedState b) (hS : StartsKept a)
    (hsh : b.tasks.map shape = a.tasks.map shape) (hv : b.tasks.map endedView = a.tasks.map endedView) :
    StartsKept b := by sorry

/-- **Every core event keeps an ended state ended and its `StartsKept`.** -/
theorem step_endedK (s : State) (e : Event) (h : EndedState s) (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : EndedState (step s e).1 ∧ StartsKept (step s e).1 := by sorry

/-! ### Every engine write from an ended state -/

/-- An ended state whose every task is done or verifying, each need naming a task, keeps `StartsKept`: every task has
started, and none waits for its agent. -/
theorem startsKept_of_ended {s : State} (h : EndedState s) (hd : ∀ t ∈ s.tasks, isDone t = true)
    (hex : ∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n) : StartsKept s := by sorry

/-- A write of one task that keeps its state, wait and place keeps the ended state. -/
theorem ended_set {s s' : State} {i : Nat} {T : Task} (h : EndedState s) (ht : s'.tasks = s.tasks.set i T)
    (hst : T.state = (s.tasks.getD i default).state) (hw : T.wait = (s.tasks.getD i default).wait)
    (hat : T.«at» = (s.tasks.getD i default).«at» := by rfl)
    (ho : s'.outOfWorkflow = s.outOfWorkflow := by rfl) : EndedState s' := by sorry

/-- A write of one list of tasks that keeps each task's shape and what the ended state reads of it keeps the ended
state and `StartsKept`. -/
theorem ended_mapK {s s' : State} (h : EndedState s) (hS : StartsKept s)
    (hsh : s'.tasks.map shape = s.tasks.map shape) (hv : s'.tasks.map endedView = s.tasks.map endedView)
    (ho : s'.outOfWorkflow = s.outOfWorkflow) : EndedState s' ∧ StartsKept s' := by sorry

/-- A write that keeps every task and the issue's leave keeps the ended state and `StartsKept`. -/
theorem ended_sameK {s s' : State} (h : EndedState s) (hS : StartsKept s) (ht : s'.tasks = s.tasks)
    (ho : s'.outOfWorkflow = s.outOfWorkflow := by rfl) : EndedState s' ∧ StartsKept s' := by sorry

/-- A write of one task that keeps its shape and what the ended state reads of it keeps the ended state and
`StartsKept`. -/
theorem ended_setK {s s' : State} {i : Nat} {T : Task} (h : EndedState s) (hS : StartsKept s)
    (ht : s'.tasks = putTask s.tasks i T)
    (hsh : shape T = shape (s.tasks.getD i default) := by rfl)
    (hvw : endedView T = endedView (s.tasks.getD i default) := by rfl)
    (ho : s'.outOfWorkflow = s.outOfWorkflow := by rfl) : EndedState s' ∧ StartsKept s' := by sorry

/-- `x` keeps `s`'s tasks and the issue's leave. -/
def CalmAs (s x : State) : Prop := x.tasks = s.tasks ∧ x.outOfWorkflow = s.outOfWorkflow

theorem calmAs_refl (s : State) : CalmAs s s := by sorry

theorem calm_of {s x y : State} (h : CalmAs s x) (ht : y.tasks = x.tasks) (ho : y.outOfWorkflow = x.outOfWorkflow) :
    CalmAs s y := by sorry

/-- The engine's settle of a round that is not open writes nothing (`engineReviewRound`'s default round). -/
theorem engineSettleReview_closed {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (ho : reviewRoundOpen (st.s.tasks.getD ti default) = false) :
    engineSettleReview st ti row before said answered = some st := by sorry

/-- No round is open over a loaded task of an ended state: a task with an open round runs and stands at a step, and a
task of an ended state that stands at a step does not run (`running_of_open`, `ended_not_running`). -/
theorem reviewOpen_ended {s : State} (h : EndedState s) {ti : Nat} (hl : LoadedState (s.tasks.getD ti default)) :
    reviewRoundOpen (s.tasks.getD ti default) = false := by sorry

theorem ended_settle_core {s : State} {x st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : EndedState s) (hc : CalmAs s x.s)
    (hl : LoadedState (s.tasks.getD ti default)) (hst : engineSettleReview x ti row before said answered = some st) :
    CalmAs s st.s := by sorry

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler over an ended state moves nothing**: its exits write rows, linked pull requests
and the move time, and its settle finds no open round. -/
theorem reviewHandler_ended {s : State} {at_ : Core.Time} {v : ReviewFact} (h : EndedState s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    CalmAs s (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by sorry

theorem roundSettle_ended {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (h : EndedState s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    CalmAs s (roundSettle s at_ task before said answered).1 := by sorry

/-- **Every engine write from an ended state keeps it ended, or opens a state that keeps `HeadsKept`, with
`StartsKept`**: a write that would move a finished task is refused (`engineMove`'s guard, `readyJoin`, `waitAttest`,
`joinAnswer`, `joinUnqueue`), a version over an ended change adds no task and keeps it ended (`ended_replan`) or opens
the next change, which keeps `HeadsKept` (`headsKept_openChange`), a version whose request the judge places writes it
and starts nothing (`ended_versionKept`), a re-admission carries a verifying task as it stood (it is refused out of
the workflow), and a new generation or the default plan opens a plan that keeps
`HeadsKept`. -/
theorem write_ended {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (h : EndedState s)
    (hS : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup) (hout : s.outOfWorkflow = false)
    (hr : RowsSorted s'.rows) (hex : ∀ t ∈ s'.tasks, ∀ n ∈ t.needs, ∃ u ∈ s'.tasks, u.id = n) :
    (HeadsKept s' ∨ EndedState s') ∧ StartsKept s' := by sorry

/-- Each engine write is one `HeadsNarrowed` reads, or the end of every task (`EngineWrite.endTasks`). -/
theorem narrowed_or_endTasks {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) :
    HeadsNarrowed hw ∨ ∃ ts leave, ts.length = s.tasks.length ∧
      (∀ k < s.tasks.length, ts.getD k default =
        { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                          wait := "" }) ∧
      (leave = false → ∃ t ∈ s.tasks, merges t = true) ∧
      s' = { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by sorry

/-- **Every engine write keeps `HeadsKept` or the ended state, with `StartsKept`**, from either, where the rows after
it are sorted and the tasks after it are the contract's (`Contract`: distinct ids, each need naming a task). -/
theorem write_keptOrEnded {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : HeadsKept s ∨ EndedState s) (hS : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hout : s.outOfWorkflow = false)
    (hr : RowsSorted s'.rows) (hC : Contract s') : (HeadsKept s' ∨ EndedState s') ∧ StartsKept s' := by sorry

/-- What the walk reads of a list of acts, from the state `s` it is applied to: a report is of the step its task stands
at (`ReportOfStep`), an own pull request event that moves an implementation names a head (`PullOfStep`), and the rows
after each write are the loader's, sorted (`RowsSorted`, `corerun/workflowcore/load.go:439-441`; ProgressProof's
`LoaderContract`, to come). Every engine write is admitted. -/
def ActsHeads : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => (e.kind = EventReport → ReportOfStep s e.report) ∧
      (e.kind = EventPullRequest → PullOfStep s e.pullRequest) ∧ ActsHeads (step s e).1 acts
  | s, .write s' :: acts => RowsSorted s'.rows ∧ ActsHeads s' acts

/-- `HeadsRecorded` holds where `HeadsKept` or the ended state does. -/
theorem headsRecorded_of_keptOrEnded {s : State} (h : HeadsKept s ∨ EndedState s) (hshape : ∀ u ∈ s.tasks, Shape u)
    (hnd : (s.tasks.map (·.id)).Nodup) (hatt : ∀ t ∈ s.tasks, Attesting t → s.attests = true) : HeadsRecorded s := by sorry

/-- **Every core event keeps `HeadsKept` or the ended state, with `StartsKept`**, from either. -/
theorem step_keptOrEnded (s : State) (e : Event) (h : HeadsKept s ∨ EndedState s) (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hR : e.kind = EventReport → ReportOfStep s e.report)
    (hP : e.kind = EventPullRequest → PullOfStep s e.pullRequest) :
    (HeadsKept (step s e).1 ∨ EndedState (step s e).1) ∧ StartsKept (step s e).1 := by sorry

/-! ### The issue out of the workflow (LEGION 2026-12-19 05:54:34Z) -/

/-- **The heads' invariant**: the issue is out of the workflow, or `HeadsKept` or the ended state holds with its
sibling `StartsKept`. Out of the workflow a version is written and starts nothing (`EngineWrite.replan`,
`VersionRules.out_of_workflow_starts_nothing`); no core event takes the issue back (`step_outOfWorkflow`); only a new
generation does (`EngineWrite.newRun`), and its one task waits at no act. `Progressing` reads no issue out of the
workflow. -/
def HeadsInv (s : State) : Prop := s.outOfWorkflow = true ∨ ((HeadsKept s ∨ EndedState s) ∧ StartsKept s)

/-- **A write from an issue out of the workflow leaves it out, or opens a new generation** that keeps `HeadsKept` and
`StartsKept`: every write but the leave and the new generation keeps `outOfWorkflow` (the engine's move, `moveWrite`;
the review writes, `reviewHandler_outOfWorkflow`, `roundSettle_outOfWorkflow`), the leave keeps it set, and the
re-admission and a version's next change are refused out of the workflow. -/
theorem write_out {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (ho : s.outOfWorkflow = true) (hr : RowsSorted s'.rows) :
    s'.outOfWorkflow = true ∨ (HeadsKept s' ∧ StartsKept s') := by sorry

/-- **Every engine write keeps `HeadsInv`**, where the rows after it are sorted and its tasks are the contract's. -/
theorem write_headsInv {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (h : HeadsInv s)
    (hN : (s.tasks.map (·.id)).Nodup) (hr : RowsSorted s'.rows) (hC : Contract s') : HeadsInv s' := by sorry

/-- **Every core event keeps `HeadsInv`**: out of the workflow it stays out (`step_outOfWorkflow`). -/
theorem step_headsInv (s : State) (e : Event) (h : HeadsInv s) (hN : (s.tasks.map (·.id)).Nodup)
    (hR : e.kind = EventReport → ReportOfStep s e.report) (hP : e.kind = EventPullRequest → PullOfStep s e.pullRequest) :
    HeadsInv (step s e).1 := by sorry

/-- **Every act list the contract on acts admits**, read as `ActsHeads` reads it, keeps `HeadsInv` and the tasks'
distinct ids, and ends where `final` holds, whatever the guard (the fact's acts, and the close's `CloseAct`s). -/
theorem acts_headsKept {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), HeadsInv s →
      (s.tasks.map (·.id)).Nodup → ActsHeads s acts → ActsOK step guard final s P acts →
      HeadsInv (runActs step s acts) ∧ ((runActs step s acts).tasks.map (·.id)).Nodup ∧ final (runActs step s acts)
  := by sorry

/-- **The close of a fact keeps `HeadsInv`** and the tasks' distinct ids: its `Settle`, the engine's acts inside it as
`ActsHeads` reads them, its `AgentAvailable`, and the acts after it as `ActsHeads` reads them. -/
theorem close_headsKept (s : State) («at» : Core.Time) (mid post : List Act) (h : HeadsInv s)
    (hN : (s.tasks.map (·.id)).Nodup) (hC : CloseOK step «at» mid post s)
    (hM : ActsHeads (step s (NewSettle «at»)).1 mid) (hP : ActsHeads (availOf step s «at» mid) post) :
    HeadsInv (closeFact step s «at» mid post) ∧ ((closeFact step s «at» mid post).tasks.map (·.id)).Nodup := by sorry

/-- **Every fact keeps `HeadsInv`** and the tasks' distinct ids, where its acts and its close's acts are as `ActsHeads`
reads them. -/
theorem factOf_headsKept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : HeadsInv s) (hN : (s.tasks.map (·.id)).Nodup)
    (hF : FactActs step «at» mid post s [] acts) (hH : ActsHeads s acts)
    (hM : ActsHeads (step (runActs step s acts) (NewSettle «at»)).1 mid)
    (hP : ActsHeads (availOf step (runActs step s acts) «at» mid) post) :
    HeadsInv (factOf step s acts «at» mid post) ∧ ((factOf step s acts «at» mid post).tasks.map (·.id)).Nodup := by sorry

/-- What the walk reads of a run of facts: each fact's acts and its close's acts as `ActsHeads` reads them, from the
state the facts before it left. -/
def FactsHeads : State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts => ActsHeads s acts ∧
      ActsHeads (step (runActs step s acts) (NewSettle «at»)).1 mid ∧
      ActsHeads (availOf step (runActs step s acts) «at» mid) post ∧ FactsHeads (factOf step s acts «at» mid post) facts

/-- **Every run of facts keeps `HeadsInv`** and the tasks' distinct ids. -/
theorem runFacts_headsKept :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), HeadsInv s →
      (s.tasks.map (·.id)).Nodup → FactsOK step s facts → FactsHeads s facts →
      HeadsInv (runFacts step s facts) ∧ ((runFacts step s facts).tasks.map (·.id)).Nodup
  := by sorry

end Heads
end Progress
end Workflow

end ProgressLine
