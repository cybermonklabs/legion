import Cores.Workflow.Step
import Cores.Workflow.Rows.Inputs

/-!
# Progress: after every fact, every open task of an issue that wants agents has a next move

INFRA-6532, shape A as LEGION agreed it on 2026-12-17 at 22:45Z (dispatch://INFRA-3570/comment/09acc0d3-4179-4a5c-b1ec-ff50373308a7,
the operator's frame of 22:17Z: "the model makes guarantees about the correctness of the system, and not just that it
happens to match the code"), with M8 as LEGION decided it at 23:07Z.

A **fact** is what the engine applies to one issue in one transaction: its writes to the record, which the next event's
load reads (`Writes`), then its core events (`runEvents`), then the settle the runner closes each fact of the issue with,
`Settle` and then `AgentAvailable` at the issue's generation (`closeFact`: `workflow/run_end.go:121-165` calls
`corerun/workflowcore/events.go:68-87` at daemon-cutover 8ddf85a2).

A task is **open** when the core has not finished it: it is not verifying or done, and its own pull request did not
merge to main after its steps passed (`Finished`, which is the copy's `inputDone`: R7, R12, R24).

A **next move** (`NextMove`) is an act someone owes the task, which the spec names, and which moves it (the release
lemmas, `ProgressRelease.lean`):

- M1 `owed`: Legion owes the start of its step (R7; INFRA-6532 R7's `step` row): the delivery.
- M2 `held`: the start is held because its agent does another step (R6; the held start row of R7,
  dispatch://INFRA-6532/ask/bbf64aa1-900e-47bb-9c09-b7d4782148d2), and each task that holds that agent can move itself.
- M3 `report`: the run of its step is open and its report is owed (R17, R34, R42's silence sweep).
- M4 `read`: the read of its own head is due (R24).
- M5 `join`: its join is asked (R8, R24).
- M6 `waitsOn`: it waits for another open task's milestone (R7, R24), and that task can move. `NextMove` is inductive,
  so a chain of waits is finite: a cycle has no next move (R29: "complete event waits have no cycle").
- M7 `notice`: a notice is owed to someone who can act (R13, R42), under the hypothesis `reaches` that the notice reaches
  them, which the notice core proves (t-notices).
- M8 `mergeQueued`: its merge waits in GitHub's merge queue (R13: "It waits for what GitHub waits for"; R40 and R42 put
  a queue entry still for 180 minutes on the controller's list). LEGION, 2026-12-17 23:07Z.

`Progressing` is the guarantee. The input's contract (`Contract`), the writes the engine may make between events
(`Writes`) and the hand-offs a fact owes (`FactEvents`) are its hypotheses, each with the Go that keeps it.
-/

namespace Workflow
namespace Progress

/-! ## Finished, open -/

/-- R7, R12, R24: the core has finished the task: it is verifying or done, or its steps passed and its own pull request
merged to main, so it stands as on main and holds no task (`inputDone`, `Attest.lean:551-552`). -/
def Finished (t : Task) : Bool := inputDone t

/-- An open task: a task of the state that is not finished. -/
def OpenTask (s : State) (t : Task) : Prop := t ∈ s.tasks ∧ Finished t = false

/-- A running task that waits for nothing. -/
def Idle (t : Task) : Prop := t.state = TaskRunning ∧ t.wait = ""

instance (t : Task) : Decidable (Idle t) := by unfold Idle; infer_instance

/-- The phase of the step a task stands at. -/
def phaseAt (t : Task) : Phase := (stepAt t t.«at»).1.phase

/-! ## The direct moves -/

/-- M1, R7 and INFRA-6532 R7's `step` row: the core owes the start of the task's step at its place (`owe`,
`Stepping.lean:343-350`); the owe stays in `owed` until its delivery, the report of its run, or its withdrawal. -/
def StartOwed (s : State) (t : Task) : Prop := ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at»

instance (s : State) (t : Task) : Decidable (StartOwed s t) := by unfold StartOwed; infer_instance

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

/-- M4, R24: the read of the task's own head is due and the core asks it (`queueAttestationRead`,
`Attest.lean:673-681`): its needs are done, no read of its own current head stands, and a run of the current generation
stands at its place, whose entry the read names. -/
def ReadDue (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ ownHeadCovered t = false ∧ (latestRunAt s.runs t.id t.«at»).2 = true

instance (s : State) (t : Task) : Decidable (ReadDue s t) := by unfold ReadDue; infer_instance

/-- The task passed, or waits for its attestation: the two states whose release the settle of the attestations reads. -/
def Attesting (t : Task) : Prop :=
  t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation

instance (t : Task) : Decidable (Attesting t) := by unfold Attesting; infer_instance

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

/-! ## M7 and M8 -/

/-- M7: a notice the core, or the engine for it, owes the recipient who can act, by the configuration the task stands
in. Each configuration names its notice by recipient, kind, task and place. -/
inductive NoticeOwed (s : State) (t : Task) : Notice → Prop
  /-- R13 and R42: an accepting step waits for its owner's sign-off (`enter`'s accepting branch, `Step.lean:267-269`;
  `report` refuses the architect's completion as `ACCEPTANCE_IS_SIGN_OFF`, `Step.lean:540-541`). -/
  | acceptance : Idle t → phaseAt t = Accepting →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the implementer completed at a commit its own pull request is not at, and the owner is told
  (`tellPullRequestAtAnotherHead`, `Held.lean:20-25`, from `report`, `Step.lean:659-660`, and `pullRequestEvent`,
  `Step.lean:506-507`). -/
  | pullRequestElsewhere : Idle t → phaseAt t = Implementing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at» }
  /-- R24: the task stands at its merge and its pull request merged into another issue's branch, which is no merge of
  its work; the engine tells the architect (`workflow/pullrequest.go:1062-1064` at daemon-cutover 8ddf85a2). -/
  | mergedIntoIssueBase : Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13: the task stands at its merge, its own pull request merged to main, and the issue's close is held by the
  other pull requests of its set: the core tells the engine to tell the holds (`tell_close_holds`, `Step.lean:252-255`),
  which tells their owners and takes the merge once nothing holds it (`workflow/pullrequest.go:1520-1531`
  `setHolds`, `tellHolds`). -/
  | closeHeld : Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = false → s.closeHeld = true →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at» }
  /-- R13, R34: the reviewer's completion left the round at the reviewing step: the owner is told the round is stuck
  (`settleRound`, `Step.lean:423-448`). -/
  | reviewRound : Idle t → phaseAt t = Reviewing → ReportTaken s t →
      NoticeOwed s t { (default : Notice) with to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at» }

/-- M8 (LEGION, 2026-12-17 23:07Z): the task stands at its merge and its own pull request is open, so its merge waits
for GitHub's merge queue (R13); a queue entry still for 180 minutes is on the controller's list (R40, R42). -/
def MergeQueued (s : State) (t : Task) : Prop :=
  Idle t ∧ phaseAt t = Merging ∧ s.pullRequest.state = PullRequestOpen

instance (s : State) (t : Task) : Decidable (MergeQueued s t) := by unfold MergeQueued; infer_instance

/-- A task the record holds waiting for its needs (`record.TaskWaiting`): the loader reads it as running at place 0,
where no step stands (`corerun/workflowcore/line.go:191-224`, `place` 78-90 at daemon-cutover 8ddf85a2), waiting for
nothing. The core does not start it; the engine does (`startReady`, M9). -/
def Unstarted (t : Task) : Prop := t.state = TaskRunning ∧ t.wait = "" ∧ t.«at» = 0

instance (t : Task) : Decidable (Unstarted t) := by unfold Unstarted; infer_instance

theorem Unstarted.idle {t : Task} (h : Unstarted t) : Idle t := ⟨h.1, h.2.1⟩

/-- R7, "Legion starts a task when each task that it needs passed its last step": the need is done as the engine
reads it (`needsDone`, `workflow/tasks.go:16-24`): its record state is done (the core's done, or verifying, `line.go:
211-216`), or it passed where the plan attests. -/
def NeedDone (s : State) (u : Task) : Prop :=
  u.state = TaskDone ∨ u.state = TaskVerifying ∨ (s.attests = true ∧ u.state = TaskPassed)

instance (s : State) (u : Task) : Decidable (NeedDone s u) := by unfold NeedDone; infer_instance

/-! ## The next move -/

/-- The next move of a task (M1-M9). `reaches n` is the hypothesis that the notice `n` reaches its recipient. -/
inductive NextMove (reaches : Notice → Prop) (s : State) : Task → Prop
  /-- M1 -/
  | owed {t : Task} : Idle t → StartOwed s t → NextMove reaches s t
  /-- M2: each task that holds the held start's agent can move. -/
  | held {t : Task} (i : Nat) : t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i →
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
  `workflow/tasks.go:96`), after each move of a task past its last step (`runReady`, `corerun/workflowcore/carry.go:
  703-724`), at the gate's opening and at a new plan version. -/
  | startReady {t : Task} : Unstarted t → (∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      NextMove reaches s t

/-- The guarantee: an issue that wants agents (R36: "An issue in backlog wants no agents") has a next move for each of
its open tasks. -/
def Progressing (reaches : Notice → Prop) (s : State) : Prop :=
  s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMove reaches s t

/-! ## The fact -/

/-- The state the core's events leave, in order. -/
def runEvents (stepFn : State → Event → State × List Effect) (s : State) (es : List Event) : State :=
  es.foldl (fun x e => (stepFn x e).1) s

/-- The settle the runner closes each fact of an issue with (`corerun/workflowcore/events.go:68-87`): the core's
`Settle`, then the hand-on of each agent the fact freed, `AgentAvailable` at the issue's generation. -/
def closeFact (stepFn : State → Event → State × List Effect) (s : State) («at» : Core.Time) : State :=
  let s1 := (stepFn s (NewSettle «at»)).1
  (stepFn s1 (NewAgentAvailable «at» s1.generation)).1

/-- One fact over the state its writes left: its events, then the settle that closes it. -/
def fact (stepFn : State → Event → State × List Effect) (s : State) (es : List Event) («at» : Core.Time) : State :=
  closeFact stepFn (runEvents stepFn s es) «at»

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
`Step.lean:808-809`), so an owe beside an over run of its entry would be withdrawn with it. The record's owes are kept
by the obligation table, whose subject holds no generation (`corerun/workflowcore/owed.go:24-60`), and a re-admission
keeps the old generation's owes and open runs (`admit/admit.go:2234-2420`): such a state is outside this contract, and
`ProgressEvents.lean` shows the start it withdraws. -/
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

/-- The loader's contract on every state an event reads (README, "The input's contracts"): distinct task ids
(`plan.FromBlocks`, `plan_tasks`' key), implementation only at a step place and lines bounded (`Rows.Contract`), the
running steps known (`corerun/workflowcore/load.go:99-107`), effect ids not below 0 (the store's `check (id > 0)`), the
plan's needs acyclic and one merge, and every wait for an agent the core's own (its `Episode` the `await_agent` that
opened it, never 0: the loader skips a row whose mark names no open obligation,
`corerun/workflowcore/settle_inputs.go:99-157`, and `adoptWaits` hands the core every other wait,
`corerun/workflowcore/events.go:126-160`), and every need naming a task of the plan (`plan.Validate` refuses a `needs`
word that names no task, `plan/validate.go:179, 240`). -/
def Contract (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ RunsApart s ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

/-! ## The exclusion: the holds R29, R41 and R42 forbid (#10082) -/

/-- No hold the spec forbids stands, and none can start: the tree does not linger (R41), no issue beneath, resting root
or open Dispatch child holds a retro or a start (R5, R29, R37), and no task or held start is held: `held` (R42),
`held_for_children` and `awaiting_children` (R29), an agent held by children (R29). The copy still has each of these
holds. `ProgressHolds.lean` gives, for the linger, each retro hold (beneath, resting root, open child) and
`awaiting_children`, a state and a fact that leave an open task with no next move, each with its control. The task
states `held`, `held_for_children` and `awaiting_children` are already outside `Ledger []` (`ledger_unheld`), and no
write makes them. An agent held by children leaves its held start unreleased, but M2 still reads it as a move (nothing
holds the agent), so progress does not refute it: the no-obsolete-hold invariant would. A held start held by children
is reached only through a hand-off `HandOffNotStale` already excludes. HoldsRemoval removes these holds from the copy;
this exclusion then goes. -/
def NoHolds (s : State) : Prop :=
  s.lingers = false ∧ s.beneath = [] ∧ s.resting = [] ∧ s.openChildren = [] ∧
    (∀ t ∈ s.tasks, t.state ≠ TaskHeld ∧ t.state ≠ TaskHeldForChildren ∧ t.state ≠ TaskAwaitingChildren ∧
      t.agentHeldByChildren = false) ∧
    (∀ w ∈ s.agentWaiters, w.childrenHeld = false)

/-! ## What a task carries from one fact to the next -/

/-- The open run of a task's step at its place in the issue's generation: its report owed (M3) or taken (read by M7
and M8). -/
def OpenRunAt (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation

instance (s : State) (t : Task) : Decidable (OpenRunAt s t) := by unfold OpenRunAt; infer_instance

/-- What a running task that waits for nothing carries between facts, which the next fact's settle cannot recompute:
its owed start (M1), the open run of its step (M3, or the report taken that M7 and M8 read), its acceptance, its
merge into another issue's branch (M7), or that it has not started (place 0: M6's wait on its needs, or the engine's
start of it, M9). -/
def IdleCarried (s : State) (t : Task) : Prop :=
  StartOwed s t ∨ OpenRunAt s t ∨ phaseAt t = Accepting ∨
    (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true) ∨
    t.«at» = 0

/-- What each task carries: a state the core writes, a wait it writes, a running task at a step, a passed task or a wait
for attestation only on a plan that attests (`doneState`, `waitAttestation` is reached through `passAttested` and
`returnAttested` only where `attests` holds), and the history of an idle task (`IdleCarried`) and of a task waiting
for its agent (a held start, M2). -/
def Carried (s : State) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation)) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation → s.attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation → implements t = true → merges t = true) ∧
    (Idle t → phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i)

/-- Every task carries what it must, but a running task at a step whose start the fact still owes the core (`P`, task
and place): the engine hands it later in the same fact. A passed task stands at its line's end whether or not its
start is owed (an owed start is a running task's, and a running task passes only at its line's end, `moveOn`). -/
def Ledger (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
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
  ∀ a ∈ s.runningAgents, a.childrenHeld = false →
    ∃ t ∈ s.tasks, t.id = a.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∨ t.state = TaskRunning ∧ t.wait = WaitJoin)

/-- The invariant a fact keeps: the contract, no forbidden hold, every task's history, and the running steps. -/
def Inv (s : State) : Prop := Contract s ∧ NoHolds s ∧ Ledger [] s ∧ Occupants s

/-! ## The engine's writes between events -/

/-- The run `r` is over for the engine to end: it is of another generation, or no task of its id stands idle at its
place, or that task is owed a new start there (the core ended the step it ran: `end_step`, and the step runs again). -/
def RunOver (s : State) (r : OpenRun) : Prop :=
  r.generation ≠ s.generation ∨ ∀ t ∈ s.tasks, t.id = r.task → Idle t → t.«at» = r.place → StartOwed s t

/-- GitHub's state, as the engine writes it into the record: the own pull request, the linked ones, the review
decisions of the rows and each task's own pull request. A pull request that merged stays merged, and where it merged
(into main or into another issue's branch) stays. Every other field of a row and a task is unchanged. -/
def GitHubWrite (s : State) (pr : PullRequest) (rows : List Row) (tasks : List Task) : Prop :=
  (s.pullRequest.state = PullRequestMerged →
    pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) ∧
  rows.length = s.rows.length ∧
    (∀ k, k < rows.length → rows.getD k default = { s.rows.getD k default with decision := (rows.getD k default).decision }) ∧
  tasks.length = s.tasks.length ∧
    (∀ k, k < tasks.length →
      let t := s.tasks.getD k default
      let t' := tasks.getD k default
      t' = { t with pullState := t'.pullState, pullHead := t'.pullHead, pullMergeForward := t'.pullMergeForward,
                    pullMergedIntoIssueBase := t'.pullMergedIntoIssueBase } ∧
      (t.pullState = PullRequestMerged →
        t'.pullState = PullRequestMerged ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase))

/-- The record's running steps (`pods.RunningColumn`, read by `corerun/workflowcore/load.go:99-107`): one occupant per
task, in task order, each of a task that runs at a step and waits for nothing. -/
def SnapshotOf (s : State) (ra : List AgentOccupant) : Prop :=
  ra.Pairwise (fun a b => a.task < b.task) ∧
    ∀ a ∈ ra, ∃ t ∈ s.tasks, t.id = a.task ∧ Idle t ∧ (stepAt t t.«at»).2 = true

/-- The starts a write leaves the fact to hand the core: each task of `s` that runs at a step and waits for nothing or
for its agent (R36: "Returning the issue to `todo` restores the same work"; a re-admission carries the plan). -/
def handOffs (s : State) : List (String × Int64) :=
  (s.tasks.filter fun t => t.state == TaskRunning && (stepAt t t.«at»).2 && (t.wait == "" || t.wait == WaitAgent)).map
    fun t => (t.id, t.«at»)

/-- The merges a GitHub write leaves the fact to take: where the issue's own pull request newly merged to main (not
into another issue's branch), each task that runs at its merge waiting for nothing, at that place. -/
def mergeTakes (s : State) (pr : PullRequest) : List (String × Int64) :=
  if s.pullRequest.state ≠ PullRequestMerged ∧ pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = false then
    (s.tasks.filter fun t => t.state == TaskRunning && t.wait == "" && phaseAt t == Merging).map fun t => (t.id, t.«at»)
  else []

/-- A re-admission into a new generation (`record/plan.go:1536-1600` `CarryPlan` with `carried`): the tasks are carried
with their ids, lines, places, states and waits (`record/plan.go:1557-1571`), the runs of the old generation are not the
new one's (`State.runs` holds the current generation's runs alone, `UnreadRules.lean:13-16`), and every other field is
the old state's. -/
def Readmitted (s s' : State) : Prop :=
  s'.generation ≠ s.generation ∧ s'.runs = [] ∧ s'.tasks.length = s.tasks.length ∧
    (∀ k, k < s.tasks.length →
      let t := s.tasks.getD k default
      let t' := s'.tasks.getD k default
      t' = { t with pullState := t'.pullState, pullHead := t'.pullHead, pullMergeForward := t'.pullMergeForward,
                    pullMergedIntoIssueBase := t'.pullMergedIntoIssueBase }) ∧
    s' = { s with generation := s'.generation, runs := [], tasks := s'.tasks }

/-- `s` with its task at index `i` written as `t`. -/
def withTask (s : State) (i : Nat) (t : Task) : State := { s with tasks := s.tasks.set i t }

/-- One write of the engine between two core events of an issue. Go loads the State from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:40`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`: rows, tasks, evidence, marks, receipts, linked decisions, `MergerOwed`, `MovedAt`;
not `runs`, `openRuns`, `owed`, `agentWaiters`, `runningAgents`), so the next event reads the state the core left with
these writes. Citations are at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`), read for this statement in
`local-notes/go-writes.md`. The first list is the starts the write leaves the fact to give the core (task and place);
the second the starts it gives. -/
inductive EngineWrite : State → State → List (String × Int64) → List (String × Int64) → Prop
  /-- The answer of a read the core asked (`read_attestations`): the task's joined inputs, with any content. The outbox
  reads GitHub and the engine writes `head:<task>` into the joined inputs (`daemon/outbox_task_attestations.go:24-136`,
  `workflow/attestation.go:486-545` `attestationJoined`); the issue write makes the fact settle. The core asks the read
  only where it is due (`queueAttestationRead`, `Attest.lean:673-681`), so the answer is of a task whose read is due.
  Known limit: a read asked while due and answered after a need of the task was returned is outside this write. -/
  | readAnswer (s : State) (i : Nat) (inputs : List Input) : i < s.tasks.length →
      Attesting (s.tasks.getD i default) → ReadDue s (s.tasks.getD i default) →
      EngineWrite s (withTask s i { (s.tasks.getD i default) with joinedInputs := inputs }) [] []
  /-- The answer of a join the core asked (`join`): the task's joined head and inputs, its wait for the join ended, and
  its start given in the same fact (`workflow/task_copy.go:65-140` `taskJoined`: `SetJoinedHeads`, `SetJoinResult`,
  `SetStepWait(none)`, then `startWaited`). -/
  | joinAnswer (s : State) (i : Nat) (head : String) (inputs : List Input) :
      (s.tasks.getD i default).wait = WaitJoin →
      EngineWrite s
        (withTask s i { (s.tasks.getD i default) with wait := "", joinedHead := head, joinedInputs := inputs })
        [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] []
  /-- The engine's start of a task's step opens its run in the issue's generation (`record.StartRun`,
  `workflow/steps.go:369`, `record/step_starts.go:561-571`): in the transaction that applies the core's `owe_task`
  (`corerun/workflowcore/carry.go:166-202`), after a `SettleStart` (`workflow/steps.go:344-369`), and at a join's start
  (`taskJoined`'s `startWaited`). It gives the start of that task and place, where the task stands at that place
  running at that step, waiting for nothing (the engine starts the step its task stands at, `workflow/steps.go:319-369`
  `standingStep`). -/
  | startRun (s : State) (r : OpenRun) : r.generation = s.generation →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
            s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)) →
      EngineWrite s { s with openRuns := s.openRuns ++ [r] } [] [(r.task, r.place)]
  /-- The end of a run that is over (`RunOver`): the engine ends a run only when the core's `end_step` names it or the
  run is of another generation (`record.EndRun`, called by `workflow/steps.go:432-460` from
  `corerun/workflowcore/carry.go:446-470` and `workflow/run_end.go:425-475`; a task stop, `run_end.go:540-560`, ends the
  run of a held task, which `NoHolds` excludes). -/
  | runEnd (s : State) (r : OpenRun) : r ∈ s.openRuns → RunOver s r →
      EngineWrite s { s with openRuns := s.openRuns.erase r } [] []
  /-- GitHub's state (`GitHubWrite`): the engine's `putPullRequest` (`workflow/pullrequest.go:60-83`,
  `record/store_pull_request_writes.go:19-140`) and the review decisions (`workflow/review.go:1090-1210`). No handler
  turns a merged pull request back (`workflow/pullrequest.go:406, 568, 994, 1651, 1751`). Where the own pull request
  merges to main, the merged handler takes the merge of the task standing at its merge in the same fact
  (`workflow/pullrequest.go:986-1131`: `putPullRequest`, then `closeMerged`, `takeMerge`, `transition`), so that task
  is left owed to the fact (`mergeTakes`), which the engine's move (`engineMove`) gives. -/
  | gitHub (s : State) (pr : PullRequest) (linked : List PullRequest) (rows : List Row) (tasks : List Task) :
      GitHubWrite s pr rows tasks → EngineWrite s { s with pullRequest := pr, linked, rows, tasks } (mergeTakes s pr) []
  /-- The record's running steps, read again at each load (`SnapshotOf`; `corerun/workflowcore/load.go:99-107`,
  `record/store.go:632-638`, `pods/pods.go:385-387`). -/
  | snapshot (s : State) (ra : List AgentOccupant) : SnapshotOf s ra →
      EngineWrite s { s with runningAgents := ra } [] []
  /-- A re-admission into a new generation (`admit/admit.go:2234-2420` `readmit`, `record/plan.go:1536-1600`
  `CarryPlan`), which leaves the fact to give the core each carried running task's start (LEGION 2026-12-17 22:45Z,
  item (b)). -/
  | readmit (s s' : State) : Readmitted s s' → EngineWrite s s' (handOffs s') []
  /-- The engine's own move of a task: to finished (the take of a merge into verifying, `workflow/pullrequest.go:1498-1535`
  `closeMerged`/`takeMerge`), which gives the start the merge left owed at its place (`mergeTakes`), or to a step where
  it runs, its start given in the same fact (the sign-off of an acceptance, `workflow/engine_acceptance.go:285-321`). Its
  id and line stay, and the move ends its step wait (`record.MoveTask`, `endsStepWait`, `record/plan.go:1655-1689`); it
  moves a task the plan holds (`record/plan.go:1693-1694`). -/
  | engineMove (s : State) (i : Nat) (t : Task) : i < s.tasks.length →
      t.id = (s.tasks.getD i default).id → t.line = (s.tasks.getD i default).line →
      (isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true) →
      EngineWrite s (withTask s i t) (if Finished t = true then [] else [(t.id, t.«at»)])
        (if Finished t = true then [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] else [])
  /-- The issue leaves the workflow, or comes back to it (R36, `corerun/workflowcore/load.go:84` `record.InWorkflow`):
  coming back leaves the fact to give the core each running task's start. -/
  | wanted (s : State) (out : Bool) : EngineWrite s { s with outOfWorkflow := out } (handOffs s) []

/-! ## The fact -/

/-- What a fact does to an issue's state, in order: a core event, or a write of the engine. -/
inductive Act
  | event (e : Event)
  | write (s : State)

/-- The state an act leaves. -/
def applyAct (stepFn : State → Event → State × List Effect) (s : State) : Act → State
  | .event e => (stepFn s e).1
  | .write s' => s'

/-- The state a fact's acts leave, before its close. -/
def runActs (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) : State :=
  acts.foldl (applyAct stepFn) s

/-- One fact: its acts, then the settle that closes it. -/
def factOf (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) («at» : Core.Time) : State :=
  closeFact stepFn (runActs stepFn s acts) «at»

/-- The starts a fact still owes the core after the event `e`: a hand-off (`AwaitAgent`) gives the start of its task and
place; a `SettleStart` ends the run of its place before the start it precedes in the same fact, which the engine's
`StartRun` gives (`workflow/steps.go:344-369`, `corerun/workflowcore/events.go:89-116`). -/
def pendAfter (P : List (String × Int64)) (e : Event) : List (String × Int64) :=
  if e.kind = EventAwaitAgent then P.filter fun p => !(p.1 == e.agentStart.task && p.2 == e.agentStart.place)
  else if e.kind = EventSettleStart then P ++ [(e.starting.task, e.starting.place)]
  else P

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

/-- **Exclusion (a finding of this proof)**: the engine hands the core no start of a task that waits for its agent with no
held start of the generation. `adoptWaits` (`corerun/workflowcore/events.go:120-160`) hands exactly such a start (a
wait a re-admission carried, or one an earlier release wrote), and the copy's `awaitAgent` then owes it through its free
branch while the task still waits for its agent (`Step.lean:753-757`): `ProgressEvents.lean` gives the state. Until the
copy clears the wait there, the theorem covers facts without such a hand-off. -/
def HandOffNotStale (s : State) (e : Event) : Prop :=
  e.kind = EventAwaitAgent → ∀ t ∈ s.tasks, t.id = e.agentStart.task → t.«at» = e.agentStart.place →
    t.wait = WaitAgent → ∃ i, HeldStart s t i

/-- The contract on each event a fact applies, read in the state it is applied to. A hand-off is its step's start
(`corerun/workflowcore/events.go:180-199`). The run of an owed task is open from the transaction that applied its owe
(`EngineWrite.startRun`; `corerun/workflowcore/carry.go:166-202`), before its delivery (`daemon/outbox.go:5026-5038`,
a later transaction) and before any report of its worker; so a delivery, and a report of a role, find the run of each
task owed to it open. The completion route takes a tester's report, and a plan role's, only with the verdict pass or
fail (`api/handoff.go:350-363`: `TESTER_VERDICT_REQUIRED`, `STEP_VERDICT_REQUIRED`). -/
def EventOK (s : State) (e : Event) : Prop :=
  (e.kind = EventAwaitAgent → StartMatches s e.agentStart) ∧ HandOffNotStale s e ∧
  (e.kind = EventDelivered → ∀ o ∈ s.owed, o.effect = e.effect →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → ∀ o ∈ s.owed, o.role = e.report.role →
    ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation) ∧
  (e.kind = EventReport → (e.report.role = Tester ∨ isLegionRole e.report.role = false) →
    e.report.verdict = VerdictPass ∨ e.report.verdict = VerdictFail) ∧
  (e.kind = EventPullRequest → e.pullRequest.own = true →
    e.pullRequest.pullRequest.state = s.pullRequest.state ∧
      e.pullRequest.pullRequest.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase)

/-- Every effect a step mints has an id above 0: the store's `check (id > 0)` on the effects the runner keeps. -/
def IdsPositive (effects : List Effect) : Prop := ∀ f ∈ effects, 0 < f.id

/-- The contract on a fact's acts, from the state `s` with the starts `P` still owed: each event meets `EventOK` and
mints ids above 0; each write is one of `Write`'s, after which the state meets the loader's contract and no hold stands;
at the end every start owed was handed, and the close mints ids above 0. -/
def FactActs (stepFn : State → Event → State × List Effect) («at» : Core.Time) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ IdsPositive (stepFn s (NewSettle «at»)).2 ∧
      IdsPositive (stepFn (stepFn s (NewSettle «at»)).1
        (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2
  | s, P, .event e :: acts => EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      FactActs stepFn «at» (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts =>
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧ Occupants s' ∧
      FactActs stepFn «at» s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- **Progress over a fact** for a step function: from a state that keeps the invariant, every fact whose acts meet the
contract leaves the invariant and, where each notice the state then owes reaches its recipient, a next move for every
open task of an issue that wants agents. -/
def FactKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time),
    Inv s → FactActs stepFn «at» s [] acts →
    (∀ t n, NoticeOwed (factOf stepFn s acts «at») t n → reaches n) →
    Inv (factOf stepFn s acts «at») ∧ Progressing reaches (factOf stepFn s acts «at»)

/-- A run of facts, each its acts and the time of its close. -/
def runFacts (stepFn : State → Event → State × List Effect) (s : State) : List (List Act × Core.Time) → State
  | [] => s
  | (acts, «at») :: facts => runFacts stepFn (factOf stepFn s acts «at») facts

/-- Every fact of a run meets the contract on its acts, from the state the facts before it left. -/
def FactsOK (stepFn : State → Event → State × List Effect) : State → List (List Act × Core.Time) → Prop
  | _, [] => True
  | s, (acts, «at») :: facts => FactActs stepFn «at» s [] acts ∧ FactsOK stepFn (factOf stepFn s acts «at») facts

/-- **Progress over a run**: at every state a run of facts reaches from one that keeps the invariant, every open task of
an issue that wants agents has a next move, where each notice owed there reaches its recipient. -/
def RunKeepsProgress (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (facts : List (List Act × Core.Time)), Inv s → FactsOK stepFn s facts →
    ∀ k, 0 < k → k ≤ facts.length →
      (∀ t n, NoticeOwed (runFacts stepFn s (facts.take k)) t n → reaches n) →
      Progressing reaches (runFacts stepFn s (facts.take k))

/-! ## The parts of the proof

The proof of `FactKeepsProgress step` (`ProgressWhole.lean`) puts three parts together: each core event keeps the
invariant with the starts still owed (`EventKeeps`), each write does (`WriteKeeps`), and the close of a fact leaves the
invariant and a next move for each open task (`CloseKeeps`). -/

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

/-- The close of a fact keeps the invariant and leaves a next move for each open task of an issue that wants agents. -/
def CloseKeeps (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time), Inv s →
    IdsPositive (stepFn s (NewSettle «at»)).2 →
    IdsPositive (stepFn (stepFn s (NewSettle «at»)).1 (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 →
    (∀ t n, NoticeOwed (closeFact stepFn s «at») t n → reaches n) →
    Inv (closeFact stepFn s «at») ∧ Progressing reaches (closeFact stepFn s «at»)

/-! ## Reading the cases -/

theorem WaitsFor.mem {s : State} {t u : Task} (h : WaitsFor s t u) : u ∈ s.tasks := by
  cases h <;> assumption

/-- A decidable test that holds wherever `WaitsFor` does (`waitsFor_cases`): its four cases over a task of the state,
the attester's read of `t` left out. A refutation shows it false of every task. -/
def WaitsForCases (s : State) (t u : Task) : Prop :=
  (u.id ∈ t.needs ++ implementationInputs s.tasks t ∧ (stepsPassed u = false ∨ u.passedHead = "") ∧
      Finished u = false) ∨
    (u.id ∈ t.needs ∧ Finished u = false) ∨
    (merges t = true ∧ t.wait = WaitAttestation ∧ u.id ≠ t.id ∧ Finished u = false) ∨
    (u.id ≠ t.id ∧ u.line.any (fun step => step.attests) = true ∧ attesterCovered s u = false ∧ Finished u = false)

instance (s : State) (t u : Task) : Decidable (WaitsForCases s t u) := by unfold WaitsForCases; infer_instance

theorem waitsFor_cases {s : State} {t u : Task} (h : WaitsFor s t u) : u ∈ s.tasks ∧ WaitsForCases s t u := by
  refine ⟨h.mem, ?_⟩
  cases h with
  | input _ h1 h2 h3 => exact Or.inl ⟨h1, h2, h3⟩
  | need _ h1 h3 => exact Or.inr (Or.inl ⟨h1, h3⟩)
  | gate h1 h2 _ h4 h3 => exact Or.inr (Or.inr (Or.inl ⟨h1, h2, h4, h3⟩))
  | attester _ h1 h2 _ _ h5 h3 => exact Or.inr (Or.inr (Or.inr ⟨h1, h2, h5, h3⟩))

/-- No case holds of a task that neither waits for nothing nor for its agent or a join, whose read is not due and that
waits for no other task (the decidable test `WaitsForCases` false of every task): the form each refutation of
progress reads. -/
theorem not_nextMove {reaches : Notice → Prop} {s : State} {t : Task} (hI : ¬ Idle t)
    (hA : ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent)) (hJ : ¬ (t.state = TaskRunning ∧ t.wait = WaitJoin))
    (hR : ¬ (Attesting t ∧ ReadDue s t)) (hW : ∀ u ∈ s.tasks, ¬ WaitsForCases s t u) : ¬ NextMove reaches s t := by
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
  | startReady hu _ => exact hI hu.idle

end Progress
end Workflow
