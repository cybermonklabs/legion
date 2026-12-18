import Cores.Workflow.Step
import Cores.Workflow.PullHeadRules
import Cores.Workflow.ReviewHandler

/-!
# The engine's fact over one issue, as the runner applies it

INFRA-6532. A **fact** is what the engine applies to one issue in one transaction (shared by the progress guarantee,
`Progress.lean`, and the no-obsolete-hold invariant). Go loads the core's `State` from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:40`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`), so the next event reads the state the core left with the engine's writes. A fact
is, in order:

1. its **acts**: the engine's writes (`EngineWrite`) and the core's events, as the fact's handlers make them;
2. its **close** (`corerun/workflowcore/events.go:68-87`, `Events.Settle`, from `workflow/run_end.go:121-165`):
   - the core's `Settle`, applied as its own runner apply;
   - that apply's end (`Core.SettleFact`, `corerun/workflowcore/workflowcore.go:155-164`): the starts its effects queued
     (`runStarts`: `record.StartRun`, the run ends its `end_step`s name) and the engine's start of each task the
     `Settle` made ready (`runReady`, `carry.go:708-724`, through `Engine.StartReady` and `startReady`,
     `workflow/tasks.go:96`: the task moves to its first step and its role starts, its start handed to the core where
     its agent is busy): the acts `CloseAct` names;
   - then `AgentAvailable` at the issue's generation, as its own runner apply.

Citations are at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`). Main decided this shape on 2026-12-18 (option
(a): a guarantee over a fact the runner does not apply proves nothing about the runner); LEGION agreed the guarantee's
fact on 2026-12-17 22:45Z as the event, then `Settle`, then `AgentAvailable`, which this shape refines with the writes
the runner makes between them.

The names are in namespace `Workflow.Progress`.
-/

namespace Workflow
namespace Progress

/-! ## Reading a task -/

/-- R7, R12, R24: the core has finished the task: it is verifying or done, or its steps passed and its own pull request
merged to main, so it stands as on main and holds no task (`inputDone`, `Attest.lean:551-552`). -/
def Finished (t : Task) : Bool := inputDone t

/-- A running task that waits for nothing. -/
def Idle (t : Task) : Prop := t.state = TaskRunning ∧ t.wait = ""

instance (t : Task) : Decidable (Idle t) := by unfold Idle; infer_instance

/-- The phase of the step a task stands at. -/
def phaseAt (t : Task) : Phase := (stepAt t t.«at»).1.phase

/-- R7 and INFRA-6532 R7's `step` row: the core owes the start of the task's step at its place (`owe`,
`Stepping.lean:343-350`); the owe stays in `owed` until its delivery, the report of its run, or its withdrawal. -/
def StartOwed (s : State) (t : Task) : Prop := ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at»

instance (s : State) (t : Task) : Decidable (StartOwed s t) := by unfold StartOwed; infer_instance

/-- R24: the read of the task's own head is due and the core asks it (`queueAttestationRead`,
`Attest.lean:673-681`): its needs are done, no read of its own current head stands, and a run of the current generation
stands at its place, whose entry the read names. -/
def ReadDue (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ ownHeadCovered t = false ∧ (latestRunAt s.runs t.id t.«at»).2 = true

instance (s : State) (t : Task) : Decidable (ReadDue s t) := by unfold ReadDue; infer_instance

/-- The task passed, or waits for its attestation: the two states whose release the settle of the attestations reads. -/
def Attesting (t : Task) : Prop :=
  t.state = TaskPassed ∨ t.state = TaskRunning ∧ t.wait = WaitAttestation

instance (t : Task) : Decidable (Attesting t) := by unfold Attesting; infer_instance

/-- The open run of a task's step at its place in the issue's generation. -/
def OpenRunAt (s : State) (t : Task) : Prop :=
  ∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = t.«at» ∧ r.generation = s.generation

instance (s : State) (t : Task) : Decidable (OpenRunAt s t) := by unfold OpenRunAt; infer_instance

/-- A task the record holds waiting for its needs (`record.TaskWaiting`): the loader reads it as running at place 0,
where no step stands (`corerun/workflowcore/line.go:191-224`, `place` 78-90), waiting for nothing. The core does not
start it; the engine does (`startReady`). -/
def Unstarted (t : Task) : Prop := t.state = TaskRunning ∧ t.wait = "" ∧ t.«at» = 0

instance (t : Task) : Decidable (Unstarted t) := by unfold Unstarted; infer_instance

theorem Unstarted.idle {t : Task} (h : Unstarted t) : Idle t := ⟨h.1, h.2.1⟩

/-- R7, "Legion starts a task when each task that it needs passed its last step": the need is done as the engine
reads it (`needsDone`, `workflow/tasks.go:16-24`): its record state is done (the core's done, or verifying,
`line.go:211-216`), or it passed where the plan attests. -/
def NeedDone (s : State) (u : Task) : Prop :=
  u.state = TaskDone ∨ u.state = TaskVerifying ∨ (s.attests = true ∧ u.state = TaskPassed)

instance (s : State) (u : Task) : Decidable (NeedDone s u) := by unfold NeedDone; infer_instance

/-! ## The engine's writes between events -/

/-- `s` with its task at index `i` written as `t`. -/
def withTask (s : State) (i : Nat) (t : Task) : State := { s with tasks := s.tasks.set i t }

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

/-- A re-admission that is not an orphan's (`admit/admit.go:2234-2420` sends the issue back to admitted; its first step
copies the plan to the new generation with `carried=false`, `workflow/plan.go:185`, `record/plan.go:1536-1600`): every
task waits at no act with its runtime state cleared (`record.TaskWaiting`), which the loader reads as running at place
0 waiting for nothing (`corerun/workflowcore/line.go:191-224`, `place` 78-90): each task `Unstarted`, its id, line and
needs kept. The runs of the old generation are not the new one's; every other field is the old state's. The engine
starts each task whose needs are done (`startReady`, M9). -/
def ReadmittedFresh (s s' : State) : Prop :=
  s'.generation ≠ s.generation ∧ s'.runs = [] ∧ s'.tasks.length = s.tasks.length ∧
    (∀ k, k < s.tasks.length →
      let t := s.tasks.getD k default
      let t' := s'.tasks.getD k default
      t'.id = t.id ∧ t'.line = t.line ∧ t'.needs = t.needs ∧ Unstarted t' ∧ t'.agentHeldByChildren = false) ∧
    s' = { s with generation := s'.generation, runs := [], tasks := s'.tasks }

/-- The engine's ancestry read, which the loader reads with each task at every load: `passedHeadOnMain`, whether the
task's last passed head is an ancestor of the head of the issue's base branch (LEGION 2026-12-18 00:51Z; the loader's
line in `local/on-main-for-go.md` §3, `corerun/workflowcore/load.go:217-223` at daemon-cutover 8ddf85a2). A person's
merge outside Legion's merge sets it; the base branch only moves forward, so a head on main stays on main. Nothing else
of a task changes. -/
def AncestryWrite (s : State) (tasks : List Task) : Prop :=
  tasks.length = s.tasks.length ∧
    ∀ k, k < tasks.length →
      let t := s.tasks.getD k default
      let t' := tasks.getD k default
      t' = { t with passedHeadOnMain := t'.passedHeadOnMain } ∧
        (t.passedHeadOnMain = true → t'.passedHeadOnMain = true)

/-- The engine's settle of task `task`'s review round on the row the record holds, with no new decision
(`settleRound`, `workflow/review.go:1733-1734`, its body `settleReview` at `:1737-1809`, at daemon-cutover 1f57adef),
on the engine's own copy of that body (`engineSettleReview`, `ReviewHandler.lean`, which says what `review.go` does, at
`origin/infra-6532/review-handler` 5a82d00b): where the round is open, a request for changes rejects it (the engine's
`rejectedAttestation` for an attester on an attesting plan, then the return), an approval passes the review step and
moves the task on, and a stuck round writes its told marks or clears its deferral. The engine settles a round so after
a push, a draft change or a merge (`reaskRound`, `workflow/pullrequest.go:799-830`, called at `:627`, `:629`, `:710`,
`:739`, `:1067`, `:1134`), after a held batch (`settleRoundsAfter`, `pullrequest.go:873-905`, called at `:663`, `:1862`
and `workflow/resume.go:195`), at the read of a merge state (`review.go:433`, `:1354`) and at a retry in reviewing
(`workflow/engine_retry.go:496-517`). The round as the fact found it (`before`), who the notice says acted (`said`) and
whether the reviewer answered (`answered`) are the caller's, so the write admits any. Where Go errs the fact's
transaction rolls back (`engineSettleReview` is `none`), and the record keeps `s`. -/
def roundSettle (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool) :
    State × List Effect :=
  let (ti, found) := taskIndex s.tasks task
  if !found then (s, []) else
  let t := s.tasks.getD ti default
  match engineSettleReview { s, effects := [], «at» } ti (rowAt s.rows t.id (rolePlace t Reviewer) Reviewer)
      before said answered with
  | some st => (st.s, st.effects)
  | none => (s, [])

/-- The tasks that run at a step waiting for nothing, each at its place. -/
def idleSteps (s : State) : List (String × Int64) :=
  (s.tasks.filter fun t => t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).2).map fun t => (t.id, t.«at»)

/-- The starts a write hands off that the state before it did not hold: each task that runs at a step waiting for
nothing in `s'` and did not so in `s` (a task returned to the place where it waited for its agent counts: it now
waits for nothing). The engine's review moves follow Go's `transition`, which hands the new step's start off to the
fact (`startWith`, `workflow/effects_starts.go:34-114` at 1f57adef), as `engineMove` leaves its start owed. -/
def handedOff (s s' : State) : List (String × Int64) := (idleSteps s').filter fun p => p ∉ idleSteps s

/-- Every effect a step mints has an id above 0: the store's `check (id > 0)` on the effects the runner keeps. -/
def IdsPositive (effects : List Effect) : Prop := ∀ f ∈ effects, 0 < f.id

/-- A task state the loader gives outside a hold: running, passed, verifying or done. The loader maps each record
state of a task to one of the core's states (`corerun/workflowcore/line.go:191-224`: waiting and running to running,
passed, verifying, done and left to done, and the holds), and `NoHolds` excludes the holds; no record state loads as
another (`""` is no state the loader writes). -/
def LoadedState (t : Task) : Prop :=
  t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone

instance (t : Task) : Decidable (LoadedState t) := by unfold LoadedState; infer_instance

/-- One write of the engine between two core events of an issue. Go loads the State from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:40`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`: rows, tasks, evidence, marks, receipts, linked decisions, `MergerOwed`, `MovedAt`;
not `runs`, `openRuns`, `owed`, `agentWaiters`, `runningAgents`), so the next event reads the state the core left with
these writes. Citations are at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`), read for this statement in
`local-notes/go-writes.md`, and at 1f57adef where a constructor says so. The first list is the starts the write leaves
the fact to give the core (task and place); the second the starts it gives.

**Known incomplete.** The audit of every engine write at daemon-cutover 1f57adef (INFRA-6532,
`local-notes/engine-writes-1f57.md` in the coordinator's session folder, 2026-12-18) found writes no constructor here
admits (its rows G1-G31: the move time, the close hold, the engine's attestations, told marks, the waits it sets, join
attempts, a ready task's start waiting for its join, sign-off rows, re-plans, new runs, tree clears, ...) and
constructors to widen (W1-W5). Until they are added, a guarantee read through `EngineWrite` covers the writes listed
here only. -/
inductive EngineWrite : State → State → List (String × Int64) → List (String × Int64) → Prop
  /-- The answer of a read the core asked (`read_attestations`), as the engine's guard takes it (`ReadAnswerOK`,
  `PullHeadRules.lean`, `workflow/attestation.go:507-560` `attestationJoined`): the outbox reads GitHub
  (`daemon/outbox_task_attestations.go:24-136`) and the engine puts the answer's inputs over the task's joined inputs
  (`answered`, `attestation.go:551-556`); the issue write makes the fact settle. The core asks the read only where it is
  due (`queueAttestationRead`, `Attest.lean:673-681`), so the answer is of a task whose read is due.
  Known limit: a read asked while due and answered after a need of the task was returned is outside this write. -/
  | readAnswer (s : State) (i : Nat) (inputs : List Input) : i < s.tasks.length →
      Attesting (s.tasks.getD i default) → ReadDue s (s.tasks.getD i default) →
      PullHeadRules.ReadAnswerOK s i inputs →
      EngineWrite s (withTask s i { (s.tasks.getD i default) with
        joinedInputs := PullHeadRules.answered (s.tasks.getD i default) inputs }) [] []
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
  /-- A re-admission that is not an orphan's (`ReadmittedFresh`): every task waits for its needs at place 0; no start is
  owed to the fact. -/
  | readmitFresh (s s' : State) : ReadmittedFresh s s' → EngineWrite s s' [] []
  /-- The engine's ancestry read (`AncestryWrite`). -/
  | ancestry (s : State) (tasks : List Task) : AncestryWrite s tasks → EngineWrite s { s with tasks } [] []
  /-- The engine's own move of a task: to finished (the take of a merge into verifying, `workflow/pullrequest.go:1498-1535`
  `closeMerged`/`takeMerge`), which gives the start the merge left owed at its place (`mergeTakes`), or to a step where
  it runs, its start given in the same fact (the sign-off of an acceptance, `workflow/engine_acceptance.go:285-321`; the
  start of a task its needs made ready, `startReady`, `workflow/tasks.go:96`). Its id and line stay, and the move ends
  its step wait (`record.MoveTask`, `endsStepWait`, `record/plan.go:1655-1689`); it moves a task the plan holds
  (`record/plan.go:1693-1694`). -/
  | engineMove (s : State) (i : Nat) (t : Task) : i < s.tasks.length →
      t.id = (s.tasks.getD i default).id → t.line = (s.tasks.getD i default).line →
      (isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true) →
      EngineWrite s (withTask s i t) (if Finished t = true then [] else [(t.id, t.«at»)])
        (if Finished t = true then [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] else [])
  /-- The issue leaves the workflow, or comes back to it (R36, `corerun/workflowcore/load.go:84` `record.InWorkflow`):
  coming back leaves the fact to give the core each running task's start. -/
  | wanted (s : State) (out : Bool) : EngineWrite s { s with outOfWorkflow := out } (handOffs s) []
  /-- The engine's review handler on a deciding GitHub review of a task's own pull request (`Engine.review`,
  `workflow/engine.go:429-430`, `workflow/review.go:1049-1196` at daemon-cutover 1f57adef; `ReviewHandler.lean` at
  `origin/infra-6532/review-handler` 4f841ea2, which reads the engine's standing, `enginePhaseAt` = `record.PhaseAt`, so
  a passed task stands in done and no round of it is judged): the decision written on the reviewer's row, then the
  round settled. LEGION 2026-12-18 08:34Z, item (9).
  - The reviewed task's state is a state the loader gives (`LoadedState`): running, passed, verifying or done.
  - The effects' ids are above 0: the copy mints the write's effects from the core's counter, which the store keeps at
    or above 0 and refuses to wrap (`store/migrations/20261217084903_core_runner.up.sql:40`, `minted bigint not null
    check (minted >= 0)`; bigint arithmetic raises on overflow), and whose effects it refuses at an id not above 0
    (`:57`, `id bigint not null check (id > 0)`), as for a core event (`IdsPositive`). -/
  | reviewHandler (s : State) («at» : Core.Time) (v : ReviewFact) :
      LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default) →
      IdsPositive (Workflow.reviewHandler s «at» v).2 →
      EngineWrite s (Workflow.reviewHandler s «at» v).1 (handedOff s (Workflow.reviewHandler s «at» v).1) []
  /-- The engine's settle of a task's review round on the row the record holds (`roundSettle`): the task's state is
  one the loader gives (`LoadedState`), and its effects' ids are above 0, as for `reviewHandler`
  (`core_runner.up.sql:40, 57`). -/
  | roundSettle (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool) :
      LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default) →
      IdsPositive (roundSettle s «at» task before said answered).2 →
      EngineWrite s (roundSettle s «at» task before said answered).1
        (handedOff s (roundSettle s «at» task before said answered).1) []

/-! ## Acts, the close and the fact -/

/-- What a fact does to an issue's state, in order: a core event, or a write of the engine. -/
inductive Act
  | event (e : Event)
  | write (s : State)

/-- The state an act leaves. -/
def applyAct (stepFn : State → Event → State × List Effect) (s : State) : Act → State
  | .event e => (stepFn s e).1
  | .write s' => s'

/-- The state a list of acts leaves. -/
def runActs (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) : State :=
  acts.foldl (applyAct stepFn) s

/-- The starts a fact still owes the core after the event `e`: a hand-off (`AwaitAgent`) gives the start of its task and
place; a `SettleStart` ends the run of its place before the start it precedes in the same fact, which the engine's
`StartRun` gives (`workflow/steps.go:344-369`, `corerun/workflowcore/events.go:89-116`). -/
def pendAfter (P : List (String × Int64)) (e : Event) : List (String × Int64) :=
  if e.kind = EventAwaitAgent then P.filter fun p => !(p.1 == e.agentStart.task && p.2 == e.agentStart.place)
  else if e.kind = EventSettleStart then P ++ [(e.starting.task, e.starting.place)]
  else P

/-- An act the engine makes between the close's `Settle` and its `AgentAvailable`: the end of the `Settle`'s apply
(`Core.SettleFact`, `corerun/workflowcore/workflowcore.go:155-164`), which runs the starts the `Settle`'s effects queued
(`runStarts`: a run's start, `record.StartRun`; a run's end its `end_step` names) and then starts each task the
`Settle` made ready (`runReady`, `carry.go:708-724`; `startReady`, `workflow/tasks.go:96`), and the record's running
steps the `AgentAvailable`'s load reads. -/
inductive CloseAct : State → Act → Prop
  /-- A run's end (`record.EndRun`). -/
  | runEnd (s : State) (r : OpenRun) : CloseAct s (.write { s with openRuns := s.openRuns.erase r })
  /-- A run's start (`record.StartRun`): an owed task's start the `Settle` queued, or the first step of a task it made
  ready. -/
  | startRun (s : State) (r : OpenRun) : CloseAct s (.write { s with openRuns := s.openRuns ++ [r] })
  /-- The record's running steps the next load reads. -/
  | snapshot (s : State) (ra : List AgentOccupant) : CloseAct s (.write { s with runningAgents := ra })
  /-- The move of a task that has not started, whose every need is done, to its first step (place 1), running and
  waiting for nothing (`startReady`). -/
  | readyMove (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      (∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      CloseAct s (.write (withTask s i { (s.tasks.getD i default) with «at» := 1 }))
  /-- The hand-off of a ready task's start to the core where its agent is busy (`Events.AwaitAgent`,
  `corerun/workflowcore/events.go:180-203`). -/
  | handOff (s : State) («at» : Core.Time) (start : Owe) : CloseAct s (.event (NewAwaitAgent «at» start))

/-- Each act of a list is a `CloseAct` of the state it is applied to. -/
def CloseActs (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, a :: acts => CloseAct s a ∧ CloseActs stepFn (applyAct stepFn s a) acts

/-- The close of a fact (`Events.Settle`, `corerun/workflowcore/events.go:68-87`): the core's `Settle`, the engine's
acts `mid` at the end of its apply (`CloseAct`), then the hand-on of each agent the fact freed, `AgentAvailable` at the
issue's generation. -/
def closeFact (stepFn : State → Event → State × List Effect) (s : State) («at» : Core.Time) (mid : List Act) : State :=
  let s1 := (stepFn s (NewSettle «at»)).1
  (stepFn (runActs stepFn s1 mid) (NewAgentAvailable «at» s1.generation)).1

/-- One fact: its acts, then its close with the engine's acts `mid` inside it. -/
def factOf (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) («at» : Core.Time)
    (mid : List Act) : State :=
  closeFact stepFn (runActs stepFn s acts) «at» mid

/-- A run of facts, each its acts, the time of its close and the engine's acts inside its close. -/
def runFacts (stepFn : State → Event → State × List Effect) (s : State) :
    List (List Act × Core.Time × List Act) → State
  | [] => s
  | (acts, «at», mid) :: facts => runFacts stepFn (factOf stepFn s acts «at» mid) facts

end Progress
end Workflow
