import Cores.ProgressLine.Workflow.GateRules

namespace ProgressLine
open _root_.Workflow

/-!
# The engine's review handler, as a write the runner applies (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 08:34Z, item (9), on the progress guarantee's exclusion `WorkNotStanding`: "no contract
left at the end: model the review handler as an engine write now, on the #10082 line, and change the rule". Only the
core's settle rule is a rule change (`Step.lean`, `WorkUnstoodRules.lean`); this module says what the engine does.

A GitHub review of a pull request reaches the engine, not the core: `Engine.review` (`workflow/engine.go:430`,
`workflow/review.go:1049-1196` at daemon-cutover **0d2156a2**; every `file:line` below is that commit, under
`packages/daemon/internal/`). `reviewHandler` follows it step by step:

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
   stands (`TaskScope.reviewRoundStands`, `workflow/scope.go:158-161`, `:1172-1174`). Its decision
   (`:1175`) is written on each of the round's linked pull requests it is of (`decideEach`, `:1203-1229`), and on the
   reviewer's row only where it is of the task's own (`ownDecided`, `:1180`, `:1189-1192`), the commit the reviewer read
   moved there first where it is the reviewer's own review of the entry that stands (`recordReview`,
   `workflow/review_round.go:367-386`, `record/phase_rows.go` `RecordReview`; `:1181-1187`). The round is settled
   (`:1194`).
5. The settle (`settleReview`, `:1737-1809`): a rejection is applied where `rejectedAttestation` says so
   (`workflow/attestation.go:498-558`, `:1757-1762`), and returns the work (`transition`,
   `workflow/engine_transition.go:56-353`); an approval attests (`approveAttestation`, `attestation.go:174-220`) and
   moves on; a round stuck on the merge state writes its told marks and tells (`tellStuckMergeState`, `:1830-1861`,
   `markStuckTold` `:1867-1877`); a round stuck undecided clears a deferral of another head (`clearDeferredReview`,
   `workflow/deferred_review.go:80-88`, `:1784-1793`), and tells unless it is stuck as before (`:1800-1806`,
   `tellStuckReview` `deferred_review.go:117-133`).

What moved between 1f57adef, where this module was first written, and 0d2156a2 (`git diff` of the two over
`workflow/`: `review.go` and `attestation.go` alone; `scope.go`, `review_round.go`, `deferred_review.go` and
`engine_transition.go` are unchanged, so every reading cited from them stands at its old line):

- `review.go:1757-1758`: the rejection's `rejectedAttestation` now runs for **every** task on an attesting plan, not
  only one that implements nothing, and takes the linked pull request the review rejected (`r.other`).
- `attestation.go:484-493` `failureOnMain` and `:565-592` `rejectionReturnsWork` are new (main's #9982 at 22fa0ba1
  ported into the review path, LEGION 2026-12-18 17:14Z (2), row 8, a regression this closes): a rejection whose
  failed tasks are all merged as their own work is **not applied**, and the reviewer is told once. Before it, the
  rejection was applied and left an attester that implements nothing waiting at no head, on main (ProgressProof's
  `cx_reviewOnMain`). `returnable` (`:464-477`) reads each failed task's own merged pull request.
- `attestation.go:498-509`: a task that **implements** is now failed by its own review through the same check (a
  rejection of a linked pull request is of other work and is applied); at 1f57adef such a task never reached here.
- `attestation.go:108-115` `passedHeadCurrent` reads `record.StoredPlan.ReadStands(task, evidence)` in place of
  `ownHeadCovered(task, pr)`: the merged pull request no longer covers the head, and the read must have compared the
  inputs the task needs now.
- `attestation.go:449-461` `inputsDone` is now the engine's own, each need `inputDone` (`:437-447`: record-done, or its
  steps passed with its own pull request merged); `finishAttested` (`:117-172`) and `queueAttestationRead`
  (`:606-627`) read it in place of the plain record-done `inputsDone` (`:75-83`, now read by nothing on this path).
- `attestation.go:381-425` `mergeAttested`: a task whose own pull request merged passes its gate once the other tasks
  hold it no more, and asks no read of its head (rule 7b of main's #9982 and Go's gate, which LEGION's ruling (B) of
  2026-12-19 21:37:45Z keeps); the other tasks are judged by `inputDone`, not record-done.
- `attestation.go:606-632` `queueAttestationRead` asks the read on `ReadStands` and no longer errs where the place has
  no run of the task's own (`ownRun`, `:629-632`).
- Lines that only moved: `attesterCovered` `:30`, `taskAttested` `:47`, `joinedCurrent` `:85`, `ownHeadCovered` `:100`,
  `finishAttested` `:117`, `approveAttestation` `:174`, `failedInputs` `:222`, `returnAttested` `:233-346` (unchanged
  in body), `waitAttestation` `:348-362`, `inputDone` `:437`, `containsAttestationHeads` `:594`,
  `clarifyAttestationFailure` `:778-796`.

Where a decided rule changes the review path's Go, the handler follows the rule, and says which: LEGION's decision of
2026-12-17 22:45Z removing the seven obsolete holds deletes the linger guards (`review.go:1754-1756`, `:1803-1805`,
`:1836-1838`, `attestation.go:183-185`, `engine_transition.go:89-91`) and the transition's children's and retro's holds
(`no-obsolete-hold-for-go.md`); LEGION's decision of 2026-12-18 15:01Z deletes the stop of a task with no step to return
to (that note's §8, `engine_transition.go:111`). A decided rule whose Go note changes only the core (the on-main gate of
2026-12-18 15:49Z, `main-gate-for-go.md`, which LEGION's ruling (B) of 2026-12-19 21:37:45Z superseded with Go's gate;
#9982's cover and the on-main needs, `attest-coverage-for-go.md`; the revocable returns, `input-return-for-go.md`,
`rule-2-for-go.md`) does not change the review path, which keeps the engine's own readings.

What the copy's state cannot hold is carried by the fact (`ReviewFact`), each field the value of the engine's own
reading: the author and submission (`byReviewApp`, `byReviewer`, `reviewersAnswer`, `reviewHead`, `RefusesRound`), the
submission time against the run's entry (`earlierRound`'s time and entry cases), the review's order against the pull
request's `ReviewSeen` (`reviewFresh`), a linked pull request's draft flag (`mergesInRound`, `:1494-1497`), and the
entry the review was submitted at (`reviewedCommitStays`, `:1262-1272`). `ReviewSeen` itself is no field of the copy's;
its write marks the issue moved (`putPullRequest`, `workflow/pullrequest.go:139`, `pullRequestNews` `:312-325`), as
each move of a task does (`arrive`, `engine_transition.go:459`): both set `movedAt`. A decision or refusal written on a
linked pull request is no news (`classify/run.go:37-42` reads no decision) and marks nothing.

Joins: at 0d2156a2 plan validation refuses every join (`plan/validate_steps.go:138-142`), so the join cases of
`reviewRoundStands` (`joinsReview`, `scope.go:123-125`), of `reviewerRunsAt` (`scope.go:93-100`) and of the settle
(`review.go:1743-1751`, `:1763-1765`, `:1772-1774`) are unreachable and the copy's lines hold none.

The transition's moves follow Go's `transition` (ProgressProof's FactNext §5): no run, owed start, agent's wait or
occupant is written and no core effect minted, since the start is handed off (`keepCore`, `engineEnter`); the merge's
gate is the engine's (`engineMergeAttested`); only passed inputs return (`engineReturnAttested`); a task with no step to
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

/-- `record.PhaseAt` (`record/plan.go:759-781`): a task passed or done stands in done whatever its place (so does a task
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
`record/record_running.go:113-142`) hold the task's step at its place as the reviewer's at phase `p`; a step that waits
for its agent is no running step (`record_running.go:89-90`). [INFERENCE: the running rows are the task's own step
while it runs or is held, `pods.RunningColumn` not traced.] -/
def engineReviewerRunsAt (t : Task) (p : Phase) : Bool :=
  let (step, ok) := stepAt t t.«at»
  ok && step.role == Reviewer && step.phase == p && (t.state == TaskRunning || t.state == TaskHeld) &&
    t.wait != WaitAgent

/-- `TaskScope.reviewRoundStands` (`scope.go:158-161`), no join at 0d2156a2. -/
def reviewRoundStands (t : Task) : Bool :=
  engineStandsAt t == Reviewing || engineReviewerRunsAt t (engineStandsAt t)

/-- `TaskScope.reviewRoundOpen` (`scope.go:149-152`), no join: the round is judged at reviewing (`roundAt`,
`scope.go:166-171`) only where this holds. -/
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
handed off, `workflow/effects_starts.go:152-153`, `effects_tasks.go:83-93`, and its run opens at the start,
`record.StartRun`). -/
def keepCore (before after : Stepping) : Stepping :=
  { after with s.runs := before.s.runs, s.owed := before.s.owed, s.agentWaiters := before.s.agentWaiters,
               s.runningAgents := before.s.runningAgents, s.lastEffect := before.s.lastEffect,
               effects := before.effects }

/-- A task the record holds done (`record.TaskDone`): the loader reads it as done, or verifying where its issue's close
waits (`corerun/workflowcore/line.go:213-217`). A task that left (`record.TaskLeft`) also loads as done (`:218-219`),
which the copy's state cannot tell apart. -/
def recordDone (t : Task) : Bool := t.state == TaskDone || t.state == TaskVerifying

/-- The engine's `inputDone` (`attestation.go:437-447`): `need` is record-done, or its steps passed and its own pull
request merged as the issue's work (`ownPullRequestMerged` `:410-418`, `record.IssueMerged`). It reads no
`passedHeadOnMain`, which the copy's `onMain` also counts. -/
def engineInputDone (need : Task) : Bool :=
  recordDone need || stepsPassed need && onMainByOwnPullRequest need

/-- The engine's `inputsDone` (`attestation.go:449-461`, new at 0d2156a2): each need `engineInputDone`. At 1f57adef it
was the plain `inputsDone` (`:75-83`), each need record-done. -/
def engineInputsDone (tasks : List Task) (t : Task) : Bool :=
  t.needs.all fun id => (taskOf tasks id).2 && engineInputDone (taskOf tasks id).1

/-- The read of `t`'s own head that stands. The engine reads `record.StoredPlan.ReadStands(task, evidence)`
(`attestation.go:109`, `:607`, new at 0d2156a2 from main's #9982 at 22fa0ba1), which asks that a read of the joined head
stands **and** that it compared the inputs the task needs now (`ReadCompared`). On `infra-6532/progress-b` the state
holds the digest (`Task.readCompared`, `readComparedKnown`, `Main9982Rules.lean`), so the model reads Go's whole
condition: the copy's `readStands`. At 1f57adef a merged pull request at the joined head also covered it
(`ownHeadCovered(task, pr)`, `:100-103`, read by nothing on this path). -/
def engineOwnHeadCovered (s : State) (t : Task) : Bool := readStands s t

/-- The engine's `passedHeadCurrent` (`attestation.go:108-115`): the read stands (`engineOwnHeadCovered`) and the task's
own pull request, where it has one, is at its joined head. At 1f57adef it also asked `ownHeadCovered` with that pull
request; now the read alone covers the head. -/
def enginePassedHeadCurrent (s : State) (t : Task) : Bool :=
  engineOwnHeadCovered s t && (t.pullState == "" || t.pullHead == t.joinedHead)

/-- The engine's `queueAttestationRead` (`attestation.go:606-627`): the read of `t`'s head is asked where no read of it
stands and its needs are done (`engineInputsDone`). At 1f57adef a due read with no run of `t`'s own at its place erred
and rolled the fact back; at 0d2156a2 `ownRun` (`:629-632`) answers "not its own" and the read is simply not asked. The
read itself is an outbox write. -/
def engineReadDue (s : State) (t : Task) : Bool :=
  !engineOwnHeadCovered s t && engineInputsDone s.tasks t

/-- One round of the engine's `finishAttested` (`attestation.go:117-172`): each passed task's attested heads told
(`tellAttestedHeads`, the told marks the core loads), its read asked, and each passed task whose join is current,
attested and covered, whose needs are done (`engineInputsDone`) and whose passed head is current, made done. At
1f57adef the needs were read as record-done and no read erred here. -/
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
    if !joinedCurrent round.tasks t || !taskAttested round t.id || !attesterCovered round t ||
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

/-- The engine's `mergeAttested` (`attestation.go:381-425`, rewritten at 0d2156a2): finish; a task whose own pull
request merged as the issue's work asks no read of its head and passes once every other task holds it no more
(`engineInputDone`): rule 7b of main's #9982 and Go's gate, which LEGION's ruling (B) of 2026-12-19 21:37:45Z keeps;
any other task asks its read, waits on the same other tasks, and passes on its own cover. At 1f57adef every other task
had to be record-done, with no pass on main, and the read of the merged task's head was asked too. -/
def engineMergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  if !st.s.attests then
    return (true, st)
  let st := engineFinishAttested st
  let t := st.s.tasks.getD ti default
  for u in st.s.tasks do
    if u.id != t.id && !engineInputDone u then
      return (false, st)
  if onMainByOwnPullRequest t then
    return (true, st)
  return (enginePassedHeadCurrent st.s t && joinedCurrent st.s.tasks t && taskAttested st.s t.id &&
    attesterCovered st.s t && containsAttestationHeads st.s t, st)

/-- The engine's `failureOnMain` (`attestation.go:484-493`, new at 0d2156a2; main's #9982 at 22fa0ba1 ported into the
review path, LEGION 2026-12-18 17:14Z (2)): the failure names tasks and none of them can go back, each one's own pull
request having merged as the issue's work (`returnable` `:464-477`, `ownPullRequestMerged`). It reads no
`passedHeadOnMain`, which the core's `onMainFailure` also counts. -/
def engineFailureOnMain (s : State) (failed : List String) : Bool :=
  !failed.isEmpty && failed.all fun id => onMainByOwnPullRequest (taskOf s.tasks id).1

/-- The words the engine's `rejectionReturnsWork` sends the reviewer (`attestation.go:588-590`): the core's
`failureOnMainWords` (`Attest.lean`) says "every task", and reads main by `onMain`; the engine's says "every
implementation task", and reads it by the merged own pull request. -/
def engineFailureOnMainWords (pull head task : String) (failed : List String) : String :=
  s!"A review of {pull} at head {head} requested changes in task {task}'s step, and every implementation task that step fails, {String.intercalate ", " failed}, is merged as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. " ++
    "Approve the pull request, then pass this step, and tell the architect what fails on main."

/-- The engine's `rejectionReturnsWork` (`attestation.go:565-592`, new at 0d2156a2): a rejection whose failure is not
main's is applied; one whose failure is main's is not, and the reviewer is told once, under the processed mark
`attestation-failure-on-main` keyed on the issue, its generation, the task, the reviewer's entry, the join attempt and
the head (`:582`), a mark the core loads (`corerun/workflowcore/load.go:390-393`). `other` is the linked pull request
the review rejected (0 for the task's own), which names the pull request and head the words carry (`:575-581`). The
engine enqueues a `record.CapPrompt`; the copy's effects have no kind for a prompt, so the role message stands for it,
with no id. [INFERENCE: `entryWorker` (`:571`) errs where the reviewer's run names no claim; the model reads
`reviewerClaim`.] -/
def engineRejectionReturnsWork (st : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    Bool × Stepping := Id.run do
  if !engineFailureOnMain st.s failed then
    return (true, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let mut pull := s!"task {t.id}'s pull request"
  let mut head := row.decision.head
  if other > 0 then
    let pr := st.s.linked.getD (other - 1) default
    pull := prName pr.repo pr.number
    head := pr.head
  let told : Told := { kind := ToldFailureOnMain,
                       key := s!"{st.s.issue}:{st.s.generation}:{t.id}:{entry.entry}:{t.joinAttempt}:{head}" }
  if st.s.told.contains told then
    return (false, st)
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := reviewerClaim st.s t
  st := engineTell st { (default : Effect) with
    kind := EffectRoleMessage
    message := { «to» := reviewer, role := Reviewer,
                 body := engineFailureOnMainWords pull head t.id failed.mergeSort } }
  return (false, st)

/-- The engine's `rejectedAttestation` (`attestation.go:498-558`, rewritten at 0d2156a2). A task that implements is
failed by its own review: a rejection of a linked pull request is of other work and is applied, its own is applied
unless its own work is on main (`engineRejectionReturnsWork` of itself). A task that implements nothing fails its
inputs: no attested input, applied; the inputs this entry and join attempt failed, applied where each failed at the
decision's head and the input's passed head, and where the failure is not main's; else one input and a decision, a fail
written where the decision's head is constructed from its passed head, and only where the failure is not main's. At
1f57adef there was no main check (`:420-466`) and the settle called this for an attester alone. A clarification it
sends (`clarifyAttestationFailure`, `:778-796`) is a prompt and a processed mark of a kind the core does not load. -/
def engineRejectedAttestation (st : Stepping) (t : Task) (row : Row) (other : Nat) : Bool × Stepping := Id.run do
  if implements t then
    if other > 0 then
      return (true, st)
    return engineRejectionReturnsWork st t row [t.id] 0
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
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })


/-- The engine's `waitAttestation` (`attestation.go:339-353`): the task's step waits for its attestation; nothing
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

/-- `transition(TriggerReviewApproved)` (`engine_transition.go:56-353`) on the task at `ti`, `row` its reviewer's row:
the pass's head recorded at its last implementation step or its last step (`:130-163`); at the step before its merge the
engine's gate (`:164-172`, `engineMergeAttested`), shut leaving the task waiting for its attestation; else the task
arrives at its next place, or passes its last (`doneState`), and the start of that place is handed off
(`engineEnter`). No linger guard (`:89-91`, deleted by the holds' note). `none` where Go errs. -/
def engineMoveOn (st : Stepping) (ti : Nat) (row : Row) : Option Stepping := do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let lastStep := isStepPlace t t.«at» && !isStepPlace t (t.«at» + 1)
  let implemented := t.«at» == lastImplementation t
  if st.s.attests && isStepPlace t t.«at» && t.wait != WaitAttestation && (implemented || lastStep) then
    let mut head := if decisionHeld row.decision then row.decision.head else row.commit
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

/-- A rejoin's round reset changes only its rows and linked pull requests. Each selected row keeps its key and
completion, as `rejoinedRow` specifies. -/
theorem clearRejoinedRound_frame (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    clearRejoinedRound st t place step =
      { st with
        s.rows := st.s.rows.map (fun row =>
          if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row else row),
        s.linked := if step.role == Reviewer then withoutLinkedDecisions st.s.linked else st.s.linked } := by
  unfold clearRejoinedRound
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- LEGION's decision of 2026-12-19 01:28:29Z, on ProgressProof's heads invariant: a rejection that fails an input
whose work is not on main keeps failing it, and in the same step moves an attester that implements nothing and whose
own work is on main by its 2026-12-18 20:16Z rejoin form (`reach-rules-for-go.md` §1: back to its first attesting
place, running, its Pass and JoinAttempt raised, its join asked, keeping its id, its own pull request's state and
merge, `passedHeadOnMain` and its passed head), in place of the plain wait for an attestation that would leave it at
the passed head "" for ever. The rejection is not refused: a failed review keeps its failure. The join is the engine's
ask, so it mints no effect of the core's (`engineTell`), and the move marks the issue moved. Like the core's rejoin,
it clears the round of the first attesting step while retaining the fields `rejoinedRow` keeps. -/
def engineRejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return engineWait st ti
  let «from» := engineStanding t
  let rejoined := SettleAttest.Rejoined t
  let mut st := { st with s.tasks := putTask st.s.tasks ti rejoined }
  st := clearRejoinedRound st rejoined place step
  st := engineTell st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt + 1, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }
  return arrived st

/-- The engine's `returnAttested` (`attestation.go:233-346`) on the attester at `ti`: no failed input of its reviewer's
entry errs (`:271-273`); else it waits for its attestation, each failed input's head is told (`tellInputHead`, the told
marks the core loads), and each failed input whose record state is passed, and only such (`:302-305`, FactNext §5
item 3), is returned to its last implementation step, its pass counted (`recordPass`), its start handed off; one with
no implementation step errs (`:306-309`). An attester whose own work is on main is rejoined in place of that wait
(`engineRejoinAttester`, LEGION 2026-12-19 01:28:29Z), after the inputs it fails are told and returned. The core's
revocable returns (`input-return-for-go.md`, `rule-2-for-go.md`) change the core's `returnAttested`, not the review
path's; the children's hold of a returned input (`:316-334`) is deleted by the holds' note. -/
def engineReturnAttested (st : Stepping) (ti : Nat) (row : Row) : Option Stepping := do
  let t := st.s.tasks.getD ti default
  let (entry, _) := entryRun st.s.runs t.id t.«at» row.role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.isEmpty then
    failure
  let rejoins := onMain t && !implements t
  let mut st := if rejoins then st else engineWait st ti
  for id in failed do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := keepCore st (tellInputHead st id a.sourceHead "failed" a.readHead)
  for id in failed do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    if input.state != TaskPassed then
      continue
    let place := lastImplementation input
    if place == 0 then
      failure
    let returned := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
    st := { st with s.tasks := putTask st.s.tasks ii returned }
    st := engineEnter (arrived st) ii
  if rejoins then
    return engineRejoinAttester st ti
  return st

/-- `transition(TriggerReviewRejected)` (`engine_transition.go:56-129`, `:187-236`, `:268-338`) on the task at `ti`: an
attester on an attesting plan returns its failed inputs (`:103-105`, `engineReturnAttested`); any other task returns to
the implementation step before its review (`returnOf`, `workflow/line.go:767-783`), its pass counted. Where none comes
before it, Go stops the task (`:109-111`, `stopUnreturned`); LEGION's decision of 2026-12-18 15:01Z (R7: the step runs
again itself, as one return) deletes that stop on this path (`no-obsolete-hold-for-go.md` §8: `engine_transition.go:111`,
`line.go:767-783`), so the step runs again at its own place (`returnPlace`, FactNext §5 item 4). No linger guard. -/
def engineReturnWork (st : Stepping) (ti : Nat) (row : Row) : Option Stepping := do
  let t := st.s.tasks.getD ti default
  if st.s.attests && !implements t && (attestedInputs st.s t t.«at»).length > 0 then
    return (← engineReturnAttested st ti row)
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

/-- `settleReview`'s round stuck other than on the merge state (`review.go:1780-1806`): undecided and not the
reviewer's answer, a deferral of this head waits, one of another head is cleared (`clearDeferredReview`), and a reviewed
head in conflict owed a merge forward waits; a round stuck as before tells nothing; else the architect hears
(`tellStuckReview`, `deferred_review.go:117-133`). Its linger guard (`:1803-1805`) is deleted by the holds' note. -/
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
  let mut topic := ""
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  st := engineTell st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := said, why := r.reason,
      topic } }
  return st

/-- `settleReview` (`review.go:1737-1809`), no join at 0d2156a2. Its moves follow Go's `transition` (FactNext §5):
a rejection is applied by `engineRejectedAttestation` (`:1757-1762`), which at 0d2156a2 runs for every task on an
attesting plan, the rejected linked pull request with it (`r.other`), and returns the work (`engineReturnWork`,
`:1766`); an approval attests (the copy's `approveAttestation`, whose engine twin's linger guard the holds' note
deletes, `attestation.go:183-185`) and moves on (`engineMoveOn`, `:1775`). The rejection's linger guard (`:1754-1756`)
is deleted by the holds' note (LEGION 2026-12-17 22:45Z). `none` where Go errs, so the fact's transaction rolls
back. -/
def engineSettleReview (st : Stepping) (ti : Nat) (row : Row) (before : Round) (said : String) (answered : Bool) :
    Option Stepping := do
  let t := st.s.tasks.getD ti default
  let r := engineReviewRound st.s t row st.«at»
  if r.outcome == .roundRejected then
    let mut st := st
    if st.s.attests then
      let (ready, failedAt) := engineRejectedAttestation st t row r.other
      if !ready then
        return failedAt
      st := failedAt
    return (← engineReturnWork st ti row)
  else if r.outcome == .roundApproved then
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
    if v.byReviewer && v.entryStands then
      row := recordReview s row entry v.head
    row := { row with decision }
    st := { st with s.rows := putRow st.s.rows row }
  match engineSettleReview st ti row before said v.answered with
  | some settled => return (settled.s, settled.effects)
  | none => return (s, [])

/-- One fact of the review handler: its write, then the fact's close, the core's `Settle` at the same time. -/
def reviewFact (s : State) («at» : Core.Time) (v : ReviewFact) : State :=
  (step (reviewHandler s «at» v).1 (NewSettle «at»)).1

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
    ¬ WorkStandsDoc afterReview (afterReview.tasks.getD 1 default) ∧
    (afterReview.tasks.getD 0 default).state = TaskRunning ∧ (afterReview.tasks.getD 0 default).«at» = 1 ∧
    (evidenceOf afterReview.evidence "a" "m" 1).1.verdict = VerdictFail ∧
    afterReview.movedAt = 200 := by
  decide +kernel

/-- info: 'ProgressLine.Workflow.ReviewHandler.handler_leaves_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_leaves_unstood

/-! ## The handler's cases beside the route, each against `review.go` -/

/-- `m` held at its review: its round stands (`reviewRoundStands` reads the hold's phase, `scope.go:154-161`) but is not
open (`reviewRoundOpen` reads the hold, `scope.go:149-152`). -/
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

/-- `m`'s own pull request merged to main. -/
def mergedReviewing : State := { reviewing with tasks := [inputA, { reviewer with pullState := PullRequestMerged }] }

/-- `m` passed at its review step: it stands in done (`record.PhaseAt`, `record/plan.go:767-769`), so no round of it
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

/-- The told record `rejectionReturnsWork` writes for it. -/
def mainFailureTold : Told := { kind := ToldFailureOnMain, key := "LEG-9:2:m:1:1:m1" }

/-- The handler alone on the route. -/
def routeWrite : State × List Effect := reviewHandler reviewing 200 changesRequested

/-- The table:

1. the guard reads holds: a review of `m` held at its review writes the decision, and the round, not open, moves
   nothing (`review.go:1172-1192`, `:1739`);
2. a review of a linked pull request writes that pull request's decision and not the reviewer's row (`decideEach`,
   `:1176-1193`), and the rejection it gives returns nothing where the row holds no decision (`rejectedAttestation`,
   `attestation.go:449-455`);
3. a person's review writes the decision but records no reviewed commit (`:1181`);
4. a review older than the newest consumed, or of a round that is over, changes nothing (`:1097-1110`); a refusal that
   lasts is kept on the reviewer's row and nothing moves (`:1112-1156`);
5. on a plan that does not attest, the rejection writes no fail (`:1757`); on one that does, it fails an input whose own
   pull request is open even where the attester's own merged (`engineFailureOnMain` reads the failed tasks, not the
   attester);
5b. a rejection whose one failed input's own pull request merged as the issue's work is not applied
   (`rejectionReturnsWork`, `attestation.go:565-592`): no fail is written, nothing moves or waits, and the reviewer is
   told once under the mark `attestation-failure-on-main` (`:582-591`). Before 0d2156a2 the rejection was applied and
   left the attester waiting at no head (ProgressProof's `cx_reviewOnMain`);
6. a comment on a round stuck undecided clears the deferral of another head (`:1784-1793`), the round stuck as before
   telling nothing (`:1800-1802`);
7. on a passed task, which stands in done (`record/plan.go:767-769`), no round stands or is open: the reviewer's request
   for changes is consumed (`seeReview`, the issue marked moved) and writes nothing else (`:1159`, `:1172-1174`); a
   refusal that lasts is kept on the reviewer's row (`:1140-1146`) and the round, not open, moves nothing (`:1156`,
   `:1739`);
8. the transition (FactNext §5): the route's return of `a` writes no run, no owed start, no agent's wait or occupant and
   mints no core effect (item 1); an input done, not passed, is failed but not returned, and the attester waits
   (item 3, `attestation.go:302-305`); on a plan that does not attest, `m`, with no implementation step before its
   review, runs its step again, its pass counted, as LEGION decided at 15:01Z (item 4);
9. a rejection that fails an input whose work is not on main, by an attester that implements nothing and whose own work
   is on main, keeps the fail and the input's return, and moves the attester by the rejoin form in the same step
   (LEGION 2026-12-19 01:28:29Z, `engineRejoinAttester`): running again at its first attesting place, waiting for its
   join, its Pass and JoinAttempt raised, its id, pull request, on-main facts and passed head kept, the join asked.
   The control is the route itself (`handler_leaves_unstood`), whose attester is not on main and still waits. -/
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
    (evidenceOf (reviewHandler mergedReviewing 200 changesRequested).1.evidence "a" "m" 1).1.verdict = VerdictFail ∧
    ((reviewHandler mergedReviewing 200 changesRequested).1.tasks.getD 1 default) =
      SettleAttest.Rejoined { reviewer with pullState := PullRequestMerged } ∧
    ((reviewHandler mergedReviewing 200 changesRequested).1.tasks.getD 0 default).state = TaskRunning ∧
    ((reviewHandler mergedReviewing 200 changesRequested).1.tasks.getD 0 default).«at» = 1 ∧
    ((reviewHandler mergedReviewing 200 changesRequested).1.tasks.getD 0 default).pass = 1 ∧
    (reviewHandler mergedReviewing 200 changesRequested).2.any
      (fun f => f.kind == EffectJoin && f.join.task == "m") = true ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).1.evidence = [] ∧
    ((reviewHandler mainFailureReviewing 200 changesRequested).1.tasks.getD 1 default) = reviewer ∧
    ((reviewHandler mainFailureReviewing 200 changesRequested).1.tasks.getD 0 default) =
      { inputA with pullState := PullRequestMerged } ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).1.told = [mainFailureTold] ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).2.map (·.kind) = [EffectRoleMessage] ∧
    (reviewHandler mainFailureReviewing 200 changesRequested).2.map (·.message.to) = ["LEG-9/reviewer"] ∧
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

/-- info: 'ProgressLine.Workflow.ReviewHandler.handler_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_cases

/-! ## A review rejoin clears the first attesting step's row -/

namespace RejoinReset

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-9/tester", attests := true }

def oldTestRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Tester, claim := "LEG-9/tester",
    reviewedHead := "older-head", reviews := [{ claim := "LEG-9/tester", head := "older-head", entry := 1 }] }

def otherRow : Row :=
  { (default : Row) with task := "z", place := 1, role := Tester, version := 9, completed := 50 }

/-- The tester runs the first attesting step; the attester's own work is on main, and its input is not. -/
def beforeTest : State :=
  { reviewing with
    tasks := [inputA, { reviewer with line := [testStep, reviewStep, mergeStep], pullState := PullRequestMerged }],
    rows := [oldTestRow, otherRow],
    runs := [{ (default : Run) with
                 task := "a", place := 1, role := Implementer, claim := "LEG-9/impl", entry := 1, given := true },
             { (default : Run) with
                 task := "m", place := 1, role := Tester, claim := "LEG-9/tester", entry := 1, given := true }],
    openRuns := [] }

def testReport : Report :=
  { (default : Report) with
    key := "test-1", claim := "LEG-9/tester", role := Tester, task := "m",
    generation := 2, serving := 2, entry := 1, commit := "m1", verdict := VerdictPass,
    body := "{\"test\":\"passed\"}", record := "test-record", version := 7, session := "test-session" }

def afterTest : State := (step beforeTest (NewReport 100 testReport)).1

/-- The loader's no-verdict tester-row snapshot, after the tester's report and move. This projection is explicit:
the mirror's `NewReport` above moves on `VerdictPass`; it does not model the newer no-verdict route. -/
def noVerdictSnapshot : State :=
  { afterTest with rows := afterTest.rows.map fun row =>
      if row.task == "m" && row.place == 1 && row.role == Tester then { row with verdict := "" } else row }

/-- Plant: the old engine rejoin, which does not clear the row or linked decisions. -/
def faultyUnclearedRejoin (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return engineWait st ti
  let «from» := engineStanding t
  let mut st := { st with s.tasks := putTask st.s.tasks ti (SettleAttest.Rejoined t) }
  st := engineTell st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt + 1, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }
  return arrived st

def faultOut : Stepping := faultyUnclearedRejoin { s := noVerdictSnapshot, effects := [], «at» := 200 } 1

/-- The tester's actual pass reaches review. The rejection rejoins at the test, clears its report and keeps its
verdict, completion time and review history. A row of another task stays unchanged. -/
theorem test_pass_rejection_clears_first_row :
    (afterTest.tasks.getD 1 default).«at» = 2 ∧
    (rowAt afterTest.rows "m" 1 Tester).version = 7 ∧
    (rowAt afterTest.rows "m" 1 Tester).verdict = VerdictPass ∧
    ((reviewHandler afterTest 200 changesRequested).1.tasks.getD 1 default).«at» = 1 ∧
    ((reviewHandler afterTest 200 changesRequested).1.tasks.getD 1 default).wait = WaitJoin ∧
    ((reviewHandler afterTest 200 changesRequested).2.any fun e =>
      e.kind == EffectJoin && e.join.task == "m" && e.join.place == 1) = true ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).version = 0 ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).commit = "" ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).record = "" ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).report = "" ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).session = "" ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).claim = "LEG-9/tester" ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).verdict = VerdictPass ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).completed = 100 ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).reviewedHead = "older-head" ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "m" 1 Tester).reviews =
      [{ claim := "LEG-9/tester", head := "older-head", entry := 1 }] ∧
    (rowAt (reviewHandler afterTest 200 changesRequested).1.rows "z" 1 Tester) = otherRow := by
  repeat' apply And.intro
  all_goals decide +kernel

/--
info: 'ProgressLine.Workflow.ReviewHandler.RejoinReset.test_pass_rejection_clears_first_row' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms test_pass_rejection_clears_first_row

/-- On the no-verdict snapshot, the planted old rejoin leaves the tester's serial and head despite asking a join
without opening a bound; the real review rejection clears them and keeps the completion. -/
theorem no_verdict_trace_refutes_uncleared_rejoin :
    (rowAt noVerdictSnapshot.rows "m" 1 Tester).version = 7 ∧
    (rowAt noVerdictSnapshot.rows "m" 1 Tester).verdict = "" ∧
    (faultOut.s.tasks.getD 1 default).«at» = 1 ∧
    (faultOut.s.tasks.getD 1 default).wait = WaitJoin ∧
    (faultOut.effects.any fun e => e.kind == EffectJoin && e.join.task == "m" && e.join.place == 1) = true ∧
    (faultOut.effects.any fun e => e.kind == EffectOpen) = false ∧
    (faultOut.s.owed.any fun o => o.task == "m" && o.place == 1 && o.role == Tester) = false ∧
    (rowAt faultOut.s.rows "m" 1 Tester).version = 7 ∧
    ¬ (rowAt faultOut.s.rows "m" 1 Tester).version = 0 ∧
    (rowAt faultOut.s.rows "m" 1 Tester).commit = "m1" ∧
    (rowAt faultOut.s.rows "m" 1 Tester).verdict = "" ∧
    (rowAt (reviewHandler noVerdictSnapshot 200 changesRequested).1.rows "m" 1 Tester).version = 0 ∧
    (rowAt (reviewHandler noVerdictSnapshot 200 changesRequested).1.rows "m" 1 Tester).commit = "" ∧
    (rowAt (reviewHandler noVerdictSnapshot 200 changesRequested).1.rows "m" 1 Tester).verdict = "" ∧
    (rowAt (reviewHandler noVerdictSnapshot 200 changesRequested).1.rows "m" 1 Tester).completed = 100 := by
  repeat' apply And.intro
  all_goals decide +kernel

/--
info: 'ProgressLine.Workflow.ReviewHandler.RejoinReset.no_verdict_trace_refutes_uncleared_rejoin' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_verdict_trace_refutes_uncleared_rejoin

/-- A reviewer-first rejoin also clears the linked round; it keeps the old row's verdict and completion. -/
theorem reviewer_rejoin_clears_linked_round :
    let row : Row :=
      { (default : Row) with
        task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer",
        commit := "m1", record := "review-record", version := 7, verdict := VerdictFail, completed := 100,
        decision := { (default : ReviewDecision) with state := DecisionChangesRequested } }
    let pr : PullRequest := { linkedPull with decision := { (default : ReviewDecision) with state := DecisionApproved } }
    let st : Stepping := { s := { mergedReviewing with rows := [row], linked := [pr] }, effects := [], «at» := 200 }
    let out := engineRejoinAttester st 1
    (out.s.tasks.getD 1 default).wait = WaitJoin ∧
    (rowAt out.s.rows "m" 1 Reviewer).version = 0 ∧
    (rowAt out.s.rows "m" 1 Reviewer).record = "" ∧
    (rowAt out.s.rows "m" 1 Reviewer).verdict = VerdictFail ∧
    (rowAt out.s.rows "m" 1 Reviewer).completed = 100 ∧
    (rowAt out.s.rows "m" 1 Reviewer).decision = default ∧
    (out.s.linked.getD 0 default).decision = default := by
  decide +kernel

/--
info: 'ProgressLine.Workflow.ReviewHandler.RejoinReset.reviewer_rejoin_clears_linked_round' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms reviewer_rejoin_clears_linked_round

/-- Every matching row is cleared, including duplicate keys; a row of another task is left intact. -/
theorem rejoin_clears_each_matching_row :
    let first : Row := { oldTestRow with commit := "first", version := 7, completed := 100 }
    let second : Row :=
      { oldTestRow with
        claim := "other-tester", record := "second", version := 8, verdict := VerdictFail, completed := 101 }
    let st : Stepping := { s := { beforeTest with rows := [first, second, otherRow] }, effects := [], «at» := 200 }
    let out := engineRejoinAttester st 1
    (out.s.rows.getD 0 default).version = 0 ∧ (out.s.rows.getD 0 default).commit = "" ∧
    (out.s.rows.getD 0 default).completed = 100 ∧
    (out.s.rows.getD 1 default).version = 0 ∧ (out.s.rows.getD 1 default).record = "" ∧
    (out.s.rows.getD 1 default).claim = "other-tester" ∧ (out.s.rows.getD 1 default).verdict = VerdictFail ∧
    (out.s.rows.getD 1 default).completed = 101 ∧ out.s.rows.getD 2 default = otherRow := by
  decide +kernel

/--
info: 'ProgressLine.Workflow.ReviewHandler.RejoinReset.rejoin_clears_each_matching_row' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms rejoin_clears_each_matching_row

end RejoinReset

/-- `a`'s next pass, at `a2`, as its implementer's completion and the read of its own head write it: `a` passed at
`a2`, its join and its read at `a2`. -/
def inputPassesAgain (s : State) : State :=
  let a : Task :=
    { s.tasks.getD 0 default with
      «at» := 1, state := TaskPassed, wait := "", passedHead := "a2", joinedHead := "a2",
      joinedInputs := [{ key := "head:a", head := "a2" }], pullHead := "a2" }
  { s with tasks := s.tasks.set 0 a }

/-- The close of the fact that passes `a` again. -/
def afterPass : State := (step (inputPassesAgain afterReview) (NewSettle 300)).1

/-- **The rule on the route.** Once `a` passed again, `m`'s join is ready and its work still does not stand: the close
rejoins it, so its review runs again: running at its review, waiting for its join, its join attempt raised. -/
theorem route_rejoins :
    (afterPass.tasks.getD 1 default).state = TaskRunning ∧ (afterPass.tasks.getD 1 default).wait = WaitJoin ∧
    (afterPass.tasks.getD 1 default).«at» = 1 ∧ (afterPass.tasks.getD 1 default).joinAttempt = 2 ∧
    ((step (inputPassesAgain afterReview) (NewSettle 300)).2.any
      (fun f => f.kind == EffectJoin && f.join.task == "m")) = true := by
  decide +kernel

/-! ## The sheet's state (`WorkNotStanding`, `progress-open-exclusions.md`) -/

/-- ProgressProof's `doneImpl` (`ProgressCloseCx.lean`, `infra-6532/progress` 248b4b43): `a` implements, done at `h1`. -/
def doneImpl : Task :=
  { (default : Task) with
    id := "a", line := [{ (default : LineStep) with
                          phase := Implementing, role := Implementer, claim := "i", implements := true }],
    «at» := 1, state := TaskDone, passedHead := "h1", joinedHead := "h1" }

/-- ProgressProof's `unstoodWait`: `w` implements nothing, needs `a`, and waits for its attestation at its test, whose row
is not written. -/
def unstoodWait : Task :=
  { (default : Task) with
    id := "w", line := [{ (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }],
    «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"] }

/-- ProgressProof's `workUnstood`. -/
def workUnstood : State :=
  { (default : State) with attests := true, tasks := [doneImpl, unstoodWait], runningAgentsKnown := true }

/-- **The sheet's state now moves.** Its close rejoins `w`: running at its test, waiting for its join, the join asked;
the move ProgressProof's `NextMove` names `join` (M5). -/
theorem sheet_state_moves :
    ¬ WorkStandsDoc workUnstood unstoodWait ∧
    ((step workUnstood (NewSettle 300)).1.tasks.getD 1 default).wait = WaitJoin ∧
    ((step workUnstood (NewSettle 300)).1.tasks.getD 1 default).state = TaskRunning ∧
    ((step workUnstood (NewSettle 300)).2.any (fun f => f.kind == EffectJoin && f.join.task == "w")) = true := by
  decide +kernel

/-- info: 'ProgressLine.Workflow.ReviewHandler.route_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_rejoins
/-- info: 'ProgressLine.Workflow.ReviewHandler.sheet_state_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sheet_state_moves

end ReviewHandler

end Workflow

end ProgressLine
