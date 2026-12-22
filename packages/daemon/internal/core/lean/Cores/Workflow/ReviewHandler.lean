import Cores.Workflow.GateRules

/-!
# The engine's review handler, as a write the runner applies (INFRA-6532)

LEGION's decision of 2026-12-18 08:34Z, item (9), on the progress guarantee's exclusion `WorkNotStanding`: model the
review handler as an engine write, and change the rule, so that no contract is left at the end. This module
says what the engine does; the core's settle rule for a waiting attester whose work does not stand is t-g1-rhb's
(INFRA-6532 plan), so on this copy the core's settle still skips such a wait (`settleAttestations`, `Step.lean`).

A GitHub review of a pull request reaches the engine, not the core: `Engine.review` (`workflow/engine.go:429`,
`workflow/review.go:1049-1196` at main **e3ffe20cd5ea**; every `file:line` below is that commit's, under
`packages/daemon/internal/`, but those of `workflow/attestation.go`, which are this tree's: main's file with the
engine's refusal of a rejection whose task's own work is on main, below). `reviewHandler` follows it step by step:

1. The reviewer's row and run where the task stands (`review.go:1062-1070`), the round as it stood (`before`, `:1088`,
   none where the review is the reviewer's answer, `:1089-1092`).
2. The fences of a deciding review (`:1097-1110`): a review of a round that is over decides nothing
   (`earlierRound`, `:1281-1297`; where the review App's review arrives while a step of the task waits for its agent the
   review is consumed, `seeReview`, `:1102-1103`); nor does a review older than the newest consumed (`reviewFresh`,
   `:1300-1302`).
3. A refused review decides nothing (`RefusesRound`, `:1112-1127`); a refusal that lasts at this head is kept on the
   reviewer's row where it holds no decision, or on the linked pull request's own decision (`:1128-1155`); the round is
   settled (`:1156`).
4. A deciding review is consumed (`seeReview`, `:1159`, `:1305-1311`), and decides only where the task's review round
   stands (`TaskScope.reviewRoundStands`, `workflow/scope.go:144-147`, `review.go:1172-1174`). Its decision
   (`:1175`) is written on each of the round's linked pull requests it is of (`decideEach`, `:1203-1229`), and on the
   reviewer's row only where it is of the task's own (`ownDecided`, `:1180`, `:1189-1192`), the commit the reviewer read
   moved there first where it is the reviewer's own review of the entry that stands (`recordReview`,
   `workflow/review_round.go:367-386`, `record/phase_rows.go` `RecordReview`; `review.go:1181-1187`). The round is
   settled (`:1194`).
5. The settle (`settleReview`, `review.go:1737-1809`): a rejection is applied where `rejectedAttestation` says so
   (`workflow/attestation.go:480-544`, `review.go:1757-1762`), and returns the work (`transition`,
   `workflow/engine_transition.go:47-49`, its body `transitionReporting` `:56-354`); an approval attests
   (`approveAttestation`, `attestation.go:157-203`) and moves on, save that an approval of a step GitHub does not decide
   moves nothing before the reviewer's completion (below); a round stuck on the merge state writes its told
   marks and tells (`tellStuckMergeState`, `review.go:1830-1861`, `markStuckTold` `:1867-1877`); a round stuck
   undecided clears a deferral of another head (`clearDeferredReview`, `workflow/deferred_review.go:80-88`,
   `review.go:1784-1793`), and tells unless it is stuck as before (`:1800-1806`, `tellStuckReview`
   `deferred_review.go:117-133`).

The engine's readings on that path:

- `review.go:1757-1758`: the rejection's `rejectedAttestation` runs for every task on an attesting plan and, on any
  plan, for a task whose own work is on main (`ownWorkOnMain`; on a plan that does not attest no step attests an input,
  so the rest of `githubDecides` reads nothing there), and takes the linked pull request the review rejected (`r.other`).
- `attestation.go:576-581`, `rejectedAttestation`'s first branch: where GitHub does not decide the step (`githubDecides`,
  `:538-544`: the task's own work, or every input its step attests, is on main) no rejection is applied, whatever pull
  request it rejected, and the reviewer is told once (`tellRequestOnMain`, `:713-742`), before any input is read.
- `attestation.go:465-471` `failureOnMain` and `:551-578` `rejectionReturnsWork`: a rejection whose failed tasks are all
  on main is not applied, and the reviewer is told once. `returnable` (`:446-459`) reads each failed task's `onMain`.
- `attestation.go:493-495`: a task that implements is failed by its own review, and a rejection of a linked pull
  request is of other work: both are applied.
- `attestation.go:91-98` `passedHeadCurrent` reads `record.StoredPlan.ReadStands(task, evidence)`: the read must have
  compared the inputs the task needs now.
- `attestation.go:431-442` `inputsDone` reads each need by `inputDone` (`:420-428`: record-done, or its steps passed
  with its work on main); `finishAttested` (`:100-152`) and `queueAttestationRead` (`:627-645`) read it.
- `attestation.go:364-407` `mergeAttested`: a task whose work is on main passes its gate once the other tasks hold it
  no more, and asks no read of its head (the 15:49Z on-main gate); the other tasks are judged by `inputDone`.
- `attestation.go:627-645` `queueAttestationRead` asks the read on `ReadStands`, and asks none where the place has no
  run of the task's own (`ownRun`, `:650-653`).
- The other readings: `attesterCovered` `:30`, `taskAttested` `:47`, `joinedCurrent` `:75`, `failedInputs` `:205`,
  `returnAttested` `:216-329`, `waitAttestation` `:331-345`, `containsAttestationHeads` `:616`,
  `clarifyAttestationFailure` `:799`.

Where a decided rule changes the review path's Go, the handler follows the rule, and says which: LEGION's decision of
2026-12-17 22:45Z removing the seven obsolete holds deletes the linger guards (`review.go:1754-1756`, `:1803-1805`,
`:1836-1838`, `attestation.go:166-168`, `engine_transition.go:89-91`), the transition's children's and retro's holds
(`no-obsolete-hold-for-go.md`) and the children's hold of a returned input (`attestation.go:299-317`); LEGION's decision
of 2026-12-18 15:01Z deletes the stop of a task with no step to return to (that note's §8, `engine_transition.go:111`).
Main still has each of them until p-core-holds' Go (INFRA-6532 plan task t-g1-ho) deletes them: pending t-g1-ho
(INV-F10), the merge order, not a gap. Until then the handler's write is main's where the tree does not linger, no
returned input's start waits on open children, and a rejected task has a step to return to: the states `NoHolds` keeps.
A decided rule whose Go note changes only the core (the on-main gate of 15:49Z, `main-gate-for-go.md`; #9982's cover
and the on-main needs, `attest-coverage-for-go.md`; the revocable returns, `input-return-for-go.md`, `rule-2-for-go.md`)
does not change the review path, which keeps the engine's own readings.

The spec's work on main (v131, Design, 'A review round'; v135 and LEGION's rulings of 2026-12-20 12:06Z, and 18:41Z for
an attester, whose work is its inputs): a request for changes of a step GitHub does not decide, the task's own work or
every input its step attests being on main, returns nothing, and the step's agent is told once that the work is on
main. The core reads it first in its review case (`githubDecides`, `tellRequestOnMain`, `Review.lean`), and so does the
engine's (`engineRejectedAttestation`, on `engineGithubDecides`; Go `attestation.go:576-581` at
infra-6532/t-g1-wom-p2-go eb0387c4): before any input is read, no input returns, no fail and no wait is written, and the
reviewer is told once (`engineTellRequestOnMain`; Go `tellRequestOnMain`, `:713-742`) in the core's words, under the
core's told record (`tellReviewerOnce`): `ownRequestOnMainWords` where the task's own work is on main, else
`inputsRequestOnMainWords` naming every input the step attests in the plan's order; either way the request decides
nothing, and the verdict of the step's completion does. The engine reads on main both ways R7 names, as the core's
`onMain` does (INFRA-6532 t-g1-f3): the round's own pull request merged (Go `record.IssueMerged` of `own`; the copy's
`onMainByOwnPullRequest`), or the base of the task's branch holds its passed head (Go `passedHeadOnBase`, the record's
`passed_head_on_base`; the copy's `passedHeadOnMain`), Go's `ownWorkOnMain` and `onMain`, and every input on main as Go's
`failureOnMain` does (`engineFailureOnMain`). No write of this path records a defect: a request for changes records
none, and a fail of the step's completion records the defect of each failed task on main (the core's
`recordMergedDefects`, plan task t-g1-wom).

No approval on GitHub passes such a step either (INFRA-6532 t-g1-wom phase 2; Go `settleReview`, `roundApproved`,
`review.go:1827-1838` at infra-6532/t-g1-wom-p2-go b2fe64dd): where the reviewer's row holds no completion (Go
`PhaseRow.Completed`: a commit or a record) and GitHub does not decide the step (`engineGithubDecides`; Go
`githubDecides`, `attestation.go:538-544`: the task's own work, or every input its step attests, is on main), the
settle moves no step, attests nothing and tells no one, as the core's settle waits for the report
(`settleAttestations`' early wait, `Step.lean`). The decision stays on the reviewer's row, and the step's completion
decides.

What the copy's state cannot hold is carried by the fact (`ReviewFact`), each field the value of the engine's own
reading: the author and submission (`byReviewApp`, `byReviewer`, `reviewersAnswer`, `reviewHead`, `RefusesRound`), the
submission time against the run's entry (`earlierRound`'s time and entry cases), the review's order against the pull
request's `ReviewSeen` (`reviewFresh`), a linked pull request's draft flag (`mergesInRound`, `:1494-1497`), and the
entry the review was submitted at (`reviewedCommitStays`, `:1262-1272`). `ReviewSeen` itself is no field of the copy's;
its write marks the issue moved (`putPullRequest`, `workflow/pullrequest.go:139`, `pullRequestNews` `:312-325`), as
each move of a task does (`arrive`, `engine_transition.go:459`): both set `movedAt`. A decision or refusal written on a
linked pull request is no news (`classify/run.go:37-42` reads no decision) and marks nothing.

Joins: plan validation refuses every join (`plan/validate_steps.go:138-149`), so the join cases of
`reviewRoundStands` and `reviewRoundOpen` (`joinsReview`, `scope.go:109-111`), of `reviewerRunsAt` (`scope.go:93-100`)
and of the settle (`review.go:1743-1751`, `:1763-1765`, `:1772-1774`) are unreachable and the copy's lines hold none.
Of `settleJoin` (`workflow/join.go`) the copy holds one reading alone, over the engine's readings at the join its state
cannot hold: that of the reviewer's step (`engineJoinedReviewer`), which, where GitHub does not decide the step, is the
core's reading of a review step's report, its `reportFails` (`handler_join_core`; INFRA-6532 t-g1-wom phase 2, Go
71ea1ca8 and 845d8e1e).

The transition's moves follow Go's `transition` (ProgressProof's FactNext §5): no run, owed start, agent's wait or
occupant is written and no core effect minted, since the start is handed off (`keepCore`, `engineEnter`); the merge's
gate is the engine's (`engineMergeAttested`); only passed inputs whose work is off main return (`engineReturnAttested`,
Go 10fb179c); a stale report of an attester waits for its attestation, which the fact's settle rejoins (Go 23bba9d5,
`engineByReport`); the reviewer's own review on GitHub moves no reviewed commit where GitHub does not decide the step,
whose accepted report records it instead (Go 8d7b925c, `engineRecordReport`); a task with no step to
return to runs its step again (the 15:01Z rule); the finish is the engine's (`engineFinishAttested`). A return with no
failed input or no implementation step errs, and the fact rolls back (`none`). The engine's tells are returned as
effects with no id. Not modelled here, and left to the fact's closing `Settle`: the start of tasks the move readies
(`startReady`, `engine_transition.go:350-352`) and the issue's leave at done (`:347-349`); and a step of a role the
deployment no longer defines (`stopLostRole`, `:127-129`), which the copy's state cannot hold.

`handler_leaves_unstood` is the route `WorkNotStanding` names: the reviewer's own request for changes, before it
completes, leaves the task that implements nothing waiting for its attestation at a row that is not completed and holds
no approval (`WorkStandsDoc` false), its input returned.
-/

namespace Workflow

/-- A GitHub review of a pull request of task `task`, as `Engine.review` reads it (`workflow/review.go:1049-1196`).
`pull` is the pull request it is of: 0 the round's own (`own`, `:1075`, `roundsOwn` `:1673-1678`), `i + 1` the `i`th of
the issue's linked pull requests. Each other field is the engine's reading of what the copy's state does not hold:

- `state`, `body`: `strings.ToLower(fact.State)`, `fact.Body` (`:1093`, `:1175`); `decides`: `fact.Decides()` (`:1094`);
- `head`: `reviewHead` (`:1323-1328`);
- `byApp`: `byReviewApp(fact.Author)` (`:1079`); `byReviewer`: `byReviewer(fact, reviewerClaim)` (`:948-950`);
- `answered`: `reviewersAnswer` (`:1045-1047`);
- `earlierByTime`: `earlierRound`'s cases by the submission time and entry (`:1285-1296`), its why not empty;
- `hasId`, `fresh`: `fact.ID != 0`, `reviewFresh(pr, fact)` (`:1300-1302`);
- `refusal`, `refusalLasts`: `RefusesRound(...).Reason` and its `Lasts == RefusedAtThisHead` (`:1113-1126`);
- `inRound`: `mergesInRound(pr, roundsOwn(own, pr))` (`:1204`, `:1495-1497`);
- `entryStands`: `reviewedCommitStays(fact, entry) == ""` (`:1182`, `:1262-1272`). -/
structure ReviewFact where
  task : String
  pull : Nat
  state : String
  decides : Bool
  head : String
  body : String
  byApp : Bool
  byReviewer : Bool
  answered : Bool
  earlierByTime : Bool
  hasId : Bool
  fresh : Bool
  refusal : String
  refusalLasts : Bool
  inRound : Bool
  entryStands : Bool
  deriving DecidableEq, Repr, Inhabited

/-- The summaries of a review-stuck notice a review writes (`review.go:1333-1334`). -/
def reviewByAnswer : String := "the reviewer's review"
def reviewByOther : String := "a review that is not the reviewer's answer"

/-- `record.PhaseAt` (`record/plan.go:781-805`): a task passed or done stands in done whatever its place (so does a task
that left, a state the copy's lines do not hold); any other in the phase of the step at its place, and in admitted at
no step. Unlike the core's `standing`, which gives a passed task its step's phase. -/
def enginePhaseAt (t : Task) : Phase :=
  if t.state == TaskPassed || t.state == TaskDone then Done
  else
    let (step, ok) := stepAt t t.«at»
    if ok then step.phase else Admitted

/-- `TaskScope.standing` (`workflow/scope.go:44-49`, `record.StandingOfTask` `record/record_holds.go:107-120`,
`TaskStanding` over `PhaseAt`): a held task stands held (its hold from `enginePhaseAt`), a task waiting on its children
awaiting them, a done task whose merge waits for its close verifying, any other at `enginePhaseAt`. -/
def engineStanding (t : Task) : Phase :=
  if t.state == TaskHeldForChildren || t.state == TaskHeld then Held
  else if t.state == TaskAwaitingChildren then AwaitingChildren
  else if t.state == TaskVerifying then Verifying
  else enginePhaseAt t

/-- `TaskScope.standsAt` (`workflow/scope.go:66-68`, `record.StandsAtOf` `record/project.go:241-246`): a parent held
for its children stands at its retro, a held task at the phase its hold is from (`enginePhaseAt` of its place), any
other where it stands (`engineStanding`). -/
def engineStandsAt (t : Task) : Phase :=
  if t.state == TaskHeldForChildren then Retro
  else if t.state == TaskHeld then enginePhaseAt t
  else engineStanding t

/-- `TaskScope.reviewerRunsAt` outside a join (`scope.go:101-103`): the issue's running steps (`record.RunningOf`,
`record/record_running.go:113-138`) hold the task's step at its place as the reviewer's at phase `p`. A running step is
a step of a task running or held whose step waits for nothing (`pods.RunningColumn`, `pods/pods.go:389-391`:
`t.state in ('running', 'held') and t.step_wait = ''`): no wait for its join, its agent or its attestation. -/
def engineReviewerRunsAt (t : Task) (p : Phase) : Bool :=
  let (step, ok) := stepAt t t.«at»
  ok && step.role == Reviewer && step.phase == p && (t.state == TaskRunning || t.state == TaskHeld) &&
    t.wait == ""

/-- `TaskScope.reviewRoundStands` (`scope.go:144-147`), no join reachable. -/
def reviewRoundStands (t : Task) : Bool :=
  engineStandsAt t == Reviewing || engineReviewerRunsAt t (engineStandsAt t)

/-- `TaskScope.reviewRoundOpen` (`scope.go:135-138`), no join: the round is judged at reviewing (`roundAt`,
`scope.go:152-157`) only where this holds. -/
def reviewRoundOpen (t : Task) : Bool :=
  engineStanding t == Reviewing || engineReviewerRunsAt t (engineStanding t)

/-- The engine's `reviewRound` (`review.go:1502-1530`) at `roundAt`: the task's own pull request, then each open linked
one for the task that works the links (`roundPullsOn`, `:1634-1645`), on the copy's `pullRound` (`:1549-1609`). -/
def engineReviewRound (s : State) (t : Task) (row : Row) («at» : Core.Time) : Round := Id.run do
  if !reviewRoundOpen t then
    return default
  let mut own : Option PullRequest := none
  if s.pullRequest.state != "" then
    own := some s.pullRequest
  let mut r := pullRound «at» row row.decision own true
  if r.outcome == .roundRejected || !worksLinks t then
    return r
  let mut i := 0
  for other in s.linked do
    if other.state != PullRequestOpen then
      i := i + 1
      continue
    let o := { pullRound «at» row other.decision (some other) false with other := i + 1 }
    if o.outcome == .roundRejected then
      return o
    else if o.outcome == .roundStuck && r.outcome != .roundStuck || o.outcome == .roundOpen && r.outcome == .roundApproved then
      r := o
    i := i + 1
  return r

/-- The engine's tell to the architect or to the reviewer (a notice, an enqueued role message or prompt): a write to the
engine's outbox, so it mints no effect of the core's (FactNext §5 item 1): it is listed with no id, and `lastEffect`
stays. -/
def engineTell (st : Stepping) (e : Effect) : Stepping := { st with effects := st.effects ++ [e] }

/-- `after`, a write of a copy's function, with what Go's transition writes none of put back as in `before`: `runs`,
`owed`, `agentWaiters`, `runningAgents`, the core's effect allocator and its effects (FactNext §5 item 1: the start is
handed off, `workflow/effects_starts.go:152-153`, `effects_tasks.go:89-99`, and its run opens at the start,
`record.StartRun`). -/
def keepCore (before after : Stepping) : Stepping :=
  { after with s.runs := before.s.runs, s.owed := before.s.owed, s.agentWaiters := before.s.agentWaiters,
               s.runningAgents := before.s.runningAgents, s.lastEffect := before.s.lastEffect,
               effects := before.effects }

/-- A task the record holds done (`record.TaskDone`): the loader reads it as done, or verifying where its issue's close
waits (`corerun/workflowcore/line.go:213-217`). A task that left (`record.TaskLeft`) also loads as done (`:218-219`),
which the copy's state cannot tell apart. -/
def recordDone (t : Task) : Bool := t.state == TaskDone || t.state == TaskVerifying

/-- The engine's `inputDone` (`attestation.go:420-428`): `need` is record-done, or its steps passed and its work is on
main (`onMain` `:411-415`): its own pull request merged as the issue's work (`ownPullRequestMerged`,
`record.IssueMerged`), or the base of its branch holds its passed head (`passedHeadOnBase`, the copy's
`passedHeadOnMain`), as the copy's `onMain` reads it. -/
def engineInputDone (need : Task) : Bool :=
  recordDone need || stepsPassed need && onMain need

/-- The engine's `inputsDone` (`attestation.go:431-442`): each need `engineInputDone`. -/
def engineInputsDone (tasks : List Task) (t : Task) : Bool :=
  t.needs.all fun id => (taskOf tasks id).2 && engineInputDone (taskOf tasks id).1

/-- The read of `t`'s own head that stands. The engine reads `record.StoredPlan.ReadStands(task, evidence)`
(`attestation.go:92`, `:628`), which asks that a read of the joined head stands **and** that it compared the inputs the
task needs now (`ReadCompared`). The copy's state holds the digest (`Task.readCompared`, `readComparedKnown`), so the
model reads Go's whole condition: the copy's `readStands`. -/
def engineOwnHeadCovered (s : State) (t : Task) : Bool := readStands s t

/-- The engine's `passedHeadCurrent` (`attestation.go:91-98`): the read stands (`engineOwnHeadCovered`) and the task's
own pull request, where it has one, is at its joined head. -/
def enginePassedHeadCurrent (s : State) (t : Task) : Bool :=
  engineOwnHeadCovered s t && (t.pullState == "" || t.pullHead == t.joinedHead)

/-- One round of the engine's `finishAttested` (`attestation.go:100-152`): each passed task's attested heads told
(`tellAttestedHeads`, the told marks the core loads), its read asked, and each passed task whose join is current,
attested and covered, whose needs are done (`engineInputsDone`) and whose passed head is current, made done. -/
def engineFinishPass (st : Stepping) : Stepping := Id.run do
  let round := st.s
  let mut st := st
  for t in round.tasks do
    if !implements t || !stepsPassed t then
      continue
    for a in round.evidence do
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass then
        st := keepCore st (tellInputHead st t.id t.passedHead "passed" a.readHead)
  let mut i := 0
  for t in round.tasks do
    if t.state != TaskPassed then
      i := i + 1
      continue
    if !joinedCurrent round.tasks t || !taskAttested round t.id || !attesterCovered round t t.id ||
        !containsAttestationHeads round t || !engineInputsDone round.tasks t || !enginePassedHeadCurrent round t then
      i := i + 1
      continue
    let done := st.s.tasks.getD i default
    st := { st with s.tasks := putTask st.s.tasks i { done with state := TaskDone, wait := "" } }
    i := i + 1
  return st

def engineFinishRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := engineFinishPass st
    if doneTasks next.s.tasks == doneTasks st.s.tasks then next else engineFinishRounds fuel next

/-- The engine's `finishAttested`: rounds until one makes no task done. -/
def engineFinishAttested (st : Stepping) : Stepping :=
  engineFinishRounds (st.s.tasks.length + 1) st

/-- The engine's `mergeAttested` (`attestation.go:364-407`): finish; a task whose work is on main (`onMain`: its own pull
request merged as the issue's work, or the base of its branch holds its passed head) asks no read of its head and passes
once every other task holds it no more (`engineInputDone`), LEGION's decision of 2026-12-18 15:49Z; any other task asks
its read, waits on the same other tasks, and passes on its own cover, which counts a fail of another input on main
(`attesterCovered` read for `t`). -/
def engineMergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  if !st.s.attests then
    return (true, st)
  let st := engineFinishAttested st
  let t := st.s.tasks.getD ti default
  for u in st.s.tasks do
    if u.id != t.id && !engineInputDone u then
      return (false, st)
  if onMain t then
    return (true, st)
  return (enginePassedHeadCurrent st.s t && joinedCurrent st.s.tasks t && taskAttested st.s t.id &&
    attesterCovered st.s t t.id && containsAttestationHeads st.s t, st)

/-- The engine's `failureOnMain` (`attestation.go:465-471`; LEGION 2026-12-18 17:14Z (2)): the failure names tasks and
none of them can go back, each one's work being on main (`returnable` `:446-459`, which reads `onMain`), as the core's
`onMainFailure` reads it. -/
def engineFailureOnMain (s : State) (failed : List String) : Bool :=
  !failed.isEmpty && failed.all fun id => onMain (taskOf s.tasks id).1

/-- The engine's `githubDecides` (`attestation.go:538-544` at infra-6532/t-g1-wom-p2-go eb0387c4): a review on GitHub,
an approval or a request for changes, counts in the review step of `t` unless `t`'s own work is already on main
(`ownWorkOnMain`: the round's own pull request merged, or the base of its branch holds its passed head; the copy's
`onMain`) or every input the step attests is (`failureOnMain` of the inputs attested at `reviewPosition`, `:548-553`,
the task's own place outside a join, which plan validation refuses; the copy's `engineFailureOnMain` of
`attestedInputs`). Where it does not, the report of the step's agent alone decides the step (INFRA-3570 spec v135, "A
review round"; LEGION's rulings of 2026-12-20 12:06Z, and 18:41Z for an attester, whose work is its inputs), as the
core's `githubDecides` reads it. -/
def engineGithubDecides (s : State) (t : Task) : Bool :=
  !onMain t && !engineFailureOnMain s (attestedInputs s t t.«at»)

/-- The engine's `rejectionReturnsWork` (`attestation.go:611-650`): a rejection whose failure is not main's is applied;
one whose failure is main's is not, and the reviewer is told once, under the processed mark
`attestation-failure-on-main` keyed on the issue, its generation, the task, the reviewer's entry, the join attempt,
the rejected pull request and the head of the decision that rejected it (`:621-638`), the core's told record
(`tellReviewerOnce`), a mark the core loads (`corerun/workflowcore/load.go`). `other` is the linked pull request the
review rejected (0 for the task's own), which names the pull request and head the words carry: a linked one at the
head its decision read, else its head (`rejectedPull`, Go `:625-633`). The words are the core's (`:640-647`): where the
request fails `t` alone, `ownRequestOnMainWords`, else `inputsRequestOnMainWords` naming the failed tasks in order;
each leaves the verdict to the reviewer's completion. The engine enqueues a `record.CapPrompt`; the copy's effects
have no kind for a prompt, so the role message stands for it, with no id. The reviewer it tells is `entryWorker`'s
(`engine_workers.go:426-447`): the claim of the reviewer's run at its entry, else the claim its step's start runs it
on, the copy's `reviewerClaim`; it errs only where the issue's project names no token, which the copy's state cannot
hold. -/
def engineRejectionReturnsWork (st : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    Bool × Stepping := Id.run do
  if !engineFailureOnMain st.s failed then
    return (true, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let (pull, head) := rejectedPull st.s t row other
  let told : Told := { kind := ToldFailureOnMain,
                       key := s!"{st.s.issue}:{st.s.generation}:{t.id}:{entry.entry}:{t.joinAttempt}:{pull}:{head}" }
  if st.s.told.contains told then
    return (false, st)
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := reviewerClaim st.s t
  let body := if failed == [t.id] then ownRequestOnMainWords pull head t.id
    else inputsRequestOnMainWords pull head t.id failed.mergeSort
  st := engineTell st { (default : Effect) with
    kind := EffectRoleMessage
    message := { «to» := reviewer, role := Reviewer, body := body } }
  return (false, st)

/-- The engine's `tellRequestOnMain` (`attestation.go:703-742`): the reviewer of `t`, whose step GitHub does not decide
(`engineGithubDecides` false), is told once of the request for changes of its round, as the core's `tellRequestOnMain`
tells it (`tellReviewerOnce`, `Review.lean`): the told record of kind `attestation-failure-on-main` keyed on the issue,
its generation, `t`, the entry of `t`'s reviewer run, `t`'s join attempt, the rejected pull request and the head of the
decision that rejected it (`rejectedPull`; Go `:722-732`), and the core's words (Go `:737-740`): where `t`'s own work is
on main (`ownWorkOnMain`, the copy's `onMain`), `ownRequestOnMainWords`; else every input the step attests is on main,
and `inputsRequestOnMainWords` names those inputs in the plan's order (`attestedInputs`). Either way the request decides
nothing, and the verdict of the step's completion does (LEGION's rulings of 2026-12-20 12:06Z and 18:41Z). The prompt
goes as `engineRejectionReturnsWork`'s does.
-/
def engineTellRequestOnMain (st : Stepping) (t : Task) (row : Row) (other : Nat) : Bool × Stepping := Id.run do
  let (pull, head) := rejectedPull st.s t row other
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let told : Told := { kind := ToldFailureOnMain,
                       key := s!"{st.s.issue}:{st.s.generation}:{t.id}:{entry.entry}:{t.joinAttempt}:{pull}:{head}" }
  if st.s.told.contains told then
    return (false, st)
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := reviewerClaim st.s t
  let body := if onMain t then ownRequestOnMainWords pull head t.id
    else inputsRequestOnMainWords pull head t.id (attestedInputs st.s t t.«at»)
  st := engineTell st { (default : Effect) with
    kind := EffectRoleMessage
    message := { «to» := reviewer, role := Reviewer, body := body } }
  return (false, st)

/-- The engine's `rejectedAttestation` (`attestation.go:555-633`). Where GitHub does not decide the step (`:576-581`,
`engineGithubDecides` false: `t`'s own work, or every input its step attests, is on main) no rejection fails anything,
whatever pull request it rejected: before any input is read, nothing is applied and its reviewer is told once
(`engineTellRequestOnMain`), as the core's review case tells the request (`tellRequestOnMain`, `Review.lean`), on any
plan (`engineSettleReview`). The engine reads on main both ways R7 names, as the core's `onMain` does: the round's own
pull request merged (`record.IssueMerged` of `own`, the one `settleReview`'s guard reads), or the base of the task's
branch holds its passed head (`passedHeadOnBase`, the copy's `passedHeadOnMain`). A task that implements is failed by
its own review, and a rejection of a linked pull request is of other work: both are applied. A task that implements
nothing fails its inputs: no attested input, applied; the inputs this entry and join attempt failed, applied where each
failed at the decision's head and the input's passed head, and where the failure is not main's; else one input and a
decision, a fail written where the decision's head is constructed from its passed head, and only where the failure is
not main's. A clarification it sends (`clarifyAttestationFailure`) is a prompt and a processed mark of a kind the core
does not load. -/
def engineRejectedAttestation (st : Stepping) (t : Task) (row : Row) (other : Nat) : Bool × Stepping := Id.run do
  if !engineGithubDecides st.s t then
    return engineTellRequestOnMain st t row other
  if implements t then
    return (true, st)
  let inputs := attestedInputs st.s t t.«at»
  if inputs.length == 0 then
    return (true, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let decided := decisionHeld row.decision
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length > 0 && decided then
    for id in failed do
      let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
      let (input, _) := taskOf st.s.tasks id
      if a.readHead != row.decision.head || a.sourceHead != input.passedHead then
        return (false, st)
    return engineRejectionReturnsWork st t row failed other
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  let (returns, st) := engineRejectionReturnsWork st t row [input.id] other
  if !returns then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence (stampFail st.s.tasks failedAt) })

/-- The engine's `waitAttestation` (`attestation.go:331-345`): the task's step waits for its attestation; nothing
else of the core's is written (no owed start withdrawn, no occupant forgotten: FactNext §5 item 1). -/
def engineWait (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.wait == WaitAttestation then st
  else { st with s.tasks := putTask st.s.tasks ti { t with wait := WaitAttestation } }

/-- A move's arrive marks the issue moved (`arrive`, `engine_transition.go:459`). -/
def arrived (st : Stepping) : Stepping := { st with s.movedAt := st.«at» }

/-- What `startMove` (`engine_transition.go:333-338`) writes of the core's on the task at `ti`, which has just moved to
its place: the starting role's handoff cleared (`clearHandoff`, the copy's `enteredRow`), and with it a linked pull
request's decision on an entry into reviewing (`review.go:1134-1136`); and the take of a merge already made into
verifying (`takesMergeAtMove`). The start itself is handed off and writes nothing of the core's (FactNext §5 item 1).
LEGION's decision of 2026-12-17 22:45Z, the seven obsolete holds, deletes the children's and the retro's holds of the
move (`no-obsolete-hold-for-go.md`: `engine_transition.go:211-261`), so none holds it. -/
def engineEnter (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let (step, ok) := stepAt t t.«at»
  if !ok then
    return st
  let mut st := st
  let (row, stands) := enteredRow st.s t step
  if stands then
    st := { st with s.rows := putRow st.s.rows row }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  if step.phase == Merging && takesMergeAtMove st.s t then
    let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
    st := { st with s.mergerOwed := ran && entry.given,
                    s.tasks := putTask st.s.tasks ti { t with state := TaskVerifying } }
  return st

/-- Go's `cmp.Or` of two heads: `head` where it names one, else `told`. -/
def orTold (head told : String) : String := if head == "" then told else head

/-- Where no head is told, `orTold` is the head it reads. -/
theorem orTold_empty (head : String) : orTold head "" = head := by
  unfold orTold
  by_cases h : head = "" <;> simp [h]

/-- Go's `reportedReviewHead` (`join.go:251-265` at infra-6532/t-g1-wom-p2-go 71ea1ca8): the head the report of the
reviewer's step decides that step at where GitHub does not decide it, the core's `passedReviewHead` there, an approval
counting. An attester whose inputs are on main and whose own work is not passes at its joined head, the head its review
read; a task whose own work is on main at the head its completion reported, or, where it reported none, at the head of
an approval its row holds; `told` where none of these names a head. Go reads the approval's case as
`row.HandoffCommit == ""` and the decision approved; the copy writes the two conjuncts in the core's order. -/
def engineReportedReviewHead (t : Task) (row : Row) (told : String) : String :=
  if !onMain t && t.joinedHead != "" then t.joinedHead
  else if row.decision.state == DecisionApproved && row.commit == "" then orTold row.decision.head told
  else orTold row.commit told

/-- `transition(TriggerReviewApproved)` (`engine_transition.go:47-49`, its body `transitionReporting` `:56-354`) on the
task at `ti`, `row` its reviewer's row: the pass's head recorded at its last implementation step or its last step
(`:130-163`), the approval's head where GitHub decides the step, else the head the report decides at
(`engineReportedReviewHead`, the core's `passedReviewHead`; Go 51181cf8); at the step before its merge the engine's gate
(`:164-172`, `engineMergeAttested`), shut leaving the task waiting for its attestation; else the task arrives at its
next place, or passes its last (`doneState`), and the start of that place is handed off (`engineEnter`). No linger guard
(`:89-91`, deleted by the holds' note); `none` where Go errs. -/
def engineMoveOn (st : Stepping) (ti : Nat) (row : Row) : Option Stepping := do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let mut head := if decisionHeld row.decision then row.decision.head else row.commit
    if !engineGithubDecides st.s t then
      head := engineReportedReviewHead t row ""
    if head == "" && t.pullState != "" then
      head := t.pullHead
    if implemented || !implements t then
      t := { t with passedHead := head }
    t := { t with joinedHead := head }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  if st.s.attests && merges t && lastStep && t.«at» < Int64.ofNat t.line.length then
    let (ready, gated) ← engineMergeAttested st ti
    st := gated
    if !ready then
      return engineWait st ti
  t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti { t with state := doneState st.s t, wait := "" } }
    return arrived st
  st := { st with s.tasks := putTask st.s.tasks ti { t with «at» := t.«at» + 1, wait := "" } }
  return engineEnter (arrived st) ti

/-- The inputs a return of `t`'s report sends back (`attestation.go` at infra-6532/t-g1-wom-p2-mig d1541f1a): the set
the settlement resolved (`named`, the report's own failed tasks, `engineReportNamed`) where its move carries one, since
the evidence alone can hold a read where GitHub still decided the step and name no failed input at all; else the fail
evidence of the report's run at `entry` and `t`'s join attempt (`failedInputs`). -/
def engineReturnNamed (s : State) (t : Task) (entry : Int64) (named : List String) : List String :=
  if named.isEmpty then failedInputs s t t.«at» entry else named

/-- The heads a return tells of a failed input `id` of `t`'s step (`tellInputHead`): its evidence's source and read
heads, or, where no evidence of it is kept at that step (the report named it, d1541f1a), the input's own passed head and
the head `t`'s join read. -/
def engineFailedHeads (s : State) (t : Task) (id : String) : String × String :=
  if (evidenceOf s.evidence id t.id t.«at»).2 then
    ((evidenceOf s.evidence id t.id t.«at»).1.sourceHead, (evidenceOf s.evidence id t.id t.«at»).1.readHead)
  else ((taskOf s.tasks id).1.passedHead, t.joinedHead)

/-- The engine's `returnAttested` (`attestation.go:216-329`) on the attester at `ti`: no failed input of its reviewer's
entry errs (`:254-256`); else it waits for its attestation (`:257-259`). The failed inputs are the set the settlement
resolved where a report-decided move carries one (`named`, d1541f1a), else the evidence's (`engineReturnNamed`). No
return can take back work already on main (R7; Go 10fb179c, the core's `returnAttested` and `revocable`): of the failed
inputs, only those whose work is not on main (`onMain`) are returnable. Each returnable input's heads are told
(`tellInputHead` of `engineFailedHeads`, the told marks the core loads), and each returnable input whose record state is
passed, and only such (`:285-288`, FactNext §5 item 3), is returned to its last implementation step, its pass counted
(`recordPass`), its start handed off; one with no implementation step errs (`:289-292`). A failed input on main is told
to nobody and not sent back; Go records its defect instead (`recordJoinedFailures`), which the copy's state does not
hold. The rejection reaches it where GitHub decides the attester's step (`engineRejectedAttestation`,
`engineGithubDecides`), with no resolved set, and the report's fail where it does not (`engineByReport`), with the set
its report named. The core's revocable returns (`input-return-for-go.md`, `rule-2-for-go.md`) change the core's
`returnAttested`, not the review path's; the children's hold of a returned input (`:299-317`) is deleted by the holds'
note. -/
def engineReturnAttested (st : Stepping) (ti : Nat) (row : Row) (named : List String := []) : Option Stepping := do
  let t := st.s.tasks.getD ti default
  let (entry, _) := entryRun st.s.runs t.id t.«at» row.role
  let failed := engineReturnNamed st.s t entry.entry named
  if failed.isEmpty then
    failure
  let returnable := failed.filter fun id => !onMain (taskOf st.s.tasks id).1
  let mut st := engineWait st ti
  for id in returnable do
    let heads := engineFailedHeads st.s t id
    st := keepCore st (tellInputHead st id heads.1 "failed" heads.2)
  -- Each fail of an input the return sends back keeps the receipt of that return (`markReturned`, Go's engine
  -- `returnAttested` past `PutAttestation`), as the core's return keeps it. An input the report named with no
  -- evidence of this step is no row to mark.
  for id in returnable do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    if input.state != TaskPassed then
      continue
    let place := lastImplementation input
    if place == 0 then
      failure
    let returned := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
    st := { st with s.tasks := putTask st.s.tasks ii returned }
    st := { st with s.evidence := markReturned st.s.evidence st.s.tasks id t.id t.«at» }
    st := engineEnter (arrived st) ii
  return st

/-- `transition(TriggerReviewRejected)` (`engine_transition.go:56-129`, `:187-236`, `:268-338`) on the task at `ti`: an
attester on an attesting plan returns its failed inputs (`:103-105`, `engineReturnAttested`); any other task returns to
the implementation step before its review (`returnOf`, `workflow/line.go:767-783`), its pass counted. Where none comes
before it, Go stops the task (`:109-111`, `stopUnreturned`); LEGION's decision of 2026-12-18 15:01Z (R7: the step runs
again itself, as one return) deletes that stop on this path (`no-obsolete-hold-for-go.md` §8: `engine_transition.go:111`,
`line.go:767-783`), so the step runs again at its own place (`returnPlace`, FactNext §5 item 4). No linger guard. A
report-decided move carries the set its settlement resolved (`named`, d1541f1a) to the attester's return. -/
def engineReturnWork (st : Stepping) (ti : Nat) (row : Row) (named : List String := []) : Option Stepping := do
  let t := st.s.tasks.getD ti default
  if st.s.attests && !implements t && (attestedInputs st.s t t.«at»).length > 0 then
    return (← engineReturnAttested st ti row named)
  let back := { t with «at» := returnPlace t 0, pass := t.pass + 1, wait := "" }
  let st := { st with s.tasks := putTask st.s.tasks ti back }
  return engineEnter (arrived st) ti

/-- `recordReview` (`review_round.go:367-386`): an issue whose key names no claim keeps the head as the row's reviewed
commit; any other also files it in the row's history under the run's claim at the run's entry (`RecordReview`,
`record/phase_rows.go`; `reviewRunRow`, `review_round.go:93-98`). -/
def recordReview (s : State) (row : Row) (run : Run) (head : String) : Row :=
  if !isIssueKey s.issue then { row with reviewedHead := head }
  else { row with reviews := putReviewRead row.reviews { claim := run.claim, head, entry := run.entry },
                  reviewedHead := head }

/-- `seeReview` (`review.go:1305-1311`): a review with an id that is fresh is consumed, its order written as the pull
request's `ReviewSeen`, no field of the copy's, by a write that is news and marks the issue moved
(`pullrequest.go:139`, `:312-325`). -/
def seeReview (st : Stepping) (v : ReviewFact) : Stepping :=
  if v.hasId && v.fresh then { st with s.movedAt := st.«at» } else st

/-- `tellStuckMergeState` (`review.go:1830-1861`): told already, nothing; else the reviewer's role message, the told
mark on the decision the round is stuck on (`markStuckTold`, `:1867-1877`), and the notice, whose summary `said` is the
fact that wrote it. Its linger guard (`:1836-1838`) is deleted by the holds' note. -/
def engineTellStuckMergeState (st : Stepping) (t : Task) (row : Row) (r : Round) (said : String) : Stepping := Id.run do
  let mut st := st
  let mut d := row.decision
  if r.other > 0 then
    d := (st.s.linked.getD (r.other - 1) default).decision
  let mut finding : StuckTold := { state := r.state, hold := "" }
  if r.hold != "" then
    finding := { state := "", hold := r.hold }
  let findings := toldFindings d r.head
  if findings.contains finding then
    return st
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := engineTell st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := reviewer, role := Reviewer, body := stuckRoleMessageWords r.reason } }
  d := { d with toldHead := r.head, toldState := r.state, told := findings ++ [finding] }
  if r.other > 0 then
    let linked := st.s.linked
    st := { st with s.linked := linked.set (r.other - 1) { linked.getD (r.other - 1) default with decision := d } }
  else
    st := { st with s.rows := putRow st.s.rows { row with decision := d } }
  st := engineTell st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := said, why := r.reason } }
  return st

/-- `tellStuckReview` (`deferred_review.go:117-133`): the architect hears of the stuck round, under the reviewer's
topic where the reviewer's claim is an issue's. -/
def engineTellStuckReview (st : Stepping) (t : Task) (r : Round) (said : String) : Stepping := Id.run do
  let mut topic := ""
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  return engineTell st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := said, why := r.reason,
      topic } }

/-- `settleReview`'s round stuck other than on the merge state (`review.go:1780-1806`): undecided and not the
reviewer's answer, a deferral of this head waits, one of another head is cleared (`clearDeferredReview`), and a reviewed
head in conflict owed a merge forward waits; a round stuck as before tells nothing; else the architect hears
(`tellStuckReview`, `deferred_review.go:117-133`). Its linger guard (`review.go:1803-1805`) is deleted by the holds'
note. -/
def engineStuckRound (st : Stepping) (t : Task) (row : Row) (before r : Round) (answered : Bool) (said : String) :
    Stepping := Id.run do
  let mut st := st
  let mut stuck := st.s.pullRequest
  let mut has := st.s.pullRequest.state != ""
  if r.other > 0 then
    stuck := st.s.linked.getD (r.other - 1) default
    has := true
  if r.cause == .stuckUndecided && has && !answered then
    if row.decision.deferred != default then
      if deferredFor row stuck then
        return st
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    if reviewedConflictingHead row stuck && owedMergeForward st.s stuck (engineStanding t) then
      return st
  if r.stuckAs before then
    return st
  return engineTellStuckReview st t r said

/-- Go's `reportNamed` (`join.go` at infra-6532/t-g1-wom-p2-go 2c7f7caf): the tasks the report on `row`, of `t`'s step
at its place, named failed: none at a step that attests no input, else the list its row keeps (`row.FailedTasks`).
Go falls back to the step's fail evidence (`failedInputs`) for a row that keeps no list (null: a row a release before
its migration wrote). The copy's rows always keep their list, since the core writes `failedTasks` with every completion
(`completedRow`), so that branch has no counterpart in the copy. Fail evidence the report did not name is GitHub's: the
core writes it where a request for changes made the report fail (`attestationsKept`), and it names no failure of the
report. -/
def engineReportNamed (s : State) (t : Task) (row : Row) : List String :=
  if (attestedInputs s t t.«at»).isEmpty then [] else row.failedTasks

/-- Go's `namedFailures` (`join.go` at 2c7f7caf): each task the failed report of the step of `t`'s join at `place`
fails, as the core names them (`namedFailed`): at a step that attests no input, `t` itself; at one that attests inputs,
the inputs its report named (`named`, `engineReportNamed`), else the step's one input where it attests one; none
otherwise. -/
def engineJoinNamed (s : State) (t : Task) (place : Int64) (named : List String) : List String :=
  let inputs := attestedInputs s t place
  if inputs.isEmpty then [t.id]
  else if !named.isEmpty then named
  else if inputs.length == 1 then inputs
  else []

/-- `settleJoin`'s reading of the failed steps of a join (`joinedFailures`, `join.go` at a6b810db): whether the join
goes on as after a pass. Each failed step is its place, the tasks its report named and whether its report decides it (a
tester's, or a reviewer's GitHub does not decide, `byReport`). The join goes on where every failed step's report decides
it and fails only work already on main (`engineFailureOnMain` of `engineJoinNamed`, the core's `onMainFailure`), which
no return can take back (R7; LEGION's ruling of 2026-12-21 11:46:41Z); else it returns (`returnJoin`). Before a6b810db
any failed step returned it. What the join writes on either way, the defect of each failed task on main under the core's
failure key and the tell that the fail stands (`recordJoinedFailures`), is the join walk's, which the copy does not
hold. -/
def engineJoinGoesOn (s : State) (t : Task) (failed : List (Int64 × List String × Bool)) : Bool :=
  failed.all fun f => f.2.2 && engineFailureOnMain s (engineJoinNamed s t f.1 f.2.1)

/-- Go's `passAttestedByReport`'s write of one input `id` (`review.go:1959-1979` at infra-6532/t-g1-wom-p2-go 7c46b7a8):
`t`'s read of `id` at its place, of the run at `entry` and `t`'s join attempt, becomes a pass, at the same read head. -/
def enginePassRead (ev : List Attestation) (t : Task) (entry : Int64) (id : String) : List Attestation :=
  if (evidenceOf ev id t.id t.«at»).2 && (evidenceOf ev id t.id t.«at»).1.entry == entry &&
      (evidenceOf ev id t.id t.«at»).1.attempt == t.joinAttempt &&
      (evidenceOf ev id t.id t.«at»).1.verdict == VerdictRead then
    putAttestation ev { (evidenceOf ev id t.id t.«at»).1 with verdict := VerdictPass }
  else ev

/-- `enginePassRead` of each input in turn. -/
def engineReadsToPasses (t : Task) (entry : Int64) : List String → List Attestation → List Attestation
  | [], ev => ev
  | id :: rest, ev => engineReadsToPasses t entry rest (enginePassRead ev t entry id)

/-- Go's `passAttestedByReport`: each read of an input `t`'s step attests, of the run at `entry` and `t`'s join
attempt, kept as a pass, as the core keeps a reviewer's pass where its report decides the step (`attestationOf`). -/
def enginePassAttestedByReport (st : Stepping) (t : Task) (entry : Int64) : Stepping :=
  { st with s.evidence := engineReadsToPasses t entry (attestedInputs st.s t t.«at») st.s.evidence }

/-- Go's `joinedStep.passed` of a reviewer's step its report decides (`byReport`; `join.go` at
infra-6532/t-g1-wom-p2-go 845d8e1e): the report fails as the core's `reportFails` reads a report where GitHub does not
decide (`reportPasses_core`): its verdict is a fail, or it names a failed input (`named`, Go's `reportNamed`, the copy's
`engineReportNamed`: since 2c7f7caf the tasks its row keeps) and is not itself a pass. It passes otherwise. -/
def engineReportPasses (verdict : String) (named : List String) : Bool :=
  verdict != VerdictFail && (verdict == VerdictPass || named.isEmpty)

/-- Go's `reportStale` (`review.go` at bc6afda6): the report of the review step of `t`, an attester on a plan that
attests at a step that attests inputs, no longer decides that step where its join holds an input's head no longer
(`joinedCurrent`), or where its own pull request left the head its review read (its joined head) and the report is no
fail of work on main alone (`mergedFailure`), as the core's settle rejoins such an attester (`settleAttestations`:
`joinedCurrent`, `left`, `mayRejoinAttester`; `ReviewLeft`). A task that implements, or a step that attests nothing, is
never stale here. The task's own pull request is the copy's `pullState` and `pullHead` (Go's `own`). -/
def engineReportStale (s : State) (t : Task) (mergedFailure : Bool) : Bool :=
  s.attests && !implements t && !(attestedInputs s t t.«at»).isEmpty &&
    (!joinedCurrent s.tasks t ||
      t.pullState != "" && t.joinedHead != "" && t.pullHead != t.joinedHead && !mergedFailure)

/-- Go's `settleByReport`'s record of the accepted report as the review the history holds as read (`review.go` at
infra-6532/t-g1-wom-p2-go 8d7b925c): the commit the report names, where it names one and the reviewer's run of the
task's place is found (`run.Entry.Task != ""`), recorded on the reviewer's row (`recordReview`) and the row stored
(`PutPhase`) before the move, which carries the recorded row. -/
def engineRecordReport (st : Stepping) (t : Task) (row : Row) : Stepping × Row :=
  let found := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  if row.commit != "" && found.2 then
    ({ st with s.rows := putRow st.s.rows (recordReview st.s row found.1 row.commit) },
      recordReview st.s row found.1 row.commit)
  else (st, row)

/-- Go's `settleByReport` past its tell (`review.go` at 2c7f7caf), outside a join, which plan validation refuses: the
report of the reviewer of the task at `ti` decides its step, by the tasks its row keeps as named failed
(`engineReportNamed`). Go reads a row that keeps no list (null, written before its migration) by its fail evidence and
retries the review where that evidence stands beside a request for changes (ed817aac, 11c8afb9, 358d6eb3, now
`row.FailedTasks == nil` only); the copy's rows always keep their list, so that branch has no counterpart in the copy.

- A report that does not pass (`engineReportPasses`, Go 845d8e1e) and names no task (a step attesting several, none
  named) moves nothing.
- A stale report decides nothing (`engineReportStale`, Go bc6afda6): the step waits for its attestation, and the core's
  settle of the fact rejoins the task at its first attesting step, its attempt and pass raised, the superseded round
  cleared (`ReviewLeft`, `rejoinAttester`; Go 23bba9d5).
- Otherwise the report is the review the history holds as read (`engineRecordReport`, Go 8d7b925c). A pass passes the
  step (`TriggerReviewApproved`, `engineMoveOn`, at the head the report decides at), its reads of the step's inputs
  kept as passes (`enginePassAttestedByReport`). A fail of work on main goes on as after a pass (`engineJoinGoesOn`, Go
  `joinedFailures`); any other fail returns the work (`TriggerReviewRejected`, `engineReturnWork`).

Go records the defect of each failed task on main and tells the reviewer once (`recordJoinedFailures`), ends the
reviewer's run at the report's head, failed for a fail of work on main (`nameJoinEnds`; 45eb71bf), and binds the slot
only for a report that passes, from the settlement's reading (d76ad4ea, af0e13b2): the copy's state holds neither the
defect record, the run's end nor a slot binding. -/
def engineByReport (st : Stepping) (ti : Nat) (row : Row) : Option Stepping :=
  let t := st.s.tasks.getD ti default
  let entry := (entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer).1.entry
  let named := engineReportNamed st.s t row
  let passes := engineReportPasses row.verdict named
  let goesOn := engineJoinGoesOn st.s t [(t.«at», named, true)]
  if !passes && (engineJoinNamed st.s t t.«at» named).isEmpty then some st
  else if engineReportStale st.s t (!passes && goesOn) then some (engineWait st ti)
  else if passes then
    engineMoveOn (enginePassAttestedByReport (engineRecordReport st t row).1 t entry) ti (engineRecordReport st t row).2
  else if goesOn then engineMoveOn (engineRecordReport st t row).1 ti (engineRecordReport st t row).2
  else engineReturnWork (engineRecordReport st t row).1 ti (engineRecordReport st t row).2 named

/-- Go's `settleByReport` (`review.go:1894-1957` at 7c46b7a8): a request for changes the round holds is told the
reviewer once and decides nothing (`engineTellRequestOnMain`); then the report decides (`engineByReport`). Its linger
guard (`TreeLingers`) is deleted by the holds' note, as the settle's other guards are. -/
def engineSettleByReport (st : Stepping) (ti : Nat) (row : Row) (r : Round) : Option Stepping :=
  let t := st.s.tasks.getD ti default
  let told := if r.outcome == .roundRejected then (engineTellRequestOnMain st t row r.other).2 else st
  engineByReport told ti row

/-- `settleReview` (`review.go:1737-1809`), no join reachable. Its moves follow Go's `transition` (FactNext §5).
First, since 7c46b7a8 (`review.go:1804-1815` there), a round of a reviewer that completed, open, of a task neither held
nor waiting, whose step GitHub does not decide, is settled by the report alone, whatever GitHub's round came to
(`engineSettleByReport`). Elsewhere
a rejection is applied by `engineRejectedAttestation` (`:1757-1762`), which runs for every task on an attesting plan
and, on any plan, for a task whose own work is on main (`ownWorkOnMain`: the round's own pull request merged, or the
base of its branch holds its passed head; the copy's `onMain`), the rejected linked pull request with it (`r.other`),
and where GitHub decides the step returns the work (`engineReturnWork`,
`:1766`); an approval of a step GitHub does not decide (`engineGithubDecides` false: the task's own work, or every input
its step attests, is on main) whose reviewer's row holds no completion (Go `!row.Completed()`) moves nothing, attests
nothing and tells no one (Go `review.go:1827-1838` at infra-6532/t-g1-wom-p2-go b2fe64dd, its inputs half at eb0387c4:
the report of the step's agent alone decides it, INFRA-3570 spec v135, "A review
round"); any other approval attests (the copy's `approveAttestation`, whose engine twin's linger guard the holds' note
deletes, `attestation.go:166-168`) and moves on (`engineMoveOn`, `review.go:1775`). The rejection's linger guard
(`review.go:1754-1756`) is deleted by the holds' note (LEGION 2026-12-17 22:45Z). `none` where Go errs, so the fact's
transaction rolls back. -/
def engineSettleReview (st : Stepping) (ti : Nat) (row : Row) (before : Round) (said : String) (answered : Bool) :
    Option Stepping := do
  let t := st.s.tasks.getD ti default
  let r := engineReviewRound st.s t row st.«at»
  if (row.commit != "" || row.record != "") && reviewRoundOpen t && engineStanding t != Held && t.wait == "" &&
      !engineGithubDecides st.s t then
    return (← engineSettleByReport st ti row r)
  if r.outcome == .roundRejected then
    let mut st := st
    if st.s.attests || onMain t then
      let (ready, failedAt) := engineRejectedAttestation st t row r.other
      if !ready then
        return failedAt
      st := failedAt
    return (← engineReturnWork st ti row)
  else if r.outcome == .roundApproved then
    if !(row.commit != "" || row.record != "") && !engineGithubDecides st.s t then
      return st
    let (ready, approved) := approveAttestation st t row
    if !ready then
      return approved
    return (← engineMoveOn approved ti row)
  else if r.outcome == .roundStuck then
    if r.cause == .stuckMergeState then
      return engineTellStuckMergeState st t row r said
    return engineStuckRound st t row before r answered said
  return st

/-- `decideEach`'s `shares` (`review.go:1205-1207`): the review is of `pr`, where `reviewed` says `pr` is the pull request
it is of (`samePullRequest`), or `pr` holds the head the review decides where the reviewed pull request merges in the
round. -/
def reviewShares (v : ReviewFact) (pr : PullRequest) (reviewed : Bool) : Bool :=
  reviewed || v.inRound && v.head != "" && pr.head == v.head

/-- `decideEach` over the round's linked pull requests (`review.go:1209-1227`): `decision` written as the decision of
each the review is of, the `i`th being the reviewed one where `v.pull = i + 1`. -/
def decideLinked (linked : List PullRequest) (v : ReviewFact) (decision : ReviewDecision) : List PullRequest :=
  go linked 1
where
  go : List PullRequest → Nat → List PullRequest
    | [], _ => []
    | pr :: rest, i => (if reviewShares v pr (v.pull == i) then { pr with decision } else pr) :: go rest (i + 1)

/-- The engine's review handler (`workflow/review.go:1049-1196`) on the state the record holds. -/
def reviewHandler (s : State) («at» : Core.Time) (v : ReviewFact) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks v.task
  let own := v.pull == 0
  -- No pull request, or none of the task's issue (`review.go:1053-1060`).
  if !found || own && s.pullRequest.state == "" || !own && v.pull > s.linked.length then
    return (s, [])
  let t := s.tasks.getD ti default
  let place := rolePlace t Reviewer
  let mut row := rowAt s.rows t.id place Reviewer
  let (entry, _) := entryRun s.runs t.id place Reviewer
  let before := if v.answered then default else engineReviewRound s t row «at»
  let said := if v.answered then reviewByAnswer else reviewByOther
  let mut st : Stepping := { s, effects := [], «at» }
  if v.decides then
    let agentWait := v.byApp && t.wait == WaitAgent
    if agentWait || v.earlierByTime then
      if agentWait then
        st := seeReview st v
      return (st.s, st.effects)
    if !v.fresh then
      return (s, [])
  let mut decides := v.decides
  let mut refused := ""
  if decides && v.refusal != "" then
    decides := false
    if v.refusalLasts then
      refused := v.refusal
  if !decides then
    if refused != "" then
      if own && row.decision.state == "" then
        row := { row with decision := { row.decision with refused } }
        st := { st with s.rows := putRow st.s.rows row }
      else if !own then
        let pr := st.s.linked.getD (v.pull - 1) default
        if pr.decision.state == "" then
          st := { st with s.linked := st.s.linked.set (v.pull - 1) { pr with decision := { pr.decision with refused } } }
    match engineSettleReview st ti row before said v.answered with
    | some settled => return (settled.s, settled.effects)
    | none => return (s, [])
  st := seeReview st v
  if !reviewRoundStands t then
    return (st.s, st.effects)
  let decision : ReviewDecision :=
    { (default : ReviewDecision) with state := v.state, head := v.head, body := v.body, person := !v.byApp }
  if worksLinks t then
    st := { st with s.linked := decideLinked st.s.linked v decision }
  if s.pullRequest.state != "" && reviewShares v s.pullRequest own then
    -- Where GitHub does not decide the step, the reviewer's own review is no report and moves no reviewed commit: the
    -- accepted report records it (`engineRecordReport`; Go `review` at 8d7b925c).
    if v.byReviewer && v.entryStands && engineGithubDecides s t then
      row := recordReview s row entry v.head
    row := { row with decision }
    st := { st with s.rows := putRow st.s.rows row }
  match engineSettleReview st ti row before said v.answered with
  | some settled => return (settled.s, settled.effects)
  | none => return (s, [])

/-- One fact of the review handler: its write, then the fact's close, the core's `Settle` at the same time. -/
def reviewFact (s : State) («at» : Core.Time) (v : ReviewFact) : State :=
  (step (reviewHandler s «at» v).1 (NewSettle «at»)).1

/-! ## The reviewer's step of a join (Go `settleJoin`, `workflow/join.go`)

Plan validation refuses every join (Joins, above), so no state of the copy holds one: `LineStep` has no `Together`,
`Task` no `JoinReported`, and the copy holds no walk of `settleJoin`. Its reading of the reviewer's step of a
tester+reviewer join (`joinedStep`, `passed`, `head`) is copied alone, over the engine's readings at the join that the
copy's state cannot hold (`JoinReadings`), so that the copy holds it to the core's reading of a review step's report.
-/

/-- What `settleJoin` reads at a join that the copy's state cannot hold: GitHub's round at the join (`reviewRound` at
`roundAt`: its outcome, whether a head or decision needs another review, whether only GitHub's merge state holds it,
whether a push is on its way while it holds an approval), the head the reviewer's run started at, else the commit the
work came from (`told`: `cmp.Or(run.StartCommit, from)`), and the head of the issue's pull request, `none` where there
is none (`pr`). -/
structure JoinReadings where
  outcome : RoundOutcome
  invalidated : Bool
  waitsOnMergeState : Bool
  codeOnItsWay : Bool
  told : String
  pull : Option String
  deriving DecidableEq, Repr, Inhabited

/-- The reviewer's `joinedStep` as `settleJoin` reads it: `waits` where the join waits for the step (`settleJoin`
returns), else whether the step passed (`passed()`), the head its report is of (`head()`), and the round's flags
`settleJoin` reads after it (`invalidated`, `waiting`, `onItsWay`). -/
structure JoinedReviewer where
  waits : Bool
  passed : Bool
  head : String
  invalidated : Bool
  waiting : Bool
  onItsWay : Bool
  deriving DecidableEq, Repr, Inhabited

/-- `settleJoin`'s reading of the reviewer's step (`join.go:203-265`, `:383-410` at 71ea1ca8, with 845d8e1e). Where
GitHub does not decide the step (`engineGithubDecides` false: the task's own work, or every input its step attests, is
on main), its report alone decides it (`byReport`; INFRA-3570 spec v135, "A review round"): a reviewer's row not
completed (Go `!row.Completed()`) holds the join, and a completed one passes as `engineReportPasses` reads its report,
named the tasks its row keeps as failed (Go's `reportNamed`, `engineReportNamed`, 2c7f7caf), at the head its report
decides at (`engineReportedReviewHead`), none of GitHub's round read. Elsewhere GitHub's round decides it, as at the
phase-2 base (22b71388): it passes on the round's approval or on an approval that waits only on GitHub's merge state
(`waiting`, the merge-state wait of a round no review invalidated), and its report is of the decision's head, or of the
pull request's head (`told`, which the pull request's head replaces) where the round rejects with no request for
changes on the row. -/
def engineJoinedReviewer (s : State) (t : Task) (row : Row) (r : JoinReadings) : JoinedReviewer :=
  if !engineGithubDecides s t then
    if !(row.commit != "" || row.record != "") then { (default : JoinedReviewer) with waits := true }
    else { (default : JoinedReviewer) with
      passed := engineReportPasses row.verdict (engineReportNamed s t row)
      head := engineReportedReviewHead t row r.told }
  else
    let told := r.pull.getD r.told
    let waiting := r.waitsOnMergeState && !r.invalidated
    { (default : JoinedReviewer) with
      passed := r.outcome == .roundApproved || waiting
      head := if r.outcome == .roundRejected && row.decision.state != DecisionChangesRequested then told
        else row.decision.head
      invalidated := r.invalidated
      waiting := waiting
      onItsWay := r.codeOnItsWay }

namespace ReviewHandler

open SettleAttest

/-! ## The route: the reviewer's own request for changes before it completes -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-9/impl", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "LEG-9/reviewer", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-9/merger" }

/-- `a` implements; it passed at `a1`, and the read of its own head stands. -/
def inputA : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestOpen, pullHead := "a1" }

/-- `m` implements nothing: it needs `a`, joined at `a1` on its head `m1`, and its line is a review that attests `a`,
then the merge. It stands at its review. -/
def reviewer : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "m1" }

/-- Generation 2 of an attesting plan: `m`'s reviewer runs entry 1 of its review, its run open, its row not written;
`a`'s implementer ran entry 1. The record holds `m`'s pull request as the pull request of the fact. -/
def reviewing : State :=
  { (default : State) with
    issue := "LEG-9", tree := "LEG-9", generation := 2, owner := "LEG-9/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", number := 9, task := "m" },
    tasks := [inputA, reviewer],
    runs := [{ (default : Run) with
               task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true },
             { (default : Run) with
               task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1, given := true }],
    openRuns := [{ (default : OpenRun) with
                   task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", entry := 1,
                   generation := 2 }] }

/-- The reviewer's own review of `m1` requesting changes, submitted through `submit_review` at entry 1 before it
completes: the review App's (`byApp`), the reviewer's claim's (`byReviewer`), at the head the daemon posted it at and the
entry that stands (`entryStands`), not refused, fresh, with an id. Its reviewer row holds no completion, so
`reviewersAnswer` holds (`review.go:1045-1047`: submitted after the zero completion time). The task's own pull request
is in the round (`inRound`: `mergesInRound` keeps the own). -/
def changesRequested : ReviewFact :=
  { task := "m", pull := 0, state := DecisionChangesRequested, decides := true, head := "m1", body := "a is wrong",
    byApp := true, byReviewer := true, answered := true, earlierByTime := false, hasId := true, fresh := true,
    refusal := "", refusalLasts := false, inRound := true, entryStands := true }

/-- The state the review fact leaves. -/
def afterReview : State := reviewFact reviewing 200 changesRequested

/-- **The route.** The handler records `m1` as the commit `m`'s reviewer read (its history under its claim at entry 1),
writes the request for changes on its row, fails `a` at `a1` and returns it to its implementation, marks the issue moved,
and leaves `m` waiting for its attestation at its review, whose row is not completed: `m`'s work does not stand
(`WorkStandsDoc`), the configuration `WorkNotStanding` names. -/
theorem handler_leaves_unstood :
    (afterReview.tasks.getD 1 default).state = TaskRunning ∧
    (afterReview.tasks.getD 1 default).wait = WaitAttestation ∧
    (rowAt afterReview.rows "m" 1 Reviewer).completed = 0 ∧
    (rowAt afterReview.rows "m" 1 Reviewer).decision.state = DecisionChangesRequested ∧
    (rowAt afterReview.rows "m" 1 Reviewer).decision.person = false ∧
    (rowAt afterReview.rows "m" 1 Reviewer).reviewedHead = "m1" ∧
    (rowAt afterReview.rows "m" 1 Reviewer).reviews = [{ claim := "LEG-9/reviewer", head := "m1", entry := 1 }] ∧
    ¬ WorkStandsDoc afterReview afterReview (afterReview.tasks.getD 1 default) ∧
    (afterReview.tasks.getD 0 default).state = TaskRunning ∧ (afterReview.tasks.getD 0 default).«at» = 1 ∧
    (evidenceOf afterReview.evidence "a" "m" 1).1.verdict = VerdictFail ∧
    afterReview.movedAt = 200 := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_leaves_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_leaves_unstood

/-! ## The handler's cases beside the route, each against `review.go` -/

/-- `m` held at its review: its round stands (`reviewRoundStands` reads the hold's phase, `scope.go:140-147`) but is not
open (`reviewRoundOpen` reads the hold, `scope.go:135-138`). -/
def heldReviewing : State := { reviewing with tasks := [inputA, { reviewer with state := TaskHeld }] }

/-- A linked pull request of the issue, open at `l1`. -/
def linkedPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "l1", repo := "o/l", number := 7 }

/-- `m`'s reviewer row completed at `m1` with no decision but a deferral of head `m0`. -/
def deferredRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", commit := "m1", record := "rec-rev",
    decision := { (default : ReviewDecision) with
                  deferred := { repo := "o/r", number := 9, head := "m0", record := "rec-rev", version := 0 } } }

/-- A comment on `m`'s own pull request: it decides nothing (`fact.Decides()`), and is not the reviewer's answer. -/
def comment : ReviewFact :=
  { changesRequested with state := "commented", decides := false, byReviewer := false, answered := false }

/-- The reviewer's request for changes of the linked pull request at `l1`, which does not merge in the round. -/
def linkedReview : ReviewFact := { changesRequested with pull := 1, head := "l1", inRound := false }

/-- A person's request for changes of `m1`. -/
def personReview : ReviewFact := { changesRequested with byApp := false, byReviewer := false }

/-- The reviewer's request for changes, refused at this head. -/
def refusedReview : ReviewFact := { changesRequested with refusal := "posted at another head", refusalLasts := true }

def linkedReviewing : State := { reviewing with linked := [linkedPull] }

def deferredReviewing : State :=
  { reviewing with rows := [deferredRow], pullRequest := { reviewing.pullRequest with repo := "o/r" } }

/-- `m`'s own pull request merged to main; `a`'s is open. -/
def mergedReviewing : State := { reviewing with tasks := [inputA, { reviewer with pullState := PullRequestMerged }] }

/-- The told record `tellRequestOnMain` writes for the rejection of `m`'s round on it: the core's
(`tellReviewerOnce`). -/
def ownOnMainTold : Told := { kind := ToldFailureOnMain, key := "LEG-9:2:m:1:1:task m's pull request:m1" }

/-- `m` passed at its review step: it stands in done (`record.PhaseAt`, `record/plan.go:790-792`), so no round of it
stands or is open. -/
def passedReviewing : State := { reviewing with tasks := [inputA, { reviewer with state := TaskPassed }] }

/-- `m`'s reviewer row holding only the lasting refusal. -/
def refusedRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer,
    decision := { (default : ReviewDecision) with refused := "posted at another head" } }

/-- `a` done (not passed) when `m`'s reviewer requests changes. -/
def doneInputReviewing : State := { reviewing with tasks := [{ inputA with state := TaskDone }, reviewer] }

/-- `a`'s own pull request merged as the issue's work when `m`'s reviewer requests changes: the one input the review
fails cannot go back, so the failure is main's (ProgressProof's `cx_reviewOnMain`). -/
def mainFailureReviewing : State :=
  { reviewing with tasks := [{ inputA with pullState := PullRequestMerged }, reviewer] }

/-- The told record of the request where `a`, every input `m` attests, is on main (`engineTellRequestOnMain` since
eb0387c4, `engineRejectionReturnsWork` before it, under the same key): the core's key, which names the rejected pull
request. -/
def mainFailureTold : Told := { kind := ToldFailureOnMain, key := "LEG-9:2:m:1:1:task m's pull request:m1" }

/-- The handler alone on the route. -/
def routeWrite : State × List Effect := reviewHandler reviewing 200 changesRequested

/-- The table:

1. the guard reads holds: a review of `m` held at its review writes the decision, and the round, not open, moves
   nothing (`review.go:1172-1192`, `:1739`);
2. a review of a linked pull request writes that pull request's decision and not the reviewer's row (`decideEach`,
   `review.go:1176-1193`), and the rejection it gives returns nothing where the row holds no decision
   (`rejectedAttestation`, `attestation.go:523-530`);
3. a person's review writes the decision but records no reviewed commit (`review.go:1181`);
4. a review older than the newest consumed, or of a round that is over, changes nothing (`review.go:1097-1110`); a
   refusal that lasts is kept on the reviewer's row and nothing moves (`:1112-1156`);
5. on a plan that does not attest, the rejection writes no fail (`review.go:1757`);
5b. a rejection whose one attested input's own pull request merged as the issue's work is not applied: GitHub does not
   decide `m`'s step (`engineGithubDecides`; Go `rejectedAttestation`'s first branch, `attestation.go:576-581` at
   eb0387c4, where `rejectionReturnsWork` told it before): no fail is written, nothing moves or waits, and the reviewer
   is told once under the mark `attestation-failure-on-main`, in the core's words naming `a`;
6. a comment on a round stuck undecided clears the deferral of another head (`review.go:1784-1793`), the round stuck
   as before telling nothing (`:1800-1802`);
7. on a passed task, which stands in done (`record/plan.go:790-792`), no round stands or is open: the reviewer's request
   for changes is consumed (`seeReview`, the issue marked moved) and writes nothing else (`review.go:1159`,
   `:1172-1174`); a refusal that lasts is kept on the reviewer's row (`:1140-1146`) and the round, not open, moves
   nothing (`:1156`, `:1739`);
8. the transition (FactNext §5): the route's return of `a` writes no run, no owed start, no agent's wait or occupant and
   mints no core effect (item 1); an input done, not passed, is failed but not returned, and the attester waits
   (item 3, `attestation.go:285-288`); on a plan that does not attest, `m`, with no implementation step before its
   review, runs its step again, its pass counted, as LEGION decided at 15:01Z (item 4);
9. the spec's work on main: a rejection of the round of `m`, whose own pull request merged as the issue's work,
   returns nothing though the input it would fail, `a`, is not on main (`attestation.go:480-492`): no fail is written,
   `a` is not returned, `m` neither waits nor moves, the request for changes stays on its row, and its reviewer is told
   once in the core's words under the core's told record (`engineTellRequestOnMain`; Go `tellRequestOnMain`, `:713-742`):
   with that record already written, nothing is told. On a plan that does not attest the same rejection returns
   nothing too (`review.go:1757`): `m` keeps its place and pass, and its reviewer is told once. The control is the route
   itself (`handler_leaves_unstood`), whose attester's own pull request is open: `a` returns and `m` waits for its
   attestation; on a plan that does not attest, `m` with its own pull request open runs its step again (item 4). -/
theorem handler_cases :
    (rowAt (reviewHandler heldReviewing 200 changesRequested).1.rows "m" 1 Reviewer).decision.state =
      DecisionChangesRequested ∧
    ((reviewHandler heldReviewing 200 changesRequested).1.tasks.getD 1 default).state = TaskHeld ∧
    (reviewHandler heldReviewing 200 changesRequested).1.evidence = [] ∧
    (rowAt (reviewHandler linkedReviewing 200 linkedReview).1.rows "m" 1 Reviewer).decision.state = "" ∧
    ((reviewHandler linkedReviewing 200 linkedReview).1.linked.getD 0 default).decision.state =
      DecisionChangesRequested ∧
    ((reviewHandler linkedReviewing 200 linkedReview).1.tasks.getD 1 default).wait = "" ∧
    (rowAt (reviewHandler reviewing 200 personReview).1.rows "m" 1 Reviewer).decision.person = true ∧
    (rowAt (reviewHandler reviewing 200 personReview).1.rows "m" 1 Reviewer).reviews = [] ∧
    (reviewHandler reviewing 200 { changesRequested with fresh := false }).1 = reviewing ∧
    (reviewHandler reviewing 200 { changesRequested with earlierByTime := true }).1 = reviewing ∧
    (rowAt (reviewHandler reviewing 200 refusedReview).1.rows "m" 1 Reviewer).decision.refused =
      "posted at another head" ∧
    ((reviewHandler reviewing 200 refusedReview).1.tasks.getD 1 default) = reviewer ∧
    (reviewHandler { reviewing with attests := false } 200 changesRequested).1.evidence = [] ∧
    (reviewHandler mergedReviewing 200 changesRequested).1.evidence = [] ∧
    ((reviewHandler mergedReviewing 200 changesRequested).1.tasks.getD 0 default) = inputA ∧
    ((reviewHandler mergedReviewing 200 changesRequested).1.tasks.getD 1 default) =
      { reviewer with pullState := PullRequestMerged } ∧
    (rowAt (reviewHandler mergedReviewing 200 changesRequested).1.rows "m" 1 Reviewer).decision.state =
      DecisionChangesRequested ∧
    (reviewHandler mergedReviewing 200 changesRequested).1.told = [ownOnMainTold] ∧
    (reviewHandler mergedReviewing 200 changesRequested).2.map (·.kind) = [EffectRoleMessage] ∧
    (reviewHandler mergedReviewing 200 changesRequested).2.map (·.message.to) = ["LEG-9/reviewer"] ∧
    (reviewHandler mergedReviewing 200 changesRequested).2.map (·.message.body) =
      [ownRequestOnMainWords "task m's pull request" "m1" "m"] ∧
    (reviewHandler { mergedReviewing with told := [ownOnMainTold] } 200 changesRequested).2 = [] ∧
    ((reviewHandler { mergedReviewing with attests := false } 200 changesRequested).1.tasks.getD 1 default) =
      { reviewer with pullState := PullRequestMerged } ∧
    (reviewHandler { mergedReviewing with attests := false } 200 changesRequested).1.told = [ownOnMainTold] ∧
    (reviewHandler { mergedReviewing with attests := false } 200 changesRequested).2.map (·.kind) =
      [EffectRoleMessage] ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).1.evidence = [] ∧
    ((reviewHandler mainFailureReviewing 200 changesRequested).1.tasks.getD 1 default) = reviewer ∧
    ((reviewHandler mainFailureReviewing 200 changesRequested).1.tasks.getD 0 default) =
      { inputA with pullState := PullRequestMerged } ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).1.told = [mainFailureTold] ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).2.map (·.kind) = [EffectRoleMessage] ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).2.map (·.message.to) = ["LEG-9/reviewer"] ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).2.map (·.message.body) =
      [inputsRequestOnMainWords "task m's pull request" "m1" "m" ["a"]] ∧
    (rowAt (reviewHandler deferredReviewing 200 comment).1.rows "m" 1 Reviewer).decision = default ∧
    reviewHandler passedReviewing 200 changesRequested = ({ passedReviewing with movedAt := 200 }, []) ∧
    reviewHandler passedReviewing 200 refusedReview = ({ passedReviewing with rows := [refusedRow] }, []) ∧
    routeWrite.1.runs = reviewing.runs ∧ routeWrite.1.owed = reviewing.owed ∧
    routeWrite.1.agentWaiters = reviewing.agentWaiters ∧ routeWrite.1.runningAgents = reviewing.runningAgents ∧
    routeWrite.1.lastEffect = reviewing.lastEffect ∧ routeWrite.2 = [] ∧
    (routeWrite.1.tasks.getD 0 default).pass = 1 ∧
    ((reviewHandler doneInputReviewing 200 changesRequested).1.tasks.getD 0 default).state = TaskDone ∧
    ((reviewHandler doneInputReviewing 200 changesRequested).1.tasks.getD 1 default).wait = WaitAttestation ∧
    (evidenceOf (reviewHandler doneInputReviewing 200 changesRequested).1.evidence "a" "m" 1).1.verdict =
      VerdictFail ∧
    ((reviewHandler { reviewing with attests := false } 200 changesRequested).1.tasks.getD 1 default) =
      { reviewer with pass := 1 } := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_cases

/-- `m`'s own pull request is open, and the base of its branch holds its passed head (the record's
`passed_head_on_base`, the copy's `passedHeadOnMain`): a person merged its work outside Legion's merge, so it is on
main (R7). -/
def baseReviewing : State := { reviewing with tasks := [inputA, { reviewer with passedHeadOnMain := true }] }

/-- INFRA-6532 t-g1-f3 carries #11144's rejection of a task whose own work is on main to R7's other way to main. A
request for changes on `m`'s round, `m`'s own pull request open and its passed head on the base, returns nothing, on a
plan that attests and on one that does not: no fail is written, `a` and `m` are as they were, and `m`'s reviewer is
told once, in the core's words (`ownRequestOnMainWords`: the request decides nothing, and the verdict of the step's
completion does).
Before t-g1-f3 the engine read the own merge alone (Go `record.IssueMerged` of the round's own pull request; the copy's
`onMainByOwnPullRequest`), so this request was applied as of work not on main. The control is `handler_cases`'
`reviewing`, the same round with `m`'s work not on main. -/
theorem handler_base_case :
    (reviewHandler baseReviewing 200 changesRequested).1.evidence = [] ∧
    ((reviewHandler baseReviewing 200 changesRequested).1.tasks.getD 0 default) = inputA ∧
    ((reviewHandler baseReviewing 200 changesRequested).1.tasks.getD 1 default) =
      { reviewer with passedHeadOnMain := true } ∧
    (reviewHandler baseReviewing 200 changesRequested).1.told = [ownOnMainTold] ∧
    (reviewHandler baseReviewing 200 changesRequested).2.map (·.message.body) =
      [ownRequestOnMainWords "task m's pull request" "m1" "m"] ∧
    ((reviewHandler { baseReviewing with attests := false } 200 changesRequested).1.tasks.getD 1 default) =
      { reviewer with passedHeadOnMain := true } ∧
    (reviewHandler { baseReviewing with attests := false } 200 changesRequested).1.told = [ownOnMainTold] := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_base_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_base_case

/-! ## An approval on GitHub of a step GitHub does not decide (INFRA-6532 t-g1-wom, phase 2)

INFRA-3570 spec v135, "A review round": no review on GitHub decides a round or passes the step of work on main; the
report of the step's agent alone decides it (LEGION's ruling of 2026-12-20 12:06Z). Go's
`TestAnApprovalOfWorkOnMainPassesNoReviewBeforeTheReviewersCompletion` and the restated rows of `early_merge_test.go`
(`workflow/`, infra-6532/t-g1-wom-p2-go b2fe64dd): an approval of `m`'s round, `m`'s own work on main and its reviewer's
row not completed, moves nothing. -/

/-- The review App's approval of `m1` for `m`'s reviewer, its own review, before it completes. -/
def approves : ReviewFact := { changesRequested with state := DecisionApproved, body := "ship it" }

/-- `m`'s own pull request open at `m1`, at a merge state GitHub would merge from (`MergeStateClean`): a standing
approval of `m1` that no person gave ends the round there (`pullRound`, `mergeOutcomeOf`). -/
def cleanPull : PullRequest := { reviewing.pullRequest with mergeState := MergeStateClean }

/-- `m` at its review, its passed head `m1` recorded, and the base of its branch holding it (the record's
`passed_head_on_base`, the copy's `passedHeadOnMain`): its own work is on main (R7), by the way that names no merge of
its own pull request. -/
def reviewerOnBase : Task := { reviewer with passedHead := "m1", passedHeadOnMain := true }

/-- The control's `m`: the same passed head, with no answer of the read of the base. -/
def reviewerOffBase : Task := { reviewer with passedHead := "m1" }

/-- An attesting plan, `m`'s own pull request open at a merge state GitHub would merge from, `m`'s own work on main,
its reviewer's row not written. -/
def approvalOnBase : State := { reviewing with pullRequest := cleanPull, tasks := [inputA, reviewerOnBase] }

/-- The control: the same round, `m`'s work not on main. -/
def approvalOffBase : State := { reviewing with pullRequest := cleanPull, tasks := [inputA, reviewerOffBase] }

/-- `m`'s own pull request merged at `m1` as the issue's work (`early_merge_test.go`'s approvals of a merged pull
request's head). -/
def approvalMerged : State :=
  { reviewing with pullRequest := { reviewing.pullRequest with state := PullRequestMerged },
                   tasks := [inputA, { reviewer with pullState := PullRequestMerged }] }

/-- `m`'s reviewer row completed at `m1`: its report's commit and record (`PhaseRow.Completed`). -/
def reportedRow : Row :=
  { (default : Row) with task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer", commit := "m1",
                         record := "rec-rev" }

/-- `approvalOnBase` after the reviewer's completion. -/
def approvalReported : State := { approvalOnBase with rows := [reportedRow] }

/-- **The case** (Go `settleReview`, `roundApproved`, `workflow/review.go:1827-1838` at b2fe64dd): `m`'s own work on
main, its reviewer's row not completed, the review App's approval of `m1` for its reviewer moves nothing. On a plan
that does not attest, the base of `m`'s branch holding its passed head, `m` is as it was, no one is told, and the
approval stands on its reviewer's row; on an attesting plan the approval attests nothing either: no pass of `a` by `m`
is written; and so with `m`'s own pull request merged as the issue's work. Before the guard the approval passed the
step on GitHub: `m` moved on to its merge. The control is `handler_approval_off_main`. -/
theorem handler_approval_on_main :
    ((reviewHandler { approvalOnBase with attests := false } 200 approves).1.tasks.getD 1 default) =
      reviewerOnBase ∧
    (reviewHandler { approvalOnBase with attests := false } 200 approves).2 = [] ∧
    (rowAt (reviewHandler { approvalOnBase with attests := false } 200 approves).1.rows "m" 1 Reviewer).decision.state =
      DecisionApproved ∧
    ((reviewHandler approvalOnBase 200 approves).1.tasks.getD 1 default) = reviewerOnBase ∧
    (reviewHandler approvalOnBase 200 approves).1.evidence = [] ∧
    (reviewHandler approvalOnBase 200 approves).2 = [] ∧
    ((reviewHandler approvalMerged 200 approves).1.tasks.getD 1 default) =
      { reviewer with pullState := PullRequestMerged } ∧
    (reviewHandler approvalMerged 200 approves).1.evidence = [] ∧
    ((reviewHandler { approvalMerged with attests := false } 200 approves).1.tasks.getD 1 default) =
      { reviewer with pullState := PullRequestMerged } := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_approval_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_approval_on_main

/-- **The control and the guard's reading of the completion.** `m`'s work not on main: GitHub decides its step, and the
same approval passes `m`'s review. On a plan that does not attest `m` moves on to its merge. On one that does, the
approval writes the pass of `a` by `m`, and the transition reaches the merge's gate (`engineMergeAttested`: the review
is `m`'s last step before its merge), which holds `m` waiting for its attestation or lets it on to its merge. `m`'s own
work on main and its reviewer's row completed (`reportedRow`): the guard reads the completion first (Go
`!row.Completed()`), and since 7c46b7a8 the report alone decides the step (`engineSettleByReport`): its verdict, no
fail, passes the review, and GitHub's approval attests nothing. -/
theorem handler_approval_off_main :
    ((reviewHandler { approvalOffBase with attests := false } 200 approves).1.tasks.getD 1 default).«at» = 2 ∧
    (((reviewHandler approvalOffBase 200 approves).1.tasks.getD 1 default).wait = WaitAttestation ∨
      ((reviewHandler approvalOffBase 200 approves).1.tasks.getD 1 default).«at» = 2) ∧
    (evidenceOf (reviewHandler approvalOffBase 200 approves).1.evidence "a" "m" 1).1.verdict = VerdictPass ∧
    ((reviewHandler { approvalReported with attests := false } 200 approves).1.tasks.getD 1 default).«at» = 2 ∧
    (((reviewHandler approvalReported 200 approves).1.tasks.getD 1 default).wait = WaitAttestation ∨
      ((reviewHandler approvalReported 200 approves).1.tasks.getD 1 default).«at» = 2) ∧
    (reviewHandler approvalReported 200 approves).1.evidence = [] := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_approval_off_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_approval_off_main

/-! ## A review on GitHub of an attester whose every input is on main (INFRA-6532 t-g1-wom, phase 2)

LEGION's ruling of 2026-12-20 18:41Z: an attester's work is its inputs, so where every input its step attests is on
main GitHub does not decide its step either, and the report of its agent alone does. Go's
`TestAnApprovalOfAnAttesterWhoseInputsAreOnMainPassesNothingBeforeItsReport` and
`TestARequestForChangesOfAnAttesterWhoseInputsAreOnMainIsToldOnceInTheCoresWords` (`workflow/`,
infra-6532/t-g1-wom-p2-go eb0387c4). -/

/-- `a`, its passed head `a1` on the base of its branch (`passedHeadOnMain`): its work is on main (R7). -/
def inputAOnBase : Task := { inputA with passedHeadOnMain := true }

/-- `m`'s own work not on main, `a`, the one input its review attests, on main; its reviewer's row not written. -/
def inputOnBase : State := { approvalOffBase with tasks := [inputAOnBase, reviewerOffBase] }

/-- `inputOnBase` after the reviewer's completion. -/
def inputOnBaseReported : State := { inputOnBase with rows := [reportedRow] }

/-- `b` implements; it passed at `b1`, and the read of its own head stands. -/
def inputB : Task :=
  { inputA with id := "b", passedHead := "b1", joinedHead := "b1", joinedInputs := [{ key := "head:b", head := "b1" }],
                pullHead := "b1" }

/-- `m` reviewing `a` and `b`, joined at `a1` and `b1` on its head `m1`. -/
def inputsReviewer : Task :=
  { reviewer with needs := ["a", "b"], joinedInputs := [{ key := "a", head := "a1" }, { key := "b", head := "b1" }] }

/-- `a` and `b` each on main (the base of each one's branch holds its passed head), `m`'s own work not. -/
def inputsOnBase : State :=
  { reviewing with tasks := [inputAOnBase, { inputB with passedHeadOnMain := true }, inputsReviewer] }

/-- The control: `b`'s work off main. -/
def inputsOffBase : State := { reviewing with tasks := [inputAOnBase, inputB, inputsReviewer] }

/-- A maintainer's request for changes of `m`'s own pull request at `m1`, naming no task: a person's review, not the
reviewer's answer. -/
def maintainerRequest : ReviewFact :=
  { changesRequested with body := "C fails.", byApp := false, byReviewer := false, answered := false }

/-- **The case** (Go `githubDecides`, `attestation.go:538-544` at eb0387c4, and `rejectedAttestation`'s first branch,
`:576-581`): `m`'s own work not on main, every input its review attests on main. The review App's approval of `m1`
for `m`'s reviewer, before it completes, attests nothing and moves nothing (item 1's guard, reached for the inputs). A
maintainer's request for changes of `m1` naming no task, `a` and `b` on main, records nothing and returns nothing, and
`m`'s reviewer is told once in the core's words naming every input the step attests in the plan's order
(`inputsRequestOnMainWords`, Go `tellRequestOnMain` `:713-742`) under the core's told record; with that record
written, a second request tells nothing. A request of `m0`, a head not constructed from `a`'s passed head, is told the
same way (`a` alone on main). Before, the approval passed the step on GitHub and wrote the pass of `a` by `m`, and
each request told nothing (the copy's engine left the two inputs, and the head it could not read, to the reviewer's
naming). The control is `handler_inputs_off_main`. -/
theorem handler_inputs_on_main :
    (reviewHandler inputOnBase 200 approves).1.evidence = [] ∧
    ((reviewHandler inputOnBase 200 approves).1.tasks.getD 1 default) = reviewerOffBase ∧
    (reviewHandler inputOnBase 200 approves).2 = [] ∧
    (reviewHandler inputsOnBase 200 maintainerRequest).1.evidence = [] ∧
    (reviewHandler inputsOnBase 200 maintainerRequest).1.tasks = inputsOnBase.tasks ∧
    (reviewHandler inputsOnBase 200 maintainerRequest).1.told = [mainFailureTold] ∧
    (reviewHandler inputsOnBase 200 maintainerRequest).2.map (·.kind) = [EffectRoleMessage] ∧
    (reviewHandler inputsOnBase 200 maintainerRequest).2.map (·.message.to) = ["LEG-9/reviewer"] ∧
    (reviewHandler inputsOnBase 200 maintainerRequest).2.map (·.message.body) =
      [inputsRequestOnMainWords "task m's pull request" "m1" "m" ["a", "b"]] ∧
    (reviewHandler { inputsOnBase with told := [mainFailureTold] } 200 maintainerRequest).2 = [] ∧
    (reviewHandler mainFailureReviewing 200 { maintainerRequest with head := "m0" }).1.evidence = [] ∧
    (reviewHandler mainFailureReviewing 200 { maintainerRequest with head := "m0" }).2.map (·.message.body) =
      [inputsRequestOnMainWords "task m's pull request" "m0" "m" ["a"]] := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_inputs_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_inputs_on_main

/-- **The control and the guard's reading of the completion.** `a` on main and `m`'s reviewer's row completed: since
7c46b7a8 the report alone decides the step (`engineSettleByReport`): its verdict, no fail, passes `m`'s review, to the
merge's gate, which holds `m` waiting for its attestation or lets it on to its merge, and GitHub's approval attests
nothing. `b` off main: GitHub decides `m`'s step, and the request, naming neither input
of the two, records nothing and tells nothing of main (Go asks the reviewer to name the failed inputs,
`clarifyAttestationFailure`, a prompt of a kind the core does not load, which the copy does not hold). `a` off main:
the request of `m0` tells nothing. -/
theorem handler_inputs_off_main :
    (((reviewHandler inputOnBaseReported 200 approves).1.tasks.getD 1 default).wait = WaitAttestation ∨
      ((reviewHandler inputOnBaseReported 200 approves).1.tasks.getD 1 default).«at» = 2) ∧
    (reviewHandler inputOnBaseReported 200 approves).1.evidence = [] ∧
    (reviewHandler inputsOffBase 200 maintainerRequest).1.evidence = [] ∧
    (reviewHandler inputsOffBase 200 maintainerRequest).1.tasks = inputsOffBase.tasks ∧
    (reviewHandler inputsOffBase 200 maintainerRequest).1.told = [] ∧
    (reviewHandler inputsOffBase 200 maintainerRequest).2 = [] ∧
    (reviewHandler reviewing 200 { maintainerRequest with head := "m0" }).1.told = [] ∧
    (reviewHandler reviewing 200 { maintainerRequest with head := "m0" }).2 = [] := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_inputs_off_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_inputs_off_main

/-! ## A join of work on main (INFRA-6532 t-g1-wom, phase 2)

Go's `TestAJoinOfWorkOnMainReadsTheReviewersReportNotGitHubsRound` (`workflow/`, infra-6532/t-g1-wom-p2-go 71ea1ca8),
on the copy's reading of the reviewer's step of a join (`engineJoinedReviewer`). -/

/-- `m`'s own pull request merged at `m1` as the issue's work, on a plan that does not attest (Go's `defaultAtJoin`,
#42 merged). -/
def joinOnMain : State :=
  { reviewing with attests := false, pullRequest := { cleanPull with state := PullRequestMerged },
                   tasks := [inputA, { reviewer with pullState := PullRequestMerged }] }

/-- `m`'s reviewer completed at `m1` with its verdict fail, its row holding the review App's approval of `m1`. -/
def failedOverApproval : Row :=
  { reportedRow with verdict := VerdictFail,
                     decision := { (default : ReviewDecision) with state := DecisionApproved, head := "m1" } }

/-- GitHub's round at the join as the engine reads it: the approval of `m1`, the pull request's head, ends it. -/
def approvedAtJoin : JoinReadings :=
  { outcome := .roundApproved, invalidated := false, waitsOnMergeState := false, codeOnItsWay := false, told := "",
    pull := some "m1" }

/-- **The case.** Where GitHub does not decide the reviewer's step, its report alone decides it at the join. `m`'s own
pull request merged: the reviewer's completion with verdict fail fails the step, whatever GitHub's approval of `m1`,
at `m1`, the commit it reported (Go's test: the join returns to implementing). A reviewer that has not completed holds
the join. `a`, the one input `m`'s step attests, on main and `m`'s own work not: the step passes on its verdict at the
head its review read (`joinedHead` `m1`), though GitHub's round is open on a decision of `m0` it set aside, which
starts nothing again. Before 71ea1ca8 GitHub's round decided each: the approval passed the failed step, the step that
had not completed passed, and the set-aside decision held the step open at `m0`. The control is
`handler_join_off_main`. -/
theorem handler_join_on_main :
    engineJoinedReviewer joinOnMain { reviewer with pullState := PullRequestMerged } failedOverApproval approvedAtJoin =
      { (default : JoinedReviewer) with passed := false, head := "m1" } ∧
    engineJoinedReviewer joinOnMain { reviewer with pullState := PullRequestMerged }
        { failedOverApproval with commit := "", record := "" } approvedAtJoin =
      { (default : JoinedReviewer) with waits := true } ∧
    engineJoinedReviewer inputOnBase reviewerOffBase
        { failedOverApproval with verdict := VerdictPass,
                                  decision := { failedOverApproval.decision with head := "m0" } }
        { approvedAtJoin with outcome := .roundOpen, invalidated := true } =
      { (default : JoinedReviewer) with passed := true, head := "m1" } := by
  decide +kernel

/-- **The control.** `m`'s work not on main: GitHub decides the step, and its round does, as before. Its approval of
`m1` passes the step at `m1` whatever the reviewer's verdict (the core reads none there, `verdictOf`); with `a` off
main, the round open on a decision of `m0` it set aside fails the step and has it read again. -/
theorem handler_join_off_main :
    engineJoinedReviewer { joinOnMain with tasks := [inputA, reviewer] } reviewer failedOverApproval approvedAtJoin =
      { (default : JoinedReviewer) with passed := true, head := "m1" } ∧
    engineJoinedReviewer approvalOffBase reviewerOffBase
        { failedOverApproval with verdict := VerdictPass,
                                  decision := { failedOverApproval.decision with head := "m0" } }
        { approvedAtJoin with outcome := .roundOpen, invalidated := true } =
      { (default : JoinedReviewer) with head := "m0", invalidated := true } := by
  decide +kernel

/-! ## A fail at a join of work on main, and the head a review of work on main passes at (INFRA-6532 t-g1-wom, phase 2)

Go's `TestAJoinOfWorkOnMainReadsTheReviewersReportNotGitHubsRound` as a6b810db restates it (the merged arm moves on to
accepting), and `work_on_main_passed_head_test.go` (51181cf8). -/

/-- **The case of a fail at a join** (a6b810db; LEGION's ruling of 2026-12-21 11:46:41Z). A failed step whose report
decides it and fails only work already on main returns nothing: the join goes on as after a pass. `m`'s own pull request
merged: its reviewer's fail of `m` goes on. `a`, the one input `m`'s step attests, on main: a fail of `a` goes on. Before
a6b810db every failed step returned the join. The control is `handler_join_fail_off_main`. -/
theorem handler_join_fail_on_main :
    engineJoinGoesOn joinOnMain { reviewer with pullState := PullRequestMerged } [(1, [], true)] = true ∧
    engineJoinGoesOn inputOnBase reviewerOffBase [(1, [], true)] = true := by
  decide +kernel

/-- **The control.** A reviewer's fail GitHub decides returns the join; so does a fail of work not on main, and a fail
of a step attesting two inputs that names neither. A join with no failed step goes on. -/
theorem handler_join_fail_off_main :
    engineJoinGoesOn joinOnMain { reviewer with pullState := PullRequestMerged } [(1, [], false)] = false ∧
    engineJoinGoesOn { joinOnMain with tasks := [inputA, reviewer] } reviewer [(1, [], true)] = false ∧
    engineJoinGoesOn inputsOnBase inputsReviewer [(1, [], true)] = false ∧
    engineJoinGoesOn joinOnMain { reviewer with pullState := PullRequestMerged } [] = true := by
  decide +kernel

/-- `approvalOnBase` after a completion of `m`'s reviewer at `m2`, the approval standing at `m1`, its pull request's
head. -/
def reportedAtOther : State := { approvalOnBase with rows := [{ reportedRow with commit := "m2" }] }

/-- **The case of the head a review passes at** (51181cf8, Go `transitionReporting`'s pass of `TriggerReviewApproved`).
`m`'s own work on main and its reviewer completed at `m2`: GitHub does not decide `m`'s step, so the approval of `m1`
passes it at the head the report decides at, `m2` (`engineReportedReviewHead`, the core's `passedReviewHead`), not at
the approval's head. Before 51181cf8 it passed at `m1`. The control is `handler_pass_head_off_main`. -/
theorem handler_pass_head_on_main :
    ((reviewHandler reportedAtOther 200 approves).1.tasks.getD 1 default).joinedHead = "m2" ∧
    ((reviewHandler reportedAtOther 200 approves).1.tasks.getD 1 default).passedHead = "m2" := by
  decide +kernel

/-- **The control.** `m`'s work not on main: GitHub decides its step, and the approval passes it at the approval's
head, `m1`, whatever head the report named. -/
theorem handler_pass_head_off_main :
    ((reviewHandler { reportedAtOther with tasks := [inputA, reviewerOffBase] } 200 approves).1.tasks.getD 1
      default).joinedHead = "m1" ∧
    ((reviewHandler { reportedAtOther with tasks := [inputA, reviewerOffBase] } 200 approves).1.tasks.getD 1
      default).passedHead = "m1" := by
  decide +kernel

/-! ## A completed review of work on main is decided by its report (INFRA-6532 t-g1-wom, phase 2)

Go's `work_on_main_report_decides_test.go` (`workflow/`, infra-6532/t-g1-wom-p2-go 7c46b7a8): `settleReview` settles
the round of a reviewer that completed, where GitHub does not decide the step, by the report alone, whatever GitHub's
round came to (`settleByReport`). -/

/-- `a` passed at `a1`; `m`'s read of it at `m1`, of its review's run at entry 1 and its join attempt 1. The record
stamped it as it wrote the row, so it keeps the record of this fail that no return was made for it
(`receiptKey 1 1 false 0`, its gap, which no return of this release moves). -/
def readOfA : Attestation :=
  { task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "m1",
    verdict := VerdictRead, report := "rec-rev", returnedValue := receiptKey 1 1 false 0, returnedKnown := true }

/-- `a`, the one input `m` attests, on main, `m`'s reviewer completed with verdict pass, its read of `a` kept. -/
def readReported : State :=
  { inputOnBase with rows := [{ reportedRow with verdict := VerdictPass }], evidence := [readOfA] }

/-- `m`'s own work on main (the base of its branch holds its passed head), on a plan that does not attest, its reviewer
completed with `verdict`. -/
def ownReported (verdict : String) : State :=
  { approvalOnBase with attests := false, rows := [{ reportedRow with verdict }] }

/-- **The case.** A completed review of work on main is decided by its report, whatever GitHub's round. `m`'s own work
on main: a pass beside a round GitHub left undecided moves `m` on to its merge; a fail of `m` beside the reviewer's own
request for changes is told once in the core's words, records the fail of work no return can take back, and goes on as
after a pass. `a` on main and `m` not: `m`'s read of `a` at its review's run becomes a pass, as the core keeps a
reviewer's pass where its report decides (`attestationOf`). Before 7c46b7a8 the undecided round held the step, the
request was told and moved nothing, and the read stayed a read. The control is `handler_report_decides_off_main`. -/
theorem handler_report_decides_on_main :
    ((reviewHandler (ownReported VerdictPass) 200 comment).1.tasks.getD 1 default).«at» = 2 ∧
    ((reviewHandler (ownReported VerdictFail) 200 changesRequested).1.tasks.getD 1 default).«at» = 2 ∧
    (reviewHandler (ownReported VerdictFail) 200 changesRequested).1.told = [ownOnMainTold] ∧
    (evidenceOf (reviewHandler readReported 200 comment).1.evidence "a" "m" 1).1.verdict = VerdictPass := by
  decide +kernel

/-- **The control.** `m`'s work not on main: GitHub decides the step, and the round it left undecided holds `m` whatever
its report. `m`'s work on main and its reviewer not completed: nothing is decided, and `m` stands at its review. -/
theorem handler_report_decides_off_main :
    ((reviewHandler { ownReported VerdictPass with tasks := [inputA, reviewerOffBase] } 200 comment).1.tasks.getD 1
      default).«at» = 1 ∧
    ((reviewHandler { approvalOnBase with attests := false } 200 comment).1.tasks.getD 1 default).«at» = 1 := by
  decide +kernel

/-! ## A report that names a failed input, a mixed fail, and a stale report (INFRA-6532 t-g1-wom, phase 2)

Go's `work_on_main_named_fail_test.go` (infra-6532/t-g1-wom-p2-go 845d8e1e), `work_on_main_mixed_fail_test.go`
(10fb179c) and `work_on_main_stale_report_test.go` (bc6afda6), on the copy's engine. -/

/-- `m`'s fail of `a` at `m1`, of its review's run at entry 1 and its join attempt 1. -/
def failOfA : Attestation := { readOfA with verdict := VerdictFail }

/-- `m`'s reviewer's completion with no verdict, its report naming `a` failed (`failedTasks`, which the row keeps, Go
2c7f7caf's `row.FailedTasks`). -/
def namedRow : Row := { reportedRow with failedTasks := ["a"] }

/-- `m`'s own work on main (the base of its branch holds its passed head), `a` off main: `m`'s reviewer completed with
no verdict, its report naming `a` failed. -/
def namedFail : State := { approvalOnBase with rows := [namedRow], evidence := [failOfA] }

/-- **The case of a report that names a failed input** (845d8e1e; the core's `reportFails`): where the report decides
`m`'s step, a report that names a failed input and is not itself a pass is a fail. `m`'s own work on main, `a` off main:
the report with no verdict naming `a` failed returns `a` to its implementer and leaves `m` waiting for its attestation;
at a join, the reviewer's step fails. Before 845d8e1e the empty verdict passed the step: `m` moved on, `a` stayed
passed, and the join took the step as passed. The control is `handler_named_fail_off_main`. -/
theorem handler_named_fail_on_main :
    ((reviewHandler namedFail 200 comment).1.tasks.getD 0 default).state = TaskRunning ∧
    ((reviewHandler namedFail 200 comment).1.tasks.getD 1 default).wait = WaitAttestation ∧
    (engineJoinedReviewer namedFail reviewerOnBase namedRow approvedAtJoin).passed = false := by
  decide +kernel

/-- **The control.** A pass that names `a` is a pass: `m` passes its review and `a` stays passed. `a` on main as well
(Go's case, every input `m` attests on main): the fail of work on main goes on, and returns nothing. `a` and `m` off main:
GitHub decides `m`'s step, and the comment moves nothing. -/
theorem handler_named_fail_off_main :
    ((reviewHandler { namedFail with rows := [{ reportedRow with verdict := VerdictPass }] } 200 comment).1.tasks.getD 0
      default).state = TaskPassed ∧
    (engineJoinedReviewer namedFail reviewerOnBase { reportedRow with verdict := VerdictPass } approvedAtJoin).passed =
      true ∧
    ((reviewHandler { namedFail with tasks := [inputAOnBase, reviewerOffBase] } 200 comment).1.tasks.getD 0
      default).state = TaskPassed ∧
    ((reviewHandler { namedFail with tasks := [inputA, reviewerOffBase] } 200 comment).1.tasks.getD 0 default).state =
      TaskPassed ∧
    ((reviewHandler { namedFail with tasks := [inputA, reviewerOffBase] } 200 comment).1.tasks.getD 1 default).wait =
      "" := by
  decide +kernel

/-- `m` reviewing `a` and `b`, its own pull request merged as the issue's work, `a` on main and `b` not; its reviewer
completed with verdict fail, its report naming `a` and `b` failed. -/
def mixedFail : State :=
  { reviewing with pullRequest := { cleanPull with state := PullRequestMerged },
                   tasks := [inputAOnBase, inputB, { inputsReviewer with pullState := PullRequestMerged }],
                   rows := [{ reportedRow with verdict := VerdictFail, failedTasks := ["a", "b"] }],
                   evidence := [failOfA, { failOfA with task := "b", sourceHead := "b1" }] }

/-- **The case of a mixed fail** (10fb179c; the core's `returnAttested`, which returns only `revocable` inputs): the fail
returns `b`, whose work is off main, and not `a`, whose work is on main. Before 10fb179c the engine returned every
failed input that had passed, `a` too. The return writes the receipt of itself on `b`'s fail and on no other
(`markReturned`, a4c2beb5, under the identity of the fail it answers since 8fcf4e27): `a`, which went back for
nothing, keeps the record it had. The control is `handler_mixed_fail_off_main`. -/
theorem handler_mixed_fail_on_main :
    ((reviewHandler mixedFail 200 comment).1.tasks.getD 0 default).state = TaskPassed ∧
    ((reviewHandler mixedFail 200 comment).1.tasks.getD 0 default).pass = 0 ∧
    ((reviewHandler mixedFail 200 comment).1.tasks.getD 1 default).state = TaskRunning ∧
    ((reviewHandler mixedFail 200 comment).1.tasks.getD 1 default).pass = 1 ∧
    (evidenceOf (reviewHandler mixedFail 200 comment).1.evidence "b" "m" 1).1.returnedFor =
      some (receiptKey 1 1 true 0) ∧
    (evidenceOf (reviewHandler mixedFail 200 comment).1.evidence "a" "m" 1).1.returnedFor = failOfA.returnedFor := by
  decide +kernel

/-- **The control.** `a` and `b` off main: the fail returns both. -/
theorem handler_mixed_fail_off_main :
    ((reviewHandler { mixedFail with tasks := [inputA, inputB, { inputsReviewer with pullState := PullRequestMerged }] }
      200 comment).1.tasks.getD 0 default).state = TaskRunning ∧
    ((reviewHandler { mixedFail with tasks := [inputA, inputB, { inputsReviewer with pullState := PullRequestMerged }] }
      200 comment).1.tasks.getD 1 default).state = TaskRunning := by
  decide +kernel

/-- `readReported` after a push to `m`'s own pull request outside Legion, to `m2`: the pull request left the head `m`'s
review read, its joined head `m1`. Its reviewer's row holds its completion's time, as the record's does. -/
def staleReport : State :=
  { readReported with pullRequest := { cleanPull with head := "m2" },
                      tasks := [inputAOnBase, { reviewerOffBase with pullHead := "m2" }],
                      rows := [{ reportedRow with verdict := VerdictPass, completed := 100 }] }

/-- **The case of a stale report** (bc6afda6, and 23bba9d5's restart; the core's settle rejoins such an attester,
`ReviewLeft`, `rejoinAttester`): `a` on main and `m` not, `m`'s pull request off its joined head, its reviewer's pass
decides nothing. The engine puts `m`'s step in its attestation wait at its place, its read of `a` still a read, and the
fact's settle joins `m` again at its first attesting step, its join attempt raised. Before bc6afda6 the pass moved `m` on
and kept the read as a pass; between bc6afda6 and 23bba9d5 the engine itself queued the join of the step `m` stood at.
The control is `handler_stale_report_off_main`. -/
theorem handler_stale_report_on_main :
    ((reviewHandler staleReport 200 comment).1.tasks.getD 1 default).«at» = 1 ∧
    ((reviewHandler staleReport 200 comment).1.tasks.getD 1 default).wait = WaitAttestation ∧
    ((reviewHandler staleReport 200 comment).1.tasks.getD 1 default).joinAttempt = 1 ∧
    (evidenceOf (reviewHandler staleReport 200 comment).1.evidence "a" "m" 1).1.verdict = VerdictRead ∧
    ((reviewFact staleReport 200 comment).tasks.getD 1 default).wait = WaitJoin ∧
    ((reviewFact staleReport 200 comment).tasks.getD 1 default).joinAttempt = 2 := by
  decide +kernel

/-- **The control.** `m`'s pull request at its joined head: the pass moves `m` on, keeps its read of `a` as a pass, and
no new join is asked. A report that fails work on main alone is never stale, whatever head the pull request stands at
(`engineReportStale`'s `mergedFailure`). -/
theorem handler_stale_report_off_main :
    ((reviewFact { staleReport with pullRequest := cleanPull, tasks := [inputAOnBase, reviewerOffBase] } 200
      comment).tasks.getD 1 default).joinAttempt = 1 ∧
    (evidenceOf (reviewHandler { staleReport with pullRequest := cleanPull, tasks := [inputAOnBase, reviewerOffBase] }
      200 comment).1.evidence "a" "m" 1).1.verdict = VerdictPass ∧
    engineReportStale staleReport (staleReport.tasks.getD 1 default) true = false ∧
    engineReportStale staleReport (staleReport.tasks.getD 1 default) false = true := by
  decide +kernel

/-- `m` reviews `a` and merges nothing; `a` is on main and `m`'s own work is not. `m`'s reviewer completed with no
verdict, its row holding a person's request for changes of `m1`, beside fail evidence of `a` at its run's entry and join
attempt: evidence the core may have written for GitHub's request alone (the core's `attestationsKept`, `reportFails`'
decision term), which the record cannot tell from the report's own names. -/
def failBesideRequest : State :=
  { inputOnBase with
    tasks := [inputAOnBase, { reviewerOffBase with line := [reviewStep] }],
    rows := [{ reportedRow with completed := 100, decision := { (default : ReviewDecision) with
      state := DecisionChangesRequested, head := "m1", body := "a is wrong", person := true } }],
    evidence := [failOfA] }

/-- **The case of fail evidence beside a request for changes** (2c7f7caf, which replaces ed817aac's retry): the row
keeps the failed tasks its report named, so fail evidence the report did not name is GitHub's (the core writes it where
a request made the report fail, `attestationsKept`) and fails nothing: the report with no verdict passes `m`'s review,
and `m`, which merges nothing, passes its line. The report that names `a` beside the same request is the report's own
fail of work on main, which goes on: `m` passes its line as well. And with no request, fail evidence of `a`, off main,
that the report did not name returns nothing: `a` stays passed. Before 2c7f7caf the evidence beside a request, with no
explicit fail, left `m` waiting for its attestation, to be joined again (ed817aac), and evidence beside no request was
read as the report's own fail, returning `a`. The controls are `handler_named_fail_off_main` and
`handler_request_fail_off_main`. -/
theorem handler_request_fail_on_main :
    ((reviewHandler failBesideRequest 200 comment).1.tasks.getD 1 default).state ≠ TaskRunning ∧
    ((reviewHandler { failBesideRequest with
        rows := failBesideRequest.rows.map fun x => { x with failedTasks := ["a"] } } 200 comment).1.tasks.getD 1
      default).state ≠ TaskRunning ∧
    ((reviewHandler { namedFail with rows := [reportedRow] } 200 comment).1.tasks.getD 0 default).state =
      TaskPassed := by
  decide +kernel

/-- **The control.** The same request beside no fail evidence: the report with no verdict names nothing, so it passes,
and `m`, which merges nothing, passes its line. And an explicit fail beside the same evidence and request is the
report's own fail (358d6eb3): it fails `a`, work on main, and goes on, so `m` passes its line, waiting for nothing. -/
theorem handler_request_fail_off_main :
    ((reviewHandler { failBesideRequest with evidence := [] } 200 comment).1.tasks.getD 1 default).state ≠
      TaskRunning ∧
    ((reviewHandler { failBesideRequest with
        rows := failBesideRequest.rows.map fun x => { x with verdict := VerdictFail } } 200 comment).1.tasks.getD 1
      default).state ≠ TaskRunning := by
  decide +kernel

/-- `t` implements and merges nothing: its review after its implementation attests its own work (`attestedInputs`:
`[t]`). Its own work is on main (the base of its branch holds its passed head `t1`). Its reviewer, at entry 1, completed
with no verdict, its row holding a person's request for changes of `t1`, beside fail evidence of `t` by `t`. -/
def selfFailBesideRequest : State :=
  { reviewing with
    pullRequest := { reviewing.pullRequest with task := "t", head := "t1" },
    tasks := [{ (default : Task) with
      id := "t", line := [implStep, reviewStep], «at» := 2, state := TaskRunning, passedHead := "t1",
      passedHeadOnMain := true, joinedHead := "t1", joinedInputs := [{ key := "head:t", head := "t1" }],
      joinAttempt := 1, pullState := PullRequestOpen, pullHead := "t1" }],
    runs := [{ (default : Run) with
      task := "t", place := 2, role := Reviewer, claim := "LEG-9/reviewer", entry := 1, given := true }],
    openRuns := [{ (default : OpenRun) with
      task := "t", place := 2, role := Reviewer, claim := "LEG-9/reviewer", entry := 1, generation := 2 }],
    rows := [{ reportedRow with
      task := "t", place := 2, commit := "t1", completed := 100,
      decision := { (default : ReviewDecision) with
        state := DecisionChangesRequested, head := "t1", body := "t is wrong", person := true } }],
    evidence := [{ failOfA with task := "t", attester := "t", position := 2, sourceHead := "t1", readHead := "t1" }] }

/-- **The implementer's report beside a request** (2c7f7caf, which replaces 11c8afb9's fresh review): the row keeps the
failed tasks its report named, none here, so the fail evidence of `t`'s own work beside the request is GitHub's and fails
nothing: the report passes `t`'s review, and `t` is neither joined again nor left waiting for its attestation, a wait
the core gives only a task that merges or implements nothing (`Carried`). Before 2c7f7caf the evidence started `t`'s
review again at the step it stood at (11c8afb9). -/
theorem handler_request_fail_implementer :
    ((reviewHandler selfFailBesideRequest 200 { comment with task := "t", head := "t1" }).1.tasks.getD 0
      default).wait ≠ WaitJoin ∧
    ((reviewHandler selfFailBesideRequest 200 { comment with task := "t", head := "t1" }).1.tasks.getD 0
      default).wait ≠ WaitAttestation ∧
    ((reviewHandler selfFailBesideRequest 200 { comment with task := "t", head := "t1" }).1.tasks.getD 0
      default).joinAttempt = 1 := by
  decide +kernel

/-- `m`'s own work on main, on a plan that does not attest, its reviewer completed at `m2` with verdict pass. -/
def historyReported : State :=
  { approvalOnBase with attests := false, rows := [{ reportedRow with commit := "m2", verdict := VerdictPass }] }

/-- **The case of the review history of work on main** (8d7b925c; Go's
`TestAReviewOfWorkOnMainTakesItsHistoryFromTheReport`): where GitHub does not decide `m`'s step, the reviewer's own
approval of `m1` before its completion moves no reviewed commit; the accepted report records the commit it names,
`m2`, before it moves `m` on. Before 8d7b925c the approval moved the reviewed commit to `m1`, and the report recorded
none. The control is `handler_history_off_main`. -/
theorem handler_history_on_main :
    (rowAt (reviewHandler { approvalOnBase with attests := false } 200 approves).1.rows "m" 1 Reviewer).reviewedHead =
      "" ∧
    (rowAt (reviewHandler historyReported 200 comment).1.rows "m" 1 Reviewer).reviewedHead = "m2" ∧
    ((reviewHandler historyReported 200 comment).1.tasks.getD 1 default).«at» = 2 := by
  decide +kernel

/-- **The control.** `m`'s work not on main: GitHub decides its step, and the reviewer's own approval of `m1` moves the
reviewed commit to `m1`. -/
theorem handler_history_off_main :
    (rowAt (reviewHandler { approvalOffBase with attests := false } 200 approves).1.rows "m" 1 Reviewer).reviewedHead =
      "m1" := by
  decide +kernel

/-! ## A request rejoins only where its failed input went back; a report-decided return sends back what it named

Go's core `TestARequestJoinsTheAttesterAgainOnlyWhereItsFailedInputWentBack` (`core/workflow/request_returned_test.go`,
infra-6532/t-g1-wom-p2-mig 78aa5bad, its receipt at a4c2beb5) on the copy's core settle reading (`rowRejects`), and
Go's `work_on_main_implicit_return_test.go` (d1541f1a) on the copy's engine. -/

/-- `m`'s reviewer's explicit pass at `m1`, a person's request for changes of `m1` beside it, in `failBesideRequest`,
where `a`'s work is on main, `m`'s is not, and `m`'s fail evidence of `a` of this entry and join attempt stands. -/
def passBesideRequest : Row := { failBesideRequest.rows.getD 0 default with verdict := VerdictPass }

/-- `failBesideRequest` after `a` went back for its failure: its fail keeps the receipt of that return
(`returnedFor`, the key of the fail's own entry and join attempt). -/
def returnedBesideRequest : State :=
  { failBesideRequest with
    evidence := failBesideRequest.evidence.map fun a =>
      { a with returnedValue := receiptKey a.entry a.attempt true 0, returnedKnown := true } }

/-- **The case of a request beside a round that returned nothing** (78aa5bad, its receipt at a4c2beb5, the receipt's
identity at 8fcf4e27; LEGION 2026-12-21): `a` never went back for the failure its evidence holds, and that fail keeps
the record of this fail that no return was made for it (`receiptKey 1 1 false 0`), so the evidence is GitHub's own and
nothing is to be read again: the core's settle reads no rejection from the request, and the explicit pass stands.
Five controls: `a` went back for that failure, which its fail keeps the receipt of, and the request rejects as
before, joining `m` again for a fresh read of `a`'s head; a row of no record (a release before the receipt wrote it)
rejects by the rule of that release; a record of another fail's identity, which a daemon of that release left behind
when it wrote its own entry over the row, reads as no record and rejects likewise; and so does a record of a gap no
longer `a`'s, which only that release's rejection leaves, raising `a`'s count alone (88d72711). A return of this
release, another attester's or a restart's, raises the count and the shadow together and moves no gap, so the record
stands through it and the request still rejects nothing: `a` at a count of 2 and a gap of 0 keeps its record. Before
78aa5bad fail evidence alone made the request a rejection. -/
theorem settle_request_returned :
    rowRejects failBesideRequest (failBesideRequest.tasks.getD 1 default) passBesideRequest = false ∧
    rowRejects { failBesideRequest with
      tasks := [{ inputAOnBase with pass := 2 }, failBesideRequest.tasks.getD 1 default] }
      (failBesideRequest.tasks.getD 1 default) passBesideRequest = false ∧
    rowRejects returnedBesideRequest (failBesideRequest.tasks.getD 1 default) passBesideRequest = true ∧
    rowRejects { failBesideRequest with
      evidence := failBesideRequest.evidence.map fun a => { a with returnedValue := "", returnedKnown := false } }
      (failBesideRequest.tasks.getD 1 default) passBesideRequest = true ∧
    rowRejects { failBesideRequest with
      evidence := failBesideRequest.evidence.map fun a =>
        { a with returnedValue := receiptKey (a.entry + 1) a.attempt false 0, returnedKnown := true } }
      (failBesideRequest.tasks.getD 1 default) passBesideRequest = true ∧
    rowRejects { failBesideRequest with
      tasks := [{ inputAOnBase with passGap := 1 }, failBesideRequest.tasks.getD 1 default] }
      (failBesideRequest.tasks.getD 1 default) passBesideRequest = true := by
  decide +kernel

/-- The same completed review, waiting for settlement with a current ancestry read and no merge step. -/
private def receiptSettleCase : State :=
  let m := failBesideRequest.tasks.getD 1 default
  let waiting := { m with
    wait := WaitAttestation
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:m", head := "m1" }]
    readComparedKnown := true
    readCompared := [{ key := "a", head := "a1" }] }
  { failBesideRequest with tasks := [inputAOnBase, waiting], rows := [passBesideRequest] }

/-- The return receipt makes the settle rejoin `m` instead of passing its last step. -/
theorem step_return_receipt_rejoins :
    let s := receiptSettleCase
    let withReceipt := { s with evidence := markReturned s.evidence s.tasks "a" "m" 1 }
    let out := step withReceipt (NewSettle 300)
    let m := out.1.tasks.getD 1 default
    m.id = "m" ∧ m.state = TaskRunning ∧ m.wait = WaitJoin ∧ m.joinAttempt = 2 ∧
    (out.2.any fun e => e.kind == EffectJoin && e.join.task == "m" && e.join.attempt == 2) = true ∧
    ((step out.1 (NewSettle 301)).1.tasks.getD 1 default).state ≠ TaskDone := by
  decide +kernel

/-- The explicit no-return stamp leaves the report standing. The first settle passes `m`; the next settle's
`finishPass` makes it done. A missing receipt is legacy unknown, not this control. -/
theorem step_no_return_receipt_finishes :
    let out := step receiptSettleCase (NewSettle 300)
    let m := out.1.tasks.getD 1 default
    m.id = "m" ∧ m.state = TaskPassed ∧ m.joinAttempt = 1 ∧
    (out.2.any fun e => e.kind == EffectJoin && e.join.task == "m") = false ∧
    ((finishPass { s := out.1, effects := [], «at» := 301 }).s.tasks.getD 1 default).state = TaskDone ∧
    ((step out.1 (NewSettle 301)).1.tasks.getD 1 default).state = TaskDone := by
  decide +kernel

/-- **The case of a report-decided return of what the report named** (d1541f1a): `m`'s own work on main, its report
naming `a`, off main, failed with no fail evidence of `a` kept (its round held a read): the return sends `a` back, by
the set the settlement resolved. Before d1541f1a the return read the evidence alone, found no failed input and erred,
so the fact rolled back and `a` stayed passed. The control is `handler_named_fail_on_main` (the same report beside the
evidence). -/
theorem handler_resolved_return :
    ((reviewHandler { namedFail with evidence := [] } 200 comment).1.tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/-- **The engine reads a report GitHub does not decide as the core's `reportFails` does.** Where GitHub does not decide
the step (`githubDecides` false), a reviewer's report passes (`engineReportPasses`, Go 845d8e1e's `joinedStep.passed`)
exactly where the core's `reportFails` finds no failure in it, whatever request for changes its row holds. -/
theorem reportPasses_core {s : State} {t : Task} {inputs : List String} {verdict : String} {named : List String}
    {decision : ReviewDecision} (hg : githubDecides s t inputs = false) :
    engineReportPasses verdict named = !reportFails s t inputs Reviewer verdict named decision := by
  have hv : verdictOf s t inputs Reviewer verdict = verdict := by simp [verdictOf, hg]
  unfold reportFails engineReportPasses
  rw [hv, hg]
  simp only [bne]
  cases verdict == VerdictFail <;> cases verdict == VerdictPass <;> cases named <;> simp

/-- **The join reads a step GitHub does not decide as the core reads a review step's report.** Wherever GitHub does not
decide the reviewer's step (`engineGithubDecides` false), `settleJoin`'s reading of it holds the join until the
reviewer's row is completed, and once it is, passes the step where the core's `reportFails` finds no failure in the
report (its verdict, and the failed inputs it names: the tasks its row keeps, Go 2c7f7caf's `reportNamed`, the core's
`row.failedTasks` at a step that attests inputs), at the head the core passes a review step at (`passedReviewHead`, an
approval counting), where no start head is told; it reads none of GitHub's round (no invalidation, merge-state wait or
push on its way). -/
theorem handler_join_core (s : State) (t : Task) (row : Row) (r : JoinReadings)
    (h : engineGithubDecides s t = false) (ht : r.told = "") :
    engineJoinedReviewer s t row r =
      if !(row.commit != "" || row.record != "") then { (default : JoinedReviewer) with waits := true }
      else { (default : JoinedReviewer) with
        passed := !reportFails s t (attestedInputs s t t.«at») Reviewer row.verdict (engineReportNamed s t row)
          row.decision
        head := passedReviewHead s t row (row.decision.state == DecisionApproved) } := by
  have hg : githubDecides s t (attestedInputs s t t.«at») = false := h
  have hp : passedReviewHead s t row (row.decision.state == DecisionApproved) =
      engineReportedReviewHead t row "" := by
    unfold passedReviewHead engineReportedReviewHead
    rw [hg, if_neg Bool.false_ne_true, orTold_empty, orTold_empty]
  unfold engineJoinedReviewer
  rw [h, if_pos (show (!false) = true from rfl), reportPasses_core (decision := row.decision) hg, hp, ht]

end ReviewHandler

end Workflow
