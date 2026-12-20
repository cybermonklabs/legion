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

`Progressing` is the guarantee. The input's contract (`Contract`), the writes the engine may make between events
(`EngineWrite`) and the contract on a fact's acts and close (`FactActs`, `CloseOK`) are its hypotheses, each with the
Go that keeps it.
-/

namespace Workflow
namespace Progress

/-! ## Open -/

/-- An open task: a task of the state that is not finished (`Finished`, `Fact.lean`). -/
def OpenTask (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false

/-! ## The direct moves (`StartOwed`, `ReadDue`, `Attesting`, `OpenRunAt` are in `Fact.lean`) -/

/-- A step whose report the core may take and leave its task at the step, waiting for an act it tells: a review's round
(M7), an implementation whose pull request is at another head (M7), a merge (M8, or the engine's take). A planning,
retro, testing or plan step's report the core takes always moves its task (`report`, `Step.lean:793-806`; the verdict
is pass or fail by `EventOK`), and an acceptance takes no report (`ACCEPTANCE_IS_SIGN_OFF`). -/
def WaitsAfterReport (t : Task) : Prop :=
  phaseAt t = Reviewing ∨ phaseAt t = Implementing ∨ phaseAt t = Merging

instance (t : Task) : Decidable (WaitsAfterReport t) := by unfold WaitsAfterReport; infer_instance

/-- M3, R17 and R34: the run of the task's step at its place, of the issue's generation, is open, and its report is
owed: the row of its place and role is not completed (`report` writes `completed`, `Step.lean:754`), or the step is one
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

/-- The agent the held start at index `i` waits for, as `agentWaitReady` reads it (`Step.lean:147-150`): the agent its
start runs under now, the stored claim of the task's own open run at that place where the record holds one. -/
def heldIdentity (s : State) (i : Nat) : AgentIdentity :=
  let w := s.agentWaiters.getD i default
  let t := s.tasks.getD (taskIndex s.tasks w.task).1 default
  if (stepAt t w.place).2 then startIdentity s t (stepAt t w.place).1 w.claim
  else { planned := w.agent, claim := w.claimAgent }

/-- The task waits for its agent on the core's held start at index `i` (R6; INFRA-6532 R7's held start row): the start
is the core's own (`episode ≠ 0`, `README.md`, "The input's contracts"), of the issue's generation, and valid
(`invalidAgentWait`, `Step.lean:72-86`). -/
def HeldStart (s : State) (t : Task) (i : Nat) : Prop :=
  i < s.agentWaiters.length ∧ (s.agentWaiters.getD i default).task = t.id ∧
    (s.agentWaiters.getD i default).place = t.«at» ∧ (s.agentWaiters.getD i default).generation = s.generation ∧
    (s.agentWaiters.getD i default).episode ≠ 0 ∧ invalidAgentWait s (s.agentWaiters.getD i default) = ""

instance (s : State) (t : Task) (i : Nat) : Decidable (HeldStart s t i) := by unfold HeldStart; infer_instance

/-- An occupant of the running steps holds the agent the held start at index `i` waits for (`agentRunning`'s branch
over the record's running steps, `Step.lean:44-48`). -/
def OccupantHolds (s : State) (i : Nat) (a : AgentOccupant) : Prop :=
  a ∈ s.runningAgents ∧ a.task ≠ (s.agentWaiters.getD i default).task ∧
    agentsMatch (heldIdentity s i) { planned := a.agent, claim := a.claimAgent } = true

instance (s : State) (i : Nat) (a : AgentOccupant) : Decidable (OccupantHolds s i a) := by
  unfold OccupantHolds; infer_instance

/-- A held start before the one at index `i` holds the same agent (`agentWaitReady`, `Step.lean:152-156`). -/
def EarlierHolds (s : State) (i j : Nat) : Prop :=
  j < i ∧ (s.agentWaiters.getD j default).generation = s.generation ∧
    invalidAgentWait s (s.agentWaiters.getD j default) = "" ∧
    (taskIndex s.tasks (s.agentWaiters.getD j default).task).2 = true ∧
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD j default).task).1 default).state = TaskRunning ∧
    agentsMatch (heldIdentity s i)
      { planned := (s.agentWaiters.getD j default).agent, claim := (s.agentWaiters.getD j default).claimAgent } = true

instance (s : State) (i j : Nat) : Decidable (EarlierHolds s i j) := by unfold EarlierHolds; infer_instance

/-- Something holds the agent the held start at index `i` waits for: an occupant of the running steps, or an earlier
held start of the generation (Go's `agentWaitReady` is false, `Step.lean:151-156`). -/
def Blocked (s : State) (i : Nat) : Prop := (∃ a, OccupantHolds s i a) ∨ ∃ j, EarlierHolds s i j

/-- Every held start of a task that waits for its agent has a blocker (`Blocked`): no held start's agent is free. The
close's `AgentAvailable` leaves this (`agentAvailable_blocked`, `ProgressHeldBlocked.lean`), and the acts after it keep it
(`Close.close_heldBlocked`). -/
def HeldBlocked (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → ∀ i, HeldStart s t i → Blocked s i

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

/-- The project's controller, the recipient of the daemon's controller notices (`record.ControllerNotice`, an outbox
row of kind `controller_notice`; `claim.RoleController`). -/
def Controller : String := "controller"

/-- The kind of the notice the engine writes to the controller when a task is stopped and no agent may start it: the
lost role's stop (`stopLostRole`, `keepLostStop`, `workflow/engine_phase_start.go`; test
`workflow/lost_role_controller_test.go`) and the stop whose cause the record does not establish
(`workflow/unknown_stop_cause.go`). Go's notice also carries a reason text, which the copy's state has no counterpart
for. -/
def NoticeTaskStopped : String := "task-stopped"

/-- A stop the controller can move: the task's role or model is gone (`StopLostRole`), or the record does not
establish why it was stopped (`StopUnknown`, LEGION 2026-12-19). The owner's stop (`StopOwner`) is not one: it stands
until INFRA-3570 p-agents (B). -/
def MovableStop (t : Task) : Prop := t.stopCause = StopLostRole ∨ t.stopCause = StopUnknown

/-- The three causes the loader gives a held task: the owner's stop, the lost role's, and the stop whose cause the
record does not establish. The loader normalizes every other stored cause to `StopUnknown`
(`corerun/workflowcore`'s `TestAStoredInvalidStopCauseLoadsUnknown`), and the column's check limits it, so no held
task the loader gives carries another. With it, `¬ NoOwnerStop` names the owner's stop alone. -/
def HeldCauseKnown (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskHeld →
    t.stopCause = StopOwner ∨ t.stopCause = StopLostRole ∨ t.stopCause = StopUnknown

instance (s : State) : Decidable (HeldCauseKnown s) := by unfold HeldCauseKnown; infer_instance

/-- The role Go's notice of a stop names: the lost step's role for a lost role's stop (`record.ControllerNotice.Role`,
`stopLostRole`), none for a stop of unknown cause (`workflow/unknown_stop_cause.go` writes only `Kind` and
`Reason`). -/
def stoppedRole (t : Task) : String := if t.stopCause = StopLostRole then (stepAt t t.«at»).1.role else ""

/-- The phase Go's notice of a stop names: the phase the task stands at for a lost role's stop
(`record.ControllerNotice.Phase`, `s.standsAt()`), none for a stop of unknown cause. -/
def stoppedPhase (t : Task) : Phase := if t.stopCause = StopLostRole then phaseAt t else ""

/-- The notice the engine writes the controller at a stop it can move, as the copy reads it: the recipient, the kind,
the task, its place, and the role and phase Go names (`stoppedRole`, `stoppedPhase`). Go also writes a reason text,
which the copy's state has no counterpart for (`NoticeOwed.stopped` owes every notice whose other fields are these). -/
def stoppedNotice (t : Task) : Notice :=
  { (default : Notice) with
    to := Controller, kind := NoticeTaskStopped, task := t.id, place := t.«at»,
    role := stoppedRole t, phase := stoppedPhase t }

instance (t : Task) : Decidable (MovableStop t) := by unfold MovableStop; infer_instance

/-- M7: a notice the core, or the engine for it, owes the recipient who can act, by the configuration the task stands
in. Each configuration names its notice by recipient, kind, task and place. -/
inductive NoticeOwed (s : State) (t : Task) : Notice → Prop
  /-- R13 and R42: an accepting step waits for its owner's sign-off (`enter`'s accepting branch, `Step.lean:255-257`;
  `report` refuses the architect's completion as `ACCEPTANCE_IS_SIGN_OFF`, `Step.lean:673-674`). -/
  | acceptance : Idle t → phaseAt t = Accepting →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the implementer completed at a commit its own pull request is not at, and the owner is told
  (`tellPullRequestAtAnotherHead`, `Held.lean:20-25`, from `report`, `Step.lean:796-797`, and `pullRequestEvent`,
  `Step.lean:619-620`). -/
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
  /-- R42 and INFRA-3570's design row 3, "Each step whose role or model is gone fails to start with that reason, and
  the controller is told": the task is held for a lost role or model, or for a cause the record does not establish,
  and the engine tells the controller once for the stop (`stopLostRole` and `keepLostStop`,
  `workflow/engine_phase_start.go`; `workflow/unknown_stop_cause.go`, one notice per `(issue, task, stop_episode)`).
  Go's notice (`record.ControllerNotice` of kind `task-stopped`) names, for a lost role, the step's role and the phase
  the task stands at, and for an unknown cause neither (`stoppedRole`, `stoppedPhase`); it carries a reason text the
  copy's state has no counterpart for: the configuration owes every notice whose recipient, kind, task, place, role
  and phase are these, whatever its words (`why`, `summary`). The controller defines the role or the model again,
  gives the step another role, or inspects the stop; no agent starts the step meanwhile. -/
  | stopped {n : Notice} : t ∈ s.tasks → t.state = TaskHeld → MovableStop t →
      n.to = Controller → n.kind = NoticeTaskStopped → n.task = t.id → n.place = t.«at» →
      n.role = stoppedRole t → n.phase = stoppedPhase t → NoticeOwed s t n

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
  /-- M9 (R7): a task that has not started, whose every need is done: the engine starts it (`startReady`,
  `workflow/tasks.go:96`), after each move of a task past its last step (`runReady`,
  `corerun/workflowcore/carry.go:703-724`), at the gate's opening and at a new plan version. No linger holds the
  start: the lingering tree is gone from the copy and from the engine (R41; LEGION's decision of 2026-12-17 22:45Z). -/
  | startReady {t : Task} : Unstarted t → (∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      NextMove reaches s t

/-- The guarantee: an issue that wants agents (R36: "An issue in backlog wants no agents") has a next move for each of
its open tasks. -/
def Progressing (reaches : Notice → Prop) (s : State) : Prop :=
  s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMove reaches s t

/-! ## The input's contract -/

/-- R14, R29: the plan's needs have no cycle. `plan.Validate` refuses a plan with a cycle of needs
(`packages/daemon/internal/plan/validate.go:329-332`, reason `needsItself`), and `register_plan` stores only plans it
takes. Stated as a rank that every need of a task of the state lowers. -/
def NeedsAcyclic (s : State) : Prop :=
  ∃ rank : String → Nat, ∀ t ∈ s.tasks, ∀ n ∈ t.needs, rank n < rank t.id

/-- At most one task merges, and no task needs one that merges: the issue's merge is the one task no task needs
(`Walk.Merges`, `workflow/pullrequest.go:1082-1084` at daemon-cutover 8ddf85a2; the adapter puts the merge on that
task's line alone, `corerun/workflowcore/line.go`). -/
def OneMerge (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges t = true → merges u = true → t.id = u.id) ∧
    ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, merges u = true → u.id ∉ t.needs

/-- An owed start and an open run of the same task, role and positive entry are of the same place and of the issue's
generation: the run end withdraws the owes of a run it ends by task, role and entry (`endOverRuns`,
`Step.lean:938-939`), so an owe beside an over run of its entry would be withdrawn with it. The record's owes are kept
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
the entry a move raises (`enterReady`, `Step.lean:230`) is above every entry of an open run or an owe. -/
def EntriesBelow (s : State) : Prop :=
  (∀ r ∈ s.openRuns, 0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) ∧
    ∀ o ∈ s.owed, o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role)

/-- An open run and a run of the generation's runs of the same task, role and positive entry are one run: of the same
place, in the issue's generation (entries are raised fresh for each role's start, `enterReady`, `Step.lean:230`, and the
loader reads both from the same run rows, `corerun/workflowcore/load.go:489-533`, `settle_inputs.go:32-93`). -/
def RunsApart (s : State) : Prop :=
  ∀ r ∈ s.openRuns, ∀ u ∈ s.runs, r.task = u.task → r.role = u.role → r.entry = u.entry → 0 < r.entry →
    r.place = u.place ∧ r.generation = s.generation

/-- No held start is a merge's: every wait for an agent stands at a step that is no merge. The core waits for an agent
only where `agentBusy` holds (`enter`, `awaitAgent`), and that read is false at a merge (`agentBusyUnder`,
`Step.lean:168-169`; Go's `agentBusyUnder`, `core/workflow/step.go:464-466` at #10082's head 0d2156a2); the start it keeps names
the phase of that step (`waitAgent`, `Step.lean:112-122`). The loader reads a held start's phase from the step at the
place of a plan row that waits for its agent (`corerun/workflowcore/settle_inputs.go:105-129`), a row only the core's
wait writes, or, for an open start obligation, from the step at the obligation's place where the obligation's role
works it (`openedAs`, `settle_inputs.go:173-201`), a place the core's wait opened. With `HeldStart` it gives that no
task waiting for its agent stands at its merge (`Writes.heldStart_phase`, `ProgressWrites.lean`). -/
def NoMergeWaits (s : State) : Prop := ∀ w ∈ s.agentWaiters, w.start.phase ≠ Merging

instance (s : State) : Decidable (NoMergeWaits s) := by unfold NoMergeWaits; infer_instance

/-- The proof's form of the loader's contract on every state an event reads (README, "The input's contracts"; the
statement reads `ContractL`, `ProgressStated.lean`, which leaves out `OwesApart`): distinct task ids
(`plan.FromBlocks`, `plan_tasks`' key), implementation only at a step place and lines bounded (`Rows.Contract`), the
running steps known (`corerun/workflowcore/load.go:99-107`), effect ids not below 0 (the store's `check (id > 0)`), the
plan's needs acyclic and one merge, and every wait for an agent the core's own (its `Episode` the `await_agent` that
opened it, never 0: the loader skips a row whose mark names no open obligation,
`corerun/workflowcore/settle_inputs.go:99-157`, and `adoptWaits` hands the core every other wait,
`corerun/workflowcore/events.go:126-160`), no held start a merge's (`NoMergeWaits`, kept beside `RunsApart` so the
contract keeps its shape for the proofs that read its parts by position), and every need naming a task of the plan
(`plan.Validate` refuses a `needs` word that names no task, `plan/validate.go:179, 240`). -/
def Contract (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

/-! ## No hold: the stopped task (R42) -/

/-- No task is held. The copy keeps the state `held` (`TaskHeld`) for the owner's stop and the lost role's (LEGION's
decision of 2026-12-18 15:01Z, `Task.stopCause`): the owner's stop (`StopOwner`, `workflow/plan_stop.go:291`), kept
until INFRA-3570 p-agents (B) turns a stopped issue into backlog, and the stop of a lost role or model
(`StopLostRole`, `EngineWrite.stopTask`), kept until p-agents (A); and, by LEGION's ruling of 2026-12-19, for a stop
whose cause the record does not name (`StopUnknown`), which the loader never guesses from the stop's reason text. The
seven obsolete holds are gone from the copy (LEGION's decision of 2026-12-17 22:45Z); each is planted as a fault
against guarantee 5 (`Faults/Hold*.lean`, `NoObsoleteHold.lean`). -/
def NoHolds (s : State) : Prop := ∀ t ∈ s.tasks, t.state ≠ TaskHeld

/-- No stop the controller cannot move stands: every held task was stopped for a lost role or model, or for a cause
the record does not establish, and the controller is told of it (M7, `NoticeOwed.stopped`), which is its next move.
The owner's stop is the one hold this refuses: it has no next move until INFRA-3570 p-agents (B) turns a stopped
issue into backlog (`ProgressHolds.stopped_no_move`; `held_cx`, controls `lostRole_control` and `unknown_control`).
The proof's invariant keeps `NoOwnerStop` (every core event and every write the copy models keeps it); the statement
does not assume it: `fact_keeps_progress_step` (`ProgressFinal.lean`) splits on an owner's stop at the fact's first
state or after a write, a `sorry` naming plan task t-g1-stop (`ProgressHolds.holds_stalls` reaches it). -/
def NoOwnerStop (s : State) : Prop := ∀ t ∈ s.tasks, t.state = TaskHeld → MovableStop t

theorem NoOwnerStop.of_noHolds {s : State} (h : NoHolds s) : NoOwnerStop s :=
  fun t ht hh => absurd hh (h t ht)

instance (s : State) : Decidable (NoOwnerStop s) := by unfold NoOwnerStop; infer_instance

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
      onMainByOwnPullRequest t = true ∧ s.closeHeld = true)) ∨
    t.«at» = 0

/-- What each task carries: a state the core writes, a wait it writes, a running task at a step, a passed task or a wait
for attestation only on a plan that attests (`doneState`, `waitAttestation` is reached through `passAttested` and
`returnAttested` only where `attests` holds), and the history of an idle task (`IdleCarried`) and of a task waiting
for its agent (a held start, M2). A held task carries that it is held and waits for nothing: the stop ends its step's
wait (`record.Postgres.StopTask`); which stop it is `NoOwnerStop` says, not this. -/
def Carried (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone ∨
      t.state = TaskHeld) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation)) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation → s.attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation → implements t = true → merges t = true) ∧
    (Idle t → phaseAt t = Merging → t.pullState = PullRequestMerged →
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i)

instance heldStartExists (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

instance (s : State) (t : Task) : Decidable (IdleCarried s t) := by unfold IdleCarried; infer_instance
instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried; infer_instance

/-- Every task carries what it must, but a running task at a step whose start the fact still owes the core (`P`, task
and place): the engine hands it later in the same fact. A passed task stands at its line's end whether or not its
start is owed (an owed start is a running task's, and a running task passes only at its line's end, `moveOn`). A task
the fact still owes keeps its held start: the classification's row "Hand-off ends the wait" says #10082 reaches no
hand-off of a task waiting for its agent with no held start of the generation, and `Carried` gives that held start
only outside `P`. -/
def Ledger (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    ((t.id, t.«at») ∉ P → Carried s t)

/-- Each occupant of the running steps names a task of the state that runs at a step and waits for nothing, or for a
join the core asked after it ran (`rejoinAttester`, `Attest.lean:805-820`, leaves the occupant). A task that has not
started stands at no step and runs nothing, so it is no occupant. The record's running
steps (`pods.RunningColumn`, `pods/pods.go:385`, read at every load by `corerun/workflowcore/load.go:99-107`) list a
task whose `step_wait` is empty, and the core forgets an occupant where its task waits for its agent or its
attestation, or finishes. M2 reads the occupant's task as the one that holds the agent. The occupants are in strictly
ascending task order, one per task (the column orders by task; `put` and `forgetRunningAgent` find a task's occupant
only in such a list). -/
def Occupants (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task < b.task) ∧
  ∀ a ∈ s.runningAgents,
    ∃ t ∈ s.tasks, t.id = a.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)

/-- The invariant a fact keeps, the proof's: the contract, no forbidden hold, every task's history, and the running
steps. The statement starts from `InvL` (`ProgressStated.lean`), without `NoHolds` and `OwesApart`. -/
def Inv (s : State) : Prop := Contract s ∧ NoOwnerStop s ∧ Ledger [] s ∧ Occupants s

/-! ## The contract on a fact's events

The engine's writes (`EngineWrite`), the acts, the close and the fact (`closeFact`, `factOf`, `runFacts`) are in the
shared module `Fact.lean`. -/

/-- A start the engine hands the core is the start of the step at its place, as the core reads it, where its task runs
there (`Events.AwaitAgent`, `corerun/workflowcore/events.go:180-203`: `agentStart` of the line at that place), and the
engine hands only the start of a step that stands, waiting for nothing (`giveBusyStarts`), or that waits for its agent
(`adoptWaits`, `events.go:120-160`). It hands no merge's start: a merge never waits for an agent (`agentBusyUnder`,
`Step.lean:168-169`), so no busy start and no wait of a merge reaches the core. -/
def StartMatches (s : State) (start : Owe) : Prop :=
  start.phase ≠ Merging ∧
  ∀ t ∈ s.tasks, t.id = start.task → t.«at» = start.place →
    t.state = TaskRunning ∧ (t.wait = "" ∨ t.wait = WaitAgent) ∧
    (stepAt t start.place).2 = true ∧ (stepAt t start.place).1.role = start.role ∧
      (stepAt t start.place).1.phase = start.phase ∧ claimOf s t start.place = start.claim

instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by unfold StartMatches; infer_instance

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

/-- Where the boot's conversion (`convertLegacyMerge`) does not apply to its task and place, each task standing there
carries what it must. -/
def ConvertCarried (s : State) (e : Event) : Prop :=
  convertsLegacyMerge s e.starting = false →
    ∀ t ∈ s.tasks, t.id = e.starting.task → t.«at» = e.starting.place → Carried s t

instance (s : State) (e : Event) : Decidable (ConvertCarried s e) := by unfold ConvertCarried; infer_instance

/-- The contract on each event a fact applies, read in the state it is applied to. A hand-off is its step's start
(`corerun/workflowcore/events.go:180-199`); since LEGION's rule of 2026-12-18 08:34Z its free branch ends the task's wait
(`HandOffEndsWait`), so no exclusion of a stale hand-off remains here. The run of an owed task is open from the
transaction that applied its owe (`EngineWrite.startRun`; `corerun/workflowcore/carry.go:166-202`), before its delivery
(`daemon/outbox.go:5026-5038`, a later transaction) and before any report of its worker; so a delivery finds the run of
each task owed to it open, and a report of a role finds the run of each task owed to that role open, except row 3's wait
(`RefusedStart`): a report of the lost role from another task of the issue, or from an agent that outlived the
deployment's change, reaches the core while that owe has no run (traced at 0d2156a2: `api/handoff_position.go:290-338`
needs no open run). The completion route takes a tester's report, and a plan role's, only with the verdict pass or
fail (`api/handoff.go:350-363`: `TESTER_VERDICT_REQUIRED`, `STEP_VERDICT_REQUIRED`). The boot's conversion of a task
left held for its children at its merge (`EventConvertLegacyMerge`) names a task and place where the conversion
applies (`convertsLegacyMerge`, right after the engine's `releaseLegacyMerge` of that row in the boot's transaction),
or where every task standing there carries what it must (a later boot's repeat of it, on the tasks the load read): the
fact owes no start to a task the conversion leaves as it was (`ConvertCarried`). -/
def EventOK (s : State) (e : Event) : Prop :=
  (e.kind = EventAwaitAgent → StartMatches s e.agentStart) ∧
  (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → ∀ o ∈ s.owed, o.role = e.report.role →
    (∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∨ RefusedStart s o) ∧
  (e.kind = EventReport → (e.report.role = Tester ∨ isLegionRole e.report.role = false) →
    e.report.verdict = VerdictPass ∨ e.report.verdict = VerdictFail) ∧
  (e.kind = EventPullRequest → e.pullRequest.own = true →
    e.pullRequest.pullRequest.state = s.pullRequest.state ∧
      e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) ∧
  (e.kind = EventConvertLegacyMerge → ConvertCarried s e)

set_option synthInstance.maxSize 256 in
instance (s : State) (e : Event) : Decidable (EventOK s e) := by unfold EventOK; infer_instance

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
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoOwnerStop s' ∧ Occupants s' ∧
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
stop of a lost role (`CloseAct.stop`) a held task stands (no `NoHolds`), which the contract on acts refuses and the
statement splits on (`ProgressFinal.lean`). At the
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
def InvAt (P : List (String × Int64)) (s : State) : Prop := Contract s ∧ NoOwnerStop s ∧ Ledger P s ∧ Occupants s

/-- An event of the kind `kind` keeps the invariant within a fact, wherever its contract holds. -/
def EventKeeps (stepFn : State → Event → State × List Effect) (kind : EventKind) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), e.kind = kind → InvAt P s → EventOK s e →
    IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- Each write of the engine keeps the invariant within a fact: the starts it leaves owed are added, the starts it gives
leave the list. -/
def WriteKeeps : Prop :=
  ∀ (s s' : State) (P Q R : List (String × Int64)), InvAt P s → EngineWrite s s' Q R → Contract s' → NoOwnerStop s' →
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

/-- No case holds of a task that neither waits for nothing nor for its agent or a join, that is not held for a stop
the controller can move, whose read is not due and that waits for no other task (the decidable test `WaitsForCases`
false of every task): the form each refutation of progress reads. -/
theorem not_nextMove {reaches : Notice → Prop} {s : State} {t : Task} (hI : ¬ Idle t)
    (hA : ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)) (hJ : ¬ (t.state = TaskRunning ∧ t.wait = WaitJoin))
    (hS : ¬ (t.state = TaskHeld ∧ MovableStop t))
    (hR : ¬ (Attesting t ∧ ReadDue s t)) (hW : ∀ u ∈ s.tasks, ¬ WaitsForCases s t u) : ¬ NextMove reaches s t := by
  intro h
  cases h with
  | owed hi _ => exact hI hi
  | held _ hs hw _ _ _ _ => exact hA ⟨hs, hw⟩
  | report hi _ => exact hI hi
  | read ha hr => exact hR ⟨ha, hr⟩
  | join hs hw => exact hJ ⟨hs, hw⟩
  | waitsOn _ hw _ => exact hW _ (waitsFor_cases hw).1 (waitsFor_cases hw).2
  | notice _ hn _ =>
    cases hn with
    | stopped _ hh hm _ _ _ _ _ _ => exact hS ⟨hh, hm⟩
    | _ => exact hI ‹Idle t›
  | mergeQueued hm => exact hI hm.1
  | needsWait hu _ _ _ _ => exact hI hu.idle
  | startReady hu _ => exact hI hu.idle

end Progress
end Workflow
