import Cores.Workflow.GateRules

/-!
# The engine's review handler, as a write the runner applies (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 08:34Z, item (9), on the progress guarantee's exclusion `WorkNotStanding`: "no contract
left at the end: model the review handler as an engine write now, on the #10082 line, and change the rule". Only the
core's settle rule is a rule change (`Step.lean`, `WorkUnstoodRules.lean`); this module says what the engine does.

A GitHub review of a pull request reaches the engine, not the core: `Engine.review` (`workflow/engine.go:430`,
`workflow/review.go:1049-1196` at daemon-cutover **1f57adef**; every `file:line` below is that commit, under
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
5. The settle (`settleReview`, `:1737-1809`): a rejection, where the tree does not linger, fails the attested input of a
   task that implements nothing on an attesting plan (`rejectedAttestation`, `workflow/attestation.go:420-466`) and
   returns the work (`transition`, `workflow/engine_transition.go:47-186`); an approval attests (`approveAttestation`,
   `attestation.go:165-211`) and moves on; a round stuck on the merge state writes its told marks and tells
   (`tellStuckMergeState`, `:1830-1861`, `markStuckTold` `:1867-1877`); a round stuck undecided clears a deferral of
   another head (`clearDeferredReview`, `workflow/deferred_review.go:80-88`, `:1784-1793`), and tells unless it is stuck as
   before or the tree lingers (`:1800-1806`, `tellStuckReview` `deferred_review.go:117-133`).

What the copy's state cannot hold is carried by the fact (`ReviewFact`), each field the value of the engine's own
reading: the author and submission (`byReviewApp`, `byReviewer`, `reviewersAnswer`, `reviewHead`, `RefusesRound`), the
submission time against the run's entry (`earlierRound`'s time and entry cases), the review's order against the pull
request's `ReviewSeen` (`reviewFresh`), a linked pull request's draft flag (`mergesInRound`, `:1494-1497`), and the
entry the review was submitted at (`reviewedCommitStays`, `:1262-1272`). `ReviewSeen` itself is no field of the copy's;
its write marks the issue moved (`putPullRequest`, `workflow/pullrequest.go:139`, `pullRequestNews` `:312-325`), as
each move of a task does (`arrive`, `engine_transition.go:459`): both set `movedAt`. A decision or refusal written on a
linked pull request is no news (`classify/run.go:37-42` reads no decision) and marks nothing.

Joins: at 1f57adef plan validation refuses every join (`plan/validate_steps.go:138-142`), so the join cases of
`reviewRoundStands` (`joinsReview`, `scope.go:123-125`), of `reviewerRunsAt` (`scope.go:93-100`) and of the settle
(`review.go:1743-1751`, `:1763-1765`, `:1772-1774`) are unreachable and the copy's lines hold none.

The transition's moves are the copy's `returnWork` and `moveOn`, the core's copies of the engine's (`returnAttested`,
`attestation.go:224-353`; the pass's head, `engine_transition.go:136-163`; the merge's gate, `:164-172`), as ProgressProof's
`engineMove` reads them; the engine's tells to the architect and the reviewer are returned as effects, as the copy's
moves return theirs.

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

/-- `TaskScope.reviewRoundStands` (`scope.go:158-161`), no join at 1f57adef. -/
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

/-- The engine's `rejectedAttestation` (`attestation.go:420-466`): no attested input, ready; the inputs this entry and
join attempt failed, ready where each failed at the decision's head and the input's passed head; else, one input and a
decision, a fail of it written where the decision's head is constructed from its passed head. No main check, unlike the
core's copy (`Review.lean`). A clarification it sends (`clarifyAttestationFailure`, `:649-667`) is a prompt and a
processed mark of a kind the core does not load (`corerun/workflowcore/load.go:390-393`). -/
def engineRejectedAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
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
    return (true, st)
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- The engine's `approveAttestation` (`attestation.go:165-211`): no attested input, ready; a lingering tree, not
(`:174-176`); else the copy's `approveAttestation`, which reads the rest as the engine does (`:177-210`). -/
def engineApproveAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping :=
  if (attestedInputs st.s t t.«at»).length == 0 then (true, st)
  else if st.s.lingers then (false, st)
  else approveAttestation st t row

/-- A move of the engine's marks the issue moved (`arrive`, `engine_transition.go:459`): `movedAt` is the fact's time
where a task's place or state changed. -/
def markMoved (before : State) (st : Stepping) : Stepping :=
  if before.tasks.map (fun t => (t.«at», t.state)) != st.s.tasks.map (fun t => (t.«at», t.state)) then
    { st with s.movedAt := st.«at» }
  else st

/-- `seeReview` (`review.go:1305-1311`): a review with an id that is fresh is consumed, its order written as the pull
request's `ReviewSeen`, no field of the copy's, by a write that is news and marks the issue moved
(`pullrequest.go:139`, `:312-325`). -/
def seeReview (st : Stepping) (v : ReviewFact) : Stepping :=
  if v.hasId && v.fresh then { st with s.movedAt := st.«at» } else st

/-- `recordReview` (`review_round.go:367-386`): an issue whose key names no claim keeps the head as the row's reviewed
commit; any other also files it in the row's history under the run's claim at the run's entry (`RecordReview`,
`record/phase_rows.go`; `reviewRunRow`, `review_round.go:93-98`). -/
def recordReview (s : State) (row : Row) (run : Run) (head : String) : Row :=
  if !isIssueKey s.issue then { row with reviewedHead := head }
  else { row with reviews := putReviewRead row.reviews { claim := run.claim, head, entry := run.entry },
                  reviewedHead := head }

/-- `tellStuckMergeState` (`review.go:1830-1861`): told already, or a lingering tree, nothing; else the reviewer's role
message, the told mark on the decision the round is stuck on (`markStuckTold`, `:1867-1877`), and the notice, whose
summary `said` is the fact that wrote it. -/
def engineTellStuckMergeState (st : Stepping) (t : Task) (row : Row) (r : Round) (said : String) : Stepping := Id.run do
  let mut st := st
  let mut d := row.decision
  if r.other > 0 then
    d := (st.s.linked.getD (r.other - 1) default).decision
  let mut finding : StuckTold := { state := r.state, hold := "" }
  if r.hold != "" then
    finding := { state := "", hold := r.hold }
  let findings := toldFindings d r.head
  if findings.contains finding || st.s.lingers then
    return st
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := reviewer, role := Reviewer, body := stuckRoleMessageWords r.reason } }).2
  d := { d with toldHead := r.head, toldState := r.state, told := findings ++ [finding] }
  if r.other > 0 then
    let linked := st.s.linked
    st := { st with s.linked := linked.set (r.other - 1) { linked.getD (r.other - 1) default with decision := d } }
  else
    st := { st with s.rows := putRow st.s.rows { row with decision := d } }
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := said, why := r.reason } }).2
  return st

/-- `settleReview`'s round stuck other than on the merge state (`review.go:1780-1806`): undecided and not the
reviewer's answer, a deferral of this head waits, one of another head is cleared (`clearDeferredReview`), and a reviewed
head in conflict owed a merge forward waits; a round stuck as before, or a lingering tree, tells nothing; else the
architect hears (`tellStuckReview`, `deferred_review.go:117-133`). -/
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
  if r.stuckAs before || st.s.lingers then
    return st
  let mut topic := ""
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    topic := roleTopicPrefix ++ reviewer
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := said, why := r.reason,
      topic } }).2
  return st

/-- `settleReview` (`review.go:1737-1809`), no join at 1f57adef. -/
def engineSettleReview (st : Stepping) (ti : Nat) (row : Row) (before : Round) (said : String) (answered : Bool) :
    Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let r := engineReviewRound st.s t row st.«at»
  let carried : Handoff := { word := "", version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  if r.outcome == .roundRejected then
    if st.s.lingers then
      return st
    let mut st := st
    if st.s.attests && !implements t then
      let (ready, st') := engineRejectedAttestation st t row
      if !ready then
        return st'
      st := st'
    return markMoved st.s (returnWork st ti 0 carried r.body default default)
  else if r.outcome == .roundApproved then
    let (ready, st) := engineApproveAttestation st t row
    if !ready then
      return st
    return markMoved st.s (moveOn st ti carried default default)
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
    st := engineSettleReview st ti row before said v.answered
    return (st.s, st.effects)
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
  st := engineSettleReview st ti row before said v.answered
  return (st.s, st.effects)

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

/-- info: 'Workflow.ReviewHandler.handler_leaves_unstood' depends on axioms: [propext, Classical.choice, Quot.sound] -/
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

/-- The table:

1. the guard reads holds: a review of `m` held at its review writes the decision, and the round, not open, moves
   nothing (`review.go:1172-1192`, `:1739`);
2. a review of a linked pull request writes that pull request's decision and not the reviewer's row (`decideEach`,
   `:1176-1193`), and the rejection it gives returns nothing where the row holds no decision (`rejectedAttestation`,
   `attestation.go:449-455`);
3. a person's review writes the decision but records no reviewed commit (`:1181`);
4. a review older than the newest consumed, or of a round that is over, changes nothing (`:1097-1110`); a refusal that
   lasts is kept on the reviewer's row and nothing moves (`:1112-1156`);
5. on a plan that does not attest, the rejection writes no fail (`:1757`); on one that does, it fails the input of an
   attester whose own pull request merged to main too: the engine's `rejectedAttestation` reads no main
   (`attestation.go:420-466`), unlike the core's copy;
6. a comment on a round stuck undecided clears the deferral of another head (`:1784-1793`), the round stuck as before
   telling nothing (`:1800-1802`);
7. on a passed task, which stands in done (`record/plan.go:767-769`), no round stands or is open: the reviewer's request
   for changes is consumed (`seeReview`, the issue marked moved) and writes nothing else (`:1159`, `:1172-1174`); a
   refusal that lasts is kept on the reviewer's row (`:1140-1146`) and the round, not open, moves nothing (`:1156`,
   `:1739`). -/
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
    (rowAt (reviewHandler deferredReviewing 200 comment).1.rows "m" 1 Reviewer).decision = default ∧
    reviewHandler passedReviewing 200 changesRequested = ({ passedReviewing with movedAt := 200 }, []) ∧
    reviewHandler passedReviewing 200 refusedReview = ({ passedReviewing with rows := [refusedRow] }, []) := by
  decide +kernel

/-- info: 'Workflow.ReviewHandler.handler_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handler_cases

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

/-- info: 'Workflow.ReviewHandler.route_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_rejoins
/-- info: 'Workflow.ReviewHandler.sheet_state_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sheet_state_moves

end ReviewHandler

end Workflow
