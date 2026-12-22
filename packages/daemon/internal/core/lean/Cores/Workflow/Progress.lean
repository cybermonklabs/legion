import Cores.Workflow.Fact
import Cores.Workflow.Rows.Inputs

/-!
# Progress: after every fact, every open task of an issue that wants agents has a next move

INFRA-6532, shape A as LEGION agreed it on 2026-12-17 at 22:45Z (dispatch://INFRA-3570/comment/09acc0d3-4179-4a5c-b1ec-ff50373308a7,
the operator's frame of 22:17Z: "the model makes guarantees about the correctness of the system, and not just that it
happens to match the code"), with M8 as LEGION decided it at 23:07Z.

A **fact** is what the engine applies to one issue in one transaction (`Fact.lean`, shared with the no-obsolete-hold
invariant): its acts (the engine's writes, `EngineWrite`, and the core's events), then its close, in the order Go runs
it with LEGION's fix of the held start (`closeFact`: `workflow/run_end.go:161-197` and
`corerun/workflowcore/events.go:65-81` at #10082's head 0d2156a2, the hand-offs before the `AgentAvailable` as on main,
`run_end.go:125-144` at 6ad3bb3e; Main's decisions of 2026-12-18 and 2026-12-19): the core's `Settle`, the engine's acts
at the end of that apply and the hand-offs they queued (`CloseAct`: the run ends and starts the `Settle` queued, the start
of each task it made ready, and the hand-off of each start queued), `AgentAvailable` at the issue's generation, then the
engine's acts after it (that apply's end and the hand-off of each start it queues).

A task is **open** when the core has not finished it: it is not verifying or done, and its own pull request did not
merge to main after its steps passed (`Finished`, which is the copy's `inputDone`: R7, R12, R24).

A **next move** (`NextMove`) is an act someone owes the task, which the spec names, and which moves it (the release
lemmas, `ProgressRelease.lean`):

- M1 `owed`: Legion owes the start of its step (R7; INFRA-6532 R7's `step` row): the delivery.
- M2 `held`: the start is held because its agent does another step (R6; the held start row of R7,
  dispatch://INFRA-6532/ask/bbf64aa1-900e-47bb-9c09-b7d4782148d2): something holds the agent (`Blocked`: a running step,
  or an earlier held start), and each task that holds that agent can move itself. A held start whose agent is free is
  no move (Main, 2026-12-19): the close's last `AgentAvailable` leaves none (`HeldBlocked`).
- M3 `report`: the run of its step is open and its report is owed (R17, R34, R42's silence sweep).
- M4 `read`: the read of its own head is due (R24).
- M5 `join`: its join is asked (R8, R24).
- M6 `waitsOn`: it waits for another open task's milestone (R7, R24), and that task can move. `NextMove` is inductive,
  so a chain of waits is finite: a cycle has no next move (R29: "complete event waits have no cycle").
- M7 `notice`: a notice is owed to someone who can act (R13, R42), under the hypothesis `reaches` that the notice reaches
  them, which the notice core proves (t-notices).
- M8 `mergeQueued`: its merge waits in GitHub's merge queue (R13: "It waits for what GitHub waits for"; R40 and R42 put
  a queue entry still for 180 minutes on the controller's list). LEGION, 2026-12-17 23:07Z.
- M6 `needsWait` and M9 `startReady` (R7): a task that has not started waits on a need that can move, or, every need
  done, the engine starts it (Main, 2026-12-18).
- `heldByVerifying`: it waits for the verifying that holds its rejoin or its return (`WaitVerifying`), and a task
  verifies, so its move is the end of that verifying: the owner's decided wait 1, merged work with a check not yet
  passed, on the controller's hourly list for 24 hours.
- M10 `rerunOwed`, `rerunReport`, `rerunHeld`, `rerunSettle` (S3; INFRA-3570 R13, R24): idle at its merge, the first of
  its stale steps runs again in place: that step's start is owed, its run is open with its report owed, its start is
  held as M2's, or nothing starts it and the settle starts it (`oweCarriedReruns`, Go 2938dfa5).

`Progressing` is the guarantee. The input's contract (`Contract`), the writes the engine may make between events
(`EngineWrite`) and the contract on a fact's acts and close (`FactActs`, `CloseOK`) are its hypotheses, each with the
Go that keeps it.
-/

namespace Workflow
namespace Progress

/-- The writers modeled by the progress proofs. Unlisted writes are outside this relation. -/
inductive ModelledWrite : State → State → Prop
  | readAnswer (s : State) (i : Nat) (inputs : List Input) (digest compared : String) : i < s.tasks.length →
      Attesting (s.tasks.getD i default) → ReadDue s (s.tasks.getD i default) → ReadAnswerOK s i inputs →
      ModelledWrite s (withTask s i (answeredTask s (s.tasks.getD i default) inputs digest compared))
  | joinAnswer (s : State) (i : Nat) (head : String) (inputs : List Input) :
      (s.tasks.getD i default).wait = WaitJoin →
      ModelledWrite s
        (withTask s i { (s.tasks.getD i default) with wait := "", joinedHead := head, joinedInputs := inputs })
  | startRun (s : State) (r : OpenRun) : r.generation = s.generation →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → t.pullState = PullRequestMerged →
            t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true)) →
      ModelledWrite s { s with openRuns := s.openRuns ++ [r] }
  | runEnd (s : State) (r : OpenRun) : r ∈ s.openRuns → RunOver s r →
      ModelledWrite s { s with openRuns := s.openRuns.erase r }
  | gitHub (s : State) (pr : PullRequest) (linked : List PullRequest) (rows : List Row) (tasks : List Task) :
      GitHubWrite s pr rows tasks → ModelledWrite s { s with pullRequest := pr, linked, rows, tasks }
  | snapshot (s : State) (ra : List AgentOccupant) : SnapshotOf s ra →
      ModelledWrite s { s with runningAgents := ra }
  | readmit (s s' : State) : Readmitted s s' → ModelledWrite s s'
  | readmitFresh (s s' : State) : ReadmittedFresh s s' → ModelledWrite s s'
  | firstPlan (s s' : State) : FirstPlan s s' → ModelledWrite s s'
  | runStarted (s s' : State) : RunStarted s s' → ModelledWrite s s'
  | ancestry (s : State) (tasks : List Task) : AncestryWrite s tasks → ModelledWrite s { s with tasks }
  | engineMove (s : State) (i : Nat) (t : Task) : i < s.tasks.length →
      t.id = (s.tasks.getD i default).id → t.line = (s.tasks.getD i default).line →
      (isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true) →
      ModelledWrite s (withTask s i t)
  | wanted (s : State) (out : Bool) : ModelledWrite s { s with outOfWorkflow := out }
  | readyJoin (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      (∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      (stepAt (s.tasks.getD i default) 1).2 = true →
      ModelledWrite s (withTask s i (joinWaiting (s.tasks.getD i default)))
  | moved (s : State) (m : Core.Time) : s.movedAt ≤ m → ModelledWrite s { s with movedAt := m }
  | clearHandoff (s : State) (id : String) (rows : List Row) (linked : List PullRequest) :
      HandoffCleared s id rows linked → ModelledWrite s { s with rows, linked }
  | stopTask (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      ModelledWrite s (withTask s i { (s.tasks.getD i default) with state := TaskHeld, wait := "" })
  | childrenHold (s : State) (i : Nat) (cw : ChildrenWait) (since : Core.Time) (mf : MergeForward) :
      i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      ModelledWrite s (childrenHeld s i cw since mf)

/-- Each modelled write is an engine write. -/
theorem ModelledWrite.write {s s' : State} (h : ModelledWrite s s') : ∃ Q R, EngineWrite s s' Q R := by
  cases h with
  | readAnswer i inputs digest compared h1 h2 h3 h4 => exact ⟨_, _, .readAnswer s i inputs digest compared h1 h2 h3 h4⟩
  | joinAnswer i head inputs h1 => exact ⟨_, _, .joinAnswer s i head inputs h1⟩
  | startRun r h1 h2 => exact ⟨_, _, .startRun s r h1 h2⟩
  | runEnd r h1 h2 => exact ⟨_, _, .runEnd s r h1 h2⟩
  | gitHub pr linked rows tasks h1 => exact ⟨_, _, .gitHub s pr linked rows tasks h1⟩
  | snapshot ra h1 => exact ⟨_, _, .snapshot s ra h1⟩
  | readmit s' h1 => exact ⟨_, _, .readmit s s' h1⟩
  | readmitFresh s' h1 => exact ⟨_, _, .readmitFresh s s' h1⟩
  | firstPlan s' h1 => exact ⟨_, _, .firstPlan s s' h1⟩
  | runStarted s' h1 => exact ⟨_, _, .runStarted s s' h1⟩
  | ancestry tasks h1 => exact ⟨_, _, .ancestry s tasks h1⟩
  | engineMove i t h1 h2 h3 h4 => exact ⟨_, _, .engineMove s i t h1 h2 h3 h4⟩
  | wanted out => exact ⟨_, _, .wanted s out⟩
  | readyJoin i h1 h2 h3 h4 => exact ⟨_, _, .readyJoin s i h1 h2 h3 h4⟩
  | moved m h1 => exact ⟨_, _, .moved s m h1⟩
  | clearHandoff id rows linked h1 => exact ⟨_, _, .clearHandoff s id rows linked h1⟩
  | stopTask i h1 h2 => exact ⟨_, _, .stopTask s i h1 h2⟩
  | childrenHold i cw since mf h1 h2 => exact ⟨_, _, .childrenHold s i cw since mf h1 h2⟩

/-- Each actual write is modeled at the state that precedes it in the replay. -/
def ModelledReplay (stepFn : State → Event → State × List Effect) (s : State) : List Act → Prop
  | [] => True
  | .event e :: tail => ModelledReplay stepFn (stepFn s e).1 tail
  | .write s' :: tail => ModelledWrite s s' ∧ ModelledReplay stepFn s' tail

def ModelledClose (stepFn : State → Event → State × List Effect)
    (s : State) («at» : Core.Time) (mid post : List Act) : Prop :=
  let start := (stepFn s (NewSettle «at»)).1
  ModelledReplay stepFn start mid ∧
    ModelledReplay stepFn (stepFn (runActs stepFn start mid) (NewAgentAvailable «at» start.generation)).1 post

def ModelledFact (stepFn : State → Event → State × List Effect)
    (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act) : Prop :=
  ModelledReplay stepFn s acts ∧ ModelledClose stepFn (runActs stepFn s acts) «at» mid post

def ModelledFacts (stepFn : State → Event → State × List Effect)
    (s : State) : List (List Act × Core.Time × List Act × List Act) → Prop
  | [] => True
  | (acts, «at», mid, post) :: tail =>
    ModelledFact stepFn s acts «at» mid post ∧ ModelledFacts stepFn (factOf stepFn s acts «at» mid post) tail

/-! ## Open -/

/-- An open task: a task of the state that is not finished (`Finished`, `Fact.lean`). -/
def OpenTask (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false

/-! ## The direct moves (`StartOwed`, `ReadDue`, `Attesting`, `OpenRunAt` are in `Fact.lean`) -/

/-- A step whose report the core may take and leave its task at the step, waiting for an act it tells: a review's round
(M7), an implementation whose pull request is at another head (M7), a merge (M8, or the engine's take). A planning,
retro, testing or plan step's report the core takes always moves its task (`report`, `Step.lean:656-671`; the verdict
is pass or fail by `EventOK`), and an acceptance takes no report (`ACCEPTANCE_IS_SIGN_OFF`). -/
def WaitsAfterReport (t : Task) : Prop :=
  phaseAt t = Reviewing ∨ phaseAt t = Implementing ∨ phaseAt t = Merging

instance (t : Task) : Decidable (WaitsAfterReport t) := by unfold WaitsAfterReport; infer_instance

/-- M3, R17 and R34: the run of the task's step at its place, of the issue's generation, is open, and its report is
owed: the row of its place and role is not completed (`report` writes `completed`, `Step.lean:617`), or the step is one
whose taken report always moves the task, so a completed row there is an earlier run's (the core writes a fresh row
only where `enter` enters the place, `enteredRow`; a rejoin's start after its join, `rejoinAttester`, enters none). -/
def ReportOwed (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation ∧
    ((rowAt s.rows t.id t.«at» r.role).completed = 0 ∨ ¬ WaitsAfterReport t)

instance (s : State) (t : Task) : Decidable (ReportOwed s t) := by unfold ReportOwed; infer_instance

/-- The run of the task's step at its place, of the issue's generation, is open, the task stands at a step that may
wait after its report, and the core took that report: the row is completed. What that report left is read by the cases
M7 and M8. -/
def ReportTaken (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation ∧
    (rowAt s.rows t.id t.«at» r.role).completed ≠ 0 ∧ WaitsAfterReport t

instance (s : State) (t : Task) : Decidable (ReportTaken s t) := by unfold ReportTaken; infer_instance

/-! ## M2: a held start and what holds its agent -/

/-- The agent the held start at index `i` waits for, as `agentWaitReady` reads it (`Step.lean:161-168`): the agent its
start runs under now, the stored claim of the task's own open run at that place where the record holds one. -/
def heldIdentity (s : State) (i : Nat) : AgentIdentity :=
  let w := s.agentWaiters.getD i default
  let t := s.tasks.getD (taskIndex s.tasks w.task).1 default
  if (stepAt t w.place).2 then startIdentity s t (stepAt t w.place).1 w.claim
  else { planned := w.agent, claim := w.claimAgent }

/-- The task waits for its agent on the core's held start at index `i` (R6; INFRA-6532 R7's held start row): the start
is the core's own (`episode ≠ 0`, `README.md`, "The input's contracts"), of the issue's generation, valid
(`invalidAgentWait`, `Step.lean:88-103`), and not held by children. -/
def HeldStart (s : State) (t : Task) (i : Nat) : Prop :=
  i < s.agentWaiters.length ∧ (s.agentWaiters.getD i default).task = t.id ∧
    (s.agentWaiters.getD i default).place = t.«at» ∧ (s.agentWaiters.getD i default).generation = s.generation ∧
    (s.agentWaiters.getD i default).episode ≠ 0 ∧ invalidAgentWait s (s.agentWaiters.getD i default) = "" ∧
    (s.agentWaiters.getD i default).childrenHeld = false

instance (s : State) (t : Task) (i : Nat) : Decidable (HeldStart s t i) := by unfold HeldStart; infer_instance

/-- An occupant of the running steps holds the agent the held start at index `i` waits for (`agentRunning`'s branch
over the record's running steps, `Step.lean:40-45`). -/
def OccupantHolds (s : State) (i : Nat) (a : AgentOccupant) : Prop :=
  a ∈ s.runningAgents ∧ a.task ≠ (s.agentWaiters.getD i default).task ∧ a.childrenHeld = false ∧
    agentsMatch (heldIdentity s i) { planned := a.agent, claim := a.claimAgent } = true

instance (s : State) (i : Nat) (a : AgentOccupant) : Decidable (OccupantHolds s i a) := by
  unfold OccupantHolds; infer_instance

/-- A held start before the one at index `i` holds the same agent (`agentWaitReady`, `Step.lean:170-174`). -/
def EarlierHolds (s : State) (i j : Nat) : Prop :=
  j < i ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    (s.agentWaiters.getD j default).childrenHeld = false ∧ invalidAgentWait s (s.agentWaiters.getD j default) = "" ∧
    (taskIndex s.tasks (s.agentWaiters.getD j default).task).2 = true ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).state = TaskRunning ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).agentHeldByChildren = false ∧
    agentsMatch (heldIdentity s i)
      { planned := (s.agentWaiters.getD j default).agent, claim := (s.agentWaiters.getD j default).claimAgent } = true

instance (s : State) (i j : Nat) : Decidable (EarlierHolds s i j) := by unfold EarlierHolds; infer_instance

/-- Something holds the agent the held start at index `i` waits for: an occupant of the running steps, or an earlier
held start of the generation (Go's `agentWaitReady` is false, `Step.lean:169-174`). -/
def Blocked (s : State) (i : Nat) : Prop := (∃ a, OccupantHolds s i a) ∨ ∃ j, EarlierHolds s i j

/-! ## M10: a step that runs again in place at the merge (S3) -/

/-- M10's report: the run of the stale step at `p`, of the issue's generation, is open and its report is owed: its row
not completed, or the step no review, whose taken report always passes it or returns the task (a review's round may
wait: the row `ReviewRoundOpen`). The report is taken as the rerun's (Go `core/workflow/step.go:156`) and passes it
(`rerunPassed`, `step.go:259-288`, `approval.go:220-233`) or returns the task. -/
def MergeRerunReport (s : State) (t : Task) (p : Int64) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = p ∧ r.generation = s.generation ∧
    ((rowAt s.rows t.id p r.role).completed = 0 ∨ (stepAt t p).1.phase ≠ Reviewing)

instance (s : State) (t : Task) (p : Int64) : Decidable (MergeRerunReport s t p) := by
  unfold MergeRerunReport; infer_instance

/-- A held start of the stale step of `t` at `p`, as a member of the waits (`MergeRerunHeld` reads it by its index). -/
def RerunW (s : State) (t : Task) (p : Int64) (w : AgentWaiter) : Prop :=
  w.task = t.id ∧ w.place = p ∧ w.generation = s.generation ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = "" ∧
    w.childrenHeld = false

instance (s : State) (t : Task) (p : Int64) (w : AgentWaiter) : Decidable (RerunW s t p w) := by
  unfold RerunW; infer_instance

/-- The held start `MergeRerunHeld` reads by its index is a member of the waits. -/
theorem rerunW_of_held {s : State} {t : Task} {p : Int64} {i : Nat} (h : MergeRerunHeld s t p i) :
    s.agentWaiters.getD i default ∈ s.agentWaiters ∧ RerunW s t p (s.agentWaiters.getD i default) := by
  obtain ⟨hi, h1, h2, h3, h4, h5, h6⟩ := h
  refine ⟨?_, h1, h2, h3, h4, h5, h6⟩
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  exact List.getElem_mem hi

/-- The held starts the guarantee reads: a task's own held start while it waits for its agent (M2), and the held start
of the stale step a task idle at its merge runs again (M10). -/
def ReadHeld (s : State) (t : Task) (i : Nat) : Prop :=
  t.state = TaskRunning ∧ t.wait = WaitAgent ∧ HeldStart s t i ∨ ∃ p, MergeRerunAt t p ∧ MergeRerunHeld s t p i

/-- Every held start the guarantee reads has a blocker (`Blocked`): no held start's agent is free. The close's
`AgentAvailable` leaves this (`agentAvailable_blocked`, `ProgressHeldBlocked.lean`), and the acts after it keep it
(`Close.close_heldBlocked`). Restated for S3: it reads the held start of a stale step at the merge too (`ReadHeld`). -/
def HeldBlocked (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ i, ReadHeld s t i → Blocked s i

/-- A held start the guarantee reads is at an index of the queue, of its task, of the issue's generation, the core's
own, valid and not held by children. -/
theorem ReadHeld.fields {s : State} {t : Task} {i : Nat} (h : ReadHeld s t i) :
    i < s.agentWaiters.length ∧ (s.agentWaiters.getD i default).task = t.id ∧
      (s.agentWaiters.getD i default).generation = s.generation ∧ (s.agentWaiters.getD i default).episode ≠ 0 ∧
      invalidAgentWait s (s.agentWaiters.getD i default) = "" ∧ (s.agentWaiters.getD i default).childrenHeld = false := by
  rcases h with ⟨-, -, h1, h2, -, h3, h4, h5, h6⟩ | ⟨-, -, h1, h2, -, h3, h4, h5, h6⟩
  · exact ⟨h1, h2, h3, h4, h5, h6⟩
  · exact ⟨h1, h2, h3, h4, h5, h6⟩

/-! ## M6: what an attesting task waits for in another task -/

/-- The inputs an attester `u` reads at some attesting place: its own id where it implements, else the implementation
inputs of its needs (`attestedPass`, `Attest.lean:597-599`). -/
def attesterInputs (s : State) (u : Task) : List String :=
  if implements u then [u.id] else implementationInputs s.tasks u

/-- The ids `taskAttested s a` reads (`growAttested`, `Attest.lean:589-618`): `a` itself, and every input of an
attester that is covered and reads an id it reads. -/
inductive AttestReach (s : State) (a : String) : String → Prop
  | self : AttestReach s a a
  | via {v : Task} {x y : String} : v ∈ s.tasks → v.line.any (fun step => step.attests) = true →
      attesterCovered s v = true → AttestReach s a y → y ∈ attesterInputs s v → x ∈ attesterInputs s v →
      AttestReach s a x

/-- R7 and R24: what the attesting task `t` waits for in the other task `u`, each a term of the settle's gates. -/
inductive WaitsFor (s : State) (t : Task) : Task → Prop
  /-- R7, "Legion starts a task when each task that it needs passed its last step": an input its join takes has not
  passed (`joinInputs`, `Attest.lean:107-116`). -/
  | input {u : Task} : u ∈ s.tasks → u.id ∈ t.needs ++ implementationInputs s.tasks t →
      (stepsPassed u = false ∨ u.passedHead = "") → Finished u = false → WaitsFor s t u
  /-- R7, R24: a need is not done (`inputsDone`, `Attest.lean:554-555`), which the finish and the gate read. -/
  | need {u : Task} : u ∈ s.tasks → u.id ∈ t.needs → Finished u = false → WaitsFor s t u
  /-- R24, the merge's gate: another task is not done (`mergeAttested`, `Attest.lean:743-745`). -/
  | gate {u : Task} : merges t = true → t.wait = WaitAttestation → u ∈ s.tasks → u.id ≠ t.id → Finished u = false →
      WaitsFor s t u
  /-- R24: an attester that reads an id `t`'s attestation reads (`AttestReach`) has not covered it (`taskAttested`,
  `attesterCovered`, `Attest.lean:576-618`). -/
  | attester {u : Task} {x : String} : u ∈ s.tasks → u.id ≠ t.id → u.line.any (fun step => step.attests) = true →
      AttestReach s t.id x → x ∈ attesterInputs s u → attesterCovered s u = false → Finished u = false →
      WaitsFor s t u
  /-- R24: an attester that reads an id `t`'s attestation reads has not covered it, and is itself finished, so no
  rerun takes it (LEGION 2026-12-18, the done attester whose input went back to running): its coverage fails on an
  input `w` of its own that has not passed its steps (`attesterCovered`'s `id != u.id && !stepsPassed input`,
  `Attest.lean:650-661`), and `t` waits for that input. -/
  | throughFinished {u w : Task} {x : String} : u ∈ s.tasks → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → AttestReach s t.id x → x ∈ attesterInputs s u →
      attesterCovered s u = false → Finished u = true →
      w ∈ s.tasks → w.id ∈ attesterInputs s u → w.id ≠ u.id → stepsPassed w = false → Finished w = false →
      WaitsFor s t w

/-! ## M7 and M8 -/

/-- The kind of the engine's notice to the architect at the close of the issue's own pull request unmerged
(`workflow/pullrequest.go:1937-1938` at daemon-cutover 3e5132c7). -/
def NoticePullRequestClosed : String := "pr-closed-unmerged"

/-- M7: a notice the core, or the engine for it, owes the recipient who can act, by the configuration the task stands
in. Each configuration names its notice by recipient, kind, task and place. -/
inductive NoticeOwed (s : State) (t : Task) : Notice → Prop
  /-- R13 and R42: an accepting step waits for its owner's sign-off (`enter`'s accepting branch, `Step.lean:267-269`;
  `report` refuses the architect's completion as `ACCEPTANCE_IS_SIGN_OFF`, `Step.lean:540-541`). -/
  | acceptance : Idle t → phaseAt t = Accepting →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the implementer completed at a commit its own pull request is not at, and the owner is told
  (`tellPullRequestAtAnotherHead`, `Held.lean:20-25`, from `report`, `Step.lean:812-813`, and `pullRequestEvent`,
  `Step.lean:633-634`). -/
  | pullRequestElsewhere : Idle t → phaseAt t = Implementing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at» }
  /-- R24: the task stands at its merge and its own pull request merged into another issue's branch, which is no merge
  of its work; the engine tells the architect (`workflow/pullrequest.go:1062-1064` at daemon-cutover 8ddf85a2). The
  task's own pull request, as the move into a merge reads it since the take rule (LEGION 2026-12-18 01:51Z, which #10082
  carries: `enterReady` reads `t.pullState` and `t.pullMergedIntoIssueBase`). -/
  | mergedIntoIssueBase : Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the task stands at its merge, its own pull request merged to main, and the issue's close is held by the
  other pull requests of its set: the core tells the engine to tell the holds (`tell_close_holds`, `enterReady`),
  which tells their owners and takes the merge once nothing holds it (`workflow/pullrequest.go:1520-1531`
  `setHolds`, `tellHolds`). -/
  | closeHeld : Idle t → phaseAt t = Merging → onMainByOwnPullRequest t = true → s.closeHeld = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13 (LEGION 2026-12-18 08:34Z, decision 7): the task stands at its merge and its own pull request closed unmerged:
  the engine tells the architect once at the close (`pr-closed-unmerged`, or `pr-closed-others-open` where another open
  pull request holds the close; `workflow/pullrequest.go:1663-1687, 1937-1938` at daemon-cutover 3e5132c7), whose
  decision it is to reopen, reassign or cancel (`:1616-1618`). -/
  | pullRequestClosed : Idle t → phaseAt t = Merging → t.pullState = PullRequestClosed →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestClosed, task := t.id, place := t.«at» }

/-- M8 (LEGION, 2026-12-17 23:07Z): the task stands at its merge and its own pull request is open, so its merge waits
for GitHub's merge queue (R13); a queue entry still for 180 minutes is on the controller's list (R40, R42). The task's
own pull request, as the move into a merge reads it since the take rule (LEGION 2026-12-18 01:51Z). -/
def MergeQueued (_s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Merging ∧ t.pullState = PullRequestOpen

instance (s : State) (t : Task) : Decidable (MergeQueued s t) := by unfold MergeQueued; infer_instance

/-! ## The next move -/

/-- The next move of a task (M1-M9). `reaches n` is the hypothesis that the notice `n` reaches its recipient. -/
inductive NextMove (reaches : Notice → Prop) (s : State) : Task → Prop
  /-- M1: its start is owed. This counts row 3's wait (`RefusedStart`): a start the engine refused because the
  deployment no longer defines the step's role or model stays owed, the controller told once, and the step waits for
  the deployment or a plan version to define its role again (LEGION 2026-12-19 04:37Z). -/
  | owed {t : Task} : Idle t → StartOwed s t → NextMove reaches s t
  /-- M2: the held start's agent is held (`Blocked`: an occupant of the running steps, or an earlier held start, holds
  it; Main's decision of 2026-12-19, LEGION's held-start fix: a held start whose agent is free is no move, as no fact
  starts it before the next one), and each task that holds it can move. The blockers are well founded: an earlier held
  start that blocks `t` stands at a lower index (`EarlierHolds`: `j < i`), and its task's move is a smaller `NextMove`
  (the type is inductive), so every chain of held starts blocking each other is finite and ends in a held start a
  running step blocks, whose task moves (`HeldChain.chain_ends`); no held start blocks itself through a chain
  (`HeldChain.earlier_wf`, `ProgressHeldChain.lean`). -/
  | held {t : Task} (i : Nat) : t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i → Blocked s i →
      (∀ a, OccupantHolds s i a → ∃ u ∈ s.tasks, u.id = a.task) →
      (∀ a, OccupantHolds s i a → ∀ u ∈ s.tasks, u.id = a.task → NextMove reaches s u) →
      (∀ j, EarlierHolds s i j → ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD j default).task → NextMove reaches s u) →
      NextMove reaches s t
  /-- M3 -/
  | report {t : Task} : Idle t → ReportOwed s t → NextMove reaches s t
  /-- M4 -/
  | read {t : Task} : Attesting t → ReadDue s t → NextMove reaches s t
  /-- M5 -/
  | join {t : Task} : t.state = TaskRunning → t.wait = WaitJoin → NextMove reaches s t
  /-- M6 -/
  | waitsOn {t u : Task} : Attesting t → WaitsFor s t u → NextMove reaches s u → NextMove reaches s t
  /-- M6 for a task that has not started (R7): a need not done, which can move. `NextMove` is inductive, so the chain
  of needs is finite (R29). -/
  | needsWait {t u : Task} : Unstarted t → u ∈ s.tasks → u.id ∈ t.needs → ¬ NeedDone s u → NextMove reaches s u →
      NextMove reaches s t
  /-- M7 -/
  | notice {t : Task} (n : Notice) : NoticeOwed s t n → reaches n → NextMove reaches s t
  /-- M8 -/
  | mergeQueued {t : Task} : MergeQueued s t → NextMove reaches s t
  /-- M9 (R7): a task that has not started, whose every need is done, in a tree that does not linger: the engine starts
  it (`startReady`, `workflow/tasks.go:96`), after each move of a task past its last step (`runReady`,
  `corerun/workflowcore/carry.go:703-724`), at the gate's opening and at a new plan version. While the tree lingers the
  engine starts nothing (the line skips a lingering member, `record/project.go:2101`; a new plan version returns at
  `workflow/plan_given.go:274-277`; the core's work points do nothing, `C5Points.lean`): its move is the linger's end,
  which the p-core-holds split takes (a linger is `NoHolds`' first hold). `gateOpened`'s own early return on a lingering
  tree (`workflow/engine_phase_start.go:438-440`) never fires: its one caller, admission's first-phase promotion, admits
  only an admitted, live, unlingering member with its gate open (`firstPhaseStartsNow`, `record/project.go:1981-1983,
  2096-2106`; the same on main 6ad3bb3e, `engine_phase_start.go:425-427`, `project.go:2074, 2078`). -/
  | startReady {t : Task} : s.lingers = false → Unstarted t → (∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      NextMove reaches s t
  /-- The verifying holds it (LEGION's rule and ruling (a)): it passed, or runs and waited for its
  attestation, and now waits for the verifying that holds its rejoin or its return (`WaitVerifying`, Go's
  `waitVerifying`), and a task verifies; the settle after that verifying ends gives it back its wait
  (`releaseVerifying`). Its move is the end of that verifying: the owner's decided wait 1, merged work with a check
  not yet passed, which stands on the controller's hourly list for 24 hours. -/
  | heldByVerifying {t : Task} : t.wait = WaitVerifying → (∃ u ∈ s.tasks, u.state = TaskVerifying) →
      NextMove reaches s t
  /-- M10 (S3; INFRA-3570 R13, R24; LEGION 2026-12-17 23:31Z, points 1-3): the task stands idle at its merge while the
  first of its stale steps runs again in place at `p`, and that step's start is owed there (`MergeRerunOwed`): the
  delivery, as M1's. -/
  | rerunOwed {t : Task} {p : Int64} : MergeRerunAt t p → MergeRerunOwed s t p → NextMove reaches s t
  /-- M10: that step's run is open at `p` and its report is owed (`MergeRerunReport`), as M3's. -/
  | rerunReport {t : Task} {p : Int64} : MergeRerunAt t p → MergeRerunReport s t p → NextMove reaches s t
  /-- M10: that step's start is held at `p` (`MergeRerunHeld`), its agent held, and each task that holds it can move,
  as M2's. -/
  | rerunHeld {t : Task} {p : Int64} (i : Nat) : MergeRerunAt t p → MergeRerunHeld s t p i → Blocked s i →
      (∀ a, OccupantHolds s i a → ∃ u ∈ s.tasks, u.id = a.task) →
      (∀ a, OccupantHolds s i a → ∀ u ∈ s.tasks, u.id = a.task → NextMove reaches s u) →
      (∀ j, EarlierHolds s i j → ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD j default).task → NextMove reaches s u) →
      NextMove reaches s t
  /-- M10: nothing starts that step in the issue's generation (`RerunStarted`): no start owed there, held there or run
  there. The next settle starts it in place (`oweCarriedReruns`, Go `core/workflow/settle.go` at CoreDeletions-2's
  2938dfa5, which a re-admission into a new generation needs; the copy's `oweCarriedReruns` and its lemma
  `oweCarriedReruns_starts`). -/
  | rerunSettle {t : Task} {p : Int64} : MergeRerunAt t p → ¬ RerunStarted s t p → NextMove reaches s t
  /-- A matching pull-request fact resets the replacement's approval and binds it to the merge before it can be
  taken (`resetForReplacement`, also tried by `oweCarriedRerun`). -/
  | replacement {t : Task} : Idle t → phaseAt t = Merging → replacedAtMerge t = true → NextMove reaches s t

/-- The guarantee: an issue that wants agents (R36: "An issue in backlog wants no agents") has a next move for each of
its open tasks. -/
def Progressing (reaches : Notice → Prop) (s : State) : Prop :=
  s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMove reaches s t

/-! ## The input's contract -/

/-- R14, R29: the plan's needs have no cycle. `plan.Validate` refuses a plan with a cycle of needs
(`packages/daemon/internal/plan/validate.go:332-335`, reason `needsItself`), and `register_plan` stores only plans it
takes. Stated as a rank that every need of a task of the state lowers. -/
def NeedsAcyclic (s : State) : Prop :=
  ∃ rank : String → Nat, ∀ t ∈ s.tasks, ∀ n ∈ t.needs, rank n < rank t.id

/-- At most one task merges, and no task needs one that merges: the issue's merge is the one task no task needs
(`Walk.Merges`, `workflow/pullrequest.go:1082-1084` at daemon-cutover 8ddf85a2; the adapter puts the merge on that
task's line alone, `corerun/workflowcore/line.go`). -/
def OneMerge (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges t = true → merges u = true → t.id = u.id) ∧
    ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges u = true → u.id ∉ t.needs

/-- Since S3 (INFRA-3570 R13, R24), every place a task still has to run again at its merge (`reruns`) is a step of its
line, and no merge: the core writes `reruns` only by `joinReruns` (`Step.lean`: places of the line, from the old reruns
and the stale places, which are step places before the task's merge, `stalePlaces`), by dropping the first after its
pass (`rerunPassed`) and by clearing them (`clearReruns`, `rejoinAttester`); every core event keeps it. The loaded state
has it by the loader premise 'loaded reruns are non-merge steps' (LEGION's yes, 2026-12-20 18:32Z; a premise of the
P1-P3 class): S3's Go loads `Task.Reruns` from the plan row (`corerun/workflowcore/load.go:297-299` at CoreDeletions-2's
095e77b9), whose only writer is the core's save (`record/plan_tasks.go:293-306`, `SetTaskReruns`, from
`save.go:195-196`); CoreDeletions-2's Go test (a round trip, a carried re-admission, a plan version that changes the
line, and a planted writer that must fail) backs it. -/
def RerunPlaces (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ p ∈ t.reruns, (stepAt t p).2 = true ∧ (stepAt t p).1.phase ≠ Merging

instance (s : State) : Decidable (RerunPlaces s) := by unfold RerunPlaces; infer_instance

/-- C1 (S3, Main's decision of 2026-12-21): every start owed is owed at an entry not below that of any run of its task,
place and role that its role's entries raised (an entry above 0). The core owes a start only at its role's next entry,
one above the highest of the role (`enterReady`: Go `core/workflow/step.go:472-473, 477` at S3's head c4ff4dda), and it
first withdraws every start owed to its task at that place and role (`step.go:463`), so the run it puts with that entry
stands below no start owed; withdrawals and deliveries only remove owes. A run of entry 0 raises no entry and is not
read, as `OwesApart` and `RunsApart` read only entries above 0: the acceptance's entry puts a run of entry 0 at a place
no fresh owe guards (`step.go:429-430`). So the run of the highest entry at a place stands only where no start of it is
owed at that entry or a later one, which `rerunDelivered` reads (Go `core/workflow/approval.go:347-356`: an owe at or
after the run's entry is a start no run has taken yet). The loaded state has it by the loader premise 'loaded owes are
fresh' (`ContractL`, `ProgressStated.lean`). -/
def OwesFresh (s : State) : Prop :=
  ∀ o ∈ s.owed, ∀ r ∈ s.runs, r.task = o.task → r.place = o.place → r.role = o.role → 0 < r.entry → r.entry ≤ o.entry

instance (s : State) : Decidable (OwesFresh s) := by unfold OwesFresh; infer_instance

/-- One held start per task (S3, Main's decision of 2026-12-21): no two held starts of the issue's generation are of
one task. The core puts a held start only in `waitAgent`, which withdraws every held start of its task first (Go
`core/workflow/agent_wait.go:126-139` at S3's head c4ff4dda: `mootAgentTask(t.ID)` at `:127`, the `put` at `:136`);
the held start of a stale step is held through it too (`holdRerun`, `core/workflow/approval.go:110-117`); every other
write of the waits removes held starts (`mootAgentWait`, `withdrawAgentWaits`, `supersedeReruns`) or rewrites one in
place (`setAgentWaitFailure`). The loaded state has it by the loader premise 'one held start per task loads'
(`ContractL`, `ProgressStated.lean`). -/
def WaitsOnePerTask (s : State) : Prop :=
  ((s.agentWaiters.filter fun w => w.generation == s.generation).map (·.task)).Nodup

instance (s : State) : Decidable (WaitsOnePerTask s) := by unfold WaitsOnePerTask; infer_instance

/-- E (S3, Main's decision of 2026-12-21): a task with a stale step still to run again stands at its merge
(`standing`, which reads the step of a running or passed task). The core joins reruns only to a task standing at its
merge (`rerunAgain`, from `resetApproval` and `resetOn` under `standing == Merging`: Go `core/workflow/approval.go:311,
395` at S3's head c4ff4dda), drops the first after its pass (`rerunPassed`, `:228`), and clears them (`clearReruns`,
`:215`, and the rejoin); the move that takes the merge needs none left (`takesMergeNow`, `core/workflow/step.go:555`).
The loaded state has it by the loader premise 'loaded reruns stand at the merge' (`ContractL`, `ProgressStated.lean`). -/
def RerunsAtMerge (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.reruns ≠ [] → standing t = Merging

instance (s : State) : Decidable (RerunsAtMerge s) := by unfold RerunsAtMerge; infer_instance

/-- A passed task merges nothing (S3, 2026-12-21; the clause E's keep reads), stated as `DoneKept.MergeContract`'s
`notPassed`: a task that merges is not passed. A task passes only by `doneState`, which passes a task that merges
nothing and makes every other done (the copy's `doneState`, `Attest.lean:883-884`; Go `core/workflow/attest.go:777-782`
at S3's head c4ff4dda), and a later plan version that would give the merge to a passed task is refused (Go
`mergeMovedToPassed`, `workflow/plan_given.go:438-450` on main, `:405` at c4ff4dda). So a passed task stands at no
merge (`standing` reads its step, Go `core/workflow/step.go:659-665`), and by `RerunsAtMerge` it owes no rerun: the
write that makes it done (`finishAttested`) keeps E. The loaded state has it by the loader premise 'a loaded passed
task merges nothing' (`ContractL`, `ProgressStated.lean`). -/
def PassedMergesNothing (s : State) : Prop :=
  ∀ t ∈ s.tasks, merges t = true → t.state ≠ TaskPassed

instance (s : State) : Decidable (PassedMergesNothing s) := by unfold PassedMergesNothing; infer_instance

/-- Every reviewing step of a line is the reviewer's (S3, S3OnMain for Main, 2026-12-21; the clause E's keep reads in
the report path). A line's phases are the record's line (`record.Line`, Go `corerun/workflowcore/line.go:39`;
`record/plan.go:761-763`), which is `plan.Line` (`plan/plan.go:664-673`): it sets each step's phase to
`plan.RunsAs(step.Role)`, and `RunsAs` (`plan/plan.go:561-569`) with `builtinRoles` (`plan/plan.go:517-521`) gives
the reviewing phase to the `reviewer` role alone. The copy's line step takes its role from the same plan step
(`PlaceRoleAt`, `record/plan.go:863-868`, through `lineSteps`, `line.go:160-181`); a joined step is its own plan step
with its own role. Without it a report at a stale reviewing step of another role takes the reviewing branch
(`Step.lean`'s report), `reviewRerun` reads the reviewer's place and finds none, and the settle moves the task off its
merge with its rerun kept, which breaks `RerunsAtMerge`. No core event writes a line. The loaded state has it by the
loader premise 'a reviewing step is the reviewer's' (`ContractL`, `ProgressStated.lean`). -/
def ReviewingIsReviewer (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.phase = Reviewing → step.role = Reviewer

instance (s : State) : Decidable (ReviewingIsReviewer s) := by unfold ReviewingIsReviewer; infer_instance

/-- The tasks of the plan that no task of it needs, in the plan's order: its sinks (`plan.Sinks`,
`packages/daemon/internal/plan/plan.go`; the loader's `record.StoredPlan.Sinks`). -/
def sinks (s : State) : List Task :=
  s.tasks.filter fun u => s.tasks.all fun t => !t.needs.contains u.id

/-- The issue's merge is still ahead: a task of it runs at a place of its line that is no merge. The record then puts the
issue at that place's phase or an earlier one, since merging is the last phase of today's order and the issue stands at
the first phase a task runs at (`issuePhaseOfTasks`, `packages/daemon/internal/workflow/line.go`; a task the record
holds waiting loads running at place 0, `corerun/workflowcore/line.go`, and is left out), never at merging, verifying or
done, so `record.ChangeUnmerged` (`packages/daemon/internal/record/record_holds.go`) holds of it, and no task of a plan
of several sinks takes its merge (`record.MergingTaskOf`: one sink at its merge, every other done). -/
def MergeAhead (s : State) : Prop := ∃ t ∈ s.tasks, t.state = TaskRunning ∧ t.«at» ≠ 0 ∧ phaseAt t ≠ Merging

instance (s : State) : Decidable (MergeAhead s) :=
  inferInstanceAs (Decidable (∃ t ∈ s.tasks, t.state = TaskRunning ∧ t.«at» ≠ 0 ∧ phaseAt t ≠ Merging))

/-- The loader's contract on the plan's sinks (README, "The input's contracts"): a plan the loader gives, for any event but
the delivery of an owe, of an issue whose merge is still ahead has one sink. It rests on three things, none a count of
stored rows. Intake refuses a plan of more than one (`plan.Supported`, `plan/validate.go:855`), and every writer of a
plan stores exactly a version intake took, or the one task of the default steps, so no writer of this release stores a
plan of two or more tasks with every stored needs array empty. Rows of that shape make each of their tasks a sink: the
load refuses such a plan of an issue whose change has not merged and no one sink of which takes its merge
(`record.SinksHold`, `record.NeedsUnrecorded`, `corerun/workflowcore/load.go`; the boot, the first step and a
re-admission's carry hold it too, `workflow/plan_sinks.go`), whose Go test is `TestTheLoaderRefusesAPlanOfTwoSinks`
(`corerun/workflowcore/merge_contract_test.go`). A plan whose needs are recorded loads, whatever its sinks
(`TestTheLoaderLoadsAPlanWhoseNeedsAreRecorded`), so for it the contract rests on intake and the writers, not on the load:
rows of such a plan with several sinks, written past the writers, would load. The loader gives a plan of several sinks
otherwise only of an issue in verifying or at done, or
one whose one sink at its merge takes the merge with every other sink done (LEGION, 2026-12-20), where no task runs at a
place that is no merge, so the contract asks one sink only where the merge is ahead. The one exception is the delivery of
an owe (`EventDelivered`): the load gives it the state of a held issue, plan and all, since it closes the owe its effect
id names and steps no work of the issue, and a refused delivery would leave the owe open with nothing to close it
(`TestTheHoldOfAPlanOfTwoSinksLetsADeliveredOweThrough`, `corerun/workflowcore/merge_contract_test.go`). A premise built on
this contract is of the state an event other than a delivery is stepped from. Its controls are
`oneSink_refutes_two_sinks`, `oneSink_one_sink` and `oneSink_two_sinks_at_merge` (`ProgressStated.lean`). -/
def OneSink (s : State) : Prop := MergeAhead s → (sinks s).length = 1

instance (s : State) : Decidable (OneSink s) :=
  inferInstanceAs (Decidable (MergeAhead s → (sinks s).length = 1))

/-- An owed start and an open run of the same task, role and positive entry are of the same place and of the issue's
generation: the run end withdraws the owes of a run it ends by task, role and entry (`endOverRuns`,
`Step.lean:808-809`), so an owe beside an over run of its entry would be withdrawn with it. The record's owes are kept
by the obligation table, whose subject holds no generation (`corerun/workflowcore/owed.go:24-60`), and a re-admission
keeps the old generation's owes and open runs (`admit/admit.go:2234-2420`). The proof's invariant keeps it (`Contract`:
every core event keeps it); the statement does not assume it (`ContractL`, `ProgressStated.lean`):
`fact_keeps_progress_step` (`ProgressFinal.lean`) splits on it, a `sorry` naming the classification's SHARED row
"Re-admission carrying open runs (OwesApart)", which `ProgressEventsFindings.apart_stalls` reaches. -/
def OwesApart (s : State) : Prop :=
  ∀ o ∈ s.owed, ∀ r ∈ s.openRuns, r.task = o.task → r.role = o.role → r.entry = o.entry → 0 < r.entry →
    r.place = o.place ∧ r.generation = s.generation

/-- Every positive entry of an open run, and every owed entry, is at most its role's highest entry the state reads: the
highest of the current generation's runs (`highestEntry`) or of the role's entries over every generation (`roleEntry`;
`State.entries` is loaded as the highest entry of each role over all runs, `corerun/workflowcore/load.go:536-567`). So
the entry a move raises (`enterReady`, `Step.lean:242`) is above every entry of an open run or an owe. -/
def EntriesBelow (s : State) : Prop :=
  (∀ r ∈ s.openRuns, 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) ∧
    ∀ o ∈ s.owed, o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role)

/-- An open run and a run of the generation's runs of the same task, role and positive entry are one run: of the same
place, in the issue's generation (entries are raised fresh for each role's start, `enterReady`, `Step.lean:242`, and the
loader reads both from the same run rows, `corerun/workflowcore/load.go:489-533`, `settle_inputs.go:32-93`). -/
def RunsApart (s : State) : Prop :=
  ∀ r ∈ s.openRuns, ∀ u ∈ s.runs, r.task = u.task → r.role = u.role → r.entry = u.entry → 0 < r.entry →
    r.place = u.place ∧ r.generation = s.generation

/-- No held start is a merge's: every wait for an agent stands at a step that is no merge. The core waits for an agent
only where `agentBusy` holds (`enter`, `awaitAgent`), and that read is false at a merge (`agentBusyUnder`,
`Step.lean:186-187`; Go's `agentBusyUnder`, `core/workflow/step.go:464-466` at #10082's head 0d2156a2); the start it keeps names
the phase of that step (`waitAgent`, `Step.lean:129-139`). The loader reads a held start's phase from the step at the
place of a plan row that waits for its agent (`corerun/workflowcore/settle_inputs.go:105-129`), a row only the core's
wait writes, or, for an open start obligation, from the step at the obligation's place where the obligation's role
works it (`openedAs`, `settle_inputs.go:173-201`), a place the core's wait opened. With `HeldStart` it gives that no
task waiting for its agent stands at its merge (`Writes.heldStart_phase`, `ProgressWrites.lean`). -/
def NoMergeWaits (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.start.phase ≠ Merging

instance (s : State) : Decidable (NoMergeWaits s) := by unfold NoMergeWaits; infer_instance

def NoWaitAtMerge (s : State) : Prop :=
  ∀ t ∈ s.tasks, (stepAt t t.«at»).1.phase = Merging → t.wait ≠ WaitAttestation ∧ t.wait ≠ WaitVerifying

instance (s : State) : Decidable (NoWaitAtMerge s) := by unfold NoWaitAtMerge; infer_instance

def UnattestingMerges (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.phase ≠ Merging

instance (s : State) : Decidable (UnattestingMerges s) := by unfold UnattestingMerges; infer_instance

/-- The proof's form of the loader's contract on every state an event reads (README, "The input's contracts"; the
statement reads `ContractL`, `ProgressStated.lean`, which leaves out `OwesApart`): distinct task ids
(`plan.FromBlocks`, `plan_tasks`' key), implementation only at a step place and lines bounded (`Rows.Contract`), the
running steps known (`corerun/workflowcore/load.go:99-107`), effect ids not below 0 (the store's `check (id > 0)`), the
plan's needs acyclic and one merge, and every wait for an agent the core's own (its `Episode` the `await_agent` that
opened it, never 0: the loader skips a row whose mark names no open obligation,
`corerun/workflowcore/settle_inputs.go:99-157`, and `adoptWaits` hands the core every other wait,
`corerun/workflowcore/events.go:126-160`), no held start a merge's (`NoMergeWaits`, kept beside `RunsApart` so the
contract keeps its shape for the proofs that read its parts by position), and every need naming a task of the plan
(`plan.Validate` refuses a `needs` word that names no task, `plan/validate.go:179, 240`). Since S3 every place a task
still has to run again at its merge is a step of its line that is no merge (`RerunPlaces`), and beside it (S3, Main's
decision of 2026-12-21; kept in the pair's place so that `OneMerge` keeps its position): every start owed is fresh
against the runs of its place and role (`OwesFresh`, C1), one held start per task (`WaitsOnePerTask`), a task with
reruns stands at its merge (`RerunsAtMerge`, E), a passed task merges nothing (`PassedMergesNothing`), and every
reviewing step is the reviewer's (`ReviewingIsReviewer`). The loader excludes waits for attestation or verification at
a merge (`NoWaitAtMerge`), and the merge steps it loads do not attest (`UnattestingMerges`). -/
def Contract (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧
    (OneMerge s ∧ RerunPlaces s ∧ OwesFresh s ∧ WaitsOnePerTask s ∧ RerunsAtMerge s ∧ PassedMergesNothing s ∧
      ReviewingIsReviewer s ∧ NoWaitAtMerge s ∧ UnattestingMerges s) ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

theorem Contract.noWaitAtMerge {s : State} (h : Contract s) : NoWaitAtMerge s :=
  h.2.2.2.2.1.2.2.2.2.2.2.2.1

theorem Contract.unattestingMerges {s : State} (h : Contract s) : UnattestingMerges s :=
  h.2.2.2.2.1.2.2.2.2.2.2.2.2

/-! ## No hold: the holds R29, R41 and R42 forbid (#10082) -/

/-- No hold the spec forbids stands, and none can start: the tree does not linger (R41), no issue beneath, resting root
or open Dispatch child holds a retro or a start (R5, R29, R37), and no task or held start is held: `held` (R42),
`held_for_children` and `awaiting_children` (R29), an agent held by children (R29). The copy still has each of these
holds. `ProgressHolds.lean` gives, for the linger, each retro hold (beneath, resting root, open child),
`awaiting_children` and an agent held by children, a state and a fact that leave an open task with no next move, each
with its control. The task states `held`, `held_for_children` and `awaiting_children` are already outside `Ledger []`
(`ledger_unheld`), and no write makes them but the engine's holds of a ready task's start, which the split below takes.
An agent held by children leaves its held start unreleased with nothing holding its agent, which M2 does not read as a
move (`Blocked`; `agent_held_cx`). A held start held by children
gives no counterexample on #10082 either: the re-admission, which on b66fed97's model made one its task's only current
start, ends every wait for an agent and leaves no held start of its generation (`ProgressHolds.lean`,
`readmit_ends_waits`, `stale_children_excluded`). The proof's
invariant keeps `NoHolds` (every core event keeps it); the statement does not assume it: `fact_keeps_progress_step`
(`ProgressFinal.lean`) splits on a hold at the fact's first state or after a write, a `sorry` naming p-core-holds,
which removes these holds from the copy after the cutover (`ProgressHolds.holds_stalls` reaches it). -/
def NoHolds (s : State) : Prop :=
  s.lingers = false ∧ s.beneath = [] ∧ s.resting = [] ∧ s.openChildren = [] ∧
    (∀ t ∈ s.tasks, t.state ≠ TaskHeld ∧ t.state ≠ TaskHeldForChildren ∧ t.state ≠ TaskAwaitingChildren ∧
      t.agentHeldByChildren = false) ∧
    (∀ w ∈ s.agentWaiters, w.childrenHeld = false)

/-! ## What a task carries from one fact to the next -/

/-- What a running task that waits for nothing carries between facts, which the next fact's settle cannot recompute:
its owed start (M1), the open run of its step (M3, or the report taken that M7 and M8 read), its acceptance, its
merge into another issue's branch (M7), its merge whose own pull request is open (M8: a new pull request of the task
after a closed one, Main 2026-12-18), or that it has not started (place 0: M6's wait on its needs, or the engine's
start of it, M9). The merge cases read the task's own pull request, as the move into a merge does since the take rule
(LEGION 2026-12-18 01:51Z, which #10082 carries). -/
def IdleCarried (s : State) (t : Task) : Prop :=
  StartOwed s t ∨ OpenRunAt s t ∨ phaseAt t = Accepting ∨
    (phaseAt t = Merging ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true) ∨
    (phaseAt t = Merging ∧ (t.pullState = PullRequestOpen ∨ t.pullState = PullRequestClosed ∨
      onMainByOwnPullRequest t = true ∧ s.closeHeld = true ∨ replacedAtMerge t = true)) ∨
    t.«at» = 0

/-- What each task carries: a state the core writes, a wait it writes, a running task at a step, a passed task or a wait
for attestation only on a plan that attests (`doneState`, `waitAttestation` is reached through `passAttested` and
`returnAttested` only where `attests` holds), and the history of an idle task (`IdleCarried`), of a task waiting for its
agent (a held start, M2) and of a task at its merge while a stale step runs again there (`MergeRerunCarried`, M10).
A task the verifying guard holds (`holdable`, `waitVerifying`) waits for the verifying, running or passed, and carries
what it carried before the hold: the plan attests, and a running one merges if it implements, as it did while it waited
for its attestation, which the end of the hold gives back (`releasedTask`).

The merge cannot be taken while a stale step still has to pass again or the replacement pull request has not been
bound to this merge (`takesMergeNow`). -/
def Carried (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation) ∨
      (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ t.wait = WaitVerifying) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation ∨ t.wait = WaitVerifying → s.attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation ∨ t.state = TaskRunning ∧ t.wait = WaitVerifying → implements t = true →
      merges t = true) ∧
    (Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ t.reruns ≠ [] ∨ replacedAtMerge t = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    (∀ p, MergeRerunAt t p → MergeRerunCarried s t p)

/-- With no rerun left, the task's own merge can still wait for its close or for the replacement binding. -/
theorem Carried.mergeHeld {s : State} {t : Task} (h : Carried s t) (hr : t.reruns = []) :
    Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ replacedAtMerge t = true := by
  intro hi hm hp
  rcases h.2.2.2.2.2.2.1 hi hm hp with h1 | h1 | h1 | h1
  · exact Or.inl h1
  · exact Or.inr (Or.inl h1)
  · exact absurd hr h1
  · exact Or.inr (Or.inr h1)

/-- `Carried` with its merge-rerun clause read only at the places whose start is not in progress in `P` (task and
place): the fact's `SettleStart` before a start (`pendAfter`, `Fact.lean`) ends the run it restarts there, and the
engine's `StartRun` right after it opens the new one (`EngineWrite.startRun`, which takes the pair out of `P`). Its
other clauses are `Carried`'s, word for word; outside `P`'s pairs of `t` it is `Carried` (`CarriedEx.carried`). -/
def CarriedEx (P : List (String × Int64)) (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation) ∨
      (t.state = TaskRunning ∨ t.state = TaskPassed) ∧ t.wait = WaitVerifying) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation ∨ t.wait = WaitVerifying → s.attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation ∨ t.state = TaskRunning ∧ t.wait = WaitVerifying → implements t = true →
      merges t = true) ∧
    (Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ t.reruns ≠ [] ∨ replacedAtMerge t = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    (∀ p, MergeRerunAt t p → (t.id, p) ∉ P → MergeRerunCarried s t p)

theorem Carried.ex {P : List (String × Int64)} {s : State} {t : Task} (h : Carried s t) : CarriedEx P s t := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, fun p hp _ => h10 p hp⟩

/-- Where no start of `t` at a stale step it runs again is in progress, `CarriedEx` is `Carried`. -/
theorem CarriedEx.carried {P : List (String × Int64)} {s : State} {t : Task} (h : CarriedEx P s t)
    (hP : ∀ p, MergeRerunAt t p → (t.id, p) ∉ P) : Carried s t := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, fun p hp => h10 p hp (hP p hp)⟩

/-- More starts in progress exempt more. -/
theorem CarriedEx.mono {P Q : List (String × Int64)} {s : State} {t : Task} (h : CarriedEx P s t)
    (hPQ : ∀ p, (t.id, p) ∈ P → (t.id, p) ∈ Q) : CarriedEx Q s t := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, fun p hp hq => h10 p hp fun hm => hq (hPQ p hm)⟩

/-- `CarriedEx`'s merge clause with no rerun left. -/
theorem CarriedEx.mergeHeld {P : List (String × Int64)} {s : State} {t : Task} (h : CarriedEx P s t)
    (hr : t.reruns = []) :
    Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true ∨ replacedAtMerge t = true :=
  (h.carried fun _ ha => by
    have hh := ha.2.2
    simp [hr] at hh).mergeHeld hr

/-- A task the verifying guard holds (`holdable`: passed, or running and waiting for its attestation) carries, waiting
for the verifying, what it carried, in any state whose plan attests as it did: it is neither idle nor waiting for its
agent, so no other field of the state is read. -/
theorem Carried.held {s s' : State} {T : Task} (h : Carried s T) (hh : holdable T = true)
    (ha : s'.attests = s.attests) : Carried s' { T with wait := WaitVerifying } := by
  obtain ⟨c1, -, c3, c4, c5, c6, -, -, -, -⟩ := h
  have hst : T.state = TaskPassed ∨ T.state = TaskRunning ∧ T.wait = WaitAttestation := by
    unfold holdable at hh
    simpa only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] using hh
  have hne : WaitVerifying ≠ ("" : String) := by decide
  refine ⟨c1, Or.inr (Or.inr ⟨?_, rfl⟩), fun hr => Or.inl ?_, fun _ => ?_, c5, fun hw hi => ?_,
    fun hi => absurd hi.2 hne, fun hi => absurd hi.2 hne,
    fun _ hw => absurd (show WaitVerifying = WaitAgent from hw) (by decide),
    fun _ hra => absurd hra.1.2 hne⟩
  · rcases hst with hp | ⟨hr, -⟩
    · exact Or.inr hp
    · exact Or.inl hr
  · rcases hst with hp | ⟨-, hw⟩
    · exact absurd (hp.symm.trans hr) (by decide)
    · rcases c3 hr with hs | ⟨-, hw'⟩
      · exact hs
      · rw [hw] at hw'; exact absurd hw' (by decide)
  · rw [ha]
    rcases hst with hp | ⟨-, hw⟩
    · exact c4 (Or.inl hp)
    · exact c4 (Or.inr (Or.inl hw))
  · rcases hw with hw | ⟨hr, -⟩
    · exact absurd (show WaitVerifying = WaitAttestation from hw) (by decide)
    · rcases hst with hp | ⟨-, hwa⟩
      · exact absurd (hp.symm.trans hr) (by decide)
      · exact c6 (Or.inl hwa) hi

/-- A task that waits for a verifying, as the end of the hold leaves it (`releasedTask`: passed and waiting for nothing,
or waiting for its attestation again), carries what it must in any state whose plan attests as it did:
it is neither idle nor waiting for its agent, so no other field of the state is read. -/
theorem Carried.released {s s' : State} {T : Task} (h : Carried s T) (hv : T.wait = WaitVerifying)
    (ha : s'.attests = s.attests) : Carried s' (releasedTask T) := by
  obtain ⟨c1, c2, c3, c4, c5, c6, -, -, -, -⟩ := h
  have hrp : T.state = TaskRunning ∨ T.state = TaskPassed := by
    rcases c2 with hw | ⟨-, hw | hw | hw⟩ | ⟨hs, -⟩
    · rw [hv] at hw; exact absurd hw (by decide)
    · rw [hv] at hw; exact absurd hw (by decide)
    · rw [hv] at hw; exact absurd hw (by decide)
    · rw [hv] at hw; exact absurd hw (by decide)
    · exact hs
  have hrel : releasedTask T =
      { T with wait := if (T.state == TaskPassed) = true then "" else WaitAttestation } := by
    unfold releasedTask
    rw [if_neg (by simp [hv])]
  rw [hrel]
  rcases hrp with hr | hp
  · have hif : (if (T.state == TaskPassed) = true then "" else WaitAttestation) = WaitAttestation := by
      rw [hr]; decide
    rw [hif]
    have hne : WaitAttestation ≠ ("" : String) := by decide
    refine ⟨c1, Or.inr (Or.inl ⟨hr, Or.inr (Or.inr rfl)⟩), fun _ => Or.inl ?_, fun _ => ?_, c5,
      fun _ hi => c6 (Or.inr ⟨hr, hv⟩) hi, fun hi => absurd hi.2 hne, fun hi => absurd hi.2 hne,
      fun _ hw => absurd (show WaitAttestation = WaitAgent from hw) (by decide),
      fun _ hra => absurd hra.1.2 hne⟩
    · rcases c3 hr with hs | ⟨-, hw'⟩
      · exact hs
      · rw [hv] at hw'; exact absurd hw' (by decide)
    · rw [ha]; exact c4 (Or.inr (Or.inr hv))
  · have hif : (if (T.state == TaskPassed) = true then "" else WaitAttestation) = "" := by
      rw [hp]; decide
    rw [hif]
    have hnr : T.state ≠ TaskRunning := by rw [hp]; decide
    refine ⟨c1, Or.inl rfl, fun hr => absurd hr hnr, fun _ => ?_, c5, fun hw _ => ?_,
      fun hi => absurd hi.1 hnr, fun hi => absurd hi.1 hnr, fun hr => absurd hr hnr,
      fun _ hra => absurd hra.1.1 hnr⟩
    · rw [ha]; exact c4 (Or.inl hp)
    · rcases hw with hw | ⟨hr, -⟩
      · exact absurd (show ("" : String) = WaitAttestation from hw) (by decide)
      · exact absurd hr hnr

/-- The end of the hold leaves a task that waits for no verifying as it was. -/
theorem releasedTask_of_ne {T : Task} (hv : T.wait ≠ WaitVerifying) : releasedTask T = T := by
  unfold releasedTask
  rw [if_pos (by simp [hv])]

/-- The end of the hold leaves no task waiting for a verifying. -/
theorem releasedTask_wait (t : Task) : (releasedTask t).wait ≠ WaitVerifying := by
  unfold releasedTask
  split
  · rename_i h
    simpa using h
  · show (if (t.state == TaskPassed) = true then "" else WaitAttestation) ≠ WaitVerifying
    split <;> decide

/-- Every task carries what it must, but a running task at a step whose start the fact still owes the core (`P`, task
and place): the engine hands it later in the same fact. A passed task stands at its line's end whether or not its
start is owed (an owed start is a running task's, and a running task passes only at its line's end, `moveOn`). A task
the fact still owes keeps its held start: the classification's row "Hand-off ends the wait" says #10082 reaches no
hand-off of a task waiting for its agent with no held start of the generation, and `Carried` gives that held start
only outside `P`. Restated for S3 (old form: `(t.id, t.at) ∉ P → Carried s t`): a task at its merge whose stale step's
start is in progress at `p` (`(t.id, p) ∈ P`, the `SettleStart` before its `StartRun`) is not read at `p`
(`CarriedEx`); every other clause, and the stale step at every other place, is read as before. -/
def Ledger (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    ((t.id, t.«at») ∉ P → CarriedEx P s t)

/-- **The exemption hides no stall**: a task the ledger reads, at its merge with a stale step to run again at `p` whose
start is not in progress (`(t.id, p) ∉ P`), carries that step. -/
theorem Ledger.rerun {P : List (String × Int64)} {s : State} (h : Ledger P s) {t : Task} (ht : t ∈ s.tasks)
    (hP : (t.id, t.«at») ∉ P) {p : Int64} (hra : MergeRerunAt t p) (hp : (t.id, p) ∉ P) : MergeRerunCarried s t p :=
  ((h t ht).2.2 hP).2.2.2.2.2.2.2.2.2 p hra hp

/-- Each occupant of the running steps names a task of the state that runs at a step and waits for nothing, or for a
join the core asked after it ran (`rejoinAttester`, `Attest.lean:805-820`, leaves the occupant). A task that has not
started stands at no step and runs nothing, so it is no occupant. The record's running
steps (`pods.RunningColumn`, `pods/pods.go:385`, read at every load by `corerun/workflowcore/load.go:99-107`) list a
task whose `step_wait` is empty, and the core forgets an occupant where its task waits for its agent or its
attestation, or finishes. M2 reads the occupant's task as the one that holds the agent. The occupants are in strictly
ascending task order, one per task (the column orders by task; `put` and `forgetRunningAgent` find a task's occupant
only in such a list). Every occupant, one held for its children too (LEGION 2026-12-18 08:34Z, decision 11): the
loader drops every running step of the task the children wait holds before it marks a step held for children
(`record/record_holds.go:341-347`, `besidesChildrenWait`, through `record/store.go:632-638` and
`corerun/workflowcore/load.go:101-109` at daemon-cutover 3e5132c7), so Go never loads an occupant held for its
children. Since S3 no occupant is of a task at its merge whose first stale step's start is held for its agent: the
record holds that wait as the task's own (`step_wait = 'agent'`, `rerunWait`,
`corerun/workflowcore/settle_inputs.go:115-117`), the running column lists no task that waits
(`pods/pods.go:389-391`), and the loader skips the running step of such a task (`corerun/workflowcore/load.go:116-118`,
all at CoreDeletions-2's fa84a527); in the core the rerun's start forgets the task's running agent before it holds
(`oweRerun`) and a passed rerun forgets it (`rerunPassed`). A task an occupant names while it waits for its join
stands, where it stands at its merge, with no rerun or at the occupant's place its first stale step (S3's A2, Main's
yes of 2026-12-21; the old form, `phaseAt t = Merging → t.reruns = []`, read the join as the rejoin's alone): the
rejoin (`rejoinAttester`, `Step.lean:704-726`) clears the reruns, and a reset lets the first stale step of a task at its
merge run again in place while the task waits there for its join (`oweRerun`, under `standing`), whose start remembers
the step's agent at the step's place (`enterReady` on the task as it stood there, `rememberRunningAgent`). The loader
lists that rerun's agent at the rerun's place for a task waiting at its merge for its join (Go
`corerun/workflowcore/load.go:136-165` at c0164aad, `rerunAt`, `settle_inputs.go:96-102`; S3's A2 test, red ca6501ca,
green at c0164aad's head), the loader premise 'a waiting task's running rerun is listed' (`InvL`,
`ProgressStated.lean`). `Faults/WaitingRerunUnlisted` is the loader without it. -/
def Occupants (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
  ∀ a ∈ s.runningAgents,
    ∃ t ∈ s.tasks, t.id = a.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∧ (∀ w ∈ s.agentWaiters, ¬ (MergeRerunAt t w.place ∧ RerunW s t w.place w)) ∨
        t.state = TaskRunning ∧ t.wait = WaitJoin ∧
          (phaseAt t = Merging → t.reruns = [] ∨ t.reruns.head? = some a.place))

/-- The invariant a fact keeps, the proof's: the contract, no forbidden hold, every task's history, and the running
steps. The statement starts from `InvL` (`ProgressStated.lean`), without `NoHolds` and `OwesApart`. -/
def Inv (s : State) : Prop := Contract s ∧ NoHolds s ∧ Ledger [] s ∧ Occupants s

/-! ## The contract on a fact's events

The engine's writes (`EngineWrite`), the acts, the close and the fact (`closeFact`, `factOf`, `runFacts`) are in the
shared module `Fact.lean`. -/

/-- A start the engine hands the core is the start of the step at its place, as the core reads it, where its task runs
there (`Events.AwaitAgent`, `corerun/workflowcore/events.go:180-203`: `agentStart` of the line at that place), and the
engine hands only the start of a step that stands, waiting for nothing (`giveBusyStarts`), or that waits for its agent
(`adoptWaits`, `events.go:120-160`). It hands no merge's start: a merge never waits for an agent (`agentBusyUnder`,
`Step.lean:186-187`), so no busy start and no wait of a merge reaches the core. -/
def StartMatches (s : State) (start : Owe) : Prop :=
  start.phase ≠ Merging ∧
  ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place →
    t.state = TaskRunning ∧ (t.wait = "" ∨ t.wait = WaitAgent) ∧
    (stepAt t start.place).2 = true ∧ (stepAt t start.place).1.role = start.role ∧
      (stepAt t start.place).1.phase = start.phase ∧ claimOf s t start.place = start.claim

/-- Row 3's wait (INFRA-3570's design row 3; LEGION 2026-12-19 04:37Z keeps it on #10082): the engine refuses the start
of a step whose role or model the deployment no longer defines (`workflow/core_doors.go:36-37, 252-253`
`refuseLostStart`, the controller told once, `:62-72`); the owe stands, its task at its place, and no run of its task,
place and entry is opened (`corerun/workflowcore/carry.go:299, 309, 311`). The step waits for the deployment or a plan
version to define its role again. Every other owed start opens its run in the transaction that applies its owe
(`carry.go:166-202`), and an owe of a place is mooted in the step its task leaves that place (LEGION 04:37Z,
`infra-6532/owe-leaves-place`). -/
def RefusedStart (s : State) (o : Owed) : Prop :=
  o.entry ≠ 0 ∧ (∃ t ∈ s.tasks, t.id = o.task ∧ t.«at» = o.place) ∧
    ∀ r ∈ s.runs, ¬ (r.task = o.task ∧ r.place = o.place ∧ r.entry = o.entry)

instance (s : State) (o : Owed) : Decidable (RefusedStart s o) := by unfold RefusedStart; infer_instance

/-- The contract on each event a fact applies, read in the state it is applied to. A hand-off is its step's start
(`corerun/workflowcore/events.go:180-199`); since LEGION's rule of 2026-12-18 08:34Z its free branch ends the task's wait
(`HandOffEndsWait`), so no exclusion of a stale hand-off remains here. The run of an owed task is open from the
transaction that applied its owe (`EngineWrite.startRun`; `corerun/workflowcore/carry.go:166-202`), before its delivery
(`daemon/outbox.go:5026-5038`, a later transaction) and before any report of its worker; so a delivery finds the run of
each task owed to it open, and a report of a role finds the run of each task owed to that role open, except row 3's wait
(`RefusedStart`): a report of the lost role from another task of the issue, or from an agent that outlived the
deployment's change, reaches the core while that owe has no run (traced at 0d2156a2: `api/handoff_position.go:290-338`
needs no open run). The completion route takes a tester's report, and a plan role's, only with the verdict pass or
fail (`api/handoff.go:350-363`: `TESTER_VERDICT_REQUIRED`, `STEP_VERDICT_REQUIRED`). A pull request event of the task's
own pull request, as the core derives it (`State.ownsPullRequest`, `Held.lean`; Go's `State.OwnsPullRequest`,
`core/workflow/held.go:125-127`, the gate `pullRequestEvent` reads, `:16`), carries the state and merge base the record
holds: each handler that raises the event writes its pull request first, in the same transaction
(`workflow/pullrequest.go:437` then `:477`, `:589` then `:626`, `:1011` and `:1041` then `:1050`, `:1664` then `:1677`),
the event carries the row the record then holds for that pull request (`corerun/workflowcore/events.go:54-59`,
`storedPullRequest`), and the loader reads `State.PullRequest` from the record in that transaction
(`corerun/workflowcore/load.go:156-157`), from the row of the issue, repository and number
(`record/store_pull_request_readers.go:951`); the record holds one row per pull request in any spelling of its
repository (`record/store_pull_request_writes.go:92-96, 110`). So a pull request with `State.PullRequest`'s Repo and
Number is the row the event carries. -/
def EventOK (s : State) (e : Event) : Prop :=
  (e.kind = EventAwaitAgent → StartMatches s e.agentStart) ∧
  (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → ∀ o ∈ s.owed, o.role = e.report.role →
    (∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∨ RefusedStart s o) ∧
  (e.kind = EventReport → (e.report.role = Tester ∨ isLegionRole e.report.role = false) →
    e.report.verdict = VerdictPass ∨ e.report.verdict = VerdictFail) ∧
  (e.kind = EventPullRequest → s.ownsPullRequest e.pullRequest.pullRequest = true →
    e.pullRequest.pullRequest.state = s.pullRequest.state ∧
      e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase)

/-- The contract on a list of acts, from the state `s` with the starts `P` still owed, the proof's form: each act meets
`guard` in the state it is applied to; each event meets `EventOK` and mints ids above 0; each write is one of
`EngineWrite`'s, after which the state meets the loader's contract, no hold stands and the running steps hold; at the
end every start owed was given, and `final` holds of the state the acts leave. The statement reads `ActsL`
(`ProgressStated.lean`), whose write clause asks no `NoHolds` and no `OwesApart`. -/
def ActsOK (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      ActsOK stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧ Occupants s' ∧
      ActsOK stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- The contract on the close of a fact, from the state `s` its acts left (`closeFact`, `Fact.lean`), in the order of
LEGION's fix of the held start (Main's decision of 2026-12-19): the `Settle` mints ids above 0; the engine's acts `mid`
(the end of its apply and every hand-off it queued) are `CloseAct`s meeting the contract on acts, which gives every start
they owe before the `AgentAvailable` (`ActsOK`: none owed at its end); the `AgentAvailable` mints ids above 0; and the
engine's acts `post` after it (that apply's own end) are `AvailAct`s meeting the contract on acts; and `mid` is in Go's
order, the engine's writes, then the hand-offs, none interleaved (`HandOrder`, `HeldRelease.closeFact`).

Between two acts of the close a part of `Inv` may be false, and `InvAt P` (`Ledger P`) holds in its place: a task whose
start the fact owes (`P`) carries nothing yet. These states are the close's own, as Go's: after the engine moves a ready
task to its first step (`CloseAct.readyMove`) it stands idle at its step with no run and nothing owed until its
hand-off (a `SettleStart`, then `AwaitAgent`), and after a snapshot that lists it, it holds its agent until then; after
a `SettleStart`, the start it precedes is owed to the fact until its run's start (`CloseAct.startRun`); and after the
stop of a lost role or the hold of a start on the issue's children (`CloseAct.stop`, `CloseAct.childrenHold`) a hold
stands (no `NoHolds`), which the contract on acts refuses and the statement splits on (`ProgressFinal.lean`). At the
`AgentAvailable` and at the close's end no start is owed, and `Inv` holds (`ProgressWhole.close_inv`). -/
def CloseOK (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsOK stepFn CloseAct
      (fun x => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsOK stepFn AvailAct (fun _ => HandOrder «at» mid)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 [] post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- The contract on a fact: its acts meet the contract on acts, with no start owed at its close, and its close meets
`CloseOK`. -/
def FactActs (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsOK stepFn (fun _ _ => True) (CloseOK stepFn «at» mid post)

/-- Every fact of a run meets the contract on its acts, from the state the facts before it left. -/
def FactsOK (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActs stepFn «at» mid post s [] acts ∧ FactsOK stepFn (factOf stepFn s acts «at» mid post) facts

/-! ## The parts of the proof

Guarantee 1 (`FactKeepsProgress`, `RunKeepsProgress`) is stated in `ProgressStated.lean`, over `Kept`
(`ProgressKept.lean`), and proved in `ProgressFact.lean` from four parts: each core event keeps the invariant with the
starts still owed (`EventKeeps`), each write does (`WriteKeeps`), every fact keeps `Kept` (`factOf_kept`), and the close
of a fact leaves a next move for each open task (`Close.CloseProgressKept`, `ProgressCloseWhole.lean`). -/

/-- The invariant within a fact, the starts `P` still owed: every part of `Inv` but the history of a task whose start
the fact still owes. -/
def InvAt (P : List (String × Int64)) (s : State) : Prop := Contract s ∧ NoHolds s ∧ Ledger P s ∧ Occupants s

/-- An event of the kind `kind` keeps the invariant within a fact, wherever its contract holds. -/
def EventKeeps (stepFn : State → Event → State × List Effect) (kind : EventKind) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), e.kind = kind → InvAt P s → EventOK s e →
    IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- Each write of the engine keeps the invariant within a fact: the starts it leaves owed are added, the starts it gives
leave the list. -/
def WriteKeeps : Prop :=
  ∀ (s s' : State) (P Q R : List (String × Int64)), InvAt P s → EngineWrite s s' Q R → Contract s' → NoHolds s' →
    Occupants s' → InvAt ((P ++ Q).filter fun p => p ∉ R) s'

/-! ## Reading the cases -/

theorem WaitsFor.mem {s : State} {t u : Task} (h : WaitsFor s t u) : u ∈ s.tasks := by
  cases h <;> assumption

/-- A decidable test that holds wherever `WaitsFor` does (`waitsFor_cases`): its cases over a task of the state, the
attester's read of `t` left out. A refutation shows it false of every task. -/
def WaitsForCases (s : State) (t u : Task) : Prop :=
  (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ (stepsPassed u = false ∨ u.passedHead = "") ∧
      Finished u = false) ∨
    (u.id ∈ t.needs ∧ Finished u = false) ∨
    (merges t = true ∧ t.wait = WaitAttestation ∧ u.id ≠ t.id ∧ Finished u = false) ∨
    (u.id ≠ t.id ∧ u.line.any (fun step => step.attests) = true ∧ attesterCovered s u = false ∧
      Finished u = false) ∨
    (∃ v ∈ s.tasks, v.id ≠ t.id ∧ v.line.any (fun step => step.attests) = true ∧ attesterCovered s v = false ∧
      Finished v = true ∧ u.id ∈ attesterInputs s v ∧ u.id ≠ v.id ∧ stepsPassed u = false ∧ Finished u = false)

instance (s : State) (t u : Task) : Decidable (WaitsForCases s t u) := by unfold WaitsForCases; infer_instance

theorem waitsFor_cases {s : State} {t u : Task} (h : WaitsFor s t u) : u ∈ s.tasks ∧ WaitsForCases s t u := by
  refine ⟨h.mem, ?_⟩
  cases h with
  | input _ h1 h2 h3 => exact Or.inl ⟨h1, h2, h3⟩
  | need _ h1 h3 => exact Or.inr (Or.inl ⟨h1, h3⟩)
  | gate h1 h2 _ h4 h3 => exact Or.inr (Or.inr (Or.inl ⟨h1, h2, h4, h3⟩))
  | attester _ h1 h2 _ _ h5 h3 => exact Or.inr (Or.inr (Or.inr (Or.inl ⟨h1, h2, h5, h3⟩)))
  | throughFinished hv h1 h2 _ _ h5 h6 _ h8 h9 h10 h11 =>
    exact Or.inr (Or.inr (Or.inr (Or.inr ⟨_, hv, h1, h2, h5, h6, h8, h9, h10, h11⟩)))

/-- No case holds of a task that neither waits for nothing nor for its agent or a join, whose read is not due, that waits
for no other task (the decidable test `WaitsForCases` false of every task) and that no verifying holds: the form each
refutation of progress reads. The last premise `hV` excludes the case `heldByVerifying` (the task waits for a
verifying while a task of `s` verifies); where it is not given, `decide +kernel` decides it on the concrete state. -/
theorem not_nextMove {reaches : Notice → Prop} {s : State} {t : Task} (hI : ¬ Idle t)
    (hA : ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)) (hJ : ¬ (t.state = TaskRunning ∧ t.wait = WaitJoin))
    (hR : ¬ (Attesting t ∧ ReadDue s t)) (hW : ∀ u ∈ s.tasks, ¬ WaitsForCases s t u)
    (hV : ¬ (t.wait = WaitVerifying ∧ ∃ u ∈ s.tasks, u.state = TaskVerifying) := by decide +kernel) :
    ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hI hi
  | held _ hs hw _ _ _ _ => exact hA ⟨hs, hw⟩
  | report hi _ => exact hI hi
  | read ha hr => exact hR ⟨ha, hr⟩
  | join hs hw => exact hJ ⟨hs, hw⟩
  | waitsOn _ hw _ => exact hW _ (waitsFor_cases hw).1 (waitsFor_cases hw).2
  | notice _ hn _ => cases hn <;> exact hI ‹Idle t›
  | mergeQueued hm => exact hI hm.1
  | needsWait hu _ _ _ _ => exact hI hu.idle
  | startReady _ hu _ => exact hI hu.idle
  | heldByVerifying hw hv => exact hV ⟨hw, hv⟩
  | rerunOwed hr _ => exact hI hr.1
  | rerunReport hr _ => exact hI hr.1
  | rerunHeld _ hr _ _ _ _ _ => exact hI hr.1
  | rerunSettle hr _ => exact hI hr.1
  | replacement hi _ _ => exact hI hi

end Progress
end Workflow
