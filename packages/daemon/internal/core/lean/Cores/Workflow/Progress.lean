import Cores.Workflow.AgentWaitRules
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

/-- Every held start of a task that waits for its agent has a blocker (`Blocked`): no held start's agent is free. The
close's `AgentAvailable` leaves this (`agentAvailable_blocked`, `ProgressHeldBlocked.lean`), and the acts after it keep it
(`Close.close_heldBlocked`). -/
def HeldBlocked (s : State) : Prop :=
  ∀ t ∈ s.tasks, t.state = TaskRunning → t.wait = WaitAgent → ∀ i, HeldStart s t i → Blocked s i

/-- A task whose group head waits for its agent while the task itself waits for nothing.
The head can have neither an owed start nor an open run even while another member runs.
`IdleCarried` and `NextMove` read the head alone; the `GH` witnesses in `ProgressHeldChain.lean` show why the
progress proof needs the other members. -/
def GroupHeadWaits (s : State) (t : Task) : Prop :=
  memberStanding t t.«at» = true ∧ ∃ i, HeldStart s t i

instance (s : State) (t : Task) : Decidable (GroupHeadWaits s t) :=
  decidable_of_iff (memberStanding t t.«at» = true ∧ ∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨h, i, _, hi⟩ => ⟨h, i, hi⟩, fun ⟨h, i, hi⟩ => ⟨h, i, hi.1, hi⟩⟩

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
  (`tellPullRequestAtAnotherHead`, `Held.lean:20-25`, from `report`, `Step.lean:659-660`, and `pullRequestEvent`,
  `Step.lean:506-507`). -/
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
  running step blocks, or in a joined step's own wait (`MemberWait`), whose task moves (`HeldChain.chain_ends`,
  `HeldChain.memberWait_moves`); no held start blocks itself through a chain (`HeldChain.earlier_wf`,
  `ProgressHeldChain.lean`). -/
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

/-- The proof's form of the loader's contract on every state an event reads (README, "The input's contracts"; the
statement reads `ContractL`, `ProgressStated.lean`, which leaves out `OwesApart`): distinct task ids
(`plan.FromBlocks`, `plan_tasks`' key), implementation only at a step place and lines bounded (`Rows.Contract`), the
running steps known (`corerun/workflowcore/load.go:99-107`), effect ids not below 0 (the store's `check (id > 0)`), the
plan's needs acyclic and one merge, and every wait for an agent the core's own (its `Episode` the `await_agent` that
opened it, never 0: the loader skips a row whose mark names no open obligation,
`corerun/workflowcore/settle_inputs.go:99-157`, and `adoptWaits` hands the core every other wait,
`corerun/workflowcore/events.go:126-160`), no held start a merge's (`NoMergeWaits`, kept beside `RunsApart` so the
contract keeps its shape for the proofs that read its parts by position), and every need naming a task of the plan
(`plan.Validate` refuses a `needs` word that names no task, `packages/daemon/internal/plan/validate.go:297-300`). -/
def ContractBase (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n)

/-- The proof's input conditions for held starts and occupants of a joined line, preserved by the Go writers and their
projection. -/
def MemberContract (s : State) : Prop :=
  HeldRelease.MemberAgentsMatch s ∧ HeldRelease.MemberWaitsUnowed s ∧ HeldRelease.CurrentOwnedKeysUnique s ∧
    HeldRelease.NoGroupedTaskAgentWait s ∧ HeldRelease.MemberWaitsUnowedOnClear s

def Contract (s : State) : Prop :=
  Rows.Contract s ∧ s.runningAgentsKnown = true ∧ 0 ≤ s.lastEffect ∧ NeedsAcyclic s ∧ OneMerge s ∧
    (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧ EntriesBelow s ∧ (RunsApart s ∧ NoMergeWaits s) ∧
    (∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n) ∧ MemberContract s ∧
    HeldRelease.OccupantTasksWaitEmpty s ∧ HeldRelease.ChildrenHeldTaskAwaits s ∧ HeldRelease.ChildrenWaitOwnerAwaits s

theorem Contract.base {s : State} (h : Contract s) : ContractBase s := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, -⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩

theorem Contract.members {s : State} (h : Contract s) : MemberContract s :=
  h.2.2.2.2.2.2.2.2.2.2.1

theorem Contract.loadTasks {s : State} (h : Contract s) :
    HeldRelease.OccupantTasksWaitEmpty s ∧ HeldRelease.ChildrenHeldTaskAwaits s ∧ HeldRelease.ChildrenWaitOwnerAwaits s := by
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, ht⟩ := h
  exact ht

theorem ContractBase.withMembers {s : State} (h : ContractBase s) (hm : MemberContract s)
    (hw : HeldRelease.OccupantTasksWaitEmpty s) (hh : HeldRelease.ChildrenHeldTaskAwaits s)
    (hc : HeldRelease.ChildrenWaitOwnerAwaits s) : Contract s := by
  obtain ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10⟩ := h
  exact ⟨h1, h2, h3, h4, h5, h6, h7, h8, h9, h10, hm, hw, hh, hc⟩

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
    (∀ w ∈ s.agentWaiters, w.childrenHeld = false) ∧ (∀ o ∈ s.runningAgents, o.childrenHeld = false)

theorem NoHolds.waiters {s : State} (h : NoHolds s) : ∀ w ∈ s.agentWaiters, w.childrenHeld = false :=
  h.2.2.2.2.2.1

theorem NoHolds.occupants {s : State} (h : NoHolds s) : ∀ o ∈ s.runningAgents, o.childrenHeld = false :=
  h.2.2.2.2.2.2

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
for its agent (a held start, M2). A task the verifying guard holds (`holdable`, `waitVerifying`) waits for the verifying,
running or passed, and carries what it carried before the hold: the plan attests, and a running one merges if it
implements, as it did while it waited for its attestation, which the end of the hold gives back (`releasedTask`). -/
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
      t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
    (Idle t → IdleCarried s t) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i)

/-- A task the verifying guard holds (`holdable`: passed, or running and waiting for its attestation) carries, waiting
for the verifying, what it carried, in any state whose plan attests as it did: it is neither idle nor waiting for its
agent, so no other field of the state is read. -/
theorem Carried.held {s s' : State} {T : Task} (h : Carried s T) (hh : holdable T = true)
    (ha : s'.attests = s.attests) : Carried s' { T with wait := WaitVerifying } := by
  obtain ⟨c1, -, c3, c4, c5, c6, -, -, -⟩ := h
  have hst : T.state = TaskPassed ∨ T.state = TaskRunning ∧ T.wait = WaitAttestation := by
    unfold holdable at hh
    simpa only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] using hh
  have hne : WaitVerifying ≠ ("" : String) := by decide
  refine ⟨c1, Or.inr (Or.inr ⟨?_, rfl⟩), fun hr => Or.inl ?_, fun _ => ?_, c5, fun hw hi => ?_,
    fun hi => absurd hi.2 hne, fun hi => absurd hi.2 hne,
    fun _ hw => absurd (show WaitVerifying = WaitAgent from hw) (by decide)⟩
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
  obtain ⟨c1, c2, c3, c4, c5, c6, -, -, -⟩ := h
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
      fun _ hw => absurd (show WaitAttestation = WaitAgent from hw) (by decide)⟩
    · rcases c3 hr with hs | ⟨-, hw'⟩
      · exact hs
      · rw [hv] at hw'; exact absurd hw' (by decide)
    · rw [ha]; exact c4 (Or.inr (Or.inr hv))
  · have hif : (if (T.state == TaskPassed) = true then "" else WaitAttestation) = "" := by
      rw [hp]; decide
    rw [hif]
    have hnr : T.state ≠ TaskRunning := by rw [hp]; decide
    refine ⟨c1, Or.inl rfl, fun hr => absurd hr hnr, fun _ => ?_, c5, fun hw _ => ?_,
      fun hi => absurd hi.1 hnr, fun hi => absurd hi.1 hnr, fun hr => absurd hr hnr⟩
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
only outside `P`. -/
def Ledger (P : List (String × Int64)) (s : State) : Prop :=
  ∀ t ∈ s.tasks, (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) ∧
    ((t.id, t.«at») ∉ P → Carried s t)

/-- Each running occupant names a task running at a step with an empty wait. An unstarted task stands at no step,
and `rejoinAttester` removes the task's occupants when it starts waiting for its join. The record's running
steps (`pods.RunningColumn`, `pods/pods.go:388–398`) list only tasks whose `step_wait` is empty. M2 reads the
occupant's task as the one that holds the agent. The occupants are in strictly
ascending order by task and place: each active member can hold its own agent. The invariant reads every occupant
because a running snapshot could otherwise keep a blocker whose task waits for its agent. The
loader drops every running step of the task the children wait holds before it marks a step held for children
(`record/record_holds.go:341-347`, `besidesChildrenWait`, through `record/store.go:632-638` and
`corerun/workflowcore/load.go:101-109` at daemon-cutover 3e5132c7), so Go never loads an occupant held for its
children. -/
def Occupants (s : State) : Prop :=
  s.runningAgents.Pairwise (fun a b => a.task < b.task ∨ a.task = b.task ∧ a.place < b.place) ∧
  ∀ a ∈ s.runningAgents,
    ∃ t ∈ s.tasks, t.id = a.task ∧
      Idle t ∧ (stepAt t t.«at»).2 = true

theorem Occupants.waitEmpty {s : State} (h : Occupants s) (hN : (s.tasks.map (·.id)).Nodup) :
    HeldRelease.OccupantTasksWaitEmpty s := by
  intro o ho t ht
  unfold taskWithId at ht
  cases hf : s.tasks.find? (fun v => v.id == o.task) with
  | none => simp [hf] at ht
  | some v =>
    have htv : t = v := by simpa [hf] using ht
    subst t
    have hv := List.mem_of_find?_eq_some hf
    have hmatch := _root_.List.find?_some (p := fun (u : Task) => u.id == o.task) (a := v) hf
    have hvid : v.id = o.task := beq_iff_eq.mp hmatch
    obtain ⟨u, hu, huid, hI, -⟩ := h.2 o ho
    obtain ⟨i, hi, hv⟩ := List.mem_iff_getElem.mp hv
    obtain ⟨j, hj, hu⟩ := List.mem_iff_getElem.mp hu
    have hi' : i < (s.tasks.map (·.id)).length := by simpa only [List.length_map] using hi
    have hj' : j < (s.tasks.map (·.id)).length := by simpa only [List.length_map] using hj
    have he : (s.tasks.map (·.id))[i]'hi' = (s.tasks.map (·.id))[j]'hj' := by
      simpa only [List.getElem_map, hv, hu] using hvid.trans huid.symm
    have hij := (List.Nodup.getElem_inj hN).mp he
    subst j
    rw [← hv, hu]
    exact hI.2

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
fail (`api/handoff.go:350-363`: `TESTER_VERDICT_REQUIRED`, `STEP_VERDICT_REQUIRED`). -/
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

/-- The event-local invariant. The act walk separately keeps `MemberContract`, including at an engine write. -/
def InvAt (P : List (String × Int64)) (s : State) : Prop := ContractBase s ∧ NoHolds s ∧ Ledger P s ∧ Occupants s

theorem Inv.base {s : State} (h : Inv s) : InvAt [] s := ⟨h.1.base, h.2⟩

theorem InvAt.withMembers {s : State} (h : InvAt [] s) (hm : MemberContract s)
    (hc : HeldRelease.ChildrenWaitOwnerAwaits s) : Inv s := by
  have hh : HeldRelease.ChildrenHeldTaskAwaits s := by
    intro t ht hf
    exact Bool.noConfusion (hf.symm.trans (h.2.1.2.2.2.2.1 t ht).2.2.2)
  exact ⟨h.1.withMembers hm (h.2.2.2.waitEmpty h.1.1.1) hh hc, h.2⟩

/-- An event of the kind `kind` keeps the invariant within a fact, wherever its contract holds. -/
def EventKeeps (stepFn : State → Event → State × List Effect) (kind : EventKind) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), e.kind = kind → InvAt P s → EventOK s e →
    IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- Every task in the state has a line with no joins. -/
def NoJoinedLines (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ lineStep ∈ t.line, lineStep.together = false

/-- A plan has no joined steps and no stored member report markers. -/
def JoinFree (s : State) : Prop :=
  NoJoinedLines s ∧ ∀ t ∈ s.tasks, t.groupTaken = []

theorem JoinFree.untaken {s : State} (h : JoinFree s) {t : Task} (ht : t ∈ s.tasks) (p : Int64) :
    tookReport t p = false := by
  simp [tookReport, h.2 t ht]

theorem JoinFree.sameTasks {a b : State} (h : JoinFree a) (he : b.tasks = a.tasks) : JoinFree b := by
  unfold JoinFree NoJoinedLines at h ⊢
  rw [he]
  exact h

theorem JoinFree.marker_getD {s : State} (h : JoinFree s) (i : Nat) :
    (s.tasks.getD i default).groupTaken = [] := by
  by_cases hi : i < s.tasks.length
  · exact h.2 _ (Rows.getD_mem hi)
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    rfl

theorem JoinFree.putTask {s : State} {i : Nat} {t : Task} (h : JoinFree s)
    (hline : ∀ p ∈ t.line, p.together = false) (htaken : t.groupTaken = []) :
    JoinFree { s with tasks := putTask s.tasks i t } := by
  refine ⟨fun u hu => ?_, fun u hu => ?_⟩
  · rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.1 u hu
    · exact hline
  · rcases List.mem_or_eq_of_mem_set hu with hu | rfl
    · exact h.2 u hu
    · exact htaken

/-- `EventKeeps` where the plan and its stored report markers are join-free. -/
def EventKeepsJoinFree (stepFn : State → Event → State × List Effect) (kind : EventKind) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), e.kind = kind → JoinFree s →
    InvAt P s → EventOK s e → IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

/-- `EventKeeps` on states whose tasks have no joined steps. -/
def EventKeepsNoJoins (stepFn : State → Event → State × List Effect) (kind : EventKind) : Prop :=
  ∀ (e : Event) (s : State) (P : List (String × Int64)), e.kind = kind → NoJoinedLines s →
    InvAt P s → EventOK s e → IdsPositive (stepFn s e).2 → InvAt (pendAfter P e) (stepFn s e).1

theorem NoJoinedLines.getD {s : State} (h : NoJoinedLines s) (i : Nat) :
    ∀ lineStep ∈ (s.tasks.getD i default).line, lineStep.together = false := by
  by_cases hi : i < s.tasks.length
  · exact h _ (Rows.getD_mem hi)
  · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hi), Option.getD_none]
    intro lineStep hm
    exact False.elim (List.not_mem_nil hm)

theorem NoJoinedLines.of_getD {a b : State} (h : NoJoinedLines a)
    (hl : ∀ i, (b.tasks.getD i default).line = (a.tasks.getD i default).line) : NoJoinedLines b := by
  intro t ht
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp ht
  have hj := h.getD i
  rw [← hl i] at hj
  simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] using hj

theorem JoinFree.of_getD {a b : State} (h : JoinFree a)
    (hf : ∀ i, (b.tasks.getD i default).line = (a.tasks.getD i default).line ∧
      (b.tasks.getD i default).groupTaken = (a.tasks.getD i default).groupTaken) : JoinFree b := by
  refine ⟨h.1.of_getD (fun i => (hf i).1), ?_⟩
  intro t ht
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp ht
  have he := (hf i).2.trans (h.marker_getD i)
  simpa only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] using he

theorem NoJoinedLines.of_map {a b : State} (h : NoJoinedLines a)
    (hl : b.tasks.map Task.line = a.tasks.map Task.line) : NoJoinedLines b := by
  intro t ht
  have hm : t.line ∈ b.tasks.map Task.line := List.mem_map_of_mem ht
  rw [hl] at hm
  obtain ⟨u, hu, he⟩ := List.mem_map.mp hm
  rw [← he]
  exact h u hu

/-- The group hand-off branch needs a join in the task's line. -/
theorem grouped_has_join {t : Task} (hg : grouped t = true) :
    ∃ lineStep ∈ t.line, lineStep.together = true := by
  apply Classical.byContradiction
  intro hn
  have hz : ∀ lineStep ∈ t.line, lineStep.together = false := fun lineStep hm =>
    Bool.eq_false_iff.mpr fun he => hn ⟨lineStep, hm, he⟩
  rw [grouped_no_joins t hz] at hg
  cases hg

/-- info: 'Workflow.Progress.NoJoinedLines.getD' depends on axioms: [propext] -/
#guard_msgs in #print axioms NoJoinedLines.getD

/-- info: 'Workflow.Progress.NoJoinedLines.of_getD' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms NoJoinedLines.of_getD

/-- info: 'Workflow.Progress.NoJoinedLines.of_map' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms NoJoinedLines.of_map

/-- info: 'Workflow.Progress.grouped_has_join' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms grouped_has_join

/-- Each write of the engine keeps the invariant within a fact: the starts it leaves owed are added, the starts it gives
leave the list. -/
def WriteKeeps : Prop :=
  ∀ (s s' : State) (P Q R : List (String × Int64)), InvAt P s → EngineWrite s s' Q R → ContractBase s' → NoHolds s' →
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

end Progress
end Workflow
