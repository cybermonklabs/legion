import Cores.Workflow.Step
import Cores.Workflow.PullHeadRules
import Cores.Workflow.ReviewHandler
import Cores.Workflow.VersionRules

/-!
# The engine's fact over one issue, as the runner applies it

INFRA-6532. A **fact** is what the engine applies to one issue in one transaction (shared by the progress guarantee,
`Progress.lean`, and the no-obsolete-hold invariant). Go loads the core's `State` from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:40`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`), so the next event reads the state the core left with the engine's writes. A fact
is, in order:

1. its **acts**: the engine's writes (`EngineWrite`) and the core's events, as the fact's handlers make them;
2. its **close**, as Go runs it with LEGION's fix of the held start (HeldReleaseFix 216cc20f on #10082's line,
   `HeldRelease.closeFact`, `HeldRelease.lean`: the hand-on after every hand-off, main's order, `workflow/run_end.go:125-144`
   at main 6ad3bb3e, `handOnAgents` after the settle's starts). `Engine.SettleFact` (`workflow/run_end.go:161-197` at
   #10082's head 0d2156a2) applies the core's `Settle` (`Events.Settle`, `corerun/workflowcore/events.go:65-81`) and
   gives the fact's hand-offs (`giveStarts`, `run_end.go:184, 194, 331-366`); the fix gives them before the
   `AgentAvailable` (`events.go:77` at 0d2156a2, the REGRESSION `origin/infra-6532/held-release-test-10082` 31b64a10
   found against main's 29a37362; `ProgressCloseActs.lean` plants that order and refutes it):
   - the core's `Settle`, applied as its own runner apply (`corerun/workflowcore/events.go:68-87` at daemon-cutover
     8ddf85a2, from `workflow/run_end.go:121-165`);
   - that apply's end (`Core.SettleFact`, `corerun/workflowcore/workflowcore.go:155-164`): the starts its effects queued
     (`runStarts`: a nested `SettleStart`, then `record.StartRun`; the run ends its `end_step`s name) and the engine's
     start of each task the `Settle` made ready (`runReady`, `carry.go:708-724`, through `Engine.StartReady` and
     `startReady`, `workflow/tasks.go:96`: the task moves to its first step and its start is queued, `handOff`,
     `workflow/effects_tasks.go:83-93` at 0d2156a2); then each queued hand-off, a `SettleStart` of its place with entry 0
     and no role, then the core's `AwaitAgent` (`giveStarts`, `run_end.go:346-352` at 0d2156a2; `HeldRelease.give`):
     the acts `CloseAct` names;
   - then `AgentAvailable` at the issue's generation, as its own runner apply, after every hand-off;
   - then that apply's own end: Go ends it as it ends every runner apply (`Core.SettleFact`), whose `runStarts` start
     each held start the hand-on released, a nested `SettleStart` then the run's start
     (`corerun/workflowcore/carry.go:1051-1079` at 216cc20f, each queued start through `start`, `:341-372`, whose
     waited case is `Engine.StartWaitedStep`, `:366-370`; `workflow/steps.go:342-369`): the acts `post`, each an
     `AvailAct`. They are this fact's close (`closeFact`), as G1On10082's copy has them (`origin/infra-6532/g1-on-head`
     124b950f, `post`, `AvailAct`; Main's option (a) of 2026-12-19).

Citations are at daemon-cutover 8ddf85a2 (`packages/daemon/internal/`), and the engine's writes (`EngineWrite`,
`CloseAct`) at daemon-cutover 1f57adef, from the audit of every engine write there (`local-notes/engine-writes-1f57.md`
in the coordinator's session folder, 2026-12-18), where they do not say. Main decided this shape on 2026-12-18 (option
(a): a guarantee over a fact the runner does not apply proves nothing about the runner) and its order on 2026-12-19 (the
guarantee is stated at a fact's close over Go's acts, in the order of LEGION's fix of the held start); LEGION agreed the
guarantee's fact on 2026-12-17 22:45Z as the event, then `Settle`, then `AgentAvailable`, which this shape refines with
the writes the runner makes between and after them.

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

/-- Where a task's passed head has been recorded: its steps passed, or its line has a place whose pass records the
head and it stands past every such place (`passAttested`: a step of the type implementation where the task implements,
else a step place, neither the retro nor the merge). -/
def HeadRecordedAt (t : Task) : Prop :=
  let R (j : Nat) : Prop :=
    (implements t = true → (t.line.getD j default).implements = true) ∧
      (implements t = false → ((t.line.getD j default).phase != Retro &&
        (t.line.getD j default).phase != Merging) = true)
  stepsPassed t = true ∨ ((∃ j < t.line.length, R j) ∧ ∀ j < t.line.length, R j → j + 1 < t.«at».toNatClampNeg)

/-- A running task at place 1 has recorded no head. -/
theorem not_headRecordedAt_one (t : Task) (hs : t.state = TaskRunning) (h1 : t.«at» = 1) : ¬ HeadRecordedAt t := by
  rintro (h | ⟨⟨j, hj, hr⟩, hall⟩)
  · simp [stepsPassed, hs, TaskRunning, TaskPassed, TaskVerifying, TaskDone] at h
  · have h2 := hall j hj hr
    have h3 : (1 : Int64).toNatClampNeg = 1 := by decide
    rw [h1, h3] at h2
    omega

/-- The phase of the step a task stands at. -/
def phaseAt (t : Task) : Phase := (stepAt t t.«at»).1.phase

/-- R7 and INFRA-6532 R7's `step` row: the core owes the start of the task's step at its place (`owe`,
`Stepping.lean:343-350`); the owe stays in `owed` until its delivery, the report of its run, or its withdrawal. -/
def StartOwed (s : State) (t : Task) : Prop := ∃ o ∈ s.owed, o.task = t.id ∧ o.place = t.«at»

instance (s : State) (t : Task) : Decidable (StartOwed s t) := by unfold StartOwed; infer_instance

/-- R24: the read of the task's own head is due and the core asks it (`queueAttestationRead`, `Attest.lean`): its
needs are done, no read of its own current head stands for the inputs it needs now (`readStands`, main's `ReadStands`
at cybermonklabs/legion#9982 22fa0ba1, as `GateRules.ReadDue` reads it), and a run of the current generation stands at
its place, whose entry the read names. -/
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

/-- G17. The run `r` is over for the engine to end: it is of another generation, or no task of its id stands idle at a
step at its place unowed. The core's `runOver` ends a run whose task stands at no step there, place 0 included
(`stepStanding`, `Step.lean:869-887`), and the engine ends the run the core's `end_step` names (`record.EndRun` through
the `EndRun` door, `workflow/run_end.go:580-596`, `corerun/workflowcore/carry.go:478-499`, at daemon-cutover
1f57adef). -/
def RunOver (s : State) (r : OpenRun) : Prop :=
  r.generation ≠ s.generation ∨
    ∀ t ∈ s.tasks, t.id = r.task → Idle t → t.«at» = r.place → (stepAt t t.«at»).2 = true → StartOwed s t

/-- A pull request merged to main: merged, and not into another issue's branch (`record.IssueMerged`,
`record/store_pull_request_readers.go:161-171` at daemon-cutover 1f57adef). -/
def MergedToMain (state : String) (intoBase : Bool) : Prop := state = PullRequestMerged ∧ intoBase = false

/-- The task at index `i`. -/
abbrev taskAt (s : State) (i : Nat) : Task := s.tasks.getD i default

/-- G3. GitHub's state, as the engine writes it into the record (daemon-cutover 1f57adef): the own pull request, the
linked ones, the review decisions on the rows and each task's own pull request. Only a merge to main is monotone: a
merge into another issue's branch can give way to a later open pull request of the branch
(`record/store_pull_request_readers.go:106-184`). A row is kept by its key, not its index (the loader reads a row only
where it holds something, `corerun/workflowcore/load.go:482-491`, so a decision can add or drop one), and only its
decision changes (refusals `workflow/review.go:1140-1155`; decisions `:1189-1192`, `:1203-1229`; deferrals
`deferred_review.go:80-88`; told marks `review.go:1867-1877`). An unmerged pull request's fields may empty
(`ClearEarlierRunPullRequest`, `pullrequest.go:1751-1766`; `links.go:193`). -/
def GitHubWrite (s s' : State) : Prop :=
  (MergedToMain s.pullRequest.state s.pullRequest.mergedIntoIssueBase →
     MergedToMain s'.pullRequest.state s'.pullRequest.mergedIntoIssueBase) ∧
  (∀ task place role, rowAt s'.rows task place role =
     { rowAt s.rows task place role with decision := (rowAt s'.rows task place role).decision }) ∧
  s'.tasks.length = s.tasks.length ∧
  (∀ k, k < s.tasks.length →
     taskAt s' k = { taskAt s k with pullState := (taskAt s' k).pullState, pullHead := (taskAt s' k).pullHead,
                                     pullMergeForward := (taskAt s' k).pullMergeForward,
                                     pullMergedIntoIssueBase := (taskAt s' k).pullMergedIntoIssueBase } ∧
     (MergedToMain (taskAt s k).pullState (taskAt s k).pullMergedIntoIssueBase →
        MergedToMain (taskAt s' k).pullState (taskAt s' k).pullMergedIntoIssueBase)) ∧
  s' = { s with pullRequest := s'.pullRequest, linked := s'.linked, rows := s'.rows, tasks := s'.tasks }

/-- G3's own pull request as the record holds it. Its state is one the record writes (`record.PullRequestState`,
`record/record_pull_request.go:420-426`, or `""` where no row stands). While a task runs at its merge, the issue's own
pull request is that task's (`OneMerge`: one task merges), and a recorded one stays recorded: LEGION's ruling of
2026-12-19 05:29:34Z on `earlierRunChange` (`workflow/pullrequest.go:1750-1785`), whose clear never deletes the own pull
request's row of a task standing at its merge (`OwnPullChange.own_row_kept`, `ownAtMerge`). -/
def GitHubKeepsOwn (s s' : State) : Prop :=
  (s'.pullRequest.state = "" ∨ s'.pullRequest.state = PullRequestOpen ∨ s'.pullRequest.state = PullRequestMerged ∨
     s'.pullRequest.state = PullRequestClosed) ∧
  ((∃ t ∈ s.tasks, t.state = TaskRunning ∧ phaseAt t = Merging) → s.pullRequest.state ≠ "" →
     s'.pullRequest.state ≠ "")

instance (s s' : State) : Decidable (GitHubKeepsOwn s s') := by unfold GitHubKeepsOwn; infer_instance

/-- A write that leaves the own pull request recorded keeps it as the record holds it. -/
theorem gitHubKeepsOwn_of_recorded {s s' : State}
    (h : s'.pullRequest.state = PullRequestOpen ∨ s'.pullRequest.state = PullRequestMerged ∨
      s'.pullRequest.state = PullRequestClosed) : GitHubKeepsOwn s s' :=
  ⟨Or.inr h, fun _ _ => by rcases h with h | h | h <;> rw [h] <;> decide⟩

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
into another issue's branch; one merged into another issue's branch before and to main now is newly merged to main),
each task that runs at its merge waiting for nothing, at that place. -/
def mergeTakes (s : State) (pr : PullRequest) : List (String × Int64) :=
  if ¬ (s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = false) ∧
      pr.state = PullRequestMerged ∧ pr.mergedIntoIssueBase = false then
    (s.tasks.filter fun t => t.state == TaskRunning && t.wait == "" && phaseAt t == Merging).map fun t => (t.id, t.«at»)
  else []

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
      t' = { t with passedHeadOnMain := t'.passedHeadOnMain } ∧ (t.passedHeadOnMain = true → t'.passedHeadOnMain = true)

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

/-- The starts a tree clear's member is owed in the re-admission's own event (PR-9, member scope, LEGION 2026-12-18
23:37Z): each task that runs at a step waiting for nothing, with no owe and no open run at its place. -/
def memberStarts (s : State) : List (String × Int64) :=
  (s.tasks.filter fun t =>
    t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).2 && !decide (StartOwed s t) &&
      !decide (OpenRunAt s t)).map fun t => (t.id, t.«at»)

/-- Every effect a step mints has an id above 0: the store's `check (id > 0)` on the effects the runner keeps. -/
def IdsPositive (effects : List Effect) : Prop := ∀ f ∈ effects, 0 < f.id

/-- A task state the loader gives outside a hold: running, passed, verifying or done. The loader maps each record
state of a task to one of the core's states (`corerun/workflowcore/line.go:191-224`: waiting and running to running,
passed, verifying, done and left to done, and the holds), and `NoHolds` excludes the holds; no record state loads as
another (`""` is no state the loader writes). -/
def LoadedState (t : Task) : Prop :=
  t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone

instance (t : Task) : Decidable (LoadedState t) := by unfold LoadedState; infer_instance

/-! ## What the engine's writes write (daemon-cutover 1f57adef) -/

/-- The record's running steps after a write that rewrites them (`putScope`/`putScopeAt`, which write the issue's
running column, `workflow/line.go:559-563`), or left as they were. -/
def Snap (s' : State) (ra old : List AgentOccupant) : Prop := ra = old ∨ SnapshotOf s' ra

/-- The row `row` written at its key in place of the row the record held there, and no row where `row` holds nothing
the loader reads (`corerun/workflowcore/load.go:482-491`: the loader drops a row equal to the empty row of its key). -/
def putFresh (rows : List Row) (row : Row) : List Row :=
  let rest := rows.filter fun r => !(r.task == row.task && r.place == row.place && r.role == row.role)
  if row == { (default : Row) with task := row.task, place := row.place, role := row.role } then rest
  else putRow rest row

/-- The row holds a handoff (`handoffOf(row) != phaseHandoff{}`, `workflow/effects_handoffs.go:40, 95-113`): its
commit, record, version, report, session, verdict, summary, decision or completion. -/
def handoffHeld (row : Row) : Bool :=
  row.commit != "" || row.record != "" || row.version != 0 || row.report != "" || row.session != "" ||
    row.verdict != "" || row.summary != "" || row.decision != default || row.completed != 0

/-- G13. Go's `clearHandoff` (`workflow/effects_handoffs.go:26-51`) on the task at index `i` where it now stands, for
the role of its step: nothing for no role or the architect (`:27-29`); the reviewer's start empties the decisions of
the linked pull requests (`clearLinkedDecisions`, `:30-34`, `:56-85`); a row holding no handoff is not written
(`:40-42`); else the handoff is emptied, the claim and the reviewed commit kept, the review history filled for an issue
whose key makes claims (`:43-49`, `reviewHistoryRow`, `review_round.go:104-118`; the copy's `reviewHistory`).
[INFERENCE: `phaseRowOn` reads the row of the task's place where it stands; a role's row of no step is `rowWrite`'s.] -/
def clearHandoff (s : State) (i : Nat) : State :=
  let t := taskAt s i
  let role := (stepAt t t.«at»).1.role
  if role == "" || role == Architect then s
  else
    let linked := if role == Reviewer then withoutLinkedDecisions s.linked else s.linked
    let old := rowAt s.rows t.id t.«at» role
    if !handoffHeld old then { s with linked }
    else
      let reviews := if isIssueKey s.issue then reviewHistory s t old role else old.reviews
      let row : Row := { (default : Row) with
        task := t.id, place := t.«at», role, claim := old.claim, reviewedHead := old.reviewedHead, reviews }
      { s with linked, rows := putFresh s.rows row }

/-- The rows but the owner's sign-off at the acceptance place `place` of task `task`: `StartRun`'s `cleared_sign_off`
(`record/step_starts.go:609-611`) and `TakeSignOff` (`:925-949`) delete it, and the loader reads a sign-off as the row
of that place (`signOffRows`, `corerun/workflowcore/load.go:499-510`). -/
def withoutSignOffAt (s : State) (task : String) (place : Int64) : List Row :=
  s.rows.filter fun w =>
    !(w.task == task && w.place == place && (stepAt (taskOf s.tasks task).1 place).1.phase == Accepting)

/-- G11. The row the loader reads of the owner's sign-off of the task at index `i`, at its acceptance place: completed
at the first moment a sign-off of the generation holds, else at `c` (`signOffRows`, `load.go:499-510`;
`MarkSignedOff`, `record/step_starts.go:862-876`). -/
def signOffRow (s : State) (i : Nat) (c : Core.Time) : Row :=
  let t := taskAt s i
  let role := (stepAt t t.«at»).1.role
  let held := (rowAt s.rows t.id t.«at» role).completed
  { (default : Row) with task := t.id, place := t.«at», role, completed := if held ≠ 0 then held else c }

/-- G2. The merges a fall of the close hold leaves the fact to take: where the own pull request merged to main, each
task running at its merge waiting for nothing (`judgeMergeWait` → `closeAwaitingMerge` → `closeMerged` → `takeMerge`,
`workflow/linger.go:847-965`, `pullrequest.go:1498-1557`; at the boot `sweepMerged`, `resume.go:474-504`). -/
def closeTakes (s : State) : List (String × Int64) :=
  if s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = false then
    (s.tasks.filter fun t => t.state == TaskRunning && t.wait == "" && phaseAt t == Merging).map fun t => (t.id, t.«at»)
  else []

/-- W3. The state the engine's move of the task at index `i` to `t` leaves (`arrive`,
`workflow/engine_transition.go:381-510`; `record.MoveTask`, `record/plan.go:1673-1750`): the task written; on the
verifying branch the merger's completion owed or not (`mergedEntry`, `workflow/next_change.go:697-705`, from
`enterVerifying`, `close_wait.go:506-525`); where it now runs at a step, the handoff of that step's role cleared
(`startMove`, `engine_phase_start.go:134`; `startReady`, `workflow/tasks.go:194`; G13). -/
def moveWrite (s : State) (i : Nat) (t : Task) (merger : Bool) : State :=
  let s1 := withTask s i t
  let s2 := if t.state = TaskVerifying then { s1 with mergerOwed := merger } else s1
  if t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true then clearHandoff s2 i else s2

/-- The engine moves a task back or where it stands, or one place on from a step that attests nothing (SelfCovStep's
narrowing, ProgressProof 2026-12-18). Every move of the engine's is a row of its walk's table (`Walk.row`,
`workflow/line.go:696-712`): the gate's opening from admitted, place 0, to place 1, a step's move on to the next place,
the last step of a line with no merge done at its own place, the merge's two rows and verifying's close at the merge,
and every return and backward row to an earlier place (`TableOf`, `workflow/table.go:145-193`; `StoredTableOf`,
`:201-232`). Its moves at daemon-cutover 1f57adef:
- `transition` (`engine_transition.go:268`, `arrive` `:381-400`, `moveTask` `:398`): the sign-off on from the
  acceptance (`engine_acceptance.go:320`), which attests nothing (`record.AttestingStep` excludes it,
  `record/attestations.go:17-20`); a backward move (`engine_backward.go:226`); the merge's take at the merge
  (`pullrequest.go:1556`); the gate (`engine_phase_start.go:436`, unreachable: the first step writes plan rows);
- `arrive`'s other callers: an input back to its implementation step (`attestation.go:326`), verifying at the merge
  (`close_wait.go:515`), the close where the task stands (`close_wait.go:1473`), a ready task's first step from no act
  (`tasks.go:185`);
- `moveTask`'s direct callers: done where it stands (`attestation.go:148`), each task of a leave where it stands
  (`linger.go:461`), a lingering tree's merge done at the merge (`pullrequest.go:1596`, guarded at `:1592`;
  `close_wait.go:1495`), the first step from no act (`tasks.go:237`; `plan_stop.go:519`).
The moves this excludes are none of `engineMove`'s: the review's approval, one place on from a review that attests
(`review.go:1775`), is the review writes' own move (`reviewHandler`, `roundSettle`); the moves into a hold
(`awaiting_children.go:486`, `plan_stop.go:89`, `engine_acceptance.go:429`) and out of a children wait
(`awaiting_children.go:1060`) are `NoHolds`'s; the core's own move that the `EnterStep` door writes
(`core_doors.go:239`) is the core event's. -/
def EngineMoveAhead (old t : Task) : Prop :=
  t.«at» ≤ old.«at» ∨ t.«at» = old.«at» + 1 ∧ (stepAt old old.«at»).1.attests = false

/-- G9. A ready task: it waits at no act, each need is done as the engine reads it, its line has a first step, and its
run has plan rows (`startReady`, `workflow/tasks.go:97-105`: no start where the run has no plan rows, `stored == nil`,
whose one task the loader reads with no id, `noPlanTask`, `corerun/workflowcore/load.go:226-234`; `needsDone`
`:16-23`, a need done or passed on an attesting plan; `:157-160` refuses a line with no first step). -/
def ReadyAt (s : State) (i : Nat) : Prop :=
  i < s.tasks.length ∧ Unstarted (taskAt s i) ∧ (taskAt s i).id ≠ "" ∧
    (∀ n ∈ (taskAt s i).needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) ∧ (stepAt (taskAt s i) 1).2 = true

/-- G9. The start of a ready task that joins its needs (`startReady` → `arrive` → `moveTask`,
`workflow/line.go:532-546`: a start from waiting where `joinsNeeds`, `:617-619`, writes `WaitForJoin`, which raises the
join attempt, `record/plan_tasks.go:245-259`; `startWith` → `waitForJoin` queues the join's row,
`workflow/effects_starts.go:137-138, 208-219`, so the loader reads it queued, `load.go:242-248`,
`record/store_outbox_readers.go:255-267`), then the handoff cleared (`tasks.go:194`). LEGION's core-start rule of
2026-12-18 16:53Z (`origin/infra-6532/several-merges` b1980c61, `Step.lean` `startOne`): a start puts the task at place
1, running, waiting for its join, its join attempt raised, its pass kept. -/
def joinStart (s : State) (i : Nat) : State :=
  clearHandoff (withTask s i { taskAt s i with
    «at» := 1, wait := WaitJoin, joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) i

/-- W4. The start of a ready task that waits for nothing: the engine's move to its first step (`moveWrite`), its
handoff cleared. -/
def readyWrite (s : State) (i : Nat) : State :=
  moveWrite s i { taskAt s i with «at» := 1, joinUnqueued := false } false

/-- G10. The line of the retro beside the merge: a line that merges drops its retro before the merge
(`corerun/workflowcore/line.go:39-42`). -/
def besideMerge (line : List LineStep) : List LineStep :=
  if line.any (fun st => st.phase == Merging) then line.filter (fun st => st.phase != Retro) else line

/-- G16. The role's entry raised to `entry` where it is above (`entries`, `load.go:571-596`). -/
def raiseEntry (entries : List RoleEntry) (role : String) (entry : Int64) : List RoleEntry :=
  if entry ≤ roleEntry entries role then entries
  else put entries { role, entry } fun x y => compare x.role y.role

/-- G16. The run the loader reads at its task, place and role: the latest entry run, or an entry-0 run at the place its
task stands at, in place of any other there (`runs`, `load.go:512-565`). -/
def putEntryRun (runs : List Run) (run : Run) : List Run :=
  putRun (runs.filter fun u => !(u.task == run.task && u.place == run.place && u.role == run.role)) run

/-- G16. The state a run's start leaves: the open run; the run among the generation's runs where the loader reads it
(an entry-0 run only at the place its task stands at, `load.go:539-548`); the role's entry raised (`load.go:571-596`);
and `rows` (`StartRows`). -/
def startWrite (s : State) (r : OpenRun) (run : Run) (rows : List Row) : State :=
  { s with openRuns := s.openRuns ++ [r],
           runs := if r.entry = 0 ∧ ¬ (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place) then s.runs
             else putEntryRun s.runs run,
           entries := if r.entry = 0 then s.entries else raiseEntry s.entries r.role r.entry,
           rows }

/-- G16, G13. The rows a run's start leaves: the owner's sign-off at its place deleted
(`record/step_starts.go:609-611`), and, for a worker's start whose step has no row of its own yet (`NoRowOfTheStep`),
the step's first row: no handoff, a claim, reviewed commit and history the role's other rows give (`stepRunRow`,
`workflow/effects_handoffs.go:368-400`). A step whose row stands is not written (`RowNow`, `:373-374`); a role's row
of no step moved to the step is `rowWrite`'s. -/
def StartRows (s : State) (r : OpenRun) (rows : List Row) : Prop :=
  rows = withoutSignOffAt s r.task r.place ∨
    (0 < r.entry ∧ (rowOf s.rows r.task r.place r.role).2 = false ∧
      ∃ (claim reviewedHead : String) (reviews : List ReviewRead),
        rows = putFresh (withoutSignOffAt s r.task r.place)
          { (default : Row) with task := r.task, place := r.place, role := r.role, claim, reviewedHead, reviews })

/-- G16. A run's start is of its step's role: `record.StartRun` writes the role the run's step runs as, the step of
its task at its place, read from the plan rows in force at the start by the store's function of the rule `PlaceRole`
states (`step_run_role`, `record/step_starts.go:547-555`), which no write changes after; the core reads it as the open
run's role (`openRunOf`, `corerun/workflowcore/settle_inputs.go:69-70`). -/
def StartsStep (s : State) (r : OpenRun) : Prop :=
  ∀ t ∈ s.tasks, t.id = r.task → (stepAt t r.place).1.role = r.role

instance (s : State) (r : OpenRun) : Decidable (StartsStep s r) := by unfold StartsStep; infer_instance

/-- P1. A run's start opens no second run of its task, place and role in the issue's generation. Go holds one open
run per place: the unique index `step_starts_open_run` on `(issue, task, kind, place) where run = 'open'`
(`store/migrations/20261207052831_step_runs.up.sql:578`) refuses the insert of `insertRun`
(`record/step_starts.go:581-630`) where an open run of the place stands, and a start first ends the place's run that
is over (`StartRun`'s doc, `record/step_starts.go:556-561`). -/
def StartRunApart (s : State) (r : OpenRun) : Prop :=
  ∀ o ∈ s.openRuns, o.generation = s.generation → ¬ (o.task = r.task ∧ o.place = r.place ∧ o.role = r.role)

instance (s : State) (r : OpenRun) : Decidable (StartRunApart s r) := by unfold StartRunApart; infer_instance

/-- G21, R11. `MovePhaseToStep` (`record/store_phases.go:262-271`, from `stepRunRow`,
`workflow/effects_handoffs.go:363-367`): one role's row of no step becomes the row of one step, so it stops standing
for the role's other places (`load.go:462-473`). [INFERENCE: only legacy rows hold no step.] -/
def RowsMovedToStep (rows rows' : List Row) : Prop :=
  rows'.Sublist rows ∧ ∃ (task : String) (place : Int64) (role : String),
    (rowOf rows' task place role).2 = true ∧ ∀ w ∈ rows, w ∉ rows' → w.role = role

/-- G21, R8. One row's handoff cleared, claim and reviewed commit kept (`clearHandoff`,
`workflow/effects_handoffs.go:26-51`, from the cutover repair `oweCutoverMerger`, `cutover_merger_repair.go:180-186`). -/
def HandoffCleared (s : State) (rows' : List Row) : Prop :=
  ∃ (task : String) (place : Int64) (role : String) (reviews : List ReviewRead),
    rows' = putFresh s.rows { (default : Row) with
      task, place, role, claim := (rowAt s.rows task place role).claim,
      reviewedHead := (rowAt s.rows task place role).reviewedHead, reviews }

/-- G22. The rows a version of the plan leaves: each stands at a step of a task of the version, and a task the version
keeps on the same line keeps its rows (`DeleteTasks`, `workflow/plan_given.go:528`; the loader reads a row only at a
place of its task's line, `load.go:449-460`; a role's row of no step stands at each place of the role,
`:462-473`). -/
def RowsOnLines (s : State) (tasks : List Task) (rows : List Row) : Prop :=
  (∀ w ∈ rows, ∃ t ∈ tasks, t.id = w.task ∧ (stepAt t w.place).2 = true) ∧
    ∀ w ∈ s.rows, (∃ t ∈ tasks, t.id = w.task ∧ ∃ u ∈ s.tasks, u.id = t.id ∧ u.line = t.line) → w ∈ rows

/-- G23. The one task the loader reads for a run with no plan rows: id "", today's line, the place of the issue's
phase on it (0 at admitted), its state from the issue's own state (`corerun/workflowcore/line.go:30-33, 191-244`;
`load.go:226-236`: nothing else of it is read). -/
def noPlanTask (state : TaskState) («at» : Int64) (line : List LineStep) : Task :=
  { (default : Task) with id := "", line, «at», state, wait := "" }

/-- **Plan contract (L)** (ProgressProof 2026-12-19, for `JoinedHeadKept`): each step of `u`'s line that runs as
implementing implements. Only Legion's implementer runs as implementing (`plan.RunsAs` reads the role's name alone,
`plan/plan.go:554-561`), it is of the type implementation (`builtinRoles`, `plan.go:506-511`), no deployment or plan
takes its name (`plan.IsLegionName`), and the adapter marks a step of the type implementation at a step place as
implementing (`corerun/workflowcore/line.go:172-174`; a deployment's coder before the implementer is of that type
too, `workflow/engine_transition.go:126-131`). So a task with no implementer stands at no implementing step. Its Go
test is `TestAnImplementingStepIsAnImplementation` (`plan/plan_test.go`); the route showing it matters is
`JoinedHead.implementingQuiet_breaks` (`ProgressJoinedHead.lean`). -/
def ImplementingImplements (u : Task) : Prop := ∀ step ∈ u.line, step.phase = Implementing → step.implements = true

instance (u : Task) : Decidable (ImplementingImplements u) := by unfold ImplementingImplements; infer_instance

/-- **Plan contract (L)** (ProgressProof 2026-12-20, for `JoinedHeadKept`): each step of `u`'s line that attests
stands at a step place, that is, is neither the retro nor the merge. The loader reads a step as attesting only at a
step place: `lineSteps` (`corerun/workflowcore/line.go:160-180` at main e3ffe20c) sets `Attests` only where
`tp.Kind == record.PlaceStep && found` (`:175-176`), from `record.AttestingStep` (`record/attestations.go:18`), so a
retro or merge place never attests. Only a version writes a line, so the writes that write lines carry it, as they
carry `ImplementingImplements`. The field reads it where a task attests an input at its place: rule 14c then judges
the report (`AttestRules.attestCode` reads `isStepPlace`) instead of returning before it, and refuses the report of a
task that waits for its attestation. Its Go tests: the merge half is `TestTheLoaderKeepsTheMergeContract`
(`corerun/workflowcore/merge_contract_test.go:161`, its check `unattesting`, `:124-126`); the retro half's Go test is
pending (ContractTests, `infra-6532/progress-contract-tests`). -/
def AttestsAtSteps (u : Task) : Prop :=
  ∀ step ∈ u.line, step.attests = true → step.phase ≠ Retro ∧ step.phase ≠ Merging

instance (u : Task) : Decidable (AttestsAtSteps u) := by unfold AttestsAtSteps; infer_instance

/-- G23, G25. The rows of a cleared generation: every handoff, decision, reviewed commit and history emptied
(`runStatements`, `record/store_generation.go:333-404`; the sign-offs of the generation left are no rows,
`load.go:504`), and the completion reset to the zero time with them (LEGION 2026-12-19 09:35:20Z, (2'), in
MergeClosedPull's after-cutover pull request: the phases update sets `completed_at = default` beside
`decision = null`, `record/store_generation.go:424` at `infra-6532/merge-closed-pull-go` 88ffa61d). -/
def ClearedRows (rows : List Row) : Prop :=
  ∀ w ∈ rows, w.commit = "" ∧ w.verdict = "" ∧ w.summary = "" ∧ w.record = "" ∧ w.version = 0 ∧ w.report = "" ∧
    w.session = "" ∧ w.decision = default ∧ w.reviewedHead = "" ∧ w.reviews = [] ∧ w.completed = 0

/-- G23, G25. A pull request across a clear: one not open is deleted; an open one keeps its state and head, its merge
forward, review decision and checks emptied (`clearPullRequests`, `record/store_generation.go:245-249`; `:356-358`). -/
def PullCleared (p p' : PullRequest) : Prop :=
  p' = default ∨ p.state = PullRequestOpen ∧
    p' = { p with mergeForward := default, decision := default, checks := p'.checks, headChecks := p'.headChecks }

/-- A task stands at its merge: it runs there (`OwnPullChange.awaitsMergeAt` with no hold, which `NoHolds` excludes). -/
def StandsAtMerge (t : Task) : Prop := t.state = TaskRunning ∧ phaseAt t = Merging

instance (t : Task) : Decidable (StandsAtMerge t) := by unfold StandsAtMerge; infer_instance

/-- G23, G25. The issue's pull requests across a clear. The own pull request's row of a task standing at its merge is
kept as an open one is (LEGION 2026-12-19 09:35:20Z, (A), in MergeClosedPull's after-cutover pull request: the
clear keeps the own pull request of each member standing in merging, whatever its state, `keptAtMerge` and `keptSQL`,
`record/store_generation.go:259-263, 467-483` at `infra-6532/merge-closed-pull-go` 88ffa61d); any other is
`PullCleared`. A close
held stays held: the links that hold it are the open rows, which the clear keeps, the links refused as unserved or
unreadable, and the links whose read is owed (`setHolds`, `workflow/links.go:676-716`); the rows the clear deletes are
merged or closed, which hold nothing (`:682-687`). -/
def ClearedPulls (s s' : State) : Prop :=
  ((∃ t ∈ s.tasks, StandsAtMerge t) ∧
      s'.pullRequest = { s.pullRequest with mergeForward := default, decision := default,
                                            checks := s'.pullRequest.checks, headChecks := s'.pullRequest.headChecks } ∨
    ¬ (∃ t ∈ s.tasks, StandsAtMerge t) ∧ PullCleared s.pullRequest s'.pullRequest) ∧
    (∀ p' ∈ s'.linked, ∃ p ∈ s.linked, p' = { p with decision := p'.decision, mergeForward := p'.mergeForward,
                                                     checks := p'.checks, headChecks := p'.headChecks }) ∧
    (s.closeHeld = true → s'.closeHeld = true)

/-- G25. A task's own pull request across a clear: emptied, or open (or the own pull request of a task standing at its
merge, LEGION 2026-12-19 09:35:20Z (A)) with its merge forward emptied. -/
def TaskPullCleared (t t' : Task) : Prop :=
  t' = { t with pullState := "", pullHead := "", pullMergeForward := default, pullMergedIntoIssueBase := false } ∨
    (t.pullState = PullRequestOpen ∨ StandsAtMerge t) ∧ t' = { t with pullMergeForward := default }

/-- G23, G24. The open runs, of every generation, read again on the new generation's lines: each keeps its generation,
role, claim and entry, its task and place mapped through the lines in force, and whether its retro is open
(`openRunOf`, `corerun/workflowcore/settle_inputs.go:57-87`). -/
def OpenRunsRemapped (rs rs' : List OpenRun) : Prop :=
  rs'.length = rs.length ∧ ∀ k, k < rs.length →
    rs'.getD k default = { rs.getD k default with task := (rs'.getD k default).task,
                                                  place := (rs'.getD k default).place,
                                                  retroOpen := (rs'.getD k default).retroOpen }

/-- G23, G24. Whether the new generation carries a task running at `place` (`task`, `place`): an open run or an owe of
the old generation there has something left to carry. -/
def Carries (s' : State) (task : String) (place : Int64) : Bool :=
  s'.tasks.any fun t => t.id == task && t.«at» == place && t.state == TaskRunning

/-- G23, G24. The open runs a re-admission leaves (LEGION 2026-12-18 22:40Z, OwesApart, (a) in its remap form, its
08:34Z item 10): in the re-admission's own fact each open run of an old generation whose task the new generation
carries at its place moves into the new generation, and every other open run ends; no run of an old generation stays
open. A run at place 0 (the retro of no phase: beside the merge, or after the close, on a line with no retro) never
moves: Go ends the issue's open retro at the re-admission (`EndOpenRetro(…, RetroEndTodo)`, `admit/admit.go:2338-2340`
at daemon-cutover 1f57adef, `:2375-2377` at #10082's head 73d2c816) and at a next change's start
(`EndOpenRetro(…, RetroEndNextChange)`, `workflow/next_change.go:183-185`), so its run reads no retro open and the
settle ends it (`runOver`, `Step.lean:947-958`). Copy fidelity (Main, 2026-12-20): before, a place-0 run moved where
the new generation carried its task at place 0, a task waiting at no act. -/
def carriedRuns (s' : State) (rs : List OpenRun) : List OpenRun :=
  (rs.filter fun r => r.place != 0 && Carries s' r.task r.place).map fun r => { r with generation := s'.generation }

/-- G3, a named gap: where a task stands idle at its merge and the issue's own pull request merged into another
issue's branch, the GitHub write keeps that merge (see `EngineWrite.gitHub`). -/
def KeepsBranchMerge (s s' : State) : Prop :=
  (∃ t ∈ s.tasks, Idle t ∧ phaseAt t = Merging) → s.pullRequest.state = PullRequestMerged →
    s.pullRequest.mergedIntoIssueBase = true →
    s'.pullRequest.state = PullRequestMerged ∧ s'.pullRequest.mergedIntoIssueBase = true

/-- G23, G24. The owes a re-admission leaves (the same ruling): an owe stays open with the run it carries, where the
new generation carries its task at its place; the owe of a run that ends is withdrawn. -/
def carriedOwes (s' : State) (os : List Owed) : List Owed :=
  os.filter fun o => Carries s' o.task o.place

/-- Two members of a list whose images are distinct and equal under `f` are equal. -/
theorem nodup_map_eq {α β : Type} {f : α → β} :
    ∀ {l : List α}, (l.map f).Nodup → ∀ {x y : α}, x ∈ l → y ∈ l → f x = f y → x = y
  | [], _, _, _, hx, _, _ => by cases hx
  | a :: l, h, x, y, hx, hy, he => by
    rw [List.map_cons, List.nodup_cons] at h
    obtain ⟨ha, h⟩ := h
    rcases List.mem_cons.mp hx with hxa | hx <;> rcases List.mem_cons.mp hy with hya | hy
    · rw [hxa, hya]
    · exfalso; apply ha; rw [← hxa, he]; exact List.mem_map.mpr ⟨y, hy, rfl⟩
    · exfalso; apply ha; rw [← hya, ← he]; exact List.mem_map.mpr ⟨x, hx, rfl⟩
    · exact nodup_map_eq h hx hy he

/-- The re-admission keeps owes and open runs apart (`OwesApart`'s body over the carried lists): where the new
generation's task ids are distinct, a carried owe and a carried open run of the same task stand at the same place, in
the new generation. -/
theorem carried_apart (s' : State) (os : List Owed) (rs : List OpenRun) (hnd : (s'.tasks.map (·.id)).Nodup) :
    ∀ o ∈ carriedOwes s' os, ∀ r ∈ carriedRuns s' rs, r.task = o.task → r.place = o.place ∧
      r.generation = s'.generation := by
  intro o ho r hr hto
  simp only [carriedOwes, List.mem_filter] at ho
  simp only [carriedRuns, List.mem_map, List.mem_filter, Bool.and_eq_true] at hr
  obtain ⟨r0, ⟨_, _, hc⟩, rfl⟩ := hr
  refine ⟨?_, rfl⟩
  simp only [Carries, List.any_eq_true, Bool.and_eq_true, beq_iff_eq] at hc ho
  obtain ⟨t, ht, ⟨⟨hti, hta⟩, _⟩⟩ := hc
  obtain ⟨_, u, hu, ⟨⟨hui, hua⟩, _⟩⟩ := ho
  have htu : t = u := nodup_map_eq hnd ht hu (by simp only at hto; rw [hti, hui, hto])
  subst htu
  simp only
  rw [← hta, ← hua]

/-- G24. The rows a carried re-admission leaves: rows of the record, the sign-offs of the generation left dropped
(`load.go:504`), the review history filled (`PrepareCarriedReviewHistory`, `admit/admit.go:2253-2257`,
`workflow/review_round.go:232-253`, which writes `Reviews` alone). -/
def RowsCarried (rows rows' : List Row) : Prop := ∀ w ∈ rows', ∃ v ∈ rows, w = { v with reviews := w.reviews }

/-- The task `task`'s own evidence at its place is no newer than its join attempt and its reviewer's latest run: where
the plan attests, the task implements and its place's step attests at or past its last implementation step, a stored
own row's attempt is below the task's join attempt, or equal with its entry at most the entry of the reviewer's latest
run there. Go keeps it: `entryRunOn` reads the latest entry of the role's place at the generation
(`workflow/attestation.go:180`, `workflow/engine_workers.go:191-209`); every own row at that position is written by a
run at that place at its entry and the task's join attempt then (`attestation.go:203-205`, `review.go:1066-1070`);
`PutAttestation` keeps the newer of two (`record/attestations.go:282-296`); join attempts only rise
(`record/plan_tasks.go:245-259`). -/
def RoundFresh (s : State) (task : String) : Prop :=
  let T := s.tasks.getD (taskIndex s.tasks task).1 default
  s.attests = true → (stepAt T T.«at»).1.attests = true → ¬ T.«at» < lastImplementation T →
    implements T = true → (evidenceOf s.evidence T.id T.id T.«at»).2 = true →
    (evidenceOf s.evidence T.id T.id T.«at»).1.attempt < T.joinAttempt ∨
      (evidenceOf s.evidence T.id T.id T.«at»).1.attempt = T.joinAttempt ∧
        (evidenceOf s.evidence T.id T.id T.«at»).1.entry ≤ (entryRun s.runs T.id (rolePlace T Reviewer) Reviewer).1.entry

/-- **Engine-path contract (L), of the review handler's task** (ProgressProof 2026-12-19, for `JoinedHeadKept`): on a
plan that attests, the task the handler reviews, where it implements nothing, attests an input at its place. Go's
handler judges a round only of a task at its review (`settleReview`, `workflow/review.go:1737-1809`, on the engine's
standing), a review step attests (`record.AttestingStep`, `record/attestations.go:17-19`), and a task with no
implementer reads an implementing task (`noImplementer`, `plan/validate_steps.go:99-108`, the plan's needs acyclic),
so its attested inputs (`AttestedInputs`, `record/attestations.go:67-82`) are not empty. The copy carries neither the
step's attest flag of a review nor acyclic needs, so it is assumed here, not proved. With it, an approval moves no task
that waits (`approveAttestation`'s wait refusal reads only a task with an attested input, `Review.lean:363-369`) and a
rejection returns the work through the attestation wait (`engineReturnWork`). Its Go test is
`TestReviewedTaskWithNoImplementerAttestsAnInput` (`workflow/unjoined_attester_test.go`); the route showing it
matters is `JoinedHead.emptyAttestApprove_breaks` (`ProgressJoinedHead.lean`). -/
def AttestsAnInput (s : State) (task : String) : Prop :=
  let T := s.tasks.getD (taskIndex s.tasks task).1 default
  s.attests = true → implements T = false → attestedInputs s T T.«at» ≠ []

instance (s : State) (task : String) : Decidable (AttestsAnInput s task) := by unfold AttestsAnInput; infer_instance

/-- **A version over the issue's running change** (LEGION 2026-12-19 05:54:34Z and 06:25:46Z, #10082;
`VersionRules.lean`): in the workflow, and over an issue in verifying (`VersionRules.verifying`: the loader reads the
done merging task as verifying, `corerun/workflowcore/line.go:213-216`) only a version that adds no task, which is taken
as today (`VersionRules.at_work_as_today`); one that adds a task opens one next change instead
(`EngineWrite.versionChange`, `VersionRules.starts_one_change`). An identical version writes nothing
(`VersionRules.identical_writes_nothing`). Out of the workflow a version is written and starts nothing
(`VersionRules.out_of_workflow_starts_nothing`): the write admits any version there, and no core event takes the issue
back into the workflow (`step_outOfWorkflow`). Every other version is taken and started as today. -/
def VersionAtWork (s : State) (tasks : List Task) : Prop :=
  s.outOfWorkflow = false → VersionRules.verifying s = true → ∀ t' ∈ tasks, ∃ t ∈ s.tasks, t.id = t'.id

instance (s : State) (tasks : List Task) : Decidable (VersionAtWork s tasks) := by
  unfold VersionAtWork; infer_instance

/-- **Where a version's request for new work is the judge's to place, not the issue's** (Go's `RequestInPlace` false,
`workflow/merge_read.go:256-276`): the issue is out of the workflow or at done, or it lingers — a root that is
`Readmittable` (`record/record.go:676-678`), which admission re-admits — or it is a child of another root whose tree
runs nothing, which is Go's `!record.TreeLive` for a child that does not linger, and its root with no record
(`TreeWaits` reads both, `workflow/core_doors.go:152-166`, loaded at `corerun/workflowcore/load.go:134`: the record
holds no root, or the root neither lingers nor runs, `record.TreeRunning`). Elsewhere, a root in verifying and in the
workflow that does not linger, the version opens its change in place (`EngineWrite.versionChange`,
`VersionRules.starts_one_change`). -/
def VersionKeptPlace (s : State) : Prop :=
  s.outOfWorkflow = true ∨ s.lingers = true ∨ (s.tree ≠ s.issue ∧ s.treeWaits = true)

instance (s : State) : Decidable (VersionKeptPlace s) := by unfold VersionKeptPlace; infer_instance

/-- One write of the engine between two core events of an issue. Go loads the State from the record for every event
(`corerun/apply.go:215`, `corerun/workflowcore/load.go:42-160`) and saves only some of the core's changes
(`corerun/workflowcore/save.go:35-101`: rows, tasks, evidence, marks, receipts, linked decisions, `MergerOwed`, `MovedAt`;
not `runs`, `openRuns`, `owed`, `agentWaiters`, `runningAgents`), so the next event reads the state the core left with
these writes. The constructors are every write the audit of daemon-cutover 1f57adef found (its rows G1-G30 and
widenings W1-W5), each cited at 1f57adef. The engine's attestations (G4), its `recordReview` (G19) and its settle of a
round (G20) are inside `reviewHandler` and `roundSettle` (the only callers of `approveAttestation`,
`rejectedAttestation` and `recordReview`, `workflow/review.go:1185, 1758, 1768`); the handoff cleared at a move (G13)
is inside `engineMove`, `readyJoin` and `CloseAct.readyMove` (`clearHandoff`), and a step's first row inside `startRun`
(`StartRows`). A Go transaction that writes several of them is their sequence where each
state between meets `Contract`, `NoHolds` and `Occupants`; where an intermediate state would not, the constructor
carries the running steps Go rewrites in the same write (`Snap`). A write `NoHolds` excludes (a hold, a stop, a linger,
a children wait: the audit's class (b)) has no constructor. The first list is the starts the write leaves the fact to
give the core (task and place); the second the starts it gives.

**Left out.**
- The load of an event's subject (the audit's G31, `corerun/workflowcore/load.go:113, 143-174`): the own pull request,
  the linked ones, the implementer, the receipts and a report's claim run are read for each event's subject alone, so
  two events of one fact can read different pull requests with no write between them. That is a change of the fact
  model, not a write.
- Writes not traced at 1f57adef, each of which could add one: `holdStartedWorker` (`workflow/merge_forward.go:798`);
  `leave`'s (`linger.go:126`) `retroAtClose` (`retro.go:186`), `openChecksIfMerged` (`linger.go:756`),
  `untellUnresumedChanges` (`gate.go:745`), `leaveBases` (`gate_basis.go:464`) and its ancestors' `judgeClose`
  (`close_wait.go:1205`); `finishRetroAfterClose` (`retro.go:863`); `endPendingOn`'s effect on other roots'
  `treeWaits` (`gate_basis.go:1433`); `ResumeAwaitedRoot` (`awaiting_reconcile.go:674`), `personClosedPast` and
  `doneOnClosed` (`close_wait.go:1698, 1750`), `ApplyRepositoryChange` (`repository.go:242`), `RouteRequest` and
  `RequestInPlace` (`merge_read.go:144, 267`); a task's branch and its own pull request by branch (`AssignTaskBranch`,
  `record/plan_tasks.go:50`, from `workflow/task_copy.go:37`); the time `keepStart` writes on a wait for an agent
  (`effects_tasks.go:51-60`); whether a stored plan keeps a join (`together`, which plan validation refuses for a plan
  given at 1f57adef, `plan/validate_steps.go:138-142`); and whether `openRetroOn` (`retro.go:282`) moves the task
  `defaultPlanAtClose` gives. -/
inductive EngineWrite : State → State → List (String × Int64) → List (String × Int64) → Prop
  /-- W1. The answer of a read the core asked (`read_attestations`), as the engine's guard takes it
  (`attestationJoined`, `workflow/attestation.go:507-561`): the plan attests (`:508`), the task passed or waits for its
  attestation (`:510`), the latest run at its place is the one the read names (`:513-519`, the copy's `latestRunAt`),
  and `ReadAnswerOK` (`:520-550`); the answer's inputs are put over the task's joined inputs (`answered`, `:551-556`),
  and beside them the digest of the inputs the read compared, `read:<task>` (main's engine, cybermonklabs/legion#9982 at
  22fa0ba1, `record.StoredPlan.ReadInputs`, `record/attestations.go:152-188`), which the loader reads back as
  `readCompared` and `readComparedKnown` (`Types.lean`). Go checks neither that the task's needs are done nor that no
  read of its own head stands at the answer (only the outbox's earlier `ReadStands`,
  `daemon/outbox_task_attestations.go:68`), so neither is a premise. -/
  | readAnswer (s : State) (i : Nat) (inputs : List Input) : i < s.tasks.length → s.attests = true →
      Attesting (taskAt s i) → (latestRunAt s.runs (taskAt s i).id (taskAt s i).«at»).2 = true →
      PullHeadRules.ReadAnswerOK s i inputs →
      EngineWrite s (withTask s i { taskAt s i with
        joinedInputs := PullHeadRules.answered (taskAt s i) inputs,
        readCompared := (readInputs s (taskAt s i)).1,
        readComparedKnown := true }) [] []
  /-- W2. The answer of a join the core asked (`join`; `taskJoined`, `workflow/task_copy.go:70-137`): the joined head
  and inputs (`SetJoinedHeads`, `:116`), whether the join is blocked (`SetJoinResult`, `:120`,
  `record/plan_tasks.go:159-174`, read as `joinBlocked`, `load.go:241`), the wait ended (`SetStepWait(none)`, `:123`),
  and the start given in the same fact (`startWaited`, `:136`). A join wait stands only at a step place: the join's
  start at place 1 (`startReady`'s arrive, `engine_transition.go:381-482`) or the rejoin at the task's first attesting
  place (`rejoinAttester`), never at place 0. On an attesting plan the answer names a head: Go asks the join again for
  an answer that names none (`requeueJoin`, `workflow/task_copy.go:100, 108-110`) and writes only a named head
  (`SetJoinedHeads`, `:116`). -/
  | joinAnswer (s : State) (i : Nat) (head : String) (inputs : List Input) (blocked : Bool) :
      (taskAt s i).wait = WaitJoin → (taskAt s i).«at» ≠ 0 → (s.attests = true → head ≠ "") →
      EngineWrite s
        (withTask s i { taskAt s i with wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked })
        [((taskAt s i).id, (taskAt s i).«at»)] []
  /-- G16. The engine's start of a task's step opens its run (`record.StartRun`, `record/step_starts.go:561-630`;
  `OpenUncountedStep` at the boot, `:1094-1141`): in the transaction that applies the core's `owe_task`
  (`corerun/workflowcore/carry.go`), after a `SettleStart`, at a join's start and at the owner's acceptance (entry 0,
  `startStandingStep`, `workflow/effects_starts.go:143-147`). It gives the start of that task and place. Beside the
  open run: the run among the generation's runs, the role's entry raised to the run's (a worker's start raises it one
  above every entry the record holds, `enter`, `workflow/effects_handoffs.go:275-280`; the boot keeps the run's own,
  `step_starts.go:1127-1135`), the owner's sign-off at the place deleted and a worker's first row (`StartRows`). Every
  start this case admits is of the task's own step: its callers take the step from `standingStep`
  (`workflow/steps.go:112-117`: no plan hold, no wait, the place where the task stands), through `enter`
  (`effects_handoffs.go:263, 326`) and `startNamedStep` (`steps.go:710`), so the task stands at the run's place running
  at a step waiting for nothing (the witness; `insertRun` itself checks no place, `step_starts.go:581-630`); and the
  run is of its step's role (`StartsStep`), and no other run of its task, place and role stands open in the generation
  (`StartRunApart`: the unique index `step_starts_open_run`). The retro's starts, away from the task's step
  (`retro.go:300`, `steps.go:1062`), are `retroStart` and `retroRestart`. -/
  | startRun (s : State) (r : OpenRun) (run : Run) (rows : List Row) : r.generation = s.generation →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
            s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)) →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1) →
      StartRows s r rows → StartsStep s r →
      (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "") → StartRunApart s r →
      EngineWrite s (startWrite s r run rows) [] [(r.task, r.place)]
  /-- G16a. The engine's start of a merging task's retro (`openRetroOn`, `workflow/retro.go:282-300`, then
  `startStep`'s `record.StartRun`, `workflow/steps.go:369`, with `RunEntry{}`): (a) beside the merge, at the task's
  first move into merging (`startMove`, `workflow/engine_phase_start.go:180-184`, `w.RetroBesideMerge && move.into ==
  phase.Merging` → `giveRetroBesideMerge`, `retro.go:428-452`, the same task, `rs := s`, `:450-451`, of the issue's
  generation, `retroStood(issue, issue.Generation)`, `:451`), in the workflow, the task at its merge; (b) after the
  issue's close (`linger.go:169, 202, 401` → `openRetroAfterClose`, `retro.go:248-268`), out of the workflow, the task
  finished, of the run `retroAtClose` names (`retro.go:186-238`: the newest `run_retros` row, whatever its generation, so
  at most the issue's). The run is of the role `step_run_role` gives a retro (`implementer`, migration
  `20261207052831_step_runs.up.sql:508-517`; `PlaceRole`, `record/record_running.go:298-311`), entry 0, at the place
  the loader reads it (`corerun/workflowcore/line.go:72-95`): 0 on a line with no retro (`retro_beside_merge`,
  `line.go:39-42`; every run this release starts, `engine_phase_start.go:241`), or the line's retro place; its retro is
  not yet open (`run_retros.Open()`, `settle_inputs.go:76-86`: opened only after, `retro.go:315`, `retroOpens`). It
  gives no start (`markRunStartedAtRetro` writes nothing where the run's row stands, `steps.go:382-387`), and writes no
  row (`startStep` writes no `stepRunRow`; `insertRun` deletes only sign-offs of kind `retro`, of which the copy keeps
  none). No reader takes it for a task's current run: no step stands at place 0 (`Retro.place_zero_no_step`), and a
  merging task stands at its merge, not at the run's place (`Retro.retroStart_unread`, `RetroStart.lean`). -/
  | retroStart (s : State) (r : OpenRun) (run : Run) : r.role = Implementer → r.entry = 0 → r.retroOpen = false →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (∃ t ∈ s.tasks, t.id = r.task ∧ merges t = true ∧ (r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) ∧
        (s.outOfWorkflow = false ∧ r.generation = s.generation ∧ phaseAt t = Merging ∨
          s.outOfWorkflow = true ∧ r.generation ≤ s.generation ∧ t.state = TaskDone)) →
      EngineWrite s (startWrite s r run s.rows) [] []
  /-- G16c. A relaunch on another role profile restarts an open retro run (`ClaimLaunched`, `workflow/engine.go:476-477`
  → `splitAtProfile`, `workflow/steps.go:971-1043`: the claim's open runs of the issue's generation, `:980, 993`, a
  retro after the issue's close among them, `:1027` → `startAgainAt`, `:1047-1062`): the fact's `SettleStart` ends the
  old run (`Restarts`, `Step.lean:948`), then `startStep`'s `record.StartRun` (`steps.go:369`) opens a run that copies
  its task, place, claim, entry and generation (`:1061-1062`), in the role `step_run_role` gives a retro
  (`implementer`). The old run was a retro run open across a close (the core's `runOver` keeps only a retro open,
  `Step.lean:949`), in one of three forms (RunStartCheck's (c3)): beside the merge, the task at its merge running or
  verifying (`RetroTaskHolds`, `record/run_retro.go`), at place 0 with entry 0, in the workflow; after the issue's
  close, at place 0 or the line's retro place; or an old line's retro step run kept across the close
  (`retroCloseRunning`), its entry one the record holds (`EntriesBelow`). Out of the workflow the last two; in it the
  first alone. It gives no start and writes no row. -/
  | retroRestart (s : State) (r : OpenRun) (run : Run) : r.role = Implementer → r.generation = s.generation →
      r.retroOpen = true →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) →
      (∃ t ∈ s.tasks, t.id = r.task ∧ merges t = true ∧ (r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) ∧
        (s.outOfWorkflow = false → r.place = 0 ∧ r.entry = 0 ∧ phaseAt t = Merging)) →
      EngineWrite s (startWrite s r run s.rows) [] []
  /-- G17. The end of a run that is over (`RunOver`; `record.EndRun`, `workflow/steps.go:443`, from the core's
  `end_step`, `workflow/run_end.go:580-596`; a stopped task's run end, `run_end.go:636-640`, is of a held task, which
  `NoHolds` excludes). -/
  | runEnd (s : State) (r : OpenRun) : r ∈ s.openRuns → RunOver s r →
      EngineWrite s { s with openRuns := s.openRuns.erase r } [] []
  /-- G3. GitHub's state (`GitHubWrite`): `putPullRequest` (`workflow/pullrequest.go:60-83`), the review decisions
  and refusals (`workflow/review.go:1128-1229`), the stuck round's told marks (`:1867-1877`) and deferrals
  (`deferred_review.go:80-105`). Where the own pull request newly merges to main, the merged handler takes the merge of
  the task at its merge in the same fact (`pullrequest.go:986-1131`), so that task is left owed (`mergeTakes`). Go leaves
  a task idle at its merge with no owe and no run where its own pull request merged into another issue's branch
  (`engine_phase_start.go:151-170`, `steps.go:563-575, 683-749`; `doc.go:670-673`), and a new pull request can then
  take the own-pull-request place (`record/store_pull_request_readers.go:131-184`, `pullrequest.go:1044-1053`).
  LEGION's rule 2 (2026-12-18 23:44Z, `infra-6532/merger-no-pull-refused` 1921529e, `MergePullRules`) answers that
  new pull request in the core's `PullRequest` event at the merge (`atMergePull`: it tells the open merger run, or
  starts the merger: `told_not_started`, `starts_merger`). The handler writes the row and raises the event in the same
  fact, before any other core event (`pullrequest.go:437` then the event, as in implementing, `:522`), so the change of an
  idle merge task's own pull request is that event's act, not this write's (`KeepsBranchMerge`). **Contract on rule 2's
  Go port (after the cutover, p-after-cutover, LEGION 23:31Z/00:08Z):** Go raises the `PullRequest` event at the merge,
  for a new pull request and for a merge into another issue's branch (`merger-no-pull-refused-for-go.md` lines
  290-294, with ClassifyB's dd9e8bd9 tests as its red cases); at 1f57adef the opened handler returns before it for a
  task not implementing (`:473-479`). Witness that the contract matters: `Writes.ReviewRoutes.gitHub_route_breaks`.
  The own pull request stays as the record holds it (`GitHubKeepsOwn`). -/
  | gitHub (s s' : State) : KeepsBranchMerge s s' → GitHubWrite s s' → GitHubKeepsOwn s s' →
      EngineWrite s s' (mergeTakes s s'.pullRequest) []
  /-- The record's running steps, read again at each load (`SnapshotOf`; `corerun/workflowcore/load.go:101-109`,
  `record/store.go:632-638`, `pods/pods.go:385-387`). -/
  | snapshot (s : State) (ra : List AgentOccupant) : SnapshotOf s ra →
      EngineWrite s { s with runningAgents := ra } [] []
  /-- The engine's ancestry read (`AncestryWrite`). -/
  | ancestry (s : State) (tasks : List Task) : AncestryWrite s tasks → EngineWrite s { s with tasks } [] []
  /-- W3, G13. The engine's own move of a task (`arrive`, `workflow/engine_transition.go:381-510`, through
  `record.MoveTask`, `record/plan.go:1673-1750`): its place, state and wait (ended, `endsStepWait`) move, its pass
  rises by one on a move back (`recordPass`, `workflow/review.go:2161-2187`, from `engine_transition.go:228`,
  `attestation.go:311`), its heads may be written beside it (`SetPassedHead`, `SetJoinedHeads`,
  `engine_transition.go:151, 156`; the passed head only where the step left is the last implementation step or the task
  implements nothing, `:150-154`, as `passHead`, never empty, `record/attestations.go:247-260`; at the owner's sign-off
  of a task that implements nothing, its acceptance, the head written is what the task joined, its joined head, LEGION
  2026-12-19 06:55:33Z, `passHead_signOff` and `sign_off_moves` in `SignOffRules.lean`), and nothing else of it
  changes. It goes back, stays, or goes one
  place on from a step that attests nothing (`EngineMoveAhead`); an unstarted task it starts only where the task has no
  needs: Go's start of a task with needs waits for its join (`moveTask`, `workflow/line.go:532-546`, `joinsNeeds`
  `:617-619`), which is `joinStart`, so the start reads no need's state; and only while the issue does not stand in
  verifying: there the change is over, and a task waiting at no act is one a kept request added, whose move is the
  judge's change (`versionKept`, `keptChange`; LEGION 2026-12-19 09:17:15Z, Main's classification of 2026-12-19,
  `ClassifyKeptChild`). A passed, verifying or done task it never
  moves: `PhaseAt` makes a passed, done or left task stand in done (`record/plan.go:767-769`), no table has a row out of
  done (`table.go:145-232`), so `transition` returns early (`engine_transition.go:81-88`); the one move out of
  verifying, the close on the checks, moves the merging task to done and leaves in one transaction (`arrive` then
  `leave`, `close_wait.go:1474-1478`), which is the leave's `endTasks`; a lingering tree's member closes without
  leaving (`closeLingeringMember`, `:1487-1499`), which `NoHolds` excludes (the linger). It moves to a step where it
  runs, its start left owed, the handoff of that step's role cleared (G13); to done or verifying (the merge's take,
  `pullrequest.go:1498-1557`, `close_wait.go:506-525`), giving the start the merge left owed at its place, only of a
  task that has started (the merge's take moves the task standing at its merge; the leave, the close on the checks
  and the end of a change with no pull request end every task in place, `endTasks`); or
  to passed, on an attesting plan for a task that does not merge (`engine_transition.go:390-392`), at its last step,
  which stays its place (`:125-126`, `Row.ToPlace`); where that step attests and the task implements, its own pass there
  stands, since an attesting step passes only through the approval that writes it (`attestation.go:165-211`,
  `review.go:1775`). On the verifying branch the merger's completion is owed only where a merger run was given
  (`next_change.go:697-705`). Go owes no start of a task that stands at its merge while its own pull request merged into
  another issue's branch (`engine_phase_start.go:151-170`, `steps.go:563-575`). Go rewrites the running steps in the
  same write (`moveTask`, `workflow/line.go:559-563`). The joined head of a task that implements nothing it keeps, or
  writes as the head its pass records (`SetJoinedHeads` beside `SetPassedHead`, `engine_transition.go:150-158`, never
  empty, `record/attestations.go:248`). It moves no task that waits for its join (a Go guard): the one trigger of
  Go's `transition` that reaches such a task (FactNext's `JoinWaitMove.md`; ClassifyJoinWait 2026-12-19,
  `origin/infra-6532/classify-join-wait` 949fac16, trigger (1)) is the owner's sign-off, which `signOffRefusal`
  refuses while the task waits for the join of its needs, writing no sign-off mark (LEGION 2026-12-19 11:10:53Z;
  `infra-6532/signoff-joined-head` c262bfa7: `SignOffRules.join_wait_refused`, `sign_off_rule`; the sign-off the copy
  moves stands with no wait, `signsOff_not_joining`). The review handler's triggers (2a), (2b) are `reviewHandler`'s.
  The route showing the move out of a join wait breaks `JoinedHeadKept` is `JoinedHead.joinWaitMove_breaks`
  (`ProgressJoinedHead.lean`). **Engine-path contract (L): it moves no task that implements nothing and waits for its
  attestation with no joined head** (the wait a request for changes leaves on a task waiting for its first join,
  `JoinedHead.fj_moves`, until the settle rejoins it, `FirstJoinRules.fj_settle_rejoins`). Go has no guard for it
  (`engine_transition.go:136` only skips the head writes of a move from an attestation wait); it is reachability: of
  the four triggers of `transition`, the owner's sign-off (`engine_acceptance.go:320`) takes only a task at accepting
  (`:272-278`) and an acceptance never attests (`record/attestations.go:17-19`), so no attestation wait stands there;
  the backward move (`engine_backward.go:226`) serves only an earlier place (`:135-163`), and this wait stands at the
  task's first step place, the join's start (`line.go:532-546`); the merge's take (`pullrequest.go:1556`) moves only a
  task at its merge, to verifying or done; the review handler (`review.go:1766, 1775`) is `reviewHandler`. Its Go test
  is `TestNoTransitionMovesAnUnjoinedTaskWaitingForAttestation` (`workflow/unjoined_attester_test.go`); the route
  showing it matters is `JoinedHead.attestWaitMove_breaks` (`ProgressJoinedHead.lean`). **A move of a task at its merge
  back into its steps leaves no retro of the issue's generation open** (copy fidelity, Main 2026-12-20, on
  RunStartCheck's 1f): Go ends the open retro beside the merge in the move's own transaction (`endRetroAtReturn`,
  `workflow/engine_transition.go:113-121` → `retro.go:803-817` at daemon-cutover 1f57adef; `engine_transition.go:118`
  at #10082's head 73d2c816) where the move's place is a place of the line that ranks below the merge's
  (`Walk.MovesBack`, `workflow/line.go:345-347`). The copy writes that end as its own write (`retroOpens` to false, of
  the generation, whose `stopRetro` it cites) before the move. Before this premise the copy's move left the retro open
  beside a task no longer at its merge. -/
  | engineMove (s : State) (i : Nat) (t : Task) (merger : Bool) (ra : List AgentOccupant) : i < s.tasks.length →
      t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                            passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false } →
      (t.pass = (taskAt s i).pass ∨ t.pass = (taskAt s i).pass + 1) →
      (t.passedHead = (taskAt s i).passedHead ∨ t.passedHead ≠ "" ∧
        ((taskAt s i).«at» = lastImplementation (taskAt s i) ∨ implements (taskAt s i) = false) ∧
        (phaseAt (taskAt s i) = Accepting → implements (taskAt s i) = false →
          t.passedHead = (taskAt s i).joinedHead)) →
      EngineMoveAhead (taskAt s i) t →
      (s.attests = true → HeadRecordedAt t → t.passedHead ≠ "") →
      (t.state = TaskPassed → (stepAt t t.«at»).1.attests = true → ¬ t.«at» < lastImplementation t →
        implements t = true → (evidenceOf s.evidence t.id t.id t.«at»).2 = true ∧
          (evidenceOf s.evidence t.id t.id t.«at»).1.sourceHead = t.passedHead ∧
          (evidenceOf s.evidence t.id t.id t.«at»).1.verdict = VerdictPass) →
      (isDone t = true → ¬ Unstarted (taskAt s i)) →
      (Unstarted (taskAt s i) → ¬ Unstarted t → (taskAt s i).needs = [] ∧ VersionRules.verifying s = false) →
      ¬ ((taskAt s i).state = TaskPassed ∨ isDone (taskAt s i) = true) →
      (isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∨
        t.state = TaskPassed ∧ t.wait = "" ∧ s.attests = true ∧ merges t = false ∧ 0 < t.line.length ∧
          t.«at» = Int64.ofNat t.line.length) →
      (merger = true → t.state = TaskVerifying ∧ ∃ r ∈ s.runs, r.task = t.id ∧ r.role = Merger ∧ r.given = true) →
      Snap (moveWrite s i t merger) ra s.runningAgents →
      (implements (taskAt s i) = false → t.joinedHead = (taskAt s i).joinedHead ∨ t.joinedHead ≠ "") →
      (taskAt s i).wait ≠ WaitJoin →
      ((taskAt s i).wait = WaitAttestation → implements (taskAt s i) = false → (taskAt s i).joinedHead ≠ "") →
      (phaseAt (taskAt s i) = Merging → t.state = TaskRunning → t.«at» < (taskAt s i).«at» →
        ∀ r ∈ s.openRuns, r.generation = s.generation → r.retroOpen = false) →
      EngineWrite s { moveWrite s i t merger with runningAgents := ra }
        (if t.state = TaskRunning ∧ ¬ (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
            s.pullRequest.mergedIntoIssueBase = true) then [(t.id, t.«at»)] else [])
        (if isDone t = true then [((taskAt s i).id, (taskAt s i).«at»)] else [])
  /-- The issue leaves the workflow (R36, `corerun/workflowcore/load.go:86` `record.InWorkflow`, `pods/pods.go:779-783`).
  No write brings it back in the same generation: every way back into the workflow opens a new generation with every
  task waiting (`admit/admit.go:2311` with `record.go:701-703`, `workflow/plan.go:184-186`,
  `record/plan.go:1554-1556`, `engine_children.go:133-158`, `next_change.go:101-146`), which `newRun` is; a run is
  carried only for an issue still in the workflow (`readmitCarried`, copy fidelity, decided 2026-12-18 and
  2026-12-19; the over-wide return is `LeftNeed.wanted_route`). -/
  | wanted (s : State) : EngineWrite s { s with outOfWorkflow := true } [] []
  /-- The end of every task of the issue where it stands, in one transaction (`endTasks`, `workflow/linger.go:438-468`,
  each task moved where it stands, `leaveState` `:414-427`), from Go's callers. The leave (`leave = true`,
  `endTaskWithLeave`; also the close on the checks, whose `arrive` of the verifying merging task to done is followed
  by the leave in its transaction, `close_wait.go:1474-1478`): every task not done or left ends done or left, a passed
  one too, and the issue goes out of the
  workflow in the same write (`linger.go:419-445`; loaded out, `corerun/workflowcore/load.go:86`, `pods.go:781-783`, every
  task done, `line.go:211-219`). The end of a next change with no pull request (`leave = false`, `endChange`,
  `workflow/next_change.go:593-605`): every task ends done and the issue stands in verifying, so the loader reads its
  merging task verifying (`line.go:213-216`, `record_holds.go:116-117`); the change's run always holds that task (a
  validated plan has exactly one sink, `plan/validate.go:255-257, 301-302, 329-334, 831-835`, refused before any
  fact, `api/plan.go:212-216`, and the sink merges, `record/plan.go:550-556`, `line.go:34-43`; a change with no plan
  rows loads its one task on `phase.Order`, which ends with the retro and the merge, `line.go:31-32`,
  `phase/phase.go:82`; FactNext 2026-12-19). Each task's passed head is kept. Go moves no done or left task again
  (`engineMove`'s guard); only a new generation replaces the tasks. Modelled as one write, since Go makes it one
  transaction (fidelity, decided 2026-12-19; FactNext's trace, agreed by Main). -/
  | endTasks (s : State) (ts : List Task) (leave : Bool) : ts.length = s.tasks.length →
      (∀ k < s.tasks.length, ts.getD k default =
        { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                          wait := "" }) →
      (leave = false → ∃ t ∈ s.tasks, merges t = true) →
      EngineWrite s { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } [] []
  /-- The engine's review handler on a deciding GitHub review of a task's own pull request (`Engine.review`,
  `workflow/engine.go:429-430`, `workflow/review.go:1049-1196` at daemon-cutover 1f57adef; `ReviewHandler.lean` at
  `origin/infra-6532/review-handler` 7cdf8a76, which reads the engine's standing, `enginePhaseAt` = `record.PhaseAt`, so
  a passed task stands in done and no round of it is judged, and moves as Go's `transition` does, its start handed
  off): the decision written on the reviewer's row, then the round settled. LEGION 2026-12-18 08:34Z, item (9). The
  reviewed task's state is a state the loader gives (`LoadedState`); the starts the write hands off are left owed to
  the fact (`handedOff`). A request for changes on a task the settle rejoined at its reviewer is applied as Go applies it
  (ClassifyJoinWait 2026-12-19, `origin/infra-6532/classify-join-wait` 949fac16, trigger (2a), SHARED): `returnAttested`
  writes the attestation wait over the join wait (`engineReturnAttested`, `engineWait`; Go `attestation.go:257,
  331-345`), the joined head the rejoin kept stays, and the core's settle rejoins it at the input's next pass (`settle`'s
  rejoin of an attester whose work does not stand; Go `core/workflow/attest.go:1026-1031`, `corerun/workflowcore/
  carry.go:818-831`). Pending with LEGION: an approval after such a rejoin may pass the task on its reviewer's
  pre-rejoin report, which `carry.go:818-831` keeps. An approval moves no task that waits (trigger (2b), UNREACHABLE:
  `approveAttestation` answers false while any wait stands, Go `attestation.go:177`, the copy's `Review.lean`
  `approveAttestation`, where the task attests an input: `AttestsAnInput`). A request for changes on a task that waits
  for its first join, with no run of its own, is applied as Go applies it (ClassifyJoinWait's case (iii), SHARED): it
  moves the task to its attestation wait with no joined head (`JoinedHead.fj_moves`, `ProgressJoinedHead.lean`; Go's
  `entryRunIn` gives the zero run, `engine_workers.go:201-210`), and once its inputs pass again the core's settle
  rejoins it (LEGION 2026-12-19 11:30:16Z, option (a): `SettleAttest.unjoined_rejoins`,
  `FirstJoinRules.fj_settle_rejoins`; `Faults/FirstJoinStalls.lean` plants the skip before the ruling).
  **Engine-path contract (L): the reviewed task, where it implements nothing on a plan that attests, attests an input
  at its place (`AttestsAnInput`).** -/
  | reviewHandler (s : State) («at» : Core.Time) (v : ReviewFact) :
      LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default) → RoundFresh s v.task →
      AttestsAnInput s v.task →
      EngineWrite s (Workflow.reviewHandler s «at» v).1 (handedOff s (Workflow.reviewHandler s «at» v).1) []
  /-- The engine's settle of a task's review round on the row the record holds (`roundSettle`): the task's state is
  one the loader gives (`LoadedState`), and the starts it hands off are left owed to the fact (`handedOff`). As
  `reviewHandler`: a request for changes on a task that waits for its first join is applied as Go applies it, and the
  settle rejoins the task once its inputs pass again; the task, where it implements nothing on a plan that attests,
  attests an input at its place (`AttestsAnInput`). -/
  | roundSettle (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool) :
      LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default) → RoundFresh s task → AttestsAnInput s task →
      EngineWrite s (roundSettle s «at» task before said answered).1
        (handedOff s (roundSettle s «at» task before said answered).1) []
  /-- G1. The issue marked moved (`record.MarkIssueMoved`, `record/store_issue_writes.go:184-191`, `where moved_at <=
  $2`; loaded `load.go:85`), by every move (`arrive`, `workflow/engine_transition.go:459`), a stop, a restart and a
  wait at no act (`plan_stop.go:115, 541, 603`), a claim's failure (`engine_claim_failure.go:270`), a retry
  (`engine_retry.go:493`), a pull request's news (`pullrequest.go:139`), a Dispatch event (`engine_dispatch.go:177`),
  a children wait and its return (`awaiting_children.go:247, 939`), a person's wait (`awaiting_reconcile.go:606, 693`),
  a start request's news (`effects_start_requests.go:560`), a retro's report (`retro.go:702`), the admission
  (`admit/admit.go:2355, 3644, 3729`), a next change (`next_change.go:180, 634`) and a release
  (`retro_hold.go:339`). -/
  | moved (s : State) (m : Core.Time) : s.movedAt ≤ m → EngineWrite s { s with movedAt := m } [] []
  /-- G2. The close hold (`CloseHeld`, `workflow/core_doors.go:189-195`, loaded `load.go:119`): a link of the set holds
  the close (`setHolds`, `links.go:692-717`; link writes `links.go:67, 193, 268, 403, 421`) or this process's boot fact
  is not applied yet (`awaitsBoot`, `resume.go:140-152`, with no record write). Where it falls, the merge the hold kept
  is taken in the same fact (`judgeMergeWait`, `links.go:95, 116, 250, 383, 427, 432, 463, 608`, `linger.go:847-965`;
  `sweepMerged`, `resume.go:474-504`), so the task at its merge is left owed (`closeTakes`). -/
  | closeHeldWrite (s : State) (held : Bool) :
      EngineWrite s { s with closeHeld := held } (if s.closeHeld = true ∧ held = false then closeTakes s else []) []
  /-- G5. A told mark of an input's head (`tellInputHead`, `workflow/attestation.go:582-630`: `MarkProcessed` of kind
  `attestation-input-told` at `:615-616`, keyed by the issue and generation; from `returnAttested` `:278` and
  `tellAttestedHeads` `:632-647`), loaded by kind and key (`load.go:388-409`). -/
  | tell (s : State) (m : Told) : m.kind = ToldInputHead →
      (∃ rest, m.key = s.issue ++ ":" ++ toString s.generation ++ ":" ++ rest) →
      EngineWrite s { s with told := putTold s.told m } [] []
  /-- G6. A task waits for its attestation at the merge's gate (`waitAttestation`, `workflow/attestation.go:339-353`:
  `SetStepWait(attestation)`, `record/plan_tasks.go:268-288`, refused unless running; nothing where it already waits,
  `:340-342`; from `engine_transition.go:164-171`: a task that merges, moving to the place after its steps, so it
  stands at its last step place, as the copy's merge gate reads it, `WaitsAtMergeGate`). The gate runs after the
  transition's head block in the same call (`:136-162`, its guard holds when the gate fires, `:139`), whose
  `SetPassedHead` refuses an empty head and rolls the fact back (`record/attestations.go:247-250`), so the task carries
  a passed head. The other wait Go makes, `returnAttested`'s (`attestation.go:224-267`), is reached only by a
  work-returning trigger (`line.go:717-719`) from the review's rejection or the join's return (`review.go:1764-1766`,
  `join.go:420-432`), so it is part of `reviewHandler` and `roundSettle`, not this write. The gate is reached from the
  transition the round's approval triggers (`workflow/review.go:1775`), after `approveAttestation`
  (`attestation.go:165-211`) wrote the task's own pass at that place in the same fact: where the task implements and its
  attestation reads the step it waits at, its own evidence there is a pass at its passed head. `putScope` (`:351`)
  rewrites the running steps. **Contract (L)** (ProgressProof 2026-12-19, for `JoinedHeadKept`): the task does not wait
  for its join. The gate's one trigger is the transition's merge gate (`engine_transition.go:164-171`), right after the
  move that ended the task's wait (`record.MoveTask`'s `endsStepWait`, `record/plan.go:1673-1750`, from
  `engine_transition.go:381-510`). Its Go test is `TestTheMergeGateWaitFollowsTheMoveThatEndedTheWait` (to be written,
  ledger); the route showing it matters is `JoinedHead.waitAttestJoin_breaks` (`ProgressJoinedHead.lean`). -/
  | waitAttest (s : State) (i : Nat) (ra : List AgentOccupant) : i < s.tasks.length → s.attests = true →
      (taskAt s i).state = TaskRunning → (taskAt s i).wait ≠ WaitAttestation →
      (stepAt (taskAt s i) (taskAt s i).«at»).2 = true →
      merges (taskAt s i) = true →
      (isStepPlace (taskAt s i) (taskAt s i).«at» && !isStepPlace (taskAt s i) ((taskAt s i).«at» + 1)) = true →
      (taskAt s i).passedHead ≠ "" →
      ((stepAt (taskAt s i) (taskAt s i).«at»).1.attests = true →
        ¬ (taskAt s i).«at» < lastImplementation (taskAt s i) → implements (taskAt s i) = true →
        (evidenceOf s.evidence (taskAt s i).id (taskAt s i).id (taskAt s i).«at»).2 = true ∧
          (evidenceOf s.evidence (taskAt s i).id (taskAt s i).id (taskAt s i).«at»).1.sourceHead =
            (taskAt s i).passedHead ∧
          (evidenceOf s.evidence (taskAt s i).id (taskAt s i).id (taskAt s i).«at»).1.verdict = VerdictPass) →
      Snap (withTask s i { taskAt s i with wait := WaitAttestation }) ra s.runningAgents →
      (taskAt s i).wait ≠ WaitJoin →
      EngineWrite s { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } [] []
  /-- G7. A step's pass records its head (`workflow/engine_transition.go:136-160`): on an attesting plan, at a step
  place (`:146`), not waiting for its attestation, the passed head where the step is the last implementation step or
  the task implements nothing (`SetPassedHead`, `:150-154`, refused for an empty head,
  `record/attestations.go:247-260`), and the joined head, its inputs kept (`SetJoinedHeads`, `:155-158`). At the
  owner's sign-off of a task that implements nothing, its acceptance, the head is what the task joined, its joined head
  (LEGION 2026-12-19 06:55:33Z, `passHead_signOff` in `SignOffRules.lean`), as `engineMove` writes it. A task that
  implements nothing passes its head wherever the head is recorded (`if implemented || !s.plan.Implements(w.Task)`,
  `:150-154`). -/
  | passHead (s : State) (i : Nat) (head : String) (passed : Bool) : i < s.tasks.length → s.attests = true →
      (taskAt s i).state = TaskRunning → (taskAt s i).wait ≠ WaitAttestation →
      isStepPlace (taskAt s i) (taskAt s i).«at» = true → (passed = true → head ≠ "") →
      (passed = true → (taskAt s i).«at» = lastImplementation (taskAt s i) ∨ implements (taskAt s i) = false) →
      (phaseAt (taskAt s i) = Accepting → implements (taskAt s i) = false → head = (taskAt s i).joinedHead) →
      (implements (taskAt s i) = false → passed = true) →
      EngineWrite s (withTask s i { taskAt s i with
        joinedHead := head, passedHead := if passed then head else (taskAt s i).passedHead }) [] []
  /-- G8. A join asked again (`requeueJoin`, `workflow/attestation.go:357-365`, from `taskJoined`,
  `task_copy.go:100-110`, where the task runs waiting for its join, `:86`, held by no children, `:95`, on an
  attesting plan, `:100`): `WaitForJoin` raises the attempt (`record/plan_tasks.go:245-259`) and the start queues the
  attempt's row (`effects_starts.go:137-138, 208-219`). -/
  | joinAgain (s : State) (i : Nat) : i < s.tasks.length → s.attests = true →
      (taskAt s i).state = TaskRunning → (taskAt s i).wait = WaitJoin → (taskAt s i).agentHeldByChildren = false →
      EngineWrite s (withTask s i { taskAt s i with
        joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) [] []
  /-- G9. The start of a ready task that waits for its join (`joinStart`; `startReady`, `workflow/tasks.go:96-222`,
  from the gate's opening, a register_plan, a task's move to done and the core's `runReady`): no start is owed, the
  join's answer gives it (`joinAnswer`). LEGION's core-start rule of 2026-12-18 16:53Z (b1980c61).

  The late-completion named gap this write carried, "no run of the task stands at its first step place"
  (ClassifyLateCompletion, ProgressProof 2026-12-19, on #10082's 600e9942), is dropped (ProgressProof 2026-12-20).
  LEGION ruled the class on 2026-12-19 18:27:35Z: a current report of a task that waits for its join is refused 409
  HANDOFF_JOIN_WAITING, its key unspent, whatever the step (`JoinWaitingRules.join_waiting_refused`,
  `JoinWaitingRules.lean`). A task stopped at its first step place and added again by a version keeps its old ended
  run of the generation (`RunOfClaim`, `record/step_starts.go:761-763`; FactNext's C8Readd), and a late completion of
  that run no longer moves it. The write is therefore admitted where such a run stands, so this statement is stronger
  than the one before the drop. -/
  | readyJoin (s : State) (i : Nat) : ReadyAt s i → VersionRules.verifying s = false →
      EngineWrite s (joinStart s i) [] []
  /-- G10. The run's start recorded (`markRunStarted`, `workflow/engine_phase_start.go:228-256`, from `arrive` out of
  admitted, `engine_transition.go:481-499`; `record.MarkRunStarted`, `record/run_retro.go:131-157`): where no row of the
  run stands, the row it inserts attests (the column's default, migration 20261206214137) and walks the retro beside
  the merge, where the loader read both false with no row (`record/plan.go:1044-1050`,
  `corerun/workflowcore/line.go:39-42`). The issue and each issue above it are written. The line and rules change only
  where the run has no row (`record/run_retro.go:131-157`); a retro step's start writes the row first
  (`workflow/steps.go:382-387`, `markRunStartedAtRetro`, `engine_phase_start.go:258-280`), so with no row every task
  stands at no act unstarted (record `waiting`, loaded running at place 0 waiting for nothing, `line.go:191-224`; a
  task stopped there is held, `:209-210`, which `NoHolds` excludes), or the task that just moved stands at its first
  step, a working step, running and waiting for nothing or its join (`plan/validate.go:827`; `line.go:30-46, 532-546,
  617-619`): its join, where it has needs, not yet answered, since the run's start is written in the move that starts
  it, so none passed and none waits for its attestation. A run started under the earlier release has its row:
  migration `20261126164240_run_retros` wrote
  one for every started run and its ancestors, and later migrations (`20261201090000`, `20261206214137`) keep existing
  rows' lines. **Named deploy-time gap**: a database where a daemon older than that migration starts runs after it, or
  rolled back past it, which the migration's header forbids. The run clause this write carried ("every run's task has
  started and does not wait for its join") is dropped with `JoinedHeadKept`'s run clause (ProgressProof 2026-12-20,
  after LEGION's rule 9a): rules 9a and 14c refuse every current report of a head-less task the field reads, so its
  runs move it no more, and the write holds under its remaining premises alone. **Contract (L)**: no task holds
  joined inputs where it holds no
  joined head (ProgressProof 2026-12-19, for `JoinedHeadKept`'s `InputsJ`, which the plan's turning attesting starts
  reading): the join writes the joined head and its inputs together (`SetJoinedHeads`, `task_copy.go:116`), and none is
  answered before the run's start: every task is unstarted or at its first step with its join not yet answered (the
  premise above, the run's start written in the move that starts it, `line.go:532-546`), so no join, attesting or
  not, with an empty head and inputs precedes it. Its Go test is `TestARunStartsWithNoJoinedInputs`
  (`workflow/unjoined_attester_test.go`); the route showing it matters is `JoinedHead.runStartedInputs_breaks`
  (`ProgressJoinedHead.lean`). -/
  | runStarted (s : State) (tasks : List Task) : s.attests = false → tasks.length = s.tasks.length →
      (∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
        ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line)) →
      (∀ t ∈ s.tasks, Unstarted t ∨
        (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging)) →
      (∀ t ∈ s.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = []) →
      (∀ t ∈ s.tasks, t.joinedHead = "" → t.joinedInputs = []) →
      EngineWrite s { s with attests := true, tasks } [] []
  /-- G11. The owner's sign-off (`signOff`, `workflow/engine_acceptance.go:279-321`, past `signOffRefusal`
  `:384-409`, the task standing at its acceptance, `actScope`): `MarkSignedOff` (`:316-319`,
  `record/step_starts.go:862-876`) keeps a sign-off of the same generation at its first moment, else takes the fact's;
  the loader reads it as the acceptance's row completed then (`signOffRow`). -/
  | signedOff (s : State) (i : Nat) (c : Core.Time) : i < s.tasks.length → 0 < c →
      (taskAt s i).state = TaskRunning → phaseAt (taskAt s i) = Accepting →
      EngineWrite s { s with rows := putRow s.rows (signOffRow s i c) } [] []
  /-- G12. The sign-off taken by the move into merging (`followsSignOff`, `workflow/engine_phase_start.go:17-29`, from
  `startMove` `:139`; `TakeSignOff`, `record/step_starts.go:925-949`, deletes it). -/
  | signOffTaken (s : State) (i : Nat) : i < s.tasks.length → phaseAt (taskAt s i) = Merging →
      EngineWrite s { s with rows := s.rows.filter fun r =>
        !(r.task == (taskAt s i).id && (stepAt (taskAt s i) r.place).1.phase == Accepting) } [] []
  /-- G18. A retro of no phase opened or ended on a run's record (`OpenRetroAfterClose`, `record/run_retro.go:178-196`,
  from `openRetroOn`, `workflow/retro.go:315`; `EndRetroAfterClose`, `:238-253`, from `stopRetro`, `retro.go:826-831`,
  and the retro's report): each open run of that generation reads the retro open or not (`openRunOf`,
  `corerun/workflowcore/settle_inputs.go:74-85`). -/
  | retroOpens (s : State) (g : Int64) (b : Bool) (rs : List OpenRun) : rs.length = s.openRuns.length →
      (∀ k, k < rs.length →
        rs.getD k default = { s.openRuns.getD k default with retroOpen := (rs.getD k default).retroOpen } ∧
        ((rs.getD k default).retroOpen ≠ (s.openRuns.getD k default).retroOpen →
          (s.openRuns.getD k default).generation = g ∧ (rs.getD k default).retroOpen = b)) →
      EngineWrite s { s with openRuns := rs } [] []
  /-- G21. A row written outside a move: a role's row of no step moved to a step (`RowsMovedToStep`), or a handoff
  cleared by the cutover repair (`HandoffCleared`). -/
  | rowWrite (s : State) (rows : List Row) : RowsMovedToStep s.rows rows ∨ HandoffCleared s rows →
      EngineWrite s { s with rows } [] []
  /-- G22. A version of the plan taken (`planGiven`/`writeVersion`, `workflow/plan_given.go:491-541`; the first step's
  plan, `plan.go:115-190`, `takeFirstPlan` `:164-190`): not while the tree lingers (`plan_given.go:226-231`); a
  started task changes in its text alone (`compareVersion`, `:322-357`, `RunningChange`), its line gaining the retro and
  the merge only where it becomes the one sink (`mergeMovedToPassed`, `:403-415`; `line.go:30-46`); every task added or
  changed waits at no act (`record/plan.go:1554-1556`, `PutPlan`); removed tasks and their rows and pull requests go
  (`:519-531`, `closeRemovedPullRequests` `:564-597`); the plan's roles are the version's (`:535`). A passed task's line
  does not change: `mergeMovedToPassed` (`plan_given.go:394-415`, refused at `:354-355`) refuses a version whose sink
  is a task that does not merge now and whose steps passed. A version over an issue in verifying that adds a task is
  the next change it opens (`versionChange`), not this write (`VersionAtWork`, LEGION 2026-12-19 05:54:34Z).
  **Plan contract (L)**: a task with no implementer needs a task (`noImplementer`,
  `plan/validate_steps.go:99-108`; Go's test `TestATaskThatNeedsAnotherTaskMayHaveNoImplementer`,
  `plan/validate_test.go:774`), each step of an implementing phase implements (`ImplementingImplements`) and each
  attesting step stands at a step place (`AttestsAtSteps`). The clause "a task the version adds has no run of its id"
  this write carried is dropped with `JoinedHeadKept`'s run clause (ProgressProof 2026-12-20, after LEGION's rule 9a),
  so this statement is stronger. **Contract (L)**: a task the version adds
  or keeps unstarted holds no joined inputs where it holds no joined head: the join writes the joined head and its
  inputs together (`SetJoinedHeads`, `workflow/task_copy.go:116`), and the version's write of a task writes neither
  (`record/plan.go:924-927`; Go's test `TestAVersionsNewTaskHoldsNoJoin`, `record/plan_test.go`), ProgressProof
  2026-12-19, for `JoinedHeadKept`'s `InputsJ`. A version writes no step row: it keeps or
  deletes rows (`DeleteTasks`, `plan_given.go:528-531`, `record/plan.go:1630`), and `PutPlan`
  (`record/plan.go:878-975`) and `PutPlanRoles` (`plan_given.go:535-536`) write the plan's tables alone (INFRA-6532,
  `Faults/ProgressReplanRow.lean`). A started task whose line the version changes stands within its line: a version
  changes a running task only in its text (`compareVersion`, `plan_given.go:322-357`; `RunningChange`,
  `plan/blocks.go:474-498`), its line only in its tail (the retro and the merge, `mergeMovedToPassed`), so its place
  stays a place of its line (INFRA-6532, `Faults/ProgressReplanBeyond.lean`). -/
  | replan (s : State) (tasks : List Task) (rows : List Row) (planRoles : List String) : s.lingers = false →
      VersionAtWork s tasks →
      (∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
        (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
        (t'.line ≠ t.line → t.state ≠ TaskPassed)) →
      (∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t') →
      (tasks.map (·.id)).Nodup → RowsOnLines s tasks rows → (∀ t' ∈ tasks, implements t' = false → t'.needs ≠ []) →
      (∀ t' ∈ tasks, ImplementingImplements t') → (∀ t' ∈ tasks, AttestsAtSteps t') →
      (∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" → t'.joinedInputs = []) →
      (∀ w ∈ rows, w ∈ s.rows) →
      (∀ t ∈ s.tasks, ¬ Unstarted t → ∀ t' ∈ tasks, t'.id = t.id → t'.line ≠ t.line →
        t.«at» ≤ Int64.ofNat t.line.length) →
      EngineWrite s { s with tasks, rows, planRoles } [] []
  /-- **A version over an issue in verifying that adds a task opens one next change** (LEGION 2026-12-19 05:54:34Z and
  06:25:46Z, #10082; `VersionRules.opens_one_change`, `VersionRules.starts_one_change`): the version written
  (`VersionRules.written`, `writeVersion`, `plan_given.go:496-541`), then one change started through the door of a
  request for new work (`StartRequestedChange`, `merge_read.go:334-356`, into `StartNextChange`,
  `next_change.go:90-204`): the issue's generation raised, the merger owed nothing, the rows and runs cleared
  (`ClearChangeGeneration`, `record/store_generation.go:296-311`), the plan carried with its run state
  (`CarryPlan(g, g+1, carried)`, `record/plan.go:1523-1587`), the verifying merging task done, and each task whose steps
  passed in the ended change marked where its work did not merge there (`endedUnmerged`, `VersionRules.openChange`):
  such a need joins as nothing (`joinIds`, LEGION 06:25:46Z). Each added task waits at no act until the change's gate
  (`VersionRules.gate`: the engine's starts, `engineMove`). The version keeps every task of the plan in force, each
  started (`compareVersion` takes a started task's text alone, `plan_given.go:322-357`, as `replan`), and its ids are
  distinct (the plan's key). The issue stands in verifying with every task finished, waiting for nothing: the merge's
  take leaves its merging task verifying and every other task passed at its line's end, the end of a change every
  task done and its merging one verifying (`endTasks`). Where the request is the judge's to place
  (`VersionKeptPlace`), the version is written and starts nothing instead (`versionKept`). **Plan contract (L)**, as
  on `replan` (ProgressProof 2026-12-19, for `JoinedHeadKept`): a task of the version with no implementer needs a task
  (`noImplementer`, `plan/validate_steps.go:99-108`), each step of an implementing phase implements
  (`ImplementingImplements`), each attesting step stands at a step place (`AttestsAtSteps`, ProgressProof
  2026-12-20), and a task it writes that waits at no act holds no joined inputs where it holds no joined
  head (the version writes no join, `record/plan.go:924-927`). -/
  | versionChange (s : State) (v : VersionRules.Version) : s.lingers = false → s.outOfWorkflow = false →
      VersionRules.verifying s = true → VersionRules.added s v ≠ [] →
      (∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "") →
      (∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) → (v.tasks.map (·.id)).Nodup →
      (∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ []) → (∀ t' ∈ v.tasks, ImplementingImplements t') →
      (∀ t' ∈ v.tasks, AttestsAtSteps t') →
      (∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
        t'.joinedInputs = []) →
      EngineWrite s (VersionRules.openChange s (VersionRules.written s v)) [] []
  /-- **A version whose request is the judge's to place is written and starts nothing** (LEGION 2026-12-19 09:17:15Z,
  #10082; `VersionRules.kept_starts_as_change`, `VersionRules.later_over_kept_starts_nothing`): the version written
  (`VersionRules.written`), its request kept as its row for the judge of the close (`KeepRequest`,
  `workflow/merge_read.go:367-390`), and no start — the issue does not start its change in place
  (`VersionKeptPlace`: Go's `RequestInPlace` false, `merge_read.go:256-276`). A later version over the kept request
  is written and starts nothing either (`later_over_kept_starts_nothing`), so each task the version adds waits at no
  act until the judge opens the change (`keptChange`). The version keeps every task of the plan in force, and its ids
  are distinct.

  **The kept child's move** (Main's classification of 2026-12-19, `ClassifyKeptChild`; it replaces the named gap this
  docstring carried): where the place is a child whose tree runs nothing (`VersionKeptPlace`'s third case), the task
  this write adds waits at no act, and the engine's own start is refused while the issue stands in verifying. Its
  move is the judge's change at the controller's next tick (`keptChange`): the tick reaches `statusRepairTick`,
  `judgeEachOnChecks` (`workflow/status_repair.go:234`, the walk `workflow/close_wait.go:1517-1543`), `judgeClose`
  (`close_wait.go:1538`) and `startChangeIfDue` (`close_wait.go:1266`). The re-admission's doors never reach the
  judge for a child in verifying: `readmitRequest` records the observation and moves nothing where the request waits
  (`admit/merged_new_work.go:24-37`), and `reenterStrandedChildren` skips a child that is not at done
  (`admit/admit.go:5663`, in `:5658-5684`). The state is kernel-checked in `Witnesses.HeadsRoutes.keptRequest_stalls`
  (`keptChild`, `keptState`: `Inv`, in the workflow, the request kept), and `keptChange_moves` is its release: the
  judge's change marks the carried needs, the added task's join answers and it starts. **Plan contract (L)**, as on
  `versionChange`: a task with no implementer needs a task, each step of an implementing phase implements and each
  attesting step stands at a step place (`AttestsAtSteps`). The run clause this write carried is dropped with
  `JoinedHeadKept`'s (ProgressProof 2026-12-20, after LEGION's rule 9a), so this statement is stronger. -/
  | versionKept (s : State) (v : VersionRules.Version) : s.lingers = false → VersionKeptPlace s →
      VersionRules.verifying s = true →
      (∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "") →
      (∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id) → (v.tasks.map (·.id)).Nodup →
      (∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ []) → (∀ t' ∈ v.tasks, ImplementingImplements t') →
      (∀ t' ∈ v.tasks, AttestsAtSteps t') →
      (∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
        t'.joinedInputs = []) →
      EngineWrite s { s with tasks := VersionRules.written s v } [] []
  /-- **The judge of the close opens the change a kept request waited for** (`startChangeIfDue`,
  `workflow/next_change.go:737-777`, from `judgeClose` `close_wait.go:1266`, `changeAfterRunEnds` `run_end.go:621` and
  `productionFail` `check.go:792`; `VersionRules.judgeStart`, `VersionRules.kept_starts_as_change`): the plan in force
  carried into the next change, as `versionChange` carries a version's (`VersionRules.openChange`). The judge owes no
  notice: it runs on the close's own events. For a kept child the event is the controller's tick (Main's
  classification of 2026-12-19, `ClassifyKeptChild`): `ControllerTick` reaches `statusRepairTick`,
  `judgeEachOnChecks` (`workflow/status_repair.go:234`, `close_wait.go:1517-1543`) and `judgeClose` (`:1538`), so the wait
  is at most one controller interval. The issue stands in verifying, in the workflow, with a task of the plan waiting
  at no act — the kept request — and every other task finished, waiting for nothing. The tree does not linger
  (`s.lingers = false`): that is `startChangeIfDue`'s only tree test (`record.TreeLingers` of the issue's tree,
  `next_change.go:772`, before `StartNextChange` `:775`), and the copy's `lingers` is that same read
  (`corerun/workflowcore/load.go:71`), not the issue's own `Lingers()`. A kept child under a lingering root is the
  close's excluded configuration (1), the tree's linger (`Progress.NoHolds`, `Progress.Holds.lingers_cx`). -/
  | keptChange (s : State) : s.lingers = false → s.outOfWorkflow = false → VersionRules.verifying s = true →
      s.tasks.any VersionRules.unstarted = true →
      (∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "") →
      EngineWrite s (VersionRules.openChange s s.tasks) [] []
  /-- G23, W5 (replacing `readmitFresh`). A new generation with no plan rows: a re-admission that carries nothing
  (`readmit`, `admit/admit.go:2242-2345, 2486-2500`), a next change (`StartNextChange`,
  `workflow/next_change.go:94-205`), a child's re-entry (`ReenterChild`, `engine_children.go:121-205`) and an
  adoption (`moveIntoTree`, `adopt.go:317-358`). The loader reads one task, the run's (`noPlanTask`); no run, evidence
  or told mark of the new generation (`load.go:113, 375, 399`); cleared rows and pull requests
  (`record/store_generation.go:245-404`, `ClearChangeGeneration` `:294-309`); the merger owed nothing
  (`admit.go:2318`, `next_change.go:151`), no children wait (`admit.go:2284`, `next_change.go:148`,
  `adopt.go:356`), no plan roles, no run record (so no attestations, `record/plan.go:1044-1050`), no linger
  (`admit.go:2323`, `adopt.go:355`); the move marked (`next_change.go:180`). No premise on the old tasks:
  `ReenterChild` takes any phase and the requested next change checks no open run. The old generation's open runs
  and owes are carried or ended in the same fact (`carriedRuns`, `carriedOwes`; LEGION 2026-12-18 22:40Z, OwesApart
  (a), remap form): none of an old generation stays open. The run's one task implements: with no plan rows the loader
  reads today's line (`record.TodaysSteps`, `record/record.go:757-763`; `corerun/workflowcore/line.go:31-32`). -/
  | newRun (s s' : State) (st : TaskState) («at» : Int64) (line : List LineStep) (rs : List OpenRun) :
      s'.generation ≠ s.generation → s'.tasks = [noPlanTask st «at» line] →
      (st = TaskRunning ∧ «at» = 0 ∧ s'.outOfWorkflow = false ∨ st = TaskDone ∧ s'.outOfWorkflow = true) →
      ClearedRows s'.rows → ClearedPulls s s' → OpenRunsRemapped s.openRuns rs → s.movedAt ≤ s'.movedAt →
      implements (noPlanTask st «at» line) = true → ImplementingImplements (noPlanTask st «at» line) →
      AttestsAtSteps (noPlanTask st «at» line) →
      s' = { s with
        generation := s'.generation, tasks := s'.tasks, runs := [], evidence := [], told := [],
        rows := s'.rows, pullRequest := s'.pullRequest, linked := s'.linked, openRuns := carriedRuns s' rs,
        owed := carriedOwes s' s.owed,
        outOfWorkflow := s'.outOfWorkflow, mergerOwed := false, childrenWait := default,
        childrenWaitedAt := s'.childrenWaitedAt, planRoles := [], attests := false, lingers := false,
        movedAt := s'.movedAt, tree := s'.tree, owner := s'.owner, closeHeld := s'.closeHeld,
        treeWaits := s'.treeWaits, agentWaiters := s'.agentWaiters, runningAgents := s'.runningAgents } →
      EngineWrite s s' [] []
  /-- G24, W5 (replacing `readmit`). An orphan's re-admission that carries its run (`readmit` with `carry`,
  `admit/admit.go:2242-2485`, only where its old tree is unrecorded or neither live nor lingering, `:2126-2141`):
  `CarryPlan(..., true)` (`record/plan.go:1538-1602`) copies each task where it stood, its evidence and its join
  waits, and ends a wait for an agent and the start it kept (`:1579-1583`, asserted by `record/plan_held_test.go:316`):
  the carried tasks keep no wait for an agent and the core holds no kept start (`agentWaiters := []`); the run record
  is carried (`admit.go:2424`, so `attests` stays);
  the told marks are keyed by the new generation (`load.go:399`); its pull requests are written again unchanged but
  for their head run (`pr.Run = nil; PutPullRequest(pr)`, `admit.go:2397-2409`: state, base and merge into the issue's
  base kept, so each task's pull request state and its merge stay): the own pull request is the old one but the checks
  its head run gave (`checks`, `headChecks`); it roots its own tree (`:2273`), with no children
  wait (`:2283-2284`), owing no merger
  (`:2318`). The old generation's open runs and owes move into the new generation where it carries their task at their
  place, and end or are withdrawn where it does not (`carriedRuns`, `carriedOwes`; LEGION 2026-12-18 22:40Z, OwesApart
  (a), remap form, its 08:34Z item 10): the task keeps its next move, and no run or owe of an old generation stays
  open. The re-admission is a workflow-core event after the cutover (PR-9, the routing's PR-9 row,
  `dispatch://INFRA-3570/artifact/assumption-routing-md`; LEGION's 22:40Z remap is its owes part): in its own fact
  each carried running task is owed its start or holds a core wait (LEGION 2026-12-17 22:45Z, item (b)), so this write
  leaves each carried running task's start to its fact (`handOffs`). Today's Go hands that start only in a later
  admission pass (the old owe closed by `finishFencedStarts`, `admit/admit.go:3320, 5543-5555`; the promotion's
  `StartPromotedWorker`, `:4751`, given by `giveStarts`, `workflow/run_end.go:331-352`): PR-9 changes that order
  (`local/progress-for-go.md`, section PR-9). The issue stands in the workflow: Go carries a run only through a
  hand-over's re-admission (`readmit(…, stored.CarriesRun())`, `admit/merged_new_work.go:46-51`), and `CarriesRun`
  excludes an issue at done (`record/record.go:701-703`), where every leave and the close on the checks put it
  (`linger.go:429-445`, `close_wait.go:1473-1477`); such an issue goes to `readmitRequest`, which never carries
  (`merged_new_work.go:29-36`; FactNext 2026-12-19). -/
  | readmitCarried (s s' : State) (rs : List OpenRun) : s.lingers = false → s'.generation ≠ s.generation →
      s'.tasks.length = s.tasks.length →
      (∀ k, k < s.tasks.length →
        taskAt s' k = { taskAt s k with
          wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
          retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
          agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
          pullMergeForward := (taskAt s' k).pullMergeForward }) →
      RowsCarried s.rows s'.rows → OpenRunsRemapped s.openRuns rs → s.movedAt ≤ s'.movedAt →
      s' = { s with
        generation := s'.generation, runs := [], tasks := s'.tasks, told := [], tree := s.issue,
        owner := s'.owner, rows := s'.rows, outOfWorkflow := s'.outOfWorkflow, movedAt := s'.movedAt,
        childrenWait := default, childrenWaitedAt := s'.childrenWaitedAt, mergerOwed := false,
        pullRequest := { s.pullRequest with checks := s'.pullRequest.checks, headChecks := s'.pullRequest.headChecks },
        linked := s'.linked, openRuns := carriedRuns s' rs,
        owed := carriedOwes s' s.owed,
        agentWaiters := [], runningAgents := s'.runningAgents, treeWaits := s'.treeWaits,
        closeHeld := s'.closeHeld } →
      s.outOfWorkflow = false →
      EngineWrite s s' (handOffs s') []
  /-- G25. A member's clear at its own generation when its root opens a new one (`ClearTreeGeneration`,
  `record/store_generation.go:56-81`, from `admit/admit.go:2500`): rows and pull requests cleared
  (`clearGeneration`, `:245-280`; LEGION 2026-12-19 09:35:20Z: the own pull request of a task standing at its merge
  kept, `keptAtMerge`, and the rows' completion reset, `:424`, at `infra-6532/merge-closed-pull-go` 88ffa61d;
  `ClearedPulls`, `ClearedRows`), each run's entry task emptied (`:391-392`,
  so no run reads given, `load.go:614`). The
  re-admission's core event reaches the member (PR-9, the routing's PR-9 row, member scope agreed by LEGION 2026-12-18
  23:37Z: exactly the members `startMidPhaseMembers` walks, `admit/admit.go:4645-4724`): in the same event a carried
  task with no owe and no open run is owed its start (`memberStarts`), and open runs and their owes stay (the member's
  generation is unchanged, `store_generation.go:61`, so the remap is the identity). -/
  | treeClear (s s' : State) : ClearedRows s'.rows → ClearedPulls s s' → (∀ r ∈ s'.runs, r.given = false) →
      s'.runs.length = s.runs.length →
      (∀ k, k < s.runs.length → s'.runs.getD k default = { s.runs.getD k default with given := false }) →
      s'.tasks.length = s.tasks.length → (∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k)) →
      s' = { s with rows := s'.rows, runs := s'.runs, pullRequest := s'.pullRequest, linked := s'.linked,
                    tasks := s'.tasks, closeHeld := s'.closeHeld } →
      EngineWrite s s' (memberStarts s') []
  /-- G26. The owner walk read again (`record.OwningIssue`, `record/owning_architect.go:88-123`, loaded
  `load.go:54-66`): a Dispatch observation (`admit/admit.go:2186-2193`, `engine_dispatch.go:232-247`, `keepStatus`
  `:513-519`) or an architect's claim moves the owner. -/
  | owner (s : State) (o : String) : EngineWrite s { s with owner := o } [] []
  /-- G26. A tree change (`moveIntoTree`, `workflow/adopt.go:317-358`; a next change's place, `next_change.go:153-154`):
  the tree and its owner. -/
  | tree (s : State) (tr o : String) : EngineWrite s { s with tree := tr, owner := o } [] []
  /-- G27. Whether the tree runs nothing yet, read from its root (`TreeWaits`, `workflow/core_doors.go:152-166`, loaded
  `load.go:134`): the promotion that opens the tree's lifecycle (`admit/admit.go:3705-3730`) moves it for every
  member. -/
  | treeWaits (s : State) (b : Bool) : EngineWrite s { s with treeWaits := b } [] []
  /-- G28. A children wait cleared where nothing awaits its children (`SetChildrenWait(nil)`, keeping
  `childrenWaitedAt`): a leave (`workflow/linger.go:438-445`), a next change's end and start
  (`next_change.go:148, 601`). -/
  | childrenWaitEnd (s : State) :
      (∀ t ∈ s.tasks, t.state ≠ TaskAwaitingChildren ∧ t.agentHeldByChildren = false) →
      EngineWrite s { s with childrenWait := default } [] []
  /-- G29. A closed issue with no plan rows takes the default plan when its retro after the close is owed
  (`openRetroAfterClose`, `workflow/retro.go:248-269`, `takeFirstPlan` at `:259-261`): one task `default`, the
  project's default steps (`defaultRows`, `plan.go:224-230`), waiting at no act. **Plan contract (L)**: the default
  steps implement: `default_steps` is held to the checks a plan of the one task `default`, which needs no task, passes
  (`checkDefaultSteps`, `config/roles.go:318-342`, `noImplementer`; Go's test `TestDefaultStepsAreReadAndRefused`,
  `config/default_steps_test.go:115-117`), and a project that names none runs today's line (`plan.DefaultSteps`). -/
  | defaultPlanAtClose (s : State) (st : TaskState) («at» : Int64) (old line : List LineStep) :
      s.outOfWorkflow = true → s.tasks = [noPlanTask st «at» old] → st = TaskDone → line.any (·.implements) = true →
      (∀ step ∈ line, step.phase = Implementing → step.implements = true) →
      EngineWrite s { s with tasks := [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }] }
        [] []
  /-- G30. A join's row finished without acting, or after a stale answer (`daemon/outbox_task_branch.go:72-111`;
  `workflow/task_copy.go:111-115`): the task still waits for that join, and the loader reads no row of its attempt
  (`record/store_outbox_readers.go:255-267`, `load.go:242-248`). -/
  | joinUnqueue (s : State) (i : Nat) : i < s.tasks.length → (taskAt s i).state = TaskRunning →
      (taskAt s i).wait = WaitJoin →
      EngineWrite s (withTask s i { taskAt s i with joinUnqueued := true }) [] []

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

/-- An act the engine makes between the close's `Settle` and its `AgentAvailable`, in the order of LEGION's fix of the
held start (HeldReleaseFix 216cc20f, `HeldRelease.closeFact`; the module's docstring): the end of the `Settle`'s apply
(`Core.SettleFact`, `corerun/workflowcore/workflowcore.go:159-168` at daemon-cutover 1f57adef), which runs the starts
the `Settle`'s effects queued (`runStarts`: a nested `SettleStart`, then a run's start, `record.StartRun`; a run's end
its `end_step` names) and then starts each task the `Settle` made ready (`runReady`, `carry.go:740-757`; `startReady`,
`workflow/tasks.go:96-222`), the record's running steps the next load reads, and the hand-off of each start the fact
queued (`giveStarts`, `workflow/run_end.go:346-352` at #10082's head 0d2156a2: a `SettleStart`, then the core's
`AwaitAgent`), every one before the `AgentAvailable`. The guard admits these acts in any order. -/
inductive CloseAct : State → Act → Prop
  /-- A run's end (`record.EndRun`). -/
  | runEnd (s : State) (r : OpenRun) : CloseAct s (.write { s with openRuns := s.openRuns.erase r })
  /-- G16. A run's start (`record.StartRun`): an owed task's start the `Settle` queued, or the first step of a task it
  made ready (`runStarts`, `runReady`, `corerun/workflowcore/workflowcore.go:159-168`), so of a task of the plan at its
  place, running and waiting for nothing, with `EngineWrite.startRun`'s premises (the same `record.StartRun`) and what
  it writes beside the open run. -/
  | startRun (s : State) (r : OpenRun) (run : Run) (rows : List Row) : r.generation = s.generation →
      (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "") →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
            s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)) →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1) →
      StartRows s r rows → StartsStep s r → StartRunApart s r → CloseAct s (.write (startWrite s r run rows))
  /-- G16a. The start of a merging task's retro (`EngineWrite.retroStart`, its premises): beside the merge at the
  task's first move into merging (`startMove`, `workflow/engine_phase_start.go:180-184`), which the close's `Settle` can
  make (`EnterStep`, `core_doors.go:260`, from the owe_task carrier, `carry.go:272`). -/
  | retroStart (s : State) (r : OpenRun) (run : Run) : r.role = Implementer → r.entry = 0 → r.retroOpen = false →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (∃ t ∈ s.tasks, t.id = r.task ∧ merges t = true ∧ (r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) ∧
        (s.outOfWorkflow = false ∧ r.generation = s.generation ∧ phaseAt t = Merging ∨
          s.outOfWorkflow = true ∧ r.generation ≤ s.generation ∧ t.state = TaskDone)) →
      CloseAct s (.write (startWrite s r run s.rows))
  /-- G16c. The restart of an open retro run (`EngineWrite.retroRestart`, its premises). -/
  | retroRestart (s : State) (r : OpenRun) (run : Run) : r.role = Implementer → r.generation = s.generation →
      r.retroOpen = true →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) →
      (∃ t ∈ s.tasks, t.id = r.task ∧ merges t = true ∧ (r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) ∧
        (s.outOfWorkflow = false → r.place = 0 ∧ r.entry = 0 ∧ phaseAt t = Merging)) →
      CloseAct s (.write (startWrite s r run s.rows))
  /-- The nested `SettleStart` apply before each start's run (`workflow/steps.go:344` → `run_end.go:485-488` →
  `corerun/workflowcore/events.go:91-112`, at #10082's head 0d2156a2), and before each hand-off, of its place with entry
  0 and no role (`giveStarts`, `run_end.go:348`; `HeldRelease.give`, `HeldRelease.lean`). The start it precedes is owed
  to the fact until its run's start or its hand-off gives it (`pendAfter`). -/
  | settleStart (s : State) («at» : Core.Time) (p : StartPlace) :
      CloseAct s (.event (NewSettleStartAgain «at» p.task p.place p.entry p.role))
  /-- The record's running steps the next load reads. -/
  | snapshot (s : State) (ra : List AgentOccupant) : CloseAct s (.write { s with runningAgents := ra })
  /-- W4, G13. The move of a ready task (`ReadyAt`) to its first step (place 1), running and waiting for nothing, its
  handoff cleared (`startReady`, `workflow/tasks.go:97-105, 185-205`; `readyWrite`). The start of a run with no plan
  rows is not this move (`tasks.go:97-99`; the over-wide start is `LeftNeed.copy_ready_start`'s kind). Only a task with
  no needs: Go's start of a task with needs waits for its join (`moveTask`, `workflow/line.go:532-546`, `joinsNeeds`
  `:617-619`), which is `readyJoin`. -/
  | readyMove (s : State) (i : Nat) : ReadyAt s i → (taskAt s i).needs = [] → CloseAct s (.write (readyWrite s i))
  /-- W4, G9. The start of a ready task that waits for its join (`joinStart`): `EngineWrite.readyJoin`, whose
  late-completion named gap is dropped (ProgressProof 2026-12-20, after LEGION's rule 9a). -/
  | readyJoin (s : State) (i : Nat) : ReadyAt s i → CloseAct s (.write (joinStart s i))
  /-- G1 inside the close: `startReady`'s move marks the issue moved (`engine_transition.go:459`). -/
  | moved (s : State) (m : Core.Time) : s.movedAt ≤ m → CloseAct s (.write { s with movedAt := m })
  /-- G10 inside the close: `startReady`'s move out of admitted records the run's start
  (`engine_transition.go:481-499`), with `EngineWrite.runStarted`'s premises (the same `markRunStarted`), whose run
  clause is dropped since the C8 drop (ProgressProof 2026-12-20, after LEGION's rule 9a). -/
  | runStarted (s : State) (tasks : List Task) : s.attests = false → tasks.length = s.tasks.length →
      (∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
        ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line)) →
      (∀ t ∈ s.tasks, Unstarted t ∨
        (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging)) →
      (∀ t ∈ s.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = []) →
      (∀ t ∈ s.tasks, t.joinedHead = "" → t.joinedInputs = []) →
      CloseAct s (.write { s with attests := true, tasks })
  /-- The hand-off of a start the fact queued to the core (`Events.Start`, `corerun/workflowcore/events.go:156-192`, from
  `giveStarts`, `workflow/run_end.go:352`, at #10082's head 0d2156a2; `Events.AwaitAgent`, `events.go:180-203` at
  daemon-cutover 8ddf85a2): the core's `AwaitAgent`, which holds the start where its agent is busy and owes it where
  it is free. -/
  | handOff (s : State) («at» : Core.Time) (start : Owe) : CloseAct s (.event (NewAwaitAgent «at» start))

/-- `CloseAct.readyMove`'s write is the move `engineMove` admits with the running steps kept: one place on from place 0,
where no step attests, of a task with no needs (restated 2026-12-19 with ProgressProof's narrowing of `readyMove`:
`hN` was each need done; a ready task with needs is `readyJoin`'s, so the two starts still cover every ready task);
its start is left owed but where its first step is a merge and its own pull request merged into another issue's
branch. -/
theorem readyWrite_engineMove (s : State) (i : Nat) (hi : i < s.tasks.length)
    (hU : Unstarted (taskAt s i)) (h1 : (stepAt { taskAt s i with «at» := 1, joinUnqueued := false } 1).2 = true)
    (hN : (taskAt s i).needs = [])
    (hV : VersionRules.verifying s = false) :
    EngineWrite s { readyWrite s i with runningAgents := s.runningAgents }
      (if ¬ (phaseAt { taskAt s i with «at» := 1, joinUnqueued := false } = Merging ∧
          s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true)
        then [((taskAt s i).id, 1)] else []) [] := by
  have hA : EngineMoveAhead (taskAt s i) { taskAt s i with «at» := 1, joinUnqueued := false } := by
    refine Or.inr ⟨?_, ?_⟩
    · show (1 : Int64) = (taskAt s i).«at» + 1
      rw [hU.2.2]; decide
    · rw [hU.2.2]; simp [stepAt] <;> rfl
  have h := EngineWrite.engineMove s i { taskAt s i with «at» := 1, joinUnqueued := false } false s.runningAgents hi
    rfl (Or.inl rfl) (Or.inl rfl) hA
    (fun _ hR => (not_headRecordedAt_one { taskAt s i with «at» := 1, joinUnqueued := false } hU.1 rfl hR).elim)
    (fun h => absurd (hU.1.symm.trans h) (by decide))
    (fun hD => absurd hD (by
      show ¬ (((taskAt s i).state == TaskVerifying || (taskAt s i).state == TaskDone) = true)
      rw [hU.1]; decide))
    (fun _ _ => ⟨hN, hV⟩)
    (fun hD => absurd hD (by
      show ¬ ((taskAt s i).state = TaskPassed ∨
        ((taskAt s i).state == TaskVerifying || (taskAt s i).state == TaskDone) = true)
      rw [hU.1]; decide))
    (Or.inr (Or.inl ⟨hU.1, hU.2.1, h1⟩)) (fun h => by simp at h) (Or.inl rfl) (fun _ => Or.inl rfl)
    (by rw [hU.2.1]; decide) (fun hw => absurd (hU.2.1.symm.trans hw) (by decide))
    (fun _ _ hlt => absurd hlt (by show ¬ ((1 : Int64) < (taskAt s i).«at»); rw [hU.2.2]; decide))
  have hr : ({ taskAt s i with «at» := 1, joinUnqueued := false } : Task).state = TaskRunning := hU.1
  have c2 : ¬ (isDone { taskAt s i with «at» := 1, joinUnqueued := false } = true) := by
    show ¬ (((taskAt s i).state == TaskVerifying || (taskAt s i).state == TaskDone) = true)
    rw [hU.1]; decide
  by_cases hm : phaseAt { taskAt s i with «at» := 1, joinUnqueued := false } = Merging ∧
      s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true
  · have c1 : ¬ (({ taskAt s i with «at» := 1, joinUnqueued := false } : Task).state = TaskRunning ∧
        ¬ (phaseAt { taskAt s i with «at» := 1, joinUnqueued := false } = Merging ∧
          s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true)) := fun h => h.2 hm
    have c3 : ¬ ¬ (phaseAt { taskAt s i with «at» := 1, joinUnqueued := false } = Merging ∧
        s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true) := fun h => h hm
    rw [ite_eq_right c1, ite_eq_right c2] at h
    rw [ite_eq_right c3]
    exact h
  · have c1 : ({ taskAt s i with «at» := 1, joinUnqueued := false } : Task).state = TaskRunning ∧
        ¬ (phaseAt { taskAt s i with «at» := 1, joinUnqueued := false } = Merging ∧
          s.pullRequest.state = PullRequestMerged ∧ s.pullRequest.mergedIntoIssueBase = true) := ⟨hr, hm⟩
    rw [ite_eq_left c1, ite_eq_right c2] at h
    rw [ite_eq_left hm]
    exact h

/-- Each act of a list is a `CloseAct` of the state it is applied to. -/
def CloseActs (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, a :: acts => CloseAct s a ∧ CloseActs stepFn (applyAct stepFn s a) acts

/-- An act of the close's `AgentAvailable` apply's own end, after every hand-off the fact queued (HeldReleaseFix
216cc20f, `HeldRelease.closeFact`): Go ends that apply as it ends every runner apply (`Core.SettleFact`,
`corerun/workflowcore/workflowcore.go:159-168` at daemon-cutover 1f57adef), whose `runStarts` start each held start the
hand-on released (`corerun/workflowcore/carry.go:1051-1079` at 216cc20f, each queued start through `start`,
`:341-372`, whose waited case is `Engine.StartWaitedStep`, `:366-370`): a nested `SettleStart` apply, then the run's
start (`workflow/steps.go:342-369`), and the run ends its effects name. That apply queues no hand-off and makes no other
write: its releases move no task past its last step (a release leaves its task running, or verifying at its merge), and
`Save` queues the ready starts only of a move into `passed` or `done` (`passedSteps`,
`corerun/workflowcore/save.go:231-240, 280-282` at 216cc20f), so `runReady` starts nothing; `HeldRelease.closeFact`
(`HeldRelease.lean`) ends with the hand-on, no hand-off after it. Ported from G1On10082's copy
(`origin/infra-6532/g1-on-head` 124b950f, `AvailAct`) onto this copy's `CloseAct`: each case is the `CloseAct` of the
same name with its premises (`AvailAct.closeAct`). -/
inductive AvailAct : State → Act → Prop
  /-- A run's end (`CloseAct.runEnd`). -/
  | runEnd (s : State) (r : OpenRun) : AvailAct s (.write { s with openRuns := s.openRuns.erase r })
  /-- A released start's run's start (`CloseAct.startRun`, `record.StartRun`), with its premises. -/
  | startRun (s : State) (r : OpenRun) (run : Run) (rows : List Row) : r.generation = s.generation →
      (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "") →
      (∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
            s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)) →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role) + 1) →
      StartRows s r rows → StartsStep s r → StartRunApart s r → AvailAct s (.write (startWrite s r run rows))
  /-- G16a. The start of a merging task's retro (`CloseAct.retroStart`), with its premises. -/
  | retroStart (s : State) (r : OpenRun) (run : Run) : r.role = Implementer → r.entry = 0 → r.retroOpen = false →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (∃ t ∈ s.tasks, t.id = r.task ∧ merges t = true ∧ (r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) ∧
        (s.outOfWorkflow = false ∧ r.generation = s.generation ∧ phaseAt t = Merging ∨
          s.outOfWorkflow = true ∧ r.generation ≤ s.generation ∧ t.state = TaskDone)) →
      AvailAct s (.write (startWrite s r run s.rows))
  /-- G16c. The restart of an open retro run (`CloseAct.retroRestart`), with its premises. -/
  | retroRestart (s : State) (r : OpenRun) (run : Run) : r.role = Implementer → r.generation = s.generation →
      r.retroOpen = true →
      run.task = r.task → run.place = r.place → run.role = r.role → run.claim = r.claim → run.entry = r.entry →
      (0 < r.entry → r.entry ≤ max (highestEntry s.runs r.role) (roleEntry s.entries r.role)) →
      (∃ t ∈ s.tasks, t.id = r.task ∧ merges t = true ∧ (r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) ∧
        (s.outOfWorkflow = false → r.place = 0 ∧ r.entry = 0 ∧ phaseAt t = Merging)) →
      AvailAct s (.write (startWrite s r run s.rows))
  /-- The nested `SettleStart` apply before a released start's run (`CloseAct.settleStart`). -/
  | settleStart (s : State) («at» : Core.Time) (p : StartPlace) :
      AvailAct s (.event (NewSettleStartAgain «at» p.task p.place p.entry p.role))

/-- An act of the `AgentAvailable` apply's end is one the close admits before it too. -/
theorem AvailAct.closeAct {s : State} {a : Act} (h : AvailAct s a) : CloseAct s a := by
  cases h with
  | runEnd r => exact CloseAct.runEnd s r
  | startRun r run rows h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12 =>
    exact CloseAct.startRun s r run rows h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 h11 h12
  | retroStart r run h1 h2 h3 h4 h5 h6 h7 h8 h9 => exact CloseAct.retroStart s r run h1 h2 h3 h4 h5 h6 h7 h8 h9
  | retroRestart r run h1 h2 h3 h4 h5 h6 h7 h8 h9 h10 =>
    exact CloseAct.retroRestart s r run h1 h2 h3 h4 h5 h6 h7 h8 h9 h10
  | settleStart at_ p => exact CloseAct.settleStart s at_ p

/-- The state the close's `AgentAvailable` leaves, before that apply's own end: the core's `Settle`, the engine's acts
`mid` (`CloseAct`: the end of its apply and the hand-off of every start the fact queued), then the hand-on of each agent
the fact freed, `AgentAvailable` at the issue's generation, after every hand-off. -/
def availOf (stepFn : State → Event → State × List Effect) (s : State) («at» : Core.Time) (mid : List Act) : State :=
  let s1 := (stepFn s (NewSettle «at»)).1
  (stepFn (runActs stepFn s1 mid) (NewAgentAvailable «at» s1.generation)).1

/-- The close of a fact, in the order Go runs it with LEGION's fix of the held start (HeldReleaseFix 216cc20f,
`HeldRelease.closeFact`, `HeldRelease.lean`; main's order, `workflow/run_end.go:125-144` at main 6ad3bb3e; Main's
decisions of 2026-12-19): the core's `Settle` (`Events.Settle`, `corerun/workflowcore/events.go:68-87`), the engine's
acts `mid` (`CloseAct`: the end of its apply and the hand-off of every start the fact queued), the hand-on of each agent
the fact freed, `AgentAvailable` at the issue's generation, after every hand-off (`Progress.CloseOK` asks that no start
is owed there; `availOf`), then that apply's own end, the acts `post` (`AvailAct`: the start of each held start the
hand-on released, `carry.go:1051-1079` at 216cc20f; Main's option (a) of 2026-12-19, G1On10082's
`origin/infra-6532/g1-on-head` 124b950f). Before `post` this is `HeldRelease.closeFact` with the same writes and
hand-offs (`HeldBridge.close_eq_heldRelease`, `ProgressHeldBridge.lean`). -/
def closeFact (stepFn : State → Event → State × List Effect) (s : State) («at» : Core.Time) (mid post : List Act) :
    State :=
  runActs stepFn (availOf stepFn s «at» mid) post

/-- The close with no act after its `AgentAvailable` is the state that `AgentAvailable` leaves. -/
theorem closeFact_nil (stepFn : State → Event → State × List Effect) (s : State) («at» : Core.Time) (mid : List Act) :
    closeFact stepFn s «at» mid [] = availOf stepFn s «at» mid := rfl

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
