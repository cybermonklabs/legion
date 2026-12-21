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

`Close.HeadsRecorded` (`ProgressClose.lean`) asks that every input an open attesting task reads that passed has a
non-empty passed head. Rule 16b was withdrawn: the copy takes a pass at no head. The resulting stall is
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`.

`HeadsKept s`: the rows are sorted strictly by task, place and role (`RowsSorted`); on a plan that attests, each task
whose line has the shape `Shape` carries a passed head where its pass has recorded one (`Good`: its steps passed, or it
stands past every place whose pass records its head, `PastRecord`); and each task that waits for its attestation
carries a passed head, or implements nothing and holds a fail of its own (`WaitOK`).
`headsRecorded_of_kept` gives `HeadsRecorded` from it. Its sibling `StartsKept s`: each need of a task that has started
names a task, every task of that id has started (`NeedsStarted`), and a task waiting for its agent stands past place 0
(`AgentWaitsPlaced`); a version keeps an attester's fail through it (`replan_failHeld`).

`step_headsKept`: each core event keeps both, from a state whose tasks have distinct ids, where a report is of the
step its task stands at (`ReportOfStep`) and satisfies `NoHeadlessPass`, and an own pull request event that moves an
implementation names a head (`PullOfStep`). `write_headsKept`, `write_startsKept`: every engine write of
FactNext's `EngineWrite` keeps both but the end of every task (`HeadsNarrowed`), the rows after it the loader's
(`RowsSorted`) and the tasks of the loader's shape (`Rows.Contract`). The end of every task gives the ended state
(`EndedState`: every task done or verifying, or waiting at no act, each waiting for nothing — the task a version whose
request the judge places adds, `EngineWrite.versionKept`), which every core event (`step_endedK`) and every engine
write (`write_ended`) keeps or leaves for a state that keeps `HeadsKept`, and where `HeadsRecorded` holds
(`headsRecorded_of_ended`). `HeadsInv` carries the three: the issue out of the workflow, or `HeadsKept` or the ended
state with `StartsKept` (`write_out`, `write_headsInv`, `step_headsInv`; the issue leaves the workflow only by the
leave and returns only by a new generation, `step_outOfWorkflow` of `OutOfWorkflowFrame.lean`).
`acts_headsKept`, `close_headsKept`, `factOf_headsKept` and `runFacts_headsKept` carry `HeadsInv` through acts,
closes, facts and runs under `NoHeadlessActs`, `NoHeadlessFact` and `NoHeadlessRun`, with tasks' distinct ids.

Routes, each kernel-checked:

- `cx_foreignRoleReport` (breaks `HeadsRecorded`): a completion writes its commit to the row of the reporting role
  (`rowAt s.rows t.id (rolePlace t r.role) r.role`), and `passAttested` records the head from the row of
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

/-- A step's phase is its role's. An implementing step is the implementer's or a deployment role's; both must name a
commit on completion (`api/handoff.go:351-353`). This keeps the head of a task that implements. -/
def PhaseRoles (u : Task) : Prop :=
  ∀ step ∈ u.line, (step.phase = Implementing → step.role = Implementer) ∧
    (step.phase = Reviewing → step.role = Reviewer) ∧
    (step.implements = true → step.role = Implementer ∨ isLegionRole step.role = false)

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
    (he : T'.endedUnmerged = T.endedUnmerged) (h : ¬ CarriedDone T') : ¬ CarriedDone T :=
  fun hc => h ⟨hd hc.1, he.trans hc.2⟩

/-- A running task is not done, so not carried done. -/
theorem notCarried_running {u : Task} (h : u.state = TaskRunning) : ¬ CarriedDone u := fun hc => by
  have h1 := hc.1
  unfold isDone at h1
  rw [h] at h1
  exact absurd h1 (by decide)

/-- A task that stands at a phase other than `Verifying` and `Done` is not done, so not carried done. -/
theorem notCarried_of_standing {u : Task} {P : Phase} (h : standing u = P) (hd : P ≠ Done) (hv : P ≠ Verifying) :
    ¬ CarriedDone u := fun hc => by
  have h1 := hc.1
  unfold isDone at h1
  simp only [Bool.or_eq_true, beq_iff_eq] at h1
  rcases h1 with e | e
  · have hs : standing u = Verifying := by unfold standing; rw [e]; rfl
    exact hv (h.symm.trans hs)
  · have hs : standing u = Done := by unfold standing; rw [e]; rfl
    exact hd (h.symm.trans hs)

/-- A task whose line implements nothing may pass at an empty head, even before its own pull request opens. -/
def ImplementsNothing (u : Task) : Prop := implements u = false

instance (u : Task) : Decidable (ImplementsNothing u) := by unfold ImplementsNothing; infer_instance

/-- Two tasks of one line implement alike. -/
theorem implementsNothing_congr {u v : Task} (h : u.line = v.line) : ImplementsNothing u ↔ ImplementsNothing v := by
  unfold ImplementsNothing implements; rw [h]

/-- A task carries its passed head once it has passed or is past its recording places, except a carried unmerged task
or a task that implements nothing. The latter can pass at an empty head. -/
def Good (a : Bool) (u : Task) : Prop :=
  a = true → Shape u → Prem u → ¬ CarriedDone u → ¬ ImplementsNothing u → u.passedHead ≠ ""

/-- The same head condition after every recording place, excluding tasks that implement nothing. -/
def PastHead (a : Bool) (u : Task) : Prop :=
  a = true → Shape u → PastRecord u u.«at» → ¬ ImplementsNothing u → u.passedHead ≠ ""

theorem pastHead_of_good {a : Bool} {u : Task} (hG : Good a u) (hn : ¬ CarriedDone u) : PastHead a u :=
  fun ha hS hp => hG ha hS (Or.inr hp) hn

/-- A task that is not done is not carried done. -/
theorem notCarried_of_notDone {u : Task} (h : isDone u = false) : ¬ CarriedDone u :=
  fun hc => Bool.noConfusion (hc.1.symm.trans h)

/-- What a write of `T` from `U` reads of `U` where `T` is not carried done: `U` is not either, or `T`'s steps have
not passed and `U` carries a head past every recording place. -/
def NotCarriedFrom (a : Bool) (U T : Task) : Prop :=
  ¬ CarriedDone T → ¬ CarriedDone U ∨ (stepsPassed T = false ∧ PastHead a U)

/-- A write that starts `U` again (`T`'s steps not passed), from `U` not carried done or carrying a head past every
recording place. -/
theorem notCarriedFrom_started {a : Bool} {U T : Task} (hc : ¬ CarriedDone U ∨ PastHead a U)
    (hs : stepsPassed T = false) : NotCarriedFrom a U T :=
  fun _ => hc.elim Or.inl fun hp => Or.inr ⟨hs, hp⟩

/-- `u`'s own evidence at its place holds a verdict other than a pass of an input its step there attests: the fail
`returnAttested` reads before it makes `u` wait (`failedInputs`), or the one a rejected round writes
(`rejectedAttestation`). -/
def FailHeld (s : State) (u : Task) : Prop :=
  ∃ id ∈ attestedInputs s u u.«at», (evidenceOf s.evidence id u.id u.«at»).2 = true ∧
    (evidenceOf s.evidence id u.id u.«at»).1.verdict ≠ VerdictPass

/-- A task waiting for attestation carries a passed head, or it implements nothing and may have passed at "". -/
def WaitOK (s : State) (u : Task) : Prop :=
  s.attests = true → Shape u → u.wait = WaitAttestation → u.passedHead ≠ "" ∨ ImplementsNothing u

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
the phase its task stands at is of the role of the step it stands at, so the row the completion writes
(`rolePlace t r.role`) is the row `passAttested` reads. Neither engine's API sends any other: the completion names the
run (`api/handoff.go:577`, `Task: position.task`, at 1f57adef; `api/handoff.go:598` through `handoff_position.go:290-336`
at main 689380f4). The core's own worker check does not hold it: where the task's line has no step of the role it reads
the run of that role of any task (`core/workflow/step.go:115-130` at 1f57adef; `report`, `Step.lean`), which
`cx_foreignRoleReport` takes. ProgressProof puts it in `EventOK` as `e.kind = EventReport → ReportOfStep s e.report`. -/
def ReportOfStep (s : State) (r : Report) : Prop :=
  let T := s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default
  T.state = TaskRunning → (stepAt T T.«at»).2 = true → reportedPhase s r (standing T) = standing T →
    (stepAt T T.«at»).1.role = r.role

/-- This report does not pass a head-recording step at an empty head. It excludes exactly the headless pass named
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path` at `2f9899fb`. -/
def NoHeadlessPass (s : State) (r : Report) : Prop :=
  ¬ (Taken s r ∧ Case.current s r = true ∧
    (let t := Case.task s r
     let row := { Case.row s r with commit := r.commit }
     let head := if (stepAt t t.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved then
       row.decision.head else row.commit
     let head := if head == "" && t.pullState != "" then t.pullHead else head
     s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
       (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1)) && head == "" &&
       (Case.stands s r == Planning || Case.stands s r == Implementing ||
         (Case.stands s r == Testing || Case.stands s r == StepPhase) && r.verdict == VerdictPass ||
         Case.stands s r == Reviewing && row.decision.state == DecisionApproved)) = true)

instance (s : State) (r : Report) : Decidable (NoHeadlessPass s r) := by unfold NoHeadlessPass; infer_instance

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
    HeadsRecorded s := by
  intro t ⟨ht, _, hA⟩ u hu hcase
  have ha := hatt t ht hA
  have hself : (taskOf s.tasks u.id).1 = u := Rows.taskOf_getD hnd hu
  have hnt : ¬ CarriedDone t := fun hc => by
    have hd := hc.1
    unfold isDone at hd
    rcases hA with hp | ⟨hr, -⟩
    · rw [hp] at hd; exact absurd hd (by decide)
    · rw [hr] at hd; exact absurd hd (by decide)
  rcases hcase with ⟨hj, hsp⟩ | ⟨hin, hsp | hid⟩
  · refine hk.2.1 u hu ha (hshape u hu) (Or.inl hsp) fun hc => ?_
    unfold joinIds at hj
    have hf := (List.mem_filter.1 hj).2
    rw [hself] at hf
    simp [carriedUnmerged, hc.2, hsp] at hf
  · refine hk.2.1 u hu ha (hshape u hu) (Or.inl hsp) fun hc => ?_
    unfold Close.attestedIds at hin
    split at hin
    · have hut : u = t := C5Frames.eq_of_ids_nodup hnd hu ht (List.mem_singleton.1 hin)
      exact hnt (hut ▸ hc)
    · have hf := (List.mem_filter.1 hin).2
      rw [hself] at hf
      simp [hc.2] at hf
  · have hut : u = t := C5Frames.eq_of_ids_nodup hnd hu ht hid
    subst hut
    rcases hA with hp | ⟨-, hw⟩
    · exact hk.2.1 u hu ha (hshape u hu) (Or.inl (by simp [stepsPassed, hp])) hnt
    · have himp : implements u = true := by
        cases himp : implements u
        · unfold Close.attestedIds at hin
          rw [himp] at hin
          obtain ⟨v, hv, hvid, hvi⟩ := (Rows.implementationInputs_spec s.tasks u hnd).2 _
            (by simpa using (List.mem_filter.1 hin).1)
          have hvu : v = u := C5Frames.eq_of_ids_nodup hnd hv hu hvid
          rw [hvu, himp] at hvi
          exact absurd hvi (by decide)
        · rfl
      rcases hk.2.2 u hu ha (hshape u hu) hw with h | ⟨h, -⟩
      · exact h
      · rw [himp] at h
        exact absurd h (by decide)

/-- **`HeadsKept` gives `HeadsRecorded` on every state of the invariant `Inv`** whose lines have the shape `Shape`. -/
theorem headsRecorded_of_inv {s : State} (hI : Inv s) (hshape : ∀ u ∈ s.tasks, Shape u) (hk : HeadsKept s) :
    HeadsRecorded s :=
  headsRecorded_of_kept hk hshape (Close.nodup_of_inv hI) fun t ht hA =>
    (Close.carried_of_inv hI ht).2.2.2.1 (by rcases hA with h | ⟨-, h⟩ <;> simp [h])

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
      HeadsKept (controlState "u1") ∧ HeadsRecorded (controlState "u1") := by
  decide +kernel

/-! ## The headless pass the copy takes

The case no longer refused is the stall named `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/

open Faults.HeadsUnrecorded in
/-- A loader-shaped planner state with its current run recorded. -/
def headWitnessState : State :=
  { before "" with runningAgentsKnown := true,
    openRuns := [{ (default : OpenRun) with
      generation := 2, task := "p", place := 1, role := Planner, claim := cPlanner, entry := 1 }] }

/-- The planner's completion, naming `commit`. -/
def headWitnessReport (commit : String) : Report :=
  { (default : Report) with
    key := "p-plan:" ++ commit, claim := "LEG-8/planner", role := Planner, task := "p", generation := 2, serving := 2,
    entry := 1, commit, summary := "planned", body := "{\"plan\":\"done\"}",
    record := "rec-p", version := 1, session := "s-planner" }

/-- The planner's completion passes its task at an empty head; it is not a refused report. The dependent stall is
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem headless_route :
    ((step headWitnessState (NewReport 200 (headWitnessReport ""))).1.tasks.getD 1 default).passedHead = "" := by
  decide +kernel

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
def foreignReport (claim role : String) : Report :=
  { (default : Report) with
    key := "k-" ++ claim, claim, role, task := "t", generation := 2, serving := 2, entry := 1, commit := "c1",
    verdict := VerdictPass, write := WriteWritten }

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

/-- The exclusion is inhabited by a loader-contract state and a taken completion that moves the task at a named head. -/
theorem noHeadlessPass_control :
    Inv headWitnessState ∧ Taken headWitnessState (headWitnessReport "p1") ∧
      NoHeadlessPass headWitnessState (headWitnessReport "p1") ∧
      ((step headWitnessState (NewReport 200 (headWitnessReport "p1"))).1.tasks.getD 1 default).state = TaskPassed ∧
      ((step headWitnessState (NewReport 200 (headWitnessReport "p1"))).1.tasks.getD 1 default).passedHead = "p1" :=
  ⟨by heads_inv_dec (fun x => if x = "p" then 1 else 0), by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- The same loader-contract state and completion naming no head violate the exclusion and pass the task at "".
The dependent stall is `headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on
`infra-6532/progress-spec-path`. -/
theorem noHeadlessPass_headless :
    Inv headWitnessState ∧ Taken headWitnessState (headWitnessReport "") ∧
      ¬ NoHeadlessPass headWitnessState (headWitnessReport "") ∧
      ((step headWitnessState (NewReport 200 (headWitnessReport ""))).1.tasks.getD 1 default).state = TaskPassed ∧
      ((step headWitnessState (NewReport 200 (headWitnessReport ""))).1.tasks.getD 1 default).passedHead = "" :=
  ⟨by heads_inv_dec (fun x => if x = "p" then 1 else 0), by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- A headless pass can leave `HeadsRecorded` true: no open attester reads this planner's task. Thus the per-report
exclusion is wider than the result-state exclusion named by `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem noHeadlessPass_wider :
    Inv headWitnessState ∧ ¬ NoHeadlessPass headWitnessState (headWitnessReport "") ∧
      HeadsRecorded (step headWitnessState (NewReport 200 (headWitnessReport ""))).1 :=
  ⟨noHeadlessPass_headless.1, noHeadlessPass_headless.2.2.1, by decide +kernel⟩

/-- **Finding `cx_foreignRoleReport`: `HeadsRecorded` is not an invariant of the copy.** The start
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
report's row is `rowAt s.rows "u" 1 "y"`, `roleEntryRun`'s run), not the row `passAttested` reads. -/
theorem cx_foreignRoleReport :
    Inv foreignState ∧ HeadsKept foreignState ∧ HeadsRecorded foreignState ∧
      (∀ u ∈ foreignState.tasks, Shape u) ∧ ¬ ReportOfStep foreignState (foreignReport "LEG-7/y" "y") ∧
      FactActs step 6 [] [] foreignState [] (foreignFact "LEG-7/y" "y") ∧
      Inv foreignResult ∧ ¬ HeadsRecorded foreignResult ∧ ¬ HeadsKept foreignResult ∧
      (foreignResult.tasks.getD 0 default).state = TaskPassed ∧ (foreignResult.tasks.getD 0 default).passedHead = "" ∧
      (foreignResult.tasks.getD 0 default).joinedHead = "" ∧ (foreignResult.tasks.getD 2 default).state = TaskPassed ∧
      (closeFact step foreignResult 7 [] []).tasks = foreignResult.tasks := by
  refine ⟨by heads_inv_dec rankF, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨trivial, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl,
      trivial⟩,
    by heads_inv_dec rankF, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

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
      HeadsRecorded (factOf step foreignState (foreignFact "LEG-7/x" "x") 6 [] []) := by
  decide +kernel


/-! ## The walk: every function of the copy keeps `HeadsKept` (INFRA-6532)

The frame (`KpE`), the functions that keep it, the pass's head (`passed1_recorded`, `gate_head`), `passAttested`,
`moveOn`, the returns, the settle (`KpE.settlePass`, `KpE.settleAttestations`), the writers of evidence (`HK`), the
engine's writes, and the report's pieces (`HK.takenSt`, `headAt` lemmas, `reviewRound_approved`). -/

open DoneOnly (shape shape_eq)


/-! ## The invariant's reading of a task -/

theorem shape_congr {u v : Task} (h : u.line = v.line) : Shape u ↔ Shape v := by
  unfold Shape Rows.ImplementsAtSteps AttestsAtSteps StepsFirst HasStep PhaseRoles
  rw [h]

theorem implements_congr {u v : Task} (h : u.line = v.line) : implements u = implements v := by
  unfold implements; rw [h]

theorem records_congr {u v : Task} (h : u.line = v.line) (j : Nat) : Records u j ↔ Records v j := by
  unfold Records; rw [implements_congr h, h]

theorem pastRecord_congr {u v : Task} (h : u.line = v.line) (p : Int64) : PastRecord u p ↔ PastRecord v p := by
  unfold PastRecord
  simp only [records_congr h, h]

/-- `shape` keeps the mark of a carried task (`DoneOnly.shape`). -/
theorem shape_eu {u v : Task} (h : shape u = shape v) : u.endedUnmerged = v.endedUnmerged := by
  have h4 : u.id = v.id ∧ u.needs = v.needs ∧ u.line = v.line ∧ u.endedUnmerged = v.endedUnmerged := by
    simpa [shape] using h
  exact h4.2.2.2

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
    Good a T := by
  intro ha hS hP hnc
  rw [hph]
  have hSU := (shape_congr hl).1 hS
  have hPU : PastRecord T T.«at» → PastRecord U U.«at» := fun h => by rw [← hat]; exact (pastRecord_congr hl _).1 h
  rcases hcd hnc with hn | ⟨hsf, hpast⟩
  · refine hU ha hSU ?_ hn
    rcases hP with h | h
    · exact Or.inl (hsp h)
    · exact Or.inr (hPU h)
  · rcases hP with h | h
    · rw [hsf] at h; exact absurd h (by decide)
    · exact hpast ha hSU (hPU h)

theorem failHeld_congr {s s' : State} (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests)
    (hsh : s'.tasks.map shape = s.tasks.map shape) {U T : Task} (htu : shape T = shape U) (hat : T.«at» = U.«at»)
    (h : FailHeld s U) : FailHeld s' T := by
  obtain ⟨id, hid, hf, hv⟩ := h
  have hA : attestedInputs s' T T.«at» = attestedInputs s U U.«at» := by
    rw [hat]; exact DoneOnly.attestedInputs_shape ha hsh htu _
  refine ⟨id, by rw [hA]; exact hid, ?_⟩
  rw [he, (shape_eq htu).1, hat]
  exact ⟨hf, hv⟩

/-- A task written from `U`, of its shape, that waits for its attestation only where `U` did, at its place, with its
passed head as `U`'s; in a state of `s`'s evidence, plan and shapes. -/
theorem waitOK_of {s s' : State} (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests)
    (hsh : s'.tasks.map shape = s.tasks.map shape) {U T : Task} (hU : WaitOK s U) (htu : shape T = shape U)
    (hw : T.wait = WaitAttestation → U.wait = WaitAttestation ∧ T.«at» = U.«at» ∧ T.passedHead = U.passedHead) :
    WaitOK s' T := by
  intro ha' hS hW
  obtain ⟨hUw, hat, hph⟩ := hw hW
  rcases hU (ha.symm.trans ha') ((shape_congr (shape_eq htu).2.2).1 hS) hUw with h | ⟨h1, h3⟩
  · exact Or.inl (hph ▸ h)
  · exact Or.inr ⟨(DoneOnly.implements_shape htu).trans h1, failHeld_congr he ha hsh htu hat h3⟩

/-- A task that does not wait for its attestation keeps `WaitOK` in any state. -/
theorem waitOK_noWait {s : State} {T : Task} (h : T.wait ≠ WaitAttestation) : WaitOK s T :=
  fun _ _ hw => absurd hw h

theorem good_default (a : Bool) : Good a default := by
  intro _ hS
  obtain ⟨-, -, -, -, ⟨j, hj, -⟩, -⟩ := hS
  exact absurd hj (Nat.not_lt_zero j)

theorem waitOK_default (s : State) : WaitOK s default := waitOK_noWait (by decide)

/-! ## The rows -/

theorem RowBefore.trans {a b c : Row} (h1 : RowBefore a b) (h2 : RowBefore b c) : RowBefore a c := by
  unfold RowBefore at *
  rcases h1 with h1 | ⟨e1, h1 | ⟨t1, h1⟩⟩ <;> rcases h2 with h2 | ⟨e2, h2 | ⟨t2, h2⟩⟩
  · exact Or.inl (String.lt_trans h1 h2)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e2 ▸ h1)
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (Int64.lt_trans h1 h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inl (t2 ▸ h1)⟩
  · exact Or.inl (e1 ▸ h2)
  · exact Or.inr ⟨e1.trans e2, Or.inl (t1 ▸ h2)⟩
  · exact Or.inr ⟨e1.trans e2, Or.inr ⟨t1.trans t2, String.lt_trans h1 h2⟩⟩

theorem RowBefore.congr {a a' b b' : Row} (ha : a'.task = a.task ∧ a'.place = a.place ∧ a'.role = a.role)
    (hb : b'.task = b.task ∧ b'.place = b.place ∧ b'.role = b.role) (h : RowBefore a b) : RowBefore a' b' := by
  unfold RowBefore at *
  rw [ha.1, ha.2.1, ha.2.2, hb.1, hb.2.1, hb.2.2]
  exact h

/-- `putRow` keeps the rows sorted (`put_pairwise`). -/
theorem rowsSorted_putRow {rows : List Row} (h : RowsSorted rows) (row : Row) : RowsSorted (putRow rows row) := by
  refine put_pairwise (R := RowBefore) ?_ (fun a b c => RowBefore.trans) ?_ ?_ h row
  · intro a b
    simp only [Ordering.then_eq_lt, Std.compare_eq_lt, Std.compare_eq_iff_eq, string_compare_lt, RowBefore]
  · intro a b hlt hne
    have hgt : ((compare a.task b.task).then <| (compare a.place b.place).then (compare a.role b.role)) = .gt := by
      revert hlt hne
      cases ((compare a.task b.task).then <| (compare a.place b.place).then (compare a.role b.role)) <;> simp
    simp only [Ordering.then_eq_gt, Std.compare_eq_gt, Std.compare_eq_iff_eq, string_compare_gt] at hgt
    unfold RowBefore
    rcases hgt with h | ⟨e1, h | ⟨e2, h⟩⟩
    · exact Or.inl h
    · exact Or.inr ⟨e1.symm, Or.inl h⟩
    · exact Or.inr ⟨e1.symm, Or.inr ⟨e2.symm, h⟩⟩
  · intro a b h c
    simp only [Ordering.then_eq_eq, Std.compare_eq_iff_eq] at h
    obtain ⟨h1, h2, h3⟩ := h
    have hk : b.task = a.task ∧ b.place = a.place ∧ b.role = a.role := ⟨h1.symm, h2.symm, h3.symm⟩
    exact ⟨RowBefore.congr ⟨rfl, rfl, rfl⟩ hk, RowBefore.congr hk ⟨rfl, rfl, rfl⟩⟩


/-! ## Places as numbers -/

theorem stepAt_inv {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ k < t.line.length, p = Int64.ofNat (k + 1) := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or] at hc
    obtain ⟨h1, h2⟩ := hc
    rw [Int64.lt_iff_toInt_lt, Int64.toInt_one] at h1
    rw [gt_iff_lt, Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (by omega)] at h2
    refine ⟨p.toInt.toNat - 1, by omega, ?_⟩
    apply Int64.toInt_inj.mp
    rw [Rows.ofNat_toInt (by omega)]
    omega

/-- `pastRecord` at a place past the line, or past every recording place. -/
theorem lt_ofNat {j k : Nat} (h : j < k) (hk : k < 2 ^ 62) : Int64.ofNat (j + 1) < Int64.ofNat (k + 1) := by
  rw [Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (by omega), Rows.ofNat_toInt (by omega)]
  omega

/-- A recording place is a step place. -/
theorem records_placed {u : Task} (hS : Shape u) {j : Nat} (hj : j < u.line.length) (hr : Records u j) :
    stepPlaced (u.line.getD j default) = true := by
  obtain ⟨-, hI, -⟩ := hS
  cases himp : implements u
  · exact hr.2 himp
  · have hi := hr.1 himp
    have hmem : u.line.getD j default ∈ u.line := Rows.mem_of_getD_implements hi
    obtain ⟨-, hR, hM⟩ := hI _ hmem hi
    show (_ != Retro && _ != Merging) = true
    simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
    exact ⟨hR, hM⟩

/-- A task that stands at its merge stands past every place whose pass records its passed head: the step places come
first (`StepsFirst`), and the merge is none. -/
theorem pastRecord_merging {u : Task} (hS : Shape u) (hm : (stepAt u u.«at»).1.phase = Merging) :
    PastRecord u u.«at» := by
  have hok : (stepAt u u.«at»).2 = true := by
    revert hm
    unfold stepAt
    split
    · intro hm; exact absurd hm (by decide)
    · intro _; rfl
  obtain ⟨k, hk, he⟩ := stepAt_inv hS.1 hok
  have hstep : (stepAt u u.«at»).1 = u.line.getD k default := by
    rw [he, Rows.stepAt_place u hk hS.1]
  have hkp : stepPlaced (u.line.getD k default) = false := by
    rw [← hstep]; simp [stepPlaced, hm]
  intro j hj hr
  have hjp := records_placed hS hj hr
  have hjk : j < k := by
    rcases Nat.lt_or_ge j k with h | h
    · exact h
    · rcases Nat.lt_or_eq_of_le h with h | h
      · have := hS.2.2.2.1 j hj hjp k h
        rw [this] at hkp; exact absurd hkp (by decide)
      · subst h; rw [hjp] at hkp; exact absurd hkp (by decide)
  rw [he]
  exact lt_ofNat hjk (by have := hS.1; omega)

theorem getD_shape' {a b : List Task} (h : a.map shape = b.map shape) (i : Nat) :
    shape (a.getD i default) = shape (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> rw [ha, hb] at h' <;> simp_all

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

theorem getD_mem_or {l : List Task} (i : Nat) : l.getD i default ∈ l ∨ l.getD i default = default := by
  by_cases hi : i < l.length
  · exact Or.inl (Rows.getD_mem hi)
  · right; rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega)]; rfl

theorem KpE.refl (a : Stepping) (hN : (a.s.tasks.map (·.id)).Nodup) (hK : HeadsKept a.s) (hS : StartsKept a.s) :
    KpE a a := by
  refine ⟨hN, rfl, rfl, rfl, fun i => ⟨rfl, ?_, ?_, Iff.rfl, ?_⟩, hK.1, hS.1⟩
  · rcases getD_mem_or (l := a.s.tasks) i with h | h
    · exact hK.2.1 _ h
    · rw [h]; exact good_default _
  · rcases getD_mem_or (l := a.s.tasks) i with h | h
    · exact hK.2.2 _ h
    · rw [h]; exact waitOK_default _
  · rcases getD_mem_or (l := a.s.tasks) i with h | h
    · exact hS.2 _ h
    · rw [h]; intro hw; exact absurd hw (by decide)

theorem KpE.task {a b : Stepping} (h : KpE a b) (i : Nat) : TOK a.s i (b.s.tasks.getD i default) := h.2.2.2.2.1 i

theorem KpE.shapes {a b : Stepping} (h : KpE a b) : b.s.tasks.map shape = a.s.tasks.map shape := by
  refine List.ext_getElem (by simp [h.2.2.2.1]) fun i h1 h2 => ?_
  have := (h.task i).1
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
    List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
  simpa using this

theorem KpE.ids {a b : Stepping} (h : KpE a b) : b.s.tasks.map (·.id) = a.s.tasks.map (·.id) :=
  DoneOnly.ids_of_shape h.shapes

theorem KpE.index {a b : Stepping} (h : KpE a b) (id : String) : taskIndex b.s.tasks id = taskIndex a.s.tasks id :=
  SettleAttest.taskIndex_ids h.ids id

theorem KpE.nodup {a b : Stepping} (h : KpE a b) : (b.s.tasks.map (·.id)).Nodup := by
  rw [h.ids]; exact h.1

/-- A `TOK` task, read in a state of `a`'s evidence, plan and shapes. -/
theorem TOK.waitOK {a s : State} {i : Nat} {T : Task} (hT : TOK a i T) (he : s.evidence = a.evidence)
    (ha : s.attests = a.attests) (hsh : s.tasks.map shape = a.tasks.map shape) : WaitOK s T :=
  waitOK_of he ha hsh hT.2.2.1 rfl fun hw => ⟨hw, rfl, rfl⟩

/-- A stepping of the walk keeps the invariant. -/
theorem KpE.kept {a b : Stepping} (h : KpE a b) : HeadsKept b.s := by
  refine ⟨h.2.2.2.2.2.1, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
    have := (h.task i).2.1
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at this
    rw [h.2.1]; exact this
  · obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
    have := (h.task i).waitOK h.2.2.1 h.2.1 h.shapes
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at this
    exact this

/-- A write of the tasks that keeps each task's id and needs, index by index, and which of them have not started,
keeps `NeedsStarted`. -/
theorem needsStarted_ofAt {s s' : State} (hl : s'.tasks.length = s.tasks.length)
    (hidn : ∀ i, (s'.tasks.getD i default).id = (s.tasks.getD i default).id ∧
      (s'.tasks.getD i default).needs = (s.tasks.getD i default).needs)
    (hu : ∀ i, Unstarted (s'.tasks.getD i default) ↔ Unstarted (s.tasks.getD i default)) (h : NeedsStarted s) :
    NeedsStarted s' := by
  intro t ht hnu id hid
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have e1 : s'.tasks[k] = s'.tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
  rw [e1] at hnu hid
  have hk2 : k < s.tasks.length := by omega
  rw [(hidn k).2] at hid
  obtain ⟨⟨u, hu1, hu2⟩, hall⟩ := h _ (Rows.getD_mem hk2) (fun h' => hnu ((hu k).2 h')) id hid
  refine ⟨?_, fun v hv hvid hv' => ?_⟩
  · obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu1
    refine ⟨s'.tasks.getD j default, Rows.getD_mem (by omega), ?_⟩
    rw [(hidn j).1]
    simpa [List.getD_eq_getElem?_getD, hj] using hu2
  · obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hv
    have e2 : s'.tasks[j] = s'.tasks.getD j default := by simp [List.getD_eq_getElem?_getD, hj]
    rw [e2] at hvid hv'
    exact hall _ (Rows.getD_mem (by omega)) (by rw [← (hidn j).1]; exact hvid) ((hu j).1 hv')

/-- A write of the tasks that keeps their shapes and which of them have not started keeps `NeedsStarted`. -/
theorem needsStarted_of {s s' : State} (hsh : s'.tasks.map shape = s.tasks.map shape)
    (hu : ∀ i, Unstarted (s'.tasks.getD i default) ↔ Unstarted (s.tasks.getD i default)) (h : NeedsStarted s) :
    NeedsStarted s' :=
  needsStarted_ofAt (by simpa using congrArg List.length hsh)
    (fun i => ⟨(shape_eq (getD_shape' hsh i)).1, (shape_eq (getD_shape' hsh i)).2.1⟩) hu h

/-- A stepping of the walk keeps the sibling invariant `StartsKept`. -/
theorem KpE.started {a b : Stepping} (h : KpE a b) : StartsKept b.s := by
  refine ⟨needsStarted_of h.shapes (fun i => (h.task i).2.2.2.1) h.2.2.2.2.2.2, fun u hu => ?_⟩
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  have := (h.task i).2.2.2.2
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at this
  exact this

/-- A stepping of the walk keeps the invariant and its sibling. -/
theorem KpE.both {a b : Stepping} (h : KpE a b) : HeadsKept b.s ∧ StartsKept b.s := ⟨h.kept, h.started⟩

/-- `StartsKept` reads the tasks alone. -/
theorem startsKept_of_tasks {s s' : State} (ht : s'.tasks = s.tasks) (h : StartsKept s) : StartsKept s' := by
  unfold StartsKept NeedsStarted AgentWaitsPlaced
  rw [ht]
  exact h

/-- Two steppings of the walk from one anchor agree, task by task, on which tasks have started. -/
theorem KpE.started_at {a x y : Stepping} (hx : KpE a x) (hy : KpE a y) {i : Nat}
    (hs : ¬ Unstarted (x.s.tasks.getD i default)) : ¬ Unstarted (y.s.tasks.getD i default) :=
  fun hu => hs ((hx.task i).2.2.2.1.2 ((hy.task i).2.2.2.1.1 hu))

/-- With distinct ids, the task of a member's id is the member. -/
theorem getD_index_of_mem {l : List Task} {t : Task} (hN : (l.map (·.id)).Nodup) (ht : t ∈ l) :
    l.getD (taskIndex l t.id).1 default = t := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht
  have e : l[j] = l.getD j default := by simp [List.getD_eq_getElem?_getD, hj]
  rw [e, Rows.taskIndex_nodup hN hj]

/-- A task of `x` that has started has, in a stepping of the walk from the same anchor, a started task at its id. -/
theorem KpE.started_of {a x y : Stepping} (hx : KpE a x) (hy : KpE a y) {t : Task} (ht : t ∈ x.s.tasks)
    (hs : ¬ Unstarted t) : ¬ Unstarted (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default) := by
  rw [hy.index, ← hx.index]
  exact KpE.started_at hx hy (by rw [getD_index_of_mem hx.nodup ht]; exact hs)

/-- A task passed, or running and waiting for its attestation, has started. -/
theorem started_of_passedOrWaiting {t : Task}
    (h : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true) :
    ¬ Unstarted t := by
  intro hu
  rw [hu.1, hu.2.1] at h
  revert h
  cases merges t <;> decide

/-- A task of a state other than running, or waiting for something, has started. -/
theorem started_of_state {t : Task} (h : t.state ≠ TaskRunning) : ¬ Unstarted t := fun hu => h hu.1

theorem started_of_wait {t : Task} (h : t.wait ≠ "") : ¬ Unstarted t := fun hu => h hu.2.1

/-- A task written past place 0 from one that has started keeps `StartOK`. -/
theorem startOK_started {o T U : Task} (hT : StartOK o T) (hs : ¬ Unstarted T) (h0 : U.«at» ≠ 0) : StartOK o U :=
  ⟨⟨fun hu => absurd hu.2.2 h0, fun ho => absurd (hT.1.2 ho) hs⟩, fun _ => h0⟩

/-- A task written from `U` at its place, which leaves it running and waiting for nothing exactly where `U` did, or puts
it at a step, has not started exactly where `U` had not. -/
theorem unstarted_congr {U T : Task} (hat : T.«at» = U.«at»)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0) :
    Unstarted T ↔ Unstarted U := by
  rcases hu with h | h
  · exact ⟨fun ⟨a, b, c⟩ => ⟨(h.1 ⟨a, b⟩).1, (h.1 ⟨a, b⟩).2, hat.symm.trans c⟩,
      fun ⟨a, b, c⟩ => ⟨(h.2 ⟨a, b⟩).1, (h.2 ⟨a, b⟩).2, hat.trans c⟩⟩
  · exact ⟨fun hT => absurd hT.2.2 h, fun hU => absurd (hat.trans hU.2.2) h⟩

theorem startOK_congr {o U T : Task} (hU : StartOK o U) (hat : T.«at» = U.«at»)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0)
    (hag : T.wait = WaitAgent → U.wait = WaitAgent ∨ T.«at» ≠ 0) : StartOK o T :=
  ⟨(unstarted_congr hat hu).trans hU.1, fun hw => (hag hw).elim (fun h => by rw [hat]; exact hU.2 h) id⟩

/-- How a write of `T` from `U` meets the carried exemption: `T` is done where `U` is (with `U`'s mark, `shape`), or
`T` starts `U` again (its steps not passed) from `U` not carried done or carrying a head past its recording places. -/
def DoneFrom (a : Bool) (U T : Task) : Prop :=
  (isDone U = true → isDone T = true) ∨ (stepsPassed T = false ∧ (¬ CarriedDone U ∨ PastHead a U))

theorem notCarriedFrom_of {a : Bool} {U T : Task} (hsh : shape T = shape U) (h : DoneFrom a U T) :
    NotCarriedFrom a U T := fun hnc =>
  h.elim (fun hd => Or.inl (notCarried_of hd (shape_eu hsh) hnc)) fun ⟨hs, hc⟩ => notCarriedFrom_started hc hs hnc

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
    TOK a i T :=
  ⟨hsh.trans hU.1, good_of hU.2.1 (shape_eq hsh).2.2 hat hph hsp (notCarriedFrom_of hsh hdn),
    waitOK_of rfl rfl rfl hU.2.2.1 hsh fun h => ⟨hw h, hat, hph⟩, startOK_congr hU.2.2.2 hat hu hag⟩

/-- A record update that keeps the tasks, the evidence, the plan and the rows. -/
theorem KpE.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KpE a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests)
    (hr : S.rows = x.s.rows) : KpE a { s := S, effects := E, «at» := t } :=
  ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht]; exact h.2.2.2.1, fun i => by rw [ht]; exact h.task i,
    by show RowsSorted S.rows ∧ _; rw [hr]; exact h.2.2.2.2.2⟩

/-- A record update that puts one row. -/
theorem KpE.putRow {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {row : Row} (h : KpE a x)
    (ht : S.tasks = x.s.tasks) (he : S.evidence = x.s.evidence) (hat : S.attests = x.s.attests)
    (hr : S.rows = putRow x.s.rows row) : KpE a { s := S, effects := E, «at» := t } :=
  ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht]; exact h.2.2.2.1, fun i => by rw [ht]; exact h.task i,
    by show RowsSorted S.rows ∧ _; rw [hr]; exact ⟨rowsSorted_putRow h.2.2.2.2.2.1 row, h.2.2.2.2.2.2⟩⟩

/-- A record update that writes one task `TOK` holds of. -/
theorem KpE.put {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} {i : Nat} {T : Task}
    (h : KpE a x) (ht : S.tasks = putTask x.s.tasks i T) (he : S.evidence = x.s.evidence)
    (hat : S.attests = x.s.attests) (hr : S.rows = x.s.rows) (hT : TOK a.s i T) :
    KpE a { s := S, effects := E, «at» := t } := by
  refine ⟨h.1, hat.trans h.2.1, he.trans h.2.2.1, by rw [ht, putTask, List.length_set]; exact h.2.2.2.1,
    fun j => ?_, by show RowsSorted S.rows ∧ _; rw [hr]; exact h.2.2.2.2.2⟩
  rw [ht, putTask]
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < x.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
      exact hT
    · rw [List.set_eq_of_length_le (by omega)]
      exact h.task i
  · rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact h.task j

theorem KpE.fresh_id {a x : Stepping} (h : KpE a x) (id : String) :
    EnterK a (x.s.tasks.getD (taskIndex x.s.tasks id).1 default) := by
  have hi := Rows.taskIndex_getD_self x.s.tasks id
  show TOK a.s (taskIndex a.s.tasks (x.s.tasks.getD (taskIndex x.s.tasks id).1 default).id).1 _
  rw [← h.index, hi]
  exact h.task _

theorem KpE.fresh_at {a x : Stepping} (h : KpE a x) {ti : Nat} (hti : ti < x.s.tasks.length) :
    EnterK a (x.s.tasks.getD ti default) := by
  show TOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
  rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
  exact h.task ti

theorem EnterK.congr {a : Stepping} {U T : Task} (hU : EnterK a U) (hsh : shape T = shape U)
    (hat : T.«at» = U.«at») (hph : T.passedHead = U.passedHead) (hsp : stepsPassed T = true → stepsPassed U = true)
    (hw : T.wait = WaitAttestation → U.wait = WaitAttestation)
    (hu : (T.state = TaskRunning ∧ T.wait = "" ↔ U.state = TaskRunning ∧ U.wait = "") ∨ T.«at» ≠ 0)
    (hag : T.wait = WaitAgent → U.wait = WaitAgent ∨ T.«at» ≠ 0)
    (hdn : DoneFrom a.s.attests U T := by done_from) :
    EnterK a T := by
  show TOK a.s (taskIndex a.s.tasks T.id).1 T
  rw [(shape_eq hsh).1]
  exact TOK.congr hU hsh hat hph hsp hw hu hag hdn

theorem EnterK.fresh {a y z : Stepping} (hy : KpE a y) (hz : KpE a z) (id : String) :
    EnterK a (y.s.tasks.getD (taskIndex z.s.tasks id).1 default) := by
  rw [hz.index, ← hy.index]
  exact KpE.fresh_id hy id

theorem EnterK.fresh_ref {s : State} {E : List Effect} {t : Core.Time} (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) (id : String) :
    EnterK { s, effects := E, «at» := t } (s.tasks.getD (taskIndex s.tasks id).1 default) :=
  KpE.fresh_id (KpE.refl { s, effects := E, «at» := t } hN hK hS) id

/-! ### The functions that keep the tasks -/

theorem KpE.emit {a x : Stepping} {f : Effect} (h : KpE a x) : KpE a (emit x f).2 := by
  rw [emit_eq]; exact KpE.mk h rfl rfl rfl rfl

theorem KpE.spend {a x : Stepping} {r : Report} (h : KpE a x) : KpE a (spend x r) :=
  KpE.mk h rfl rfl rfl rfl

theorem KpE.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KpE a x) : KpE a (owe x k o) := by
  rw [owe_eq]; exact KpE.mk h rfl rfl rfl rfl

theorem KpE.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KpE a x) :
    KpE a (mootOwed x m by_) := by
  rw [mootOwed_eq]; exact KpE.mk h rfl rfl rfl rfl

theorem KpE.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KpE a x) :
    KpE a (closeOwed x m outcome) := by
  rw [closeOwed_eq]; exact KpE.mk h rfl rfl rfl rfl

theorem KpE.tellEnded {a x : Stepping} {n : Notice} (h : KpE a x) : KpE a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KpE.emit h
  · exact h

theorem KpE.forgetRunningAgent {a x : Stepping} {task : String} (h : KpE a x) :
    KpE a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KpE.mk h rfl rfl rfl rfl

theorem KpE.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KpE a x) : KpE a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KpE.mk h rfl rfl rfl rfl

theorem KpE.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KpE a x) :
    KpE a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KpE.mk h rfl rfl rfl rfl

theorem KpE.removeAgentWait {a x : Stepping} {i : Nat} (h : KpE a x) : KpE a (removeAgentWait x i) :=
  KpE.mk h rfl rfl rfl rfl

theorem KpE.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KpE a x) :
    KpE a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KpE.removeAgentWait (KpE.emit h)

theorem KpE.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KpE a x) : KpE a (setAgentWaitFailure x episode failed) := by
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, -, -, he⟩
  · rw [he]; exact h
  · rw [he]; exact KpE.mk h rfl rfl rfl rfl

theorem KpE.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KpE a q) : KpE a (markAgentWait q from_ id why) := by
  obtain ⟨ws, hws⟩ := markAgentWait_eq q from_ id why
  rw [hws]
  exact KpE.mk h rfl rfl rfl rfl

theorem KpE.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KpE a x) : KpE a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KpE.mk h rfl rfl rfl rfl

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
    KpE a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kp_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KpE a m)
    (hk : ∀ y, KpE a y → KpE a (k y)) : KpE a (m >>= k) := hk _ hm

theorem kpP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KpE a m)
    (hk : ∀ y, KpE a y → KpEP a (k y)) : KpEP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem kp_pure {a x : Stepping} (h : KpE a x) : KpE a (Pure.pure x : Id Stepping) := h

theorem kp_run {a : Stepping} {x : Id Stepping} (h : KpE a x) : KpE a (Id.run x) := h

theorem kpP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KpEP a x) : KpEP a (Id.run x) := h

theorem kpP_pure {a x : Stepping} {b : Bool} (h : KpE a x) : KpEP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem kpP_mk {a x : Stepping} {b : Bool} (h : KpE a x) : KpEP a (b, x) := h

theorem kpP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KpEP a x)
    (hy : KpEP a y) : KpEP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem kp_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KpE a init) (hf : ∀ x ∈ l, ∀ y, KpE a y → KpEStep a (f x y)) : KpE a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kp_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KpE a init) (hf : ∀ x, ∀ y, KpE a y → KpEStep a (f x y)) : KpE a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact kp_forIn h0 fun x _ y hy => hf x y hy

theorem kp_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KpE a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KpE a y.1 → KpEStepM a (f x y)) : KpE a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kp_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KpE a (Id.run m).1) (hk : ∀ y : Stepping × β, KpE a y.1 → KpE a (k y)) : KpE a (m >>= k : Id Stepping) :=
  hk _ hm

theorem kpStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KpE a x) :
    KpEStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem kpStepM_done {β : Type} {a x : Stepping} {b : β} (h : KpE a x) :
    KpEStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem kpStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KpE a y.1) :
    KpEStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kpStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KpE a y.1) :
    KpEStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kpStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KpE a m) (hk : ∀ y, KpE a y → KpEStep a (k y)) : KpEStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem kpStep_yield {a y : Stepping} (h : KpE a y) : KpEStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem kpStep_done {a y : Stepping} (h : KpE a y) : KpEStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem kpStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KpEStep a x)
    (hy : KpEStep a y) : KpEStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKp_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))}
    (h0 : OptKpE a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKpE a y.1 → OptKpEStep a (f x y)) :
    OptKpE a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem kpP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKpE a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKpE a y.1 → KpEP a (k y)) :
    KpEP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKpStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KpE a x) :
    OptKpEStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKpStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKpEStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKpStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKpE a o) : OptKpEStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKp_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKpE a o)
    (hr : o = some r) : KpEP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKp_none {a : Stepping} : OptKpE a none := by
  intro r hr
  cases hr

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
    KpE a (mootAgentTask x task by_) := by
  ok_unfold [Workflow.mootAgentTask]
  repeat' kp_step

theorem KpE.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KpE a x) :
    KpE a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' kp_step

theorem KpE.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KpE a x) :
    KpE a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' kp_step

theorem KpE.joinCarried {a x : Stepping} (h : KpE a x) : KpE a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' kp_step

theorem KpE.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KpE a x) :
    KpE a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' kp_step

theorem KpE.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KpE a x) : KpE a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' kp_step

theorem KpE.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KpE a x) :
    KpE a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' kp_step

theorem KpE.openRound {a x : Stepping} {ti : Nat} {w : StepRecord} (h : KpE a x) :
    KpE a (openRound x ti w) := by
  ok_unfold [Workflow.openRound]
  repeat' kp_step

theorem KpE.stuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} (h : KpE a x) :
    KpE a (stuckRound x t row before r) := by
  ok_unfold [Workflow.stuckRound]
  repeat' kp_step

theorem KpE.tellReviewerOnce {a x : Stepping} {t : Task} {row : Row} {other : Nat} {kind : String}
    {words : String → String → String} (h : KpE a x) : KpE a (tellReviewerOnce x t row other kind words) := by
  ok_unfold [Workflow.tellReviewerOnce]
  repeat' kp_step

theorem KpE.tellRejection {a x : Stepping} {t : Task} {row : Row} {other : Nat} (h : KpE a x) :
    KpE a (tellRejection x t row other) := by
  unfold Workflow.tellRejection
  split
  · exact KpE.tellReviewerOnce h
  · exact h

/-- The write that holds or awaits a task's children writes it from `t`, which is not carried done or carries a head
past its recording places (`hc`, which `done_from` reads). -/
macro "start_congr" ht:term : tactic =>
  `(tactic| exact TOK.congr $ht rfl rfl rfl (by tok_side) (by tok_side) (by tok_side) (by tok_side))

theorem KpE.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KpE a x) (ht : TOK a.s ti t) (h0 : t.«at» ≠ 0) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpE a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' kp_step
  all_goals first
    | start_congr ht
    | (split <;> start_congr ht)

theorem KpE.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KpE a x) (ht : TOK a.s ti t) (h0 : t.«at» ≠ 0) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpE a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' kp_step
  all_goals start_congr ht

theorem KpE.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KpE a x) (ht : EnterK a t) (h0 : t.«at» ≠ 0) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpEP a (holdsStart x t mb c n) := by
  have hti : TOK a.s (taskIndex x.s.tasks t.id).1 t := by rw [h.index]; exact ht
  show KpEP a _
  ok_unfold [Workflow.holdsStart]
  repeat' kp_step
  all_goals first
    | exact hti
    | exact h0
    | exact hc
    | start_congr hti

theorem KpE.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KpE a x) (ht : EnterK a t) (h0 : t.«at» ≠ 0) : KpE a (waitAgent x t step start since) := by
  ok_unfold [Workflow.waitAgent]
  repeat' kp_step
  all_goals (rw [(KpE.emit (KpE.mootAgentTask h)).index]
             exact TOK.congr ht rfl rfl rfl (by tok_side) (by tok_side) (by tok_side) (by tok_side))


/-! ### The merge, the entry, the finish -/

/-- A task at a merge stands at a step. -/
theorem stepOk_of_merging {u : Task} (hm : (stepAt u u.«at»).1.phase = Merging) : (stepAt u u.«at»).2 = true := by
  revert hm
  unfold stepAt
  split
  · intro hm; exact absurd hm (by decide)
  · intro _; rfl

/-- A task at a review stands at a step. -/
theorem stepOk_of_reviewing {u : Task} (hm : (stepAt u u.«at»).1.phase = Reviewing) :
    (stepAt u u.«at»).2 = true := by
  revert hm
  unfold stepAt
  split
  · intro hm; exact absurd hm (by decide)
  · intro _; rfl

/-- A task at a step stands past place 0. -/
theorem ne_zero_of_stepOk {u : Task} (h : (stepAt u u.«at»).2 = true) : u.«at» ≠ 0 := by
  intro h0
  rw [h0] at h
  unfold stepAt at h
  simp at h

/-- A place of a step is not place 0. -/
theorem ne_zero_of_stepAt {u : Task} {p : Int64} (h : (stepAt u p).2 = true) : p ≠ 0 := by
  intro h0
  rw [h0] at h
  unfold stepAt at h
  simp at h

/-- A task written from `U` at its place, which stands past place 0, keeps `StartOK`. -/
theorem startOK_placed {o U T : Task} (hU : StartOK o U) (hat : T.«at» = U.«at») (hne : T.«at» ≠ 0) :
    StartOK o T :=
  startOK_congr hU hat (Or.inr hne) (fun _ => Or.inr hne)

theorem tok_verifying {a : Stepping} {t : Task} (ht : EnterK a t) (hm : (stepAt t t.«at»).1.phase = Merging) :
    TOK a.s (taskIndex a.s.tasks t.id).1 { t with state := TaskVerifying } :=
  ⟨ht.1, fun ha hS _ hnc => ht.2.1 ha hS (Or.inr (pastRecord_merging hS hm))
    (notCarried_of (fun _ => by simp only [isDone, beq_self_eq_true, Bool.true_or]) (by rfl) hnc),
    waitOK_of rfl rfl rfl ht.2.2.1 rfl fun hw => ⟨hw, rfl, rfl⟩,
    startOK_placed ht.2.2.2 rfl (ne_zero_of_stepOk (stepOk_of_merging hm))⟩

theorem merging_of_cond {p : Phase} {b : Bool} (h : (p == Merging && b) = true) : p = Merging := by
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  exact h.1

theorem KpE.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KpE a x) (ht : EnterK a t) (hm : (stepAt t t.«at»).1.phase = Merging) :
    KpE a (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' kp_step
  all_goals (rw [h.index]; exact tok_verifying ht hm)

theorem KpE.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KpE a x)
    (ht : EnterK a t) (hstep : step.phase = Merging → (stepAt t t.«at»).1.phase = Merging) :
    KpE a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  by_cases hsm : step.phase = Merging
  · ok_unfold [Workflow.enterReady]
    dsimp only
    repeat' kp_step
    all_goals first
      | exact ht
      | exact hstep hsm
  · have hb : (step.phase == Merging) = false := by simpa using hsm
    ok_unfold [Workflow.enterReady]
    simp only [hb, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    repeat' kp_step
    all_goals exact ht

/-- `holdsStart` that holds nothing leaves the task at `t`'s index at `t`'s place, where `t` is the task there. -/
theorem holdsStart_enter_at {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice} (h : KpE a x)
    (ht : EnterK a t) (h0 : t.«at» ≠ 0) (hti : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t)
    (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t)
    (hf : (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).1 = false) :
    ((Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2.s.tasks.getD
      (taskIndex (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2.s.tasks t.id).1
        default).«at» ≠ 0 := by
  have hF := KpE.forgetRunningAgent (task := t.id) h
  have hti' : (Workflow.forgetRunningAgent x t.id).s.tasks.getD
      (taskIndex (Workflow.forgetRunningAgent x t.id).s.tasks t.id).1 default = t := by
    obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x t.id
    rw [hra]; exact hti
  have hP : KpE a (Workflow.holdsStart (Workflow.forgetRunningAgent x t.id) t mb c n).2 :=
    KpE.holdsStart hF ht h0 hc
  rw [hP.index, ← hF.index]
  rw [(holdsStart_task rfl ⟨by rw [hti'], by rw [hti'], by rw [hti']⟩ hf).2.2]
  exact h0

/-- The entry of `t`, which stands past place 0 and is the task at its index (every caller writes it there first), and
which is not carried done or carries a head past its recording places (`hc`): the hold, the wait for an agent and the
ready entry each keep the frame. -/
theorem KpE.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KpE a x) (ht : EnterK a t) (h0 : t.«at» ≠ 0)
    (hti : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t) (hc : ¬ CarriedDone t ∨ PastHead a.s.attests t) :
    KpE a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' kp_step
  all_goals first
    | with_reducible exact ht
    | with_reducible exact h0
    | exact fun h => h
    | with_reducible exact KpE.fresh_id (KpE.holdsStart (KpE.forgetRunningAgent h) ht h0 hc) t.id
    | with_reducible exact holdsStart_enter_at h ht h0 hti hc (Bool.eq_false_iff.mpr ‹_›)
    | with_reducible assumption

theorem kp_foldl {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KpE a init) (hf : ∀ y t, KpE a y → KpE a (f y t)) : KpE a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih => exact ih (hf _ _ h0)

theorem kp_foldl_mem {α : Type} {a init : Stepping} {l : List α} {f : Stepping → α → Stepping}
    (h0 : KpE a init) (hf : ∀ y t, t ∈ l → KpE a y → KpE a (f y t)) : KpE a (l.foldl f init) := by
  induction l generalizing init with
  | nil => exact h0
  | cons t l ih =>
    exact ih (h0 := hf _ _ (List.mem_cons.mpr (Or.inl rfl)) h0)
      (hf := fun y u hu hy => hf y u (List.mem_cons_of_mem _ hu) hy)

theorem getD_default_of_le {l : List Task} {i : Nat} (h : l.length ≤ i) : l.getD i default = default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none h]
  rfl

theorem KpE.finishPass {a x : Stepping} (h : KpE a x) : KpE a (finishPass x) := by
  have hT : KpE a (SettleAttest.roundTells x) := by
    unfold SettleAttest.roundTells
    refine kp_foldl h fun y t hy => ?_
    split
    · exact hy
    · exact kp_foldl hy fun z e hz => by
        split
        · exact KpE.tellInputHead hz
        · exact hz
  have hR : KpE a (SettleAttest.roundReads x.s (SettleAttest.roundTells x)) := by
    unfold SettleAttest.roundReads
    refine kp_foldl hT fun y t hy => ?_
    split
    · exact hy
    · exact KpE.queueAttestationRead hy
  rw [SettleAttest.finishPass_eq]
  unfold SettleAttest.roundWritten SettleAttest.roundOf
  refine ⟨h.1, hR.2.1, hR.2.2.1, by simp [h.2.2.2.1], fun i => ?_, hR.2.2.2.2.2⟩
  dsimp only
  have hx := h.task i
  by_cases hi : i < x.s.tasks.length
  · rw [SettleAttest.getD_map_task _ _ hi]
    unfold SettleAttest.finished
    split
    · rename_i hc
      exact TOK.congr hx rfl rfl rfl (fun _ => by unfold stepsPassed; rw [hc.1]; rfl)
        (fun hw => absurd hw (by dsimp only; decide))
        (Or.inl ⟨fun ⟨h1, _⟩ => absurd h1 (by dsimp only; decide), fun ⟨h1, _⟩ => absurd (hc.1.symm.trans h1)
          (by decide)⟩)
        (fun hw => absurd hw (by dsimp only; decide))
    · exact hx
  · have e1 : (x.s.tasks.map (SettleAttest.finished { x.s with tasks := x.s.tasks })).getD i default =
        x.s.tasks.getD i default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_map]
      rw [List.getElem?_eq_none (by omega)]
      rfl
    rw [e1]
    exact hx

theorem KpE.finishRounds {a : Stepping} : ∀ {n : Nat} {x : Stepping}, KpE a x → KpE a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KpE.finishPass h
    dsimp only
    split
    · exact h1
    · exact KpE.finishRounds h1

theorem KpE.finishAttested {a x : Stepping} (h : KpE a x) : KpE a (finishAttested x) := KpE.finishRounds h

theorem KpE.mergeAttested {a x : Stepping} {ti : Nat} (h : KpE a x) : KpEP a (mergeAttested x ti) := by
  show KpEP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' kp_step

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
    TOK a.s ti { x.s.tasks.getD ti default with wait := WaitAttestation } := by
  have hx := h.task ti
  refine ⟨hx.1, good_of hx.2.1 rfl rfl rfl id, fun ha hS _ => ?_,
    ⟨⟨fun hu => absurd hu.2.1 (by dsimp only; decide), fun ho => absurd (hx.2.2.2.1.2 ho) hs⟩,
      fun hw => absurd hw (by dsimp only; decide)⟩⟩
  rcases hw (h.2.1.trans ha) hS with h1 | ⟨h1, h3⟩
  · exact Or.inl h1
  · exact Or.inr ⟨h1, failHeld_congr h.2.2.1.symm h.2.1.symm h.shapes.symm rfl rfl h3⟩

theorem KpE.waitAttestation {a x : Stepping} {ti : Nat} (h : KpE a x) (hw : WaitReady x ti)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) : KpE a (waitAttestation x ti) := by
  have hT := tok_wait h hw hs
  ok_unfold [Workflow.waitAttestation]
  repeat' kp_step
  all_goals exact hT

/-! ### The head a pass records -/

/-- Off the owner's sign-off of a task that implements nothing, the pass records the row's commit, or the approved
review head, with the task's pull request head as fallback. The headless-pass stall is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem passHead_at_eq {T : Task} (row : Row)
    (h : (stepAt T T.«at»).1.phase ≠ Accepting ∨ implements T = true) :
    passHead T (stepAt T T.«at»).1 row =
      (let head := if (stepAt T T.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved then
        row.decision.head else row.commit
       if head == "" && T.pullState != "" then T.pullHead else head) := by
  rcases h with h | h <;> simp [passHead, h]

/-- The pass of the task at `ti`, of a line of the shape `Shape`, records a non-empty head wherever it records one (the
head `passAttested` records, `passHead`). -/
def HeadOK (st : Stepping) (ti : Nat) : Prop :=
  Shape (st.s.tasks.getD ti default) →
    (let t := st.s.tasks.getD ti default
     st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
       (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = true →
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
      (s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
        (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) := by
  cases s.attests <;> cases isStepPlace t t.«at» <;> cases (t.wait != WaitAttestation) <;>
    cases (t.«at» == lastImplementation t) <;> cases isStepPlace t (t.«at» + 1) <;> rfl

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
          (let t := st.s.tasks.getD ti default
           st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
             (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = true) ∧
      ((let t := st.s.tasks.getD ti default
        st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
          (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = true →
        ((st.s.tasks.getD ti default).«at» == lastImplementation (st.s.tasks.getD ti default) ||
          !implements (st.s.tasks.getD ti default)) = true →
        p = passHead (st.s.tasks.getD ti default)
          (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1
          (rowAt st.s.rows (st.s.tasks.getD ti default).id (st.s.tasks.getD ti default).«at»
            (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).1.role)) ∧
      (pm = (st.s.tasks.getD ti default).passedHeadOnMain ∨
        (let t := st.s.tasks.getD ti default
         st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
           (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = true) ∧
      (pm = true → (st.s.tasks.getD ti default).passedHeadOnMain = true) := by
  generalize hT : st.s.tasks.getD ti default = T
  unfold SettleFrame.passRecorded
  rw [hT]
  dsimp only
  have hc := passRecords_iff st.s T
  split
  · rename_i hr
    rw [hc] at hr
    split <;> rename_i h1 <;> refine ⟨_, _, _, rfl, ?_, ?_, ?_, ?_⟩ <;> simp_all
  · rename_i hr
    rw [hc] at hr
    exact ⟨T.passedHead, T.joinedHead, T.passedHeadOnMain, rfl, Or.inl rfl, fun h => absurd h hr, Or.inl rfl, id⟩


/-! ### The last place whose pass records a head -/

theorem lastAux_max (line : List LineStep) {j : Nat} (himp : (line.getD j default).implements = true) :
    ∀ n, j < n → n ≤ line.length → (∀ k, j < k → k < n → (line.getD k default).implements = false) →
      Rows.lastAux (line.take n).reverse (Int64.ofNat n) = Int64.ofNat (j + 1)
  | 0, hjn, _, _ => absurd hjn (Nat.not_lt_zero _)
  | n + 1, hjn, hn, hk => by
    have hlt : n < line.length := by omega
    have htake : (line.take (n + 1)).reverse = line.getD n default :: (line.take n).reverse := by
      rw [List.take_add_one, List.reverse_append]
      simp [List.getD_eq_getElem?_getD, hlt]
    rw [htake]
    rcases Nat.lt_or_ge j n with h | h
    · have hn' := hk n h (by omega)
      simp only [Rows.lastAux, hn', Bool.false_eq_true, ↓reduceIte, Rows.ofNat_succ_sub]
      exact lastAux_max line himp n h (by omega) fun k h1 h2 => hk k h1 (by omega)
    · have hjn' : j = n := by omega
      subst hjn'
      simp only [Rows.lastAux, himp, ↓reduceIte]

theorem lastImplementation_max {t : Task} {j : Nat} (hj : j < t.line.length)
    (himp : (t.line.getD j default).implements = true)
    (hmax : ∀ k, j < k → k < t.line.length → (t.line.getD k default).implements = false) :
    lastImplementation t = Int64.ofNat (j + 1) := by
  rw [Rows.lastImplementation_eq]
  have := lastAux_max t.line himp t.line.length hj (Nat.le_refl _) hmax
  rwa [List.take_length] at this

theorem toInt_ofNat_lt {k : Nat} (h : k < 2 ^ 62) : (Int64.ofNat k).toInt = k := Rows.ofNat_toInt (by omega)

theorem le_of_lt_succ' {k : Nat} {x : Int64} (hk : k < 2 ^ 62) (h : Int64.ofNat k < x + 1) : Int64.ofNat k ≤ x := by
  have h1 := toInt_ofNat_lt hk
  have hlo := Int64.le_toInt x
  have hhi := Int64.toInt_lt x
  rw [Int64.lt_iff_toInt_lt, Int64.toInt_add, Int64.toInt_one, h1] at h
  rw [Int64.le_iff_toInt_le, h1]
  simp only [Int.bmod] at h
  split at h <;> omega

theorem last_record {u : Task} (hS : Shape u) (hnp : ¬ PastRecord u u.«at»)
    (hp : PastRecord u (u.«at» + 1) ∨ Int64.ofNat u.line.length < u.«at» + 1) :
    ∃ j < u.line.length, Records u j ∧ u.«at» = Int64.ofNat (j + 1) ∧ ∀ k < u.line.length, Records u k → k ≤ j := by
  have hN := hS.1
  have hall : ∀ k < u.line.length, Records u k → Int64.ofNat (k + 1) ≤ u.«at» := by
    intro k hk hr
    refine le_of_lt_succ' (by omega) ?_
    rcases hp with hp | hp
    · exact hp k hk hr
    · have h1 := toInt_ofNat_lt (show k + 1 < 2 ^ 62 by omega)
      have h2 := toInt_ofNat_lt hN
      rw [Int64.lt_iff_toInt_lt] at hp ⊢
      rw [h1]
      rw [h2] at hp
      omega
  have hex : ∃ j, j < u.line.length ∧ Records u j ∧ ¬ Int64.ofNat (j + 1) < u.«at» :=
    Classical.byContradiction fun hne => hnp fun j hj hr =>
      Classical.byContradiction fun hlt => hne ⟨j, hj, hr, hlt⟩
  obtain ⟨j, hj, hr, hle⟩ := hex
  have hj1 := toInt_ofNat_lt (show j + 1 < 2 ^ 62 by omega)
  have heq : u.«at» = Int64.ofNat (j + 1) := by
    have := hall j hj hr
    rw [Int64.le_iff_toInt_le] at this
    rw [Int64.lt_iff_toInt_lt] at hle
    apply Int64.toInt_inj.mp
    omega
  refine ⟨j, hj, hr, heq, fun k hk hrk => ?_⟩
  have := hall k hk hrk
  rw [heq, Int64.le_iff_toInt_le, toInt_ofNat_lt (show k + 1 < 2 ^ 62 by omega), hj1] at this
  omega

theorem isStepPlace_eq (t : Task) (p : Int64) : isStepPlace t p = ((stepAt t p).2 && stepPlaced (stepAt t p).1) := by
  unfold isStepPlace stepPlaced
  cases stepAt t p with
  | mk x b => cases b <;> simp

theorem stepAt_past {t : Task} {k : Nat} (hk : t.line.length ≤ k) (hk2 : k < 2 ^ 62) :
    (stepAt t (Int64.ofNat (k + 1))).2 = false := by
  have : Int64.ofNat t.line.length < Int64.ofNat (k + 1) := by
    rw [Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (by omega), Rows.ofNat_toInt (by omega)]
    omega
  unfold stepAt
  rw [if_pos (by simp only [Bool.or_eq_true, decide_eq_true_eq]; exact Or.inr this)]

/-- At the last place whose pass records a head, a pass of a task that does not wait for its attestation, on a plan
that attests, records it, and where the task implements, this is its last implementation step. -/
theorem last_records_head {s : State} {u : Task} (hS : Shape u) {j : Nat} (hj : j < u.line.length)
    (hr : Records u j) (hat : u.«at» = Int64.ofNat (j + 1)) (hmax : ∀ k < u.line.length, Records u k → k ≤ j)
    (hw : u.wait ≠ WaitAttestation) (ha : s.attests = true) :
    (s.attests && isStepPlace u u.«at» && u.wait != WaitAttestation &&
      (u.«at» == lastImplementation u || !isStepPlace u (u.«at» + 1))) = true ∧
      (u.«at» == lastImplementation u || !implements u) = true := by
  have hN := hS.1
  have hstep : stepAt u u.«at» = (u.line.getD j default, true) := by rw [hat]; exact Rows.stepAt_place u hj hN
  have hpl := records_placed hS hj hr
  have hisp : isStepPlace u u.«at» = true := by rw [isStepPlace_eq, hstep]; simpa using hpl
  have hlast : (u.«at» == lastImplementation u || !implements u) = true := by
    cases himp : implements u
    · simp
    · have hji : (u.line.getD j default).implements = true := hr.1 himp
      have hl := lastImplementation_max hj hji fun k h1 h2 => by
        cases hk : (u.line.getD k default).implements
        · rfl
        · have := hmax k h2 ⟨fun _ => hk, fun h => by rw [himp] at h; exact absurd h (by decide)⟩
          omega
      simp [hl, hat]
  refine ⟨?_, hlast⟩
  rw [ha, hisp]
  have hw' : (u.wait != WaitAttestation) = true := by simpa using hw
  rw [hw']
  cases himp : implements u
  · have hnext : isStepPlace u (u.«at» + 1) = false := by
      rw [hat, Rows.ofNat_succ, isStepPlace_eq]
      rcases Nat.lt_or_ge (j + 1) u.line.length with h1 | h1
      · rw [Rows.stepAt_place u h1 hN]
        cases hp : stepPlaced (u.line.getD (j + 1) default)
        · rfl
        · have := hmax (j + 1) h1 ⟨fun h => by rw [himp] at h; exact absurd h (by decide), fun _ => hp⟩
          omega
      · rw [stepAt_past h1 (by omega)]
        rfl
    simp [hnext]
  · simp only [himp, Bool.not_true, Bool.or_false] at hlast
    simp [hlast]

/-- `t`'s pass records its head where it moves past its last recording place: the head it then carries. -/
def Passed1 (a : Bool) (t : Task) : Prop :=
  a = true → Shape t → (PastRecord t (t.«at» + 1) ∨ Int64.ofNat t.line.length < t.«at» + 1) → t.passedHead ≠ ""

/-! ## The engine's writes -/

/-- A write that keeps the tasks, the rows, the evidence and the plan keeps the invariant. -/
theorem heads_update {s s' : State} (h : HeadsKept s) (hr : s'.rows = s.rows) (ht : s'.tasks = s.tasks)
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by
  refine ⟨by rw [hr]; exact h.1, fun u hu => ?_, fun u hu => ?_⟩
  · rw [ha]; exact h.2.1 u (ht ▸ hu)
  · exact waitOK_of he ha (by rw [ht]) (h.2.2 u (ht ▸ hu)) rfl fun hw => ⟨hw, rfl, rfl⟩

theorem shapes_set {l : List Task} {i : Nat} {T : Task} (hsh : shape T = shape (l.getD i default)) :
    (l.set i T).map shape = l.map shape := by
  refine List.ext_getElem (by simp) fun k h1 h2 => ?_
  simp only [List.getElem_map, List.getElem_set]
  split
  · rename_i hik
    subst hik
    rw [hsh, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h2), Option.getD_some]
  · rfl

/-- A write of one task, of its shape, that keeps the rule and waits as `WaitOK` reads it. -/
theorem heads_withTask {s : State} {i : Nat} {T : Task} (h : HeadsKept s)
    (hsh : shape T = shape (s.tasks.getD i default)) (hG : Good s.attests T) (hW : WaitOK s T) :
    HeadsKept (withTask s i T) := by
  have hS : (withTask s i T).tasks.map shape = s.tasks.map shape := shapes_set hsh
  refine ⟨h.1, fun u hu => ?_, fun u hu => ?_⟩
  · rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.2.1 u hu
    · exact hG
  · rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact waitOK_of (s := s) (s' := withTask s i T) rfl rfl hS (h.2.2 u hu) rfl fun hw => ⟨hw, rfl, rfl⟩
    · exact waitOK_of (s := s) (s' := withTask s i u) rfl rfl hS hW rfl fun hw => ⟨hw, rfl, rfl⟩

theorem good_getD {s : State} (h : HeadsKept s) (i : Nat) : Good s.attests (s.tasks.getD i default) := by
  rcases getD_mem_or (l := s.tasks) i with hm | hm
  · exact h.2.1 _ hm
  · rw [hm]; exact good_default _

theorem waitOK_getD {s : State} (h : HeadsKept s) (i : Nat) : WaitOK s (s.tasks.getD i default) := by
  rcases getD_mem_or (l := s.tasks) i with hm | hm
  · exact h.2.2 _ hm
  · rw [hm]; exact waitOK_default _

/-- A line of the shape `Shape` holds a place whose pass records the task's passed head. -/
theorem records_exist {u : Task} (hS : Shape u) : ∃ j < u.line.length, Records u j := by
  cases himp : implements u
  · obtain ⟨j, hj, hp⟩ := hS.2.2.2.2.1
    exact ⟨j, hj, fun h => absurd h (by rw [himp]; decide), fun _ => hp⟩
  · have himp' : implements u = true := himp
    unfold implements at himp
    obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp himp
    obtain ⟨j, hj, hjs⟩ := List.getElem_of_mem hst
    refine ⟨j, hj, fun _ => ?_, fun h => ?_⟩
    · simp [List.getD_eq_getElem?_getD, hj, hjs, hsi]
    · rw [himp'] at h; exact absurd h (by decide)

/-- A task at place 1 or before stands past no recording place. -/
theorem not_pastRecord_low {u : Task} (hS : Shape u) {p : Int64} (hp : p.toInt ≤ 1) : ¬ PastRecord u p := by
  intro h
  obtain ⟨j, hj, hr⟩ := records_exist hS
  have := h j hj hr
  rw [Int64.lt_iff_toInt_lt, Rows.ofNat_toInt (by have := hS.1; omega)] at this
  omega

/-- A task that has not started keeps the rule and waits for nothing. -/
theorem good_unstarted {a : Bool} {u : Task} (hu : Unstarted u) : Good a u := by
  intro _ hS hP
  rcases hP with hsp | hpr
  · simp [stepsPassed, hu.1, TaskRunning, TaskPassed, TaskVerifying, TaskDone] at hsp
  · exact absurd hpr (not_pastRecord_low hS (by rw [hu.2.2]; decide))

/-- The task a ready move puts at its first step keeps the rule (`CloseAct.readyMove`). -/
theorem good_ready {a : Bool} {u : Task} (hu : Unstarted u) : Good a { u with «at» := 1 } := by
  intro _ hS hP
  rcases hP with hsp | hpr
  · simp [stepsPassed, hu.1, TaskRunning, TaskPassed, TaskVerifying, TaskDone] at hsp
  · exact absurd hpr (not_pastRecord_low hS (show (1 : Int64).toInt ≤ 1 by decide))

/-- The rows a GitHub write leaves: each the old row with its decision written, so in the same order. -/
theorem rowsSorted_decisions {old new : List Row} (h : RowsSorted old) (hl : new.length = old.length)
    (hk : ∀ k, k < new.length →
      new.getD k default = { old.getD k default with decision := (new.getD k default).decision }) :
    RowsSorted new := by
  unfold RowsSorted at h ⊢
  rw [List.pairwise_iff_getElem] at h ⊢
  intro i j hi hj hij
  have ki := hk i hi
  have kj := hk j hj
  simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, List.getElem?_eq_getElem hj,
    List.getElem?_eq_getElem (show i < old.length by omega), List.getElem?_eq_getElem (show j < old.length by omega),
    Option.getD_some] at ki kj
  rw [ki, kj]
  exact h i j (by omega) (by omega) hij



/-! ### Each write -/












/-! ### Finding: the engine move's predicate breaks `HeadsRecorded` -/




/-! ### The pass's head -/

theorem passRecorded_same {st : Stepping} {ti : Nat} (h : (SettleFrame.passRecorded st ti).2 = false) :
    (SettleFrame.passRecorded st ti).1 = st.s.tasks.getD ti default := by
  revert h
  unfold SettleFrame.passRecorded
  dsimp only
  split
  · split <;> intro h <;> simp at h
  · intro _; rfl

/-- The task `passAttested`'s first part writes carries a passed head where its pass moves it past its last recording
place. -/
theorem passed1_recorded {x : Stepping} {ti : Nat} (hG : Good x.s.attests (x.s.tasks.getD ti default))
    (hW : WaitOK x.s (x.s.tasks.getD ti default)) (hm : MoveOK x ti) :
    Passed1 x.s.attests (SettleFrame.passRecorded x ti).1 := by
  obtain ⟨hH, hWB, -, hnd⟩ := hm
  obtain ⟨p, jh, pm, he, hp, hp2, -, -⟩ := passRecorded_spec x ti
  rw [he]
  intro ha hS hpast
  show p ≠ ""
  by_cases hw : (x.s.tasks.getD ti default).wait = WaitAttestation
  · have hnr : (let t := x.s.tasks.getD ti default
      x.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
        (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = false := by
      dsimp only; rw [hw]; simp
    rcases hp with rfl | ⟨-, hpr⟩
    · rcases hW ha hS hw with h | ⟨h1, h3⟩
      · exact h
      · rcases hWB ha hS hw with h | h
        · rw [h1] at h; exact absurd h (by decide)
        · exact absurd h3 h
    · rw [hnr] at hpr; exact absurd hpr (by decide)
  · by_cases hpr0 : PastRecord (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»
    · have hTh := hG ha hS (Or.inr hpr0) hnd
      rcases hp with rfl | ⟨rfl, hrec⟩
      · exact hTh
      · exact hH hS hrec
    · obtain ⟨j, hj, hr, hat, hmax⟩ := last_record hS hpr0 hpast
      obtain ⟨hrec, himpl⟩ := last_records_head hS hj hr hat hmax hw ha
      rw [hp2 hrec himpl]
      exact hH hS hrec

/-- At the last step place of a line of the shape `Shape`: the place is step `k0`, and no later step is a step place. -/
theorem last_step_place {u : Task} (hS : Shape u) (h1 : isStepPlace u u.«at» = true)
    (h2 : isStepPlace u (u.«at» + 1) = false) :
    ∃ k0 < u.line.length, u.«at» = Int64.ofNat (k0 + 1) ∧ stepPlaced (u.line.getD k0 default) = true ∧
      ∀ k, k0 < k → k < u.line.length → stepPlaced (u.line.getD k default) = false := by
  have hN := hS.1
  rw [isStepPlace_eq] at h1
  have hok : (stepAt u u.«at»).2 = true := by
    cases hb : (stepAt u u.«at»).2
    · rw [hb] at h1; simp at h1
    · rfl
  obtain ⟨k0, hk0, he⟩ := stepAt_inv hN hok
  have hst : stepAt u u.«at» = (u.line.getD k0 default, true) := by rw [he]; exact Rows.stepAt_place u hk0 hN
  rw [hst] at h1
  refine ⟨k0, hk0, he, by simpa using h1, fun k hk1 hk2 => ?_⟩
  cases hp : stepPlaced (u.line.getD k default)
  · rfl
  · exfalso
    have hnext : stepPlaced (u.line.getD (k0 + 1) default) = true := by
      rcases Nat.lt_or_eq_of_le (show k0 + 1 ≤ k from hk1) with h | h
      · exact hS.2.2.2.1 k hk2 hp (k0 + 1) h
      · rw [h]; exact hp
    rw [isStepPlace_eq, he, Rows.ofNat_succ, Rows.stepAt_place u (by omega) hN] at h2
    rw [hnext] at h2
    simp at h2

/-- At the merge's gate (its task merges and stands at its last step place), the pass leaves a passed head. -/
theorem gate_head {x : Stepping} {ti : Nat} (hG : Good x.s.attests (x.s.tasks.getD ti default))
    (hW : WaitOK x.s (x.s.tasks.getD ti default)) (hm : MoveOK x ti) (ha : x.s.attests = true)
    (hS : Shape (x.s.tasks.getD ti default)) (hls : lastStepOf (x.s.tasks.getD ti default) = true) :
    (SettleFrame.passRecorded x ti).1.passedHead ≠ "" := by
  obtain ⟨hH, hWB, -, hnd⟩ := hm
  obtain ⟨p, jh, pm, he, hp, hp2, -, -⟩ := passRecorded_spec x ti
  rw [he]
  show p ≠ ""
  unfold lastStepOf at hls
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hls
  obtain ⟨hl1, hl2⟩ := hls
  by_cases hw : (x.s.tasks.getD ti default).wait = WaitAttestation
  · have hnr : (let t := x.s.tasks.getD ti default
      x.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
        (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = false := by
      dsimp only; rw [hw]; simp
    rcases hp with rfl | ⟨-, hpr⟩
    · rcases hW ha hS hw with h | ⟨h1, h3⟩
      · exact h
      · rcases hWB ha hS hw with h | h
        · rw [h1] at h; exact absurd h (by decide)
        · exact absurd h3 h
    · rw [hnr] at hpr; exact absurd hpr (by decide)
  · have hw' : ((x.s.tasks.getD ti default).wait != WaitAttestation) = true := by simpa using hw
    have hrec : (let t := x.s.tasks.getD ti default
      x.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
        (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = true := by
      dsimp only; rw [ha, hl1, hw', hl2]; simp
    by_cases himpl : ((x.s.tasks.getD ti default).«at» == lastImplementation (x.s.tasks.getD ti default) ||
        !implements (x.s.tasks.getD ti default)) = true
    · rw [hp2 hrec himpl]; exact hH hS hrec
    · rcases hp with rfl | ⟨rfl, -⟩
      · -- implementing, not at its last implementation step: every implementation index is below the place
        simp only [Bool.or_eq_true, beq_iff_eq, Bool.not_eq_true', not_or, Bool.not_eq_false] at himpl
        obtain ⟨hne, himp⟩ := himpl
        obtain ⟨k0, hk0, hat, -, hafter⟩ := last_step_place hS hl1 hl2
        refine hG ha hS (Or.inr fun j hj hr => ?_) hnd
        have hji := hr.1 himp
        have hjp := records_placed hS hj hr
        have hjk : j ≤ k0 := by
          rcases Nat.lt_or_ge k0 j with h | h
          · rw [hafter j h hj] at hjp; exact absurd hjp (by decide)
          · exact h
        rcases Nat.lt_or_eq_of_le hjk with h | h
        · rw [hat]; exact lt_ofNat h (by have := hS.1; omega)
        · exfalso
          subst h
          apply hne
          rw [hat]
          refine (lastImplementation_max hj hji fun k h1 h2 => ?_).symm
          cases hk : ((x.s.tasks.getD ti default).line.getD k default).implements
          · rfl
          · have hkp := records_placed hS h2 ⟨fun _ => hk, fun h => by rw [himp] at h; exact absurd h (by decide)⟩
            rw [hafter k h1 h2] at hkp; exact absurd hkp (by decide)
      · exact hH hS hrec

/-! ### The pass -/

theorem shape_not_default : ¬ Shape (default : Task) := by
  intro hS
  obtain ⟨-, -, -, -, ⟨j, hj, -⟩, -⟩ := hS
  exact absurd hj (Nat.not_lt_zero j)

theorem passed1_default (a : Bool) : Passed1 a default := fun _ hS => absurd hS shape_not_default

theorem passed1_congr {a : Bool} {t u : Task} (h : Passed1 a t) (hl : u.line = t.line) (hat : u.«at» = t.«at»)
    (hph : u.passedHead = t.passedHead) : Passed1 a u := by
  intro ha hS hp
  rw [hph]
  refine h ha ((shape_congr hl).1 hS) ?_
  rcases hp with hp | hp
  · exact Or.inl (by rw [← hat]; exact (pastRecord_congr hl _).1 hp)
  · exact Or.inr (by rw [← hat, ← hl]; exact hp)

theorem getD_put_self {l : List Task} {i : Nat} (hi : i < l.length) (u : Task) :
    (putTask l i u).getD i default = u := by
  simp [putTask, List.getD_eq_getElem?_getD, hi]

theorem getD_put_out {l : List Task} {i : Nat} (hi : ¬ i < l.length) (u : Task) :
    (putTask l i u).getD i default = default := by
  rw [putTask, List.set_eq_of_length_le (by omega), getD_default_of_le (by omega)]

/-- With distinct ids, a task written at an index, of the shape of the one there, is the task its id finds. -/
theorem put_index_self {l : List Task} {i : Nat} {T : Task} (hN : (l.map (·.id)).Nodup) (hi : i < l.length)
    (hsh : shape T = shape (l.getD i default)) :
    (putTask l i T).getD (taskIndex (putTask l i T) T.id).1 default = T := by
  have hids : (putTask l i T).map (·.id) = l.map (·.id) := DoneOnly.ids_of_shape (shapes_set hsh)
  rw [SettleAttest.taskIndex_ids hids, (shape_eq hsh).1, Rows.taskIndex_nodup hN hi, getD_put_self hi]

theorem getD_view {a b : List Task} (h : a.map SettleAttest.view = b.map SettleAttest.view) (i : Nat) :
    SettleAttest.view (a.getD i default) = SettleAttest.view (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> rw [ha, hb] at h' <;> simp_all

/-- The task `t1` written at `ti` of a stepping of the walk keeps `TOK` where `passAttested`'s first part wrote it. -/
theorem tok_recorded {a x : Stepping} {ti : Nat} (h : KpE a x) (hm : MoveOK x ti) :
    TOK a.s ti (SettleFrame.passRecorded x ti).1 := by
  have hx := h.task ti
  obtain ⟨hH, -, -⟩ := hm
  obtain ⟨p, jh, pm, he, hp, -, hpm, -⟩ := passRecorded_spec x ti
  rw [he]
  refine ⟨hx.1, ?_, ?_, startOK_congr hx.2.2.2 rfl (Or.inl Iff.rfl) (fun hw => Or.inl hw)⟩
  · intro ha hS hP hnc
    show p ≠ ""
    rcases hp with rfl | ⟨rfl, hrec⟩
    · exact hx.2.1 ha hS hP (notCarried_of (fun h => h) rfl hnc)
    · exact hH hS hrec
  · intro ha hS hw
    have hw0 : (x.s.tasks.getD ti default).wait = WaitAttestation := hw
    have hnr : (let t := x.s.tasks.getD ti default
      x.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
        (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = false := by
      dsimp only; rw [hw0]; simp
    have hpm' : pm = (x.s.tasks.getD ti default).passedHeadOnMain := by
      rcases hpm with h | h
      · exact h
      · rw [hnr] at h; exact absurd h (by decide)
    subst hpm'
    rcases hp with rfl | ⟨-, hpr⟩
    · exact hx.2.2.1 ha hS hw
    · rw [hnr] at hpr; exact absurd hpr (by decide)

/-- `passAttested` keeps the frame where its move is `MoveOK`, and where it does not hold the task, the task it leaves
carries a passed head wherever its pass moved it past its last recording place (`Passed1`). -/
theorem KpE.passAttested {a x : Stepping} {ti : Nat} (h : KpE a x) (hm : MoveOK x ti) :
    KpEP a (Workflow.passAttested x ti) ∧
      ((Workflow.passAttested x ti).1 = false →
        Passed1 a.s.attests ((Workflow.passAttested x ti).2.s.tasks.getD ti default)) := by
  have hT1 := tok_recorded h hm
  have hG : Good x.s.attests (x.s.tasks.getD ti default) := h.2.1 ▸ (h.task ti).2.1
  have hW : WaitOK x.s (x.s.tasks.getD ti default) := (h.task ti).waitOK h.2.2.1 h.2.1 h.shapes
  have hP1 : Passed1 a.s.attests (SettleFrame.passRecorded x ti).1 := h.2.1 ▸ passed1_recorded hG hW hm
  have hl1 : (SettleFrame.passRecorded x ti).1.line = (x.s.tasks.getD ti default).line :=
    (shape_eq (_root_.ProgressLine.Workflow.passRecorded_shape x ti)).2.2
  have hx0 : (x.s.tasks.getD ti default).«at» ≠ 0 := ne_zero_of_stepOk hm.2.2.1
  have hxl : ti < x.s.tasks.length :=
    Classical.byContradiction fun hn => hx0 (by rw [getD_default_of_le (by omega)]; rfl)
  have hp0 : (SettleFrame.passRecorded x ti).1.«at» ≠ 0 := by
    obtain ⟨p, jh, pm, he, -⟩ := passRecorded_spec x ti
    rw [he]; exact hx0
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  have hput : KpE a { x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 } :=
    KpE.put h rfl rfl rfl rfl hT1
  have hM : KpE a
      (Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 } ti).2 :=
    KpE.mergeAttested hput
  have hMv := SettleAttest.mergeAttested_tasks
    { x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 } ti
  have hFv := (SettleAttest.finishAttested_rows_view
    { x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 }).2
  generalize Workflow.mergeAttested { x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 } ti = R
    at hM hMv ⊢
  have hR0 : (R.2.s.tasks.getD ti default).«at» ≠ 0 := by
    rw [hMv]
    rcases (SettleFrame.whole_finishAttested
      { x with s.tasks := putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1 }).2 ti with e | ⟨-, e⟩ <;>
    · rw [e]
      show ((putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1).getD ti default).«at» ≠ 0
      rw [getD_put_self hxl]; exact hp0
  split
  · rename_i hgate
    simp only [Bool.and_eq_true, decide_eq_true_eq] at hgate
    obtain ⟨⟨⟨hatt, -⟩, hls⟩, -⟩ := hgate
    have hatt' : a.s.attests = true := h.2.1 ▸ hatt
    -- the gate's task carries t1's passed head and line
    have hview : SettleAttest.view (R.2.s.tasks.getD ti default) =
        SettleAttest.view ((putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1).getD ti default) := by
      rw [hMv]
      exact getD_view hFv ti
    have hRl : (R.2.s.tasks.getD ti default).line =
        ((putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1).getD ti default).line :=
      congrArg (fun v => v.2.2.1) hview
    have hRh : (R.2.s.tasks.getD ti default).passedHead =
        ((putTask x.s.tasks ti (SettleFrame.passRecorded x ti).1).getD ti default).passedHead :=
      congrArg (fun v => v.2.2.2.1) hview
    have hhead : Shape (R.2.s.tasks.getD ti default) → (R.2.s.tasks.getD ti default).passedHead ≠ "" := by
      intro hS
      have hS' := (shape_congr hRl).1 hS
      rw [hRh]
      by_cases hti : ti < x.s.tasks.length
      · rw [getD_put_self hti]
        rw [getD_put_self hti] at hS'
        exact gate_head hG hW hm hatt ((shape_congr hl1).1 hS') hls
      · rw [getD_put_out hti] at hS'
        exact absurd hS' shape_not_default
    have hP : Passed1 a.s.attests (R.2.s.tasks.getD ti default) := fun _ hS _ => hhead hS
    split
    · exact ⟨KpE.waitAttestation hM (fun _ hS => Or.inl (hhead hS)) (fun hu => hR0 hu.2.2),
        fun hf => Bool.noConfusion hf⟩
    · split
      · refine ⟨KpE.put hM rfl rfl rfl rfl
          (TOK.congr (hM.task ti) rfl rfl rfl id (fun hw => absurd hw (by dsimp only; decide)) (Or.inr hR0)
            (fun hw => absurd hw (by dsimp only; decide))), fun _ => ?_⟩
        by_cases hti : ti < R.2.s.tasks.length
        · show Passed1 _ ((putTask R.2.s.tasks ti _).getD ti default)
          rw [getD_put_self hti]
          exact passed1_congr hP rfl rfl rfl
        · show Passed1 _ ((putTask R.2.s.tasks ti _).getD ti default)
          rw [getD_put_out hti]
          exact passed1_default _
      · exact ⟨hM, fun _ => hP⟩
  · split
    · refine ⟨KpE.put h rfl rfl rfl rfl
        (TOK.congr hT1 rfl rfl rfl id (fun hw => absurd hw (by dsimp only; decide)) (Or.inr hp0)
          (fun hw => absurd hw (by dsimp only; decide))), fun _ => ?_⟩
      by_cases hti : ti < x.s.tasks.length
      · show Passed1 _ ((putTask x.s.tasks ti _).getD ti default)
        rw [getD_put_self hti]
        exact passed1_congr hP1 rfl rfl rfl
      · show Passed1 _ ((putTask x.s.tasks ti _).getD ti default)
        rw [getD_put_out hti]
        exact passed1_default _
    · rename_i hch
      refine ⟨h, fun _ => ?_⟩
      have hsame := passRecorded_same (Bool.of_not_eq_true hch)
      rw [← hsame]
      exact hP1



/-! ### The move on -/

/-- A place at or past 1 stays past 0 one place on: `x + 1` wraps to 0 only from -1. -/
theorem succ_ne_zero_of_one_le {x : Int64} (h : ¬ x < 1) : x + 1 ≠ 0 := by
  intro h0
  have h2 := congrArg Int64.toInt h0
  have h3 : ¬ x.toInt < 1 := fun h' => h (Int64.lt_iff_toInt_lt.mpr (by simpa using h'))
  have h4 := x.toInt_lt
  rw [Int64.toInt_add] at h2
  simp at h2
  unfold Int.bmod at h2
  dsimp only at h2
  split at h2 <;> omega

theorem ne_zero_of_one_le {x : Int64} (h : ¬ x < 1) : x ≠ 0 := fun e => h (e ▸ by decide)

/-- A task at a step stands at or past place 1. -/
theorem one_le_of_stepOk {u : Task} (h : (stepAt u u.«at»).2 = true) : ¬ u.«at» < 1 := by
  intro hlt
  unfold stepAt at h
  simp [hlt] at h

/-- A task moved past its line from `T`, which waits for nothing, stands past place 0 and carries its head past its last
recording place. -/
theorem tok_done {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T) (hw : T.wait = "")
    (h0 : T.«at» ≠ 0) (hc : Int64.ofNat T.line.length < T.«at» + 1) (st : TaskState) :
    TOK a i { T with state := st } :=
  ⟨hT.1, fun ha hS _ _ => hP ha hS (Or.inr hc), waitOK_noWait (by show T.wait ≠ _; rw [hw]; decide),
    startOK_placed hT.2.2.2 rfl h0⟩

/-- A task whose pass records its head past its last recording place (`Passed1`), moved one place on, carries a head
past every recording place before where it stands. -/
theorem pastHead_next {a : Bool} {T : Task} (hP : Passed1 a T) : PastHead a { T with «at» := T.«at» + 1 } :=
  fun ha hS hpr => hP ha hS (Or.inl hpr)

/-- A task moved to its next place from `T`, which waits for nothing, stands at or past place 1 and carries its head
past its last recording place. -/
theorem tok_next {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T) (hw : T.wait = "")
    (h1 : ¬ T.«at» < 1) : TOK a i { T with «at» := T.«at» + 1 } := by
  refine ⟨hT.1, fun ha hS hPr hnc => ?_, waitOK_noWait (by show T.wait ≠ _; rw [hw]; decide),
    ⟨⟨fun hu => absurd hu.2.2 (succ_ne_zero_of_one_le h1),
      fun hu => absurd (hT.2.2.2.1.2 hu).2.2 (ne_zero_of_one_le h1)⟩, fun _ => succ_ne_zero_of_one_le h1⟩⟩
  rcases hPr with hsp | hpr
  · exact hT.2.1 ha hS (Or.inl hsp) (notCarried_of (fun h => h) rfl hnc)
  · exact hP ha hS (Or.inl hpr)

theorem KpE.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KpE a x) (hm : MoveOK x ti) : KpE a (Workflow.moveOn x ti c n w) := by
  obtain ⟨hp, hP1⟩ := KpE.passAttested h hm
  have hcl := C5Reach.passAttested_clears x ti
  have h1x : ¬ (x.s.tasks.getD ti default).«at» < 1 := one_le_of_stepOk hm.2.2.1
  have hxl : ti < x.s.tasks.length :=
    Classical.byContradiction fun hn => h1x (by rw [getD_default_of_le (by omega)]; decide)
  have hat := C5Reach.passAttested_at x ti hxl
  ok_unfold [Workflow.moveOn]
  generalize Workflow.passAttested x ti = P at hp hP1 hcl hat ⊢
  obtain ⟨held, Q⟩ := P
  have hQ : KpE a Q := hp
  cases held
  · dsimp only at hP1 hcl hat ⊢
    have hP : Passed1 a.s.attests (Q.s.tasks.getD ti default) := hP1 rfl
    have hw : (Q.s.tasks.getD ti default).wait = "" := hcl rfl
    have h1 : ¬ (Q.s.tasks.getD ti default).«at» < 1 := by rw [hat]; exact h1x
    have h0 := ne_zero_of_one_le h1
    have hQl : ti < Q.s.tasks.length := by rw [hQ.2.2.2.1, ← h.2.2.2.1]; exact hxl
    repeat' kp_step
    all_goals first
      | exact tok_done (hQ.task ti) hP hw h0 (by assumption) _
      | exact tok_next (hQ.task ti) hP hw h1
      | exact succ_ne_zero_of_one_le h1
      | exact put_index_self hQ.nodup hQl rfl
      | exact Or.inr (pastHead_next hP)
      | (show TOK a.s (taskIndex a.s.tasks _).1 _
         rw [← hQ.index, Rows.taskIndex_nodup hQ.nodup hQl]
         exact tok_next (hQ.task ti) hP hw h1)
  · dsimp only
    repeat' kp_step
    all_goals contradiction

theorem line_getD_mem {l : List LineStep} {j : Nat} (hj : j < l.length) : l.getD j default ∈ l := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, Option.getD_some]
  exact List.getElem_mem hj

/-! ### The returns -/

theorem not_pastRecord_at {u : Task} {j : Nat} (hj : j < u.line.length) (hr : Records u j) :
    ¬ PastRecord u (Int64.ofNat (j + 1)) := by
  intro h
  have := h j hj hr
  rw [Int64.lt_iff_toInt_lt] at this
  omega

/-- A task written from `T`, which has started, of its shape, past place 0, that has not passed and stands past no
recording place keeps the rule; one that does not wait for its attestation waits as `WaitOK` reads it. -/
theorem tok_unpassed {a : State} {i : Nat} {T U : Task} (hT : TOK a i T) (hsh : shape U = shape T)
    (hsp : stepsPassed U = false) (hnp : Shape U → ¬ PastRecord U U.«at») (hw : U.wait ≠ WaitAttestation)
    (hs : ¬ Unstarted T) (h0 : U.«at» ≠ 0) : TOK a i U := by
  refine ⟨hsh.trans hT.1, fun _ hS hP => ?_, waitOK_noWait hw, startOK_started hT.2.2.2 hs h0⟩
  rcases hP with h | h
  · rw [hsp] at h; exact absurd h (by decide)
  · exact absurd h (hnp hS)

/-- A task does not stand past its last implementation step. -/
theorem not_pastRecord_lastImpl {u : Task} (hS : Shape u) (hne : lastImplementation u ≠ 0) :
    ¬ PastRecord u (lastImplementation u) := by
  have h := Rows.lastAux_take u.line hS.1 u.line.length (Nat.le_refl _)
  rw [List.take_length, ← Rows.lastImplementation_eq] at h
  obtain ⟨j, hj, he, hji⟩ := h.1 hne
  have himp : implements u = true := List.any_eq_true.mpr ⟨_, line_getD_mem hj, hji⟩
  rw [he]
  exact not_pastRecord_at hj ⟨fun _ => hji, fun h => by rw [himp] at h; exact absurd h (by decide)⟩

/-- The task a return writes (`returnedInput`), from one that has started: running at its last implementation step. -/
theorem tok_returned {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hne : lastImplementation T ≠ 0)
    (hs : ¬ Unstarted T) :
    TOK a i { T with «at» := lastImplementation T, state := TaskRunning, wait := "", pass := T.pass + 1 } :=
  tok_unpassed hT rfl rfl (fun hS hp => not_pastRecord_lastImpl ((shape_congr (v := T) rfl).1 hS) hne
      ((pastRecord_congr (v := T) rfl _).1 hp))
    (show ("" : String) ≠ WaitAttestation by decide) hs hne

/-- A task whose steps passed has started. -/
theorem started_of_stepsPassed {t : Task} (h : stepsPassed t = true) : ¬ Unstarted t := by
  intro hu
  unfold stepsPassed at h
  rw [hu.1] at h
  revert h
  decide

/-- An index whose task has an implementing place stands on the list. -/
theorem index_lt_of_lastImpl {l : List Task} {i : Nat} (h : lastImplementation (l.getD i default) ≠ 0) :
    i < l.length :=
  Classical.byContradiction fun hn => h (by rw [getD_default_of_le (by omega)]; decide)

/-- The return of the input `id`, which has started, to its last implementing place, entered there. -/
theorem KpE.returnMoved {a p : Stepping} {id : String} {why : FailedInput} (h : KpE a p)
    (hne : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0)
    (hs : ¬ Unstarted (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) :
    KpE a (_root_.ProgressLine.Workflow.returnMoved p id why) := by
  unfold _root_.ProgressLine.Workflow.returnMoved
  dsimp only
  have hput : KpE a
      { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
    KpE.put h rfl rfl rfl rfl (tok_returned (h.task (taskIndex p.s.tasks id).1) hne hs)
  exact KpE.markAgentWait (KpE.oweFailedFrom (KpE.enter hput (tok_returned (KpE.fresh_id h id) hne hs) hne
    (put_index_self h.nodup (index_lt_of_lastImpl hne) rfl) (Or.inl (notCarried_running rfl))))

/-- One return of `returnInputs`: a revocable input has passed its steps, so has started. -/
theorem KpE.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {id : String}
    (h : KpE a p) : KpE a (_root_.ProgressLine.Workflow.returnInputStep p t row carried id) := by
  unfold _root_.ProgressLine.Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hc
    have hne : lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) ≠ 0 := hc.2
    have hs : ¬ Unstarted (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) :=
      started_of_stepsPassed ((Bool.and_eq_true _ _).mp (Bool.of_not_eq_false hc.1)).1
    have hput : KpE a
        { p with s.tasks := putTask p.s.tasks (taskIndex p.s.tasks id).1 (returnedInput p.s id) } :=
      KpE.put h rfl rfl rfl rfl (tok_returned (h.task (taskIndex p.s.tasks id).1) hne hs)
    exact KpE.markAgentWait (KpE.oweFailedFrom (KpE.enter hput (tok_returned (KpE.fresh_id h id) hne hs) hne
      (put_index_self h.nodup (index_lt_of_lastImpl hne) rfl) (Or.inl (notCarried_running rfl))))

/-- `firstAttesting`'s loop. -/
def firstStep (step : LineStep) (r : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if step.attests = true then pure (ForInStep.done (some r.snd, r.snd)) else pure (ForInStep.yield (none, r.snd + 1))

theorem firstAttesting_loop' (t : Task) : ∀ (l : List LineStep) (k : Nat),
    (∀ i < l.length, l.getD i default = t.line.getD (k + i) default) → k + l.length ≤ t.line.length →
    (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstStep).fst = none ∨
    ∃ j, j < t.line.length ∧ (t.line.getD j default).attests = true ∧
      (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstStep).fst =
        some (Int64.ofNat (j + 1)) := by
  intro l
  induction l with
  | nil => intro _ _ _; exact Or.inl rfl
  | cons x xs ih =>
    intro k hl hk
    simp only [List.length_cons] at hk
    have hx0 : x = t.line.getD k default := by simpa using hl 0 (by simp)
    rw [List.forIn_cons]
    by_cases hx : x.attests = true
    · simp only [firstStep, hx, ↓reduceIte]
      exact Or.inr ⟨k, by omega, by rw [← hx0]; exact hx, rfl⟩
    · simp only [firstStep, hx, Bool.false_eq_true, ↓reduceIte]
      have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
        rw [Int64.ofNat_add (k + 1) 1]; rfl
      show (forIn xs ((none : Option Int64), Int64.ofNat (k + 1) + 1) firstStep).fst = none ∨ _
      rw [e]
      refine ih (k + 1) (fun i hi => ?_) (by omega)
      have := hl (i + 1) (by simp; omega)
      simp only [List.getD_cons_succ] at this
      rw [this]
      congr 1
      omega

/-- The first attesting place: place 1, or the place of a step that attests. -/
theorem firstAttesting_spec (t : Task) :
    firstAttesting t = 1 ∨ ∃ j, j < t.line.length ∧ (t.line.getD j default).attests = true ∧
      firstAttesting t = Int64.ofNat (j + 1) := by
  unfold firstAttesting
  simp only [Id.run]
  have hb : (fun step (r : Option Int64 × Int64) =>
      if step.attests = true then (pure (ForInStep.done (some r.snd, r.snd)) : Id _)
      else pure (ForInStep.yield (none, r.snd + 1))) = firstStep := rfl
  rw [hb]
  have hk := firstAttesting_loop' t t.line 0 (fun i _ => by simp) (by omega)
  have e1 : Int64.ofNat (0 + 1) = 1 := rfl
  rw [e1] at hk
  generalize forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) firstStep = st at hk ⊢
  rcases st with ⟨o, p⟩
  rcases hk with h | ⟨j, hj, ha, h⟩
  · simp only at h; subst h; exact Or.inl rfl
  · simp only at h; subst h; exact Or.inr ⟨j, hj, ha, rfl⟩

/-- A task that implements nothing does not stand past its first attesting place. -/
theorem not_pastRecord_firstAttesting {u : Task} (hS : Shape u) (himp : implements u = false) :
    ¬ PastRecord u (firstAttesting u) := by
  rcases firstAttesting_spec u with h | ⟨j, hj, ha, h⟩
  · rw [h]; exact not_pastRecord_low hS (by decide)
  · rw [h]
    have hp : stepPlaced (u.line.getD j default) = true := hS.2.2.1 _ (line_getD_mem hj) ha
    exact not_pastRecord_at hj ⟨fun h => by rw [himp] at h; exact absurd h (by decide), fun _ => hp⟩

/-- The task a rejoin writes (`rejoinAttester`), from one that has started, where its first attesting place is a step:
running there, waiting for its join. -/
theorem tok_rejoined {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (himp : implements T = false)
    (hs : ¬ Unstarted T) (hok : (stepAt T (firstAttesting T)).2 = true) :
    TOK a i
      { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
               joinAttempt := T.joinAttempt + 1 } :=
  tok_unpassed hT rfl rfl (fun hS hp => not_pastRecord_firstAttesting ((shape_congr (v := T) rfl).1 hS) himp
      ((pastRecord_congr (v := T) rfl _).1 hp))
    (show WaitJoin ≠ WaitAttestation by decide) hs (ne_zero_of_stepAt hok)

/-- The first attesting place of a line of the shape `Shape` stands on the line. -/
theorem firstAttesting_ok' {u : Task} (hS : Shape u) : (stepAt u (firstAttesting u)).2 = true := by
  have hN := hS.1
  obtain ⟨j0, hj0, -⟩ := hS.2.2.2.2.1
  rcases firstAttesting_spec u with h | ⟨j, hj, -, h⟩
  · rw [h, (by decide : (1 : Int64) = Int64.ofNat (0 + 1)), Rows.stepAt_place u (by omega) hN]
  · rw [h, Rows.stepAt_place u hj hN]

/-- The rejoin of the task at `ti`, which has started: every caller rejoins a task passed, done, or running and
waiting for its attestation, or standing past place 0. -/
theorem KpE.rejoinAttester {a x : Stepping} {ti : Nat} (h : KpE a x)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) : KpE a (Workflow.rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' kp_step
  all_goals
    rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc
    exact tok_rejoined (h.task ti) (Bool.eq_false_iff.mpr hc.1) hs (by simpa using hc.2)

theorem KpE.returnLacking {a x : Stepping} (h : KpE a x) : KpE a (Workflow.returnLacking x) := by
  rw [returnLacking_eq]
  split
  · exact h
  · exact kp_forIn h fun t ht p hp => by
      show KpE a (lackingStep x.s t p)
      unfold lackingStep
      split
      · rename_i hc
        simp only [Bool.and_eq_true, bne_iff_ne] at hc
        have h4 : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) =
            true := by
          have h1 := hc.1
          unfold returnsLacking at h1
          simp only [Bool.and_eq_true] at h1
          exact h1.1.2
        exact KpE.returnMoved hp hc.2 (KpE.started_of h hp ht (started_of_passedOrWaiting h4))
      · split
        · rename_i _ hc
          have h4 : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) =
              true := by
            unfold rejoinsUnread at hc
            simp only [Bool.and_eq_true] at hc
            exact hc.1.1.2
          exact KpE.rejoinAttester hp (KpE.started_of h hp ht (started_of_passedOrWaiting h4))
        · exact hp

/-- The stale-pass rerun of a review (`reenterReview`) of a running task: it enters the task again where it stands. -/
theorem KpE.reenterReview {a x : Stepping} {ti : Nat} (h : KpE a x)
    (hr : (x.s.tasks.getD ti default).state = TaskRunning) : KpE a (Workflow.reenterReview x ti) := by
  by_cases hc : taskIndex x.s.tasks (x.s.tasks.getD ti default).id = (ti, true) ∧
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · rw [SettleFrame.reenterReview_of_index x ti hc.1 hc.2]
    have hti : ti < x.s.tasks.length := by
      have := SettleFrame.taskIndex_bound (l := x.s.tasks) (id := (x.s.tasks.getD ti default).id) (by rw [hc.1])
      rwa [hc.1] at this
    have h0 : (x.s.tasks.getD ti default).«at» ≠ 0 := ne_zero_of_stepOk (stepOk_of_reviewing hc.2)
    have hT : TOK a.s ti { x.s.tasks.getD ti default with wait := "" } :=
      TOK.congr (h.task ti) rfl rfl rfl id
        (fun hw => absurd hw (show ("" : String) ≠ WaitAttestation by decide)) (Or.inr h0)
        (fun hw => absurd hw (show ("" : String) ≠ WaitAgent by decide))
    have hput : KpE a { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with wait := "" } } :=
      KpE.put h rfl rfl rfl rfl hT
    refine KpE.enter hput ?_ h0 (put_index_self h.nodup hti rfl) (Or.inl (notCarried_running hr))
    show TOK a.s (taskIndex a.s.tasks (x.s.tasks.getD ti default).id).1 _
    rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
    exact hT
  · rw [SettleFrame.reenterReview_of_not x ti hc]
    exact h

/-- The release of a task held for its children at a step: it runs there again, past place 0, and is entered. -/
theorem KpE.releaseHeldRetro {a x : Stepping} (h : KpE a x) : KpE a (Workflow.releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' kp_step
  all_goals
    rename_i ti y hy hcd _ _
    by_cases hti : ti < y.s.tasks.length
    · have hc' := hcd
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc'
      have hok : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true := by
        simpa using hc'.1
      have hheld : (y.s.tasks.getD ti default).state = TaskHeldForChildren := by simpa using hc'.2
      have hnd0 : isDone (y.s.tasks.getD ti default) = false := by unfold isDone; rw [hheld]; decide
      have hc : ¬ CarriedDone (y.s.tasks.getD ti default) ∨ PastHead a.s.attests (y.s.tasks.getD ti default) :=
        Or.inl (notCarried_of_notDone hnd0)
      have hz := ne_zero_of_stepOk hok
      first
        | exact hz
        | exact Or.inl (notCarried_running rfl)
        | exact hc
        | decide
        | exact put_index_self hy.nodup hti rfl
        | exact TOK.congr (hy.task ti) rfl rfl rfl (by tok_side) (by tok_side) (Or.inr hz) (by tok_side)
        | exact EnterK.congr (KpE.fresh_at hy hti) rfl rfl rfl (by tok_side) (by tok_side) (Or.inr hz)
            (by tok_side)
    · exfalso
      rw [getD_default_of_le (by omega)] at hcd
      exact hcd (by decide)

theorem failedInputs_fail (s : State) (t : Task) (place entry : Int64) :
    ∀ x ∈ failedInputs s t place entry, x ∈ attestedInputs s t place ∧
      (evidenceOf s.evidence x t.id place).2 = true ∧
      (evidenceOf s.evidence x t.id place).1.verdict = VerdictFail := by
  ok_unfold [failedInputs]
  refine forIn_invariant_mem _ _ _ (fun (acc : List String) => ∀ x ∈ acc, x ∈ attestedInputs s t place ∧
      (evidenceOf s.evidence x t.id place).2 = true ∧
      (evidenceOf s.evidence x t.id place).1.verdict = VerdictFail) (by simp) ?_
  intro id hid acc hacc
  split
  · rename_i hc
    intro x hx
    rcases List.mem_append.mp hx with hx | hx
    · exact hacc x hx
    · simp only [List.mem_singleton] at hx
      subst hx
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      exact ⟨hid, hc.1.1.1, hc.1.1.2⟩
  · exact hacc

/-- A failed input of `t`'s own evidence at its place is a fail it holds. -/
theorem failHeld_of_failed {s : State} {t : Task} {e : Int64} (h : failedInputs s t t.«at» e ≠ []) : FailHeld s t := by
  obtain ⟨x, hx⟩ := List.exists_mem_of_ne_nil _ h
  obtain ⟨h1, h2, h3⟩ := failedInputs_fail s t t.«at» e x hx
  exact ⟨x, h1, h2, by rw [h3]; decide⟩

/-- An id a step attests at `p` stands at a step of the line that attests. -/
theorem attestedInputs_step {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    (stepAt t p).2 = true ∧ (stepAt t p).1.attests = true := by
  unfold attestedInputs at h
  revert h
  rcases hst : stepAt t p with ⟨step, ok⟩
  dsimp only
  intro h
  split at h
  · exact absurd h List.not_mem_nil
  · split at h
    · exact absurd h List.not_mem_nil
    · rename_i hc
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false] at hc
      exact ⟨hc.1, hc.2⟩

/-- The return of attested work: an attester that implements nothing waits on the fail of its own it read
(`failedFor`), whether or not its work is on main. -/
theorem KpE.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} (h : KpE a x) :
    KpEP a (Workflow.returnAttested x ti c) := by
  show KpE a (Workflow.returnAttested x ti c).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  have hW : WaitReady x ti := fun _ _ => Or.inr ⟨himp, failHeld_of_failed hf'⟩
  have h0 : (x.s.tasks.getD ti default).«at» ≠ 0 := by
    obtain ⟨id, hid⟩ := List.exists_mem_of_ne_nil _ hins
    exact ne_zero_of_stepOk (attestedInputs_step hid).1
  rw [returnAttested_input_trace x ti c ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (KpE a) ?_ fun _ _ p hp => KpE.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KpE a) (KpE.waitAttestation h hW (fun hu => h0 hu.2.2)) fun _ _ p hp => KpE.tellInputHead hp


/-! ### The return of a failed step -/

theorem pastRecord_mono {u : Task} {p q : Int64} (h : PastRecord u p) (hpq : p.toInt ≤ q.toInt) :
    PastRecord u q := fun j hj hr => by
  have := h j hj hr
  rw [Int64.lt_iff_toInt_lt] at this ⊢
  omega

/-- A task written from `T`, which has started, back at a place no later than `T`'s but past place 0, its passed head
and state kept, waiting for nothing. -/
theorem tok_back {a : State} {i : Nat} {T U : Task} (hT : TOK a i T) (hsh : shape U = shape T)
    (hph : U.passedHead = T.passedHead) (hst : U.state = T.state) (hw : U.wait = "")
    (hat : Shape T → U.«at».toInt ≤ T.«at».toInt) (hs : ¬ Unstarted T) (h0 : U.«at» ≠ 0) : TOK a i U := by
  refine ⟨hsh.trans hT.1, fun ha hS hP hnc => ?_, waitOK_noWait (by rw [hw]; decide), startOK_started hT.2.2.2 hs h0⟩
  have hl : U.line = T.line := (shape_eq hsh).2.2
  have hST : Shape T := (shape_congr hl).1 hS
  rw [hph]
  refine hT.2.1 ha hST ?_ (notCarried_of (fun h => by unfold isDone at h ⊢; rw [hst]; exact h) (shape_eu hsh) hnc)
  rcases hP with h | h
  · exact Or.inl (by unfold stepsPassed at h ⊢; rw [hst] at h; exact h)
  · exact Or.inr (pastRecord_mono ((pastRecord_congr hl _).1 h) (hat hST))

/-- The place a failed step returns its task to is no later than the task's place, where a place the report names is
before it (`returnRefusal`). -/
theorem returnPlace_le {t : Task} {rt : Int64} (hN : t.line.length < 2 ^ 62)
    (hrt : 0 < rt → rt.toInt < t.«at».toInt) : (returnPlace t rt).toInt ≤ t.«at».toInt := by
  unfold returnPlace
  split
  · rename_i h
    have := hrt h
    omega
  · dsimp only
    split
    · rename_i hne
      obtain ⟨h1, h2⟩ := Rows.returnTarget_spec t hN
      by_cases hex : ∃ j, Rows.ImplBefore t j
      · obtain ⟨j, he, hib, -⟩ := h1 hex
        rw [he, Rows.ofNat_toInt (by have := hib.1; omega)]
        have := hib.2.1
        omega
      · rw [h2 hex] at hne
        exact absurd hne (by decide)
    · exact Int.le_refl _

/-- `returnAttested` that returns nothing leaves the stepping as it was. -/
theorem returnAttested_snd {x : Stepping} {ti : Nat} {c : Handoff}
    (h : (Workflow.returnAttested x ti c).1 = false) : (Workflow.returnAttested x ti c).2 = x := by
  revert h
  ok_unfold [Workflow.returnAttested]
  try simp only [Id.run_bind, Id.run_pure]
  split
  · intro _; rfl
  · split
    · intro _; rfl
    · intro h; exact Bool.noConfusion h

/-- The return of the work of the task at `ti`, which has started and is not carried done, to a place before it. -/
theorem KpE.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {n : Notice} {w : StepRecord} (h : KpE a x) (hti : ti < x.s.tasks.length)
    (hrt : 0 < rt → rt.toInt < (x.s.tasks.getD ti default).«at».toInt)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) (hnc : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    KpE a (Workflow.returnWork x ti rt c reason n w) := by
  have hr := KpE.returnAttested (c := c) (ti := ti) h
  have hsnd := returnAttested_snd (x := x) (ti := ti) (c := c)
  ok_unfold [Workflow.returnWork]
  generalize Workflow.returnAttested x ti c = P at hr hsnd ⊢
  obtain ⟨ret, Q⟩ := P
  cases ret
  · dsimp only at hr hsnd ⊢
    have hQ : Q = x := hsnd rfl
    subst hQ
    repeat' kp_step
    all_goals first
      | exact Or.inl hnc
      | (intro hz; apply ‹¬ (_ == (0 : Int64)) = true›; simpa using hz)
      | exact put_index_self h.nodup hti rfl
      | exact tok_back (h.task ti) rfl rfl rfl rfl (fun hS => returnPlace_le hS.1 hrt) hs
          (fun hz => ‹¬ (_ == (0 : Int64)) = true› (by simpa using hz))
      | (show TOK a.s (taskIndex a.s.tasks _).1 _
         rw [← h.index, Rows.taskIndex_nodup h.nodup hti]
         exact tok_back (h.task ti) rfl rfl rfl rfl (fun hS => returnPlace_le hS.1 hrt) hs
          (fun hz => ‹¬ (_ == (0 : Int64)) = true› (by simpa using hz)))
  · have hQ : KpE a Q := hr
    dsimp only
    repeat' kp_step
    all_goals contradiction

/-! ### The settle of the attestations -/

/-- A task, of a line of the shape `Shape`, whose own evidence is stale nowhere on a list of `s`'s evidence, plan and
shapes holds no fail of its own in `s`. -/
theorem not_failHeld_of_fresh {s S : State} {T : Task} (hS : Shape T)
    (he : S.evidence = s.evidence) (ha : S.attests = s.attests) (hsh : S.tasks.map shape = s.tasks.map shape)
    (hf : ownEvidenceStale S T = false) : ¬ FailHeld s T := by
  rintro ⟨id, hid, hfd, hv⟩
  have hA : attestedInputs S T T.«at» = attestedInputs s T T.«at» := DoneOnly.attestedInputs_shape ha hsh rfl _
  obtain ⟨hok, hat⟩ := attestedInputs_step hid
  obtain ⟨k, hk, hkat⟩ := stepAt_inv hS.1 hok
  have hplace : isStepPlace T T.«at» = true := by
    rw [isStepPlace_eq, hok]
    have hmem : (stepAt T T.«at»).1 ∈ T.line := by
      rw [hkat, Rows.stepAt_place T hk hS.1]; exact line_getD_mem hk
    simpa using hS.2.2.1 _ hmem hat
  have hst : ownEvidenceStale S T = true := by
    unfold ownEvidenceStale
    refine List.any_eq_true.mpr ⟨k, List.mem_range.mpr hk, ?_⟩
    try dsimp only
    rw [← hkat, hplace, Bool.true_and]
    refine List.any_eq_true.mpr ⟨id, by rw [hA]; exact hid, ?_⟩
    unfold ownEvidenceStaleAt
    rw [he]
    simp [hv]
  rw [hf] at hst
  exact absurd hst (by decide)

/-- The guard of a move on, as the pass reads it. -/
theorem move_guard' {st w : String} {c ok : Bool}
    (h : ¬ (st != TaskRunning || w != WaitAttestation || c || !ok) = true) :
    st = TaskRunning ∧ w = WaitAttestation ∧ ok = true := by
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not, Bool.not_eq_true] at h
  exact ⟨h.1.1.1, h.1.1.2, by simpa using h.2⟩

/-- The pass's guard against a rejoin of a waiting task, where it moves the task on. The clause takes an attester that
implements nothing whether or not its work is on main (LEGION 2026-12-19 02:28:59Z, `Step.lean`), so the guard leaves
only a task that implements or whose own evidence is not stale. -/
theorem guard_move {T : Task} {S : State} {u r : Bool}
    (h : ¬ (!implements T && (u || r || !joinedCurrent S.tasks T || ownEvidenceStale S T)) = true) :
    implements T = true ∨ ownEvidenceStale S T = false := by
  cases hi : implements T
  · right
    rw [hi] at h
    simp only [Bool.not_false, Bool.true_and, Bool.or_eq_true, not_or] at h
    exact Bool.eq_false_iff.mpr h.2
  · exact Or.inl rfl

/-- A task the pass moves on: it waits for its attestation at a step, so its pass records nothing, and the pass's guard
left it holding no fail of its own, or implementing. -/
theorem moveOK_settle {a y F : Stepping} {n : Nat} (hK : KpE a y) (hF : KpE a F)
    (hT : y.s.tasks.getD n default = F.s.tasks.getD n default)
    (hr : (F.s.tasks.getD n default).state = TaskRunning)
    (hw : (F.s.tasks.getD n default).wait = WaitAttestation)
    (hok : (stepAt (F.s.tasks.getD n default) (F.s.tasks.getD n default).«at»).2 = true)
    (hg : implements (F.s.tasks.getD n default) = true ∨
      ownEvidenceStale F.s (F.s.tasks.getD n default) = false) : MoveOK y n := by
  refine ⟨fun _ hrec => ?_, fun _ hS _ => ?_, by rw [hT]; exact hok, by rw [hT]; exact notCarried_running hr⟩
  · exfalso
    have hw' : (y.s.tasks.getD n default).wait = WaitAttestation := by rw [hT]; exact hw
    have hn : (let t := y.s.tasks.getD n default
      y.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation &&
        (t.«at» == lastImplementation t || !isStepPlace t (t.«at» + 1))) = false := by
      dsimp only; rw [hw']; simp
    rw [hn] at hrec
    exact absurd hrec (by decide)
  · rw [hT] at hS ⊢
    rcases hg with h | h
    · exact Or.inl h
    · exact Or.inr (not_failHeld_of_fresh hS (hF.2.2.1.trans hK.2.2.1.symm) (hF.2.1.trans hK.2.1.symm)
        (hF.shapes.trans hK.shapes.symm) h)

/-- One pass of the settle (`settlePass`, the walk of `ProgressReport.pass_keeps_of`) keeps the frame: each move on is
of a task that waits for its attestation, whose guard the pass read on the list the finish left. -/
theorem KpE.settlePass {a x : Stepping} (h : KpE a x) : KpE a (Workflow.settlePass x) := by
  have hN := h.nodup
  unfold Workflow.settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  · have hW := SettleFrame.whole_finishAttested x
    have hFK : KpE a (Workflow.finishAttested x) := KpE.finishAttested h
    have h0 : SettleFrame.Inv x (Workflow.finishAttested x).s.tasks 0 (Workflow.finishAttested x) ∧
        KpE a (Workflow.finishAttested x) := by
      obtain ⟨⟨ha, hm, hid, l, hl⟩, hd⟩ := hW
      refine ⟨⟨⟨ha, hm, hid, l, hl, fun j => ?_⟩, fun k _ => SettleFrame.DoneOrSame.refl _⟩, hFK⟩
      rcases hd j with h | ⟨hp, h⟩
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨hp, h⟩)
    refine (SettleFrame.forIn_pos
      (P := fun n y => SettleFrame.Inv x (Workflow.finishAttested x).s.tasks n y ∧ KpE a y)
      _ _ _ h0 ?_).2
    intro n hn y ⟨hy, hK⟩
    have hids : (Workflow.finishAttested x).s.tasks.map (·.id) = x.s.tasks.map (·.id) := hW.1.2.2.1
    have hyl : n < y.s.tasks.length := by
      rw [SettleFrame.length_of_ids hy.1.2.2.1, ← SettleFrame.length_of_ids hids]; exact hn
    have hyN : (y.s.tasks.map (·.id)).Nodup := by rw [hy.1.2.2.1]; exact hN
    have hti : taskIndex y.s.tasks ((Workflow.finishAttested x).s.tasks.getD n default).id = (n, true) := by
      rw [← SettleFrame.getD_id (hy.1.2.2.1.trans hids.symm) n]
      exact SettleFrame.taskIndex_nodup hyN hyl
    have hS := hW.2
    try dsimp only
    rw [hti]
    try dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, bne_iff_ne] at hc
      exact ⟨_, rfl, SettleFrame.rejoin_step hy, KpE.rejoinAttester hK (KpE.started_at hFK hK fun hu => hc.2 hu.2.2)⟩
    split
    · exact ⟨_, rfl, hy.skip, hK⟩
    rename_i hB
    obtain ⟨hr, hw, hok⟩ := move_guard' hB
    have hT : y.s.tasks.getD n default = (Workflow.finishAttested x).s.tasks.getD n default :=
      (hy.2 n (Nat.le_refl n)).of_ne (by rw [hr]; exact SettleFrame.running_ne_passed)
    have hsF : ¬ Unstarted ((Workflow.finishAttested x).s.tasks.getD n default) :=
      started_of_wait (by rw [hw]; decide)
    have hsy : ¬ Unstarted (y.s.tasks.getD n default) := KpE.started_at hFK hK hsF
    repeat' split
    all_goals refine ⟨_, rfl, ?_⟩
    all_goals first
      | with_reducible exact ⟨hy.skip, hK⟩
      | with_reducible exact ⟨SettleFrame.rejoin_step hy, KpE.rejoinAttester hK hsy⟩
      | exact ⟨SettleFrame.move_step hy hS hyl hyN hr hw _ _ _ (SettleFrame.endingOf_task _ _ _ _ _),
          KpE.moveOn hK (moveOK_settle hK hFK hT hr hw hok (guard_move (by assumption)))⟩
      | (rename_i hg
         exact ⟨SettleFrame.reenter_step hy hS hyl hyN hr hw (SettleFrame.review_of_guard hg),
           KpE.reenterReview hK (by rw [hT]; exact hr)⟩)

/-- The rerun of the done attesters: each it rejoins is done, so has started. -/
theorem KpE.rerunDone {a x : Stepping} (h : KpE a x) : KpE a (Workflow.rerunDone x) := by
  unfold Workflow.rerunDone
  split
  · exact h
  · refine kp_foldl_mem h fun y t ht hy => ?_
    unfold rerunStep
    split
    · rename_i hc
      have hd : t.state = TaskDone := by
        simp only [rerunsDone, Bool.and_eq_true, beq_iff_eq] at hc
        exact hc.1.1.1.1.1.1
      exact KpE.rejoinAttester hy (KpE.started_of h hy ht (started_of_state (by rw [hd]; decide)))
    · exact hy

theorem KpE.settleAttestations {a x : Stepping} (h : KpE a x) : KpE a (Workflow.settleAttestations x) :=
  SettleRepeat.settle_inv (KpE a) (fun _ hx => KpE.settlePass (KpE.rerunDone hx)) x h


/-! ### The writers of evidence

A writer of evidence leaves the frame `KpE` (its evidence changes), so the walk re-anchors after it: `HK` is the
frame's anchor, a stepping with distinct ids that keeps the invariant. -/

/-- A stepping the walk can anchor at: distinct task ids, the invariant, and its sibling `StartsKept`. -/
def HK (x : Stepping) : Prop := (x.s.tasks.map (·.id)).Nodup ∧ HeadsKept x.s ∧ StartsKept x.s

theorem KpE.hk {a x : Stepping} (h : KpE a x) : HK x := ⟨h.nodup, h.kept, h.started⟩

theorem HK.kpe {x : Stepping} (h : HK x) : KpE x x := KpE.refl x h.1 h.2.1 h.2.2

/-- The row `evidenceOf` matches (`Attest.lean:165`). -/
def evMatchH (task attester : String) (position : Int64) (a : Attestation) : Bool :=
  a.task == task && a.attester == attester && a.position == position

theorem evidenceOf_findH (ev : List Attestation) (task attester : String) (position : Int64) :
    evidenceOf ev task attester position =
      ((ev.find? (evMatchH task attester position)).getD default,
        (ev.find? (evMatchH task attester position)).isSome) := by
  unfold evidenceOf
  simp only [Id.run]
  induction ev with
  | nil => rfl
  | cons x xs ih =>
    simp only [List.forIn_cons, List.find?_cons]
    by_cases hx : (x.task == task && x.attester == attester && x.position == position) = true
    · have hm : evMatchH task attester position x = true := hx
      simp only [hx, ↓reduceIte, hm]
      rfl
    · have hm : evMatchH task attester position x = false := by simpa [evMatchH] using hx
      simp only [hx, Bool.false_eq_true, ↓reduceIte, hm]
      exact ih

theorem find?_set_neH {α : Type} {p : α → Bool} {a : α} (ha : p a = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i a).find? p = l.find? p
  | [], _, _ => rfl
  | x :: xs, 0, h => by
    have hx : p x = false := h (by simp)
    simp [List.find?_cons, ha, hx]
  | x :: xs, i + 1, h => by
    have ih := find?_set_neH ha xs i (fun hi => by
      have := h (by simp only [List.length_cons]; omega)
      rwa [List.getElem_cons_succ] at this)
    rw [List.set_cons_succ, List.find?_cons, List.find?_cons, ih]

theorem find?_insert_neH {α : Type} {p : α → Bool} {a : α} (ha : p a = false) (l : List α) (i : Nat) :
    (l.take i ++ a :: l.drop i).find? p = l.find? p := by
  conv => rhs; rw [← List.take_append_drop i l]
  rw [List.find?_append, List.find?_append, List.find?_cons, ha]

/-- `put` changes no first match of a key it does not write. -/
theorem find?_put_neH {α : Type} [Inhabited α] {l : List α} {v : α} {cmp : α → α → Ordering} {p : α → Bool}
    (hv : p v = false) (heq : ∀ x, cmp x v = .eq → p x = false) : (put l v cmp).find? p = l.find? p := by
  have hf := @binarySearchFunc_found _ _ _ l v cmp
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  dsimp only at hf ⊢
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact find?_insert_neH hv l i
  · simp only [↓reduceIte]
    obtain ⟨-, hc⟩ := hf rfl
    refine find?_set_neH hv l i fun h => ?_
    have := heq _ hc
    rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h, Option.getD_some] at this

/-- The evidence's key order (`putAttestation`'s comparator, `Attest.lean:180-181`). -/
def evKeyH (a b : Attestation) : Ordering :=
  (compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))

theorem evKey_eqH {a b : Attestation} (h : evKeyH a b = .eq) :
    a.task = b.task ∧ a.attester = b.attester ∧ a.position = b.position := by
  unfold evKeyH at h
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqCmp.eq_of_compare h.1, Std.LawfulEqCmp.eq_of_compare h.2.1,
    Std.LawfulEqCmp.eq_of_compare h.2.2⟩

theorem evMatch_keyH {x a : Attestation} {task att : String} {pos : Int64} (h : evKeyH x a = .eq) :
    evMatchH task att pos x = evMatchH task att pos a := by
  obtain ⟨h1, h2, h3⟩ := evKey_eqH h
  unfold evMatchH; rw [h1, h2, h3]

theorem putAttestation_eqH (ev : List Attestation) (a : Attestation) :
    putAttestation ev a =
      if ((evidenceOf ev a.task a.attester a.position).2 &&
          ((compare a.attempt (evidenceOf ev a.task a.attester a.position).1.attempt).then
            (compare a.entry (evidenceOf ev a.task a.attester a.position).1.entry) == .lt)) = true then ev
      else put ev a evKeyH := rfl

/-- `putAttestation` changes no row of another key, in any order of the evidence. -/
theorem evidenceOf_put_neH {ev : List Attestation} {a : Attestation} {task att : String} {pos : Int64}
    (h : evMatchH task att pos a = false) :
    evidenceOf (putAttestation ev a) task att pos = evidenceOf ev task att pos := by
  rw [putAttestation_eqH]
  split
  · rfl
  · rw [evidenceOf_findH, evidenceOf_findH, find?_put_neH h (fun x hx => (evMatch_keyH hx).trans h)]

/-- A task keeps `WaitOK` where one attestation is put, unless the attestation is its own and it waits. -/
theorem waitOK_putAttestation {s : State} {u : Task} {a : Attestation} (hW : WaitOK s u)
    (h : a.attester = u.id → u.wait ≠ WaitAttestation) :
    WaitOK { s with evidence := putAttestation s.evidence a } u := by
  intro ha hS hw
  rcases hW ha hS hw with h1 | ⟨h1, id, hid, hf, hv⟩
  · exact Or.inl h1
  · have hne : (a.attester == u.id) = false := by
      cases hb : (a.attester == u.id)
      · rfl
      · exact absurd hw (h (by simpa using hb))
    have hm : evMatchH id u.id u.«at» a = false := by simp [evMatchH, hne]
    refine Or.inr ⟨h1, id, hid, ?_⟩
    show (evidenceOf (putAttestation s.evidence a) id u.id u.«at»).2 = true ∧
      (evidenceOf (putAttestation s.evidence a) id u.id u.«at»).1.verdict ≠ VerdictPass
    rw [evidenceOf_put_neH hm]
    exact ⟨hf, hv⟩

theorem heads_putAttestation {s : State} {a : Attestation} (h : HeadsKept s)
    (hw : ∀ u ∈ s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HeadsKept { s with evidence := putAttestation s.evidence a } :=
  ⟨h.1, fun u hu => h.2.1 u hu, fun u hu => waitOK_putAttestation (h.2.2 u hu) (hw u hu)⟩

/-- A stepping that puts one attestation, of no waiting task's own key, stays an anchor. -/
theorem HK.put {x : Stepping} {a : Attestation} (h : HK x)
    (hw : ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HK { x with s.evidence := putAttestation x.s.evidence a } :=
  ⟨h.1, heads_putAttestation h.2.1 hw, h.2.2⟩

/-- `keepAttestations`' first loop keeps the anchor where no row it puts is a waiting task's own. -/
theorem HK.keepEvidence {x : Stepping} {kept : List Attestation} (h : HK x)
    (hk : ∀ a ∈ kept, ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HK (_root_.ProgressLine.Workflow.keepEvidence x kept) ∧ (_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks = x.s.tasks := by
  unfold _root_.ProgressLine.Workflow.keepEvidence
  show (fun y : Stepping => HK y ∧ y.s.tasks = x.s.tasks) (Id.run (forIn (m := Id) kept x _))
  refine forIn_inv (fun y : Stepping => HK y ∧ y.s.tasks = x.s.tasks) ⟨h, rfl⟩ ?_
  intro a ha y ⟨hy, ht⟩
  exact ⟨HK.put hy (fun u hu => hk a ha u (ht ▸ hu)), ht⟩

theorem joinedOf_fields (u : Task) (r : Report) :
    shape (joinedOf u r) = shape u ∧ (joinedOf u r).«at» = u.«at» ∧ (joinedOf u r).passedHead = u.passedHead ∧
      (joinedOf u r).state = u.state ∧ (joinedOf u r).wait = u.wait := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => shape t = shape u ∧ t.«at» = u.«at» ∧ t.passedHead = u.passedHead ∧
    t.state = u.state ∧ t.wait = u.wait) ⟨rfl, rfl, rfl, rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

/-- A report's evidence and joined head (`keepAttestations`) keep the anchor where no row it keeps is a waiting
task's own. -/
theorem HK.keepAttestations {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} (h : HK x)
    (hk : ∀ a ∈ kept, ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation) :
    HK (Workflow.keepAttestations x ti r kept) := by
  obtain ⟨hE, hT⟩ := HK.keepEvidence h hk
  rw [keepAttestations_eq]
  split
  · exact hE
  · have hK := hE.kpe
    obtain ⟨j1, j2, j3, j4, j5⟩ := joinedOf_fields ((_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks.getD ti default) r
    refine KpE.hk (a := _root_.ProgressLine.Workflow.keepEvidence x kept) ?_
    exact KpE.put hK rfl rfl rfl rfl (TOK.congr (hK.task ti) j1 j2 j3
      (fun hsp => by unfold stepsPassed at hsp ⊢; rw [j4] at hsp; exact hsp)
      (fun hw => j5 ▸ hw) (Or.inl (by rw [j4, j5])) (fun hw => Or.inl (j5 ▸ hw))
      (Or.inl fun hd => by unfold isDone at hd ⊢; rw [j4]; exact hd))

/-! ### The rows a report keeps -/

theorem mem_ite_nilH {α : Type} {c : Prop} [Decidable c] {a : α} {X : List α} (h : a ∈ (if c then [] else X)) :
    ¬ c ∧ a ∈ X := by
  split at h
  · exact absurd h List.not_mem_nil
  · exact ⟨‹_›, h⟩

theorem keptLoop {l : List Input}
    {f : Input → Option (List Attestation × String × String) × Unit →
      Id (ForInStep (Option (List Attestation × String × String) × Unit))}
    (hf : ∀ x u, (∃ v : List Attestation × String × String, v.1 = [] ∧ f x u = pure (.done (some v, ()))) ∨
      f x u = pure (.yield (none, ()))) :
    ∀ v, (Id.run (forIn l (none, ()) f)).1 = some v → v.1 = [] := by
  refine forIn_inv (fun u : Option (List Attestation × String × String) × Unit => ∀ v, u.1 = some v → v.1 = [])
    (fun v h => by cases h) ?_
  intro x _ u _
  rcases hf x u with ⟨w, hw, hd⟩ | hd
  · rw [hd]
    intro v hv
    cases hv
    exact hw
  · rw [hd]
    intro v hv
    cases hv

theorem attestationsKept_attester (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) :
    ∀ a ∈ attestationsKept s t row entry r, a.attester = t.id := by
  ok_unfold [attestationsKept]
  refine forIn_inv (fun kept : List Attestation => ∀ a ∈ kept, a.attester = t.id) (by simp) ?_
  intro id _ b hb
  dsimp only [Id.run, pure, ForInStep.value]
  intro a ha
  rcases List.mem_append.mp ha with ha | ha
  · exact hb a ha
  · rw [List.mem_singleton.mp ha]

/-- Every row a report keeps is its task's own, and only a task that waits for nothing keeps rows: `attestationOf`
refuses ATTESTATION_WAITING before its rows (`Attest.lean:482-483`). -/
theorem attestationOf_kept (s : State) (t : Task) (row : Row) (entry : Run) (r : Report) (current late : Bool) :
    ∀ a ∈ (attestationOf s t row entry r current late).1, a.attester = t.id ∧ t.wait = "" := by
  intro a ha
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2,
    attestationOf] at ha
  simp only [apply_ite Id.run, apply_ite Prod.fst, Id.run_pure, Id.run_bind] at ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨hw, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  obtain ⟨-, ha⟩ := mem_ite_nilH ha
  have hw' : t.wait = "" := by simpa using hw
  split at ha
  · rename_i v hv
    have h1 := keptLoop (fun x u => by
      split
      · exact Or.inl ⟨_, rfl, rfl⟩
      · exact Or.inr rfl) v hv
    simp only [Id.run_pure, h1] at ha
    exact absurd ha List.not_mem_nil
  · simp only [Id.run_pure] at ha
    exact ⟨attestationsKept_attester s t row entry r a ha, hw'⟩

/-- The step once rule 17 took a report (`takenSt`) is an anchor: its row is put in order, and the rows it keeps are
its task's own, kept only where that task waits for nothing. -/
theorem HK.takenSt {s : State} {t : Core.Time} {r : Report} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (hti : Case.index s r < s.tasks.length) : HK (_root_.ProgressLine.Workflow.takenSt s t r) := by
  have h0 : KpE { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KpE.refl _ hN hK hS
  unfold _root_.ProgressLine.Workflow.takenSt
  simp only [Id.run_pure, Id.run_bind]
  split
  · refine HK.keepAttestations (KpE.hk (a := { s, effects := [], «at» := t }) ?_) fun a ha u hu hid => ?_
    · repeat' kp_step
      all_goals exact h0
    · obtain ⟨hat, hw⟩ := attestationOf_kept _ _ _ _ _ _ _ a ha
      have hu' : u ∈ s.tasks := by rw [closeOwed_eq] at hu; exact hu
      have hT : Case.task s r ∈ s.tasks := Rows.getD_mem hti
      have := C5Frames.eq_of_ids_nodup hN hu' hT (hid.symm.trans hat)
      rw [this, hw]
      decide
  · refine KpE.hk (a := { s, effects := [], «at» := t }) ?_
    repeat' kp_step
    all_goals exact h0


/-! ### The head a report's pass records -/

/-- Two tasks that agree on what a pass reads of them. -/
def Agree (u v : Task) : Prop :=
  u.id = v.id ∧ u.«at» = v.«at» ∧ u.line = v.line ∧ u.wait = v.wait ∧ u.pullState = v.pullState ∧
    u.pullHead = v.pullHead ∧ u.state = v.state

theorem Agree.refl (u : Task) : Agree u u := ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem stepAt_line {u v : Task} (h : u.line = v.line) (p : Int64) : stepAt u p = stepAt v p := by
  unfold stepAt; rw [h]

/-- A task that agrees with one at a step stands at a step. -/
theorem stepOk_of_agree {u v : Task} (hag : Agree u v) (h : (stepAt v v.«at»).2 = true) :
    (stepAt u u.«at»).2 = true := by
  rw [hag.2.1, stepAt_line hag.2.2.1]; exact h

theorem isStepPlace_line {u v : Task} (h : u.line = v.line) (p : Int64) : isStepPlace u p = isStepPlace v p := by
  unfold isStepPlace; rw [stepAt_line h]

theorem lastImplementation_line {u v : Task} (h : u.line = v.line) : lastImplementation u = lastImplementation v := by
  rw [Rows.lastImplementation_eq, Rows.lastImplementation_eq, h]

theorem passRecordCondition_agree {s s' : State} {u v : Task} (ha : s.attests = s'.attests) (h : Agree u v) :
    (s.attests && isStepPlace u u.«at» && u.wait != WaitAttestation &&
      (u.«at» == lastImplementation u || !isStepPlace u (u.«at» + 1))) =
    (s'.attests && isStepPlace v v.«at» && v.wait != WaitAttestation &&
      (v.«at» == lastImplementation v || !isStepPlace v (v.«at» + 1))) := by
  obtain ⟨-, h2, h3, h4, -, -⟩ := h
  rw [ha, isStepPlace_line h3, isStepPlace_line h3, lastImplementation_line h3, h2, h4]

theorem stepPassHead_agree {u v : Task} (h : Agree u v) (row : Row) :
    (let head := if (stepAt u u.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved then
       row.decision.head else row.commit
     if head == "" && u.pullState != "" then u.pullHead else head) =
    (let head := if (stepAt v v.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved then
       row.decision.head else row.commit
     if head == "" && v.pullState != "" then v.pullHead else head) := by
  obtain ⟨-, h2, h3, -, h5, h6, -⟩ := h
  rw [stepAt_line h3, h2, h5, h6]

theorem stepPassHead_rows {T : Task} {a b : Row} (h1 : a.commit = b.commit)
    (h2 : a.decision.state = b.decision.state) (h3 : a.decision.head = b.decision.head) :
    (let head := if (stepAt T T.«at»).1.phase == Reviewing && a.decision.state == DecisionApproved then
       a.decision.head else a.commit
     if head == "" && T.pullState != "" then T.pullHead else head) =
    (let head := if (stepAt T T.«at»).1.phase == Reviewing && b.decision.state == DecisionApproved then
       b.decision.head else b.commit
     if head == "" && T.pullState != "" then T.pullHead else head) := by
  rw [h1, h2, h3]

/-- The pass of `T`, on the plan and rows of `S`, records a non-empty head wherever it records one. This statement
does not assert that a headless pass is refused: its stall is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
def HeadAt (S : State) (T : Task) : Prop :=
  Shape T →
    (S.attests && isStepPlace T T.«at» && T.wait != WaitAttestation &&
      (T.«at» == lastImplementation T || !isStepPlace T (T.«at» + 1))) = true →
    (let row := rowAt S.rows T.id T.«at» (stepAt T T.«at»).1.role
     let head := if (stepAt T T.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved then
       row.decision.head else row.commit
     if head == "" && T.pullState != "" then T.pullHead else head) ≠ ""

/-- A task that agrees with `T`, whose pass `HeadAt` reads and which stands at no acceptance, records a non-empty head
wherever it records one: off the owner's sign-off the head is its step's head (`passHead_at_eq`). -/
theorem headOK_of_agree {x : Stepping} {ti : Nat} {S : State} {T : Task} (h : HeadAt S T)
    (ha : x.s.attests = S.attests) (hr : x.s.rows = S.rows) (hT : Agree (x.s.tasks.getD ti default) T)
    (hna : (stepAt T T.«at»).1.phase ≠ Accepting) :
    HeadOK x ti := by
  intro hS hrec
  have hl := hT.2.2.1
  rw [passRecordCondition_agree ha hT] at hrec
  have hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Accepting := by
    rw [hT.2.1, stepAt_line hl]; exact hna
  rw [passHead_at_eq _ (Or.inl hph), stepPassHead_agree hT, hr, stepAt_line hl, hT.1, hT.2.1]
  exact h ((shape_congr hl).1 hS) hrec

/-! ### The row a report writes -/

theorem rowBefore_ne {a b : Row} (h : RowBefore a b) : ¬ (a.task = b.task ∧ a.place = b.place ∧ a.role = b.role) := by
  rintro ⟨h1, h2, h3⟩
  rcases h with h | ⟨-, h | ⟨-, h⟩⟩
  · rw [h1] at h; exact String.lt_irrefl _ h
  · rw [h2] at h; exact Int64.lt_irrefl h
  · rw [h3] at h; exact String.lt_irrefl _ h

theorem rowOf_unique : ∀ {l : List Row} {x : Row}, RowsSorted l → x ∈ l →
    rowOf l x.task x.place x.role = (x, true)
  | [], _, _, hx => absurd hx List.not_mem_nil
  | y :: ys, x, hs, hx => by
    rw [rowOf_cons]
    rcases List.mem_cons.mp hx with rfl | hx
    · simp
    · have hp := List.pairwise_cons.mp hs
      have hne := rowBefore_ne (hp.1 x hx)
      have hc : ¬ (y.task == x.task && y.place == x.place && y.role == x.role) = true := by
        intro hc'
        simp only [Bool.and_eq_true, beq_iff_eq] at hc'
        exact hne ⟨hc'.1.1, hc'.1.2, hc'.2⟩
      rw [if_neg hc]
      exact rowOf_unique hp.2 hx

/-- The row `putRow` writes is the row of its key, where the rows are sorted. -/
theorem rowAt_putRow_self {rows : List Row} (hs : RowsSorted rows) (row : Row) :
    rowAt (putRow rows row) row.task row.place row.role = row := by
  have hm : row ∈ putRow rows row := by unfold putRow; exact mem_put_self _ _ _
  unfold rowAt
  rw [rowOf_unique (rowsSorted_putRow hs row) hm]
  rfl

theorem rolePlace_at {T : Task} {role : String} (hok : (stepAt T T.«at»).2 = true)
    (hr : (stepAt T T.«at»).1.role = role) : rolePlace T role = T.«at» := by
  unfold rolePlace
  generalize stepAt T T.«at» = q at hok hr ⊢
  rcases q with ⟨step, ok⟩
  simp only at hok hr
  subst hok
  simp [hr]

/-- A task that stands at a phase of a step and has not passed runs at that step. -/
theorem standing_run {T : Task} {P : Phase} (hst : standing T = P) (hp : T.state ≠ TaskPassed)
    (h1 : P ≠ Admitted) (h2 : P ≠ Held) (h3 : P ≠ AwaitingChildren) (h4 : P ≠ Verifying) (h5 : P ≠ Done) :
    T.state = TaskRunning ∧ (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase = P := by
  unfold standing at hst
  split at hst
  · rename_i hc
    have hr : T.state = TaskRunning := by
      simp only [Bool.or_eq_true, beq_iff_eq] at hc
      rcases hc with hc | hc
      · exact hc
      · exact absurd hc hp
    generalize stepAt T T.«at» = q at hst ⊢
    rcases q with ⟨step, ok⟩
    cases ok
    · simp only [Bool.false_eq_true, ↓reduceIte] at hst
      exact absurd hst.symm h1
    · simp only [↓reduceIte] at hst
      exact ⟨hr, rfl, hst⟩
  · split at hst
    · exact absurd hst.symm h2
    · split at hst
      · exact absurd hst.symm h3
      · split at hst
        · exact absurd hst.symm h4
        · exact absurd hst.symm h5

/-! ### What rule 14c leaves of a waiting task -/

/-- Rule 14c (`attestCode`) passes a current report that is not a late review only where the step attests nothing on
the plan, or the task waits for nothing. -/
theorem code_cases {s : State} {t : Task} {row : Row} {entry : Run} {r : Report}
    (hc : AttestRules.attestCode s t row entry r true false = "") :
    ¬ (s.attests = true ∧ isStepPlace t t.«at» = true) ∨ attestedInputs s t t.«at» = [] ∨ t.wait = "" := by
  unfold AttestRules.attestCode at hc
  split at hc
  · exact absurd hc (by decide)
  split at hc
  · exact absurd hc (by decide)
  split at hc
  · rename_i h
    exact Or.inl fun h' => h ⟨rfl, h'.1, h'.2⟩
  split at hc
  · rename_i h4
    exact absurd hc h4
  split at hc
  · exact absurd hc (by decide)
  split at hc
  · exact absurd hc (by decide)
  split at hc
  · rename_i h7
    rcases h7 with ⟨h7, -⟩ | h7
    · exact Or.inr (Or.inl h7)
    · exact absurd h7 (by decide)
  split at hc
  · exact absurd hc (by decide)
  rename_i h8
  exact Or.inr (Or.inr (Classical.not_not.mp h8))

theorem attestedInputs_attests {s : State} {t : Task} {p : Int64} {id : String} (h : id ∈ attestedInputs s t p) :
    s.attests = true := by
  unfold attestedInputs at h
  split at h
  · exact absurd h List.not_mem_nil
  · rename_i h'
    simpa using h'

theorem isStepPlace_of_attests {T : Task} {p : Int64} (hS : Shape T) (hok : (stepAt T p).2 = true)
    (hatt : (stepAt T p).1.attests = true) : isStepPlace T p = true := by
  obtain ⟨k, hk, hkat⟩ := stepAt_inv hS.1 hok
  rw [isStepPlace_eq, hok]
  have hmem : (stepAt T p).1 ∈ T.line := by
    rw [hkat, Rows.stepAt_place T hk hS.1]; exact line_getD_mem hk
  simpa using hS.2.2.1 _ hmem hatt

/-- Where rule 14c let the report through, its task, waiting for its attestation, holds no fail of its own. -/
theorem no_failHeld_of_code {s S : State} {T T' : Task}
    (hcode : ¬ (s.attests = true ∧ isStepPlace T T.«at» = true) ∨ attestedInputs s T T.«at» = [] ∨ T.wait = "")
    (hS : Shape T') (ha : S.attests = s.attests) (hsh : S.tasks.map shape = s.tasks.map shape)
    (hT : shape T' = shape T) (hat : T'.«at» = T.«at») (hw : T'.wait = T.wait) :
    T'.wait = WaitAttestation → ¬ FailHeld S T' := by
  rintro hwa ⟨id, hid, -, -⟩
  have hA : attestedInputs S T' T'.«at» = attestedInputs s T T.«at» := by
    rw [hat]; exact DoneOnly.attestedInputs_shape ha hsh hT _
  rcases hcode with h | h | h
  · apply h
    obtain ⟨hok, hatt⟩ := attestedInputs_step hid
    refine ⟨ha ▸ attestedInputs_attests hid, ?_⟩
    have := isStepPlace_of_attests hS hok hatt
    rw [isStepPlace_line (shape_eq hT).2.2, hat] at this
    exact this
  · rw [hA, h] at hid
    exact List.not_mem_nil hid
  · rw [hw, h] at hwa
    exact absurd hwa (by decide)

/-! ### Rule 16's place -/

theorem returnNoPlanWords_ne (n : Int64) (issue : String) : returnNoPlanWords n issue ≠ "" := by
  unfold returnNoPlanWords
  intro h
  have := congrArg String.length h
  simp [String.length_append] at this
  exact absurd this.1.1.1.1 (by decide)

theorem returnNoStepWords_ne (n : Int64) (task issue : String) (reported : Phase) (roles : String) :
    returnNoStepWords n task issue reported roles ≠ "" := by
  unfold returnNoStepWords
  intro h
  have := congrArg String.length h
  simp [String.length_append] at this
  exact absurd this.1.1.1.1.1.1.1.1.1.1 (by decide)

theorem returnPastWords_ne (n steps : Int64) (task issue sent : String) :
    returnPastWords n task issue steps sent ≠ "" := by
  unfold returnPastWords
  intro h
  have := congrArg String.length h
  simp [String.length_append] at this
  exact absurd this.1.1.1.1.1.1.1.1.1.1 (by decide)

theorem returnNotBeforeWords_ne (n : Int64) (role task issue sent : String) :
    returnNotBeforeWords n role task issue sent ≠ "" := by
  unfold returnNotBeforeWords
  intro h
  have := congrArg String.length h
  simp [String.length_append] at this
  exact absurd this.1.1.1.1.1.1.1.1.1.1.1.1 (by decide)

theorem pure_neH {x : String} (hx : x ≠ "") : (pure x : Id String) ≠ "" := hx

/-- A place rule 16 lets a fail name is before the place of the step that failed (`ProgressReport.returnRefusal_lt`,
`ProgressReportFrame.lean`, copied: that module is not imported here). -/
theorem returnRefusal_lt (t : Task) (site : Int64) (issue : String) (rep : Phase) (n : Int64)
    (h : returnRefusal issue t site rep n = "") : n < site := by
  refine Classical.byContradiction fun hlt => ?_
  have hge : n ≥ site := Int64.not_lt.mp hlt
  unfold returnRefusal at h
  simp only [Id.run] at h
  by_cases h1 : (t.id == "") = true
  · simp only [h1, ↓reduceIte] at h
    exact returnNoPlanWords_ne _ _ h
  simp only [h1, Bool.false_eq_true, ↓reduceIte] at h
  by_cases h2 : (site == 0) = true
  · simp only [h2, ↓reduceIte] at h
    generalize (forIn t.line (([] : List String), (1 : Int64)) _ : Id (List String × Int64)) = X at h
    exact returnNoStepWords_ne n t.id issue rep _ h
  simp only [h2, Bool.false_eq_true, ↓reduceIte, hge] at h
  repeat' split at h
  all_goals first
    | with_reducible exact absurd h (pure_neH (returnPastWords_ne _ _ _ _ _))
    | with_reducible exact absurd h (pure_neH (returnNotBeforeWords_ne _ _ _ _ _))

/-- A taken report of its task's current run returns, where it names a place, to one before its task's place
(`ProgressReport.returnTo_lt`, copied). -/
theorem returnTo_lt {s : State} {r : Report} (h : Taken s r) (hC : Case.current s r = true) (hp : 0 < r.returnTo) :
    r.returnTo < (Case.task s r).«at» := by
  have hn : ¬ ReturnRefused s r := fun hr => h.2 (Or.inr (Or.inr (Or.inl hr)))
  have he : returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo = "" :=
    Classical.byContradiction fun hw => hn ⟨hp, hw⟩
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, hC, ↓reduceIte]
  rw [hsite] at he
  exact returnRefusal_lt _ _ _ _ _ he

/-! ### An approved round -/

theorem pullRound_approved {at_ : Core.Time} {row : Row} {d : ReviewDecision} {pr : Option PullRequest} {own : Bool}
    (h : (pullRound at_ row d pr own).outcome = .roundApproved) : d.state = DecisionApproved := by
  have key : ∀ x : Bool, (d.state == DecisionApproved && x) = true → d.state = DecisionApproved := fun x hx => by
    simp only [Bool.and_eq_true, beq_iff_eq] at hx
    exact hx.1
  unfold pullRound at h
  dsimp only at h
  repeat' split at h
  all_goals first
    | (cases h; done)
    | exact key _ (by assumption)

theorem bind_forIn_inv {α γ δ : Type} (P : γ → Prop) (Q : δ → Prop) (l : List α) (init : γ)
    (f : α → γ → Id (ForInStep γ)) (k : γ → Id δ) (h0 : P init) (hs : ∀ a b, P b → P (ForInStep.run (f a b)))
    (hk : ∀ p, P p → Q (Id.run (k p))) : Q (Id.run (forIn l init f >>= k)) :=
  hk _ (forIn_invariant l init f P h0 hs)

/-- A review round approves only where the row's own decision approves (`reviewRound`'s own pull request's round; a
linked one replaces it only with a round stuck or open, or returns its rejection). -/
theorem reviewRound_approved {s : State} {t : Task} {row : Row} {at_ : Core.Time}
    (h : (reviewRound s t row at_).outcome = .roundApproved) : row.decision.state = DecisionApproved := by
  revert h
  unfold reviewRound
  dsimp only
  split
  · intro h; cases h
  · split
    all_goals
      split
      · intro h; simp only [Id.run_pure] at h; exact pullRound_approved h
      · refine bind_forIn_inv (P := fun p : Option Round × Round × Nat =>
            (∀ v, p.1 = some v → v.outcome = .roundRejected) ∧
              (p.2.1.outcome = .roundApproved → row.decision.state = DecisionApproved))
          (Q := fun v : Round => v.outcome = .roundApproved → row.decision.state = DecisionApproved)
          _ _ _ _ ⟨fun v hv => (by cases hv), fun h => pullRound_approved h⟩ ?_ ?_
        · intro other b hb
          split
          · exact ⟨fun v hv => (by cases hv), hb.2⟩
          · split
            · rename_i hrej
              refine ⟨fun v hv => ?_, hb.2⟩
              cases hv
              simpa using hrej
            · split
              · rename_i hc
                refine ⟨fun v hv => (by cases hv), fun ho => ?_⟩
                exfalso
                have ho' : (pullRound at_ row other.decision (some other) false).outcome = .roundApproved := ho
                rw [ho'] at hc
                simp at hc
              · exact ⟨fun v hv => (by cases hv), hb.2⟩
        · rintro ⟨o, r, i⟩ ⟨h1, h2⟩
          cases o with
          | none => exact h2
          | some v =>
            intro hv
            rw [show (Id.run (pure v : Id Round)) = v from rfl, h1 v rfl] at hv
            cases hv


/-! ### A put of a fail keeps a waiting task's own fail -/

theorem find?_set_cases {α : Type} {p : α → Bool} {a : α} (ha : p a = true) :
    ∀ (l : List α) (i : Nat), (l.set i a).find? p = l.find? p ∨ (l.set i a).find? p = some a
  | [], _ => Or.inl rfl
  | x :: xs, 0 => Or.inr (by simp [List.find?_cons, ha])
  | x :: xs, i + 1 => by
    rw [List.set_cons_succ, List.find?_cons, List.find?_cons]
    cases hx : p x
    · exact find?_set_cases ha xs i
    · exact Or.inl rfl

theorem find?_insert_cases {α : Type} {p : α → Bool} {a : α} (ha : p a = true) (l : List α) (i : Nat) :
    (l.take i ++ a :: l.drop i).find? p = l.find? p ∨ (l.take i ++ a :: l.drop i).find? p = some a := by
  have e : l.find? p = ((l.take i).find? p).or ((l.drop i).find? p) := by
    conv => lhs; rw [← List.take_append_drop i l]
    rw [List.find?_append]
  rw [List.find?_append, List.find?_cons, ha, e]
  cases (l.take i).find? p <;> simp

theorem find?_put_cases {α : Type} [Inhabited α] {l : List α} {v : α} {cmp : α → α → Ordering} {p : α → Bool}
    (hv : p v = true) : (put l v cmp).find? p = l.find? p ∨ (put l v cmp).find? p = some v := by
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  dsimp only
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte]
    exact find?_insert_cases hv l i
  · simp only [↓reduceIte]
    exact find?_set_cases hv l i

theorem evidenceOf_put_cases {ev : List Attestation} {a : Attestation} {task att : String} {pos : Int64}
    (h : evMatchH task att pos a = true) :
    evidenceOf (putAttestation ev a) task att pos = evidenceOf ev task att pos ∨
      evidenceOf (putAttestation ev a) task att pos = (a, true) := by
  rw [putAttestation_eqH]
  split
  · exact Or.inl rfl
  · rw [evidenceOf_findH, evidenceOf_findH]
    rcases find?_put_cases (l := ev) (cmp := evKeyH) h with e | e
    · left; rw [e]
    · right; rw [e]; rfl

/-- A task keeps `WaitOK` where one attestation is put, unless the attestation is its own pass and it waits. -/
theorem waitOK_putAttestation' {s : State} {u : Task} {a : Attestation} (hW : WaitOK s u)
    (h : a.attester = u.id → u.wait ≠ WaitAttestation ∨ a.verdict ≠ VerdictPass) :
    WaitOK { s with evidence := putAttestation s.evidence a } u := by
  intro ha hS hw
  rcases hW ha hS hw with h1 | ⟨h1, id, hid, hf, hv⟩
  · exact Or.inl h1
  · refine Or.inr ⟨h1, id, hid, ?_⟩
    show (evidenceOf (putAttestation s.evidence a) id u.id u.«at»).2 = true ∧
      (evidenceOf (putAttestation s.evidence a) id u.id u.«at»).1.verdict ≠ VerdictPass
    cases hm : evMatchH id u.id u.«at» a
    · rw [evidenceOf_put_neH hm]; exact ⟨hf, hv⟩
    · rcases evidenceOf_put_cases (ev := s.evidence) hm with e | e
      · rw [e]; exact ⟨hf, hv⟩
      · have hatt : a.attester = u.id := by simp [evMatchH] at hm; exact hm.1.2
        rcases h hatt with h3 | h3
        · exact absurd hw h3
        · rw [e]; exact ⟨rfl, h3⟩

theorem HK.put' {x : Stepping} {a : Attestation} (h : HK x)
    (hw : ∀ u ∈ x.s.tasks, a.attester = u.id → u.wait ≠ WaitAttestation ∨ a.verdict ≠ VerdictPass) :
    HK { x with s.evidence := putAttestation x.s.evidence a } :=
  ⟨h.1, ⟨h.2.1.1, h.2.1.2.1, fun u hu => waitOK_putAttestation' (h.2.1.2.2 u hu) (hw u hu)⟩, h.2.2⟩

/-! ### The tasks a report's taking leaves -/

/-- `x`'s tasks agree with `y`'s on their shapes and on what a pass reads of each. -/
def SameTasks (x y : List Task) : Prop :=
  x.map shape = y.map shape ∧ ∀ i, Agree (x.getD i default) (y.getD i default)

theorem SameTasks.refl (l : List Task) : SameTasks l l := ⟨rfl, fun _ => Agree.refl _⟩

theorem SameTasks.length {x y : List Task} (h : SameTasks x y) : x.length = y.length := by
  have := congrArg List.length h.1
  simpa using this

theorem sameTasks_put (l : List Task) (i : Nat) (T : Task) (hsh : shape T = shape (l.getD i default))
    (hag : Agree T (l.getD i default)) : SameTasks (putTask l i T) l := by
  refine ⟨shapes_set hsh, fun j => ?_⟩
  by_cases hij : i = j
  · subst hij
    by_cases hi : i < l.length
    · rw [getD_put_self hi]; exact hag
    · rw [getD_put_out hi, getD_default_of_le (by omega)]; exact Agree.refl _
  · rw [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
    exact Agree.refl _

theorem keepEvidence_facts (x : Stepping) (kept : List Attestation) :
    (_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks = x.s.tasks ∧ (_root_.ProgressLine.Workflow.keepEvidence x kept).s.rows = x.s.rows ∧
      (_root_.ProgressLine.Workflow.keepEvidence x kept).s.attests = x.s.attests := by
  unfold _root_.ProgressLine.Workflow.keepEvidence
  show (fun y : Stepping => y.s.tasks = x.s.tasks ∧ y.s.rows = x.s.rows ∧ y.s.attests = x.s.attests)
    (Id.run (forIn (m := Id) kept x _))
  refine forIn_inv (fun y : Stepping => y.s.tasks = x.s.tasks ∧ y.s.rows = x.s.rows ∧ y.s.attests = x.s.attests)
    ⟨rfl, rfl, rfl⟩ ?_
  intro a _ y hy
  exact hy

theorem joinedOf_more (u : Task) (r : Report) :
    (joinedOf u r).id = u.id ∧ (joinedOf u r).line = u.line ∧ (joinedOf u r).pullState = u.pullState ∧
      (joinedOf u r).pullHead = u.pullHead := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => t.id = u.id ∧ t.line = u.line ∧ t.pullState = u.pullState ∧
    t.pullHead = u.pullHead) ⟨rfl, rfl, rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem keepAttestations_facts (x : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    SameTasks (Workflow.keepAttestations x ti r kept).s.tasks x.s.tasks ∧
      (Workflow.keepAttestations x ti r kept).s.rows = x.s.rows ∧
      (Workflow.keepAttestations x ti r kept).s.attests = x.s.attests := by
  obtain ⟨e1, e2, e3⟩ := keepEvidence_facts x kept
  rw [keepAttestations_eq]
  split
  · rw [e1, e2, e3]; exact ⟨SameTasks.refl _, rfl, rfl⟩
  · refine ⟨?_, e2, e3⟩
    show SameTasks (putTask (_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks ti
      (joinedOf ((_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks.getD ti default) r)) x.s.tasks
    rw [e1]
    obtain ⟨j1, j2, j3, j4, j5⟩ := joinedOf_fields (x.s.tasks.getD ti default) r
    obtain ⟨k1, k2, k3, k4⟩ := joinedOf_more (x.s.tasks.getD ti default) r
    exact sameTasks_put _ _ _ j1 ⟨k1, j2, k2, j5, k3, k4, j4⟩

theorem keep_facts_of {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} {L : List Task}
    {R : List Row} {a : Bool} (h1 : x.s.tasks = L) (h2 : x.s.rows = R) (h3 : x.s.attests = a) :
    SameTasks (Workflow.keepAttestations x ti r kept).s.tasks L ∧
      (Workflow.keepAttestations x ti r kept).s.rows = R ∧ (Workflow.keepAttestations x ti r kept).s.attests = a := by
  obtain ⟨k1, k2, k3⟩ := keepAttestations_facts x ti r kept
  subst h1 h2 h3
  exact ⟨k1, k2, k3⟩

/-- What rule 17's taking leaves of the input: its tasks as `SameTasks` reads them, its row written, its plan. -/
theorem takenSt_facts (s : State) (t : Core.Time) (r : Report) :
    SameTasks (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks s.tasks ∧
      (_root_.ProgressLine.Workflow.takenSt s t r).s.rows = putRow s.rows (completedRow s t r) ∧
      (_root_.ProgressLine.Workflow.takenSt s t r).s.attests = s.attests := by
  unfold _root_.ProgressLine.Workflow.takenSt
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact keep_facts_of (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl)
  · rw [closeOwed_eq]
    exact ⟨SameTasks.refl _, rfl, rfl⟩

theorem completedRow_fields (s : State) (t : Core.Time) (r : Report) :
    (completedRow s t r).task = (Case.row s r).task ∧ (completedRow s t r).place = (Case.row s r).place ∧
      (completedRow s t r).role = (Case.row s r).role ∧ (completedRow s t r).commit = r.commit ∧
      (completedRow s t r).decision.state = (Case.row s r).decision.state ∧
      (completedRow s t r).decision.head = (Case.row s r).decision.head := by
  unfold completedRow ratedRow
  dsimp only
  split <;> (try split) <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem reviewedHead_fields (s : State) (row : Row) (entry : Run) (r : Report) :
    (reviewedHead s row entry r).task = row.task ∧ (reviewedHead s row entry r).place = row.place ∧
      (reviewedHead s row entry r).role = row.role ∧ (reviewedHead s row entry r).commit = row.commit ∧
      (reviewedHead s row entry r).decision = row.decision := by
  unfold reviewedHead
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-! ### The head of a taken report

The headless case is outside `NoHeadlessPass`; its stall is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/

/-- The phase and verdict at which a taken report's pass would move. -/
abbrev PassCond (s : State) (r : Report) : Bool :=
  Case.stands s r == Planning || Case.stands s r == Implementing ||
    (Case.stands s r == Testing || Case.stands s r == StepPhase) && r.verdict == VerdictPass ||
    Case.stands s r == Reviewing && ({ Case.row s r with commit := r.commit } : Row).decision.state == DecisionApproved

/-- A taken report records a non-empty head where its pass records one, when it is not the headless pass named by
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem headAt_report {s S : State} {t : Core.Time} {r : Report} (hT : Taken s r) (hR : ReportOfStep s r)
    (hc : Case.current s r = true) (ha : S.attests = s.attests)
    (hcond : PassCond s r = true ∨ Case.stands s r = Retro)
    (hrows : (completedRow s t r).task = (Case.task s r).id → (completedRow s t r).place = (Case.task s r).«at» →
      (completedRow s t r).role = r.role →
      (rowAt S.rows (Case.task s r).id (Case.task s r).«at» r.role).commit = r.commit ∧
      (rowAt S.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.state = (Case.row s r).decision.state ∧
      (rowAt S.rows (Case.task s r).id (Case.task s r).«at» r.role).decision.head = (Case.row s r).decision.head)
    (hQ : NoHeadlessPass s r) :
    HeadAt S (Case.task s r) := by
  intro hS hrec
  have hrec' : (s.attests && isStepPlace (Case.task s r) (Case.task s r).«at» &&
      (Case.task s r).wait != WaitAttestation &&
      ((Case.task s r).«at» == lastImplementation (Case.task s r) ||
        !isStepPlace (Case.task s r) ((Case.task s r).«at» + 1))) = true := by
    rw [← passRecordCondition_agree ha (Agree.refl _)]; exact hrec
  have hisp : isStepPlace (Case.task s r) (Case.task s r).«at» = true := by
    have hparts := hrec'
    simp only [Bool.and_eq_true] at hparts
    exact hparts.1.1.2
  have hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := by
    rw [isStepPlace_eq] at hisp; simp only [Bool.and_eq_true] at hisp; exact hisp.1
  have hpl : stepPlaced (stepAt (Case.task s r) (Case.task s r).«at»).1 = true := by
    have hisp' := hrec'
    simp only [Bool.and_eq_true] at hisp'
    have hp := hisp'.1.1.2
    rw [isStepPlace_eq] at hp; simp only [Bool.and_eq_true] at hp; exact hp.2
  have hpass : (Case.task s r).state ≠ TaskPassed := hT.1.1.1.2.2.2
  have hcond' : PassCond s r = true := by
    rcases hcond with h | h
    · exact h
    · exfalso
      obtain ⟨-, -, hph⟩ := standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)
      unfold stepPlaced at hpl
      rw [hph] at hpl
      exact absurd hpl (by decide)
  obtain ⟨hrun, -, -⟩ : (Case.task s r).state = TaskRunning ∧ True ∧ True := by
    have h := hcond'
    simp only [PassCond, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
    rcases h with ((h | h) | ⟨h | h, -⟩) | ⟨h, -⟩ <;>
      exact ⟨(standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).1, trivial, trivial⟩
  have hrep : reportedPhase s r (standing (Case.task s r)) = standing (Case.task s r) := by
    have h := hc
    simp only [Case.current, Bool.and_eq_true, beq_iff_eq] at h
    exact h.1
  have hrole : (stepAt (Case.task s r) (Case.task s r).«at»).1.role = r.role := hR hrun hok hrep
  have hplace : Case.place s r = (Case.task s r).«at» := rolePlace_at hok hrole
  have hat0 : ((Case.task s r).«at» == 0) = false := by
    obtain ⟨k, hk, he⟩ := stepAt_inv hS.1 hok
    rw [he]
    simp only [beq_eq_false_iff_ne, ne_eq]
    intro h0
    have h1 := congrArg Int64.toInt h0
    rw [Rows.ofNat_toInt (by have := hS.1; omega)] at h1
    simp only [Int64.toInt_zero] at h1
    omega
  have hrowE : Case.row s r = rowAt s.rows (Case.task s r).id (Case.task s r).«at» r.role := by
    show (if (Case.place s r == 0 && (Case.entryOf s r).2) = true then _ else _) = _
    rw [hplace, hat0]
    rfl
  obtain ⟨k1, k2, k3⟩ := rowAt_key s.rows (Case.task s r).id (Case.task s r).«at» r.role
  obtain ⟨c1, c2, c3, -, -, -⟩ := completedRow_fields s t r
  obtain ⟨g1, g2, g3⟩ := hrows (by rw [c1, hrowE, k1]) (by rw [c2, hrowE, k2]) (by rw [c3, hrowE, k3])
  rw [hrole, stepPassHead_rows (b := { Case.row s r with commit := r.commit }) g1 g2 g3]
  intro he
  apply hQ
  refine ⟨hT, hc, ?_⟩
  dsimp only at he ⊢
  rw [hrec', he]
  simpa [PassCond] using hcond'

/-- Rule 14c passed a current report that is not a late review. -/
theorem code_of_taken {s : State} {r : Report} (hT : Taken s r) (hc : Case.current s r = true)
    (hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r = false) :
    AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r true false = "" := by
  have h0 : ¬ AttestationRefused s r := fun h => hT.2 (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h)))))
  have h1 : AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) = "" := Classical.byContradiction h0
  have hlate : Case.late s r = false := by
    show (Case.current s r && lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r) = false
    rw [hc, hl]; rfl
  rw [hc, hlate] at h1
  exact h1

/-- The move a taken report makes is `MoveOK` when the report is not the headless pass named by
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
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
        (Case.row s r).decision.head)
    (hQ : NoHeadlessPass s r) :
    MoveOK X (Case.index s r) := by
  have hag := hsame.2 (Case.index s r)
  have hpass : (Case.task s r).state ≠ TaskPassed := hT.1.1.1.2.2.2
  have hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := by
    rcases hcond with h | h
    · simp only [PassCond, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
      rcases h with ((h | h) | ⟨h | h, -⟩) | ⟨h, -⟩ <;>
        exact (standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).2.1
    · exact (standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).2.1
  have hokX : (stepAt (X.s.tasks.getD (Case.index s r) default)
      (X.s.tasks.getD (Case.index s r) default).«at»).2 = true := by
    rw [hag.2.1]
    unfold stepAt
    rw [hag.2.2.1]
    exact hok
  have hrun : (Case.task s r).state = TaskRunning := by
    rcases hcond with h | h
    · simp only [PassCond, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
      rcases h with ((h | h) | ⟨h | h, -⟩) | ⟨h, -⟩ <;>
        exact (standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).1
    · exact (standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).1
  have hna : (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Accepting := by
    rcases hcond with h | h
    · simp only [PassCond, Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] at h
      rcases h with ((h | h) | ⟨h | h, -⟩) | ⟨h, -⟩ <;>
        rw [(standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).2.2] <;> decide
    · rw [(standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).2.2]; decide
  refine ⟨headOK_of_agree (headAt_report hT hR hc ha hcond hrows hQ) rfl rfl hag hna, fun _ hS hw => ?_, hokX,
    notCarried_running (hag.2.2.2.2.2.2.trans hrun)⟩
  right
  exact no_failHeld_of_code (code_cases (code_of_taken hT hc hl)) hS ha hsame.1 (getD_shape' hsame.1 _) hag.2.1
    hag.2.2.2.1 hw

/-! ### The functions of a taken report -/

theorem KpE.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KpE a x) : KpE a (Workflow.tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' kp_step

theorem KpE.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KpE a x) :
    KpE a (Workflow.mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' kp_step

theorem HK.rejectedAttestation {x : Stepping} {t : Task} {row : Row} (h : HK x) :
    HK (Workflow.rejectedAttestation x t row).2 := by
  unfold Workflow.rejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact h
  split
  · exact h
  split
  · exact h
  split
  · refine bind_forIn_opt (c := (false, x)) (init := (none, ())) (Q := fun d : Bool × Stepping => HK d.2)
      _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp] <;> exact h
  repeat' split
  all_goals first
    | exact h
    | exact HK.put' h (fun _ _ _ => Or.inr (show (VerdictFail : String) ≠ VerdictPass by decide))

theorem bind_forIn_optR {α γ δ : Type} {c : Bool × Stepping} {Q : δ → Prop} {R : γ → Prop}
    (l : List α) (init : Option (Bool × Stepping) × γ)
    (f : α → Option (Bool × Stepping) × γ → Id (ForInStep (Option (Bool × Stepping) × γ)))
    (k : Option (Bool × Stepping) × γ → Id δ)
    (h0 : (init.1 = none ∨ init.1 = some c) ∧ R init.2)
    (hs : ∀ a b, (b.1 = none ∨ b.1 = some c) ∧ R b.2 →
      ((ForInStep.run (f a b)).1 = none ∨ (ForInStep.run (f a b)).1 = some c) ∧ R (ForInStep.run (f a b)).2)
    (hk : ∀ p : Option (Bool × Stepping) × γ, (p.1 = none ∨ p.1 = some c) ∧ R p.2 → Q (k p)) :
    Q (Id.run (forIn l init f >>= k)) :=
  hk _ (forIn_invariant l init f (fun p => (p.1 = none ∨ p.1 = some c) ∧ R p.2) h0 hs)

theorem HK.approveAttestation {x : Stepping} {t : Task} {row : Row} (h : HK x) (ht : t ∈ x.s.tasks) :
    HK (Workflow.approveAttestation x t row).2 := by
  unfold Workflow.approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact h
  split
  · exact h
  · rename_i h1 h2
    have hw : t.wait = "" := by
      simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h2
      exact h2.2
    have hput : ∀ a : Attestation, a.attester = t.id → ∀ u ∈ x.s.tasks, a.attester = u.id →
        u.wait ≠ WaitAttestation ∨ a.verdict ≠ VerdictPass := fun a ha u hu hid => by
      left
      rw [C5Frames.eq_of_ids_nodup h.1 hu ht (hid.symm.trans ha), hw]
      decide
    have hloop : ∀ l : List Attestation, (∀ a ∈ l, a.attester = t.id) →
        HK (Id.run (forIn l x fun a st' => pure (ForInStep.yield
          { st' with s.evidence := putAttestation st'.s.evidence a }))) := by
      intro l hl
      refine (forIn_invariant_mem l x _ (fun st' : Stepping => HK st' ∧ st'.s.tasks = x.s.tasks) ⟨h, rfl⟩ ?_).1
      rintro a ha st' ⟨hs, hst⟩
      exact ⟨HK.put' hs (fun u hu => hput a (hl a ha) u (hst ▸ hu)), hst⟩
    refine bind_forIn_optR (c := (false, x)) (init := (none, []))
      (R := fun l : List Attestation => ∀ a ∈ l, a.attester = t.id) (Q := fun d : Bool × Stepping => HK d.2)
      _ _ _ ⟨Or.inl rfl, by simp⟩ ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first
        | exact ⟨Or.inr rfl, hb.2⟩
        | exact ⟨Or.inl rfl, hb.2⟩
        | (refine ⟨Or.inl rfl, fun a ha => ?_⟩
           rcases List.mem_append.mp ha with ha | ha
           · exact hb.2 a ha
           · rw [List.mem_singleton.mp ha])
    · rintro p ⟨hp | hp, hR⟩
      · simp only [hp]
        exact hloop _ hR
      · simp only [hp]
        exact h

theorem approve_wait {x : Stepping} {t : Task} {row : Row} (h : (Workflow.approveAttestation x t row).1 = true)
    (hin : attestedInputs x.s t t.«at» ≠ []) : t.wait = "" := by
  revert h
  unfold Workflow.approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · rename_i h1
    exact absurd (by simpa using h1) hin
  split
  · intro h; cases h
  · rename_i _ h2
    intro _
    simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h2
    exact h2.2

/-- A review round's settle (`settleRound`) of a task at a step: its writers of evidence keep the anchor, and its move
on is `MoveOK` where its approval is (`hhead`). -/
theorem HK.settleRound {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time} {c : Handoff}
    {n : Notice} {w : StepRecord} (h : HK x) (hti : ti < x.s.tasks.length)
    (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hhead : (reviewRound x.s (x.s.tasks.getD ti default) row at').outcome = .roundApproved → HeadOK x ti)
    (hnd : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    HK (Workflow.settleRound x ti row before at' c n w) := by
  have hT : x.s.tasks.getD ti default ∈ x.s.tasks := Rows.getD_mem hti
  have hxK := h.kpe
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr at hhead
  have hR := HK.rejectedAttestation (t := x.s.tasks.getD ti default) (row := row) h
  obtain ⟨⟨-, heR⟩, -, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  have hA := HK.approveAttestation (t := x.s.tasks.getD ti default) (row := row) h hT
  obtain ⟨⟨-, heA⟩, -, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have hAw := fun (h' : (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).1 = true) hin =>
    approve_wait (x := x) (t := x.s.tasks.getD ti default) (row := row) h' hin
  generalize Workflow.rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR heR ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = P at hA heA hAw ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      exact (KpE.openRound (KpE.tellRejection hR.kpe)).hk
    · rw [ite_eq_right c2]
      have hRt : R.2.s.tasks = x.s.tasks := by rw [heR]
      exact (KpE.returnWork hR.kpe (by rw [hRt]; exact hti) (fun h0 => absurd h0 (by decide))
        (by rw [hRt]; exact fun hu => ne_zero_of_stepOk hok hu.2.2) (by rw [hRt]; exact hnd)).hk
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]
        exact (KpE.openRound hA.kpe).hk
      · rw [ite_eq_right c4]
        have hp1 : P.1 = true := by simpa using c4
        have hPt : P.2.s.tasks = x.s.tasks := by rw [heA]
        have hh := hhead (by simpa using c3)
        refine (KpE.moveOn hA.kpe ⟨?_, fun _ _ hw => ?_, by rw [hPt]; exact hok, by rw [hPt]; exact hnd⟩).hk
        · intro hS hrec
          have e : P.2.s = { x.s with evidence := P.2.s.evidence } := heA
          rw [e] at hS hrec ⊢
          exact hh hS hrec
        · right
          rw [hPt] at hw ⊢
          by_cases hin : attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» = []
          · rintro ⟨id, hid, -⟩
            have hA' : attestedInputs P.2.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» =
                attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» := by
              rw [heA]; rfl
            rw [hA', hin] at hid
            exact List.not_mem_nil hid
          · rw [hAw hp1 hin] at hw
            exact absurd hw (by decide)
    · rw [ite_eq_right c3]
      refine KpE.hk (a := x) ?_
      repeat' first
        | exact KpE.openRound (KpE.tellStuckMergeState hxK)
        | exact KpE.openRound (KpE.stuckRound hxK)
        | exact KpE.openRound hxK
        | kp_step

/-! ## The report event -/

theorem KpE.readStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KpE a x) :
    KpE a (_root_.ProgressLine.Workflow.readStep s t r x) := by
  unfold _root_.ProgressLine.Workflow.readStep
  split
  · exact KpE.emit h
  · exact h

theorem KpE.rateStep {a x : Stepping} {s : State} {t : Core.Time} {r : Report} (h : KpE a x) :
    KpE a (_root_.ProgressLine.Workflow.rateStep s t r x) := by
  unfold _root_.ProgressLine.Workflow.rateStep
  split
  · exact KpE.emit h
  · exact h

/-- A taken report's task stands in the state. -/
theorem taken_index {s : State} {r : Report} (hT : Taken s r) : Case.index s r < s.tasks.length :=
  (taskIndex_found_proof (OfTask.bools hT.1.1.1).2.1).1

theorem rowAt_put_key {R : List Row} {C : Row} (hs : RowsSorted R) {id : String} {p : Int64} {role : String}
    (h1 : C.task = id) (h2 : C.place = p) (h3 : C.role = role) : rowAt (putRow R C) id p role = C := by
  subst h1 h2 h3
  exact rowAt_putRow_self hs C

/-- The rows `R` hold, at the key of the row rule 17 writes, that row's commit and decision. -/
def RowsTaken (s : State) (t : Core.Time) (r : Report) (R : List Row) : Prop :=
  (completedRow s t r).task = (Case.task s r).id → (completedRow s t r).place = (Case.task s r).«at» →
    (completedRow s t r).role = r.role →
    (rowAt R (Case.task s r).id (Case.task s r).«at» r.role).commit = r.commit ∧
    (rowAt R (Case.task s r).id (Case.task s r).«at» r.role).decision.state = (Case.row s r).decision.state ∧
    (rowAt R (Case.task s r).id (Case.task s r).«at» r.role).decision.head = (Case.row s r).decision.head

theorem rowsTaken_put (s : State) (t : Core.Time) (r : Report) (hs : RowsSorted s.rows) :
    RowsTaken s t r (putRow s.rows (completedRow s t r)) := by
  intro h1 h2 h3
  rw [rowAt_put_key hs h1 h2 h3]
  obtain ⟨-, -, -, c4, c5, c6⟩ := completedRow_fields s t r
  exact ⟨c4, c5, c6⟩

theorem rowsTaken_step (s : State) (t : Core.Time) (r : Report) (hs : RowsSorted s.rows) :
    RowsTaken s t r (putRow (putRow s.rows (completedRow s t r))
      (reviewedHead s (completedRow s t r) (Case.entry s r) r)) := by
  intro h1 h2 h3
  obtain ⟨d1, d2, d3, d4, d5⟩ := reviewedHead_fields s (completedRow s t r) (Case.entry s r) r
  rw [rowAt_put_key (rowsSorted_putRow hs _) (d1.trans h1) (d2.trans h2) (d3.trans h3), d4, d5]
  obtain ⟨-, -, -, c4, c5, c6⟩ := completedRow_fields s t r
  exact ⟨c4, c5, c6⟩

/-- A taken report's stepping is an anchor except for the headless pass named `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem HK.afterTaken {s : State} {t : Core.Time} {r : Report} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (hT : Taken s r) (hR : ReportOfStep s r) (hQ : NoHeadlessPass s r) :
    HK (_root_.ProgressLine.Workflow.afterTaken s t r) := by
  have hti := taken_index hT
  have h0 := HK.takenSt (t := t) hN hK hS hti
  have hpass : (Case.task s r).state ≠ TaskPassed := hT.1.1.1.2.2.2
  have hx := h0.kpe
  obtain ⟨hsame, hrw, hatt⟩ := takenSt_facts s t r
  have hrT : RowsTaken s t r (_root_.ProgressLine.Workflow.takenSt s t r).s.rows := by rw [hrw]; exact rowsTaken_put s t r hK.1
  have hti' : Case.index s r < (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.length := by rw [hsame.length]; exact hti
  cases hc : Case.current s r with
  | false =>
    rw [afterTaken_left hc]
    dsimp only
    have hm : KpE (_root_.ProgressLine.Workflow.takenSt s t r)
        (if (r.role == Merger && Case.stands s r == Verifying && s.mergerOwed) = true then
          mergerCompleted { _root_.ProgressLine.Workflow.takenSt s t r with s.mergerOwed := false } r (Case.entry s r)
        else _root_.ProgressLine.Workflow.takenSt s t r) :=
      kp_ite (KpE.mergerCompleted (KpE.mk hx rfl rfl rfl rfl)) hx
    exact (kp_ite (KpE.emit hm) hm).hk
  | true =>
  cases hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r with
  | true =>
    rw [afterTaken_late hc hl]
    dsimp only
    have hm := KpE.tellLateReview (ti := Case.index s r) (entry := (reportedRun s r).1.entry) (c := carried s t r)
      (row := completedRow s t r) hx
    exact (kp_ite (KpE.emit hm) hm).hk
  | false =>
  have hmo : PassCond s r = true ∨ Case.stands s r = Retro → MoveOK (_root_.ProgressLine.Workflow.takenSt s t r) (Case.index s r) :=
    fun hcond => moveOK_report hT hR hc hl hsame hatt hcond hrT hQ
  by_cases hp : (Case.stands s r == Planning || Case.stands s r == Retro) = true
  · rw [afterTaken_planning hc hl hp]
    have hcond : PassCond s r = true ∨ Case.stands s r = Retro := by
      simp only [Bool.or_eq_true, beq_iff_eq] at hp
      rcases hp with h | h
      · left; simp [PassCond, h]
      · right; exact h
    exact (KpE.readStep (KpE.rateStep (KpE.moveOn hx (hmo hcond)))).hk
  have hp' := Bool.eq_false_iff.mpr hp
  by_cases hi : (Case.stands s r == Implementing) = true
  · rw [afterTaken_implementing hc hl hp' hi]
    have hcond : PassCond s r = true ∨ Case.stands s r = Retro := by
      left
      simp only [beq_iff_eq] at hi
      simp [PassCond, hi]
    exact (KpE.readStep (KpE.rateStep (kp_ite (KpE.tellPullRequestAtAnotherHead hx)
      (kp_ite (KpE.moveOn hx (hmo hcond)) hx)))).hk
  have hi' := Bool.eq_false_iff.mpr hi
  by_cases ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = true
  · rw [afterTaken_testing hc hl hp' hi' ht]
    have hsT : (_root_.ProgressLine.Workflow.stepTaken s t r).s.tasks = (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks ∧
        (_root_.ProgressLine.Workflow.stepTaken s t r).s.attests = (_root_.ProgressLine.Workflow.takenSt s t r).s.attests ∧
        RowsTaken s t r (_root_.ProgressLine.Workflow.stepTaken s t r).s.rows := by
      unfold _root_.ProgressLine.Workflow.stepTaken
      dsimp only
      split
      · refine ⟨rfl, rfl, ?_⟩
        show RowsTaken s t r (putRow (_root_.ProgressLine.Workflow.takenSt s t r).s.rows _)
        rw [hrw]
        exact rowsTaken_step s t r hK.1
      · exact ⟨rfl, rfl, hrT⟩
    have hxs : KpE (_root_.ProgressLine.Workflow.takenSt s t r) (_root_.ProgressLine.Workflow.stepTaken s t r) := by
      unfold _root_.ProgressLine.Workflow.stepTaken
      dsimp only
      split
      · exact KpE.putRow hx rfl rfl rfl rfl
      · exact hx
    obtain ⟨e1, e2, e3⟩ := hsT
    have hsame' : SameTasks (_root_.ProgressLine.Workflow.stepTaken s t r).s.tasks s.tasks := by rw [e1]; exact hsame
    refine KpE.hk (a := _root_.ProgressLine.Workflow.takenSt s t r) (KpE.readStep (KpE.rateStep ?_))
    by_cases hv : (r.verdict == VerdictPass) = true
    · rw [ite_eq_left hv]
      have hcond : PassCond s r = true ∨ Case.stands s r = Retro := by
        left
        simp only [Bool.or_eq_true, beq_iff_eq] at ht hv
        rcases ht with h | h <;> simp [PassCond, h, hv]
      exact KpE.moveOn hxs (moveOK_report hT hR hc hl hsame' (e2.trans hatt) hcond e3 hQ)
    rw [ite_eq_right hv]
    by_cases hf : (r.verdict == VerdictFail) = true
    · rw [ite_eq_left hf]
      have hag := hsame'.2 (Case.index s r)
      have hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := by
        simp only [Bool.or_eq_true, beq_iff_eq] at ht
        rcases ht with h | h <;>
          exact (standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).2.1
      have hrun : (Case.task s r).state = TaskRunning := by
        simp only [Bool.or_eq_true, beq_iff_eq] at ht
        rcases ht with h | h <;>
          exact (standing_run h hpass (by decide) (by decide) (by decide) (by decide) (by decide)).1
      refine KpE.returnWork hxs (by rw [e1]; exact hti') (fun hpos => ?_)
        (fun hu => ne_zero_of_stepOk hok (hag.2.1.symm.trans hu.2.2))
        (notCarried_running (by
          have hst := hag.2.2.2.2.2.2
          first | exact hst.trans hrun | exact hst.symm.trans hrun))
      rw [hag.2.1]
      exact Int64.lt_iff_toInt_lt.mp (returnTo_lt hT hc hpos)
    · rw [ite_eq_right hf]
      exact hxs
  have ht' := Bool.eq_false_iff.mpr ht
  by_cases hv : (Case.stands s r == Reviewing) = true
  · rw [afterTaken_reviewing hc hl hp' hi' ht' hv]
    have hokT : (stepAt ((_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.getD (Case.index s r) default)
        ((_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.getD (Case.index s r) default).«at»).2 = true := by
      simp only [beq_iff_eq] at hv
      exact stepOk_of_agree (hsame.2 (Case.index s r))
        (standing_run hv hpass (by decide) (by decide) (by decide) (by decide) (by decide)).2.1
    have hndT : ¬ CarriedDone ((_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.getD (Case.index s r) default) := by
      simp only [beq_iff_eq] at hv
      exact notCarried_running ((hsame.2 (Case.index s r)).2.2.2.2.2.2.trans
        (standing_run hv hpass (by decide) (by decide) (by decide) (by decide) (by decide)).1)
    refine (KpE.readStep (KpE.rateStep (HK.settleRound h0 hti' hokT (fun happ => ?_) hndT).kpe)).hk
    have hd := reviewRound_approved happ
    obtain ⟨-, -, -, -, c5, -⟩ := completedRow_fields s t r
    rw [c5] at hd
    have hcond : PassCond s r = true ∨ Case.stands s r = Retro := by
      left
      simp only [beq_iff_eq] at hv
      simp [PassCond, hv, hd]
    exact (moveOK_report hT hR hc hl hsame hatt hcond hrT hQ).1
  · rw [afterTaken_other hc hl hp' hi' ht' (Bool.eq_false_iff.mpr hv)]
    exact (KpE.readStep (KpE.rateStep hx)).hk

theorem kept_refuse {a X : Stepping} {status : Int64} {code w : String} (h : KpE a X) :
    HeadsKept (refuse X status code w).1 ∧ StartsKept (refuse X status code w).1 :=
  (KpE.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h).both

theorem kept_refuseSpent {a X : Stepping} {r : Report} {code w : String} (h : KpE a X) :
    HeadsKept (refuseSpent X r code w).1 ∧ StartsKept (refuseSpent X r code w).1 :=
  kept_refuse (KpE.spend h)

/-- **A report keeps the invariant and its sibling**, where its task has distinct ids, the report is of its task's
step, and `NoHeadlessPass` holds. The excluded headless pass is `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem heads_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (hR : ReportOfStep s r) (hQ : NoHeadlessPass s r) :
    HeadsKept (report s t r).1 ∧ StartsKept (report s t r).1 := by
  have ha := KpE.refl { s, effects := [], «at» := t } hN hK hS
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact kept_refuse ha
  · rw [report_appliedSame h]; exact ⟨hK, hS⟩
  · rw [report_changedRetry h]; exact kept_refuse ha
  · rw [report_writeFailed h]; exact kept_refuse ha
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]; exact ⟨hK, hS⟩
    · rw [h1]; exact kept_refuse ha
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]; exact kept_refuseSpent ha
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]; exact kept_refuseSpent ha
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]; exact kept_refuse ha
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]; exact kept_refuse ha
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact kept_refuse (kp_ite (kp_ite (KpE.emit ha) (KpE.owe ha)) ha)
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact kept_refuseSpent ha
    · rw [hw]; exact kept_refuse ha
  · rw [report_afterTaken h]
    exact (KpE.settleAttestations (HK.afterTaken hN hK hS h hR hQ).kpe).both

/-! ## The other events -/

/-- A task that stands at a phase of a step stands at a step of that phase. -/
theorem standing_ok {T : Task} {P : Phase} (hst : standing T = P) (h1 : P ≠ Admitted) (h2 : P ≠ Held)
    (h3 : P ≠ AwaitingChildren) (h4 : P ≠ Verifying) (h5 : P ≠ Done) :
    (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase = P := by
  unfold standing at hst
  split at hst
  · generalize stepAt T T.«at» = q at hst ⊢
    rcases q with ⟨step, ok⟩
    cases ok
    · simp only [Bool.false_eq_true, ↓reduceIte] at hst
      exact absurd hst.symm h1
    · simp only [↓reduceIte] at hst
      exact ⟨rfl, hst⟩
  · split at hst
    · exact absurd hst.symm h2
    · split at hst
      · exact absurd hst.symm h3
      · split at hst
        · exact absurd hst.symm h4
        · exact absurd hst.symm h5

/-- The step a place of a line of fewer than `2 ^ 62` steps answers is a step of the line. -/
theorem stepAt_mem {T : Task} (hN : T.line.length < 2 ^ 62) {p : Int64} (h : (stepAt T p).2 = true) :
    (stepAt T p).1 ∈ T.line := by
  obtain ⟨k, hk, rfl⟩ := stepAt_inv hN h
  rw [Rows.stepAt_place T hk hN]
  exact line_getD_mem hk

/-- **The pull request event's input contract the walk reads.** An own pull request event whose pull request lets an
implementation move (`appliesImplementation`) moves on the task it names where that task stands at its implementation
and its implementer's row holds the pull request's head (`pullRequestEvent`, `Step.lean`); the pass records that row's
commit. The contract: such a pull request names a head, and the step of the implementation the task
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

theorem stepPassHead_commit {T : Task} {row : Row} (hph : (stepAt T T.«at»).1.phase ≠ Reviewing)
    (hc : row.commit ≠ "") :
    (let head := if (stepAt T T.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved then
       row.decision.head else row.commit
     if head == "" && T.pullState != "" then T.pullHead else head) ≠ "" := by
  have e1 : ((stepAt T T.«at»).1.phase == Reviewing && row.decision.state == DecisionApproved) = false := by
    simp [hph]
  have e2 : (row.commit == "") = false := by simp [hc]
  simp only [e1, Bool.false_eq_true, ↓reduceIte, e2, Bool.false_and]
  exact hc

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
    MoveOK X (taskIndex s.tasks p.task).fst := by
  have hown' : p.own = true := by simpa using hown
  have hlet' : appliesImplementation p.pullRequest = true := by
    simp only [Bool.and_eq_true] at hlet
    exact hlet.2
  obtain ⟨hhead, himpl⟩ := hP hown' hlet'
  have hst' : standing (s.tasks.getD (taskIndex s.tasks p.task).fst default) = Implementing := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hst
    exact hst.2
  obtain ⟨hok, hph⟩ := standing_ok hst' (by decide) (by decide) (by decide) (by decide) (by decide)
  have hcm' := beq_iff_eq.mp hcm
  unfold MoveOK HeadOK
  rw [ht, hr, ha]
  generalize s.tasks.getD (taskIndex s.tasks p.task).fst default = T at hok hph hcm' himpl hst' ⊢
  refine ⟨fun hS _ => ?_, fun _ hS _ => Or.inl ?_, hok, notCarried_of_standing hst' (by decide) (by decide)⟩
  · have hmem := stepAt_mem hS.1 hok
    have hrole : (stepAt T T.«at»).1.role = Implementer := (hS.2.2.2.2.2 _ hmem).1 hph
    rw [passHead_at_eq _ (Or.inl (by rw [hph]; decide)), hrole]
    rw [rolePlace_at hok hrole] at hcm'
    exact stepPassHead_commit (by rw [hph]; decide) (by rw [hcm']; exact hhead)
  · unfold implements
    exact List.any_eq_true.mpr ⟨_, stepAt_mem hS.1 hok, himpl hph⟩

/-- The end of a merge run (`endMergeRun`): an owed task mooted, the end step emitted, the run dropped. -/
theorem KpE.openRuns {a x : Stepping} {l : List OpenRun} (h : KpE a x) : KpE a { x with s.openRuns := l } :=
  KpE.mk h rfl rfl rfl rfl

theorem KpE.endMergeRun {a x : Stepping} {r : OpenRun} (h : KpE a x) : KpE a (endMergeRun x r) := by
  unfold Workflow.endMergeRun
  dsimp only
  refine KpE.openRuns (KpE.emit ?_)
  split
  · exact KpE.mootOwed h
  · exact h

/-- A task's own pull request while it stands at its merge (`atMergePull`): the merge run ended, the merger told, the
merger started on it (`enter`, of the task at its index, past place 0), or the state as it was. -/
theorem KpE.atMergePull {a x : Stepping} {t : Task} {pr : PullRequest} (h : KpE a x) (ht : EnterK a t)
    (h0 : t.«at» ≠ 0) (hti : x.s.tasks.getD (taskIndex x.s.tasks t.id).1 default = t) :
    KpE a (atMergePull x t pr) := by
  unfold Workflow.atMergePull
  split
  · split
    · exact KpE.endMergeRun h
    · split
      · exact KpE.emit h
      · exact h
  · split
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq] at hc
      exact KpE.enter h ht h0 hti (Or.inl (notCarried_running hc.1.2))
    · exact h

/-- The task an own pull request event finds at its merge stands past place 0 and is the task at its index. -/
theorem merging_found {s : State} {id : String} (hN : (s.tasks.map (·.id)).Nodup)
    (h : ((taskIndex s.tasks id).2 && standing (s.tasks.getD (taskIndex s.tasks id).1 default) == Merging) = true) :
    (s.tasks.getD (taskIndex s.tasks id).1 default).«at» ≠ 0 ∧
      s.tasks.getD (taskIndex s.tasks (s.tasks.getD (taskIndex s.tasks id).1 default).id).1 default =
        s.tasks.getD (taskIndex s.tasks id).1 default := by
  simp only [Bool.and_eq_true, beq_iff_eq] at h
  refine ⟨ne_zero_of_stepOk (standing_ok h.2 (by decide) (by decide) (by decide) (by decide) (by decide)).1, ?_⟩
  exact getD_index_of_mem hN (Rows.getD_mem (SettleFrame.taskIndex_bound h.1))

theorem heads_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s) (hP : PullOfStep s p) :
    HeadsKept (pullRequestEvent s at_ p).1 ∧ StartsKept (pullRequestEvent s at_ p).1 := by
  have h00 := KpE.refl { s, effects := [], «at» := at_ } hN hK hS
  have h0 : KpE { s, effects := [], «at» := at_ }
      { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ } :=
    KpE.mk h00 rfl rfl rfl rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals (try simp only [Id.run_pure])
  all_goals first
    | with_reducible exact ⟨hK, hS⟩
    | with_reducible exact h0.both
    | with_reducible exact (KpE.tellPullRequestAtAnotherHead h0).both
    | (refine KpE.both (a := { s, effects := [], «at» := at_ }) ?_
       have hm := merging_found hN ‹((taskIndex s.tasks p.task).2 && _ == Merging) = true›
       exact KpE.atMergePull h0 (EnterK.fresh_ref hN hK hS _) hm.1 hm.2)
    | (refine KpE.both (a := { s, effects := [], «at» := at_ }) ?_
       refine KpE.moveOn (KpE.mk h00 rfl rfl rfl rfl) ?_
       rename_i hown hmg hst _ _ hcm hlet
       exact pull_moveOK hP hown hst hcm hlet rfl rfl rfl)
    | (refine KpE.both (a := { s, effects := [], «at» := at_ }) ?_
       refine KpE.moveOn (KpE.mk h00 rfl rfl rfl rfl) ?_
       rename_i hown hst _ _ hcm hlet
       exact pull_moveOK hP hown hst hcm hlet rfl rfl rfl)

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
    isDone (s.tasks.getD (taskIndex s.tasks w.task).1 default) = false := by
  unfold invalidAgentWait at h
  simp only [Id.run] at h
  split at h
  · exact absurd h (by decide)
  · split at h
    · exact absurd h (by decide)
    · split at h
      · exact absurd h (by decide)
      · split at h
        · exact absurd h (by decide)
        · next hs =>
          simp only [Bool.and_eq_true, bne_iff_ne, ne_eq, not_and, Decidable.not_not] at hs
          unfold isDone
          generalize (s.tasks.getD (taskIndex s.tasks w.task).1 default).state = st at hs ⊢
          by_cases h1 : st = TaskRunning
          · subst h1; decide
          by_cases h2 : st = TaskAwaitingChildren
          · subst h2; decide
          by_cases h3 : st = TaskHeldForChildren
          · subst h3; decide
          · rw [hs ⟨⟨h1, h2⟩, h3⟩]; decide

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
    HeadsKept (agentAvailable s at_ g point).1 ∧ StartsKept (agentAvailable s at_ g point).1 := by
  have h0 := KpE.refl { s, effects := [], «at» := at_ } hN hK hS
  have hL : ∀ (l : List AgentWaiter) (b0 : Stepping × Nat)
      (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat))),
      KpE { s, effects := [], «at» := at_ } b0.1 →
      (∀ w ∈ l, ∀ b : Stepping × Nat, KpE { s, effects := [], «at» := at_ } b.1 →
        KpE { s, effects := [], «at» := at_ } (Id.run (f w b)).value.1) →
      KpE { s, effects := [], «at» := at_ } (Id.run (forIn l b0 f)).1 :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × Nat => KpE { s, effects := [], «at» := at_ } b.1) h0 hf
  unfold agentAvailable
  split
  · exact ⟨hK, hS⟩
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    split
    · split
      · refine KpE.both (hL _ _ _ h0 fun w _ b hb => ?_)
        heads_moot_body
      · refine KpE.both (hL _ _ _ (hL _ _ _ h0 fun w _ b hb => ?_) fun w _ b hb => ?_)
        · heads_moot_body
        · heads_start_body
    · split
      · exact ⟨hK, hS⟩
      · refine KpE.both (hL _ _ _ h0 fun w _ b hb => ?_)
        heads_start_body

/-- An `AwaitAgent` keeps the invariant and its sibling (`AwaitAgentRepeat.awaitAgent_cases`): it changes nothing, ends
the task's wait, enters it at the step its start names (`enterReady`), or holds the start in a wait (`waitAgent`); the
start's place is a step of its task (`Takes`), so past place 0. -/
theorem heads_awaitAgent (s : State) (at_ : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) :
    HeadsKept (awaitAgent s at_ start).1 ∧ StartsKept (awaitAgent s at_ start).1 := by
  have h0 := KpE.refl { s, effects := [], «at» := at_ } hN hK hS
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterK { s, effects := [], «at» := at_ } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterK.fresh_ref (E := []) (t := at_) hN hK hS start.task
    rwa [hti] at h
  have hZ : ∀ ti stp, AwaitAgentRepeat.Takes s start ti stp → (s.tasks.getD ti default).«at» ≠ 0 :=
    fun ti stp hT => by
      rw [hT.2.2.1]
      exact ne_zero_of_stepAt (u := s.tasks.getD ti default) (by rw [hT.2.1])
  have hKE : ∀ ti, (s.tasks.getD ti default).«at» ≠ 0 → KpE { s, effects := [], «at» := at_ }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := at_ } := fun ti hz =>
    KpE.put (i := ti) (T := { s.tasks.getD ti default with wait := "" }) h0 rfl rfl rfl rfl
      (TOK.congr (h0.task ti) rfl rfl rfl (fun h => h) (by tok_side) (Or.inr hz) (by tok_side))
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact ⟨hK, hS⟩
  · exact (hKE ti (hZ ti stp hT)).both
  · have hz := hZ ti stp hT
    obtain ⟨hti, hst, hat, -, -, -, -⟩ := hT
    have hm : stp.phase = Merging →
        (stepAt { s.tasks.getD ti default with wait := "" }
          ({ s.tasks.getD ti default with wait := "" } : Task).«at»).1.phase = Merging := by
      intro hm
      show (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Merging
      rw [hat, hst]
      exact hm
    have hE' : EnterK { s, effects := [], «at» := at_ } { s.tasks.getD ti default with wait := "" } :=
      EnterK.congr (hE ti hti) rfl rfl rfl (fun h => h) (by tok_side) (Or.inr hz) (by tok_side)
    unfold AwaitAgentRepeat.owes
    exact (KpE.enterReady (hKE ti hz) hE' hm).both
  · unfold AwaitAgentRepeat.held
    exact (KpE.waitAgent (KpE.forgetRunningAgent (KpE.mootOwed h0)) (hE ti hT.1) (hZ ti stp hT)).both

theorem heads_settle (s : State) (at_ : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) : HeadsKept (settle s at_).1 ∧ StartsKept (settle s at_).1 :=
  (KpE.returnLacking (KpE.joinCarried (KpE.releaseHeldRetro (KpE.endOverRuns
    (KpE.settleAttestations (KpE.refl { s, effects := [], «at» := at_ } hN hK hS)))))).both

theorem heads_settleStart (s : State) (at_ : Core.Time) (p : StartPlace) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) :
    HeadsKept (settleStart s at_ p).1 ∧ StartsKept (settleStart s at_ p).1 :=
  (KpE.endOverRuns (KpE.refl { s, effects := [], «at» := at_ } hN hK hS)).both

/-- **Every core event keeps `HeadsKept` and `StartsKept`**, from a state whose tasks have distinct ids, where a report
is of the step its task stands at (`ReportOfStep`, `cx_foreignRoleReport`) and an own pull request event that moves an
implementation names a head (`PullOfStep`). Reports satisfy `NoHeadlessPass`; the excluded case is
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem step_headsKept (s : State) (e : Event) (hK : HeadsKept s) (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hR : e.kind = EventReport → ReportOfStep s e.report)
    (hP : e.kind = EventPullRequest → PullOfStep s e.pullRequest)
    (hQ : e.kind = EventReport → NoHeadlessPass s e.report) :
    HeadsKept (step s e).1 ∧ StartsKept (step s e).1 := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact heads_report _ _ _ hN hK hS (hR (by simpa using h1)) (hQ (by simpa using h1))
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact (KpE.closeOwed (KpE.refl { s, effects := [], «at» := 0 } hN hK hS)).both
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact heads_pullRequestEvent _ _ _ hN hK hS (hP (by simpa using h3))
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact heads_agentAvailable _ _ _ _ hN hK hS
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact heads_awaitAgent _ _ _ hN hK hS
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    exact heads_settle _ _ hN hK hS
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    exact heads_settleStart _ _ _ hN hK hS
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact heads_agentAvailable _ _ _ _ hN hK hS
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact ⟨hK, hS⟩

/-- **Every core event keeps the tasks' ids distinct** (`DoneOnlyStep.step_doneOut`: a step keeps the tasks' shapes). -/
theorem step_nodup (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) :
    ((step s e).1.tasks.map (·.id)).Nodup := by
  obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
  rw [hx, DoneOnly.ids_of_shape hD.2.1]
  exact hN


/-! ## The engine's review writes (`ReviewHandler.lean`)

The engine's moves may err (`Option`): `OptH I o` says every result meets `I`. Its functions that write no evidence keep
the frame `KpE`; its writers of evidence keep the anchor `HK`. -/

/-- Every result of an `Option` computation meets `I`. -/
def OptH {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem optH_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : OptH I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem optH_failure {α : Type} {I : α → Prop} : OptH I (failure : Option α) := by
  intro x hx
  cases hx

theorem optH_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : OptH J m) (hk : ∀ a, J a → OptH I (k a)) : OptH I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

theorem optH_dite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : c → OptH I a)
    (hb : ¬ c → OptH I b) : OptH I (if c then a else b) := by
  by_cases hc : c
  · simp only [hc, ↓reduceIte]; exact ha hc
  · simp only [hc, ↓reduceIte]; exact hb hc

theorem optH_mono {α : Type} {I J : α → Prop} {o : Option α} (h : OptH I o) (hIJ : ∀ x, I x → J x) : OptH J o :=
  fun x hx => hIJ x (h x hx)

theorem optH_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : OptH I ((failure : Option α) >>= k) :=
  optH_bind (J := fun _ => False) optH_failure fun _ hf => hf.elim

theorem optH_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → OptH (fun r => I r.value) (f a b)) : OptH I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact optH_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine optH_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact optH_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/-- A loop in `Option` whose state counts its passes: the pass over the element at index `j` starts at count `n + j`
and goes on at `n + j + 1` (`ProgressWrites.opt_forIn_count`, copied). -/
theorem optH_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Option (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      OptH (fun r => ∃ b'', r = ForInStep.yield (b'', n + j + 1) ∧ I b'') (f (l.getD j default) (b', n + j))) :
    OptH (fun r : β × Nat => I r.1) (forIn l (b, n) f) := by
  induction l generalizing b n with
  | nil => exact optH_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine optH_bind (hf 0 (by simp) b h0) fun r hr => ?_
    obtain ⟨b'', rfl, hb''⟩ := hr
    refine ih b'' (n + 0 + 1) hb'' fun j hj b' hb' => ?_
    have e1 : n + 0 + 1 + j = n + (j + 1) := by omega
    rw [e1]
    exact hf (j + 1) (by simp; omega) b' hb'

/-! ### Invariants of `Id` computations -/

/-- The result of an `Id` computation meets `I`. -/
def IdH {α : Type} (I : α → Prop) (m : Id α) : Prop := I (Id.run m)

theorem idH_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : IdH I (pure a) := h

theorem idH_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Id α} {k : α → Id β}
    (hm : IdH J m) (hk : ∀ a, J a → IdH I (k a)) : IdH I (m >>= k) := hk _ hm

theorem idH_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → IdH (fun r => I r.value) (f a b)) : IdH I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hf a List.mem_cons_self init h0
    unfold IdH at h1
    revert h1
    generalize f a init = r
    intro h1
    cases r with
    | done b => exact h1
    | yield b => exact ih b h1 fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/-- A loop in `Id` whose state counts its passes (`optH_forIn_count`'s, in `Id`). -/
theorem idH_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Id (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      IdH (fun r => ∃ b'', r = ForInStep.yield (b'', n + j + 1) ∧ I b'') (f (l.getD j default) (b', n + j))) :
    IdH (fun r : β × Nat => I r.1) (forIn l (b, n) f) := by
  induction l generalizing b n with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    obtain ⟨b'', hfa, hb''⟩ := hf 0 (by simp) b h0
    have hfa' : f a (b, n) = ForInStep.yield (b'', n + 0 + 1) := hfa
    rw [hfa']
    refine ih b'' (n + 0 + 1) hb'' fun j hj b' hb' => ?_
    have e1 : n + 0 + 1 + j = n + (j + 1) := by omega
    rw [e1]
    exact hf (j + 1) (by simp; omega) b' hb'

theorem optH_some {α : Type} {I : α → Prop} {a : α} (h : I a) : OptH I (some a) := by
  intro x hx
  cases hx
  exact h

/-! ### The engine's functions that write no evidence -/

theorem KpE.keepCore {a b x : Stepping} (h : KpE a x) : KpE a (keepCore b x) := KpE.mk h rfl rfl rfl rfl

theorem KpE.engineTell {a x : Stepping} {e : Effect} (h : KpE a x) : KpE a (engineTell x e) :=
  KpE.mk h rfl rfl rfl rfl

theorem KpE.arrived {a x : Stepping} (h : KpE a x) : KpE a (arrived x) := KpE.mk h rfl rfl rfl rfl

theorem KpE.seeReview {a x : Stepping} {v : ReviewFact} (h : KpE a x) : KpE a (seeReview x v) := by
  unfold _root_.ProgressLine.Workflow.seeReview
  split
  · exact KpE.mk h rfl rfl rfl rfl
  · exact h

theorem KpE.engineTellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} {said : String}
    (h : KpE a x) : KpE a (engineTellStuckMergeState x t row r said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineTellStuckMergeState]
  repeat' kp_step

theorem KpE.engineStuckRound {a x : Stepping} {t : Task} {row : Row} {before r : Round} {answered : Bool}
    {said : String} (h : KpE a x) : KpE a (engineStuckRound x t row before r answered said) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineStuckRound]
  repeat' kp_step

/-- A task made verifying at its merge keeps the rule: past every recording place, its passed head is recorded; it
stands at a step, so past place 0. -/
theorem tok_verifying' {a : State} {i : Nat} {T : Task} (hT : TOK a i T)
    (hm : (stepAt T T.«at»).1.phase = Merging) : TOK a i { T with state := TaskVerifying } :=
  ⟨hT.1, fun ha hS _ hnc => hT.2.1 ha hS (Or.inr (pastRecord_merging hS hm))
    (notCarried_of (fun _ => by simp only [isDone, beq_self_eq_true, Bool.true_or]) (by rfl) hnc),
    waitOK_of rfl rfl rfl hT.2.2.1 rfl fun hw => ⟨hw, rfl, rfl⟩,
    startOK_placed hT.2.2.2 rfl (ne_zero_of_stepOk (stepOk_of_merging hm))⟩

theorem KpE.engineEnter {a x : Stepping} {ti : Nat} (h : KpE a x) : KpE a (engineEnter x ti) := by
  ok_unfold [_root_.ProgressLine.Workflow.engineEnter]
  repeat' kp_step
  all_goals exact tok_verifying' (h.task ti) (merging_of_cond ‹_›)

/-- The engine's wait for the attestation of the task at `ti`, which has started. -/
theorem KpE.engineWait {a x : Stepping} {ti : Nat} (h : KpE a x) (hw : WaitReady x ti)
    (hs : ¬ Unstarted (x.s.tasks.getD ti default)) : KpE a (engineWait x ti) := by
  unfold _root_.ProgressLine.Workflow.engineWait
  dsimp only
  split
  · exact h
  · exact KpE.put h rfl rfl rfl rfl (tok_wait h hw hs)

/-! ### The engine's finish of passed tasks -/

/-- What the engine's finish makes of a task: the task itself, or, where it passed, done waiting for nothing. -/
def FinT (t' t : Task) : Prop := t' = t ∨ t.state = TaskPassed ∧ t' = { t with state := TaskDone, wait := "" }

theorem FinT.trans {z y x : Task} (h1 : FinT z y) (h2 : FinT y x) : FinT z x := by
  rcases h1 with rfl | ⟨hp, rfl⟩
  · exact h2
  · rcases h2 with rfl | ⟨-, rfl⟩
    · exact Or.inr ⟨hp, rfl⟩
    · exact absurd hp (by simp [TaskDone, TaskPassed])

/-- `y`, a stepping the engine's finish leaves from `x`: in the frame, each task `x`'s or `x`'s passed task made done. -/
def FinK (a x y : Stepping) : Prop := KpE a y ∧ ∀ k, FinT (y.s.tasks.getD k default) (x.s.tasks.getD k default)

theorem FinK.trans {a x y z : Stepping} (h1 : FinK a x y) (h2 : FinK a y z) : FinK a x z :=
  ⟨h2.1, fun k => (h2.2 k).trans (h1.2 k)⟩

theorem finK_done {a x b : Stepping} {j : Nat} (hx : KpE a x) (hb : FinK a x b)
    (hp : (x.s.tasks.getD j default).state = TaskPassed) :
    FinK a x { b with s.tasks := (putTask b.s.tasks j
      { b.s.tasks.getD j default with state := TaskDone, wait := "" }) } := by
  obtain ⟨hK, hF⟩ := hb
  have hsp : stepsPassed (b.s.tasks.getD j default) = true := by
    rcases hF j with he | ⟨-, he⟩ <;> rw [he] <;> unfold stepsPassed
    · rw [hp]; rfl
    · rfl
  refine ⟨KpE.put hK rfl rfl rfl rfl (TOK.congr (hK.task j) rfl rfl rfl (fun _ => hsp) (by tok_side)
      (Or.inl ⟨fun h => absurd h.1 (by dsimp only; decide),
        fun h => absurd hsp (by unfold stepsPassed; rw [h.1]; decide)⟩)
      (fun hw => absurd hw (by dsimp only; decide))), fun k => ?_⟩
  show FinT ((putTask b.s.tasks j _).getD k default) _
  by_cases hjk : j = k
  · subst hjk
    have hlt : j < b.s.tasks.length := by
      rw [hK.2.2.2.1, ← hx.2.2.2.1]
      refine Classical.byContradiction fun hn => ?_
      rw [getD_default_of_le (by omega)] at hp
      exact absurd hp (by decide)
    rw [getD_put_self hlt]
    rcases hF j with he | ⟨-, he⟩ <;> rw [he] <;> exact Or.inr ⟨hp, rfl⟩
  · rw [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne hjk, ← List.getD_eq_getElem?_getD]
    exact hF k

theorem finK_finishPass' {a x : Stepping} (hx : KpE a x) : IdH (FinK a x) (engineFinishPass x) := by
  unfold _root_.ProgressLine.Workflow.engineFinishPass
  dsimp only
  refine idH_bind (J := fun y : Stepping => KpE a y ∧ y.s.tasks = x.s.tasks)
    (idH_forIn _ _ _ _ ⟨hx, rfl⟩ fun t _ b hb => ?_) fun y hy => ?_
  · split
    · exact idH_pure hb
    · refine idH_bind (J := fun y : Stepping => KpE a y ∧ y.s.tasks = x.s.tasks)
        (idH_forIn _ _ _ _ hb fun e _ c hc => ?_) fun z hz => idH_pure hz
      split
      · exact idH_pure ⟨KpE.keepCore (KpE.tellInputHead hc.1), (tellInputHead_tasks _ _ _ _ _).trans hc.2⟩
      · exact idH_pure hc
  · refine idH_bind (J := fun p : Stepping × Nat => FinK a x p.1)
      (idH_forIn_count x.s.tasks y 0 _ (FinK a x) ⟨hy.1, fun k => by rw [hy.2]; exact Or.inl rfl⟩
        fun j _ b hb => ?_) fun q hq => idH_pure hq
    simp only [Nat.zero_add]
    split
    · exact idH_pure ⟨b, rfl, hb⟩
    rename_i hnp
    have hp : (x.s.tasks.getD j default).state = TaskPassed := by simpa using hnp
    split
    · exact idH_pure ⟨b, rfl, hb⟩
    · exact idH_pure ⟨_, rfl, finK_done hx hb hp⟩

theorem finK_finishRounds' {a : Stepping} : ∀ {n : Nat} {x : Stepping}, KpE a x → FinK a x (engineFinishRounds n x)
  | 0, _, hx => ⟨hx, fun _ => Or.inl rfl⟩
  | n + 1, x, hx => by
    unfold _root_.ProgressLine.Workflow.engineFinishRounds
    have hy : FinK a x (engineFinishPass x) := finK_finishPass' hx
    dsimp only
    split
    · exact hy
    · exact hy.trans (finK_finishRounds' hy.1)

theorem finK_mergeAttested' {a x : Stepping} {ti : Nat} (hx : KpE a x) :
    IdH (fun p : Bool × Stepping => FinK a x p.2) (engineMergeAttested x ti) := by
  unfold _root_.ProgressLine.Workflow.engineMergeAttested
  dsimp only
  split
  · exact idH_pure ⟨hx, fun _ => Or.inl rfl⟩
  have hy : FinK a x (engineFinishAttested x) := finK_finishRounds' hx
  refine idH_bind (J := fun p : Option (Bool × Stepping) × Unit => ∀ r, p.1 = some r → FinK a x r.2)
    (idH_forIn _ _ _ _ (fun r hr => by cases hr) fun u _ p _ => ?_) fun q hq => ?_
  · split
    · exact idH_pure fun r hr => by cases hr; exact hy
    · exact idH_pure fun r hr => by cases hr
  · split
    · rename_i r hr
      exact idH_pure (hq r hr)
    · repeat' (first | exact idH_pure hy | split)

theorem finK_finishPass {a x : Stepping} (hx : KpE a x) : OptH (FinK a x) (engineFinishPass x) :=
  optH_some (finK_finishPass' hx)

theorem finK_finishRounds {a : Stepping} {n : Nat} {x : Stepping} (hx : KpE a x) :
    OptH (FinK a x) (engineFinishRounds n x) :=
  optH_some (finK_finishRounds' hx)

theorem finK_mergeAttested {a x : Stepping} {ti : Nat} (hx : KpE a x) :
    OptH (fun p : Bool × Stepping => FinK a x p.2) (engineMergeAttested x ti) :=
  optH_some (finK_mergeAttested' hx)

/-! ### `transition(TriggerReviewApproved)` (`engineMoveOn`) -/

/-- At its last step place a task stands past every place whose pass records its head, once it moves on. -/
theorem pastRecord_last {u : Task} (hS : Shape u) (h1 : isStepPlace u u.«at» = true)
    (h2 : isStepPlace u (u.«at» + 1) = false) : PastRecord u (u.«at» + 1) := by
  obtain ⟨k0, hk0, hat, -, hafter⟩ := last_step_place hS h1 h2
  intro j hj hr
  have hjp := records_placed hS hj hr
  have hjk : j ≤ k0 := by
    rcases Nat.lt_or_ge k0 j with h | h
    · rw [hafter j h hj] at hjp; exact absurd hjp (by decide)
    · exact h
  rw [hat, Rows.ofNat_succ]
  exact lt_ofNat (by omega) (by have := hS.1; omega)

/-- **A pass's task carries its passed head past its last recording place** (`Passed1`), where the pass records `p` as
its head: kept, or not empty; and not empty wherever the pass records the head of a task at its last recording place
(`passed1_recorded`'s argument, for any pass so shaped: the engine's `engineMoveOn` as the copy's `passAttested`). -/
theorem passed1_spec {s : State} {T : Task} {p : String} (hG : Good s.attests T) (hW : WaitOK s T)
    (hWB : s.attests = true → Shape T → T.wait = WaitAttestation → implements T = true ∨ ¬ FailHeld s T)
    (hp : p = T.passedHead ∨ p ≠ "")
    (hp2 : (s.attests && isStepPlace T T.«at» && T.wait != WaitAttestation &&
      (T.«at» == lastImplementation T || !isStepPlace T (T.«at» + 1))) = true →
      (T.«at» == lastImplementation T || !implements T) = true → p ≠ "")
    (hnd : ¬ CarriedDone T)
    (U : Task) (hl : U.line = T.line) (hat : U.«at» = T.«at») (hph : U.passedHead = p) :
    Passed1 s.attests U := by
  intro ha hS hpast
  rw [hph]
  have hS' : Shape T := (shape_congr hl).1 hS
  have hpast' : PastRecord T (T.«at» + 1) ∨ Int64.ofNat T.line.length < T.«at» + 1 := by
    rw [← hat, ← hl]
    rcases hpast with h | h
    · exact Or.inl ((pastRecord_congr hl _).1 h)
    · exact Or.inr h
  by_cases hw : T.wait = WaitAttestation
  · rcases hp with rfl | hne
    · rcases hW ha hS' hw with h | ⟨h1, h3⟩
      · exact h
      · rcases hWB ha hS' hw with h | h
        · rw [h1] at h; exact absurd h (by decide)
        · exact absurd h3 h
    · exact hne
  · by_cases hpr0 : PastRecord T T.«at»
    · rcases hp with rfl | hne
      · exact hG ha hS' (Or.inr hpr0) hnd
      · exact hne
    · obtain ⟨j, hj, hr, hat', hmax⟩ := last_record hS' hpr0 hpast'
      obtain ⟨hrec, himpl⟩ := last_records_head hS' hj hr hat' hmax hw ha
      exact hp2 hrec himpl

/-- What the tail of `engineMoveOn` reads of the stepping `z` it runs on: the frame, and the task at `ti`, at `x`'s
task's place and line, carrying its passed head past its last recording place. -/
def MTail (a x : Stepping) (ti : Nat) (z : Stepping) : Prop :=
  KpE a z ∧ Passed1 a.s.attests (z.s.tasks.getD ti default) ∧
    (z.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line ∧
    (z.s.tasks.getD ti default).«at» = (x.s.tasks.getD ti default).«at»

theorem mtail_put {a x : Stepping} {ti : Nat} {U : Task} (h : KpE a x) (hU : TOK a.s ti U)
    (hP : Passed1 a.s.attests U) (hl : U.line = (x.s.tasks.getD ti default).line)
    (hat : U.«at» = (x.s.tasks.getD ti default).«at») :
    MTail a x ti { x with s.tasks := putTask x.s.tasks ti U } := by
  refine ⟨KpE.put h rfl rfl rfl rfl hU, ?_⟩
  show Passed1 a.s.attests ((putTask x.s.tasks ti U).getD ti default) ∧
    ((putTask x.s.tasks ti U).getD ti default).line = _ ∧ ((putTask x.s.tasks ti U).getD ti default).«at» = _
  by_cases hti : ti < x.s.tasks.length
  · rw [getD_put_self hti]; exact ⟨hP, hl, hat⟩
  · rw [getD_put_out hti, getD_default_of_le (by omega)]
    exact ⟨passed1_default _, rfl, rfl⟩

/-- The pass recorded nothing because its condition in `passAttested` failed. -/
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
    MTail a x ti x := by
  have hT := h.task ti
  have hG : Good x.s.attests (x.s.tasks.getD ti default) := by rw [h.2.1]; exact hT.2.1
  have hW : WaitOK x.s (x.s.tasks.getD ti default) := hT.waitOK h.2.2.1 h.2.1 h.shapes
  refine ⟨h, ?_, rfl, rfl⟩
  rw [← h.2.1]
  exact passed1_spec hG hW hfw (Or.inl rfl) (fun hrec _ => (hC ((passRecords_iff x.s _).trans hrec)).elim) hnd _ rfl
    rfl rfl

/-- The pass recorded a non-empty head as the task's passed head. -/
theorem mtail_rec {a x : Stepping} {ti : Nat} {b : String} (h : KpE a x) (hb : b ≠ "") :
    MTail a x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := b, joinedHead := b }) } :=
  mtail_put h ⟨(h.task ti).1, fun _ _ _ _ => hb, fun _ _ _ => Or.inl hb,
    startOK_congr (h.task ti).2.2.2 rfl (Or.inl Iff.rfl) (fun hw => Or.inl hw)⟩ (fun _ _ _ => hb) rfl rfl

/-- The pass recorded the joined head alone: the task implements and stands past its last implementation step. -/
theorem mtail_keep {a x : Stepping} {ti : Nat} {b : String} (h : KpE a x)
    (hfw : x.s.attests = true → Shape (x.s.tasks.getD ti default) →
      (x.s.tasks.getD ti default).wait = WaitAttestation →
      implements (x.s.tasks.getD ti default) = true ∨ ¬ FailHeld x.s (x.s.tasks.getD ti default))
    (hI : ¬ ((x.s.tasks.getD ti default).«at» == lastImplementation (x.s.tasks.getD ti default) ||
      !implements (x.s.tasks.getD ti default)) = true)
    (hnd : ¬ CarriedDone (x.s.tasks.getD ti default)) :
    MTail a x ti { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with joinedHead := b } } := by
  have hT := h.task ti
  have hG : Good x.s.attests (x.s.tasks.getD ti default) := by rw [h.2.1]; exact hT.2.1
  have hW : WaitOK x.s (x.s.tasks.getD ti default) := hT.waitOK h.2.2.1 h.2.1 h.shapes
  refine mtail_put h (TOK.congr hT rfl rfl rfl (fun h => h) (fun hw => hw) (Or.inl Iff.rfl) (fun hw => Or.inl hw)) ?_
    rfl rfl
  rw [← h.2.1]
  exact passed1_spec hG hW hfw (Or.inl rfl) (fun _ himpl => absurd himpl hI) hnd _ rfl rfl rfl

theorem mtail_gate {a x y : Stepping} {ti : Nat} (hT : MTail a x ti y) :
    OptH (fun p : Bool × Stepping => MTail a x ti p.2) (engineMergeAttested y ti) := by
  refine optH_mono (finK_mergeAttested hT.1) fun p hp => ?_
  obtain ⟨-, hP, hl, hat⟩ := hT
  rcases hp.2 ti with he | ⟨-, he⟩
  · exact ⟨hp.1, by rw [he]; exact hP, by rw [he]; exact hl, by rw [he]; exact hat⟩
  · exact ⟨hp.1, by rw [he]; exact passed1_congr hP rfl rfl rfl, by rw [he]; exact hl, by rw [he]; exact hat⟩

theorem tok_done' {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T)
    (hc : Int64.ofNat T.line.length < T.«at» + 1) (h0 : T.«at» ≠ 0) (st : TaskState) :
    TOK a i { T with state := st, wait := "" } :=
  ⟨hT.1, fun ha hS _ _ => hP ha hS (Or.inr hc), waitOK_noWait (by show ("" : String) ≠ WaitAttestation; decide),
    startOK_placed hT.2.2.2 rfl h0⟩

theorem tok_next' {a : State} {i : Nat} {T : Task} (hT : TOK a i T) (hP : Passed1 a.attests T)
    (h1 : ¬ T.«at» < 1) : TOK a i { T with «at» := T.«at» + 1, wait := "" } := by
  refine ⟨hT.1, fun ha hS hPr hnc => ?_, waitOK_noWait (by show ("" : String) ≠ WaitAttestation; decide),
    ⟨⟨fun hu => absurd hu.2.2 (succ_ne_zero_of_one_le h1),
      fun hu => absurd (hT.2.2.2.1.2 hu).2.2 (ne_zero_of_one_le h1)⟩, fun _ => succ_ne_zero_of_one_le h1⟩⟩
  rcases hPr with hsp | hpr
  · exact hT.2.1 ha hS (Or.inl hsp) (notCarried_of (fun h => h) rfl hnc)
  · exact hP ha hS (Or.inl hpr)

theorem mtail_done {a x z : Stepping} {ti : Nat} (hT : MTail a x ti z)
    (h1 : ¬ (x.s.tasks.getD ti default).«at» < 1)
    (hc : (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    KpE a (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      state := doneState z.s (z.s.tasks.getD ti default), wait := "" } }) :=
  KpE.arrived (KpE.put hT.1 rfl rfl rfl rfl (tok_done' (hT.1.task ti) hT.2.1 hc
    (by rw [hT.2.2.2]; exact ne_zero_of_one_le h1) _))

theorem mtail_next {a x z : Stepping} {ti : Nat} (hT : MTail a x ti z)
    (h1 : ¬ (x.s.tasks.getD ti default).«at» < 1) :
    KpE a (engineEnter (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      «at» := (z.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti) :=
  KpE.engineEnter (KpE.arrived (KpE.put hT.1 rfl rfl rfl rfl
    (tok_next' (hT.1.task ti) hT.2.1 (by rw [hT.2.2.2]; exact h1))))

theorem mtail_wait {a x z : Stepping} {ti : Nat} {b0 b2 : Bool} {c : Task} (hT : MTail a x ti z)
    (h1x : ¬ (x.s.tasks.getD ti default).«at» < 1)
    (hg : (b0 && merges c && (isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» &&
      !isStepPlace (x.s.tasks.getD ti default) ((x.s.tasks.getD ti default).«at» + 1)) && b2) = true) :
    KpE a (engineWait z ti) := by
  obtain ⟨hK, hP, hl, hat⟩ := hT
  refine KpE.engineWait hK (fun ha hS => Or.inl ?_) (fun hu => ne_zero_of_one_le h1x (hat.symm.trans hu.2.2))
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hg
  obtain ⟨⟨-, h1, h2⟩, -⟩ := hg
  have h1' : isStepPlace (z.s.tasks.getD ti default) (z.s.tasks.getD ti default).«at» = true := by
    rw [isStepPlace_line hl, hat]; exact h1
  have h2' : isStepPlace (z.s.tasks.getD ti default) ((z.s.tasks.getD ti default).«at» + 1) = false := by
    rw [isStepPlace_line hl, hat]; exact h2
  exact hP (by rw [← hK.2.1]; exact ha) hS (Or.inl (pastRecord_last hS h1' h2'))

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
    OptH (KpE a) (engineMoveOn x ti row) := by
  have h1x := one_le_of_stepOk hok
  have hd : decisionHeld row.decision = true := by
    unfold decisionHeld
    simp [hrow]
  have hne : (if decisionHeld row.decision = true then row.decision.head else row.commit) ≠ "" := by
    simp only [hd, ↓reduceIte]
    exact hrow
  unfold _root_.ProgressLine.Workflow.engineMoveOn
  dsimp only
  refine optH_dite (fun hC => ?_) (fun hC => ?_)
  · refine optH_dite (fun hH => ?_) (fun _ => ?_)
    · exfalso
      simp only [Bool.and_eq_true, beq_iff_eq] at hH
      exact hne hH.1
    · refine optH_dite (fun _ => ?_) (fun hI => ?_)
      · have hT := mtail_rec (ti := ti) h hne
        refine optH_dite (fun hg => ?_) (fun _ => ?_)
        · refine optH_bind (mtail_gate hT) fun p hp => ?_
          refine optH_dite (fun _ => ?_) (fun _ => ?_)
          · exact optH_pure (mtail_wait hp h1x hg)
          · refine optH_dite (fun hc => ?_) (fun _ => ?_)
            · exact optH_pure (mtail_done hp h1x hc)
            · exact optH_pure (mtail_next hp h1x)
        · refine optH_dite (fun hc => ?_) (fun _ => ?_)
          · have hD := mtail_done hT h1x hc
            exact optH_pure hD
          · have hN := mtail_next hT h1x
            exact optH_pure hN
      · mtail_tac (mtail_keep (ti := ti) (b := if decisionHeld row.decision = true then row.decision.head
          else row.commit) h hfw hI hnd) h1x
  · mtail_tac (mtail_none h hfw hC hnd) h1x

/-! ### `transition(TriggerReviewRejected)` -/

/-- The engine's rejoin of an attester whose own work is on main (`engineRejoinAttester`, LEGION 2026-12-19
01:28:29Z), which has started: an attester that implements nothing goes back to its first attesting place, waiting for
its join (`SettleAttest.Rejoined`), which stands on a line of the shape `Shape`, so the wait for an attestation it
falls back to elsewhere is not reached there. -/
theorem KpE.engineRejoinAttester {a x : Stepping} {ti : Nat} (h : KpE a x)
    (himp : implements (x.s.tasks.getD ti default) = false) (hs : ¬ Unstarted (x.s.tasks.getD ti default)) :
    KpE a (engineRejoinAttester x ti) := by
  have hTi := h.task ti
  unfold _root_.ProgressLine.Workflow.engineRejoinAttester
  dsimp only
  generalize hT : x.s.tasks.getD ti default = T at himp hTi
  have hsT : ¬ Unstarted T := by rw [← hT]; exact hs
  have hok : Shape T → (stepAt T (firstAttesting T)).2 = true := fun hS => firstAttesting_ok' hS
  generalize hsa : stepAt T (firstAttesting T) = p at hok
  obtain ⟨step, ok⟩ := p
  dsimp only at hok ⊢
  split
  · rename_i hc
    rw [himp, Bool.false_or] at hc
    refine KpE.engineWait h (fun _ hS => absurd (hok (hT ▸ hS)) (by simpa using hc)) hs
  · rename_i hc
    have hok' : (stepAt T (firstAttesting T)).2 = true := by
      rw [hsa]
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or] at hc
      simpa using hc.2
    exact KpE.arrived (KpE.engineTell (KpE.put h rfl rfl rfl rfl (tok_rejoined hTi himp hsT hok')))

/-- The engine's return of the failed inputs of an attester that implements nothing and has started
(`engineReturnAttested`): it waits on its own fail where its own work is not on main, and is rejoined where it is
(`KpE.engineRejoinAttester`); each input it returns passed, so has started. -/
theorem KpE.engineReturnAttested {a x : Stepping} {ti : Nat} {row : Row} (h : KpE a x)
    (himp : implements (x.s.tasks.getD ti default) = false) (hs : ¬ Unstarted (x.s.tasks.getD ti default)) :
    OptH (KpE a) (engineReturnAttested x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnAttested
  dsimp only
  split
  · exact optH_failure_bind
  rename_i hne
  have hw : WaitReady x ti := fun _ _ => by
    by_cases hph : (x.s.tasks.getD ti default).passedHead = ""
    · exact Or.inr ⟨himp, failHeld_of_failed (by simpa [List.isEmpty_iff] using hne)⟩
    · exact Or.inl hph
  have h0 : KpE a (if (onMain (x.s.tasks.getD ti default) && !implements (x.s.tasks.getD ti default)) = true then x
      else _root_.ProgressLine.Workflow.engineWait x ti) := by
    split
    · exact h
    · exact KpE.engineWait h hw hs
  refine optH_bind (J := KpE a) (optH_forIn _ _ _ (KpE a) h0 fun id _ b hb =>
    optH_pure (KpE.keepCore (KpE.tellInputHead hb))) fun y hy => ?_
  refine optH_bind (J := KpE a) (optH_forIn _ _ _ (KpE a) hy fun id _ b hb => ?_) fun z hz => ?_
  · split
    · exact optH_pure hb
    split
    · exact optH_failure_bind
    · rename_i hp h0
      have h0' : lastImplementation (b.s.tasks.getD (taskIndex b.s.tasks id).1 default) ≠ 0 := by simpa using h0
      have hsP : (b.s.tasks.getD (taskIndex b.s.tasks id).1 default).state = TaskPassed := by simpa using hp
      exact optH_pure (KpE.engineEnter (KpE.arrived (KpE.put hb rfl rfl rfl rfl
        (tok_returned (hb.task _) h0' (started_of_state (by rw [hsP]; decide))))))
  · have himpz : implements (z.s.tasks.getD ti default) = false :=
      ((DoneOnly.implements_shape (hz.task ti).1).trans (DoneOnly.implements_shape (h.task ti).1).symm).trans himp
    split
    · exact optH_pure (KpE.engineRejoinAttester hz himpz (KpE.started_at h hz hs))
    · exact optH_pure hz

/-- The place a return with no named place gives a task past place 0 is past place 0. -/
theorem returnPlace_zero_ne {t : Task} (h0 : t.«at» ≠ 0) : returnPlace t 0 ≠ 0 := by
  unfold returnPlace
  split
  · rename_i h; exact absurd h (by decide)
  · dsimp only
    split
    · rename_i h; simpa using h
    · exact h0

/-- The engine's return of the work of the task at `ti`, which stands past place 0 (its round is open at a step). -/
theorem KpE.engineReturnWork {a x : Stepping} {ti : Nat} {row : Row} (h : KpE a x)
    (h0 : (x.s.tasks.getD ti default).«at» ≠ 0) : OptH (KpE a) (engineReturnWork x ti row) := by
  unfold _root_.ProgressLine.Workflow.engineReturnWork
  dsimp only
  split
  · rename_i hg
    simp only [Bool.and_eq_true, Bool.not_eq_true'] at hg
    exact KpE.engineReturnAttested h hg.1.2 (fun hu => h0 hu.2.2)
  · exact optH_pure (KpE.engineEnter (KpE.arrived (KpE.put h rfl rfl rfl rfl
      (tok_back (h.task ti) rfl rfl rfl rfl (fun hS => returnPlace_le hS.1 fun h0 => absurd h0 (by decide))
        (fun hu => h0 hu.2.2) (returnPlace_zero_ne h0)))))

/-! ### The engine's writers of evidence and its round -/

theorem rjr_core (x : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    (engineRejectionReturnsWork x t row failed other).2.s.tasks = x.s.tasks ∧
    (engineRejectionReturnsWork x t row failed other).2.s.attests = x.s.attests ∧
    (engineRejectionReturnsWork x t row failed other).2.s.evidence = x.s.evidence ∧
    (engineRejectionReturnsWork x t row failed other).2.s.rows = x.s.rows := by
  unfold _root_.ProgressLine.Workflow.engineRejectionReturnsWork
  simp only [Id.run_pure, Id.run_bind]
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl, rfl⟩

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message alone
(`engineRejectionReturnsWork`), which keeps the anchor. -/
theorem HK.engineRejectionReturnsWork {x : Stepping} {t : Task} {row : Row} {failed : List String} {other : Nat}
    (h : HK x) : HK (engineRejectionReturnsWork x t row failed other).2 := by
  obtain ⟨ht, ha, he, hr⟩ := rjr_core x t row failed other
  exact ⟨by rw [ht]; exact h.1, heads_update h.2.1 hr ht he ha, startsKept_of_tasks ht h.2.2⟩

/-- The engine's rejection keeps the tasks and the plan (`engineRejectedAttestation`). -/
theorem rj_frame (x : Stepping) (t : Task) (row : Row) (other : Nat) :
    (engineRejectedAttestation x t row other).2.s.tasks = x.s.tasks ∧
      (engineRejectedAttestation x t row other).2.s.attests = x.s.attests := by
  unfold _root_.ProgressLine.Workflow.engineRejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · split
    · exact ⟨rfl, rfl⟩
    · exact ⟨(rjr_core _ _ _ _ _).1, (rjr_core _ _ _ _ _).2.1⟩
  split
  · exact ⟨rfl, rfl⟩
  split
  · refine bind_forIn_opt (c := (false, x)) (init := (none, ()))
      (Q := fun d : Bool × Stepping => d.2.s.tasks = x.s.tasks ∧ d.2.s.attests = x.s.attests) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp]
      · exact ⟨(rjr_core _ _ _ _ _).1, (rjr_core _ _ _ _ _).2.1⟩
      · exact ⟨rfl, rfl⟩
  repeat' split
  all_goals first
    | exact ⟨rfl, rfl⟩
    | exact ⟨(rjr_core _ _ _ _ _).1, (rjr_core _ _ _ _ _).2.1⟩

/-- The engine's rejection writes one row, a fail, or the refusal's told mark and message
(`engineRejectedAttestation`), which keeps the anchor. -/
theorem HK.engineRejectedAttestation {x : Stepping} {t : Task} {row : Row} {other : Nat} (h : HK x) :
    HK (engineRejectedAttestation x t row other).2 := by
  unfold _root_.ProgressLine.Workflow.engineRejectedAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · split
    · exact h
    · exact HK.engineRejectionReturnsWork h
  split
  · exact h
  split
  · refine bind_forIn_opt (c := (false, x)) (init := (none, ())) (Q := fun d : Bool × Stepping => HK d.2)
      _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first | exact Or.inr rfl | exact Or.inl rfl | exact hb
    · rintro p (hp | hp) <;> simp only [hp]
      · exact HK.engineRejectionReturnsWork h
      · exact h
  repeat' split
  all_goals first
    | exact h
    | exact HK.engineRejectionReturnsWork h
    | exact HK.put' (HK.engineRejectionReturnsWork h)
        (fun _ _ _ => Or.inr (show (VerdictFail : String) ≠ VerdictPass by decide))

theorem pullRound_approved' {at_ : Core.Time} {row : Row} {d : ReviewDecision} {pr : Option PullRequest}
    {own : Bool} (h : (pullRound at_ row d pr own).outcome = .roundApproved) :
    d.state = DecisionApproved ∧ d.head ≠ "" := by
  have key : ∀ p : PullRequest, (d.state == DecisionApproved && approvalStands p d.head) = true →
      d.state = DecisionApproved ∧ d.head ≠ "" := fun p hx => by
    have h1 : d.state = DecisionApproved := by
      simp only [Bool.and_eq_true, beq_iff_eq] at hx
      exact hx.1
    refine ⟨h1, fun he => ?_⟩
    simp [approvalStands, he] at hx
  unfold pullRound at h
  dsimp only at h
  repeat' split at h
  all_goals first
    | (cases h; done)
    | exact key _ (by assumption)

/-- An approved engine round approves on the reviewer's row's own decision, at a head. -/
theorem engineReviewRound_approved {s : State} {t : Task} {row : Row} {at_ : Core.Time}
    (h : (engineReviewRound s t row at_).outcome = .roundApproved) :
    row.decision.state = DecisionApproved ∧ row.decision.head ≠ "" := by
  revert h
  unfold _root_.ProgressLine.Workflow.engineReviewRound
  dsimp only
  split
  · intro h; cases h
  · split
    all_goals
      split
      · intro h; simp only [Id.run_pure] at h; exact pullRound_approved' h
      · refine bind_forIn_inv (P := fun p : Option Round × Round × Nat =>
            (∀ v, p.1 = some v → v.outcome = .roundRejected) ∧
              (p.2.1.outcome = .roundApproved → row.decision.state = DecisionApproved ∧ row.decision.head ≠ ""))
          (Q := fun v : Round => v.outcome = .roundApproved →
            row.decision.state = DecisionApproved ∧ row.decision.head ≠ "")
          _ _ _ _ ⟨fun v hv => (by cases hv), fun h => pullRound_approved' h⟩ ?_ ?_
        · intro other b hb
          split
          · exact ⟨fun v hv => (by cases hv), hb.2⟩
          · split
            · rename_i hrej
              refine ⟨fun v hv => ?_, hb.2⟩
              cases hv
              simpa using hrej
            · split
              · rename_i hc
                refine ⟨fun v hv => (by cases hv), fun ho => ?_⟩
                exfalso
                have ho' : (pullRound at_ row other.decision (some other) false).outcome = .roundApproved := ho
                rw [ho'] at hc
                simp at hc
              · exact ⟨fun v hv => (by cases hv), hb.2⟩
        · rintro ⟨o, r, i⟩ ⟨h1, h2⟩
          cases o with
          | none => exact h2
          | some v =>
            intro hv
            rw [show (Id.run (pure v : Id Round)) = v from rfl, h1 v rfl] at hv
            cases hv

/-- A loaded task whose engine round is open runs (`ProgressWrites.running_of_open`, copied). -/
theorem running_of_open {t : Task} (ho : reviewRoundOpen t = true) (hl : LoadedState t) :
    t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true := by
  unfold reviewRoundOpen at ho
  rcases Bool.or_eq_true_iff.mp ho with hs | hr
  · have hs : engineStanding t = Reviewing := by simpa using hs
    unfold engineStanding enginePhaseAt at hs
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at hs
    rcases hl with h | h | h | h <;> rw [h] at hs
    · refine ⟨h, ?_⟩
      cases ok
      · simp (config := { decide := true }) at hs
      · rfl
    all_goals simp (config := { decide := true }) at hs
  · unfold engineReviewerRunsAt at hr
    rcases hst : stepAt t t.«at» with ⟨step, ok⟩
    rw [hst] at hr
    simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq] at hr
    obtain ⟨⟨⟨⟨hok, -⟩, -⟩, hs⟩, -⟩ := hr
    rcases hs with hs | hs
    · exact ⟨hs, hok⟩
    · rcases hl with h | h | h | h <;> rw [h] at hs <;> exact absurd hs (by decide)

/-- An engine round that rejects or approves is open (`ProgressWrites.open_of_outcome`, copied). -/
theorem open_of_outcome {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome = .roundRejected ∨
      (engineReviewRound s t row at').outcome = .roundApproved) : reviewRoundOpen t = true := by
  cases hn : reviewRoundOpen t
  · have hd : engineReviewRound s t row at' = default := by
      unfold _root_.ProgressLine.Workflow.engineReviewRound
      simp [hn]
    rw [hd] at h
    rcases h with h | h <;> exact absurd h (by decide)
  · rfl

theorem lt_of_running {l : List Task} {i : Nat} (h : (l.getD i default).state = TaskRunning) : i < l.length := by
  refine Classical.byContradiction fun hn => ?_
  rw [getD_default_of_le (by omega)] at h
  exact absurd h (by decide)

/-- **The engine's settle of a review round keeps the anchor**, its task loaded: a rejection writes a fail and
returns the work (the task waits on its own fail off main, and is rejoined on main: `KpE.engineReturnWork`), an approval
writes passes and moves the task on at the decision's head (`KpE.engineMoveOn`), a stuck round writes rows, linked
decisions and the engine's tells. -/
theorem HK.engineSettleReview {x : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : HK x) (hl : LoadedState (x.s.tasks.getD ti default)) :
    OptH HK (engineSettleReview x ti row before said answered) := by
  have hxK := h.kpe
  have hrun : (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).outcome = .roundRejected ∨
      (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).outcome = .roundApproved →
      (x.s.tasks.getD ti default).state = TaskRunning :=
    fun ho => (running_of_open (open_of_outcome ho) hl).1
  have hokr : (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).outcome = .roundRejected ∨
      (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).outcome = .roundApproved →
      (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true :=
    fun ho => (running_of_open (open_of_outcome ho) hl).2
  have heR := rj_frame x (x.s.tasks.getD ti default) row
    (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).other
  have hR := HK.engineRejectedAttestation (t := x.s.tasks.getD ti default) (row := row)
    (other := (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).other) h
  have heA := (approveAttestation_shape x (x.s.tasks.getD ti default) row).1
  have hA : ti < x.s.tasks.length → HK (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    fun hti => HK.approveAttestation h (Rows.getD_mem hti)
  have hAw := fun (h' : (Workflow.approveAttestation x (x.s.tasks.getD ti default) row).1 = true) hin =>
    approve_wait (x := x) (t := x.s.tasks.getD ti default) (row := row) h' hin
  unfold _root_.ProgressLine.Workflow.engineSettleReview
  dsimp only
  generalize _root_.ProgressLine.Workflow.engineRejectedAttestation x (x.s.tasks.getD ti default) row
    (engineReviewRound x.s (x.s.tasks.getD ti default) row x.«at»).other = RJ at heR hR ⊢
  generalize Workflow.approveAttestation x (x.s.tasks.getD ti default) row = AP at heA hA hAw ⊢
  obtain ⟨rready, rst⟩ := RJ
  obtain ⟨aready, ast⟩ := AP
  dsimp only at heR hR heA hA hAw ⊢
  refine optH_dite (fun hrj => ?_) (fun hrj => ?_)
  · have h0 : (x.s.tasks.getD ti default).«at» ≠ 0 := ne_zero_of_stepOk (hokr (Or.inl (by simpa using hrj)))
    refine optH_dite (fun _ => ?_) (fun _ => ?_)
    · refine optH_dite (fun _ => ?_) (fun _ => ?_)
      · exact optH_pure hR
      · exact optH_mono (KpE.engineReturnWork hR.kpe (by rw [heR.1]; exact h0)) fun y hy => hy.hk
    · exact optH_mono (KpE.engineReturnWork hxK h0) fun y hy => hy.hk
  · refine optH_dite (fun hap => ?_) (fun _ => ?_)
    · have hr := hrun (Or.inr (by simpa using hap))
      have hA' := hA (lt_of_running hr)
      refine optH_dite (fun _ => ?_) (fun hnr => ?_)
      · exact optH_pure hA'
      · have hready : aready = true := by simpa using hnr
        have hrow := (engineReviewRound_approved (by simpa using hap)).2
        have hT : ast.s.tasks = x.s.tasks := by rw [heA.2]
        refine optH_mono (KpE.engineMoveOn hA'.kpe hrow ?_
          (by rw [hT]; exact hokr (Or.inr (by simpa using hap))) (by rw [hT]; exact notCarried_running hr))
          fun y hy => hy.hk
        intro _ hS hw
        right
        rw [hT] at hw ⊢
        by_cases hin : attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» = []
        · rintro ⟨id, hid, -⟩
          have e : attestedInputs ast.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» =
              attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» := by
            rw [heA.2]; rfl
          rw [e, hin] at hid
          exact List.not_mem_nil hid
        · rw [hAw hready hin] at hw
          exact absurd hw (by decide)
    · refine optH_dite (fun _ => ?_) (fun _ => ?_)
      · refine optH_dite (fun _ => ?_) (fun _ => ?_)
        · exact optH_pure (KpE.engineTellStuckMergeState hxK).hk
        · exact optH_pure (KpE.engineStuckRound hxK).hk
      · exact optH_pure h

theorem hk_fst_ite {P : State → Prop} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : P a.1)
    (hb : P b.1) : P (if c then a else b).1 := by
  split
  · exact ha
  · exact hb

theorem hk_settleMatch {P : State → Prop} {s : State} (hK : P s) {o : Option Stepping}
    (h : ∀ st, o = some st → P st.s) :
    P (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by
  cases o with
  | none => exact hK
  | some st => exact h st rfl

theorem loaded_of {y : Stepping} {s : State} {ti : Nat} (he : y.s.tasks = s.tasks)
    (hl : LoadedState (s.tasks.getD ti default)) : LoadedState (y.s.tasks.getD ti default) := by
  rw [he]; exact hl

/-- A stepping that keeps the tasks, the evidence and the plan of `s`, its rows sorted: what the handler's writes of
rows, linked pull requests and the move time leave (`ProgressSelfCoveredStep8.SameCore`'s reading for this invariant). -/
def HCore (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.evidence = s.evidence ∧ x.s.attests = s.attests ∧ RowsSorted x.s.rows

theorem HCore.of {x y : Stepping} {s : State} (h : HCore x s) (ht : y.s.tasks = x.s.tasks)
    (he : y.s.evidence = x.s.evidence) (ha : y.s.attests = x.s.attests) (hr : RowsSorted y.s.rows) : HCore y s :=
  ⟨ht.trans h.1, he.trans h.2.1, ha.trans h.2.2.1, hr⟩

theorem HCore.kept {x : Stepping} {s : State} (hK : HeadsKept s) (h : HCore x s) : HeadsKept x.s := by
  obtain ⟨ht, he, ha, hr⟩ := h
  refine ⟨hr, fun u hu => ?_, fun u hu => ?_⟩
  · rw [ha]; exact hK.2.1 u (ht ▸ hu)
  · exact waitOK_of he ha (by rw [ht]) (hK.2.2 u (ht ▸ hu)) rfl fun hw => ⟨hw, rfl, rfl⟩

theorem HCore.both {x : Stepping} {s : State} (hK : HeadsKept s) (hS : StartsKept s) (h : HCore x s) :
    HeadsKept x.s ∧ StartsKept x.s :=
  ⟨h.kept hK, startsKept_of_tasks h.1 hS⟩

theorem HCore.hk {x : Stepping} {s : State} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s)
    (hS : StartsKept s) (h : HCore x s) : HK x :=
  ⟨by rw [h.1]; exact hN, h.both hK hS⟩

/-- The settle of the round from a stepping of `s`'s core keeps the invariant and its sibling. -/
theorem settle_core {s : State} {x st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s) (hc : HCore x s)
    (hl : LoadedState (s.tasks.getD ti default))
    (hst : engineSettleReview x ti row before said answered = some st) : HeadsKept st.s ∧ StartsKept st.s :=
  (HK.engineSettleReview (hc.hk hN hK hS) (loaded_of hc.1 hl) st hst).2

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler keeps the invariant and its sibling** (`EngineWrite.reviewHandler`), its task
loaded: each exit is the state it read, a stepping its writes of rows, linked pull requests and the move time reach
(`HCore`), or the settle of the round from one (`HK.engineSettleReview`). The proof follows
`ProgressSelfCoveredStep8.reviewHandler_frame`. -/
theorem write_reviewHandler {s : State} {at_ : Core.Time} {v : ReviewFact} (hN : (s.tasks.map (·.id)).Nodup)
    (hK : HeadsKept s) (hS : StartsKept s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    HeadsKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 ∧ StartsKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by
  unfold _root_.ProgressLine.Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x at hl
  obtain ⟨ti, found⟩ := x
  dsimp only at hl
  generalize hb : ({ s := s, effects := [], «at» := at_ } : Stepping) = b
  have hbs : b.s = s := by rw [← hb]
  have hC : HCore b s := by rw [HCore, hbs]; exact ⟨rfl, rfl, rfl, hK.1⟩
  dsimp only [Id.run, pure, bind]
  have hC2 : HCore (seeReview b v) s := by
    unfold _root_.ProgressLine.Workflow.seeReview
    split
    · exact hC.of rfl rfl rfl hC.2.2.2
    · exact hC
  generalize seeReview b v = b2 at hC2
  have hr : RowsSorted b.s.rows := hC.2.2.2
  have hr2 : RowsSorted b2.s.rows := hC2.2.2.2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  cases found
  · simp only [Bool.not_false, Bool.true_or, ↓reduceIte]
    exact ⟨hK, hS⟩
  · repeat' (first
      | with_reducible refine hk_fst_ite (P := fun s => HeadsKept s ∧ StartsKept s) ?_ ?_
      | refine hk_settleMatch (P := fun s => HeadsKept s ∧ StartsKept s) ⟨hK, hS⟩
          fun st hst => settle_core hN hK hS ?_ hl hst)
    all_goals first
      | with_reducible exact ⟨hK, hS⟩
      | with_reducible exact hC.both hK hS
      | with_reducible exact hC2.both hK hS
      | with_reducible exact hC
      | with_reducible exact hC2
      | with_reducible exact hC.of rfl rfl rfl hr
      | with_reducible exact hC2.of rfl rfl rfl hr2
      | with_reducible exact hC.of rfl rfl rfl (rowsSorted_putRow hr _)
      | with_reducible exact hC2.of rfl rfl rfl (rowsSorted_putRow hr2 _)
      | with_reducible exact (hC.of rfl rfl rfl hr).both hK hS
      | with_reducible exact (hC2.of rfl rfl rfl hr2).both hK hS
      | with_reducible exact (hC.of rfl rfl rfl (rowsSorted_putRow hr _)).both hK hS
      | with_reducible exact (hC2.of rfl rfl rfl (rowsSorted_putRow hr2 _)).both hK hS

/-- **The engine's settle of a task's review round keeps the invariant** (`EngineWrite.roundSettle`), its task loaded;
where the settle errs it writes nothing. -/
theorem write_roundSettle {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hN : (s.tasks.map (·.id)).Nodup) (hK : HeadsKept s) (hS : StartsKept s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    HeadsKept (roundSettle s at_ task before said answered).1 ∧
      StartsKept (roundSettle s at_ task before said answered).1 := by
  unfold roundSettle
  generalize hx : taskIndex s.tasks task = x at hl
  obtain ⟨ti, found⟩ := x
  dsimp only at hl ⊢
  cases found
  · exact ⟨hK, hS⟩
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i st hst
      exact (HK.engineSettleReview (x := { s := s, effects := [], «at» := at_ }) ⟨hN, hK, hS⟩ hl st hst).2
    · exact ⟨hK, hS⟩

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
      HeadsKept (reviewFact onMainReviewing 200 ReviewHandler.changesRequested) := by
  refine ⟨by heads_inv_dec (fun x => if x = "m" then 1 else 0), by decide +kernel, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel⟩
  exact EngineWrite.reviewHandler _ _ _ (by decide +kernel)
    (by unfold RoundFresh; dsimp only; intro _ _ _ himpl; exact absurd himpl (by decide +kernel)) (by decide +kernel)


/-! ## Every write, every act list, every fact and every run -/

/-! ## The engine's writes on `infra-6532/progress-b` (FactNext's `EngineWrite`)

Each write keeps the tasks' passed heads where they were recorded. The rows of a state after a write are the loader's,
sorted (`corerun/workflowcore/load.go:439-441`): every write lemma takes `RowsSorted s'.rows` as the loader contract
(ProgressProof's `LoaderContract`, to come). -/

/-- A write that keeps the tasks, the evidence and the plan keeps the invariant, its rows sorted. -/
theorem heads_rows {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows) (ht : s'.tasks = s.tasks)
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by
  refine ⟨hr, fun u hu => ?_, fun u hu => ?_⟩
  · rw [ha]; exact h.2.1 u (ht ▸ hu)
  · exact waitOK_of he ha (by rw [ht]) (h.2.2 u (ht ▸ hu)) rfl fun hw => ⟨hw, rfl, rfl⟩

/-- A write of one task at `i`, of its shape, that keeps the rule and waits as `WaitOK` reads it, its rows sorted. -/
theorem heads_setTask {s s' : State} {i : Nat} {T : Task} (h : HeadsKept s) (hr : RowsSorted s'.rows)
    (ht : s'.tasks = s.tasks.set i T) (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests)
    (hsh : shape T = shape (s.tasks.getD i default)) (hG : Good s.attests T) (hW : WaitOK s T) : HeadsKept s' := by
  have hk := heads_withTask h hsh hG hW
  refine heads_rows (s := withTask s i T) hk hr ?_ he ha
  rw [ht]; rfl

/-- A write of the tasks that keeps each task's shape, place, state and passed head and makes no task wait for its
attestation, its evidence, plan and rows sorted. -/
theorem heads_carry {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, shape (s'.tasks.getD k default) = shape (s.tasks.getD k default) ∧
      (s'.tasks.getD k default).«at» = (s.tasks.getD k default).«at» ∧
      (s'.tasks.getD k default).state = (s.tasks.getD k default).state ∧
      (s'.tasks.getD k default).passedHead = (s.tasks.getD k default).passedHead ∧
      ((s'.tasks.getD k default).wait = WaitAttestation → (s.tasks.getD k default).wait = WaitAttestation)) :
    HeadsKept s' := by
  have hS : s'.tasks.map shape = s.tasks.map shape := by
    refine List.ext_getElem (by simp [hl]) fun k h1 h2 => ?_
    have := (hk k (by simpa using h2)).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
      List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at this
    simpa using this
  refine ⟨hr, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem hu
    have hk2 : k < s.tasks.length := by omega
    obtain ⟨h1, h2, h3, h4, -⟩ := hk k hk2
    rw [ha, show s'.tasks[k] = s'.tasks.getD k default by simp [List.getD_eq_getElem?_getD, hk']]
    exact good_of (good_getD h k) (shape_eq h1).2.2 h2 h4 (fun hsp => by
      unfold stepsPassed at hsp ⊢; rw [h3] at hsp; exact hsp)
      (fun hnc => Or.inl (notCarried_of (fun hd => by unfold isDone at hd ⊢; rw [h3]; exact hd) (shape_eu h1) hnc))
  · obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem hu
    have hk2 : k < s.tasks.length := by omega
    obtain ⟨h1, h2, -, h4, h5⟩ := hk k hk2
    rw [show s'.tasks[k] = s'.tasks.getD k default by simp [List.getD_eq_getElem?_getD, hk']]
    exact waitOK_of he ha hS (waitOK_getD h k) h1 fun hW => ⟨h5 hW, h2, h4⟩

theorem clearHandoff_core (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).evidence = s.evidence ∧
      (clearHandoff s i).attests = s.attests := by
  unfold clearHandoff
  dsimp only
  split
  · exact ⟨rfl, rfl, rfl⟩
  · split <;> exact ⟨rfl, rfl, rfl⟩

theorem moveWrite_core (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (moveWrite s i t merger).tasks = s.tasks.set i t ∧ (moveWrite s i t merger).evidence = s.evidence ∧
      (moveWrite s i t merger).attests = s.attests := by
  unfold moveWrite
  dsimp only
  split
  · obtain ⟨h1, h2, h3⟩ := clearHandoff_core
      (if t.state = TaskVerifying then { withTask s i t with mergerOwed := merger } else withTask s i t) i
    rw [h1, h2, h3]
    split <;> exact ⟨rfl, rfl, rfl⟩
  · split <;> exact ⟨rfl, rfl, rfl⟩

/-! ### Each write -/

theorem writeB_readAnswer {s : State} (h : HeadsKept s) (i : Nat) (inputs : List Input) :
    HeadsKept (withTask s i { taskAt s i with
      joinedInputs := PullHeadRules.answered (taskAt s i) inputs,
      readCompared := (readInputs s (taskAt s i)).1, readComparedKnown := true }) :=
  heads_withTask h rfl (good_of (good_getD h i) rfl rfl rfl id)
    (waitOK_of rfl rfl rfl (waitOK_getD h i) rfl fun hw => ⟨hw, rfl, rfl⟩)

theorem writeB_joinAnswer {s : State} (h : HeadsKept s) (i : Nat) (head : String) (inputs : List Input)
    (blocked : Bool) :
    HeadsKept (withTask s i { taskAt s i with
      wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }) :=
  heads_withTask h rfl (good_of (good_getD h i) rfl rfl rfl id)
    (waitOK_noWait (show ("" : String) ≠ WaitAttestation by decide))

theorem writeB_joinAgain {s : State} (h : HeadsKept s) (i : Nat) :
    HeadsKept (withTask s i { taskAt s i with joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) :=
  heads_withTask h rfl (good_of (good_getD h i) rfl rfl rfl id)
    (waitOK_of rfl rfl rfl (waitOK_getD h i) rfl fun hw => ⟨hw, rfl, rfl⟩)

theorem writeB_joinUnqueue {s : State} (h : HeadsKept s) (i : Nat) :
    HeadsKept (withTask s i { taskAt s i with joinUnqueued := true }) :=
  heads_withTask h rfl (good_of (good_getD h i) rfl rfl rfl id)
    (waitOK_of rfl rfl rfl (waitOK_getD h i) rfl fun hw => ⟨hw, rfl, rfl⟩)

/-- A step's pass records its head, never empty where it is the passed head (`EngineWrite.passHead`). -/
theorem writeB_passHead {s : State} (h : HeadsKept s) (i : Nat) (head : String) (passed : Bool)
    (hw : (taskAt s i).wait ≠ WaitAttestation) (hne : passed = true → head ≠ "") :
    HeadsKept (withTask s i { taskAt s i with
      joinedHead := head, passedHead := if passed then head else (taskAt s i).passedHead }) := by
  refine heads_withTask h rfl ?_ (waitOK_noWait hw)
  intro ha hS hP hnc
  show (if passed then head else (taskAt s i).passedHead) ≠ ""
  cases passed
  · exact good_getD h i ha hS hP (notCarried_of (fun h => h) rfl hnc)
  · exact hne rfl

/-- A task's wait for its attestation, carrying a head or a fail of its own (`EngineWrite.waitAttest`). -/
theorem writeB_waitAttest {s : State} (h : HeadsKept s) (i : Nat) (ra : List AgentOccupant)
    (hn : (taskAt s i).passedHead ≠ "") :
    HeadsKept { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } := by
  have hk := heads_withTask (i := i) (T := { taskAt s i with wait := WaitAttestation }) h rfl
    (good_of (good_getD h i) rfl rfl rfl id) (fun _ _ _ => Or.inl hn)
  exact heads_rows hk hk.1 rfl rfl rfl

/-- The start of a ready task that joins its needs (`EngineWrite.readyJoin`). -/
theorem writeB_readyJoin {s : State} (h : HeadsKept s) (i : Nat) (hR : ReadyAt s i)
    (hr : RowsSorted (joinStart s i).rows) : HeadsKept (joinStart s i) := by
  have hu : Unstarted (taskAt s i) := hR.2.1
  obtain ⟨h1, h2, h3⟩ := clearHandoff_core (withTask s i { taskAt s i with
    «at» := 1, wait := WaitJoin, joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) i
  refine heads_setTask (i := i) h hr h1 h2 h3 rfl ?_ (waitOK_noWait (show WaitJoin ≠ WaitAttestation by decide))
  intro _ hS hP
  rcases hP with hsp | hpr
  · exact absurd hsp (by show ¬ stepsPassed (taskAt s i) = true; unfold stepsPassed; rw [hu.1]; decide)
  · exact absurd hpr (not_pastRecord_low hS (show (1 : Int64).toInt ≤ 1 by decide))

/-- The engine's move, keeping the head its pass recorded (`EngineWrite.engineMove`). -/
theorem writeB_engineMove {s : State} {i : Nat} {t : Task} {merger : Bool} {ra : List AgentOccupant}
    (h : HeadsKept s)
    (ht : t = { taskAt s i with
      «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
      passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hw : t.wait = "") (hn : Good s.attests t)
    (hr : RowsSorted { moveWrite s i t merger with runningAgents := ra }.rows) :
    HeadsKept { moveWrite s i t merger with runningAgents := ra } := by
  obtain ⟨h1, h2, h3⟩ := moveWrite_core s i t merger
  have hsh : shape t = shape (s.tasks.getD i default) := by
    rw [ht]; rfl
  exact heads_setTask h hr h1 h2 h3 hsh hn (waitOK_noWait (by rw [hw]; decide))

/-- GitHub's state (`EngineWrite.gitHub`): each task's shape, place, state, wait and passed head kept. -/
theorem writeB_gitHub {s s' : State} (h : HeadsKept s) (hG : GitHubWrite s s') (hr : RowsSorted s'.rows) :
    HeadsKept s' := by
  obtain ⟨-, -, htl, htk, hs⟩ := hG
  have he : s'.evidence = s.evidence := by rw [hs]
  have ha : s'.attests = s.attests := by rw [hs]
  refine heads_carry h hr he ha htl fun k hk => ?_
  obtain ⟨e, -⟩ := htk k hk
  show shape (taskAt s' k) = _ ∧ (taskAt s' k).«at» = _ ∧ (taskAt s' k).state = _ ∧ (taskAt s' k).passedHead = _ ∧
    ((taskAt s' k).wait = _ → _)
  rw [e]
  exact ⟨rfl, rfl, rfl, rfl, id⟩

/-- The ancestry read (`EngineWrite.ancestry`): each task's shape, place, state, wait and passed head kept. -/
theorem writeB_ancestry {s : State} {tasks : List Task} (h : HeadsKept s) (hA : AncestryWrite s tasks) :
    HeadsKept { s with tasks } := by
  obtain ⟨htl, htk⟩ := hA
  refine heads_carry h h.1 rfl rfl htl fun k hk => ?_
  obtain ⟨e, -⟩ := htk k (by omega)
  show shape (tasks.getD k default) = _ ∧ _
  rw [e]
  exact ⟨rfl, rfl, rfl, rfl, id⟩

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
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by
  refine heads_carry h hr he ha htl fun k hk => ?_
  have e := htk k hk
  show shape (taskAt s' k) = _ ∧ (taskAt s' k).«at» = _ ∧ (taskAt s' k).state = _ ∧ (taskAt s' k).passedHead = _ ∧
    ((taskAt s' k).wait = _ → _)
  rw [e]
  refine ⟨rfl, rfl, rfl, rfl, fun hw => ?_⟩
  dsimp only at hw
  split at hw
  · exact absurd hw (by decide)
  · exact hw

/-- A member's clear: each task's own pull request emptied or kept open (`EngineWrite.treeClear`). -/
theorem writeB_treeClear {s s' : State} (h : HeadsKept s) (hr : RowsSorted s'.rows)
    (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (he : s'.evidence = s.evidence) (ha : s'.attests = s.attests) : HeadsKept s' := by
  refine heads_carry h hr he ha htl fun k hk => ?_
  rcases htk k hk with e | ⟨-, e⟩ <;>
  · show shape (taskAt s' k) = _ ∧ (taskAt s' k).«at» = _ ∧ (taskAt s' k).state = _ ∧
      (taskAt s' k).passedHead = _ ∧ ((taskAt s' k).wait = _ → _)
    rw [e]
    exact ⟨rfl, rfl, rfl, rfl, id⟩

/-- A new generation with no plan rows: the plan does not attest (`EngineWrite.newRun`). -/
theorem writeB_newRun {s' : State} (hr : RowsSorted s'.rows) (ha : s'.attests = false) : HeadsKept s' :=
  ⟨hr, fun _ _ h => absurd (ha.symm.trans h) (by decide), fun _ _ h => absurd (ha.symm.trans h) (by decide)⟩

/-- The default plan a closed issue takes: one task at place 0 (`EngineWrite.defaultPlanAtClose`). -/
theorem writeB_defaultPlan {s : State} (line : List LineStep) (hr : RowsSorted s.rows) :
    HeadsKept { s with
      tasks := [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }] } := by
  refine ⟨hr, fun u hu => ?_, fun u hu => ?_⟩
  · simp only [List.mem_singleton] at hu
    subst hu
    exact good_unstarted ⟨rfl, rfl, rfl⟩
  · simp only [List.mem_singleton] at hu
    subst hu
    exact waitOK_noWait (show ("" : String) ≠ WaitAttestation by decide)

/-- The run's start recorded, no task passed (`EngineWrite.runStarted`). -/
theorem writeB_runStarted {s : State} {tasks : List Task} (hr : RowsSorted s.rows)
    (htl : tasks.length = s.tasks.length)
    (htk' : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨ t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧
      phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging) : HeadsKept { s with attests := true, tasks } := by
  have htk : ∀ k, k < s.tasks.length →
      tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } := fun k hk => (htk' k hk).1
  have hn : ∀ t ∈ s.tasks, stepsPassed t = false ∧ t.wait ≠ WaitAttestation := by
    intro t ht
    rcases hat t ht with hu | ⟨-, hst, hw, -, -⟩
    · exact ⟨by unfold stepsPassed; rw [hu.1]; rfl, by rw [hu.2.1]; decide⟩
    · exact ⟨by unfold stepsPassed; rw [hst]; rfl, hw⟩
  refine ⟨hr, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hu
    have hk2 : k < s.tasks.length := by have hk' : k < tasks.length := hk; omega
    have e := htk k hk2
    have hget : tasks[k] = tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
    rw [hget]
    have hmem : taskAt s k ∈ s.tasks := Rows.getD_mem hk2
    obtain ⟨hsp, -⟩ := hn _ hmem
    intro _ hS hP
    rcases hP with h1 | h1
    · rw [e] at h1
      exact absurd h1 (by show ¬ stepsPassed (taskAt s k) = true; rw [hsp]; decide)
    · refine absurd h1 (not_pastRecord_low hS ?_)
      rw [e]
      show (taskAt s k).«at».toInt ≤ 1
      rcases hat _ hmem with h0 | ⟨h0, -⟩
      · rw [h0.2.2]; decide
      · rw [h0]; decide
  · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hu
    have hk2 : k < s.tasks.length := by have hk' : k < tasks.length := hk; omega
    have e := htk k hk2
    have hget : tasks[k] = tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
    rw [hget]
    refine waitOK_noWait ?_
    rw [e]
    exact (hn _ (Rows.getD_mem hk2)).2

/-! ### A version of the plan -/

/-- The steps a version adds after a started task's line are its retro and its merge. -/
def AddsEnd (t t' : Task) : Prop :=
  t.line <+: t'.line ∧ ∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging

theorem addsEnd_getD {t t' : Task} (h : AddsEnd t t') {k : Nat} (hk : k < t.line.length) :
    t'.line.getD k default = t.line.getD k default := by
  obtain ⟨rest, hrest⟩ := h.1
  rw [← hrest, List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_append_left hk]

theorem addsEnd_mem {t t' : Task} (h : AddsEnd t t') {st : LineStep} (hs : st ∈ t.line) : st ∈ t'.line := by
  obtain ⟨rest, hrest⟩ := h.1
  rw [← hrest]; exact List.mem_append_left _ hs

/-- A step of the version's line past the started line stands at no step place. -/
theorem addsEnd_unplaced {t t' : Task} (h : AddsEnd t t') {k : Nat} (hk1 : t.line.length ≤ k)
    (hk2 : k < t'.line.length) : stepPlaced (t'.line.getD k default) = false := by
  have hmem : t'.line.getD k default ∈ t'.line.drop t.line.length := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk2, Option.getD_some]
    have : t'.line[k] = (t'.line.drop t.line.length)[k - t.line.length]'(by simp; omega) := by
      simp [List.getElem_drop, Nat.add_sub_cancel' hk1]
    rw [this]; exact List.getElem_mem _
  rcases h.2 _ hmem with hp | hp <;> (unfold stepPlaced; rw [hp]; decide)

theorem implements_addsEnd {t t' : Task} (h : AddsEnd t t') (hS : Shape t') : implements t' = implements t := by
  unfold implements
  obtain ⟨rest, hrest⟩ := h.1
  have hr : rest.any (fun step => step.implements) = false := by
    rw [List.any_eq_false]
    intro st hst hi
    have hmem : st ∈ t'.line := by rw [← hrest]; exact List.mem_append_right _ hst
    obtain ⟨-, hR, hM⟩ := hS.2.1 st hmem hi
    have hd : st ∈ t'.line.drop t.line.length := by rw [← hrest, List.drop_left]; exact hst
    rcases h.2 st hd with hp | hp
    · exact hR hp
    · exact hM hp
  rw [← hrest, List.any_append, hr, Bool.or_false]

theorem shape_of_addsEnd {t t' : Task} (h : AddsEnd t t') (hS : Shape t') : Shape t := by
  obtain ⟨hN, hI, hA, hF, hH, hP⟩ := hS
  have hlen : t.line.length ≤ t'.line.length := h.1.length_le
  refine ⟨by omega, fun st hs => hI st (addsEnd_mem h hs), fun st hs => hA st (addsEnd_mem h hs), ?_, ?_,
    fun st hs => hP st (addsEnd_mem h hs)⟩
  · intro k hk hp j hj
    rw [← addsEnd_getD h (by omega)]
    rw [← addsEnd_getD h hk] at hp
    exact hF k (by omega) hp j hj
  · obtain ⟨j, hj, hp⟩ := hH
    by_cases hjt : j < t.line.length
    · exact ⟨j, hjt, by rw [← addsEnd_getD h hjt]; exact hp⟩
    · rw [addsEnd_unplaced h (by omega) hj] at hp; exact absurd hp (by decide)

theorem pastRecord_of_addsEnd {t t' : Task} (h : AddsEnd t t') (hS : Shape t') {p : Int64}
    (hp : PastRecord t' p) : PastRecord t p := by
  intro j hj hr
  have hlen : t.line.length ≤ t'.line.length := h.1.length_le
  refine hp j (by omega) ⟨fun hi => ?_, fun hi => ?_⟩
  · rw [addsEnd_getD h hj]; exact hr.1 (by rw [← implements_addsEnd h hS]; exact hi)
  · rw [addsEnd_getD h hj]; exact hr.2 (by rw [← implements_addsEnd h hS]; exact hi)

/-- A started task the version keeps, its line ending in its retro and merge alone, keeps the rule. -/
theorem good_of_addsEnd {a : Bool} {t t' : Task} (hG : Good a t) (h : AddsEnd t t')
    (he : t' = { t with line := t'.line }) : Good a t' := by
  intro ha hS hP hnc
  rw [he]
  refine hG ha (shape_of_addsEnd h hS) ?_ (notCarried_of (T' := t') (fun hd => by rw [he]; exact hd) (by rw [he]) hnc)
  rcases hP with hsp | hpr
  · left; rw [he] at hsp; exact hsp
  · right
    have := pastRecord_of_addsEnd h hS hpr
    rwa [he] at this

/-! ### A version keeps the inputs an attester's walk reads

An attester that has started walks its needs (`implementationInputs`) only through tasks that started
(`NeedsStarted`), each of which a version keeps with its needs, and with its implementing (its added retro and merge
implement nothing, `Rows.ImplementsAtSteps`); so the walk over the version's tasks finds what it found. The walk's
fuel differs between the two lists; `unseen` bounds the depth either fuel has to cover. -/

/-- The list without its repeats. -/
def dedupS : List String → List String
  | [] => []
  | x :: xs => if x ∈ dedupS xs then dedupS xs else x :: dedupS xs

theorem mem_dedupS {l : List String} {x : String} : x ∈ dedupS l ↔ x ∈ l := by
  induction l with
  | nil => simp [dedupS]
  | cons y ys ih =>
    unfold dedupS
    split
    · rename_i h
      rw [ih, List.mem_cons]
      constructor
      · exact Or.inr
      · rintro (rfl | hx)
        · exact ih.1 h
        · exact hx
    · rw [List.mem_cons, ih, List.mem_cons]

theorem nodup_dedupS (l : List String) : (dedupS l).Nodup := by
  induction l with
  | nil => exact List.nodup_nil
  | cons y ys ih =>
    unfold dedupS
    split
    · exact ih
    · rename_i h
      exact List.nodup_cons.mpr ⟨h, ih⟩

/-- A list of distinct members of another is no longer. -/
theorem length_le_of_sub {l1 l2 : List String} (hnd : l1.Nodup) (hs : ∀ x ∈ l1, x ∈ l2) :
    l1.length ≤ l2.length := by
  induction l1 generalizing l2 with
  | nil => exact Nat.zero_le _
  | cons x xs ih =>
    obtain ⟨hx, hxs⟩ := List.nodup_cons.mp hnd
    have hmem : x ∈ l2 := hs x (List.mem_cons.mpr (Or.inl rfl))
    have hsub : ∀ y ∈ xs, y ∈ l2.erase x := fun y hy => by
      have hyx : y ≠ x := fun e => hx (e ▸ hy)
      exact (List.mem_erase_of_ne hyx).mpr (hs y (List.mem_cons_of_mem _ hy))
    have h1 := ih hxs hsub
    rw [List.length_erase_of_mem hmem] at h1
    have h2 : 0 < l2.length := List.length_pos_of_mem hmem
    simp only [List.length_cons]
    omega

theorem length_flatMap_needs (l : List Task) : (l.flatMap (·.needs)).length = (l.map fun u => u.needs.length).sum := by
  induction l with
  | nil => rfl
  | cons u l ih => simp only [List.flatMap_cons, List.length_append, List.map_cons, List.sum_cons, ih]

/-- The ids of `C` the walk has not seen. -/
def unseen (C seen : List String) : Nat := (C.filter (fun x => !seen.contains x)).length

theorem unseen_le (C seen : List String) : unseen C seen ≤ C.length := List.length_filter_le _ _

theorem unseen_mono (C : List String) {s1 s2 : List String} (h : ∀ x ∈ s1, x ∈ s2) :
    unseen C s2 ≤ unseen C s1 := by
  unfold unseen
  induction C with
  | nil => exact Nat.le_refl _
  | cons c cs ih =>
    have key : s1.contains c = true → s2.contains c = true := fun hc =>
      List.contains_iff_mem.mpr (h c (List.contains_iff_mem.mp hc))
    cases h2c : s2.contains c <;> cases h1c : s1.contains c
    · simp only [List.filter_cons, h2c, h1c, Bool.not_false, if_true, List.length_cons]; omega
    · exact absurd (key h1c) (by rw [h2c]; decide)
    · simp only [List.filter_cons, h2c, h1c, Bool.not_true, Bool.not_false, Bool.false_eq_true, if_false, if_true,
        List.length_cons]
      omega
    · simp only [List.filter_cons, h2c, h1c, Bool.not_true, Bool.false_eq_true, if_false]; exact ih

theorem unseen_lt_of {C s1 s2 : List String} {id : String} (h : ∀ x ∈ s1, x ∈ s2) (hid : id ∈ C) (h1 : id ∉ s1)
    (h2 : id ∈ s2) : unseen C s2 < unseen C s1 := by
  induction C with
  | nil => exact absurd hid List.not_mem_nil
  | cons c cs ih =>
    have key : s1.contains c = true → s2.contains c = true := fun hc =>
      List.contains_iff_mem.mpr (h c (List.contains_iff_mem.mp hc))
    have hmono := unseen_mono cs h
    unfold unseen at hmono ⊢
    rcases List.mem_cons.mp hid with rfl | hcs
    · have h2c : s2.contains id = true := List.contains_iff_mem.mpr h2
      have h1c : s1.contains id = false := Bool.eq_false_iff.mpr fun hc => h1 (List.contains_iff_mem.mp hc)
      simp only [List.filter_cons, h2c, h1c, Bool.not_true, Bool.not_false, Bool.false_eq_true, if_false, if_true,
        List.length_cons]
      omega
    · have ih' := ih hcs
      unfold unseen at ih'
      cases h2c : s2.contains c <;> cases h1c : s1.contains c
      · simp only [List.filter_cons, h2c, h1c, Bool.not_false, if_true, List.length_cons]; omega
      · exact absurd (key h1c) (by rw [h2c]; decide)
      · simp only [List.filter_cons, h2c, h1c, Bool.not_true, Bool.not_false, Bool.false_eq_true, if_false, if_true,
          List.length_cons]
        omega
      · simp only [List.filter_cons, h2c, h1c, Bool.not_true, Bool.false_eq_true, if_false]; exact ih'

/-- The walk only adds to the ids it has seen. -/
theorem visit_seen (a : List Task) : ∀ (fuel : Nat) (id : String) (acc : List String × List String),
    ∀ x ∈ acc.1, x ∈ (visitInputs a fuel id acc).1
  | 0, _, _ => fun _ hx => hx
  | fuel + 1, id, (seen, found) => by
    intro x hx
    unfold visitInputs
    by_cases hs : seen.contains id = true
    · simp only [hs, ↓reduceIte]; exact hx
    · simp only [hs, Bool.false_eq_true, ↓reduceIte]
      have hx' : x ∈ seen ++ [id] := List.mem_append_left _ hx
      split
      · exact hx'
      · split
        · exact hx'
        · have hfold : ∀ (l : List String) (b : List String × List String), x ∈ b.1 →
              x ∈ (l.foldl (fun acc need => visitInputs a fuel need acc) b).1 := by
            intro l
            induction l with
            | nil => intro b hb; exact hb
            | cons n l ih => intro b hb; exact ih _ (visit_seen a fuel n b x hb)
          exact hfold _ _ hx'

/-- **The walk over two lists agrees on a set `C` of ids** that both find, with the same needs and implementing, and
that is closed under the needs of a task of `C` the walk passes through, where both fuels cover the ids of `C` not yet
seen. -/
theorem visit_sim {a b : List Task} {C : List String}
    (hag : ∀ x ∈ C, ∃ ua ub, taskOf a x = (ua, true) ∧ taskOf b x = (ub, true) ∧ ub.needs = ua.needs ∧
      implements ub = implements ua)
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (fa fb : Nat) (id : String) (acc : List String × List String), id ∈ C → unseen C acc.1 < fa →
      unseen C acc.1 < fb → visitInputs a fa id acc = visitInputs b fb id acc
  | 0, _, _, _, _, h, _ => absurd h (Nat.not_lt_zero _)
  | _ + 1, 0, _, _, _, _, h => absurd h (Nat.not_lt_zero _)
  | fa + 1, fb + 1, id, (seen, found), hid, ha, hb => by
    obtain ⟨ua, ub, hta, htb, hneeds, himp⟩ := hag id hid
    change unseen C seen < fa + 1 at ha
    change unseen C seen < fb + 1 at hb
    simp only [visitInputs]
    by_cases hs : seen.contains id = true
    · simp only [hs, ↓reduceIte]
    · have hs' : seen.contains id = false := Bool.eq_false_iff.mpr hs
      have hlt : unseen C (seen ++ [id]) < unseen C seen :=
        unseen_lt_of (fun x hx => List.mem_append_left _ hx) hid (fun h => hs (List.contains_iff_mem.mpr h))
          (List.mem_append_right _ (List.mem_singleton.mpr rfl))
      simp only [hs', Bool.false_eq_true, ↓reduceIte, hta, htb, Bool.not_true]
      rw [himp, hneeds]
      by_cases hi : implements ua = true
      · simp only [hi, ↓reduceIte]
      · have hi' : implements ua = false := Bool.eq_false_iff.mpr hi
        simp only [hi', Bool.false_eq_true, ↓reduceIte]
        have hnC : ∀ n ∈ ua.needs, n ∈ C := hcl id hid ua hta hi'
        have hfold : ∀ (l : List String), (∀ n ∈ l, n ∈ C) → ∀ (c : List String × List String),
            unseen C c.1 < fa → unseen C c.1 < fb →
            l.foldl (fun acc need => visitInputs a fa need acc) c =
              l.foldl (fun acc need => visitInputs b fb need acc) c := by
          intro l
          induction l with
          | nil => intro _ c _ _; rfl
          | cons n l ih =>
            intro hl c hca hcb
            simp only [List.foldl_cons]
            have hn : n ∈ C := hl n (List.mem_cons.mpr (Or.inl rfl))
            rw [visit_sim hag hcl fa fb n c hn hca hcb]
            have hm := unseen_mono C (visit_seen b fb n c)
            exact ih (fun m hm' => hl m (List.mem_cons_of_mem _ hm')) _ (by omega) (by omega)
        exact hfold ua.needs hnC (seen ++ [id], found) (show unseen C (seen ++ [id]) < fa by omega)
          (show unseen C (seen ++ [id]) < fb by omega)

/-- The first loop of `implementationInputs` over two lists agrees, as `visit_sim` reads them. -/
theorem forIn_visit_sim {a b : List Task} {C : List String}
    (hag : ∀ x ∈ C, ∃ ua ub, taskOf a x = (ua, true) ∧ taskOf b x = (ub, true) ∧ ub.needs = ua.needs ∧
      implements ub = implements ua)
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (l : List String) (fa fb : Nat) (c : List String × List String), (∀ n ∈ l, n ∈ C) → unseen C c.1 < fa →
      unseen C c.1 < fb →
      (forIn (m := Id) l c fun need r => (pure (ForInStep.yield (visitInputs a fa need r)) : Id _)) =
        (forIn (m := Id) l c fun need r => (pure (ForInStep.yield (visitInputs b fb need r)) : Id _))
  | [], _, _, _, _, _, _ => rfl
  | n :: l, fa, fb, c, hl, hca, hcb => by
    simp only [List.forIn_cons, pure_bind]
    have hn : n ∈ C := hl n (List.mem_cons.mpr (Or.inl rfl))
    rw [visit_sim hag hcl fa fb n c hn hca hcb]
    have hm := unseen_mono C (visit_seen b fb n c)
    exact forIn_visit_sim hag hcl l fa fb _ (fun m hm' => hl m (List.mem_cons_of_mem _ hm')) (by omega) (by omega)

/-- **The walk finds only ids of a set `C` closed under the needs of a task of `C` that implements nothing.** -/
theorem visit_inC {a : List Task} {C : List String}
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (fuel : Nat) (id : String) (acc : List String × List String), id ∈ C → (∀ x ∈ acc.2, x ∈ C) →
      ∀ x ∈ (visitInputs a fuel id acc).2, x ∈ C
  | 0, _, _, _, hacc => hacc
  | fuel + 1, id, (seen, found), hid, hacc => by
    simp only [visitInputs]
    by_cases hs : seen.contains id = true
    · simp only [hs, ↓reduceIte]; exact hacc
    · simp only [hs, Bool.false_eq_true, ↓reduceIte]
      rcases hta : taskOf a id with ⟨ua, ok⟩
      cases ok
      · simp only [Bool.not_false, ↓reduceIte]; exact hacc
      · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
        by_cases hi : implements ua = true
        · simp only [hi, ↓reduceIte]
          intro x hx
          rcases List.mem_append.mp hx with h | h
          · exact hacc x h
          · rw [List.mem_singleton.mp h]; exact hid
        · have hi' : implements ua = false := Bool.eq_false_iff.mpr hi
          simp only [hi', Bool.false_eq_true, ↓reduceIte]
          have hnC := hcl id hid ua hta hi'
          have hfold : ∀ (l : List String), (∀ n ∈ l, n ∈ C) → ∀ (c : List String × List String),
              (∀ x ∈ c.2, x ∈ C) → ∀ x ∈ (l.foldl (fun acc need => visitInputs a fuel need acc) c).2, x ∈ C := by
            intro l
            induction l with
            | nil => intro _ c hc; exact hc
            | cons n l ih =>
              intro hl c hc
              simp only [List.foldl_cons]
              exact ih (fun m hm => hl m (List.mem_cons_of_mem _ hm)) _
                (visit_inC hcl fuel n c (hl n List.mem_cons_self) hc)
          exact hfold ua.needs hnC (seen ++ [id], found) hacc

/-- The first loop of `implementationInputs` finds only ids of such a set `C`. -/
theorem forIn_inC {a : List Task} {C : List String}
    (hcl : ∀ x ∈ C, ∀ ua, taskOf a x = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C) :
    ∀ (l : List String) (F : Nat) (c : List String × List String), (∀ n ∈ l, n ∈ C) → (∀ x ∈ c.2, x ∈ C) →
      ∀ x ∈ (forIn (m := Id) l c fun need r => (pure (ForInStep.yield (visitInputs a F need r)) : Id _)).2, x ∈ C
  | [], _, _, _, hc => hc
  | n :: l, F, c, hl, hc => by
    simp only [List.forIn_cons, pure_bind]
    exact forIn_inC hcl l F _ (fun m hm => hl m (List.mem_cons_of_mem _ hm))
      (visit_inC hcl F n c (hl n List.mem_cons_self) hc)

/-- The walk's first loop finds only ids of tasks that implement. -/
theorem forIn_foundOK (l : List Task) (F : Nat) : ∀ (ns : List String) (c : List String × List String),
    Rows.FoundOK l c →
      Rows.FoundOK l (forIn (m := Id) ns c fun need r => (pure (ForInStep.yield (visitInputs l F need r)) : Id _))
  | [], _, h => h
  | n :: ns, c, h => by
    simp only [List.forIn_cons, pure_bind]
    exact forIn_foundOK l F ns _ (Rows.visitInputs_ok l F n c h)

/-- What `implementationInputs` answers: the tasks' ids its first loop found. -/
theorem mem_implInputs {l : List Task} {t : Task} {x : String} :
    x ∈ implementationInputs l t ↔ (∃ u ∈ l, u.id = x) ∧
      x ∈ (forIn (m := Id) t.needs (([], []) : List String × List String) fun need r =>
        (pure (ForInStep.yield (visitInputs l (needsFuel l t) need r)) : Id _)).2 := by
  unfold implementationInputs
  simp only [Id.run_bind]
  generalize (forIn (m := Id) t.needs (([], []) : List String × List String) fun need r =>
    (pure (ForInStep.yield (visitInputs l (needsFuel l t) need r)) : Id _)) = acc
  have hloop : ∀ (k : List Task) (init : List String),
      (forIn (m := Id) k init fun u r =>
        if acc.2.contains u.id = true then pure (ForInStep.yield (r ++ [u.id])) else pure (ForInStep.yield r)) =
        init ++ (k.filter (fun u => acc.2.contains u.id)).map (·.id) := by
    intro k
    induction k with
    | nil => intro init; simp; rfl
    | cons u k ih =>
      intro init
      rw [List.forIn_cons]
      by_cases hc : acc.2.contains u.id = true
      · have hc' : u.id ∈ acc.2 := by simpa using hc
        simp only [hc, ↓reduceIte, pure_bind]
        rw [ih]
        simp [List.filter_cons, hc']
      · have hc' : u.id ∉ acc.2 := by simpa using hc
        simp only [hc, Bool.false_eq_true, ↓reduceIte, pure_bind]
        rw [ih]
        simp [List.filter_cons, hc']
  simp only [Id.run_pure, id_run]
  rw [hloop, List.nil_append]
  constructor
  · intro hx
    obtain ⟨u, hu, rfl⟩ := List.mem_map.mp hx
    obtain ⟨hut, hc⟩ := List.mem_filter.mp hu
    exact ⟨⟨u, hut, rfl⟩, by simpa using hc⟩
  · rintro ⟨⟨u, hu, rfl⟩, hx⟩
    exact List.mem_map.mpr ⟨u, List.mem_filter.mpr ⟨hu, by simpa using hx⟩, rfl⟩

/-- With distinct ids, `taskOf` finds a task of the list by its id. -/
theorem taskOf_of_mem {l : List Task} (hN : (l.map (·.id)).Nodup) {u : Task} (hu : u ∈ l) :
    taskOf l u.id = (u, true) := by
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
  have e : l[j] = l.getD j default := by simp [List.getD_eq_getElem?_getD, hj]
  rw [e]
  unfold taskOf
  rw [C5Frames.taskIndex_nodup hN hj]
  rfl

/-- A version's started task implements as its old line did: its added retro and merge implement nothing. -/
theorem implements_addsEnd_at {t t' : Task} (h : AddsEnd t t') (hI : Rows.ImplementsAtSteps t') :
    implements t' = implements t := by
  unfold implements
  obtain ⟨rest, hrest⟩ := h.1
  have hr : rest.any (fun step => step.implements) = false := by
    rw [List.any_eq_false]
    intro st hst hi
    have hmem : st ∈ t'.line := by rw [← hrest]; exact List.mem_append_right _ hst
    obtain ⟨-, hR, hM⟩ := hI st hmem hi
    have hd : st ∈ t'.line.drop t.line.length := by rw [← hrest, List.drop_left]; exact hst
    rcases h.2 st hd with hp | hp
    · exact hR hp
    · exact hM hp
  rw [← hrest, List.any_append, hr, Bool.or_false]

/-- A version's started task stands at the step it stood at. -/
theorem stepAt_addsEnd {t t' : Task} (h : AddsEnd t t') (hN : t'.line.length < 2 ^ 62) {p : Int64}
    (hok : (stepAt t p).2 = true) : stepAt t' p = stepAt t p := by
  have hlen : t.line.length ≤ t'.line.length := h.1.length_le
  obtain ⟨k, hk, rfl⟩ := stepAt_inv (by omega) hok
  rw [Rows.stepAt_place t' (by omega) hN, Rows.stepAt_place t hk (by omega), addsEnd_getD h hk]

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
    x ∈ implementationInputs tasks t' ∧ (taskOf tasks x).1.endedUnmerged = (taskOf s.tasks x).1.endedUnmerged := by
  -- the ids a walk from `t` can pass through: needs of `t` and of started tasks
  let C := dedupS (t.needs ++ (s.tasks.filter (fun u => !decide (Unstarted u))).flatMap (·.needs))
  have hmemC : ∀ y, y ∈ C ↔ y ∈ t.needs ∨ ∃ u ∈ s.tasks, ¬ Unstarted u ∧ y ∈ u.needs := fun y => by
    show y ∈ dedupS _ ↔ _
    rw [mem_dedupS, List.mem_append, List.mem_flatMap]
    constructor
    · rintro (h | ⟨u, hu, hy⟩)
      · exact Or.inl h
      · obtain ⟨hu1, hu2⟩ := List.mem_filter.mp hu
        exact Or.inr ⟨u, hu1, by simpa using hu2, hy⟩
    · rintro (h | ⟨u, hu, hnu, hy⟩)
      · exact Or.inl h
      · exact Or.inr ⟨u, List.mem_filter.mpr ⟨hu, by simpa using hnu⟩, hy⟩
  -- every id of `C` is a started task's need, so of a started task kept by the version
  have hstart : ∀ y ∈ C, ∃ w ∈ s.tasks, w.id = y ∧ ¬ Unstarted w ∧ ∀ v ∈ s.tasks, v.id = y → ¬ Unstarted v := by
    intro y hy
    have hp : ∃ p ∈ s.tasks, ¬ Unstarted p ∧ y ∈ p.needs := by
      rcases (hmemC y).1 hy with h | h
      · exact ⟨t, ht, hts, h⟩
      · exact h
    obtain ⟨p, hp, hpu, hy'⟩ := hp
    obtain ⟨⟨w, hw, hwid⟩, hall⟩ := hS.1 p hp hpu y hy'
    exact ⟨w, hw, hwid, hall w hw hwid, hall⟩
  have hag : ∀ y ∈ C, ∃ ua ub, taskOf s.tasks y = (ua, true) ∧ taskOf tasks y = (ub, true) ∧
      ub.needs = ua.needs ∧ implements ub = implements ua := by
    intro y hy
    obtain ⟨w, hw, hwid, hwu, -⟩ := hstart y hy
    obtain ⟨w', hw', he, hpre, hdrop, -⟩ := hkeep w hw hwu
    have hw'id : w'.id = y := by rw [he]; exact hwid
    refine ⟨w, w', by rw [← hwid]; exact taskOf_of_mem hN hw, by rw [← hw'id]; exact taskOf_of_mem hnd hw',
      by rw [he], implements_addsEnd_at ⟨hpre, hdrop⟩ (hI w' hw')⟩
  have hcl : ∀ y ∈ C, ∀ ua, taskOf s.tasks y = (ua, true) → implements ua = false → ∀ n ∈ ua.needs, n ∈ C := by
    intro y hy ua hta _ n hn
    obtain ⟨w, hw, hwid, hwu, -⟩ := hstart y hy
    have hua : ua = w := by
      have := taskOf_of_mem hN hw
      rw [hwid, hta] at this
      exact (Prod.mk.inj this).1
    subst hua
    exact (hmemC n).2 (Or.inr ⟨ua, hw, hwu, hn⟩)
  have htC : ∀ n ∈ t.needs, n ∈ C := fun n hn => (hmemC n).2 (Or.inl hn)
  have hCa : C.length < needsFuel s.tasks t := by
    have := length_le_of_sub (l1 := C) (nodup_dedupS _) (l2 := t.needs ++ s.tasks.flatMap (·.needs)) fun y hy => by
      rcases (hmemC y).1 hy with h | ⟨u, hu, -, hy'⟩
      · exact List.mem_append_left _ h
      · exact List.mem_append_right _ (List.mem_flatMap.mpr ⟨u, hu, hy'⟩)
    rw [List.length_append, length_flatMap_needs] at this
    unfold needsFuel
    omega
  have hCb : C.length < needsFuel tasks t' := by
    have := length_le_of_sub (l1 := C) (nodup_dedupS _) (l2 := t'.needs ++ tasks.flatMap (·.needs)) fun y hy => by
      rcases (hmemC y).1 hy with h | ⟨u, hu, hnu, hy'⟩
      · exact List.mem_append_left _ (by rw [hneeds]; exact h)
      · obtain ⟨u', hu', he, -, -, -⟩ := hkeep u hu hnu
        exact List.mem_append_right _ (List.mem_flatMap.mpr ⟨u', hu', by rw [he]; exact hy'⟩)
    rw [List.length_append, length_flatMap_needs] at this
    unfold needsFuel
    omega
  have hxC : x ∈ C := forIn_inC hcl t.needs (needsFuel s.tasks t) ([], []) htC (fun _ h => by simp at h) x
    (mem_implInputs.mp hx).2
  refine ⟨?_, ?_⟩
  · rw [mem_implInputs] at hx ⊢
    have hz : unseen C ([] : List String) < needsFuel s.tasks t := Nat.lt_of_le_of_lt (unseen_le _ _) hCa
    have hz' : unseen C ([] : List String) < needsFuel tasks t' := Nat.lt_of_le_of_lt (unseen_le _ _) hCb
    have heq := forIn_visit_sim hag hcl t.needs (needsFuel s.tasks t) (needsFuel tasks t') ([], []) htC hz hz'
    rw [hneeds]
    refine ⟨?_, by rw [← heq]; exact hx.2⟩
    -- the walk over the version's tasks found `x`, so the version has a task of that id
    have hfx : x ∈ (forIn (m := Id) t.needs (([], []) : List String × List String) fun need r =>
        (pure (ForInStep.yield (visitInputs tasks (needsFuel tasks t') need r)) : Id _)).2 := by
      rw [← heq]; exact hx.2
    have himp := forIn_foundOK tasks (needsFuel tasks t') t.needs ([], []) (fun y hy => by simp at hy) x hfx
    cases hf : (taskOf tasks x).2
    · unfold taskOf at hf himp
      revert hf himp
      generalize taskIndex tasks x = q
      obtain ⟨i, ok⟩ := q
      cases ok <;> simp
      intro h
      exact absurd h (by decide)
    · obtain ⟨hm, hid⟩ := Close.taskOf_found hf
      exact ⟨_, hm, hid⟩
  · -- `x`'s task started, so the version keeps it with its mark
    obtain ⟨w, hw, hwid, hwu, -⟩ := hstart x hxC
    obtain ⟨w', hw', he, -⟩ := hkeep w hw hwu
    have hw'id : w'.id = x := by rw [he]; exact hwid
    have h1 : taskOf tasks x = (w', true) := by rw [← hw'id]; exact taskOf_of_mem hnd hw'
    have h2 : taskOf s.tasks x = (w, true) := by rw [← hwid]; exact taskOf_of_mem hN hw
    rw [h1, h2, he]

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
    FailHeld { s with tasks, rows, planRoles } u := by
  have hat : u.«at» = t.«at» := by rw [he]
  have hidu : u.id = t.id := by rw [he]
  have himpu : implements u = false := by rw [implements_addsEnd hae hSu]; exact himp
  obtain ⟨id, hid, h1, h2⟩ := hF
  refine ⟨id, ?_, by rw [hidu, hat]; exact h1, by rw [hidu, hat]; exact h2⟩
  unfold attestedInputs at hid ⊢
  rw [hat]
  rcases hsa : stepAt t t.«at» with ⟨st, ok⟩
  rw [hsa] at hid
  cases ok
  · simp at hid
  · have hsu : stepAt u t.«at» = (st, true) := by
      rw [← hsa]; exact stepAt_addsEnd hae hSu.1 (by rw [hsa])
    rw [hsu]
    dsimp only at hid ⊢
    simp only [himp, himpu, Bool.false_eq_true, ↓reduceIte] at hid ⊢
    split at hid
    · simp at hid
    · rename_i hA
      rw [if_neg hA]
      split at hid
      · simp at hid
      · rename_i hB
        rw [if_neg hB]
        have hid' := List.mem_filter.1 hid
        obtain ⟨hm, heu⟩ := implInputs_replan (t' := u) hN hSt hkeep hnd hI ht hts (by rw [he]) hid'.1
        exact List.mem_filter.2 ⟨hm, by rw [heu]; exact hid'.2⟩

/-- **A version of the plan keeps `HeadsKept`** (`EngineWrite.replan`): a started task changes in its line alone, by an
added retro and merge, and keeps its fail (`replan_failHeld`); a task the version adds or changes has not started. -/
theorem writeB_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (h : HeadsKept s) (hSt : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup) (hr : RowsSorted rows)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hI : ∀ u ∈ tasks, Rows.ImplementsAtSteps u) :
    HeadsKept { s with tasks, rows, planRoles } := by
  -- Each task of the version is a started task kept, or one that has not started.
  have hcase : ∀ t' ∈ tasks, (∃ t ∈ s.tasks, ¬ Unstarted t ∧ AddsEnd t t' ∧ t' = { t with line := t'.line }) ∨
      Unstarted t' := by
    intro t' ht'
    by_cases hall : ∀ t ∈ s.tasks, t.id = t'.id → Unstarted t
    · exact Or.inr (hnew t' ht' hall)
    · left
      simp only [Classical.not_forall] at hall
      obtain ⟨t, ht, hid, hnu⟩ := hall
      obtain ⟨t'', ht'', he, hpre, hdrop, -⟩ := hkeep t ht hnu
      have hid'' : t''.id = t'.id := by rw [he]; exact hid
      have heq : t'' = t' := C5Frames.eq_of_ids_nodup hnd ht'' ht' hid''
      subst heq
      exact ⟨t, ht, hnu, ⟨hpre, hdrop⟩, he⟩
  refine ⟨hr, fun u hu => ?_, fun u hu => ?_⟩
  · rcases hcase u hu with ⟨t, ht, -, hae, he⟩ | hun
    · exact good_of_addsEnd (h.2.1 t ht) hae he
    · exact good_unstarted hun
  · rcases hcase u hu with ⟨t, ht, hnu, hae, he⟩ | hun
    · intro ha hS hw
      have hS' := shape_of_addsEnd hae hS
      have hwt : t.wait = WaitAttestation := by rw [he] at hw; exact hw
      rcases h.2.2 t ht ha hS' hwt with hh | ⟨i1, i3⟩
      · left; rw [he]; exact hh
      · by_cases hph : t.passedHead = ""
        · right
          exact ⟨by rw [implements_addsEnd hae hS]; exact i1,
            replan_failHeld hN hSt hkeep hnd hI ht hnu hae he hS i1 i3⟩
        · left; rw [he]; exact hph
    · exact waitOK_noWait (by rw [hun.2.1]; decide)

/-- **Fact.lean's `HeadRecordedAt` gives `Prem`'s demand**: a task of the shape `Shape` that has passed its steps or
stands past every place whose pass records its head is a task `HeadRecordedAt` holds of, so the premise
`EngineWrite.engineMove` carries (`s.attests = true → HeadRecordedAt t → t.passedHead ≠ ""`) gives `Good s.attests t`.
The recording places are the same reading: `Records` here, `R` there. -/
theorem headRecordedAt_of_prem {u : Task} (hS : Shape u) (hP : Prem u) : HeadRecordedAt u := by
  rcases hP with hsp | hpr
  · exact Or.inl hsp
  · refine Or.inr ⟨?_, fun j hj hr => ?_⟩
    · obtain ⟨j, hj, hr⟩ := records_exist hS
      exact ⟨j, hj, hr⟩
    · have h1 := hpr j hj hr
      have h2 := toInt_ofNat_lt (show j + 1 < 2 ^ 62 by have := hS.1; omega)
      rw [Int64.lt_iff_toInt_lt, h2] at h1
      show j + 1 < u.«at».toInt.toNat
      omega

theorem good_of_headRecordedAt {s : State} {t : Task}
    (h : s.attests = true → HeadRecordedAt t → t.passedHead ≠ "") : Good s.attests t :=
  fun ha hS hP _ => h ha (headRecordedAt_of_prem hS hP)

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
      ¬ HeadsRecorded moveAfter := by
  refine ⟨by heads_inv_dec rankR, by decide +kernel, by decide +kernel, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, Or.inl (by decide +kernel), by decide +kernel,
    by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankR, ?_⟩, ?_⟩ <;> decide +kernel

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
      (taskAt gateBefore 0).passedHead = "" ∧ ¬ HeadsRecorded gateAfter := by
  refine ⟨by heads_inv_dec rankR, by decide +kernel, by decide +kernel, by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankR, ?_⟩, ?_⟩ <;> decide +kernel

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
      ((settleAttestations mergeSettle).s.tasks.getD 1 default).state = TaskRunning := by
  refine ⟨by heads_inv_dec rankR, by decide +kernel, by decide +kernel, by decide +kernel, ?_, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  · refine ⟨_, _, EngineWrite.gitHub _ _ (fun _ h => absurd h (by decide)) ⟨fun h => h, fun _ _ _ => rfl, rfl, ?_, rfl⟩
      (by decide +kernel)⟩
    unfold MergedToMain
    decide +kernel
  · unfold Contract
    refine ⟨?_, ?_, ?_, ⟨rankR, ?_⟩, ?_⟩ <;> decide +kernel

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
    StartsKept s' := by
  have hmem : ∀ v ∈ s'.tasks, ∃ k < s.tasks.length, v = s'.tasks.getD k default := fun v hv => by
    obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hv
    exact ⟨k, by omega, by simp [List.getD_eq_getElem?_getD, hk]⟩
  have hex : ∀ u ∈ s.tasks, ∃ v ∈ s'.tasks, v.id = u.id := fun u hu => by
    obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    refine ⟨s'.tasks.getD j default, Rows.getD_mem (by omega), ?_⟩
    rw [(hidn j).1]
    simp [List.getD_eq_getElem?_getD, hj]
  refine ⟨fun t ht hnu n hn => ?_, fun v hv hw => ?_⟩
  · obtain ⟨k, hk, rfl⟩ := hmem t ht
    rw [(hidn k).2] at hn
    by_cases hU : Unstarted (s.tasks.getD k default)
    · obtain ⟨u, hu, huid, hus⟩ := hup k hk hnu hU n hn
      obtain ⟨v, hv, hvid⟩ := hex u hu
      refine ⟨⟨v, hv, hvid.trans huid⟩, fun w hw hwid hwU => ?_⟩
      obtain ⟨j, hj, rfl⟩ := hmem w hw
      have e := C5Frames.eq_of_ids_nodup hN (Rows.getD_mem hj) hu (((hidn j).1.symm.trans hwid).trans huid.symm)
      exact hus (e ▸ hdown j hwU)
    · obtain ⟨⟨u, hu, huid⟩, hall⟩ := h.1 _ (Rows.getD_mem hk) hU n hn
      obtain ⟨v, hv, hvid⟩ := hex u hu
      refine ⟨⟨v, hv, hvid.trans huid⟩, fun w hw hwid hwU => ?_⟩
      obtain ⟨j, hj, rfl⟩ := hmem w hw
      exact hall _ (Rows.getD_mem hj) ((hidn j).1.symm.trans hwid) (hdown j hwU)
  · obtain ⟨k, hk, rfl⟩ := hmem v hv
    exact hag k hk hw

/-- The ids and needs, index by index, of a list of the shapes of another. -/
theorem idn_of_shapes {l l' : List Task} (hsh : l'.map shape = l.map shape) (j : Nat) :
    (l'.getD j default).id = (l.getD j default).id ∧ (l'.getD j default).needs = (l.getD j default).needs :=
  ⟨(shape_eq (getD_shape' hsh j)).1, (shape_eq (getD_shape' hsh j)).2.1⟩

/-- A write of the tasks, index by index, keeping each task's id and needs, under which each task has started exactly
where it had and waits for its agent only past place 0, keeps `StartsKept`. -/
theorem startsKept_carry {s s' : State} (hN : (s.tasks.map (·.id)).Nodup) (h : StartsKept s)
    (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, (taskAt s' k).id = (taskAt s k).id ∧ (taskAt s' k).needs = (taskAt s k).needs ∧
      (Unstarted (taskAt s' k) ↔ Unstarted (taskAt s k)) ∧ ((taskAt s' k).wait = WaitAgent → (taskAt s' k).«at» ≠ 0)) :
    StartsKept s' := by
  refine startsKept_index hN hl (fun j => ?_) h (fun k hu => ?_)
    (fun k hk' hnu hU => absurd ((hk k hk').2.2.1.2 hU) hnu) (fun k hk' => (hk k hk').2.2.2)
  · by_cases hj : j < s.tasks.length
    · exact ⟨(hk j hj).1, (hk j hj).2.1⟩
    · rw [getD_default_of_le (by omega), getD_default_of_le (by omega)]; exact ⟨rfl, rfl⟩
  · by_cases hkl : k < s.tasks.length
    · exact (hk k hkl).2.2.1.1 hu
    · rw [getD_default_of_le (by omega)] at hu ⊢; exact hu

theorem getD_set_ne {l : List Task} {i k : Nat} {T : Task} (h : i ≠ k) :
    (l.set i T).getD k default = l.getD k default := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne h, ← List.getD_eq_getElem?_getD]

/-- A task of a state keeping `StartsKept` that waits for its agent stands past place 0. -/
theorem placed_getD {s : State} (h : StartsKept s) (i : Nat) :
    (s.tasks.getD i default).wait = WaitAgent → (s.tasks.getD i default).«at» ≠ 0 := by
  rcases getD_mem_or (l := s.tasks) i with hm | hd
  · exact h.2 _ hm
  · rw [hd]; intro hw; exact absurd hw (by decide)

/-- A write of one task, of its shape, that makes no task unstarted, starts it only where its needs have started, and
puts its wait for its agent past place 0, keeps `StartsKept`. -/
theorem startsKept_set {s s' : State} {i : Nat} {T : Task} (hN : (s.tasks.map (·.id)).Nodup) (h : StartsKept s)
    (ht : s'.tasks = s.tasks.set i T) (hsh : shape T = shape (s.tasks.getD i default))
    (hdown : Unstarted T → Unstarted (s.tasks.getD i default))
    (hup : ¬ Unstarted T → Unstarted (s.tasks.getD i default) →
      ∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ ¬ Unstarted u)
    (hag : T.wait = WaitAgent → T.«at» ≠ 0) : StartsKept s' := by
  have hsh' : s'.tasks.map shape = s.tasks.map shape := by rw [ht]; exact shapes_set hsh
  refine startsKept_index hN (by simpa using congrArg List.length hsh') (idn_of_shapes hsh') h (fun k hk => ?_)
    (fun k hk hnu hU => ?_)
    (fun k hk hw => ?_)
  · rw [ht] at hk
    by_cases hik : i = k
    · subst hik
      by_cases hi : i < s.tasks.length
      · rw [C5Frames.getD_set_self hi] at hk; exact hdown hk
      · rw [List.set_eq_of_length_le (by omega)] at hk; exact hk
    · rw [getD_set_ne hik] at hk; exact hk
  · rw [ht] at hnu
    by_cases hik : i = k
    · subst hik
      rw [C5Frames.getD_set_self hk] at hnu; exact hup hnu hU
    · rw [getD_set_ne hik] at hnu; exact absurd hU hnu
  · rw [ht] at hw ⊢
    by_cases hik : i = k
    · subst hik
      rw [C5Frames.getD_set_self hk] at hw ⊢; exact hag hw
    · rw [getD_set_ne hik] at hw ⊢; exact h.2 _ (Rows.getD_mem hk) hw

/-- A write of one task that keeps its place, state and wait keeps `StartsKept`. -/
theorem startsKept_same {s s' : State} {i : Nat} {T : Task} (hN : (s.tasks.map (·.id)).Nodup) (h : StartsKept s)
    (ht : s'.tasks = s.tasks.set i T) (hsh : shape T = shape (s.tasks.getD i default))
    (hat : T.«at» = (s.tasks.getD i default).«at») (hst : T.state = (s.tasks.getD i default).state)
    (hw : T.wait = (s.tasks.getD i default).wait) : StartsKept s' :=
  startsKept_set hN h ht hsh (fun ⟨a, b, c⟩ => ⟨hst.symm.trans a, hw.symm.trans b, hat.symm.trans c⟩)
    (fun hnu hU => absurd ⟨hst.trans hU.1, hw.trans hU.2.1, hat.trans hU.2.2⟩ hnu)
    (fun hwa => by rw [hat]; exact placed_getD h i (hw.symm.trans hwa))

/-- A need that is done has started. -/
theorem started_of_needDone {s : State} {u : Task} (h : NeedDone s u) : ¬ Unstarted u := by
  intro hu
  rcases h with h | h | ⟨-, h⟩ <;> rw [hu.1] at h <;> exact absurd h (by decide)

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
      Unstarted t' := by
  intro t' ht'
  by_cases hall : ∀ t ∈ s.tasks, t.id = t'.id → Unstarted t
  · exact Or.inr (hnew t' ht' hall)
  · left
    simp only [Classical.not_forall] at hall
    obtain ⟨t, ht, hid, hnu⟩ := hall
    obtain ⟨t'', ht'', he, hpre, hdrop, -⟩ := hkeep t ht hnu
    have hid'' : t''.id = t'.id := by rw [he]; exact hid
    have heq : t'' = t' := C5Frames.eq_of_ids_nodup hnd ht'' ht' hid''
    subst heq
    exact ⟨t, ht, hnu, hpre, hdrop, he⟩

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
    StartsKept { s with tasks, rows, planRoles } := by
  have hc := replan_case hkeep hnew hnd
  have hun : ∀ {t t' : Task}, t' = { t with line := t'.line } → (Unstarted t' ↔ Unstarted t) := fun he => by
    rw [he]; exact Iff.rfl
  refine ⟨fun t' ht' hnu n hn => ?_, fun v hv hw => ?_⟩
  · rcases hc t' ht' with ⟨t, ht, htu, -, -, he⟩ | hu
    · have hn' : n ∈ t.needs := by rw [he] at hn; exact hn
      obtain ⟨⟨u, hu, huid⟩, hall⟩ := h.1 t ht htu n hn'
      have husu : ¬ Unstarted u := hall u hu huid
      obtain ⟨u', hu', he', -, -, -⟩ := hkeep u hu husu
      have hu'id : u'.id = n := by rw [he']; exact huid
      refine ⟨⟨u', hu', hu'id⟩, fun w hw hwid hwU => ?_⟩
      have e : w = u' := C5Frames.eq_of_ids_nodup hnd hw hu' (hwid.trans hu'id.symm)
      subst e
      exact husu ((hun he').1 hwU)
    · exact absurd hu hnu
  · rcases hc v hv with ⟨t, ht, -, -, -, he⟩ | hu
    · have hwt : t.wait = WaitAgent := by rw [he] at hw; exact hw
      rw [he]
      exact h.2 t ht hwt
    · rw [hu.2.1] at hw; exact absurd hw (by decide)

/-! ### The next change a version opens (`EngineWrite.versionChange`) -/

/-- A finished task (passed, verifying or done) has started. -/
theorem started_of_finished {t : Task} (h : t.state = TaskPassed ∨ isDone t = true) : ¬ Unstarted t := by
  intro hu
  rcases h with hp | hd
  · rw [hu.1] at hp; exact absurd hp (by decide)
  · unfold isDone at hd; rw [hu.1] at hd; exact absurd hd (by decide)

/-- The change carries a finished task finished: it has started. -/
theorem carriedOf_started {t : Task} (h : t.state = TaskPassed ∨ isDone t = true) : ¬ Unstarted (carriedOf t) := by
  intro hu
  have hs : (carriedOf t).state = TaskRunning := hu.1
  have e : (carriedOf t).state = (if t.state == TaskVerifying then TaskDone else t.state) := rfl
  rw [e] at hs
  split at hs
  · exact absurd hs (by decide)
  · exact started_of_finished h ⟨hs, hu.2.1, hu.2.2⟩

/-- Each task of the ended change is carried into the next change a version opens: the version keeps its id, the
plan's ids are distinct, and a started task keeps where it stands (`VersionRules.written`). -/
theorem carriedOf_mem {s : State} {v : VersionRules.Version}
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "") (hN : (s.tasks.map (·.id)).Nodup)
    (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) {y : Task} (hy : y ∈ s.tasks) :
    carriedOf y ∈ (VersionRules.openChange s (VersionRules.written s v)).tasks := by
  obtain ⟨t', ht', hid⟩ := hkeep y hy
  have hf : s.tasks.find? (fun u => u.id == t'.id) = some y := by
    cases hf : s.tasks.find? (fun u => u.id == t'.id) with
    | none => exact absurd (by simp [hid] : (y.id == t'.id) = true) (List.find?_eq_none.mp hf y hy)
    | some z =>
      have hz := List.mem_of_find?_eq_some hf
      have hzid : z.id = t'.id := by simpa using List.find?_some hf
      rw [C5Frames.eq_of_ids_nodup hN hz hy (hzid.trans hid)]
  have hun : VersionRules.unstarted y = false := by
    unfold VersionRules.unstarted
    rcases (hfin y hy).1 with hp | hd
    · rw [hp]; simp [TaskPassed, TaskRunning]
    · unfold isDone at hd
      simp only [Bool.or_eq_true, beq_iff_eq] at hd
      rcases hd with hd | hd <;> (rw [hd]; simp [TaskVerifying, TaskDone, TaskRunning])
  refine List.mem_map.mpr ⟨y, List.mem_map.mpr ⟨t', ht', ?_⟩, rfl⟩
  simp only [hf, hun, Bool.false_eq_true, ↓reduceIte]

/-- **The next change the engine opens over a plan keeps `HeadsKept`** (`EngineWrite.versionChange`,
`EngineWrite.keptChange`, LEGION 2026-12-19 05:54:34Z and 06:25:46Z): a passed task it carries keeps its rule; a done
one carried unmerged is exempt (`CarriedDone`), and one whose work merged has a head; a task that waits at no act
(one a version adds, or one a kept request added before) has not started. The rows are cleared and no task waits for
its attestation. -/
theorem headsKept_openChange {s : State} {w : List Task} (hw : ∀ t ∈ w, t ∈ s.tasks ∨ Unstarted t)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hG : ∀ t ∈ s.tasks, t.state = TaskPassed → Good s.attests t) :
    HeadsKept (VersionRules.openChange s w) := by
  have hcase : ∀ u ∈ (VersionRules.openChange s w).tasks,
      (∃ t ∈ s.tasks, u = carriedOf t) ∨ ∃ t, Unstarted t ∧ u = carriedOf t := by
    intro u hu
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    rcases hw t ht with hx | hs
    · exact Or.inl ⟨t, hx, rfl⟩
    · exact Or.inr ⟨t, hs, rfl⟩
  refine ⟨List.Pairwise.nil, fun u hu => ?_, fun u hu => ?_⟩
  · rcases hcase u hu with ⟨t, ht, rfl⟩ | ⟨t, hs, rfl⟩
    · rcases (hfin t ht).1 with hp | hd | hs
      · intro ha hS hP _
        have hnd : ¬ CarriedDone t := fun hc => by
          have hd := hc.1
          unfold isDone at hd
          rw [hp] at hd
          exact absurd hd (by decide)
        refine hG t ht hp ha ((shape_congr (show (carriedOf t).line = t.line from rfl)).1 hS) ?_ hnd
        rcases hP with h1 | h1
        · exact Or.inl (by rw [← stepsPassed_carriedOf]; exact h1)
        · exact Or.inr h1
      · intro _ _ _ hnc
        have hsp : stepsPassed t = true := by
          unfold isDone at hd
          unfold stepsPassed
          simp only [Bool.or_eq_true, beq_iff_eq] at hd ⊢
          rcases hd with h | h <;> simp [h]
        have hm : (carriedOf t).endedUnmerged = false := by
          cases hm' : (carriedOf t).endedUnmerged
          · rfl
          · exact absurd ⟨by rw [isDone_carriedOf]; exact hd, hm'⟩ hnc
        have e : (carriedOf t).endedUnmerged = (stepsPassed t && (t.passedHead == "" || !onMain t)) := rfl
        rw [e, hsp, Bool.true_and] at hm
        simp only [Bool.or_eq_false_iff, beq_eq_false_iff_ne] at hm
        exact hm.1
      · exact good_unstarted (carriedOf_unstarted hs)
    · exact good_unstarted (carriedOf_unstarted hs)
  · rcases hcase u hu with ⟨t, ht, rfl⟩ | ⟨t, hs, rfl⟩
    · refine waitOK_noWait ?_
      show t.wait ≠ WaitAttestation
      rw [(hfin t ht).2]
      decide
    · refine waitOK_noWait ?_
      show t.wait ≠ WaitAttestation
      rw [hs.2.1]
      decide

/-- **The next change the engine opens over a plan keeps `StartsKept`**: each task it carries that has started had
started, keeps its needs, and each need names a task the change carries (the plan keeps every started task); one that
waits at no act stays waiting there; no task waits for its agent. -/
theorem startsKept_openChange {s : State} {w : List Task} (hw : ∀ t ∈ w, t ∈ s.tasks ∨ Unstarted t)
    (hmem : ∀ t ∈ s.tasks, ¬ Unstarted t → t ∈ w) (hnd : (w.map (·.id)).Nodup)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hS : StartsKept s) : StartsKept (VersionRules.openChange s w) := by
  have hmap : ∀ u ∈ (VersionRules.openChange s w).tasks, ∃ t ∈ w, u = carriedOf t := fun u hu => by
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    exact ⟨t, ht, rfl⟩
  have hback : ∀ t ∈ w, carriedOf t ∈ (VersionRules.openChange s w).tasks := fun t ht =>
    List.mem_map.mpr ⟨t, ht, rfl⟩
  refine ⟨fun u hu hun n hn => ?_, fun u hu hwa => ?_⟩
  · obtain ⟨t, ht, rfl⟩ := hmap u hu
    have htu : ¬ Unstarted t := fun hs => hun (carriedOf_unstarted hs)
    have hts : t ∈ s.tasks := (hw t ht).resolve_right htu
    obtain ⟨⟨y, hy, hyid⟩, hall⟩ := hS.1 t hts htu n hn
    have hys : ¬ Unstarted y := hall y hy hyid
    have hyw : y ∈ w := hmem y hy hys
    refine ⟨⟨carriedOf y, hback y hyw, hyid⟩, fun z hz hzid hzU => ?_⟩
    obtain ⟨x, hx, rfl⟩ := hmap z hz
    have hxid : x.id = y.id := hzid.trans hyid.symm
    have hxy : x = y := C5Frames.eq_of_ids_nodup hnd hx hyw hxid
    exact hys (hxy ▸ unstarted_of_carriedOf hzU)
  · obtain ⟨t, ht, rfl⟩ := hmap u hu
    have hw0 : t.wait = "" := by
      rcases hw t ht with hx | hs
      · exact (hfin t hx).2
      · exact hs.2.1
    have e : (carriedOf t).wait = t.wait := rfl
    rw [e, hw0] at hwa
    exact absurd hwa (by decide)

/-! ### A version whose request the judge places (`EngineWrite.versionKept`, `EngineWrite.keptChange`) -/

/-- A started task of the plan in force is a task the version writes: the version keeps it where it stands
(`VersionRules.written`'s started branch). -/
theorem written_mem_of {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup)
    (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) {y : Task} (hy : y ∈ s.tasks)
    (hun : VersionRules.unstarted y = false) : y ∈ VersionRules.written s v := by
  obtain ⟨t', ht', hid⟩ := hkeep y hy
  have hf : s.tasks.find? (fun u => u.id == t'.id) = some y := by
    cases hf : s.tasks.find? (fun u => u.id == t'.id) with
    | none => exact absurd (by simp [hid] : (y.id == t'.id) = true) (List.find?_eq_none.mp hf y hy)
    | some z =>
      have hz := List.mem_of_find?_eq_some hf
      have hzid : z.id = t'.id := by simpa using List.find?_some hf
      rw [C5Frames.eq_of_ids_nodup hN hz hy (hzid.trans hid)]
  refine List.mem_map.mpr ⟨t', ht', ?_⟩
  simp only [hf, hun, Bool.false_eq_true, ↓reduceIte]

/-- A task that has started does not wait at no act (`VersionRules.unstarted`). -/
theorem unstarted_eq_false {y : Task} (hys : ¬ Unstarted y) : VersionRules.unstarted y = false := by
  cases hun : VersionRules.unstarted y
  · rfl
  · refine absurd ?_ hys
    unfold VersionRules.unstarted at hun
    simp only [Bool.and_eq_true, beq_iff_eq] at hun
    exact ⟨hun.1.1, hun.1.2, hun.2⟩

/-- A task the version writes with a started task's id is that task: the plan's ids are distinct, so the version's
lookup finds the started task, and the version keeps it where it stands (`VersionRules.written`'s started branch). -/
theorem written_eq_of_started {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup)
    {y : Task} (hy : y ∈ s.tasks) (hun : VersionRules.unstarted y = false) {w : Task}
    (hw : w ∈ VersionRules.written s v) (hid : w.id = y.id) : w = y := by
  unfold VersionRules.written at hw
  obtain ⟨t, ht, he⟩ := List.mem_map.mp hw
  revert he
  cases hf : s.tasks.find? (fun u => u.id == t.id) with
  | none =>
    intro he
    have hyt : y.id = t.id := by rw [← hid, ← he]
    exact absurd (by simp [hyt] : (y.id == t.id) = true) (List.find?_eq_none.mp hf y hy)
  | some x =>
    intro he
    have hx := List.mem_of_find?_eq_some hf
    by_cases hu : VersionRules.unstarted x = true
    · simp only [hu, ↓reduceIte] at he
      have hxid : x.id = y.id := by rw [← hid, ← he]
      rw [C5Frames.eq_of_ids_nodup hN hx hy hxid] at hu
      exact absurd (hu.symm.trans hun) (by decide)
    · have hu' : VersionRules.unstarted x = false := by simpa using hu
      simp only [hu', Bool.false_eq_true, ↓reduceIte] at he
      subst he
      exact C5Frames.eq_of_ids_nodup hN hx hy hid

/-- **The version a kept request writes keeps `StartsKept`**: a started task keeps where it stands with its needs (the
version takes a started task's text alone). -/
theorem startsKept_versionKept {s : State} {v : VersionRules.Version} (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "") :
    StartsKept { s with tasks := VersionRules.written s v } := by
  refine ⟨fun u hu hun n hn => ?_, fun u hu hwa => ?_⟩
  · have hus : u ∈ s.tasks := (written_mem_or_unstarted hu).resolve_right hun
    obtain ⟨⟨y, hy, hyid⟩, hall⟩ := hS.1 u hus hun n hn
    have hys : ¬ Unstarted y := hall y hy hyid
    refine ⟨⟨y, written_mem_of hN hkeep hy (unstarted_eq_false hys), hyid⟩, fun z hz hzid hzU => ?_⟩
    exact hys (written_eq_of_started hN hy (unstarted_eq_false hys) hz (hzid.trans hyid.symm) ▸ hzU)
  · rcases written_mem_or_unstarted hu with hx | hs
    · rw [(hfin u hx).2] at hwa
      exact absurd hwa (by decide)
    · rw [hs.2.1] at hwa
      exact absurd hwa (by decide)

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
    HeadsKept s' := by
  cases hn with
  | readAnswer => exact writeB_readAnswer h _ _
  | joinAnswer => exact writeB_joinAnswer h _ _ _ _
  | startRun => exact heads_rows h hr rfl rfl rfl
  | retroStart => exact heads_rows h hr rfl rfl rfl
  | retroRestart => exact heads_rows h hr rfl rfl rfl
  | runEnd => exact heads_update h rfl rfl rfl rfl
  | @gitHub _ _ hG => exact writeB_gitHub h hG hr
  | snapshot => exact heads_update h rfl rfl rfl rfl
  | @ancestry _ hA => exact writeB_ancestry h hA
  | @engineMove _ t _ _ _ h2 _ _ _ h6 _ _ _ _ h8 _ _ =>
    have hw : t.wait = "" := by rcases h8 with ⟨-, hw⟩ | ⟨-, hw, -⟩ | ⟨-, hw, -⟩ <;> exact hw
    exact writeB_engineMove h h2 hw (good_of_headRecordedAt h6) hr
  | wanted => exact heads_update h rfl rfl rfl rfl
  | @reviewHandler _ _ hl _ => exact (write_reviewHandler hN h hS hl).1
  | @roundSettle _ _ _ _ _ hl _ => exact (write_roundSettle hN h hS hl).1
  | moved => exact heads_update h rfl rfl rfl rfl
  | closeHeldWrite => exact heads_update h rfl rfl rfl rfl
  | tell => exact heads_update h rfl rfl rfl rfl
  | @waitAttest i ra _ _ _ _ _ _ _ h8 _ _ => exact writeB_waitAttest h i ra h8
  | @passHead i head passed _ _ _ h4 _ h6 _ _ => exact writeB_passHead h i head passed h4 h6
  | @joinAgain i _ _ _ _ _ => exact writeB_joinAgain h i
  | @readyJoin i hR _ => exact writeB_readyJoin h i hR hr
  | runStarted => exact writeB_runStarted h.1 (by assumption) (by assumption) (by assumption)
  | signedOff => exact heads_rows h hr rfl rfl rfl
  | signOffTaken => exact heads_rows h hr rfl rfl rfl
  | retroOpens => exact heads_update h rfl rfl rfl rfl
  | rowWrite => exact heads_rows h hr rfl rfl rfl
  | @replan tasks _ _ _ _ hkeep hnew hnd _ => exact writeB_replan h hS hN hr hkeep hnew hnd hC.2.1
  | @versionChange v _ _ _ _ hfin _ _ =>
    exact headsKept_openChange (fun t ht => written_mem_or_unstarted ht)
      (fun t ht => ⟨(hfin t ht).1.imp id Or.inl, (hfin t ht).2⟩) (fun t ht _ => h.2.1 t ht)
  | @versionKept v _ _ _ hfin _ _ =>
    refine ⟨h.1, fun u hu => ?_, fun u hu => ?_⟩
    · rcases written_mem_or_unstarted hu with hx | hs
      · exact h.2.1 u hx
      · exact good_unstarted hs
    · rcases written_mem_or_unstarted hu with hx | hs
      · exact waitOK_noWait (by rw [(hfin u hx).2]; decide)
      · exact waitOK_noWait (by rw [hs.2.1]; decide)
  | @keptChange _ _ _ _ hfin =>
    exact headsKept_openChange (fun t ht => Or.inl ht) hfin (fun t ht _ => h.2.1 t ht)
  | newRun =>
    exact writeB_newRun hr (by have e := congrArg State.attests (by assumption : _ = _); exact e)
  | readmitCarried =>
    exact writeB_readmitCarried h hr (by assumption) (by assumption)
      (by have e := congrArg State.evidence (by assumption : _ = _); exact e)
      (by have e := congrArg State.attests (by assumption : _ = _); exact e)
  | treeClear =>
    exact writeB_treeClear h hr (by assumption) (by assumption)
      (by have e := congrArg State.evidence (by assumption : _ = _); exact e)
      (by have e := congrArg State.attests (by assumption : _ = _); exact e)
  | owner => exact heads_update h rfl rfl rfl rfl
  | tree => exact heads_update h rfl rfl rfl rfl
  | treeWaits => exact heads_update h rfl rfl rfl rfl
  | childrenWaitEnd => exact heads_update h rfl rfl rfl rfl
  | @defaultPlanAtClose _ _ _ line _ _ _ => exact writeB_defaultPlan line h.1
  | @joinUnqueue i _ _ _ => exact writeB_joinUnqueue h i

/-- **Every engine write keeps `StartsKept`** but the end of every task (`HeadsNarrowed` reads which): a write of a
task keeps its id and needs; the engine starts a task only where its needs are done (`engineMove`'s premise,
`ReadyAt`); a version keeps every started task in its text alone and adds only unstarted tasks
(`startsKept_replan`); the re-admission ends every wait for an agent, which stood past place 0; a new generation's one
task needs nothing. -/
theorem write_startsKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hn : HeadsNarrowed hw) (h : HeadsKept s) (hS : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup) :
    StartsKept s' := by
  cases hn with
  | readAnswer => exact startsKept_same hN hS rfl rfl rfl rfl rfl
  | @joinAnswer i _ _ _ hw0 hat0 =>
    exact startsKept_set hN hS rfl rfl (fun hu => absurd hu.2.2 hat0)
      (fun _ hU => absurd (hw0.symm.trans hU.2.1) (by decide)) (fun hw => absurd hw (by dsimp only; decide))
  | startRun => exact startsKept_of_tasks rfl hS
  | retroStart => exact startsKept_of_tasks rfl hS
  | retroRestart => exact startsKept_of_tasks rfl hS
  | runEnd => exact startsKept_of_tasks rfl hS
  | @gitHub _ _ hG =>
    obtain ⟨-, -, htl, htk, -⟩ := hG
    refine startsKept_carry hN hS htl fun k hk => ?_
    obtain ⟨e, -⟩ := htk k hk
    rw [e]
    exact ⟨rfl, rfl, Iff.rfl, placed_getD hS k⟩
  | snapshot => exact startsKept_of_tasks rfl hS
  | @ancestry tasks hA =>
    obtain ⟨htl, htk⟩ := hA
    refine startsKept_carry hN hS htl fun k hk => ?_
    obtain ⟨e, -⟩ := htk k (by omega)
    simp only [taskAt]
    rw [e]
    exact ⟨rfl, rfl, Iff.rfl, placed_getD hS k⟩
  | @engineMove i t merger _ _ ht _ _ _ _ _ _ hneeds _ hform _ _ =>
    have hts : ¬ Unstarted t := by
      rcases hform with ⟨hd, -⟩ | ⟨-, -, hok⟩ | ⟨hp, -⟩
      · intro hu; unfold isDone at hd; rw [hu.1] at hd; exact absurd hd (by decide)
      · exact fun hu => ne_zero_of_stepOk hok hu.2.2
      · exact fun hu => absurd (hp.symm.trans hu.1) (by decide)
    have hwt : t.wait = "" := by rcases hform with ⟨-, hw⟩ | ⟨-, hw, -⟩ | ⟨-, hw, -⟩ <;> exact hw
    exact startsKept_set hN hS (moveWrite_core s i t merger).1 (by rw [ht]; rfl) (fun hu => absurd hu hts)
      (fun _ hU n hn => by rw [(hneeds hU hts).1] at hn; exact absurd hn List.not_mem_nil)
      (fun hw => by rw [hwt] at hw; exact absurd hw (by decide))
  | wanted => exact startsKept_of_tasks rfl hS
  | @reviewHandler _ _ hl _ => exact (write_reviewHandler hN h hS hl).2
  | @roundSettle _ _ _ _ _ hl _ => exact (write_roundSettle hN h hS hl).2
  | moved => exact startsKept_of_tasks rfl hS
  | closeHeldWrite => exact startsKept_of_tasks rfl hS
  | tell => exact startsKept_of_tasks rfl hS
  | @waitAttest i ra _ _ _ _ hok _ _ _ _ _ =>
    exact startsKept_set hN hS rfl rfl (fun hu => absurd hu.2.1 (by dsimp only; decide))
      (fun _ hU => absurd hU.2.2 (ne_zero_of_stepOk hok)) (fun hw => absurd hw (by dsimp only; decide))
  | passHead => exact startsKept_same hN hS rfl rfl rfl rfl rfl
  | joinAgain => exact startsKept_same hN hS rfl rfl rfl rfl rfl
  | @readyJoin i hR _ =>
    exact startsKept_set hN hS (clearHandoff_core _ i).1 rfl (fun hu => absurd hu.2.1 (by dsimp only; decide))
      (fun _ _ n hn => by
        obtain ⟨u, hu, hid, hd⟩ := hR.2.2.2.1 n hn
        exact ⟨u, hu, hid, started_of_needDone hd⟩)
      (fun hw => absurd hw (by dsimp only; decide))
  | @runStarted tasks _ hl htk _ =>
    refine startsKept_carry hN hS hl fun k hk => ?_
    have e := (htk k hk).1
    simp only [taskAt]
    rw [e]
    exact ⟨rfl, rfl, Iff.rfl, placed_getD hS k⟩
  | signedOff => exact startsKept_of_tasks rfl hS
  | signOffTaken => exact startsKept_of_tasks rfl hS
  | retroOpens => exact startsKept_of_tasks rfl hS
  | rowWrite => exact startsKept_of_tasks rfl hS
  | @replan tasks rows planRoles _ _ hkeep hnew hnd _ => exact startsKept_replan hS hkeep hnew hnd rows planRoles
  | @versionChange v _ _ _ _ hfin hkeep hnd _ _ _ =>
    exact startsKept_openChange (fun t ht => written_mem_or_unstarted ht)
      (fun t ht hts => written_mem_of hN hkeep ht (unstarted_eq_false hts)) (by rw [written_ids]; exact hnd)
      (fun t ht => ⟨(hfin t ht).1.imp id Or.inl, (hfin t ht).2⟩) hS
  | @versionKept v _ _ _ hfin hkeep _ =>
    exact startsKept_versionKept hS hN hkeep hfin
  | @keptChange _ _ _ _ hfin =>
    exact startsKept_openChange (fun t ht => Or.inl ht) (fun t ht _ => ht) hN hfin hS
  | @newRun s' _ _ _ _ _ htasks _ _ _ _ _ _ =>
    refine ⟨fun t ht _ n hn => ?_, fun v hv hw => ?_⟩
    · rw [htasks, List.mem_singleton] at ht
      subst ht
      exact absurd hn (show n ∉ ([] : List String) from List.not_mem_nil)
    · rw [htasks, List.mem_singleton] at hv
      subst hv
      rw [show ∀ a b c, (noPlanTask a b c).wait = "" from fun _ _ _ => rfl] at hw
      exact absurd hw (by decide)
  | @readmitCarried s' _ _ _ hl htk _ _ _ _ =>
    refine startsKept_carry hN hS hl fun k hk => ?_
    rw [htk k hk]
    by_cases hwa : (taskAt s k).wait = WaitAgent
    · rw [if_pos hwa]
      have h0 := placed_getD hS k hwa
      exact ⟨rfl, rfl, ⟨fun hu => absurd hu.2.2 h0, fun hu => absurd (hwa.symm.trans hu.2.1) (by decide)⟩,
        fun hw => absurd hw (by dsimp only; decide)⟩
    · rw [if_neg hwa]
      exact ⟨rfl, rfl, Iff.rfl, fun hw => absurd hw hwa⟩
  | @treeClear s' _ _ _ _ _ hl htk _ =>
    refine startsKept_carry hN hS hl fun k hk => ?_
    rcases htk k hk with e | ⟨-, e⟩ <;>
    · rw [e]
      exact ⟨rfl, rfl, Iff.rfl, placed_getD hS k⟩
  | owner => exact startsKept_of_tasks rfl hS
  | tree => exact startsKept_of_tasks rfl hS
  | treeWaits => exact startsKept_of_tasks rfl hS
  | childrenWaitEnd => exact startsKept_of_tasks rfl hS
  | @defaultPlanAtClose _ _ _ line _ _ _ =>
    refine ⟨fun t ht _ n hn => ?_, fun v hv hw => ?_⟩
    · simp only [List.mem_singleton] at ht
      subst ht
      exact absurd hn (show n ∉ ([] : List String) from List.not_mem_nil)
    · simp only [List.mem_singleton] at hv
      subst hv
      exact absurd hw (show ¬ ((default : Task).wait = WaitAgent) by decide)
  | joinUnqueue => exact startsKept_same hN hS rfl rfl rfl rfl rfl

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
theorem ended_not_passed {s : State} (h : EndedState s) {t : Task} (ht : t ∈ s.tasks) : t.state ≠ TaskPassed := by
  rcases (h.2 t ht).1 with hd | hu <;> intro he
  · unfold isDone at hd
    rw [he] at hd
    exact absurd hd (by decide)
  · rw [hu.1] at he
    exact absurd he (by decide)

/-- **The version a kept request writes keeps the ended state** (`EngineWrite.versionKept`): each task it writes is a
task of the plan in force, done or verifying, or waits at no act (`written_mem_or_unstarted`); a task that waits at no
act waits for nothing, and the version keeps the task the issue stands verifying at. -/
theorem ended_versionKept {s : State} {v : VersionRules.Version} (h : EndedState s)
    (hN : (s.tasks.map (·.id)).Nodup) (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) :
    EndedState { s with tasks := VersionRules.written s v } := by
  refine ⟨?_, fun u hu => ?_⟩
  · rcases h.1 with ho | ⟨t, ht, hv⟩
    · exact Or.inl ho
    · have hun : VersionRules.unstarted t = false :=
        unstarted_eq_false (fun hu => absurd (hu.1.symm.trans hv) (by decide))
      exact Or.inr ⟨t, written_mem_of hN hkeep ht hun, hv⟩
  · rcases written_mem_or_unstarted hu with hx | hs
    · exact h.2 u hx
    · exact ⟨Or.inr hs, hs.2.1⟩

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
    EndedState { s with tasks, rows, planRoles } := by
  have hverif : ∀ t ∈ s.tasks, t.state = TaskVerifying → ¬ Unstarted t := fun t ht hv hu => by
    rw [hu.1] at hv; exact absurd hv (by decide)
  refine ⟨?_, fun t' ht' => ?_⟩
  · rcases h.1 with ho | ⟨t, ht, hv⟩
    · exact Or.inl ho
    · obtain ⟨t', ht', he, -⟩ := hkeep t ht (hverif t ht hv)
      exact Or.inr ⟨t', ht', by rw [he]; exact hv⟩
  · obtain ⟨t, ht, hid⟩ := hadd t' ht'
    by_cases hu : Unstarted t
    · have hall : ∀ u ∈ s.tasks, u.id = t'.id → Unstarted u := fun u hu' hid' =>
        (C5Frames.eq_of_ids_nodup hN hu' ht (hid'.trans hid.symm)) ▸ hu
      exact ⟨Or.inr (hnew t' ht' hall), (hnew t' ht' hall).2.1⟩
    · obtain ⟨t'', ht'', he, -⟩ := hkeep t ht hu
      have hid'' : t'.id = t''.id := hid.symm.trans (by rw [he])
      have e : t' = t'' := C5Frames.eq_of_ids_nodup hnd ht' ht'' hid''
      rw [e, he]
      exact h.2 t ht

/-- **`HeadsRecorded` holds in an ended state**: a task is done or verifying, or waits at no act, so none is passed or
waiting for its attestation, and none attests (`Attesting`). -/
theorem headsRecorded_of_ended {s : State} (h : EndedState s) : HeadsRecorded s := by
  rintro t ⟨ht, -, hA⟩
  rcases hA with hA | ⟨-, hw⟩
  · exact absurd hA (ended_not_passed h ht)
  · rw [(h.2 t ht).2] at hw
    exact absurd hw (by decide)

/-- **The end of every task gives the ended state**: where the issue stays in the workflow, a task merges
(`EngineWrite.endTasks`'s last premise: the run a next change ends holds its merging task) and ends verifying; every
task ends done or verifying, waiting for nothing. -/
theorem endTasks_ended {s : State} {ts : List Task} {leave : Bool} (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" })
    (hm : leave = false → ∃ t ∈ s.tasks, merges t = true) :
    EndedState { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by
  have hmem : ∀ v ∈ ts, ∃ k < s.tasks.length, v = ts.getD k default := fun v hv => by
    obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem hv
    exact ⟨k, by omega, by simp [List.getD_eq_getElem?_getD, hk']⟩
  refine ⟨?_, fun v hv => ?_⟩
  · cases leave with
    | true => exact Or.inl rfl
    | false =>
      right
      obtain ⟨t, ht, htm⟩ := hm rfl
      obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem ht
      refine ⟨ts.getD k default, Rows.getD_mem (show k < ts.length by omega), ?_⟩
      rw [hk k hk']
      have e : taskAt s k = s.tasks[k] := by simp [taskAt, List.getD_eq_getElem?_getD, hk']
      show (if false = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone) = TaskVerifying
      rw [e, if_pos ⟨rfl, htm⟩]
  · obtain ⟨k, hk', rfl⟩ := hmem v hv
    rw [hk k hk']
    refine ⟨Or.inl ?_, rfl⟩
    show isDone { taskAt s k with state := _, wait := "" } = true
    split <;> simp [isDone]

/-- The end of every task keeps `StartsKept`, each need naming a task (`Contract`'s last clause): every task has
started, none waits for its agent. -/
theorem endTasks_startsKept {s : State} {ts : List Task} {leave : Bool} (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" })
    (hex : ∀ t ∈ ts, ∀ n ∈ t.needs, ∃ u ∈ ts, u.id = n) :
    StartsKept { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by
  have hmem : ∀ v ∈ ts, ∃ k < s.tasks.length, v = ts.getD k default := fun v hv => by
    obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem hv
    exact ⟨k, by omega, by simp [List.getD_eq_getElem?_getD, hk']⟩
  have hdone : ∀ v ∈ ts, ¬ Unstarted v ∧ v.wait = "" := fun v hv => by
    obtain ⟨k, hk', rfl⟩ := hmem v hv
    rw [hk k hk']
    refine ⟨fun hu => ?_, rfl⟩
    have h1 : (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone) = TaskRunning := hu.1
    split at h1 <;> exact absurd h1 (by decide)
  refine ⟨fun t ht _ n hn => ⟨hex t ht n hn, fun u hu _ => (hdone u hu).1⟩, fun v hv hw => ?_⟩
  rw [(hdone v hv).2] at hw
  exact absurd hw (by decide)

/-- A state whose tasks, index by index, keep an ended state's states, waits and places, its issue out of the workflow
where that one's was, is ended. -/
theorem ended_carry {s s' : State} (h : EndedState s)
    (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, (taskAt s' k).state = (taskAt s k).state ∧ (taskAt s' k).wait = (taskAt s k).wait ∧
      (taskAt s' k).«at» = (taskAt s k).«at»)
    (ho : s.outOfWorkflow = true → s'.outOfWorkflow = true) : EndedState s' := by
  have hmem : ∀ v ∈ s'.tasks, ∃ k < s.tasks.length, v = taskAt s' k := fun v hv => by
    obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem hv
    exact ⟨k, by omega, by simp [taskAt, List.getD_eq_getElem?_getD, hk']⟩
  have hold : ∀ k < s.tasks.length, (isDone (taskAt s k) = true ∨ Unstarted (taskAt s k)) ∧
      (taskAt s k).wait = "" := fun k hk' =>
    h.2 (taskAt s k) (show s.tasks.getD k default ∈ s.tasks from Rows.getD_mem hk')
  refine ⟨?_, fun v hv => ?_⟩
  · rcases h.1 with ho' | ⟨t, ht, hv⟩
    · exact Or.inl (ho ho')
    · right
      obtain ⟨k, hk', rfl⟩ := List.getElem_of_mem ht
      have hk2 : k < s'.tasks.length := by omega
      have hm' : taskAt s' k ∈ s'.tasks := show s'.tasks.getD k default ∈ s'.tasks from Rows.getD_mem hk2
      have e : taskAt s k = s.tasks[k] := by simp [taskAt, List.getD_eq_getElem?_getD, hk']
      refine ⟨taskAt s' k, hm', ?_⟩
      rw [(hk k hk').1, e]
      exact hv
  · obtain ⟨k, hk', rfl⟩ := hmem v hv
    obtain ⟨h1, h2, h3⟩ := hk k hk'
    obtain ⟨hdu, h4⟩ := hold k hk'
    refine ⟨?_, by rw [h2, h4]⟩
    rcases hdu with hd | hu
    · left
      unfold isDone at hd ⊢
      rw [h1]
      exact hd
    · exact Or.inr ⟨h1.trans hu.1, h2.trans hu.2.1, h3.trans hu.2.2⟩

/-- A write that keeps the tasks and the issue's leave keeps the ended state. -/
theorem ended_same {s s' : State} (h : EndedState s) (ht : s'.tasks = s.tasks)
    (ho : s'.outOfWorkflow = s.outOfWorkflow) : EndedState s' :=
  ended_carry h (by rw [ht]) (fun k _ => by simp [taskAt, ht]) (fun h' => ho.trans h')

/-- A state with no tasks and its rows sorted keeps `HeadsKept`. -/
theorem headsKept_of_nil {s : State} (hr : RowsSorted s.rows) (hn : s.tasks = []) : HeadsKept s :=
  ⟨hr, fun u hu => by rw [hn] at hu; exact absurd hu List.not_mem_nil,
    fun u hu => by rw [hn] at hu; exact absurd hu List.not_mem_nil⟩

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
    (ho : y.s.outOfWorkflow = x.s.outOfWorkflow) : EW a y := ⟨by rw [ht]; exact h.1, ho.trans h.2⟩

theorem EW.ended {a : State} {x : Stepping} (ha : EndedState a) (h : EW a x) : EndedState x.s := by
  refine ⟨?_, fun t ht => ?_⟩
  · rcases ha.1 with ho | ⟨t, ht, hv⟩
    · exact Or.inl (h.2.trans ho)
    · right
      have hm : endedView t ∈ x.s.tasks.map endedView := by rw [h.1]; exact List.mem_map.mpr ⟨t, ht, rfl⟩
      obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
      simp only [endedView, Prod.mk.injEq] at he
      exact ⟨u, hu, he.2.1.trans hv⟩
  · have hm : endedView t ∈ a.tasks.map endedView := by rw [← h.1]; exact List.mem_map.mpr ⟨t, ht, rfl⟩
    obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
    simp only [endedView, Prod.mk.injEq] at he
    obtain ⟨hdu, hw⟩ := ha.2 u hu
    refine ⟨?_, by rw [← he.2.2.1]; exact hw⟩
    rcases hdu with hd | hus
    · left
      unfold isDone at hd ⊢
      rw [← he.2.1]
      exact hd
    · exact Or.inr ⟨by rw [← he.2.1]; exact hus.1, by rw [← he.2.2.1]; exact hus.2.1,
        by rw [← he.2.2.2]; exact hus.2.2⟩

/-- In an ended state each task at an index, or the default past the list, is not passed, held or awaiting its
children, waits for nothing, and runs only where it waits at no act (`Unstarted`, at place 0). -/
theorem ended_getD {s : State} (h : EndedState s) (i : Nat) :
    ((s.tasks.getD i default).state ≠ TaskRunning ∨ (s.tasks.getD i default).«at» = 0) ∧
      (s.tasks.getD i default).state ≠ TaskPassed ∧
      (s.tasks.getD i default).state ≠ TaskHeldForChildren ∧ (s.tasks.getD i default).state ≠ TaskHeld ∧
      (s.tasks.getD i default).state ≠ TaskAwaitingChildren ∧ (s.tasks.getD i default).wait = "" := by
  rcases getD_mem_or (l := s.tasks) i with hm | hd
  · obtain ⟨h1, h2⟩ := h.2 _ hm
    rcases h1 with h1 | hu
    · unfold isDone at h1
      refine ⟨Or.inl ?_, ?_, ?_, ?_, ?_, h2⟩ <;> intro he <;> rw [he] at h1 <;> exact absurd h1 (by decide)
    · refine ⟨Or.inr hu.2.2, ?_, ?_, ?_, ?_, h2⟩ <;> intro he <;> rw [hu.1] at he <;> exact absurd he (by decide)
  · rw [hd]
    exact ⟨Or.inl (by decide), by decide, by decide, by decide, by decide, rfl⟩

/-- In an ended state a task at an index that stands at a step of its line does not run: one that runs waits at no
act, and place 0 is no step (`stepAt`). -/
theorem ended_not_running {s : State} (h : EndedState s) (i : Nat)
    (hok : (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).2 = true) :
    (s.tasks.getD i default).state ≠ TaskRunning := by
  rcases (ended_getD h i).1 with h1 | h0
  · exact h1
  · rw [h0] at hok
    exact absurd hok (by simp [stepAt])

/-- A task not passed, held or awaiting its children, which runs only at place 0, stands verifying or done, or at no
step of its line (`Admitted`). -/
theorem standing_ended {t : Task} (h1 : t.state ≠ TaskRunning ∨ t.«at» = 0) (h2 : t.state ≠ TaskPassed)
    (h3 : t.state ≠ TaskHeldForChildren) (h4 : t.state ≠ TaskHeld) (h5 : t.state ≠ TaskAwaitingChildren) :
    standing t = Verifying ∨ standing t = Done ∨ standing t = Admitted := by
  unfold standing
  split
  · rename_i hc
    simp only [Bool.or_eq_true, beq_iff_eq] at hc
    have h0 : t.«at» = 0 := by
      rcases hc with hc | hc
      · exact h1.resolve_left (fun hn => hn hc)
      · exact absurd hc h2
    have hok : (stepAt t t.«at»).2 = false := by rw [h0]; simp [stepAt]
    rw [show (stepAt t t.«at») = ((stepAt t t.«at»).1, (stepAt t t.«at»).2) from rfl, hok]
    exact Or.inr (Or.inr rfl)
  split
  · rename_i hc
    simp only [Bool.or_eq_true, beq_iff_eq] at hc
    rcases hc with hc | hc
    · exact absurd hc h3
    · exact absurd hc h4
  split
  · rename_i hc
    simp only [beq_iff_eq] at hc
    exact absurd hc h5
  split
  · exact Or.inl rfl
  · exact Or.inr (Or.inl rfl)

theorem ended_standing {s : State} (h : EndedState s) (i : Nat) :
    standing (s.tasks.getD i default) = Verifying ∨ standing (s.tasks.getD i default) = Done ∨
      standing (s.tasks.getD i default) = Admitted := by
  obtain ⟨h1, h2, h3, h4, h5, -⟩ := ended_getD h i
  exact standing_ended h1 h2 h3 h4 h5

/-- An ended state's settle reruns no done attester (`rerunsDone`): out of the workflow, or a task verifying. -/
theorem rerunsDone_ended {s : State} (h : EndedState s) (t : Task) : rerunsDone s t = false := by
  rcases h.1 with ho | ⟨u, hu, hv⟩
  · simp [rerunsDone, ho]
  · have hany : s.tasks.any (fun u => u.state == TaskVerifying) = true :=
      List.any_eq_true.mpr ⟨u, hu, by simp [hv]⟩
    simp [rerunsDone, hany]

/-- A loop whose every pass from `b` leaves `b` leaves `b`. -/
theorem forIn_fix {α β : Type} (l : List α) (b : β) (f : α → β → Id (ForInStep β))
    (h : ∀ x ∈ l, f x b = pure (ForInStep.yield b)) : forIn l b f = pure b := by
  induction l with
  | nil => rfl
  | cons x l ih =>
    rw [List.forIn_cons, h x List.mem_cons_self]
    exact ih fun y hy => h y (List.mem_cons_of_mem _ hy)

theorem EW.rerunDone {a : State} {x : Stepping} (ha : EndedState a) (h : EW a x)
    (hN : (x.s.tasks.map (·.id)).Nodup) : EW a (Workflow.rerunDone x) := by
  have hx := h.ended ha
  by_cases hg : x.s.attests = false ∨ x.s.lingers = true
  · have e : Workflow.rerunDone x = x := by
      unfold Workflow.rerunDone
      rcases hg with hg | hg <;> simp [hg]
    rw [e]; exact h
  · refine h.calm ?_ (RerunDone.rerunDone_outOfWorkflow x)
    rw [(RerunDone.rerunDone_tasks x hN hg).1]
    have hid : ∀ t ∈ x.s.tasks, RerunDone.rerunOf x.s t = t := fun t _ => by
      simp [RerunDone.rerunOf, rerunsDone_ended hx t]
    rw [List.map_congr_left hid, List.map_id']

/-- The finish of the attestations leaves an ended state's tasks: none is passed. -/
theorem finishAttested_ended {x : Stepping} (hx : EndedState x.s) :
    (Workflow.finishAttested x).s.tasks = x.s.tasks ∧
      (Workflow.finishAttested x).s.outOfWorkflow = x.s.outOfWorkflow := by
  have hW := SettleFrame.whole_finishAttested x
  refine ⟨?_, (SettleKeeps.Kept.finishAttested (SettleKeeps.Kept.refl x)).2.2.2.2.2.1⟩
  have hlen : (Workflow.finishAttested x).s.tasks.length = x.s.tasks.length := by
    simpa using congrArg List.length hW.1.2.2.1
  have hget : ∀ i, (Workflow.finishAttested x).s.tasks.getD i default = x.s.tasks.getD i default := fun i => by
    rcases hW.2 i with e | ⟨hp, -⟩
    · exact e
    · exact absurd hp (ended_getD hx i).2.1
  refine List.ext_getElem hlen fun i h1 h2 => ?_
  have := hget i
  rwa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h1, Option.getD_some, List.getD_eq_getElem?_getD,
    List.getElem?_eq_getElem h2, Option.getD_some] at this

/-- One pass of the settle over an ended state leaves its tasks and its leave: the finish makes nothing done, and the
loop skips every task (not passed or running). -/
theorem settlePass_ended {x : Stepping} (hx : EndedState x.s) :
    (Workflow.settlePass x).s.tasks = x.s.tasks ∧ (Workflow.settlePass x).s.outOfWorkflow = x.s.outOfWorkflow := by
  obtain ⟨hFt, hFo⟩ := finishAttested_ended hx
  have hFx : EndedState (Workflow.finishAttested x).s := by
    refine ⟨?_, ?_⟩
    · rw [hFo, hFt]; exact hx.1
    · rw [hFt]; exact hx.2
  suffices e : Workflow.settlePass x = x ∨ Workflow.settlePass x = Workflow.finishAttested x by
    rcases e with e | e <;> rw [e]
    · exact ⟨rfl, rfl⟩
    · exact ⟨hFt, hFo⟩
  unfold Workflow.settlePass
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl rfl
  · right
    refine SettleFrame.forIn_pos (P := fun _ y => y = Workflow.finishAttested x) _ _ _ rfl ?_
    intro n _ b hb
    subst hb
    obtain ⟨h1, h2, -, -, -, hw⟩ := ended_getD hFx n
    refine ⟨Workflow.finishAttested x, ?_, rfl⟩
    try dsimp only
    split
    · rename_i hc
      simp only [Bool.and_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq, beq_iff_eq] at hc
      rcases h1 with h1 | h0
      · rcases hc.1.1.2 with hc' | hc'
        · exact absurd hc' h2
        · exact absurd hc'.1.1 h1
      · exact absurd h0 hc.2
    split
    · rfl
    · rename_i hB
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hB
      rcases h1 with h1 | h0
      · exact absurd hB.1.1.1 h1
      · exact absurd (hw.symm.trans hB.1.1.2) (by decide)

theorem EW.settlePass {a : State} {x : Stepping} (ha : EndedState a) (h : EW a x) : EW a (Workflow.settlePass x) :=
  h.calm (settlePass_ended (h.ended ha)).1 (settlePass_ended (h.ended ha)).2

/-- An ended state's tasks and leave make an ended state. -/
theorem ended_of_eq {x y : State} (h : EndedState x) (ht : y.tasks = x.tasks) (ho : y.outOfWorkflow = x.outOfWorkflow) :
    EndedState y := by
  refine ⟨?_, ?_⟩
  · rw [ho, ht]; exact h.1
  · rw [ht]; exact h.2

/-- The settle of the attestations over an ended state leaves its tasks and its leave: each pass reruns nothing and
moves nothing. -/
theorem settleAttestations_ended {x : Stepping} (hx : EndedState x.s) (hN : (x.s.tasks.map (·.id)).Nodup) :
    (Workflow.settleAttestations x).s.tasks = x.s.tasks ∧
      (Workflow.settleAttestations x).s.outOfWorkflow = x.s.outOfWorkflow := by
  refine SettleRepeat.settle_inv (fun y => y.s.tasks = x.s.tasks ∧ y.s.outOfWorkflow = x.s.outOfWorkflow)
    (fun y hy => ?_) x ⟨rfl, rfl⟩
  have hy' : EndedState y.s := ended_of_eq hx hy.1 hy.2
  have hyN : (y.s.tasks.map (·.id)).Nodup := by rw [hy.1]; exact hN
  have hr : (Workflow.rerunDone y).s.tasks = y.s.tasks ∧
      (Workflow.rerunDone y).s.outOfWorkflow = y.s.outOfWorkflow := by
    refine ⟨?_, RerunDone.rerunDone_outOfWorkflow y⟩
    by_cases hg : y.s.attests = false ∨ y.s.lingers = true
    · have e : Workflow.rerunDone y = y := by
        unfold Workflow.rerunDone
        rcases hg with hg | hg <;> simp [hg]
      rw [e]
    · rw [(RerunDone.rerunDone_tasks y hyN hg).1]
      have hid : ∀ t ∈ y.s.tasks, RerunDone.rerunOf y.s t = t := fun t _ => by
        simp [RerunDone.rerunOf, rerunsDone_ended hy' t]
      rw [List.map_congr_left hid, List.map_id']
  have hrx : EndedState (Workflow.rerunDone y).s := ended_of_eq hy' hr.1 hr.2
  obtain ⟨hp1, hp2⟩ := settlePass_ended hrx
  exact ⟨hp1.trans (hr.1.trans hy.1), hp2.trans (hr.2.trans hy.2)⟩

/-- The release of tasks held for their children, the carried joins and the returns of lacking inputs skip every task
of an ended state. -/
theorem releaseHeldRetro_ended {x : Stepping} (hx : EndedState x.s) : Workflow.releaseHeldRetro x = x := by
  unfold Workflow.releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_fix _ _ _ fun ti _ => ?_
    obtain ⟨-, -, h3, -, -, -⟩ := ended_getD hx ti
    simp only [List.getD_eq_getElem?_getD] at h3
    simp [h3] <;> rfl

theorem joinCarried_ended {x : Stepping} (hx : EndedState x.s) : Workflow.joinCarried x = x := by
  unfold Workflow.joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · rw [Std.Legacy.Range.forIn_eq_forIn_range']
    refine forIn_fix _ _ _ fun ti _ => ?_
    obtain ⟨h1, -, -, -, -, -⟩ := ended_getD hx ti
    rcases h1 with h1 | h0
    · simp only [List.getD_eq_getElem?_getD] at h1
      simp [h1] <;> rfl
    · have hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = false := by
        rw [h0]; simp [stepAt]
      simp only [List.getD_eq_getElem?_getD] at hok
      simp [hok] <;> rfl

theorem returnLacking_ended {x : Stepping} (hx : EndedState x.s) : Workflow.returnLacking x = x := by
  rw [returnLacking_eq]
  split
  · rfl
  · show Id.run (forIn x.s.tasks x fun t p => pure (ForInStep.yield (lackingStep x.s t p))) = x
    rw [forIn_fix _ _ _ fun t ht => ?_]
    · rfl
    obtain ⟨hdu, hwt⟩ := hx.2 t ht
    have hb : returnsLacking x.s t = false ∧ rejoinsUnread x.s t = false := by
      have hmid : (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t)
          = false := by
        rcases hdu with hd | hu
        · unfold isDone at hd
          simp only [Bool.or_eq_true, beq_iff_eq] at hd
          have h1 : (t.state == TaskPassed) = false := by
            rcases hd with he | he <;> rw [he] <;> decide
          have h2 : (t.state == TaskRunning) = false := by
            rcases hd with he | he <;> rw [he] <;> decide
          rw [h1, h2]
          rfl
        · have h1 : (t.state == TaskPassed) = false := by rw [hu.1]; decide
          have h2 : (t.state == TaskRunning) = true := by rw [hu.1]; decide
          have h3 : (t.wait == WaitAttestation) = false := by rw [hu.2.1]; decide
          rw [h1, h2, h3]
          rfl
      constructor
      · unfold returnsLacking
        rw [hmid]
        simp
      · unfold rejoinsUnread
        rw [hmid]
        simp
    simp [lackingStep, hb.1, hb.2]

/-- The end of the runs that stand over leaves the tasks and the leave. -/
theorem endOverRuns_out (st : Stepping) (starting : Option StartPlace) :
    (endOverRuns st starting).s.outOfWorkflow = st.s.outOfWorkflow := by
  have hloop : ∀ (l : List OpenRun) (b0 : Stepping × List OpenRun) f, b0.1.s.outOfWorkflow = st.s.outOfWorkflow →
      (∀ r ∈ l, ∀ b : Stepping × List OpenRun, b.1.s.outOfWorkflow = st.s.outOfWorkflow →
        (Id.run (f r b)).value.1.s.outOfWorkflow = st.s.outOfWorkflow) →
      (Id.run (forIn l b0 f)).1.s.outOfWorkflow = st.s.outOfWorkflow :=
    fun l b0 f h0 hf => forIn_inv (fun b : Stepping × List OpenRun => b.1.s.outOfWorkflow = st.s.outOfWorkflow) h0 hf
  unfold Workflow.endOverRuns
  dsimp only [Id.run, pure, bind]
  split
  · refine hloop _ _ _ rfl fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact ((SettleKeeps.Kept.mootOwed (SettleKeeps.Kept.refl b.1)).2.2.2.2.2.1).trans hb
    · exact hb
  · refine hloop _ _ _ rfl fun r _ b hb => ?_
    dsimp only [Id.run, pure, bind]
    split
    · exact hb
    split
    · exact hb
    split
    · exact ((SettleKeeps.Kept.mootOwed (SettleKeeps.Kept.refl b.1)).2.2.2.2.2.1).trans hb
    · exact hb

theorem EW.endOverRuns {a : State} {x : Stepping} {starting : Option StartPlace} (h : EW a x) :
    EW a (Workflow.endOverRuns x starting) :=
  h.calm (_root_.ProgressLine.Workflow.endOverRuns_tasks x starting) (endOverRuns_out x starting)

/-- **`Settle` from an ended state leaves its tasks and its leave.** -/
theorem ended_settle {s : State} (at_ : Core.Time) (h : EndedState s) (hN : (s.tasks.map (·.id)).Nodup) :
    (settle s at_).1.tasks = s.tasks ∧ (settle s at_).1.outOfWorkflow = s.outOfWorkflow := by
  obtain ⟨a1, a2⟩ := settleAttestations_ended (x := { s, effects := [], «at» := at_ }) h hN
  have hx1 : EndedState (Workflow.endOverRuns (Workflow.settleAttestations { s, effects := [], «at» := at_ }) none).s :=
    ended_of_eq h ((_root_.ProgressLine.Workflow.endOverRuns_tasks _ _).trans a1) ((endOverRuns_out _ _).trans a2)
  unfold settle
  dsimp only
  rw [releaseHeldRetro_ended hx1, joinCarried_ended hx1, returnLacking_ended hx1]
  exact ⟨(_root_.ProgressLine.Workflow.endOverRuns_tasks _ _).trans a1, (endOverRuns_out _ _).trans a2⟩

theorem ended_settleStart {s : State} (at_ : Core.Time) (p : StartPlace) :
    (settleStart s at_ p).1.tasks = s.tasks ∧ (settleStart s at_ p).1.outOfWorkflow = s.outOfWorkflow :=
  ⟨_root_.ProgressLine.Workflow.endOverRuns_tasks _ _, endOverRuns_out _ _⟩

/-- What the ended state reads of a list of tasks, through `C5Reach.Places`. -/
theorem endedView_places (l : List Task) :
    l.map endedView = (C5Reach.Places l).map (fun p => (p.1, p.2.2.2.1, p.2.2.2.2, p.2.1)) := by
  simp [C5Reach.Places, endedView, List.map_map, Function.comp_def]

/-- The evidence kept by a report leaves the tasks and the leave. -/
theorem keepEvidence_out (st : Stepping) (kept : List Attestation) :
    (keepEvidence st kept).s.tasks = st.s.tasks ∧ (keepEvidence st kept).s.outOfWorkflow = st.s.outOfWorkflow := by
  unfold keepEvidence
  exact forIn_inv (fun y : Stepping => y.s.tasks = st.s.tasks ∧ y.s.outOfWorkflow = st.s.outOfWorkflow) ⟨rfl, rfl⟩
    fun _ _ b hb => hb

/-- A task written at an index with the view of the one there keeps the view of the list. -/
theorem view_put {l : List Task} {i : Nat} {T : Task} (h : endedView T = endedView (l.getD i default)) :
    (putTask l i T).map endedView = l.map endedView := by
  unfold putTask
  rw [List.map_set]
  by_cases hi : i < l.length
  · have e : endedView T = (l.map endedView)[i]'(by simpa using hi) := by
      rw [h]; simp [List.getD_eq_getElem?_getD, hi]
    rw [e]
    exact List.set_getElem_self _
  · exact List.set_eq_of_length_le (by simpa using hi)

/-- Keeping a report's attestations keeps what the ended state reads of each task and the leave: it writes the
reported task's joined head and inputs alone (`joinedOf_fields`). -/
theorem keepAttestations_view (x : Stepping) (ti : Nat) (r : Report) (kept : List Attestation) :
    (Workflow.keepAttestations x ti r kept).s.tasks.map endedView = x.s.tasks.map endedView ∧
      (Workflow.keepAttestations x ti r kept).s.outOfWorkflow = x.s.outOfWorkflow := by
  obtain ⟨e1, e2⟩ := keepEvidence_out x kept
  rw [keepAttestations_eq]
  split
  · rw [e1]; exact ⟨rfl, e2⟩
  · refine ⟨?_, e2⟩
    show (putTask (_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks ti
      (joinedOf ((_root_.ProgressLine.Workflow.keepEvidence x kept).s.tasks.getD ti default) r)).map endedView = _
    rw [e1]
    obtain ⟨j1, j2, -, j4, j5⟩ := joinedOf_fields (x.s.tasks.getD ti default) r
    exact view_put (by simp only [endedView, (shape_eq j1).1, j2, j4, j5])

theorem keep_view_of {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation} {L : List Task}
    {o : Bool} (h1 : x.s.tasks = L) (h2 : x.s.outOfWorkflow = o) :
    (Workflow.keepAttestations x ti r kept).s.tasks.map endedView = L.map endedView ∧
      (Workflow.keepAttestations x ti r kept).s.outOfWorkflow = o := by
  obtain ⟨k1, k2⟩ := keepAttestations_view x ti r kept
  subst h1 h2
  exact ⟨k1, k2⟩

/-- Rule 17's taking keeps what the ended state reads of each task and the leave (`takenSt_facts`' reading). -/
theorem takenSt_view (s : State) (t : Core.Time) (r : Report) :
    (_root_.ProgressLine.Workflow.takenSt s t r).s.tasks.map endedView = s.tasks.map endedView ∧
      (_root_.ProgressLine.Workflow.takenSt s t r).s.outOfWorkflow = s.outOfWorkflow := by
  unfold _root_.ProgressLine.Workflow.takenSt
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact keep_view_of (by rw [closeOwed_eq]; rfl) (by rw [closeOwed_eq]; rfl)
  · rw [closeOwed_eq]
    exact ⟨rfl, rfl⟩

/-- The late review's tells leave the tasks and the leave. -/
theorem tellLateReview_calm (st : Stepping) (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) :
    (tellLateReview st ti entry c row).s.tasks = st.s.tasks ∧
      (tellLateReview st ti entry c row).s.outOfWorkflow = st.s.outOfWorkflow := by
  unfold tellLateReview
  dsimp only [Id.run, pure, bind]
  refine forIn_inv (fun y : Stepping => y.s.tasks = st.s.tasks ∧ y.s.outOfWorkflow = st.s.outOfWorkflow) ⟨rfl, rfl⟩
    fun _ _ b hb => ?_
  try dsimp only
  repeat' split
  all_goals exact hb

/-- A taken report of a task of an ended state moves nothing: its task stands verifying or done, so no branch of rule
17 that moves a task runs (`afterTaken_left`, `afterTaken_late`, `afterTaken_other`). -/
theorem afterTaken_ended {s : State} (h : EndedState s) (t : Core.Time) (r : Report) :
    (_root_.ProgressLine.Workflow.afterTaken s t r).s.tasks.map endedView = s.tasks.map endedView ∧
      (_root_.ProgressLine.Workflow.afterTaken s t r).s.outOfWorkflow = s.outOfWorkflow := by
  obtain ⟨hv, ho⟩ := takenSt_view s t r
  have hst := ended_standing h (Case.index s r)
  cases hc : Case.current s r with
  | false =>
    rw [afterTaken_left hc]
    dsimp only
    refine ⟨?_, ?_⟩ <;> (repeat' split) <;> first | exact hv | exact ho
  | true =>
  cases hl : lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r with
  | true =>
    rw [afterTaken_late hc hl]
    dsimp only
    obtain ⟨e1, e2⟩ := tellLateReview_calm (_root_.ProgressLine.Workflow.takenSt s t r) (Case.index s r) (reportedRun s r).1.entry
      (carried s t r) (completedRow s t r)
    generalize tellLateReview (_root_.ProgressLine.Workflow.takenSt s t r) (Case.index s r) (reportedRun s r).1.entry
      (carried s t r) (completedRow s t r) = X at e1 e2 ⊢
    have hX : X.s.tasks.map endedView = s.tasks.map endedView ∧ X.s.outOfWorkflow = s.outOfWorkflow :=
      ⟨(congrArg (List.map endedView) e1).trans hv, e2.trans ho⟩
    split
    · exact hX
    · exact hX
  | false =>
  have hS : Case.stands s r = Verifying ∨ Case.stands s r = Done ∨ Case.stands s r = Admitted := hst
  have hp : (Case.stands s r == Planning || Case.stands s r == Retro) = false := by
    rcases hS with e | e | e <;> rw [e] <;> decide
  have hi : (Case.stands s r == Implementing) = false := by rcases hS with e | e | e <;> rw [e] <;> decide
  have ht : (Case.stands s r == Testing || Case.stands s r == StepPhase) = false := by
    rcases hS with e | e | e <;> rw [e] <;> decide
  have hr : (Case.stands s r == Reviewing) = false := by rcases hS with e | e | e <;> rw [e] <;> decide
  rw [afterTaken_other hc hl hp hi ht hr]
  generalize _root_.ProgressLine.Workflow.takenSt s t r = X at hv ho ⊢
  unfold readStep rateStep
  refine ⟨?_, ?_⟩ <;> (repeat' split) <;> first | exact hv | exact ho

/-- A report of an ended state moves nothing: a refusal writes no task, and a taken report's stepping keeps what the
ended state reads (`afterTaken_ended`), which the settle keeps (`settleAttestations_ended`). -/
theorem report_ended {s : State} (h : EndedState s) (hN : (s.tasks.map (·.id)).Nodup) (t : Core.Time) (r : Report) :
    (report s t r).1.tasks.map endedView = s.tasks.map endedView ∧ (report s t r).1.outOfWorkflow = s.outOfWorkflow := by
  have hrf : ∀ (X : Stepping) (status : Int64) (code w : String), X.s.tasks = s.tasks →
      X.s.outOfWorkflow = s.outOfWorkflow →
      (refuse X status code w).1.tasks.map endedView = s.tasks.map endedView ∧
        (refuse X status code w).1.outOfWorkflow = s.outOfWorkflow := fun X _ _ _ e o => by
    show X.s.tasks.map endedView = _ ∧ X.s.outOfWorkflow = _
    rw [e, o]; exact ⟨rfl, rfl⟩
  rcases report_cases s r with h' | h' | h' | h' | h' | h' | h' | h' | h' | h' | ⟨hJ, hRL⟩ | h'
  · rw [report_invalidReturnTo h']; exact hrf _ _ _ _ rfl rfl
  · rw [report_appliedSame h']; exact ⟨rfl, rfl⟩
  · rw [report_changedRetry h']; exact hrf _ _ _ _ rfl rfl
  · rw [report_writeFailed h']; exact hrf _ _ _ _ rfl rfl
  · rw [report_noRun h']
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]; exact ⟨rfl, rfl⟩
    · rw [h1]; exact hrf _ _ _ _ rfl rfl
  · obtain ⟨w, hw⟩ := report_stale (t := t) h'
    rw [hw]; exact hrf _ _ _ _ rfl rfl
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h'
    rw [hw]; exact hrf _ _ _ _ rfl rfl
  · obtain ⟨w, hw⟩ := report_author (t := t) h'
    rw [hw]; exact hrf _ _ _ _ rfl rfl
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h'
    rw [hw]; exact hrf _ _ _ _ rfl rfl
  · obtain ⟨w, hw⟩ := report_behind (t := t) h'
    rw [hw]
    refine hrf _ _ _ _ ?_ ?_ <;> (repeat' split) <;> rfl
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact hrf _ _ _ _ rfl rfl
    · rw [hw]; exact hrf _ _ _ _ rfl rfl
  · rw [report_afterTaken h']
    obtain ⟨a1, a2⟩ := afterTaken_ended h t r
    have hA : EndedState (_root_.ProgressLine.Workflow.afterTaken s t r).s := EW.ended (x := _root_.ProgressLine.Workflow.afterTaken s t r) h ⟨a1, a2⟩
    have hAN : ((_root_.ProgressLine.Workflow.afterTaken s t r).s.tasks.map (·.id)).Nodup := by
      have e : (_root_.ProgressLine.Workflow.afterTaken s t r).s.tasks.map (·.id) = s.tasks.map (·.id) := by
        have h' := congrArg (List.map (·.1)) a1
        simpa [List.map_map, endedView, Function.comp_def] using h'
      rw [e]; exact hN
    obtain ⟨b1, b2⟩ := settleAttestations_ended hA hAN
    show (Workflow.settleAttestations (_root_.ProgressLine.Workflow.afterTaken s t r)).s.tasks.map endedView = _ ∧
      (Workflow.settleAttestations (_root_.ProgressLine.Workflow.afterTaken s t r)).s.outOfWorkflow = _
    rw [b1, b2]
    exact ⟨a1, a2⟩

/-- An own pull request event over an ended state moves nothing: no task stands at its merge or its implementation. -/
theorem pullRequestEvent_ended {s : State} (h : EndedState s) (at_ : Core.Time) (p : PullRequestEvent) :
    (pullRequestEvent s at_ p).1.tasks = s.tasks ∧ (pullRequestEvent s at_ p).1.outOfWorkflow = s.outOfWorkflow := by
  unfold pullRequestEvent
  dsimp only [Id.run, pure, bind]
  split
  · refine ⟨?_, ?_⟩ <;> first | rfl | trivial
  · generalize taskIndex s.tasks p.task = q
    rcases q with ⟨ti, found⟩
    dsimp only
    have hM : (standing (s.tasks.getD ti default) == Merging) = false := by
      rcases ended_standing h ti with e | e | e <;> rw [e] <;> decide
    have hI : (standing (s.tasks.getD ti default) != Implementing) = true := by
      rcases ended_standing h ti with e | e | e <;> rw [e] <;> decide
    simp only [hM, hI, Bool.and_false, Bool.or_true, Bool.false_eq_true, ↓reduceIte]
    refine ⟨?_, ?_⟩ <;> first | rfl | trivial

/-- `agentAvailable` over an ended state moves nothing: it moots waits, and no waiter's task waits for its agent. -/
theorem agentAvailable_ended {s : State} (h : EndedState s) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    (agentAvailable s at_ g point).1.tasks = s.tasks ∧
      (agentAvailable s at_ g point).1.outOfWorkflow = s.outOfWorkflow := by
  let P : Stepping × Nat → Prop := fun b => b.1.s.tasks = s.tasks ∧ b.1.s.outOfWorkflow = s.outOfWorkflow
  have hL : ∀ (l : List AgentWaiter) (b0 : Stepping × Nat)
      (f : AgentWaiter → Stepping × Nat → Id (ForInStep (Stepping × Nat))), P b0 →
      (∀ w ∈ l, ∀ b : Stepping × Nat, P b → P (Id.run (f w b)).value) → P (Id.run (forIn l b0 f)) :=
    fun l b0 f h0 hf => forIn_inv P h0 hf
  have hmoot : ∀ (b : Stepping) (i : Nat) (by_ : Core.Withdrawal), (mootAgentWait b i by_).s.tasks = b.s.tasks ∧
      (mootAgentWait b i by_).s.outOfWorkflow = b.s.outOfWorkflow := fun _ _ _ => ⟨rfl, rfl⟩
  have hstart : ∀ (b : Stepping × Nat), P b → ¬ invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" :=
    fun b hb h3 => by
      have hw := (Close.invalidAgentWait_keeps h3).2.2.1
      rw [hb.1] at hw
      rw [(ended_getD h _).2.2.2.2.2] at hw
      exact absurd hw (by decide)
  unfold agentAvailable
  split
  · refine ⟨?_, ?_⟩ <;> first | rfl | trivial
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    have h0 : P ({ s, effects := [], «at» := at_ }, 0) := ⟨rfl, rfl⟩
    split
    · split
      · refine hL _ _ _ h0 fun w _ b hb => ?_
        split
        · split
          · exact ⟨(hmoot _ _ _).1.trans hb.1, (hmoot _ _ _).2.trans hb.2⟩
          · exact hb
        · exact hb
      · refine hL _ _ _ (hL _ _ _ h0 fun w _ b hb => ?_) fun w _ b hb => ?_
        · split
          · split
            · exact ⟨(hmoot _ _ _).1.trans hb.1, (hmoot _ _ _).2.trans hb.2⟩
            · exact hb
          · exact hb
        · split
          · exact hb
          · rename_i hc
            simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
            obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, -⟩ := hc
            exact absurd (by simpa using h3) (hstart b hb)
    · split
      · refine ⟨?_, ?_⟩ <;> first | rfl | trivial
      · refine hL _ _ _ h0 fun w _ b hb => ?_
        split
        · exact hb
        · rename_i hc
          simp only [Bool.not_eq_true, Bool.or_eq_false_iff] at hc
          obtain ⟨⟨⟨⟨-, -⟩, h3⟩, -⟩, -⟩ := hc
          exact absurd (by simpa using h3) (hstart b hb)

/-- `awaitAgent` over an ended state changes nothing: its start names the step its task stands at, and a task of an
ended state that stands at a step does not run (`AwaitAgentRepeat.Takes`, `ended_not_running`). -/
theorem awaitAgent_ended {s : State} (h : EndedState s) (at_ : Core.Time) (start : Owe) :
    (awaitAgent s at_ start).1 = s := by
  rcases AwaitAgentRepeat.awaitAgent_cases s at_ start with e | ⟨ti, stp, hT, -, -, -⟩ | ⟨ti, stp, hT, -, -, -⟩ |
      ⟨ti, stp, since, hT, -, -⟩
  · rw [e]
  all_goals
    refine absurd hT.2.2.2.1 (ended_not_running h ti ?_)
    rw [hT.2.2.1, hT.2.1]

/-- A state that keeps an ended state's view of each task and its leave is ended. -/
theorem ended_of_view {a b : State} (ha : EndedState a) (hv : b.tasks.map endedView = a.tasks.map endedView)
    (ho : b.outOfWorkflow = a.outOfWorkflow) : EndedState b :=
  EW.ended (x := { s := b, effects := [], «at» := 0 }) ha ⟨hv, ho⟩

/-- A state that keeps an ended state's view of each task is ended wherever its own first clause holds: out of the
workflow, or holding a task of the ended state that verifies. -/
theorem ended_of_viewK {a b : State} (ha : EndedState a) (hv : b.tasks.map endedView = a.tasks.map endedView)
    (hf : b.outOfWorkflow = true ∨ ∃ t ∈ a.tasks, t.state = TaskVerifying) : EndedState b := by
  have hsecond : ∀ t ∈ b.tasks, (isDone t = true ∨ Unstarted t) ∧ t.wait = "" := by
    intro t ht
    have hm : endedView t ∈ a.tasks.map endedView := by rw [← hv]; exact List.mem_map.mpr ⟨t, ht, rfl⟩
    obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
    simp only [endedView, Prod.mk.injEq] at he
    obtain ⟨hdu, hw⟩ := ha.2 u hu
    refine ⟨?_, by rw [← he.2.2.1]; exact hw⟩
    rcases hdu with hd | hus
    · left
      unfold isDone at hd ⊢
      rw [← he.2.1]
      exact hd
    · exact Or.inr ⟨by rw [← he.2.1]; exact hus.1, by rw [← he.2.2.1]; exact hus.2.1,
        by rw [← he.2.2.2]; exact hus.2.2⟩
  refine ⟨?_, hsecond⟩
  rcases hf with ho | ⟨t, ht, htv⟩
  · exact Or.inl ho
  · right
    have hm : endedView t ∈ b.tasks.map endedView := by rw [hv]; exact List.mem_map.mpr ⟨t, ht, rfl⟩
    obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
    simp only [endedView, Prod.mk.injEq] at he
    exact ⟨u, hu, he.2.1.trans htv⟩

/-- **Every core event from an ended state keeps what it reads**: each task's id, state and wait, and the leave. -/
theorem step_ended (s : State) (e : Event) (h : EndedState s) (hN : (s.tasks.map (·.id)).Nodup) :
    (step s e).1.tasks.map endedView = s.tasks.map endedView ∧ (step s e).1.outOfWorkflow = s.outOfWorkflow := by
  have heq : ∀ {s' : State}, s'.tasks = s.tasks → s'.outOfWorkflow = s.outOfWorkflow →
      s'.tasks.map endedView = s.tasks.map endedView ∧ s'.outOfWorkflow = s.outOfWorkflow :=
    fun ht ho => ⟨by rw [ht], ho⟩
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact report_ended h hN _ _
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    rw [closeOwed_eq]
    refine ⟨?_, ?_⟩ <;> first | rfl | trivial
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact heq (pullRequestEvent_ended h _ _).1 (pullRequestEvent_ended h _ _).2
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact heq (agentAvailable_ended h _ _ _).1 (agentAvailable_ended h _ _ _).2
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    rw [awaitAgent_ended h]
    refine ⟨?_, ?_⟩ <;> first | rfl | trivial
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    exact heq (ended_settle _ h hN).1 (ended_settle _ h hN).2
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    exact heq (ended_settleStart _ _).1 (ended_settleStart _ _).2
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact heq (agentAvailable_ended h _ _ _).1 (agentAvailable_ended h _ _ _).2
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    refine ⟨?_, ?_⟩ <;> first | rfl | trivial

/-- Two lists the ended state reads the same keep each task's state, index by index. -/
theorem endedView_state {a b : List Task} (h : b.map endedView = a.map endedView) (i : Nat) :
    (b.getD i default).state = (a.getD i default).state := by
  have hl : b.length = a.length := by simpa using congrArg List.length h
  have hopt : (b.map endedView)[i]? = (a.map endedView)[i]? := by rw [h]
  rw [List.getElem?_map, List.getElem?_map] at hopt
  rcases hb : b[i]? with _ | u
  · have ha : a[i]? = none := by
      rcases ha' : a[i]? with _ | v
      · rfl
      · rw [hb, ha'] at hopt; exact absurd hopt (by simp)
    rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, hb, ha]
  · rcases ha : a[i]? with _ | v
    · rw [hb, ha] at hopt; exact absurd hopt (by simp)
    · rw [hb, ha] at hopt
      simp only [Option.map_some, Option.some.injEq, endedView, Prod.mk.injEq] at hopt
      rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, hb, ha]
      exact hopt.2.1

/-- In an ended state a task waits at no act exactly where it runs: a done or verifying task does not run, and a
running one stands at place 0 and waits for nothing. -/
theorem ended_unstarted_iff {s : State} (h : EndedState s) (i : Nat) :
    Unstarted (s.tasks.getD i default) ↔ (s.tasks.getD i default).state = TaskRunning := by
  refine ⟨fun hu => hu.1, fun hr => ?_⟩
  obtain ⟨h1, -, -, -, -, hw⟩ := ended_getD h i
  exact ⟨hr, hw, h1.resolve_left (fun hn => hn hr)⟩

/-- An ended state that keeps an earlier one's task shapes and what the ended state reads keeps its `StartsKept`:
each task that has started there had started, none waits for its agent, and each need names a task as it did. -/
theorem startsKept_ended {a b : State} (ha : EndedState a) (hb : EndedState b) (hS : StartsKept a)
    (hsh : b.tasks.map shape = a.tasks.map shape) (hv : b.tasks.map endedView = a.tasks.map endedView) :
    StartsKept b := by
  refine ⟨needsStarted_of hsh (fun i => ?_) hS.1, fun t ht hw => ?_⟩
  · rw [ended_unstarted_iff hb i, ended_unstarted_iff ha i, endedView_state hv i]
  · rw [(hb.2 t ht).2] at hw
    exact absurd hw (by decide)

/-- **Every core event keeps an ended state ended and its `StartsKept`.** -/
theorem step_endedK (s : State) (e : Event) (h : EndedState s) (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : EndedState (step s e).1 ∧ StartsKept (step s e).1 := by
  obtain ⟨hv, ho⟩ := step_ended s e h hN
  have hE := ended_of_view h hv ho
  obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
  refine ⟨hE, startsKept_ended h hE hS ?_ hv⟩
  rw [hx]; exact hD.2.1

/-! ### Every engine write from an ended state -/

/-- An ended state whose every task is done or verifying, each need naming a task, keeps `StartsKept`: every task has
started, and none waits for its agent. -/
theorem startsKept_of_ended {s : State} (h : EndedState s) (hd : ∀ t ∈ s.tasks, isDone t = true)
    (hex : ∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n) : StartsKept s := by
  refine ⟨fun t ht _ n hn => ⟨hex t ht n hn, fun u hu _ hU => ?_⟩, fun t ht hw => ?_⟩
  · have hdu := hd u hu
    unfold isDone at hdu
    rw [hU.1] at hdu
    exact absurd hdu (by decide)
  · rw [(h.2 t ht).2] at hw
    exact absurd hw (by decide)

/-- A write of one task that keeps its state, wait and place keeps the ended state. -/
theorem ended_set {s s' : State} {i : Nat} {T : Task} (h : EndedState s) (ht : s'.tasks = s.tasks.set i T)
    (hst : T.state = (s.tasks.getD i default).state) (hw : T.wait = (s.tasks.getD i default).wait)
    (hat : T.«at» = (s.tasks.getD i default).«at» := by rfl)
    (ho : s'.outOfWorkflow = s.outOfWorkflow := by rfl) : EndedState s' := by
  refine ended_carry h (by rw [ht, List.length_set]) (fun k hk => ?_) (fun h' => ho.trans h')
  show (s'.tasks.getD k default).state = (s.tasks.getD k default).state ∧
    (s'.tasks.getD k default).wait = (s.tasks.getD k default).wait ∧
    (s'.tasks.getD k default).«at» = (s.tasks.getD k default).«at»
  rw [ht]
  by_cases hik : i = k
  · subst hik
    rw [C5Frames.getD_set_self hk]
    exact ⟨hst, hw, hat⟩
  · rw [getD_set_ne hik]
    exact ⟨rfl, rfl, rfl⟩

/-- A write of one list of tasks that keeps each task's shape and what the ended state reads of it keeps the ended
state and `StartsKept`. -/
theorem ended_mapK {s s' : State} (h : EndedState s) (hS : StartsKept s)
    (hsh : s'.tasks.map shape = s.tasks.map shape) (hv : s'.tasks.map endedView = s.tasks.map endedView)
    (ho : s'.outOfWorkflow = s.outOfWorkflow) : EndedState s' ∧ StartsKept s' := by
  have hE : EndedState s' := ended_of_view h hv ho
  exact ⟨hE, startsKept_ended h hE hS hsh hv⟩

/-- A write that keeps every task and the issue's leave keeps the ended state and `StartsKept`. -/
theorem ended_sameK {s s' : State} (h : EndedState s) (hS : StartsKept s) (ht : s'.tasks = s.tasks)
    (ho : s'.outOfWorkflow = s.outOfWorkflow := by rfl) : EndedState s' ∧ StartsKept s' :=
  ended_mapK h hS (by rw [ht]) (by rw [ht]) ho

/-- A write of one task that keeps its shape and what the ended state reads of it keeps the ended state and
`StartsKept`. -/
theorem ended_setK {s s' : State} {i : Nat} {T : Task} (h : EndedState s) (hS : StartsKept s)
    (ht : s'.tasks = putTask s.tasks i T)
    (hsh : shape T = shape (s.tasks.getD i default) := by rfl)
    (hvw : endedView T = endedView (s.tasks.getD i default) := by rfl)
    (ho : s'.outOfWorkflow = s.outOfWorkflow := by rfl) : EndedState s' ∧ StartsKept s' := by
  refine ended_mapK h hS ?_ ?_ ho
  · rw [ht]
    unfold putTask
    rw [List.map_set]
    by_cases hi : i < s.tasks.length
    · have e : shape T = (s.tasks.map shape)[i]'(by simpa using hi) := by
        rw [hsh]; simp [List.getD_eq_getElem?_getD, hi]
      rw [e]
      exact List.set_getElem_self _
    · exact List.set_eq_of_length_le (by simpa using hi)
  · rw [ht]
    exact view_put hvw

/-- `x` keeps `s`'s tasks and the issue's leave. -/
def CalmAs (s x : State) : Prop := x.tasks = s.tasks ∧ x.outOfWorkflow = s.outOfWorkflow

theorem calmAs_refl (s : State) : CalmAs s s := ⟨rfl, rfl⟩

theorem calm_of {s x y : State} (h : CalmAs s x) (ht : y.tasks = x.tasks) (ho : y.outOfWorkflow = x.outOfWorkflow) :
    CalmAs s y := ⟨ht.trans h.1, ho.trans h.2⟩

/-- The engine's settle of a round that is not open writes nothing (`engineReviewRound`'s default round). -/
theorem engineSettleReview_closed {st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (ho : reviewRoundOpen (st.s.tasks.getD ti default) = false) :
    engineSettleReview st ti row before said answered = some st := by
  have ho' : reviewRoundOpen (st.s.tasks[ti]?.getD default) = false := by
    simpa [List.getD_eq_getElem?_getD] using ho
  unfold engineSettleReview engineReviewRound
  simp [ho'] <;> rfl

/-- No round is open over a loaded task of an ended state: a task with an open round runs and stands at a step, and a
task of an ended state that stands at a step does not run (`running_of_open`, `ended_not_running`). -/
theorem reviewOpen_ended {s : State} (h : EndedState s) {ti : Nat} (hl : LoadedState (s.tasks.getD ti default)) :
    reviewRoundOpen (s.tasks.getD ti default) = false := by
  cases ho : reviewRoundOpen (s.tasks.getD ti default)
  · rfl
  · exact absurd (running_of_open ho hl).1 (ended_not_running h ti (running_of_open ho hl).2)

theorem ended_settle_core {s : State} {x st : Stepping} {ti : Nat} {row : Row} {before : Round} {said : String}
    {answered : Bool} (h : EndedState s) (hc : CalmAs s x.s)
    (hl : LoadedState (s.tasks.getD ti default)) (hst : engineSettleReview x ti row before said answered = some st) :
    CalmAs s st.s := by
  have ho : reviewRoundOpen (x.s.tasks.getD ti default) = false := by rw [hc.1]; exact reviewOpen_ended h hl
  rw [engineSettleReview_closed ho] at hst
  cases hst
  exact hc

set_option maxHeartbeats 1000000 in
/-- **The engine's review handler over an ended state moves nothing**: its exits write rows, linked pull requests
and the move time, and its settle finds no open round. -/
theorem reviewHandler_ended {s : State} {at_ : Core.Time} {v : ReviewFact} (h : EndedState s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    CalmAs s (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by
  unfold _root_.ProgressLine.Workflow.reviewHandler
  generalize hx : taskIndex s.tasks v.task = x at hl
  obtain ⟨ti, found⟩ := x
  dsimp only at hl
  generalize hb : ({ s := s, effects := [], «at» := at_ } : Stepping) = b
  have hbs : b.s = s := by rw [← hb]
  have hC : CalmAs s b.s := by rw [hbs]; exact calmAs_refl s
  dsimp only [Id.run, pure, bind]
  have hC2 : CalmAs s (seeReview b v).s := by
    unfold _root_.ProgressLine.Workflow.seeReview
    split
    · exact calm_of hC rfl rfl
    · exact hC
  generalize seeReview b v = b2 at hC2
  generalize s.tasks.getD ti default = t
  generalize rowAt s.rows t.id (rolePlace t Reviewer) Reviewer = row0
  generalize (entryRun s.runs t.id (rolePlace t Reviewer) Reviewer).1 = en
  cases found
  · simp only [Bool.not_false, Bool.true_or, ↓reduceIte]
    exact calmAs_refl s
  · repeat' (first
      | with_reducible refine hk_fst_ite (P := CalmAs s) ?_ ?_
      | refine hk_settleMatch (P := CalmAs s) (calmAs_refl s) fun st hst => ended_settle_core h ?_ hl hst)
    all_goals first
      | with_reducible exact calmAs_refl s
      | exact calm_of hC rfl rfl
      | exact calm_of hC2 rfl rfl

theorem roundSettle_ended {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (h : EndedState s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    CalmAs s (roundSettle s at_ task before said answered).1 := by
  unfold roundSettle
  generalize hx : taskIndex s.tasks task = x at hl
  obtain ⟨ti, found⟩ := x
  dsimp only at hl ⊢
  cases found
  · exact calmAs_refl s
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    split
    · rename_i st hst
      exact ended_settle_core (x := { s := s, effects := [], «at» := at_ }) h (calmAs_refl s) hl hst
    · exact calmAs_refl s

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
    (HeadsKept s' ∨ EndedState s') ∧ StartsKept s' := by
  have hverT : ∃ t ∈ s.tasks, t.state = TaskVerifying := by
    rcases h.1 with ho | ht
    · exact absurd (ho.symm.trans hout) (by decide)
    · exact ht
  have hver : VersionRules.verifying s = true := by
    obtain ⟨t, ht, htv⟩ := hverT
    exact List.any_eq_true.mpr ⟨t, ht, by simp [htv]⟩
  have fin : EndedState s' ∧ StartsKept s' → (HeadsKept s' ∨ EndedState s') ∧ StartsKept s' :=
    fun hE => ⟨Or.inr hE.1, hE.2⟩
  have hmapK : ∀ {s'' : State}, s''.tasks.length = s.tasks.length →
      (∀ k < s.tasks.length, (taskAt s'' k).id = (taskAt s k).id ∧
        (taskAt s'' k).needs = (taskAt s k).needs ∧
        endedView (taskAt s'' k) = endedView (taskAt s k)) →
      (s''.outOfWorkflow = true ∨ ∃ t ∈ s.tasks, t.state = TaskVerifying) →
      EndedState s'' ∧ StartsKept s'' := by
    intro s'' hl hk ho
    have hall : ∀ k, (taskAt s'' k).id = (taskAt s k).id ∧ (taskAt s'' k).needs = (taskAt s k).needs ∧
        endedView (taskAt s'' k) = endedView (taskAt s k) := by
      intro k
      by_cases hkl : k < s.tasks.length
      · exact hk k hkl
      · have e1 : taskAt s'' k = default := by
          show s''.tasks.getD k default = default
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
        have e2 : taskAt s k = default := by
          show s.tasks.getD k default = default
          rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
        rw [e1, e2]
        exact ⟨rfl, rfl, rfl⟩
    have hv : s''.tasks.map endedView = s.tasks.map endedView :=
      List.ext_getElem (by rw [List.length_map, List.length_map, hl]) fun n h1 h2 => by
        simp only [List.getElem_map]
        have e := (hall n).2.2
        simp only [taskAt, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1),
          List.getElem?_eq_getElem (by simpa using h2), Option.getD_some] at e
        exact e
    have hE : EndedState s'' := ended_of_viewK h hv ho
    refine ⟨hE, needsStarted_ofAt hl (fun i => ⟨(hall i).1, (hall i).2.1⟩) (fun i => ?_) hS.1,
      fun t ht hw => ?_⟩
    · have e := (hall i).2.2
      simp only [endedView, taskAt, Prod.mk.injEq] at e
      rw [ended_unstarted_iff hE i, ended_unstarted_iff h i, e.2.1]
    · rw [(hE.2 t ht).2] at hw
      exact absurd hw (by decide)
  cases hw with
  | readAnswer i inputs => exact fin (ended_setK h hS rfl)
  | joinAnswer i head inputs blocked hw0 => exact absurd (hw0.symm.trans (ended_getD h i).2.2.2.2.2) (by decide)
  | startRun r run rows => exact fin (ended_sameK h hS rfl)
  | retroStart r run => exact fin (ended_sameK h hS rfl)
  | retroRestart r run => exact fin (ended_sameK h hS rfl)
  | runEnd => exact fin (ended_sameK h hS rfl)
  | gitHub s' _ hg =>
    obtain ⟨-, -, hl, hk, he⟩ := hg
    exact fin (hmapK hl (fun k hk' => by rw [(hk k hk').1]; exact ⟨rfl, rfl, rfl⟩) (Or.inr hverT))
  | snapshot => exact fin (ended_sameK h hS rfl)
  | ancestry tasks hA =>
    obtain ⟨hl, hk⟩ := hA
    exact fin (hmapK hl (fun k hk' => by
      rw [show taskAt { s with tasks := tasks } k = tasks.getD k default from rfl,
        (hk k (by rw [hl]; exact hk')).1]
      exact ⟨rfl, rfl, rfl⟩) (Or.inr hverT))
  | engineMove i t merger ra hi ht _ _ _ _ _ hdone hstart hnot =>
    rcases (h.2 _ (Rows.getD_mem hi)).1 with hd | hu
    · exact absurd (Or.inr hd) hnot
    · have hut : Unstarted t := by
        cases hnu : decide (Unstarted t)
        · exact absurd (hstart hu (of_decide_eq_false hnu)).2 (by rw [hver]; decide)
        · exact of_decide_eq_true hnu
      refine fin (ended_setK (i := i) (T := t) h hS ?_ ?_ ?_ ?_)
      · exact (moveWrite_core s i t merger).1
      · rw [ht]; rfl
      · show endedView t = endedView (taskAt s i)
        unfold endedView
        have hid : t.id = (taskAt s i).id := by rw [ht]
        rw [hid, hut.1, hut.2.1, hut.2.2, hu.1, hu.2.1, hu.2.2]
      · exact moveWrite_outOfWorkflow s i t merger
  | wanted => exact fin ⟨⟨Or.inl rfl, h.2⟩, hS⟩
  | endTasks ts leave hl hk hm =>
    exact ⟨Or.inr (endTasks_ended hl hk hm), endTasks_startsKept hl hk hex⟩
  | reviewHandler «at» v hl => exact fin (ended_sameK h hS (reviewHandler_ended h hl).1 (reviewHandler_ended h hl).2)
  | roundSettle «at» task before said answered hl =>
    exact fin (ended_sameK h hS (roundSettle_ended h hl).1 (roundSettle_ended h hl).2)
  | moved => exact fin (ended_sameK h hS rfl)
  | closeHeldWrite => exact fin (ended_sameK h hS rfl)
  | tell => exact fin (ended_sameK h hS rfl)
  | waitAttest i ra _ _ hrun _ hok => exact absurd hrun (ended_not_running h i hok)
  | passHead i head passed => exact fin (ended_setK h hS rfl)
  | joinAgain i => exact fin (ended_setK h hS rfl)
  | readyJoin i hR hv => exact absurd hver (by rw [hv]; decide)
  | runStarted tasks _ hl htk =>
    exact fin (hmapK hl (fun k hk' => by
      rw [show taskAt { s with tasks := tasks } k = tasks.getD k default from rfl, (htk k hk').1]
      exact ⟨rfl, rfl, rfl⟩) (Or.inr hverT))
  | signedOff => exact fin (ended_sameK h hS rfl)
  | signOffTaken => exact fin (ended_sameK h hS rfl)
  | retroOpens => exact fin (ended_sameK h hS rfl)
  | rowWrite => exact fin (ended_sameK h hS rfl)
  | replan tasks rows planRoles _ hvo hkeep hnew hnd _ =>
    exact fin ⟨ended_replan h (hvo hout hver) hkeep hnew hnd hN,
      startsKept_replan hS hkeep hnew hnd rows planRoles⟩
  | versionChange v _ _ _ _ hfin hkeep hnd =>
    have hfin' : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "" :=
      fun t ht => ⟨(hfin t ht).1.imp id Or.inl, (hfin t ht).2⟩
    exact ⟨Or.inl (headsKept_openChange (fun t ht => written_mem_or_unstarted ht) hfin'
        (fun t ht hp => absurd hp (ended_not_passed h ht))),
      startsKept_openChange (fun t ht => written_mem_or_unstarted ht)
        (fun t ht hts => written_mem_of hN hkeep ht (unstarted_eq_false hts))
        (by rw [written_ids]; exact hnd) hfin' hS⟩
  | versionKept v _ _ _ hfin hkeep hnd =>
    exact fin ⟨ended_versionKept h hN hkeep, startsKept_versionKept hS hN hkeep hfin⟩
  | keptChange _ _ _ hkept hfin =>
    exact ⟨Or.inl (headsKept_openChange (fun t ht => Or.inl ht) hfin
        (fun t ht hp => absurd hp (ended_not_passed h ht))),
      startsKept_openChange (fun t ht => Or.inl ht) (fun t ht _ => ht) hN hfin hS⟩
  | newRun s' st «at» line rs _ htasks _ _ _ _ _ _ _ _ heq =>
    refine ⟨Or.inl (writeB_newRun hr (congrArg State.attests heq)), fun t ht _ n hn => ?_, fun v hv hw => ?_⟩
    · rw [htasks, List.mem_singleton] at ht
      subst ht
      exact absurd hn (show n ∉ ([] : List String) from List.not_mem_nil)
    · rw [htasks, List.mem_singleton] at hv
      subst hv
      rw [show ∀ a b c, (noPlanTask a b c).wait = "" from fun _ _ _ => rfl] at hw
      exact absurd hw (by decide)
  | readmitCarried s' rs _ _ hl htk _ _ _ _ _ =>
    refine fin (hmapK hl (fun k hk' => ?_) (Or.inr hverT))
    have hw : (taskAt s k).wait = "" := (ended_getD h k).2.2.2.2.2
    rw [htk k hk']
    exact ⟨rfl, rfl, by simp only [endedView, hw, ite_self]⟩
  | treeClear s' _ _ _ _ _ hl htk _ =>
    refine fin (hmapK hl (fun k hk' => ?_) (Or.inr hverT))
    rcases htk k hk' with e | ⟨-, e⟩ <;> rw [e] <;> exact ⟨rfl, rfl, rfl⟩
  | owner => exact fin (ended_sameK h hS rfl)
  | tree => exact fin (ended_sameK h hS rfl)
  | treeWaits => exact fin (ended_sameK h hS rfl)
  | childrenWaitEnd => exact fin (ended_sameK h hS rfl)
  | defaultPlanAtClose st «at» old line =>
    refine ⟨Or.inl (writeB_defaultPlan line hr), fun t ht _ n hn => ?_, fun v hv hw => ?_⟩
    · simp only [List.mem_singleton] at ht
      subst ht
      exact absurd hn (show n ∉ ([] : List String) from List.not_mem_nil)
    · simp only [List.mem_singleton] at hv
      subst hv
      exact absurd hw (show ¬ ((default : Task).wait = WaitAgent) by decide)
  | joinUnqueue i _ hrun hwj =>
    exact absurd ((ended_getD h i).2.2.2.2.2.symm.trans hwj) (by decide)

/-- Each engine write is one `HeadsNarrowed` reads, or the end of every task (`EngineWrite.endTasks`). -/
theorem narrowed_or_endTasks {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) :
    HeadsNarrowed hw ∨ ∃ ts leave, ts.length = s.tasks.length ∧
      (∀ k < s.tasks.length, ts.getD k default =
        { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                          wait := "" }) ∧
      (leave = false → ∃ t ∈ s.tasks, merges t = true) ∧
      s' = { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by
  cases hw with
  | endTasks ts leave hl hk hm => exact Or.inr ⟨ts, leave, hl, hk, hm, rfl⟩
  | readAnswer => exact Or.inl (by apply HeadsNarrowed.readAnswer <;> assumption)
  | joinAnswer => exact Or.inl (by apply HeadsNarrowed.joinAnswer <;> assumption)
  | startRun => exact Or.inl (by apply HeadsNarrowed.startRun <;> assumption)
  | retroStart => exact Or.inl (by apply HeadsNarrowed.retroStart <;> assumption)
  | retroRestart => exact Or.inl (by apply HeadsNarrowed.retroRestart <;> assumption)
  | runEnd => exact Or.inl (by apply HeadsNarrowed.runEnd <;> assumption)
  | gitHub => exact Or.inl (by apply HeadsNarrowed.gitHub <;> assumption)
  | snapshot => exact Or.inl (by apply HeadsNarrowed.snapshot <;> assumption)
  | ancestry => exact Or.inl (by apply HeadsNarrowed.ancestry <;> assumption)
  | engineMove => exact Or.inl (by apply HeadsNarrowed.engineMove <;> assumption)
  | wanted => exact Or.inl (by apply HeadsNarrowed.wanted <;> assumption)
  | reviewHandler => exact Or.inl (by apply HeadsNarrowed.reviewHandler <;> assumption)
  | roundSettle => exact Or.inl (by apply HeadsNarrowed.roundSettle <;> assumption)
  | moved => exact Or.inl (by apply HeadsNarrowed.moved <;> assumption)
  | closeHeldWrite => exact Or.inl (by apply HeadsNarrowed.closeHeldWrite <;> assumption)
  | tell => exact Or.inl (by apply HeadsNarrowed.tell <;> assumption)
  | waitAttest => exact Or.inl (by apply HeadsNarrowed.waitAttest <;> assumption)
  | passHead => exact Or.inl (by apply HeadsNarrowed.passHead <;> assumption)
  | joinAgain => exact Or.inl (by apply HeadsNarrowed.joinAgain <;> assumption)
  | readyJoin => exact Or.inl (by apply HeadsNarrowed.readyJoin <;> assumption)
  | runStarted => exact Or.inl (by apply HeadsNarrowed.runStarted <;> assumption)
  | signedOff => exact Or.inl (by apply HeadsNarrowed.signedOff <;> assumption)
  | signOffTaken => exact Or.inl (by apply HeadsNarrowed.signOffTaken <;> assumption)
  | retroOpens => exact Or.inl (by apply HeadsNarrowed.retroOpens <;> assumption)
  | rowWrite => exact Or.inl (by apply HeadsNarrowed.rowWrite <;> assumption)
  | replan => exact Or.inl (by apply HeadsNarrowed.replan <;> assumption)
  | versionChange => exact Or.inl (by apply HeadsNarrowed.versionChange <;> assumption)
  | versionKept => exact Or.inl (by apply HeadsNarrowed.versionKept <;> assumption)
  | keptChange => exact Or.inl (by apply HeadsNarrowed.keptChange <;> assumption)
  | newRun => exact Or.inl (by apply HeadsNarrowed.newRun <;> assumption)
  | readmitCarried => exact Or.inl (by apply HeadsNarrowed.readmitCarried <;> assumption)
  | treeClear => exact Or.inl (by apply HeadsNarrowed.treeClear <;> assumption)
  | owner => exact Or.inl (by apply HeadsNarrowed.owner <;> assumption)
  | tree => exact Or.inl (by apply HeadsNarrowed.tree <;> assumption)
  | treeWaits => exact Or.inl (by apply HeadsNarrowed.treeWaits <;> assumption)
  | childrenWaitEnd => exact Or.inl (by apply HeadsNarrowed.childrenWaitEnd <;> assumption)
  | defaultPlanAtClose => exact Or.inl (by apply HeadsNarrowed.defaultPlanAtClose <;> assumption)
  | joinUnqueue => exact Or.inl (by apply HeadsNarrowed.joinUnqueue <;> assumption)

/-- **Every engine write keeps `HeadsKept` or the ended state, with `StartsKept`**, from either, where the rows after
it are sorted and the tasks after it are the contract's (`Contract`: distinct ids, each need naming a task). -/
theorem write_keptOrEnded {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (h : HeadsKept s ∨ EndedState s) (hS : StartsKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hout : s.outOfWorkflow = false)
    (hr : RowsSorted s'.rows) (hC : Contract s') : (HeadsKept s' ∨ EndedState s') ∧ StartsKept s' := by
  have hex : ∀ t ∈ s'.tasks, ∀ n ∈ t.needs, ∃ u ∈ s'.tasks, u.id = n := hC.2.2.2.2.2.2.2.2.2
  rcases h with hk | he
  · rcases narrowed_or_endTasks hw with hn | ⟨ts, leave, hl, hkk, hm, rfl⟩
    · exact ⟨Or.inl (write_headsKept hw hn hk hS hN hr hC.1), write_startsKept hw hn hk hS hN⟩
    · exact ⟨Or.inr (endTasks_ended hl hkk hm), endTasks_startsKept hl hkk hex⟩
  · exact write_ended hw he hS hN hout hr hex

/-- What the walk reads of a list of acts, from the state `s` it is applied to: a report is of the step its task stands
at (`ReportOfStep`), an own pull request event that moves an implementation names a head (`PullOfStep`), and the rows
after each write are the loader's, sorted (`RowsSorted`, `corerun/workflowcore/load.go:439-441`; ProgressProof's
`LoaderContract`, to come). Every engine write is admitted. -/
def ActsHeads : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => (e.kind = EventReport → ReportOfStep s e.report) ∧
      (e.kind = EventPullRequest → PullOfStep s e.pullRequest) ∧ ActsHeads (step s e).1 acts
  | s, .write s' :: acts => RowsSorted s'.rows ∧ ActsHeads s' acts

/-- Every report in these acts avoids the headless pass, at the state to which that report is applied. The excluded
stall is `headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
def NoHeadlessActs : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => (e.kind = EventReport → NoHeadlessPass s e.report) ∧
      NoHeadlessActs (step s e).1 acts
  | _, .write s' :: acts => NoHeadlessActs s' acts

/-- The same exclusion for a fact's acts and the acts inside and after its close. -/
def NoHeadlessFact (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act) : Prop :=
  NoHeadlessActs s acts ∧
    NoHeadlessActs (step (runActs step s acts) (NewSettle «at»)).1 mid ∧
    NoHeadlessActs (availOf step (runActs step s acts) «at» mid) post

/-- The same exclusion for every fact, read at the state left by the previous fact. -/
def NoHeadlessRun : State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
      NoHeadlessFact s acts «at» mid post ∧ NoHeadlessRun (factOf step s acts «at» mid post) facts

/-- `HeadsRecorded` holds where `HeadsKept` or the ended state does. -/
theorem headsRecorded_of_keptOrEnded {s : State} (h : HeadsKept s ∨ EndedState s) (hshape : ∀ u ∈ s.tasks, Shape u)
    (hnd : (s.tasks.map (·.id)).Nodup) (hatt : ∀ t ∈ s.tasks, Attesting t → s.attests = true) : HeadsRecorded s := by
  rcases h with h | h
  · exact headsRecorded_of_kept h hshape hnd hatt
  · exact headsRecorded_of_ended h

/-- **Every core event keeps `HeadsKept` or the ended state, with `StartsKept`**, from either, except the headless
pass named `headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem step_keptOrEnded (s : State) (e : Event) (h : HeadsKept s ∨ EndedState s) (hS : StartsKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hR : e.kind = EventReport → ReportOfStep s e.report)
    (hP : e.kind = EventPullRequest → PullOfStep s e.pullRequest)
    (hQ : e.kind = EventReport → NoHeadlessPass s e.report) :
    (HeadsKept (step s e).1 ∨ EndedState (step s e).1) ∧ StartsKept (step s e).1 := by
  rcases h with hk | he
  · obtain ⟨a, b⟩ := step_headsKept s e hk hS hN hR hP hQ
    exact ⟨Or.inl a, b⟩
  · obtain ⟨a, b⟩ := step_endedK s e he hS hN
    exact ⟨Or.inr a, b⟩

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
    s'.outOfWorkflow = true ∨ (HeadsKept s' ∧ StartsKept s') := by
  cases hw with
  | gitHub s' _ hg => exact Or.inl (by rw [hg.2.2.2.2]; exact ho)
  | engineMove i t merger ra => exact Or.inl ((moveWrite_outOfWorkflow s i t merger).trans ho)
  | readyJoin i _ =>
    left
    unfold joinStart clearHandoff
    dsimp only
    repeat' split
    all_goals exact ho
  | endTasks ts leave => exact Or.inl (by simp only [ho, Bool.or_true])
  | versionChange v _ hout => exact absurd (ho.symm.trans hout) (by decide)
  | versionKept v => exact Or.inl ho
  | keptChange _ hout => exact absurd (ho.symm.trans hout) (by decide)
  | reviewHandler «at» v => exact Or.inl ((reviewHandler_outOfWorkflow s «at» v).trans ho)
  | roundSettle «at» task before said answered =>
    exact Or.inl ((roundSettle_outOfWorkflow s «at» task before said answered).trans ho)
  | newRun s' st «at» line rs _ htasks _ _ _ _ _ _ _ _ heq =>
    refine Or.inr ⟨writeB_newRun hr (congrArg State.attests heq), fun t ht _ n hn => ?_, fun v hv hw => ?_⟩
    · rw [htasks, List.mem_singleton] at ht
      subst ht
      exact absurd hn (show n ∉ ([] : List String) from List.not_mem_nil)
    · rw [htasks, List.mem_singleton] at hv
      subst hv
      rw [show ∀ a b c, (noPlanTask a b c).wait = "" from fun _ _ _ => rfl] at hw
      exact absurd hw (by decide)
  | readmitCarried s' _ _ _ _ _ _ _ _ _ hout => exact absurd (ho.symm.trans hout) (by decide)
  | treeClear s' _ _ _ _ _ _ _ heq => exact Or.inl (by rw [heq]; exact ho)
  | _ => first | exact Or.inl ho | exact Or.inl rfl

/-- **Every engine write keeps `HeadsInv`**, where the rows after it are sorted and its tasks are the contract's. -/
theorem write_headsInv {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (h : HeadsInv s)
    (hN : (s.tasks.map (·.id)).Nodup) (hr : RowsSorted s'.rows) (hC : Contract s') : HeadsInv s' := by
  cases ho : s.outOfWorkflow
  · rcases h with h | ⟨h, hS⟩
    · exact absurd (ho.symm.trans h) (by decide)
    · exact Or.inr (write_keptOrEnded hw h hS hN ho hr hC)
  · rcases write_out hw ho hr with h' | ⟨hk, hS⟩
    · exact Or.inl h'
    · exact Or.inr ⟨Or.inl hk, hS⟩

/-- **Every core event keeps `HeadsInv`**, excluding the headless pass named `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. Out of the workflow it stays out. -/
theorem step_headsInv (s : State) (e : Event) (h : HeadsInv s) (hN : (s.tasks.map (·.id)).Nodup)
    (hR : e.kind = EventReport → ReportOfStep s e.report) (hP : e.kind = EventPullRequest → PullOfStep s e.pullRequest)
    (hQ : e.kind = EventReport → NoHeadlessPass s e.report) :
    HeadsInv (step s e).1 := by
  rcases h with h | ⟨h, hS⟩
  · exact Or.inl ((step_outOfWorkflow s e).trans h)
  · exact Or.inr (step_keptOrEnded s e h hS hN hR hP hQ)

/-- **Every act list the contract on acts admits** keeps `HeadsInv`, excluding the headless pass named
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem acts_headsKept {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), HeadsInv s →
      (s.tasks.map (·.id)).Nodup → ActsHeads s acts → NoHeadlessActs s acts → ActsOK step guard final s P acts →
      HeadsInv (runActs step s acts) ∧ ((runActs step s acts).tasks.map (·.id)).Nodup ∧ final (runActs step s acts)
  | [], _, _, h, hN, _, _, hF => ⟨h, hN, hF.2⟩
  | .event e :: acts, s, P, h, hN, hH, hQ, hF => by
    obtain ⟨hR, hP, hH⟩ := hH
    obtain ⟨hQ, hQs⟩ := hQ
    obtain ⟨-, -, -, hF⟩ := hF
    exact acts_headsKept acts (step s e).1 (pendAfter P e) (step_headsInv s e h hN hR hP hQ)
      (step_nodup s e hN) hH hQs hF
  | .write s' :: acts, s, P, h, hN, hH, hQ, hF => by
    obtain ⟨hr, hH⟩ := hH
    obtain ⟨-, Q, R, hw, hC, -, -, hF⟩ := hF
    exact acts_headsKept acts s' _ (write_headsInv hw h hN hr hC) hC.1.1 hH hQ hF

/-- **The close of a fact keeps `HeadsInv`**, except for a headless pass among its acts. That stall is
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem close_headsKept (s : State) («at» : Core.Time) (mid post : List Act) (h : HeadsInv s)
    (hN : (s.tasks.map (·.id)).Nodup) (hC : CloseOK step «at» mid post s)
    (hM : ActsHeads (step s (NewSettle «at»)).1 mid) (hP : ActsHeads (availOf step s «at» mid) post)
    (hQM : NoHeadlessActs (step s (NewSettle «at»)).1 mid)
    (hQP : NoHeadlessActs (availOf step s «at» mid) post) :
    HeadsInv (closeFact step s «at» mid post) ∧ ((closeFact step s «at» mid post).tasks.map (·.id)).Nodup := by
  obtain ⟨-, hMok⟩ := hC
  have k1 : (NewSettle «at»).kind = EventSettle := rfl
  have k2 : ∀ g, (NewAgentAvailable «at» g).kind = EventAgentAvailable := fun _ => rfl
  have hs1 := step_headsInv s (NewSettle «at») h hN (fun he => absurd (k1.symm.trans he) (by decide))
    (fun he => absurd (k1.symm.trans he) (by decide)) (fun he => absurd (k1.symm.trans he) (by decide))
  obtain ⟨h2, hN2, -, hpost⟩ := acts_headsKept mid _ [] hs1 (step_nodup _ _ hN) hM hQM hMok
  have h3 := step_headsInv _ (NewAgentAvailable «at» (step s (NewSettle «at»)).1.generation) h2 hN2
    (fun he => absurd ((k2 _).symm.trans he) (by decide)) (fun he => absurd ((k2 _).symm.trans he) (by decide))
    (fun he => absurd ((k2 _).symm.trans he) (by decide))
  obtain ⟨h4, hN4, -⟩ := acts_headsKept post _ [] h3 (step_nodup _ _ hN2) hP hQP hpost
  exact ⟨h4, hN4⟩

/-- **Every fact keeps `HeadsInv`** when its reports exclude the headless pass named `headsUnrecorded_stalls` in
`Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem factOf_headsKept {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : HeadsInv s) (hN : (s.tasks.map (·.id)).Nodup)
    (hF : FactActs step «at» mid post s [] acts) (hH : ActsHeads s acts)
    (hM : ActsHeads (step (runActs step s acts) (NewSettle «at»)).1 mid)
    (hP : ActsHeads (availOf step (runActs step s acts) «at» mid) post)
    (hQ : NoHeadlessFact s acts «at» mid post) :
    HeadsInv (factOf step s acts «at» mid post) ∧ ((factOf step s acts «at» mid post).tasks.map (·.id)).Nodup := by
  obtain ⟨hQA, hQM, hQP⟩ := hQ
  obtain ⟨h1, hN1, hc⟩ := acts_headsKept acts s [] h hN hH hQA hF
  exact close_headsKept _ «at» mid post h1 hN1 hc hM hP hQM hQP

/-- What the walk reads of a run of facts: each fact's acts and its close's acts as `ActsHeads` reads them, from the
state the facts before it left. -/
def FactsHeads : State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts => ActsHeads s acts ∧
      ActsHeads (step (runActs step s acts) (NewSettle «at»)).1 mid ∧
      ActsHeads (availOf step (runActs step s acts) «at» mid) post ∧ FactsHeads (factOf step s acts «at» mid post) facts

/-- **Every run of facts keeps `HeadsInv`** when its reports exclude the headless pass named
`headsUnrecorded_stalls` in `Witnesses/HeadsUnrecordedStall.lean` on `infra-6532/progress-spec-path`. -/
theorem runFacts_headsKept :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), HeadsInv s →
      (s.tasks.map (·.id)).Nodup → FactsOK step s facts → FactsHeads s facts → NoHeadlessRun s facts →
      HeadsInv (runFacts step s facts) ∧ ((runFacts step s facts).tasks.map (·.id)).Nodup
  | [], _, h, hN, _, _, _ => ⟨h, hN⟩
  | (acts, «at», mid, post) :: facts, s, h, hN, hok, hH, hQ => by
    have hok' : FactActs step «at» mid post s [] acts ∧ FactsOK step (factOf step s acts «at» mid post) facts := hok
    obtain ⟨hH1, hM1, hP1, hH2⟩ := hH
    obtain ⟨hQ1, hQ2⟩ := hQ
    obtain ⟨h1, hN1⟩ := factOf_headsKept h hN hok'.1 hH1 hM1 hP1 hQ1
    rw [runFacts]
    exact runFacts_headsKept facts _ h1 hN1 hok'.2 hH2 hQ2

/--
info: 'ProgressLine.Workflow.Progress.Heads.headsRecorded_of_kept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.headsRecorded_of_kept
/--
info: 'ProgressLine.Workflow.Progress.Heads.headsRecorded_of_inv' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.headsRecorded_of_inv
/--
info: 'ProgressLine.Workflow.Progress.Heads.control_emptyHead' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.control_emptyHead
/--
info: 'ProgressLine.Workflow.Progress.Heads.headless_route' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.headless_route
/--
info: 'ProgressLine.Workflow.Progress.Heads.cx_foreignRoleReport' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.cx_foreignRoleReport
/--
info: 'ProgressLine.Workflow.Progress.Heads.cx_foreignRoleReport_controls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.cx_foreignRoleReport_controls
/--
info: 'ProgressLine.Workflow.Progress.Heads.heads_report' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.heads_report
/--
info: 'ProgressLine.Workflow.Progress.Heads.heads_pullRequestEvent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.heads_pullRequestEvent
/--
info: 'ProgressLine.Workflow.Progress.Heads.heads_agentAvailable' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.heads_agentAvailable
/--
info: 'ProgressLine.Workflow.Progress.Heads.heads_awaitAgent' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.heads_awaitAgent
/--
info: 'ProgressLine.Workflow.Progress.Heads.heads_settle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.heads_settle
/--
info: 'ProgressLine.Workflow.Progress.Heads.heads_settleStart' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.heads_settleStart
/--
info: 'ProgressLine.Workflow.Progress.Heads.step_headsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.step_headsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.step_nodup' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.step_nodup
/--
info: 'ProgressLine.Workflow.Progress.Heads.KpE.engineMoveOn' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.KpE.engineMoveOn
/--
info: 'ProgressLine.Workflow.Progress.Heads.HK.engineSettleReview' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.HK.engineSettleReview
/--
info: 'ProgressLine.Workflow.Progress.Heads.write_reviewHandler' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_reviewHandler
/--
info: 'ProgressLine.Workflow.Progress.Heads.write_roundSettle' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_roundSettle
/--
info: 'ProgressLine.Workflow.Progress.Heads.reviewOnMain_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.reviewOnMain_rejoins
/--
info: 'ProgressLine.Workflow.Progress.Heads.KpE.engineRejoinAttester' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.KpE.engineRejoinAttester
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_gitHub' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_gitHub
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_engineMove' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_engineMove
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_waitAttest' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_waitAttest
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_replan' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_replan
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_runStarted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_runStarted
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_readmitCarried' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_readmitCarried
/--
info: 'ProgressLine.Workflow.Progress.Heads.writeB_treeClear' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.writeB_treeClear
/--
info: 'ProgressLine.Workflow.Progress.Heads.cx_engineMoveInPlace' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.cx_engineMoveInPlace
/--
info: 'ProgressLine.Workflow.Progress.Heads.cx_waitAttestHeadless' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.cx_waitAttestHeadless
/--
info: 'ProgressLine.Workflow.Progress.Heads.ownMergeOnMain_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.ownMergeOnMain_rejoins
/--
info: 'ProgressLine.Workflow.Progress.Heads.write_headsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_headsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.write_startsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_startsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.replan_failHeld' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.replan_failHeld
/--
info: 'ProgressLine.Workflow.Progress.Heads.acts_headsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.acts_headsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.close_headsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.close_headsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.factOf_headsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.factOf_headsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.runFacts_headsKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.runFacts_headsKept
/--
info: 'ProgressLine.Workflow.Progress.Heads.step_endedK' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.step_endedK
/--
info: 'ProgressLine.Workflow.Progress.Heads.write_ended' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_ended
/--
info: 'ProgressLine.Workflow.Progress.Heads.write_keptOrEnded' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_keptOrEnded
/-- info: 'ProgressLine.Workflow.Progress.Heads.write_out' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_out
/-- info: 'ProgressLine.Workflow.Progress.Heads.write_headsInv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.write_headsInv
/-- info: 'ProgressLine.Workflow.Progress.Heads.step_headsInv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.step_headsInv
/--
info: 'ProgressLine.Workflow.Progress.Heads.headsRecorded_of_keptOrEnded' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.Heads.headsRecorded_of_keptOrEnded

end Heads
end Progress
end Workflow

end ProgressLine
