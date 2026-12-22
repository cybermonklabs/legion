import Cores.Workflow.Step
import Cores.Workflow.ReviewHandler

/-!
# The engine's fact over one issue, as the runner applies it

INFRA-6532. A **fact** is what the engine applies to one issue in one transaction (shared by the progress guarantee,
`Progress.lean`, and the no-obsolete-hold invariant). Go loads the core's `State` from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:40`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`), so the next event reads the state the core left with the engine's writes. A fact
is, in order:

1. its **acts**: the engine's writes (`EngineWrite`) and the core's events, as the fact's handlers make them;
2. its **close**, as Go runs it with LEGION's fix of the held start (HeldReleaseFix, a step on `infra-6532/g2-on-head`
   not landed yet: the engine's `agent_available` after the fact's hand-offs, main's order, `workflow/run_end.go:125-144`
   at main 6ad3bb3e, `handOnAgents` after the settle's starts). `Engine.SettleFact` (`workflow/run_end.go:161-197` at
   #10082's head 0d2156a2) applies the core's `Settle` (`Events.Settle`, `corerun/workflowcore/events.go:74`) and gives
   the fact's hand-offs (`giveStarts`, `run_end.go:184, 194, 331-366`); the fix gives them before the `AgentAvailable`
   (`events.go:77` today):
   - the core's `Settle`, applied as its own runner apply;
   - the engine's acts at that apply's end (`Core.SettleFact`, `corerun/workflowcore/workflowcore.go:159-168`): the run
     ends and starts its effects queued (`runStarts`, `carry.go:844-870`: each owed start a nested `SettleStart` apply,
     then `record.StartRun`, `workflow/steps.go:342-369`), and the start of each task the `Settle` made ready
     (`runReady`, `carry.go:767-783`; `startReady`, `workflow/tasks.go:96-222`), whose hand-off to the core it queues
     (`handOff`, `workflow/effects_tasks.go:83-93`); then each queued hand-off, a `SettleStart` and an `AwaitAgent`
     (`giveStarts`, `run_end.go:346-352`), a free agent's start then a `SettleStart` and its run's start
     (`carry.go:303-304`, `Engine.StartHandedStep`): the acts `mid`, each a `CloseAct`;
   - `AgentAvailable` at the issue's generation, as its own runner apply, after every hand-off, which reads the running
     steps the hand-offs left;
   - the engine's acts after it: that apply's own end, the start of each held start it released (`runStarts`: a
     `SettleStart`, then the run's start): the acts `post`, each an `AvailAct`, whose docstring states the assumption
     that the apply queues no hand-off until HeldReleaseFix's head lands.

   Every start the fact queued is given before the `AgentAvailable` (`Progress.CloseOK`: no start owed at it), Main's
   decision of 2026-12-19. The order #10082 ran before the fix (the queued hand-offs after the `AgentAvailable`, the
   REGRESSION the engine test `origin/infra-6532/held-release-test-10082` 31b64a10 found against main's 29a37362) is a
   plant: `ProgressCloseActs.lean` shows the guarantee false over it.

Citations of the close are at #10082's head 0d2156a2, the rest at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`)
where they do not say; the fix's own lines are cited once its head lands. Main decided this shape on 2026-12-18 (option
(a): a guarantee over a fact the runner does not apply proves nothing about the runner) and its order on 2026-12-19 (the
guarantee is stated at a fact's close over Go's acts); LEGION agreed the guarantee's fact on 2026-12-17 22:45Z as the
event, then `Settle`, then `AgentAvailable`, which this shape refines with the writes the runner makes between and
after them.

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

/-- The task stands idle at its merge, and the first of its stale steps, at place `p`, runs again in place there
(INFRA-3570 R13, R24; LEGION 2026-12-17 23:31Z, points 1-3; `oweRerun`, `Step.lean`): the moves of that step stand at
`p`, not at the task's place. -/
def MergeRerunAt (t : Task) (p : Int64) : Prop := Idle t ∧ phaseAt t = Merging ∧ t.reruns.head? = some p

instance (t : Task) (p : Int64) : Decidable (MergeRerunAt t p) := by unfold MergeRerunAt; infer_instance

/-- M10's owed start: Legion owes the start of the stale step at `p` (`oweRerun`: `rerunStart`, then `enterReady`'s
`owe_task`; Go `core/workflow/approval.go:131-145` at CoreDeletions' S3 51454527), which the delivery hands on as M1's
(`daemon/outbox.go:5026-5038`; the run opens in its transaction, `corerun/workflowcore/carry.go:166-202`). -/
def MergeRerunOwed (s : State) (t : Task) (p : Int64) : Prop := ∃ o ∈ s.owed, o.task = t.id ∧ o.place = p

instance (s : State) (t : Task) (p : Int64) : Decidable (MergeRerunOwed s t p) := by
  unfold MergeRerunOwed; infer_instance

/-- M10's held start: the core's own held start of the stale step at `p`, keyed to that place (`holdRerun`,
`rerunWaits`), of the issue's generation, valid and not held by children. The start pass starts it at its own place
(Go `core/workflow/agent_wait.go:245-270`), as M2's held start. -/
def MergeRerunHeld (s : State) (t : Task) (p : Int64) (i : Nat) : Prop :=
  i < s.agentWaiters.length ∧ (s.agentWaiters.getD i default).task = t.id ∧
    (s.agentWaiters.getD i default).place = p ∧ (s.agentWaiters.getD i default).generation = s.generation ∧
    (s.agentWaiters.getD i default).episode ≠ 0 ∧ invalidAgentWait s (s.agentWaiters.getD i default) = "" ∧
    (s.agentWaiters.getD i default).childrenHeld = false

instance (s : State) (t : Task) (p : Int64) (i : Nat) : Decidable (MergeRerunHeld s t p i) := by
  unfold MergeRerunHeld; infer_instance

/-- Something starts or runs the stale step of `t` at `p` in the issue's generation: a start owed there, a start held
there for its agent in the generation, an open run there of the generation, or a run raised there (Go `rerunStarted`,
`core/workflow/settle.go` at CoreDeletions-2's 2938dfa5). -/
def RerunStarted (s : State) (t : Task) (p : Int64) : Prop :=
  (∃ o ∈ s.owed, o.task = t.id ∧ o.place = p) ∨
    (∃ w ∈ s.agentWaiters, w.generation = s.generation ∧ w.task = t.id ∧ w.place = p) ∨
    (∃ r ∈ s.openRuns, r.generation = s.generation ∧ r.task = t.id ∧ r.place = p) ∨
    ∃ r ∈ s.runs, r.task = t.id ∧ r.place = p

instance (s : State) (t : Task) (p : Int64) : Decidable (RerunStarted s t p) := by unfold RerunStarted; infer_instance

/-- What a task carries at its merge while its first stale step runs again at `p`: that step's start owed, its run
open, its held start, or nothing that starts it, so the next settle starts it (`oweCarriedReruns`: Go
`core/workflow/settle.go` at CoreDeletions-2's 2938dfa5 owes, in place, the first stale step of each task standing at
its merge that nothing starts; a re-admission carries the reruns into a new generation, `record/plan.go:1592-1616` at
ee7c1f79, whose settle then starts them). -/
def MergeRerunCarried (s : State) (t : Task) (p : Int64) : Prop :=
  MergeRerunOwed s t p ∨ (∃ r ∈ s.openRuns, r.task = t.id ∧ r.place = p ∧ r.generation = s.generation) ∨
    (∃ i, MergeRerunHeld s t p i) ∨ ¬ RerunStarted s t p

/-- R7 and INFRA-6532 R7's `step` row: the core owes the start of the task's step at its place (`owe`,
`Stepping.lean:343-350`); the owe stays in `owed` until its delivery, the report of its run, or its withdrawal. -/
def StartOwed (s : State) (t : Task) : Prop := ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at»

instance (s : State) (t : Task) : Decidable (StartOwed s t) := by unfold StartOwed; infer_instance

/-- R24: the read of the task's own head is due and the core asks it (`queueAttestationRead`, `Attest.lean`): its needs
are done, no read of its own current head stands for the inputs it needs now (`readStands`, main's #9982 rule, a
REGRESSION fix #10082 carries), and a run of the current generation stands at its place, whose entry the read names. -/
def ReadDue (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ readStands s t = false ∧ (latestRunAt s.runs t.id t.«at»).2 = true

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
place, or that task is owed a new start there (the core ended the step it ran: `end_step`, and the step runs again).
Since S3 a run is never over while its task stands idle at its merge with `r`'s place the first of its stale steps
(the engine's `rerunsAt`, `workflow/steps.go`, read by `runOverByStanding`, `workflow/run_end.go`, at
CoreDeletions-2's fa84a527): that step runs again in place there. Restated for S3 (old form: the first two
disjuncts' clause alone). -/
def RunOver (s : State) (r : OpenRun) : Prop :=
  r.generation ≠ s.generation ∨ ∀ t ∈ s.tasks, t.id = r.task →
    (Idle t → t.«at» = r.place → StartOwed s t) ∧
    ¬ (Idle t ∧ (stepAt t t.«at»).1.phase = Merging ∧ t.reruns.head? = some r.place)

/-- GitHub's state, as the engine writes it into the record: the own pull request, the linked ones, the review
decisions of the rows and each task's own pull request. A pull request that merged stays merged, and where it merged
(into main or into another issue's branch) stays. The write that makes the own pull request merged leaves no conflict of
its head with its base on it, neither the confirmed one (`conflictingHead`) nor a first read waiting for its second
(`conflictRead`): a merged pull request merges nothing more (`workflow/pullrequest.go`, `markMerged`). Every other
field of a row and a task is unchanged. -/
def GitHubWrite (s : State) (pr : PullRequest) (rows : List Row) (tasks : List Task) : Prop :=
  ((s.pullRequest.state = PullRequestMerged →
      pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = s.pullRequest.mergedIntoIssueBase) ∧
    (s.pullRequest.state ≠ PullRequestMerged → pr.state = PullRequestMerged →
      pr.conflictingHead = "" ∧ pr.conflictRead = "")) ∧
  rows.length = s.rows.length ∧
    (∀ k, k < rows.length → rows.getD k default = { s.rows.getD k default with decision := (rows.getD k default).decision }) ∧
  tasks.length = s.tasks.length ∧
    (∀ k, k < tasks.length →
      let t := s.tasks.getD k default
      let t' := tasks.getD k default
      t' = { t with pullState := t'.pullState, pullHead := t'.pullHead, pullMergeForward := t'.pullMergeForward,
                    pullMergedIntoIssueBase := t'.pullMergedIntoIssueBase, pullRepo := t'.pullRepo,
                    pullNumber := t'.pullNumber } ∧
      (t.pullState = PullRequestMerged →
        t'.pullState = PullRequestMerged ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase) ∧
      (t.pullState = PullRequestOpen ∨ t.pullState = PullRequestClosed →
        t'.pullState = PullRequestOpen ∨ t'.pullState = PullRequestClosed ∨ t'.pullState = PullRequestMerged))

/-- The record's running steps (`pods.RunningColumn`, read by `corerun/workflowcore/load.go:99-107`), and since S3's A2
the running rerun of a task waiting at its merge for its join, at the rerun's place (`load.go:136-165` at c0164aad,
`rerunAt`): one occupant per task, in task order, each of a task that runs at a step and waits for nothing, or waits
at its merge for its join with its first stale step at the occupant's place. -/
def SnapshotOf (s : State) (ra : List AgentOccupant) : Prop :=
  ra.Pairwise (fun a b => a.task < b.task) ∧
    ∀ a ∈ ra, ∃ t ∈ s.tasks, t.id = a.task ∧
      (Idle t ∧ (stepAt t t.«at»).2 = true ∨
        t.state = TaskRunning ∧ t.wait = WaitJoin ∧ (stepAt t t.«at»).1.phase = Merging ∧
          t.reruns.head? = some a.place ∧ (stepAt t a.place).2 = true)

/-- The starts a write leaves the fact to hand the core where it keeps the issue in the workflow (`wanted` with `out`
false): each task of `s` that runs at a step and waits for nothing or for its agent (R36: "Returning the issue to
`todo` restores the same work"). -/
def handOffs (s : State) : List (String × Int64) :=
  (s.tasks.filter fun t => t.state == TaskRunning && (stepAt t t.«at»).2 && (t.wait == "" || t.wait == WaitAgent)).map
    fun t => (t.id, t.«at»)

/-- The merges a GitHub write leaves the fact to take: each task that runs at its merge waiting for nothing, whose own
pull request newly merged to main (`onMainByOwnPullRequest`), while no link holds the issue's close, at that place. The
merged handler takes the merge of the task whose own pull request merged (the take rule, LEGION 2026-12-18 01:51Z,
which #10082 carries: `takesMergeAtMove` reads the moving task's own pull request), and tells the holds instead where a
link holds the close (`tell_close_holds`). -/
def mergeTakes (s : State) (tasks : List Task) : List (String × Int64) :=
  if s.closeHeld = true then [] else
  ((s.tasks.zip tasks).filter fun p => p.1.state == TaskRunning && p.1.wait == "" && phaseAt p.1 == Merging &&
      !onMainByOwnPullRequest p.1 && onMainByOwnPullRequest p.2).map fun p => (p.1.id, p.1.«at»)

/-- The wait a task keeps when a re-admission carries it (`record/plan.go:1538-1600` `CarryPlan` with `carried`, at
#10082's head 0d2156a2): a wait for its agent ends, with the start it kept (`:1579-1583`, `endsStepWait` `:1742-1744`:
that wait is the workflow core's, of the generation that opened it, INFRA-3570 S2), and a wait for a join or for the
task's attestation is carried (`:1560-1575`). -/
def carriedWait (w : String) : String := if w = WaitAgent then "" else w

/-- The held starts the load after a re-admission reads (`corerun/workflowcore/settle_inputs.go:99-160`): the issue's
open start obligations, no plan row of the new generation waiting for an agent. Each keeps the generation that opened
it, an earlier one, and the phase its start names is read from that generation's plan at the obligation's place where
its role works it (`openedAs`, `:173-201`), as the load before the re-admission read that obligation's held start,
or no phase. -/
def WaitersReadAgain (s s' : State) : Prop :=
  ∀ w ∈ s'.agentWaiters, w.generation ≠ s'.generation ∧
    ((∃ v ∈ s.agentWaiters, v.start.phase = w.start.phase) ∨ w.start.phase = "")

instance (s s' : State) : Decidable (WaitersReadAgain s s') := by unfold WaitersReadAgain; infer_instance

/-- A re-admission that carries the plan, an orphan's (`admit/admit.go:2242-2340` `readmit` with `carry`, its
`CarryPlan` at `:2330-2334`; citations at #10082's head 0d2156a2), as the next load reads it
(`corerun/workflowcore/load.go:42-163`):
- the generation is new (`:2311`), and `State.runs` holds the current generation's runs alone
  (`UnreadRules.lean:13-16`);
- `CarryPlan` with `carried` (`record/plan.go:1538-1600`) copies each task with its id, line, place, state, heads,
  joins and waits (`:1560-1575`), but ends a wait for its agent with the start it kept (`:1579-1583`): a task waiting
  for its agent is carried waiting for nothing (`carriedWait`; Go's tests `record/plan_held_test.go:316`
  `TestACarriedPlanKeepsEachTasksHoldAndNoWaitForAnAgent` and `workflow/agent_wait_stale_mark_test.go:25`
  `TestACarriedPlanKeepsNoWaitForAnAgent`); a task's own pull request merges nowhere new;
- the held starts the load reads are the issue's open start obligations (`WaitersReadAgain`): each of an earlier
  generation, naming the phase its held start named before;
- the merger's completion owed goes with the old generation (`admit/admit.go:2318`);
- the status becomes `todo` (`:2319`), so whether the issue is in the workflow is read from the phase its carried plan
  puts it in (`record.InWorkflow`, `record/project.go:146-148`; `load.go:86`); the issue roots its own tree (`:2273`),
  so its owner and what its tree holds of it (the linger, open children, issues beneath, resting roots and the tree's
  wait) are read anew, and so are the time of its move (`:2355`), the marks told at its generation
  (`load.go:416-430`), its wait on its open children (cleared at `:2283-2284`, held again on its carried task at
  `:2467-2483`) and its running steps: the copy leaves these free. It keeps each task's state and children hold as
  carried;
- every other field is the old state's; whether the plan attests among them, since the run's row goes with the carried
  run to the new generation (`admit/admit.go:2422-2426`, `record.CarryRunRetro`, `record/run_retro.go:344-364`), and
  the loader reads it from that row (`record/plan.go:1049-1050`). -/
def Readmitted (s s' : State) : Prop :=
  s'.generation ≠ s.generation ∧ s'.runs = [] ∧ s'.tasks.length = s.tasks.length ∧
    (∀ k, k < s.tasks.length →
      let t := s.tasks.getD k default
      let t' := s'.tasks.getD k default
      t' = { t with wait := carriedWait t.wait, pullState := t'.pullState, pullHead := t'.pullHead,
                    pullMergeForward := t'.pullMergeForward, pullMergedIntoIssueBase := t'.pullMergedIntoIssueBase,
                    pullRepo := t'.pullRepo, pullNumber := t'.pullNumber } ∧
      (t'.pullState = PullRequestMerged →
        t.pullState = PullRequestMerged ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)) ∧
    WaitersReadAgain s s' ∧
    s' = { s with generation := s'.generation, runs := [], tasks := s'.tasks, mergerOwed := false,
                  outOfWorkflow := s'.outOfWorkflow, owner := s'.owner, lingers := s'.lingers,
                  openChildren := s'.openChildren, beneath := s'.beneath, resting := s'.resting,
                  treeWaits := s'.treeWaits, movedAt := s'.movedAt, told := s'.told,
                  childrenWait := s'.childrenWait, agentWaiters := s'.agentWaiters,
                  runningAgents := s'.runningAgents }

/-- The one task the loader reads of a run whose generation holds no plan rows (`corerun/workflowcore/line.go:30-32`,
`load.go:229-239`): its id "", today's line, place 0 (the issue stands at admitted, no phase of today's line,
`line.go:230-243`), running (`line.go:191-202`), and every other field zero. It has not started (`Unstarted`); the
copy leaves its line free. -/
def NoPlanTask (t : Task) : Prop := t = { (default : Task) with line := t.line, state := TaskRunning }

instance (t : Task) : Decidable (NoPlanTask t) := by unfold NoPlanTask; infer_instance

theorem NoPlanTask.unstarted {t : Task} (h : NoPlanTask t) : Unstarted t := by
  rw [h]; exact ⟨rfl, rfl, rfl⟩

/-- A re-admission that does not carry the plan (`admit/admit.go:2242-2340` `readmit` but an orphan's; a child's
re-entry, `workflow/engine_children.go:121-165`, opens its new generation the same way), as the next load reads it
before the run's first step writes its plan (`FirstPlan`; citations at #10082's head 0d2156a2):
- the generation is new (`:2311`) and holds no plan rows (`CarryPlan` runs for an orphan alone, `:2330-2334`): the
  loader reads its one task (`NoPlanTask`, `load.go:90-100`), on a plan that does not attest and defines no role
  (`load.go:84-85`), with no run of the generation (`UnreadRules.lean:13-16`) and no attestation of it
  (`load.go:122-126`);
- the issue stands at admitted (`:2293`), in the workflow (`record.InWorkflow`, `record/project.go:130-148`;
  `load.go:86`), its wait on its open children cleared (`:2284`) and no merger completion owed (`:2318`); admitted is
  at no step, so no running step is read (`record/record_running.go:113-116`);
- the held starts are the issue's open start obligations, each of an earlier generation (`WaitersReadAgain`);
- the owes, the open runs of every generation and the roles' entries are kept (`corerun/workflowcore/owed.go`,
  `settle_inputs.go:32-46`, `load.go:116`), and so are the last effect id and when the issue last waited on its
  children; everything else (its tree and what the tree holds of it, its rows, which the generation clear folds,
  `:2500`, its pull requests, the marks told, the move's time) the copy leaves free.
The engine starts the run's tasks only after its first step writes the plan (`FirstPlan`, then `engineMove`). -/
def ReadmittedFresh (s s' : State) : Prop :=
  s'.generation ≠ s.generation ∧ s'.tasks.length = 1 ∧ (∀ t ∈ s'.tasks, NoPlanTask t) ∧ s'.runs = [] ∧
    s'.evidence = [] ∧ s'.attests = false ∧ s'.planRoles = [] ∧ s'.outOfWorkflow = false ∧
    s'.childrenWait = default ∧ s'.mergerOwed = false ∧ s'.runningAgents = [] ∧
    WaitersReadAgain s s' ∧
    s'.issue = s.issue ∧ s'.owed = s.owed ∧ s'.openRuns = s.openRuns ∧ s'.entries = s.entries ∧
    s'.lastEffect = s.lastEffect ∧ s'.childrenWaitedAt = s.childrenWaitedAt ∧ s'.applied = s.applied ∧
    s'.runningAgentsKnown = s.runningAgentsKnown

/-- The first step's write of a run's plan where its generation holds none (`workflow/plan.go:158-190`
`takeFirstPlan`, from `planFirstStep` `:115-146`, from `gateOpened` `workflow/engine_phase_start.go:415-418`, at
#10082's head 0d2156a2): the owner's newest plan of another generation, carried without `carried` (`plan.go:184-187`;
`record/plan.go:1554-1556`: each task waiting, its runtime state cleared), or the project's default steps
(`plan.go:166-183`, `defaultRows`). The loader reads each task running at place 0 waiting for nothing
(`corerun/workflowcore/line.go:203-224`, `place` `:78-90`), its agent held by no children (`load.go:96-98`), its id,
line and needs the plan's: it has not started. The plan's roles, and the rows and runs read along its lines, are the
plan's; nothing else of the state changes (whether the run attests is its run row's, `record/plan.go:1049-1050`, which
the run's first start writes, `runStarted`). The write owes no start: the gate's opening then starts
each task whose needs are done (`engine_phase_start.go:441`, `startReady`, `workflow/tasks.go:96-105`), each the
engine's move (`engineMove`), and none where the tree lingers or the issue left admitted (`:438-440`). -/
def FirstPlan (s s' : State) : Prop :=
  (∀ t ∈ s.tasks, t.id = "") ∧ (∀ t ∈ s'.tasks, Unstarted t ∧ t.agentHeldByChildren = false) ∧
    s' = { s with tasks := s'.tasks, planRoles := s'.planRoles, rows := s'.rows, runs := s'.runs }

/-- The line of a task that merges, as its run walks the retro beside the merge (`corerun/workflowcore/line.go:38-42`,
`record/plan.go:731-741`): the steps, then the merge, the retro before the merge taken off. -/
def RetroBesideLine (l l' : List LineStep) : Prop :=
  ∃ pre r m, l = pre ++ [r, m] ∧ r.phase = Retro ∧ m.phase = Merging ∧ l' = pre ++ [m]

/-- The first start of a run writes the run's row (`markRunStarted`, `workflow/engine_phase_start.go:228-256`, from the
move out of admitted, `workflow/engine_transition.go:474-498`; `record.MarkRunStarted`, `record/run_retro.go:131-157`,
which inserts the row with `retro_beside_merge` true and `task_attestations` at its column's default, true:
`store/migrations/20261206214137_task_attestations.up.sql:3-5, 53-54`, "new run starts get true"). The loader reads
whether the plan attests from that row, false where the generation holds none (`record/plan.go:1049-1050`,
`corerun/workflowcore/load.go:84`), and the line of the task that merges from its `retro_beside_merge`
(`line.go:38-42`). So the first start makes the plan attest, and each task that merges walks the retro beside the merge
(`RetroBesideLine`), where the row was written; a row the run holds already is kept as it is
(`run_retro.go:141-147`), and then the write changes nothing. A generation holds no row before its first start, and
then each of its tasks waits at no act (`issuePhaseOfTasks`, `workflow/line.go:381-443`): every task has not started.
The copy takes this write before the move it belongs to (`engineMove`), in the same fact, which the next load reads
the same. -/
def RunStarted (s s' : State) : Prop :=
  (∀ u ∈ s.tasks, Unstarted u) ∧ s'.tasks.length = s.tasks.length ∧
    (∀ k, k < s.tasks.length →
      let t := s.tasks.getD k default
      let t' := s'.tasks.getD k default
      t' = { t with line := t'.line } ∧ (t'.line = t.line ∨ RetroBesideLine t.line t'.line)) ∧
    s' = { s with attests := true, tasks := s'.tasks }

/-- The engine's ancestry read: `passedHeadOnMain`, whether the task's last passed head is an ancestor of the head of the
issue's base branch (LEGION 2026-12-18 00:51Z). At #10082's head 0d2156a2 no Go outside `core/workflow` sets it, so it
always loads false and this write never happens (`corerun/workflowcore/loader_premises_test.go`
`TestLoadReadsNoPassedHeadOnMain`, `infra-6532/g1-loader-tests`); the read lands with INFRA-3570's first after-cutover
PR ("the on-main read", `ghbranch.Holds` into `plan_tasks.passed_head_on_base`; LEGION 2026-12-19 00:43Z). The model
then: a person's merge outside Legion's merge sets it; the base branch only moves forward, so a head on main stays on
main. Nothing else of a task changes. -/
def AncestryWrite (s : State) (tasks : List Task) : Prop :=
  tasks.length = s.tasks.length ∧
    ∀ k, k < tasks.length →
      let t := s.tasks.getD k default
      let t' := tasks.getD k default
      t' = { t with passedHeadOnMain := t'.passedHeadOnMain } ∧
        (t.passedHeadOnMain = true → t'.passedHeadOnMain = true)

/-- The key under which the engine writes, beside a read's answer, the digest of the inputs that read compared
(`record.ReadInputsKey`). -/
def readKey (t : Task) : String := "read:" ++ t.id

/-- The key under which the engine writes, beside the digest, the value naming the inputs the read compared
(`record.ReadComparedKey`): the read's prefix and a dot, which no task's id holds, so it is the read key of no task. -/
def readComparedKey (t : Task) : String := "read:" ++ t.id ++ ".compared"

/-- The engine's guard on the answer `inputs` of the read of the head of the task at `i` (`attestationJoined`,
`workflow/attestation.go:634-690` at #10082's head 0d2156a2). The engine records nothing for an answer outside it:
- the read is of the task's joined head, which is not empty (`:636`, `:647-649`, `ATTESTATION_STALE_READ`);
- the inputs the read compares are ready: no input runs (`stored.ReadInputs`, `:654-657`; the copy's `readInputs`);
- each input of the answer is the task's own head at its joined head (`record.HeadReadKey`), or the head the read
  expects under its key (`:661-668`); `:658-660` compares the source heads the read was asked with, which the copy's
  read does not carry, so that check is the read being asked of the inputs the task needs now;
- where the task has a pull request (the loader reads `pullState` and `pullHead` from one row), it stands at the read's
  head (`:669-676`). The copy reads a pull request as present where its state is not empty, as `passedHeadCurrent` does.
`:635-646` (the plan attests, the join attempt, branch and needs, the task passed or waiting for its attestation, the
run the read names) are the read being due and asked. -/
def ReadAnswerOK (s : State) (i : Nat) (inputs : List Input) : Prop :=
  let t := s.tasks.getD i default
  t.joinedHead ≠ "" ∧ (readInputs s t).2 = true ∧
    (∀ x ∈ inputs, (x.key = "head:" ++ t.id ∧ x.head = t.joinedHead) ∨ headOf (readInputs s t).1 x.key = x.head) ∧
    (t.pullState = "" ∨ t.pullHead = t.joinedHead)

instance (s : State) (i : Nat) (inputs : List Input) : Decidable (ReadAnswerOK s i inputs) := by
  unfold ReadAnswerOK; infer_instance

/-- What the engine writes for an answer it takes (`attestationJoined` in `workflow/attestation.go`): the answer
replaces the task's joined inputs, with the digest `digest` of the inputs the read compared under `readKey` and, beside
it under `readComparedKey`, the value `compared` that names those inputs, its joined head kept; the loader names those
inputs as the ones the read compared (`readCompared`, `readComparedKnown`: `Task`'s docstring, `Types.lean`). The
copy holds `digest` and `compared` as opaque strings: the loader reads `compared` back as `readCompared`, which the
copy sets itself. -/
def answeredTask (s : State) (t : Task) (inputs : List Input) (digest compared : String) : Task :=
  { t with joinedInputs := putInput (putInput (inputs.foldl putInput []) { key := readKey t, head := digest })
             { key := readComparedKey t, head := compared },
           readCompared := (readInputs s t).1, readComparedKnown := true }

/-- The inputs a read's answer found, as the loader reads them of a task's joined inputs: every input whose key is
neither the own-head read's nor a read's (`record.ReadCompared`'s fallback, `corerun/workflowcore.LoadedRead`). -/
def foundInputs (t : Task) : List Input :=
  t.joinedInputs.filter fun x => !("head:".isPrefixOf x.key || "read:".isPrefixOf x.key)

/-- What the loader leaves of a task whose read holds its digest alone, as a daemon that reads only the digest writes
it (`record.ReadCompared`'s fallback). `digestMatch` is the loader's test that the digest of the inputs the answer
found is the read's, which the copy holds opaque: where it holds, the found inputs (`foundInputs`), known; where it does
not, the task as it was, its read unknown, which the loader reads by its digest at load instead. -/
def loadedDigestOnly (t : Task) (digestMatch : Bool) : Task :=
  if digestMatch then { t with readCompared := foundInputs t, readComparedKnown := true } else t

/-- The tasks that run at a step waiting for nothing, each at its place. -/
def idleSteps (s : State) : List (String × Int64) :=
  (s.tasks.filter fun t => t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).2).map fun t => (t.id, t.«at»)

/-- The starts a write hands off that the state before it did not hold: each task that runs at a step waiting for
nothing in `s'` and did not so in `s` (a task returned to the place where it waited for its agent counts: it now
waits for nothing). The engine's review moves follow Go's `transition`, which hands the new step's start off to the
fact (`startWith`, `workflow/effects_starts.go:34-114` at 1f57adef), as `engineMove` leaves its start owed. -/
def handedOff (s s' : State) : List (String × Int64) := (idleSteps s').filter fun p => p ∉ idleSteps s

/-- The engine's settle of task `task`'s review round on the row the record holds, with no new decision
(`settleRound`, `workflow/review.go:1733-1735`, its body `settleReview` at `:1737-1809`, at main e3ffe20cd5ea), on
the engine's own copy of that body (`engineSettleReview`, `ReviewHandler.lean`): where the round is
open, a request for changes rejects it (the engine's `rejectedAttestation` for a task on an attesting plan, then the
return), an approval passes the review step and moves the task on, and a stuck round writes its told marks or clears its
deferral. The engine settles a round so after a push, a draft change or a merge (`reaskRound`,
`workflow/pullrequest.go:799-830`, called at `:627`, `:629`, `:710`, `:739`, `:1077`, `:1144` and
`workflow/links.go:605`), after a held batch (`settleRoundsAfter`, `pullrequest.go:873-905`, called at `:663`, `:1886`
and `workflow/resume.go:229`), at the read of a merge state (`review.go:433`, `:1354`) and at a retry in reviewing
(`workflow/engine_retry.go:516-517`). The round as the fact found it (`before`), who the notice says acted (`said`)
and whether the reviewer answered (`answered`) are the caller's, so the write admits any. Where Go errs the fact's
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

/-- Every effect a step mints has an id above 0 (the store's `check (id > 0)` on the effects the runner keeps), and
every task's start it owes (`owe_task`) is owed at an entry above 0. Each is the wrap of an `Int64`: of the effect
counter, and of a minted entry, which the core raises one above its role's highest (`enterReady`; Go
`core/workflow/step.go:472, 477` at S3's head c4ff4dda), so it leaves 0 behind only past Int64's largest. Both are
unreachable in practice, each 2^63 mints away, and Main's yes of 2026-12-21 names the entry's wrap the same exception
as the counter's: the progress proof refutes both at an event's end from this premise (`ProgressEntry.Keeps.invAt`). -/
def IdsPositive (effects : List Effect) : Prop := ∀ f ∈ effects, 0 < f.id ∧ (f.kind = EffectOweTask → 0 < f.owe.entry)

/-- The task a ready task's start leaves waiting for the join of its needs: at its first step (place 1), running, its
step waiting for its join at its next attempt, whose `task_branch` row the start queued (`EngineWrite.readyJoin`). -/
def joinWaiting (t : Task) : Task :=
  { t with «at» := 1, wait := WaitJoin, joinAttempt := t.joinAttempt + 1, joinUnqueued := false }

/-- A row with its handoff cleared (`phaseHandoff{}.onto`, `workflow/effects_handoffs.go:87-123` at #10082's head
0d2156a2): no commit, record, version, report, session, verdict, summary, decision or completion; its claim, rounds,
rating, reason, failed tasks, reviewed head and reviews kept. -/
def clearedRow (r : Row) : Row :=
  { r with commit := "", record := "", version := 0, report := "", session := "", verdict := "", summary := "",
           decision := default, completed := 0 }

/-- The rows and linked pull requests `clearHandoff` leaves (`workflow/effects_handoffs.go:14-85` at #10082's head
0d2156a2): each row as it was, or a row of the task `id` with its handoff cleared (`clearedRow`), its review history
kept or read again (`:43-49`); each linked pull request as it was but its review decision, kept or emptied
(`clearLinkedDecisions`, `:56-85`, at a reviewer's start). -/
def HandoffCleared (s : State) (id : String) (rows : List Row) (linked : List PullRequest) : Prop :=
  rows.length = s.rows.length ∧
    (∀ k, k < rows.length → rows.getD k default = s.rows.getD k default ∨
      ((s.rows.getD k default).task = id ∧
        rows.getD k default = { clearedRow (s.rows.getD k default) with reviews := (rows.getD k default).reviews })) ∧
    linked.length = s.linked.length ∧
    ∀ k, k < linked.length →
      linked.getD k default = { s.linked.getD k default with decision := (linked.getD k default).decision } ∧
        ((linked.getD k default).decision = (s.linked.getD k default).decision ∨
          (linked.getD k default).decision = default)

instance (s : State) (id : String) (rows : List Row) (linked : List PullRequest) :
    Decidable (HandoffCleared s id rows linked) := by
  unfold HandoffCleared; infer_instance

/-- `s` with the merge forward of the pull request of its task at `i` written as `tm`, and of the issue's own as `pm`
(`CloseAct.mergeForward`). -/
def mergeForwarded (s : State) (i : Nat) (pm tm : MergeForward) : State :=
  { s with pullRequest := { s.pullRequest with mergeForward := pm },
           tasks := s.tasks.set i { (s.tasks.getD i default) with pullMergeForward := tm } }

/-- `s` with its task at `i` moved to its first step, its start held by the issue's wait on its children `cw`, begun at
`since`, and the merge forward of its pull request written as `mf` (`EngineWrite.childrenHold`). -/
def childrenHeld (s : State) (i : Nat) (cw : ChildrenWait) (since : Core.Time) (mf : MergeForward) : State :=
  { (withTask s i { (s.tasks.getD i default) with «at» := 1, state := TaskAwaitingChildren, pullMergeForward := mf })
    with childrenWait := cw, childrenWaitedAt := since }

/-- A task state the loader gives outside a hold: running, passed, verifying or done. The loader maps each record
state of a task to one of the core's states (`line.state`, `corerun/workflowcore/line.go:191-224`: waiting and running
to running, passed to passed, done to done or, its issue's close waiting, verifying, left to done, and held and stopped
to the holds; `TestEveryRecordTaskStateLoadsAsOneOfTheCoresFourOrAHold`, `corerun/workflowcore/line_state_test.go`), and
`NoHolds` excludes the holds: on main a held or stopped task still loads as held, so this premise reads the loader only
where no hold stands, which p-core-holds' Go makes every state, pending t-g1-ho (INFRA-6532 plan task, INV-F10): the
merge order, not a gap. No record state loads as another (`""` is no state the loader writes). -/
def LoadedState (t : Task) : Prop :=
  t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone

instance (t : Task) : Decidable (LoadedState t) := by unfold LoadedState; infer_instance

/-- One write of the engine between two core events of an issue. Go loads the State from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:40`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`: rows, tasks, evidence, marks, receipts, linked decisions, `MergerOwed`, `MovedAt`;
not `runs`, `openRuns`, `owed`, `agentWaiters`, `runningAgents`), so the next event reads the state the core left with
these writes. Citations are at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`), read for this statement in
`local-notes/go-writes.md`, at 1f57adef where a constructor says so, and at #10082's head 0d2156a2 where it says so.
The first list is the starts the write leaves the fact to give the core (task and place); the second the starts it
gives.

**Known incomplete.** The audit of every engine write at daemon-cutover 1f57adef (INFRA-6532,
`local-notes/engine-writes-1f57.md` in the coordinator's session folder, 2026-12-18) found writes no constructor here
models (its rows G1-G31: the close hold, the engine's attestations, told marks, the waits it sets, sign-off rows,
re-plans, new runs, tree clears, ...) and constructors to widen (W1-W5). The writes the close makes are modelled (the
move time, a ready task's start waiting for its join and its join attempt, the clear of a role's handoff, the stop of a
lost role, the hold of a start on the issue's children: `moved`, `readyJoin`, `clearHandoff`, `stopTask`,
`childrenHold`; G1On10082's close trace, 2026-12-19), and so are the engine's review handler and its settle of a
review round (`reviewHandler`, `roundSettle`, `ReviewHandler.lean`). The other writes are the constructor `unlisted`,
which admits any state: the guarantee covers them, and each step of its proof that reads one is a `sorry` naming the
gap (`ProgressWrites.lean`). -/
inductive EngineWrite : State → State → List (String × Int64) → List (String × Int64) → Prop
  /-- The answer of a read the core asked (`read_attestations`), as the engine's guard takes it (`ReadAnswerOK`,
  `workflow/attestation.go:634-690` `attestationJoined` at 0d2156a2): the outbox reads GitHub
  (`daemon/outbox_task_attestations.go`) and the engine writes the answer in place of the task's joined inputs, with the
  digest of the inputs the read compared (`answeredTask`); the issue write makes the fact settle. The core asks the read
  only where it is due (`queueAttestationRead`, `Attest.lean`), so the answer is of a task whose read is due.
  Known limit: a read asked while due and answered after a need of the task was returned is outside this write. -/
  | readAnswer (s : State) (i : Nat) (inputs : List Input) (digest compared : String) : i < s.tasks.length →
      Attesting (s.tasks.getD i default) → ReadDue s (s.tasks.getD i default) → ReadAnswerOK s i inputs →
      EngineWrite s (withTask s i (answeredTask s (s.tasks.getD i default) inputs digest compared)) [] []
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
  `standingStep`). Since S3 a task it starts at its merge while the first of its stale steps runs again at `p` carries
  that rerun (`MergeRerunCarried`): the core owes the merge's start and the first rerun's start in the same output, its
  `enter` then `afterEntry` (Go `core/workflow/approval.go:204-211` at CoreDeletions-2's 095e77b9; the test
  `TestAMergeEntryOwesTheFirstRerunInTheSameOutput`, `approval_entry_rerun_test.go` on `infra-6532/s3-on-main-go`
  7019b295, fails with `afterEntry` broken). A premise of the P1-P3 class, LEGION's yes of 2026-12-20 17:22Z. -/
  | startRun (s : State) (r : OpenRun) : r.generation = s.generation →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → t.pullState = PullRequestMerged →
            t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true) ∧
          (∀ p, MergeRerunAt t p → MergeRerunCarried s t p)) →
      EngineWrite s { s with openRuns := s.openRuns ++ [r] } [] [(r.task, r.place)]
  /-- The end of a run that is over (`RunOver`): the engine ends a run only when the core's `end_step` names it or the
  run is of another generation (`record.EndRun`, called by `workflow/steps.go:432-460` from
  `corerun/workflowcore/carry.go:446-470` and `workflow/run_end.go:425-475`; a task stop, `run_end.go:540-560`, ends the
  run of a held task, which `NoHolds` excludes). -/
  | runEnd (s : State) (r : OpenRun) : r ∈ s.openRuns → RunOver s r →
      EngineWrite s { s with openRuns := s.openRuns.erase r } [] []
  /-- GitHub's state (`GitHubWrite`): the engine's `putPullRequest` (`workflow/pullrequest.go:60-83`,
  `record/store_pull_request_writes.go:19-140`) and the review decisions (`workflow/review.go:1090-1210`). No handler
  turns a merged pull request back (`workflow/pullrequest.go:406, 568, 994, 1651, 1751`). Where a task's own pull
  request merges to main, the merged handler takes the merge of that task standing at its merge in the same fact
  (`workflow/pullrequest.go:986-1131`: `putPullRequest`, then `closeMerged`, `takeMerge`, `transition`), so that task
  is left owed to the fact (`mergeTakes`), which the engine's move (`engineMove`) gives. -/
  | gitHub (s : State) (pr : PullRequest) (linked : List PullRequest) (rows : List Row) (tasks : List Task) :
      GitHubWrite s pr rows tasks →
      EngineWrite s { s with pullRequest := pr, linked, rows, tasks } (mergeTakes s tasks) []
  /-- The record's running steps, read again at each load (`SnapshotOf`; `corerun/workflowcore/load.go:99-107`,
  `record/store.go:632-638`, `pods/pods.go:385-387`). -/
  | snapshot (s : State) (ra : List AgentOccupant) : SnapshotOf s ra →
      EngineWrite s { s with runningAgents := ra } [] []
  /-- A re-admission that carries the plan (`Readmitted`, an orphan's). On #10082 it leaves no start to the fact: a
  carried running task stays idle with nothing owed until admission's next promotion pass starts it
  (`admit/admit.go:3452-3591`, a pass that can pass the root over), and the copy loads nothing that marks it (Main,
  2026-12-18); a task that waited for its agent is carried waiting for nothing (`record/plan.go:1579-1583`). The step
  of the proof that reads such a task is a `sorry` naming p-guarantee-reach's PR-9 (re-admission as a workflow-core
  event). -/
  | readmit (s s' : State) : Readmitted s s' → EngineWrite s s' [] []
  /-- A re-admission that does not carry the plan (`ReadmittedFresh`): the generation holds no plan rows, and its one
  task has not started; no start is owed to the fact. -/
  | readmitFresh (s s' : State) : ReadmittedFresh s s' → EngineWrite s s' [] []
  /-- The first step's write of the run's plan (`FirstPlan`): no task has started; no start is owed to the fact, and the
  engine's moves (`engineMove`) start each task whose needs are done. -/
  | firstPlan (s s' : State) : FirstPlan s s' → EngineWrite s s' [] []
  /-- The run's row its first start writes (`RunStarted`): the plan attests, and each task that merges may walk the
  retro beside the merge; no task has started, and no start is owed. -/
  | runStarted (s s' : State) : RunStarted s s' → EngineWrite s s' [] []
  /-- The engine's ancestry read (`AncestryWrite`). -/
  | ancestry (s : State) (tasks : List Task) : AncestryWrite s tasks → EngineWrite s { s with tasks } [] []
  /-- The engine's own move of a task: to finished (the take of a merge into verifying, `workflow/pullrequest.go:1498-1535`
  `closeMerged`/`takeMerge`), which gives the start the merge left owed at its place (`mergeTakes`), or to a step where
  it runs, its start given in the same fact (the sign-off of an acceptance, `workflow/engine_acceptance.go:285-321`; the
  start of a task its needs made ready, `startReady`, `workflow/tasks.go:96`). Its id and line stay, and the move ends
  its step wait (`record.MoveTask`, `endsStepWait`, `record/plan.go:1655-1689`); it moves a task the plan holds
  (`record/plan.go:1693-1694`). It keeps whether the plan attests: the run's row a first start writes, the one write
  of the move out of admitted that changes it, is `runStarted`. -/
  | engineMove (s : State) (i : Nat) (t : Task) : i < s.tasks.length →
      t.id = (s.tasks.getD i default).id → t.line = (s.tasks.getD i default).line →
      (isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true) →
      EngineWrite s (withTask s i t) (if Finished t = true then [] else [(t.id, t.«at»)])
        (if Finished t = true then [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] else [])
  /-- A Dispatch status that takes the issue out of the workflow, or keeps it in (R36; the loader reads `OutOfWorkflow`
  as `!record.InWorkflow`, `corerun/workflowcore/load.go:86`, at #10082's head 0d2156a2). The engine applies a status
  move in `dispatchIssue` (`workflow/engine_dispatch.go:252-289`), whose move out of the workflow is `leave`
  (`workflow/linger.go:126`): leaving gives the core no start. At #10082 an issue comes back to the workflow only at a
  new generation, by a re-admission (`admit/admit.go:2242-2340`; `readmit`, `readmitFresh`; a child's re-entry,
  `workflow/engine_children.go:121-165`); with `out` false the write leaves the fact each running task's start to give
  the core (`handOffs`). -/
  | wanted (s : State) (out : Bool) :
      EngineWrite s { s with outOfWorkflow := out } (if out = true then [] else handOffs s) []
  /-- The start of a task its needs made ready that waits for the join of its needs (`startReady`,
  `workflow/tasks.go:96-222` at #10082's head 0d2156a2): `arrive` (`:185`, `workflow/engine_transition.go:381-510`)
  moves the task to its first step, running (`moveTask`, `workflow/line.go:532-537`), and, since its branch is not the
  issue's own or it needs other tasks (`joinsNeeds`, `line.go:616-619`), writes its step's wait for its join and its next
  join attempt (`record.WaitForJoin`, `line.go:539-546`, `record/plan_tasks.go:245-248`); the start then queues that
  attempt's `task_branch` row (`waitForJoin`, `workflow/effects_starts.go:137-138, 208-215`), so the loader reads the join
  queued (`JoinUnqueued` false, `corerun/workflowcore/load.go:245-251`), and keeps the start for after the join
  (`KeepWaitedStart`, `:213`, which the loader does not read). No start is handed off: the join's answer gives it
  (`joinAnswer`). The task waited at place 0 for nothing (`record.TaskWaiting`), every need done (`needsDone`,
  `workflow/tasks.go:16-24`), and its line has a first step (`tasks.go:157-160` refuses a line with none). -/
  | readyJoin (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      (∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      (stepAt (s.tasks.getD i default) 1).2 = true →
      EngineWrite s (withTask s i (joinWaiting (s.tasks.getD i default))) [] []
  /-- The move time a move writes, which only moves forward (`record.MarkIssueMoved`,
  `record/store_issue_writes.go:184-185` at #10082's head 0d2156a2) and which the loader reads (`MovedAt`,
  `corerun/workflowcore/load.go:85`): `arrive`'s (`workflow/engine_transition.go:459`) and the children wait's
  (`workflow/awaiting_children.go:247`). -/
  | moved (s : State) (m : Core.Time) : s.movedAt ≤ m → EngineWrite s { s with movedAt := m } [] []
  /-- The clear of the handoff the role of the task `id` reported for the step its start begins again (`clearHandoff`,
  `workflow/effects_handoffs.go:14-85` at #10082's head 0d2156a2; `HandoffCleared`), whose rows and linked pull requests
  the loader reads (`corerun/workflowcore/load.go:110, 331-337`). -/
  | clearHandoff (s : State) (id : String) (rows : List Row) (linked : List PullRequest) :
      HandoffCleared s id rows linked → EngineWrite s { s with rows, linked } [] []
  /-- The stop of a ready task whose first step's role the deployment no longer defines (`stopLostRole`,
  `workflow/engine_phase_start.go:454`, from `startReady`, `workflow/tasks.go:145-153`, at #10082's head 0d2156a2):
  `record.StopTask` writes the task stopped at its place, its step waiting for nothing (`record/plan.go:1715-1734`),
  which the loader reads as held (`corerun/workflowcore/line.go:209-210`). A hold: no state it leaves meets `NoHolds`. -/
  | stopTask (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      EngineWrite s (withTask s i { (s.tasks.getD i default) with state := TaskHeld, wait := "" }) [] []
  /-- The hold of a ready task's first start on the issue's open Dispatch children (`holdFirstStep`,
  `workflow/tasks.go:170-183, 224-255` at #10082's head 0d2156a2): the task moves to its first step, running (`moveTask`,
  `:237`), the issue's wait on its children holds that start (`awaitChildren`, `workflow/awaiting_children.go:182-249`:
  the wait and the moment it began, which the loader reads, `corerun/workflowcore/load.go:86-89`), so the loader reads
  the task as awaiting its children (`line.go:221-222`), and the merge forward of its pull request is dropped
  (`awaiting_children.go:255-263`). A hold: no state it leaves meets `NoHolds`. -/
  | childrenHold (s : State) (i : Nat) (cw : ChildrenWait) (since : Core.Time) (mf : MergeForward) :
      i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      EngineWrite s (childrenHeld s i cw since mf) [] []
  /-- The engine's review handler on a deciding GitHub review of a task's own pull request or a linked one
  (`Engine.review`, `workflow/engine.go:429`, `workflow/review.go:1049-1196` at main e3ffe20cd5ea;
  `Workflow.reviewHandler`, `ReviewHandler.lean`, which reads the engine's standing, `enginePhaseAt` = `record.PhaseAt`,
  so a passed task stands in done and no round of it is judged, and moves as Go's `transition` does, its start handed
  off): the decision written on the reviewer's row, then the round settled. LEGION 2026-12-18 08:34Z, item (9). The
  reviewed task's state is a state the loader gives outside a hold (`LoadedState`); the starts the write hands off are
  left owed to the fact (`handedOff`). A request for changes on a task whose own pull request merged returns nothing:
  no input returns, no fail or wait is written, and the reviewer is told once (the spec's work on main;
  `engineRejectedAttestation`, `engineTellOwnOnMain`; Go `attestation.go:480-492`, `tellOwnWorkOnMain` `:587-614`). A
  request for changes on a task the settle rejoined at its reviewer is applied as Go applies it (ClassifyJoinWait
  2026-12-19, trigger (2a)): `returnAttested` writes the attestation wait over the join wait (`engineReturnAttested`,
  `engineWait`; Go `attestation.go:257-259`, `waitAttestation` `:331-345`), and the core's settle rejoins it on its
  rejected or unreported row (`settleAttestations`, `Step.lean`). An approval moves
  no task that waits (trigger (2b): `approveAttestation` answers false while any wait stands, Go `attestation.go:169`,
  the copy's `Review.lean` `approveAttestation`). On main the review path still has the linger guards, the children's
  hold of a returned input and the stop of a task with no step to return to, which `ReviewHandler.lean` drops as
  decided, pending t-g1-ho; a write of theirs leaves a hold or changes nothing, and the handler's write is main's
  elsewhere. -/
  | reviewHandler (s : State) («at» : Core.Time) (v : ReviewFact) :
      LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default) →
      EngineWrite s (Workflow.reviewHandler s «at» v).1 (handedOff s (Workflow.reviewHandler s «at» v).1) []
  /-- The engine's settle of a task's review round on the row the record holds (`roundSettle`): the task's state is
  one the loader gives outside a hold (`LoadedState`), and the starts it hands off are left owed to the fact
  (`handedOff`). -/
  | roundSettle (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool) :
      LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default) →
      EngineWrite s (roundSettle s «at» task before said answered).1
        (handedOff s (roundSettle s «at» task before said answered).1) []
  /-- A write of the engine that no constructor above models (the audit's rows G1-G31 and widenings W1-W5,
  `engine-writes-1f57.md`): it admits any state, and each step of the proof that reads it is a `sorry` naming that gap. -/
  | unlisted (s s' : State) : EngineWrite s s' [] []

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

/-- An act the engine makes inside the close of a fact (`closeFact`), at #10082's head 0d2156a2, before the close's
`AgentAvailable` (LEGION's fix of the held start): at the end of the `Settle`'s apply (`Core.SettleFact`,
`corerun/workflowcore/workflowcore.go:159-168`: `runStarts`, `carry.go:844-870`, then `runReady`, `carry.go:767-783`),
and in the hand-off of each start it queued (`giveStarts`, `workflow/run_end.go:331-366`). The acts after the
`AgentAvailable` are `AvailAct`s. Each act that writes a task, a run or other state the
core loads is a case. The writes of the move a core event's `Save` left to them (`writeMove`'s `record.MoveTask` and
`PutTaskStanding`, `carry.go:793-813`; `EnterStep`'s move, `core_doors.go:220`; `ReleaseHeldStep`,
`retro_hold.go:256`; a merge's take, `carry.go:339-349`) write the move the core's state already holds (`save.go:206,
215`), so no case writes them; their other writes are cases (`settleStart`, `startRun`, `moved`, `clearHandoff`,
`mergeForward`, `handOff`). The frame (writes of nothing the core's `State` holds): the task's branch
(`record.AssignTaskBranch`, `workflow/task_copy.go:35-52`; `Task` holds no branch), a status (`status`,
`workflow/effects_notices.go:27-38`, an outbox row the next fact's Dispatch write lands), the issue's phase and its
standing (`putScopeAt`, `workflow/scope.go:1083`: the phase of a started task is no done phase, so `outOfWorkflow`,
`load.go:86` with `pods/pods.go:781-783`, keeps), the moment a hold began (`holdBegan`, `workflow/hold_began.go:25`), the
run's start (`markRunStarted`, `workflow/engine_phase_start.go:228-256`: the generation's first start wrote its row,
`EngineWrite.runStarted`, and a later write keeps its line and its rules, `record/run_retro.go:131-153`), the start
kept for after a wait (`record.KeepWaitedStart`, `record/plan_tasks.go:298-301`), the waits a carrier writes of the
core's own wait (`SetStepWait`, `carry.go:356-367`), each queued notice, message, news and step record
(`queueMovedNews`, `reviveArchitect`, `tellOwnersAcceptance`, `enqueue`), and the next change's judgement
(`changeAfterRunEnds`, `run_end.go:616`, a write of another issue). -/
inductive CloseAct : State → Act → Prop
  /-- A run's end (`Engine.EndRun`, `workflow/run_end.go:580-596`, from `endOverRun`, `carry.go:505-529`), the run the
  core's `end_step` names. -/
  | runEnd (s : State) (r : OpenRun) : CloseAct s (.write { s with openRuns := s.openRuns.erase r })
  /-- A run's start (`record.StartRun`, `workflow/steps.go:369`), after its `SettleStart`: an owed start the core
  queued (`carry.go:287-315`), a released held start's, a free agent's (`StartHandedStep`, `carry.go:303-304`), or the
  architect's standing step (`workflow/effects_starts.go:143-144`). -/
  | startRun (s : State) (r : OpenRun) : CloseAct s (.write { s with openRuns := s.openRuns ++ [r] })
  /-- The nested `SettleStart` apply before each start (`workflow/steps.go:344` → `run_end.go:485-488` →
  `corerun/workflowcore/events.go:91-112`), and before each hand-off (`giveStarts`, `run_end.go:348`). -/
  | settleStart (s : State) («at» : Core.Time) (p : StartPlace) :
      CloseAct s (.event (NewSettleStartAgain «at» p.task p.place p.entry p.role))
  /-- The record's running steps, which each load reads again (`corerun/workflowcore/load.go:101-109`,
  `pods/pods.go:389-391`): a task running at a step whose step waits for nothing. -/
  | snapshot (s : State) (ra : List AgentOccupant) : CloseAct s (.write { s with runningAgents := ra })
  /-- The start of a task its needs made ready, which needs no task and holds the issue's own branch, so waits for no
  join (`joinsNeeds`, `workflow/line.go:616-619`): `arrive` (`workflow/tasks.go:185`,
  `workflow/engine_transition.go:398`) moves it to its first step (place 1), running, waiting for nothing
  (`moveTask`, `line.go:532-537`); its start is handed off (`tasks.go:205` → `effects_starts.go:153`,
  `handOff`). -/
  | readyMove (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      (s.tasks.getD i default).needs = [] →
      CloseAct s (.write (withTask s i { (s.tasks.getD i default) with «at» := 1 }))
  /-- The start of a task its needs made ready that waits for the join of its needs (`EngineWrite.readyJoin`). -/
  | readyJoin (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      (∀ n ∈ (s.tasks.getD i default).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      (stepAt (s.tasks.getD i default) 1).2 = true →
      CloseAct s (.write (withTask s i (joinWaiting (s.tasks.getD i default))))
  /-- A move's move time (`EngineWrite.moved`). -/
  | moved (s : State) (m : Core.Time) : CloseAct s (.write { s with movedAt := m })
  /-- The clear of the handoff of a running task's step its start begins (`EngineWrite.clearHandoff`; `startReady`,
  `workflow/tasks.go:194`; `EnterStep`'s start, `workflow/core_doors.go:220`). -/
  | clearHandoff (s : State) (i : Nat) (rows : List Row) (linked : List PullRequest) : i < s.tasks.length →
      (s.tasks.getD i default).state = TaskRunning → (s.tasks.getD i default).wait ≠ WaitAttestation →
      HandoffCleared s (s.tasks.getD i default).id rows linked → CloseAct s (.write { s with rows, linked })
  /-- The merge forward of a running task's pull request on its entry into its step (`mergeForwardOnEntry`,
  `workflow/merge_forward.go:149-212`, held until the fact gives the issue's hand-offs, `run_end.go:334-344`): the ask,
  its drop or its withdrawal on that pull request (`putPullRequest`), which the loader reads of the task and, where it is
  the issue's own, of the issue (`corerun/workflowcore/load.go:257, 663-665`). -/
  | mergeForward (s : State) (i : Nat) (pm tm : MergeForward) : i < s.tasks.length →
      (s.tasks.getD i default).state = TaskRunning → (s.tasks.getD i default).wait ≠ WaitAttestation →
      CloseAct s (.write (mergeForwarded s i pm tm))
  /-- The stop of a ready task whose first step's role is lost (`EngineWrite.stopTask`): a hold. -/
  | stop (s : State) (i : Nat) : i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      CloseAct s (.write (withTask s i { (s.tasks.getD i default) with state := TaskHeld, wait := "" }))
  /-- The hold of a ready task's first start on the issue's open children (`EngineWrite.childrenHold`): a hold. -/
  | childrenHold (s : State) (i : Nat) (cw : ChildrenWait) (since : Core.Time) (mf : MergeForward) :
      i < s.tasks.length → Unstarted (s.tasks.getD i default) →
      CloseAct s (.write (childrenHeld s i cw since mf))
  /-- The hand-off of a start the fact queued (`Events.Start`, `corerun/workflowcore/events.go:156-192`, from
  `giveStarts`, `workflow/run_end.go:352`): the core's `AwaitAgent`, which holds the start where its agent is busy and
  owes it where it is free. -/
  | handOff (s : State) («at» : Core.Time) (start : Owe) : CloseAct s (.event (NewAwaitAgent «at» start))

/-- Each act of a list is a `CloseAct` of the state it is applied to. -/
def CloseActs (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, a :: acts => CloseAct s a ∧ CloseActs stepFn (applyAct stepFn s a) acts

/-- An act of the close's `AgentAvailable` apply's own end (`Core.SettleFact`, `corerun/workflowcore/workflowcore.go:
159-168`), after every hand-off the fact queued (HeldReleaseFix 216cc20f, `HeldRelease.closeFact`): the start of each
held start it released, which Go writes in that apply (`runStarts`, `corerun/workflowcore/carry.go:1051-1079` at
216cc20f, running each queued start through `start`, `:341-372`, whose waited case is `Engine.StartWaitedStep`,
`:366-370`): a nested `SettleStart` apply, then the run's start (`workflow/steps.go:342-369`), and the run ends its
effects name. That apply queues no hand-off and makes no other write: its releases move no task past its last step (a
release leaves its task running, or verifying at its merge, `Progress.held_releases`), and `Save` queues the ready
starts only of a move into `passed` or `done` (`passedSteps`, `corerun/workflowcore/save.go:231-240, 280-282`), so
`runReady` starts nothing; `HeldRelease.closeFact` (`HeldRelease.lean:73-77` at 216cc20f) ends with the hand-on, no
hand-off after it. The loads inside those applies read the running steps the `AgentAvailable` left: the record's
running steps list each task running at a step that waits for nothing (`pods.RunningColumn`, `pods/pods.go:385-391`),
which a release puts (`rememberRunningAgent`), so no snapshot write. -/
inductive AvailAct : State → Act → Prop
  /-- A run's end (`CloseAct.runEnd`). -/
  | runEnd (s : State) (r : OpenRun) : AvailAct s (.write { s with openRuns := s.openRuns.erase r })
  /-- A released start's run's start (`CloseAct.startRun`). -/
  | startRun (s : State) (r : OpenRun) : AvailAct s (.write { s with openRuns := s.openRuns ++ [r] })
  /-- The nested `SettleStart` apply before a released start's run (`CloseAct.settleStart`). -/
  | settleStart (s : State) («at» : Core.Time) (p : StartPlace) :
      AvailAct s (.event (NewSettleStartAgain «at» p.task p.place p.entry p.role))

/-- An act of the `AgentAvailable` apply's end is one the close admits before it too. -/
theorem AvailAct.closeAct {s : State} {a : Act} (h : AvailAct s a) : CloseAct s a := by
  cases h with
  | runEnd r => exact CloseAct.runEnd s r
  | startRun r => exact CloseAct.startRun s r
  | settleStart at_ p => exact CloseAct.settleStart s at_ p

/-- The hand-off of each start in `hs`, as `HeldRelease.give` makes it (`HeldRelease.lean:62-67` at 216cc20f;
`giveStarts`, `workflow/run_end.go:345-352`): the `SettleStart` of its place, entry 0 and no role, then the start, the
core's `AwaitAgent`. -/
def handActs («at» : Core.Time) (hs : List Owe) : List Act :=
  hs.flatMap fun h => [.event (NewSettleStartAgain «at» h.task h.place 0 ""), .event (NewAwaitAgent «at» h)]

/-- The starts a list of acts hands off, where the list is the hand-offs `handActs at hs` of the starts `hs`. -/
def handOffsOf («at» : Core.Time) : List Act → Option (List Owe)
  | [] => some []
  | .event a :: .event b :: rest =>
    if a = NewSettleStartAgain «at» b.agentStart.task b.agentStart.place 0 "" ∧ b = NewAwaitAgent «at» b.agentStart then
      (handOffsOf «at» rest).map (b.agentStart :: ·)
    else none
  | _ => none

/-- An act that is no hand-off: no `AwaitAgent`. -/
def NotHandOff : Act → Prop
  | .event e => e.kind ≠ EventAwaitAgent
  | .write _ => True

instance (a : Act) : Decidable (NotHandOff a) := by cases a <;> unfold NotHandOff <;> infer_instance

/-- The engine's acts before the close's `AgentAvailable` in Go's order (`HeldRelease.closeFact`,
`HeldRelease.lean:73-77` at 216cc20f; Main's decision of 2026-12-19): the engine's writes, with no hand-off among them,
then the hand-off of each start the fact queued, none interleaved with the writes. -/
def HandOrder («at» : Core.Time) : List Act → Prop
  | [] => True
  | a :: rest => (NotHandOff a ∧ HandOrder «at» rest) ∨ (handOffsOf «at» (a :: rest)).isSome = true

instance handOrderDec («at» : Core.Time) : (mid : List Act) → Decidable (HandOrder «at» mid)
  | [] => inferInstanceAs (Decidable True)
  | a :: rest =>
    have := handOrderDec «at» rest
    inferInstanceAs (Decidable ((NotHandOff a ∧ HandOrder «at» rest) ∨ (handOffsOf «at» (a :: rest)).isSome = true))

/-- The list a `handOffsOf` reads is the hand-offs of the starts it reads. -/
theorem handOffsOf_spec («at» : Core.Time) : ∀ (l : List Act) (hs : List Owe), handOffsOf «at» l = some hs →
    l = handActs «at» hs
  | [], hs, h => by simp only [handOffsOf, Option.some.injEq] at h; subst h; rfl
  | [.event _], _, h => by simp [handOffsOf] at h
  | [.write _], _, h => by simp [handOffsOf] at h
  | .write _ :: _ :: _, _, h => by simp [handOffsOf] at h
  | .event _ :: .write _ :: _, _, h => by simp [handOffsOf] at h
  | .event a :: .event b :: rest, hs, h => by
    simp only [handOffsOf] at h
    split at h
    · next hab =>
      obtain ⟨ha, hb⟩ := hab
      cases hr : handOffsOf «at» rest with
      | none => rw [hr] at h; simp at h
      | some hs' =>
        rw [hr] at h
        simp only [Option.map_some, Option.some.injEq] at h
        subst h
        rw [handOffsOf_spec «at» rest hs' hr]
        simp only [handActs, List.flatMap_cons]
        rw [← ha, ← hb]
        rfl
    · simp at h

/-- A list in Go's order is its writes, then the hand-offs of the starts it queued. -/
theorem HandOrder.split {«at» : Core.Time} : ∀ {mid : List Act}, HandOrder «at» mid →
    ∃ writes hs, mid = writes ++ handActs «at» hs ∧ ∀ a ∈ writes, NotHandOff a
  | [], _ => ⟨[], [], rfl, fun _ h => absurd h List.not_mem_nil⟩
  | a :: rest, h => by
    rcases h with ⟨ha, hr⟩ | hsome
    · obtain ⟨writes, hs, he, hw⟩ := HandOrder.split hr
      refine ⟨a :: writes, hs, by rw [he]; rfl, fun b hb => ?_⟩
      rcases List.mem_cons.mp hb with rfl | hb
      · exact ha
      · exact hw b hb
    · cases hh : handOffsOf «at» (a :: rest) with
      | none => rw [hh] at hsome; simp at hsome
      | some hs => exact ⟨[], hs, handOffsOf_spec «at» _ hs hh, fun _ h => absurd h List.not_mem_nil⟩

/-- The close of a fact, in the order Go runs it with LEGION's fix of the held start (HeldReleaseFix 216cc20f,
`HeldRelease.closeFact`, `HeldRelease.lean:58-77`; Main's decisions of 2026-12-19; main's order, `run_end.go:125-144` at
main 6ad3bb3e): the core's `Settle`, the engine's acts `mid` (`CloseAct`: the engine's writes, then the hand-off of
every start the fact queued, `HandOrder`), `AgentAvailable` at the issue's generation after every hand-off, then the
engine's acts `post` (`AvailAct`: that apply's own end). The starts the fact owes the core are all given before the
`AgentAvailable` (`Progress.CloseOK`). Before `post` this is `HeldRelease.closeFact` with the same writes and hand-offs
(`HeldBridge.close_eq_heldRelease`, `ProgressHeldBridge.lean`). -/
def closeFact (stepFn : State → Event → State × List Effect) (s : State) («at» : Core.Time) (mid post : List Act) :
    State :=
  let s1 := (stepFn s (NewSettle «at»)).1
  runActs stepFn (stepFn (runActs stepFn s1 mid) (NewAgentAvailable «at» s1.generation)).1 post

/-- One fact: its acts, then its close with the engine's acts `mid` and `post` inside it. -/
def factOf (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) («at» : Core.Time)
    (mid post : List Act) : State :=
  closeFact stepFn (runActs stepFn s acts) «at» mid post

/-- A run of facts, each its acts, the time of its close and the engine's acts inside its close, before and after its
`AgentAvailable`. -/
def runFacts (stepFn : State → Event → State × List Effect) (s : State) :
    List (List Act × Core.Time × List Act × List Act) → State
  | [] => s
  | (acts, «at», mid, post) :: facts => runFacts stepFn (factOf stepFn s acts «at» mid post) facts

end Progress
end Workflow
