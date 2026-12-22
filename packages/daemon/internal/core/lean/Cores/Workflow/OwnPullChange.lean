import Cores.Workflow.Step

/-!
# OwnPullChange: a close or a merge of a task's own pull request at its merge is the task's, whatever its date

LEGION's ruling of 2026-12-19 05:29:34Z (INFRA-6532): (1) a close of a task's own pull request while the task stands at
its merge is always handled as a close,
whatever its date: the earlier-run clear never deletes the own pull request's row of a task standing in merging, so a
late close tells the architect exactly as a timely close does; (2) no new merger turn; (3) the progress guarantee
counts "the architect told of its task's closed own pull request at the merge" as that task's next move. (1) was
extended the same day, as the rule applies to the row: neither a late close nor a late merge deletes that row, and a late
merge is taken exactly as the merged event at its time takes it.

## The stall

A person closes a task's own pull request at `T1` and the daemon misses the event
(`record/store_generation.go:261-264`); a new
generation's clear keeps the open row (`:273-276`) and the run starts at `T2 > T1`; the task reaches its merge and the
merger's `handoff_complete` completes its row, which moves no task (`workflow/effects.go:18-32`); the late close, made
at `T1 < T2`, is taken as a change of an earlier run and deletes the row (`earlierRunChange`, the clear
`record.Store.ClearEarlierRunPullRequest`), telling nobody; nothing moves the task again. A late merge of the same row
takes the same route and takes no merge.

## The engine's act, modelled

The close and the merge of a pull request reach the engine, not the core: `Engine.closed` and `Engine.merged`
(`workflow/pullrequest.go`; every `file:line` here is this change's Go under `packages/daemon/internal/`, main e3ffe20c
with the rule's Go). The core's step does not change: its pull request event at a merge (rule 2,
`atMergePull`) does nothing for a closed pull request, so the close owes no merger turn (LEGION's (2)). This module is
the engine's act as a write the runner applies, as `Fact.lean`'s `EngineWrite` writes GitHub's state, with the engine's
tells as effects with no id:

- `handle` is the two handlers on the pull request the copy's state holds (`State.pullRequest`: the loader gives the
  row the latest run of the event task's place names, else that task's own, `corerun/workflowcore/load.go:664-680`).
  It follows the handlers' order: no row (`readUnrecordedLink`, not modelled); a merged row changes nothing; the closed
  handler's late clock changes nothing; then `earlierRunChange` (`pullrequest.go:1786-1821`), whose clear is `cleared`
  (`record/pull_request_links.go:147`; the loader then gives the zero pull request, `pullCleared`);
  else the change of the run (`closeTimely`, `mergeTimely`).
- `earlierRun` is `earlierRunChange`'s answer with LEGION's guard: it never clears the own pull request of a task
  standing at its merge (`ownAtMerge`; `ownOfRow`, `links.go:553-560`, returns that as `atMerge`). Its fences and
  `changedInRun` (`linger.go:723-736`) are Go's.
- A close of the run (`pullrequest.go:1673-1715`): the row closed at the head the close names; a repeated close says
  nothing more; a close after the merge of the task that merges, of another task's pull request (`closingMerge`), tells
  nobody; one that another open pull request holds tells the architect `pr-closed-others-open` (`tellOthersOpen`,
  `:1828-1834`); else the branch read is queued (`queueBranchRead`, `:1842-1859`, an owed read, `EffectBranchRead`),
  or, with no branch to read, the close is decided at once (`lastClosed`, `:1967-1975`): `pr-closed-unmerged` where the
  judge of the merge wait finds no merge in hand. `readDone` is the read's end (`pullRequestBranchRead`,
  `:1897-1956`): it decides nothing where the issue moved on, else tells as the close would.
- A merge of the run (`pullrequest.go:1002-1149`): the row merged, into another issue's branch or not; where it is the
  own pull request of a task standing at its merge, merged into the issue's base, its merge is taken (`closeMerged` →
  `takeMerge`, `:1137-1140`, `:1510-1626`, the engine's own move, `EffectEngineTakeMerge`).

What the copy's state cannot hold is carried by the change (`Change`), each field the engine's own reading. The own
merge's production check is modelled below (`runMerges`): a late own merge opens its own check, as a timely one does.
The door of an architect's done (`mergedThisGeneration`, `close_wait.go`) counts the own row by the same rule and is
not modelled.
Not modelled, and the same for a late and a timely change of the rule's row: the merge's tells to other issues
(`tellBaseMerged`), its closes of other tasks' pull requests (`closeOtherTaskPullRequests`), its snapshot write, the
notices of a merge that is not the take of a task at its merge (`pr-merged`, the base-merged notice), the judge
after another task's close (`closedAfterMerge`), the close of a task's own pull request while it stands in implementing,
which reaches the core as its pull request event (`ownPullRequestReady`, `:1692-1700`), and, in an earlier run's clear
of a linked row, the link's mark and the judge it runs, which finds no merge in hand once the row is gone.

## Theorems

- `earlier_never_own_at_merge`: the earlier run's clear never takes the own pull request of a task at its merge.
- `handle_whatever_its_date`: at that row the handler's whole answer reads no date: GitHub's time of the change, the
  run's start, whether the run has one and the phase's closability change nothing.
- `own_row_kept` (`RowKept handle`): at that row the record keeps the pull request (its repository, number and task,
  a state), and nothing else of the state changes.
- `close_rule` (`CloseRule handle`): a close of that row, held open, past the fences of a late clock and a repeat,
  with no merge in hand: the whole answer is the row closed and one effect, the architect told
  (`pr-closed-others-open` where another open pull request holds the close, `pr-closed-unmerged` where no branch is to
  be read) or the branch read owed. No task, row, run, open run or owed task changes: no merger turn.
- `read_tells`: the owed read's end, the issue at the read's generation, in the workflow and the row still closed,
  with no merge in hand: the whole answer is the architect told, `pr-closed-others-open` or `pr-closed-unmerged`.
- `close_tells_or_owes_read`: LEGION's (1) as one statement: the architect is told in the same step, or the branch
  read is owed and its end tells (`ToldClosed`, the next move LEGION's (3) counts).
- `merge_rule` (`MergeRule handle`): a merge of that row into the issue's base: the whole answer is the row merged and
  the task's merge taken, at its place.
- `own_merge_counted` (`OwnMergeCounted runMerges`): the issue's own merged row opens its production check whenever it
  merged as its task's own, whatever its date (`mergesOfRun`'s `MergedAsOwn`); `late_own_merge_opens_each_check` shows a
  late own merge and a linked merge in the run each open a check.

`Faults/LateCloseCleared.lean` and `Faults/LateMergeCleared.lean` plant the earlier-run clear without the guard and
refute it on a state at its merge, with controls. `Faults/LateOwnMergeDropped.lean` plants the run's merges counting the
own row by date alone and refutes `own_merge_counted`, with a control. The progress guarantee counts `ToldClosed` as a
next move.
-/

namespace Workflow.OwnPullChange

open Workflow

/-- GitHub's merge or close of the pull request the copy's state holds, as the engine's handler reads it. Each field
is the engine's own reading of what the copy's state does not hold:

- `merged`: the merged handler (`intake.PullRequestMerged`, `pullrequest.go:988`), else the closed handler
  (`intake.PullRequestClosed`, `:1657`);
- `made`: GitHub's own time of the change, `fact.MergedAt` (`:999`) or `cmp.Or(fact.ClosedAt, fact.UpdatedAt)`
  (`:1669`), 0 for none;
- `head`: the head the change names, `fact.HeadSHA`, "" for none (`:1003-1008`, `:1674-1676`);
- `ran`, `started`: the issue's run has a start (`store.RunRetro`, `:1794`), and that start to the second
  (`madeBeforeStart`, `linger.go:734-736`);
- `own`: `ownOfRow` (`links.go:553-560`), the own pull request of the task that merges;
- `closable`: `closableAtPhase(issue.Phase)`, which `changedInRun` reads for a run with no start (`linger.go:727-729`);
- `late`: the closed handler's late clock, `classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt)` (`:1665`);
- `repeated`: `classify.RepeatedClose(*pr, made)` (`:1673`);
- `afterMerge`: `closingMerge` names a merge (`:1705`, `:1722-1731`);
- `others`, `held`: `openOthers` (`:1701`, `:1984-2016`);
- `branches`: `taskBranches` names a branch (`queueBranchRead`, `:1844-1851`);
- `judged`: the judge of the merge wait in `lastClosed` moved, waits or holds (`judgeMergeWait`, `:1969-1970`);
- `intoBase`: the merge is into another issue's branch, `OtherIssueBase` (`:1017-1021`). -/
structure Change where
  merged : Bool
  made : Core.Time
  head : String
  ran : Bool
  started : Core.Time
  own : Bool
  closable : Bool
  late : Bool
  repeated : Bool
  afterMerge : Bool
  others : List String
  held : Bool
  branches : Bool
  judged : Bool
  intoBase : Bool
  deriving DecidableEq, Repr, Inhabited

/-- The kind of the engine's queued read of the branches of an issue's tasks (`record.PullRequestBranchRead`,
`queueBranchRead`, `pullrequest.go:1852-1853`): an outbox row of the engine, no effect of the core's. -/
def EffectBranchRead : EffectKind := "pull_request_branch_read"

/-- The kind of the engine's take of the merge of a task standing at its merge (`closeMerged` → `takeMerge`,
`pullrequest.go:1137-1140`, `:1510-1626`): the engine's own move, no effect of the core's. -/
def EffectEngineTakeMerge : EffectKind := "engine_take_merge"

def NoticeClosedOthersOpen : String := "pr-closed-others-open"
def NoticeClosedUnmerged : String := "pr-closed-unmerged"

/-- `TaskScope.awaitsMerge` (`workflow/linger.go:981-983`): the task stands at its merge, held from it included. A
running or held task stands at the phase of its place (`record.StandsAtOf`), and a task at a merge place runs or is
held there until its merge is taken. -/
def awaitsMergeAt (t : Task) : Bool :=
  (t.state == TaskRunning || t.state == TaskHeld) && (stepAt t t.«at»).2 && (stepAt t t.«at»).1.phase == Merging

/-- The task of the state's pull request (`pr.Task`), found as `pullRequestScope` finds it. -/
def pullTask (s : State) : Task := s.tasks.getD (taskIndex s.tasks s.pullRequest.task).1 default

/-- LEGION's case: the state's pull request is the own pull request of the task that merges (`own`), and that task
stands at its merge. -/
def ownAtMerge (s : State) (c : Change) : Bool :=
  c.own && (taskIndex s.tasks s.pullRequest.task).2 && awaitsMergeAt (pullTask s)

/-- `changedInRun` (`linger.go:723-731`): a change of no known time is of the run; with no start of the run, the own
pull request's change is, and so is any change while the issue's phase closes nothing; else the change is of the run
unless GitHub made it before the run's start, to the second (`madeBeforeStart`). -/
def changedInRun (c : Change) : Bool :=
  if c.made == 0 then true
  else if !c.ran then c.own || !c.closable
  else !decide (c.made < c.started)

/-- `earlierRunChange`'s answer with LEGION's guard: a row the record holds merged and a change of no known time are
the handler's, and so is the own pull request of a task standing at its merge, whatever its date; any other row whose
change GitHub made before the run began is cleared. -/
def earlierRun (s : State) (c : Change) : Bool :=
  s.pullRequest.state != PullRequestMerged && c.made != 0 && !ownAtMerge s c && !changedInRun c

/-- The earlier run's clear (`record.Store.ClearEarlierRunPullRequest`, `record/pull_request_links.go:147`): the row is
deleted, so the loader gives the zero pull request. -/
def cleared (s : State) : State := { s with pullRequest := default }

/-- The row at the head the change names (`classify.AdvancePullRequestHead`, of which the copy holds the head). -/
def withHead (pr : PullRequest) (head : String) : PullRequest :=
  if head != "" && head != pr.head then { pr with head } else pr

/-- `tellOthersOpen`'s words (`pullrequest.go:1830-1833`). -/
def othersOpenWords (closed issue task : String) (at_ : Phase) (others : List String) : String :=
  s!"{closed} of {issue} was closed without a merge while its task {goQuote task} was in {at_}. These pull requests of {issue} are still open: {String.intercalate ", " others}. So nothing of {issue} moves, and a pull request left closed holds nothing of its close."

/-- `lastClosed`'s words (`pullrequest.go:1973-1974`). -/
def unmergedWords (closed issue task : String) (at_ : Phase) : String :=
  s!"pull request {closed} of {issue} closed without merging while its task {goQuote task} was in {at_}"

/-- The engine's notice to the issue's architect (`Engine.notice` with `Role: claim.RoleArchitect`). -/
def architectNotice (s : State) (kind why : String) : Effect :=
  { (default : Effect) with
    kind := EffectNotice, notice := { (default : Notice) with «to» := s.owner, kind, role := Architect, why } }

/-- `pr-closed-others-open` of the state's pull request, naming its task and the phase the task stands in. -/
def othersOpen (s : State) (others : List String) : Effect :=
  architectNotice s NoticeClosedOthersOpen
    (othersOpenWords (prName s.pullRequest.repo s.pullRequest.number) s.issue s.pullRequest.task (standing (pullTask s))
      others)

/-- `pr-closed-unmerged` of the state's pull request. -/
def unmerged (s : State) : Effect :=
  architectNotice s NoticeClosedUnmerged
    (unmergedWords (prName s.pullRequest.repo s.pullRequest.number) s.issue s.pullRequest.task (standing (pullTask s)))

/-- The branch read the close queues of the state's pull request, at the issue's generation (`:1852`). -/
def branchRead (s : State) : Effect :=
  { (default : Effect) with
    kind := EffectBranchRead, read := { repo := s.pullRequest.repo, number := s.pullRequest.number } }

/-- The engine's take of the merge of the state's pull request's task, at its place. -/
def takeOf (s : State) : Effect :=
  { (default : Effect) with
    kind := EffectEngineTakeMerge
    step := { (default : StepRecord) with task := (pullTask s).id, place := (pullTask s).«at», role := Merger }
    merge := { repo := s.pullRequest.repo, number := s.pullRequest.number } }

/-- `lastClosed` (`pullrequest.go:1967-1975`): where the judge of the merge wait found no merge in hand to move, wait
on or hold, the architect gets `pr-closed-unmerged`. -/
def lastClosed (s : State) (judged : Bool) : List Effect :=
  if judged then [] else [unmerged s]

/-- The state after a close of the run: the row closed at the head the close names. -/
def closedState (s : State) (c : Change) : State :=
  { s with pullRequest := { withHead s.pullRequest c.head with state := PullRequestClosed } }

/-- What a close of the run tells, from the state it leaves (`pullrequest.go:1701-1715`): a close another open pull
request holds tells `pr-closed-others-open`; else the branch read is owed, or with no branch the close is decided at
once (`lastClosed`). -/
def closeTells (s : State) (c : Change) : List Effect :=
  if c.held then [othersOpen s c.others] else if c.branches then [branchRead s] else lastClosed s c.judged

/-- A close of the run (`pullrequest.go:1673-1715`): the row closed; a repeated close says nothing more; the close of
another task's pull request after the merge of the task that merges tells nobody (`closedAfterMerge`; `closingMerge`
names no merge for the own pull request of the task that merges, whose merge row is of the same task, `:1727`). -/
def closeTimely (s : State) (c : Change) : State × List Effect :=
  if c.repeated then (closedState s c, [])
  else if c.afterMerge && !c.own then (closedState s c, [])
  else (closedState s c, closeTells (closedState s c) c)

/-- The state after a merge of the run: the row merged at the head the merge names, its pushes dropped where it names
one, into another issue's branch or not, and no conflict of its head with its base kept, neither the confirmed one nor
a first read (`pullrequest.go`, `merged` and `markMerged`: a merged pull request merges nothing more). -/
def mergedState (s : State) (c : Change) : State :=
  let pr := if c.head != "" then { withHead s.pullRequest c.head with pushes := [] } else s.pullRequest
  { s with pullRequest :=
      { pr with state := PullRequestMerged, mergedIntoIssueBase := c.intoBase, conflictingHead := "", conflictRead := "" } }

/-- A merge of the run: the row merged; where it is the own pull request of a task standing at its merge, merged into
the issue's base, the engine takes the task's merge (`:1137-1140`). -/
def mergeTimely (s : State) (c : Change) : State × List Effect :=
  if ownAtMerge s c && !c.intoBase then (mergedState s c, [takeOf (mergedState s c)]) else (mergedState s c, [])

/-- The two handlers with the earlier run's answer `earlier`: the merged handler (`pullrequest.go:988-1001`) and the
closed handler (`:1657-1672`), then the change of the run. -/
def handleWith (earlier : State → Change → Bool) (s : State) (c : Change) : State × List Effect :=
  if s.pullRequest.state == "" then (s, [])
  else if c.merged then
    if s.pullRequest.state == PullRequestMerged then (s, [])
    else if earlier s c then (cleared s, [])
    else mergeTimely s c
  else if s.pullRequest.state == PullRequestMerged || c.late then (s, [])
  else if s.pullRequest.state == PullRequestOpen && earlier s c then (cleared s, [])
  else closeTimely s c

/-- The engine's handlers under LEGION's rule. -/
def handle : State → Change → State × List Effect := handleWith earlierRun

/-- The end of the owed branch read (`intake.PullRequestBranchReadDone`), on the state after the open pull requests it
found are recorded (each by its opened handler, `pullrequest.go:1898-1910`, under that event's own rules):
`generation` is the generation the read was queued at; `others`, `held` and `judged` are as in `Change`. -/
structure ReadDone where
  generation : Int64
  others : List String
  held : Bool
  judged : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `pullRequestBranchRead` (`pullrequest.go:1897-1956`): a read that ends after the issue moved on decides nothing
(another generation, out of the workflow, or the record no longer holds the pull request closed, `:1921-1934`); else
another open pull request holding the close tells `pr-closed-others-open`, and otherwise `lastClosed` decides. -/
def readDone (s : State) (d : ReadDone) : State × List Effect :=
  if d.generation != s.generation || s.outOfWorkflow || s.pullRequest.state != PullRequestClosed then (s, [])
  else if d.held then (s, [othersOpen s d.others])
  else (s, lastClosed s d.judged)

/-- The architect told of a close of the pull request without a merge: the next move LEGION's (3) counts. -/
def ToldClosed (e : Effect) : Prop :=
  e.kind = EffectNotice ∧ e.notice.role = Architect ∧
    (e.notice.kind = NoticeClosedOthersOpen ∨ e.notice.kind = NoticeClosedUnmerged)

/-! ## The rule, over a handler -/

/-- The own row is kept: at the own pull request of a task standing at its merge, a row the record holds, the handler
`h` keeps the row (its repository, number and task, and a state) and changes nothing else of the state. -/
def RowKept (h : State → Change → State × List Effect) : Prop :=
  ∀ (s : State) (c : Change), ownAtMerge s c = true → s.pullRequest.state ≠ "" →
    (h s c).1.pullRequest.repo = s.pullRequest.repo ∧ (h s c).1.pullRequest.number = s.pullRequest.number ∧
      (h s c).1.pullRequest.task = s.pullRequest.task ∧ (h s c).1.pullRequest.state ≠ "" ∧
      (h s c).1 = { s with pullRequest := (h s c).1.pullRequest }

/-- LEGION's (1) and (2) over a handler `h`: a close of the own pull request of a task standing at its merge, the row
held open, past the fences of a late clock and a repeat, and with no merge in hand, is a close whatever its date: its
whole answer is the row closed and what a close of the run tells. -/
def CloseRule (h : State → Change → State × List Effect) : Prop :=
  ∀ (s : State) (c : Change), ownAtMerge s c = true → c.merged = false → s.pullRequest.state = PullRequestOpen →
    c.late = false → c.repeated = false → c.judged = false →
    h s c = (closedState s c, closeTells (closedState s c) c)

/-- The extension to the merge over a handler `h`: a merge into the issue's base of the own pull request of a task standing at its
merge, a row the record holds and not merged, is a merge whatever its date: its whole answer is the row merged and the
task's merge taken. -/
def MergeRule (h : State → Change → State × List Effect) : Prop :=
  ∀ (s : State) (c : Change), ownAtMerge s c = true → c.merged = true → c.intoBase = false →
    s.pullRequest.state ≠ "" → s.pullRequest.state ≠ PullRequestMerged →
    h s c = (mergedState s c, [takeOf (mergedState s c)])

/-! ## The theorems -/

/-- **The earlier run's clear never takes the own pull request of a task standing at its merge.** -/
theorem earlier_never_own_at_merge {s : State} {c : Change} (h : ownAtMerge s c = true) : earlierRun s c = false := by
  simp [earlierRun, h]

/-- Whether the state's pull request is the own of a task at its merge reads no date of the change. -/
theorem ownAtMerge_dates (s : State) (c : Change) (m t : Core.Time) (r k : Bool) :
    ownAtMerge s { c with made := m, ran := r, started := t, closable := k } = ownAtMerge s c := rfl

/-- **The answer reads no date** at the own pull request of a task standing at its merge: GitHub's time of the change,
whether the run has a start, the start and the phase's closability change nothing of the handler's whole answer. -/
theorem handle_whatever_its_date {s : State} {c : Change} (h : ownAtMerge s c = true) (m t : Core.Time) (r k : Bool) :
    handle s { c with made := m, ran := r, started := t, closable := k } = handle s c := by
  have h' : ownAtMerge s { c with made := m, ran := r, started := t, closable := k } = true := by
    rw [ownAtMerge_dates]; exact h
  have e1 := earlier_never_own_at_merge h
  have e2 := earlier_never_own_at_merge h'
  simp only [handle, handleWith, e1, e2, Bool.false_eq_true, Bool.and_false, ↓reduceIte]
  rfl

/-- The row at a head keeps its repository, number and task. -/
theorem withHead_keeps (pr : PullRequest) (head : String) :
    (withHead pr head).repo = pr.repo ∧ (withHead pr head).number = pr.number ∧ (withHead pr head).task = pr.task := by
  unfold withHead
  split <;> exact ⟨rfl, rfl, rfl⟩

/-- A close of the run keeps the row's repository, number and task, closes it, and writes nothing else. -/
theorem closedState_keeps (s : State) (c : Change) :
    (closedState s c).pullRequest.repo = s.pullRequest.repo ∧
      (closedState s c).pullRequest.number = s.pullRequest.number ∧
      (closedState s c).pullRequest.task = s.pullRequest.task ∧
      (closedState s c).pullRequest.state = PullRequestClosed ∧ (closedState s c).tasks = s.tasks :=
  ⟨(withHead_keeps _ _).1, (withHead_keeps _ _).2.1, (withHead_keeps _ _).2.2, rfl, rfl⟩

/-- A merge of the run keeps the row's repository, number and task and the tasks, and merges the row. -/
theorem mergedState_keeps (s : State) (c : Change) :
    (mergedState s c).pullRequest.repo = s.pullRequest.repo ∧
      (mergedState s c).pullRequest.number = s.pullRequest.number ∧
      (mergedState s c).pullRequest.task = s.pullRequest.task ∧
      (mergedState s c).pullRequest.state = PullRequestMerged ∧ (mergedState s c).tasks = s.tasks := by
  unfold mergedState
  dsimp only
  split
  · exact ⟨(withHead_keeps _ _).1, (withHead_keeps _ _).2.1, (withHead_keeps _ _).2.2, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl, rfl, rfl⟩

/-- **A merge leaves no conflict on the row**: neither the confirmed conflicting head nor a first read, as `GitHubWrite`
asks of the write that makes the own pull request merged. -/
theorem merged_clears_conflict (s : State) (c : Change) :
    (mergedState s c).pullRequest.conflictingHead = "" ∧ (mergedState s c).pullRequest.conflictRead = "" :=
  ⟨rfl, rfl⟩

/-- The task of the merged row is the task of the row. -/
theorem pullTask_merged (s : State) (c : Change) : pullTask (mergedState s c) = pullTask s := by
  obtain ⟨-, -, ht, -, hts⟩ := mergedState_keeps s c
  simp only [pullTask, ht, hts]

theorem mergeTimely_fst (s : State) (c : Change) : (mergeTimely s c).1 = mergedState s c := by
  unfold mergeTimely
  split <;> rfl

theorem closeTimely_fst (s : State) (c : Change) : (closeTimely s c).1 = closedState s c := by
  unfold closeTimely
  split
  · rfl
  · split <;> rfl

/-- At the own pull request of a task standing at its merge, the handlers answer as a change of the run, or not at
all: no clear. -/
theorem handle_cases {s : State} {c : Change} (h : ownAtMerge s c = true) :
    handle s c = (s, []) ∨ handle s c = mergeTimely s c ∨ handle s c = closeTimely s c := by
  have e := earlier_never_own_at_merge h
  simp only [handle, handleWith, e, Bool.false_eq_true, Bool.and_false, ↓reduceIte]
  repeat' split
  all_goals simp

/-- **The own row is kept** (`RowKept handle`): at the own pull request of a task standing at its merge, the handler
keeps the row and changes nothing else. -/
theorem own_row_kept : RowKept handle := by
  intro s c h hs
  rcases handle_cases h with he | he | he <;> rw [he]
  · exact ⟨rfl, rfl, rfl, hs, rfl⟩
  · rw [mergeTimely_fst]
    obtain ⟨h1, h2, h3, h4, -⟩ := mergedState_keeps s c
    exact ⟨h1, h2, h3, by rw [h4]; decide, rfl⟩
  · rw [closeTimely_fst]
    obtain ⟨h1, h2, h3, h4, -⟩ := closedState_keeps s c
    exact ⟨h1, h2, h3, by rw [h4]; decide, rfl⟩

/-- **A close is a close, whatever its date** (`CloseRule handle`): the row closed, and one effect: the architect told,
or the branch read owed. -/
theorem close_rule : CloseRule handle := by
  intro s c h hm ho hl hr _
  have e := earlier_never_own_at_merge h
  have hc : c.own = true := by
    simp only [ownAtMerge, Bool.and_eq_true] at h
    exact h.1.1
  unfold handle handleWith closeTimely
  simp [ho, hm, hl, hr, e, hc, PullRequestOpen, PullRequestMerged]

/-- The architect told, or the branch read owed: the one effect a close of the rule's row tells. -/
theorem closeTells_told {s : State} {c : Change} (hj : c.judged = false) :
    (∃ e, closeTells s c = [e] ∧ ToldClosed e) ∨ closeTells s c = [branchRead s] := by
  unfold closeTells lastClosed
  by_cases hh : c.held = true
  · exact Or.inl ⟨othersOpen s c.others, by simp [hh], rfl, rfl, Or.inl rfl⟩
  · by_cases hb : c.branches = true
    · exact Or.inr (by simp [hh, hb])
    · exact Or.inl ⟨unmerged s, by simp [hh, hb, hj], rfl, rfl, Or.inr rfl⟩

/-- **The owed read's end tells**: the issue at the read's generation, in the workflow, the row still closed, and no
merge in hand: the whole answer is the architect told, and nothing of the state changes. -/
theorem read_tells {s : State} {d : ReadDone} (hg : d.generation = s.generation) (hw : s.outOfWorkflow = false)
    (hc : s.pullRequest.state = PullRequestClosed) (hj : d.judged = false) :
    readDone s d = (s, [if d.held then othersOpen s d.others else unmerged s]) ∧
      ToldClosed (if d.held then othersOpen s d.others else unmerged s) := by
  refine ⟨?_, ?_⟩
  · unfold readDone lastClosed
    by_cases hh : d.held = true <;> simp [hg, hw, hc, hj, hh]
  · by_cases hh : d.held = true
    · simp only [hh, ↓reduceIte]; exact ⟨rfl, rfl, Or.inl rfl⟩
    · simp only [hh, Bool.false_eq_true, ↓reduceIte]; exact ⟨rfl, rfl, Or.inr rfl⟩

/-- **LEGION's (1), one statement**: a close of the own pull request of a task standing at its merge, the row held open,
past the fences of a late clock and a repeat, with no merge in hand, keeps the row closed and tells the architect in
the same step, or owes the branch read, whose end, the issue still at that generation and in the workflow, tells the
architect where no merge is in hand. -/
theorem close_tells_or_owes_read {s : State} {c : Change} (h : ownAtMerge s c = true) (hm : c.merged = false)
    (ho : s.pullRequest.state = PullRequestOpen) (hl : c.late = false) (hr : c.repeated = false)
    (hj : c.judged = false) :
    (handle s c).1.pullRequest.state = PullRequestClosed ∧
      ((∃ e ∈ (handle s c).2, ToldClosed e) ∨
        ((handle s c).2 = [branchRead (handle s c).1] ∧
          ∀ d : ReadDone, d.generation = s.generation → s.outOfWorkflow = false → d.judged = false →
            ∃ e ∈ (readDone (handle s c).1 d).2, ToldClosed e)) := by
  rw [close_rule s c h hm ho hl hr hj]
  refine ⟨rfl, ?_⟩
  rcases closeTells_told (s := closedState s c) hj with ⟨e, he, ht⟩ | hb
  · exact Or.inl ⟨e, by rw [he]; exact List.mem_singleton_self e, ht⟩
  · refine Or.inr ⟨hb, fun d hg hw hdj => ?_⟩
    have := read_tells (s := closedState s c) (d := d) hg hw rfl hdj
    rw [this.1]
    exact ⟨_, List.mem_singleton_self _, this.2⟩

/-- **A merge is a merge, whatever its date** (`MergeRule handle`): the row merged and the task's merge taken. -/
theorem merge_rule : MergeRule handle := by
  intro s c h hm hb hs hn
  have e := earlier_never_own_at_merge h
  have hs' : (s.pullRequest.state == "") = false := by simpa using hs
  have hn' : (s.pullRequest.state == PullRequestMerged) = false := by simpa using hn
  unfold handle handleWith mergeTimely
  simp [hs', hn', hm, e, h, hb]

/-- The take names the task standing at its merge, at its merge place, and the merged pull request. -/
theorem take_names {s : State} {c : Change} :
    (takeOf (mergedState s c)).step.task = (pullTask s).id ∧ (takeOf (mergedState s c)).step.place = (pullTask s).«at» ∧
      (takeOf (mergedState s c)).merge = { repo := s.pullRequest.repo, number := s.pullRequest.number } := by
  obtain ⟨h1, h2, -, -, -⟩ := mergedState_keeps s c
  refine ⟨?_, ?_, ?_⟩
  · show (pullTask (mergedState s c)).id = _
    rw [pullTask_merged]
  · show (pullTask (mergedState s c)).«at» = _
    rw [pullTask_merged]
  · show ({ repo := (mergedState s c).pullRequest.repo, number := (mergedState s c).pullRequest.number } : PullRequestKey) = _
    rw [h1, h2]

/-! ## The run's merges: the own merge opens its check whatever its date -/

/-- A merged row as the run's merges read it (`mergesOfRun`, `linger.go:598-631`): its repository and number, whether it
merged as its task's own (`record.PullRequest.MergedAsOwn`) and whether GitHub made its merge in the run (`madeInRun`). -/
structure MergeRow where
  repo : String
  number : Int64
  mergedAsOwn : Bool
  inRun : Bool
  deriving DecidableEq, Repr, Inhabited

/-- The merges of the run (`mergesOfRun`, `linger.go:612-623`): the issue's own row where it merged in the run or as its
task's own (`MergedAsOwn`), whatever its date, then each other row of the set that merged in the run. Each opens a
production check of its own (`openChecksInVerifying`). -/
def runMerges (own : MergeRow) (set : List MergeRow) : List MergeRow :=
  (if own.inRun || own.mergedAsOwn then [own] else []) ++ set.filter (·.inRun)

/-- The run's merges count the issue's own merged row (open its production check) whenever it merged as its task's own,
whatever its date. -/
def OwnMergeCounted (runFn : MergeRow → List MergeRow → List MergeRow) : Prop :=
  ∀ (own : MergeRow) (set : List MergeRow), own.mergedAsOwn = true → own ∈ runFn own set

/-- **The own merge opens its check** (`OwnMergeCounted runMerges`): a merged own row counts as a merge of the run
whenever it merged as its task's own, whatever its date. -/
theorem own_merge_counted : OwnMergeCounted runMerges := by
  intro own set h
  have hc : (own.inRun || own.mergedAsOwn) = true := by simp [h]
  simp [runMerges, hc]

/-- **A late own merge and a linked merge in the run each open a check**: both are merges of the run, as a timely own
merge's are. -/
theorem late_own_merge_opens_each_check (own linked : MergeRow) (ho : own.mergedAsOwn = true) (hl : linked.inRun = true) :
    own ∈ runMerges own [linked] ∧ linked ∈ runMerges own [linked] := by
  have hc : (own.inRun || own.mergedAsOwn) = true := by simp [ho]
  simp [runMerges, hc, hl]

/-- info: 'Workflow.OwnPullChange.earlier_never_own_at_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms earlier_never_own_at_merge
/-- info: 'Workflow.OwnPullChange.handle_whatever_its_date' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handle_whatever_its_date
/-- info: 'Workflow.OwnPullChange.own_row_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_row_kept
/-- info: 'Workflow.OwnPullChange.close_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_rule
/-- info: 'Workflow.OwnPullChange.read_tells' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms read_tells
/-- info: 'Workflow.OwnPullChange.close_tells_or_owes_read' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_tells_or_owes_read
/-- info: 'Workflow.OwnPullChange.merge_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merge_rule
/-- info: 'Workflow.OwnPullChange.take_names' depends on axioms: [propext] -/
#guard_msgs in #print axioms take_names
/-- info: 'Workflow.OwnPullChange.own_merge_counted' depends on axioms: [propext] -/
#guard_msgs in #print axioms own_merge_counted
/-- info: 'Workflow.OwnPullChange.late_own_merge_opens_each_check' depends on axioms: [propext] -/
#guard_msgs in #print axioms late_own_merge_opens_each_check
/-- info: 'Workflow.OwnPullChange.merged_clears_conflict' does not depend on any axioms -/
#guard_msgs in #print axioms merged_clears_conflict

end Workflow.OwnPullChange
