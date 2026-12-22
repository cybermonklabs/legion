import Cores.Workflow.Attest
import Cores.Workflow.Held

/-!
# `Workflow` review round: `internal/core/workflow/review.go` and `words_review.go`

`settleRound` moves tasks (it calls `returnWork` and `moveOn`), so its copy is in `Step.lean`. Go's
`int` enumerations are inductive types whose first constructor is Go's zero value.
-/

namespace Workflow

def MergeStateClean : String := "clean"
def MergeStateUnstable : String := "unstable"
def MergeStateHasHooks : String := "has_hooks"
def MergeStateBlocked : String := "blocked"
def MergeStateUnknown : String := "unknown"
def MergeabilityUnknown : String := "UNKNOWN"
def MergeabilityMergeable : String := "MERGEABLE"
/-- GitHub's answer that the head conflicts with its base: the record's `MergeabilityConflicting`
(`internal/record/record_pull_request.go:477`). A read of the merge state carries it in the pull request's
`mergeability`: the engine writes the read's `Mergeable` there (`workflow/review.go:371`), and the core's carrier reads
it from the record (`corerun/workflowcore/load.go:704`). -/
def MergeabilityConflicting : String := "CONFLICTING"
def HeadChecksRunning : String := "running"

def noCommit : String := "0000000000000000000000000000000000000000"

def nullMergeableFloor : Int64 := 90 * 1000
def nullMergeableTellAfter : Int64 := 30 * 60 * 1000

inductive RoundOutcome
  | roundOpen
  | roundApproved
  | roundRejected
  | roundStuck
  deriving DecidableEq, Repr, Inhabited

/-- Go's `stuckCause`; `stuckNone` is its zero value, which Go names no constant. -/
inductive StuckCause
  | stuckNone
  | stuckUndecided
  | stuckApprovedOtherCode
  | stuckMergeState
  deriving DecidableEq, Repr, Inhabited

/-- Go's `round`. -/
structure Round where
  outcome : RoundOutcome
  cause : StuckCause
  head : String
  state : String
  hold : String
  reason : String
  body : String
  other : Nat
  deriving DecidableEq, Repr, Inhabited

def Round.stuckAs (r o : Round) : Bool :=
  r.outcome == .roundStuck && o.outcome == .roundStuck && r.cause == o.cause && r.head == o.head

/-- Go's `mergeOutcome`; `mergeNone` is its zero value, which Go names no constant. -/
inductive MergeOutcome
  | mergeNone
  | mergeEndsRound
  | mergeWaitsQuietly
  | mergeWaitsTold
  | mergeWaitsToldNullMergeable
  | mergeWaitsToldReviewRequested
  deriving DecidableEq, Repr, Inhabited

def MergeOutcome.told (o : MergeOutcome) : Bool :=
  o == .mergeWaitsTold || o == .mergeWaitsToldNullMergeable || o == .mergeWaitsToldReviewRequested

def MergeOutcome.hold (o : MergeOutcome) : String :=
  if o == .mergeWaitsToldNullMergeable then "mergeable-null"
  else if o == .mergeWaitsToldReviewRequested then "review-requested"
  else ""

/-! ## The words -/

def byCompletion : String := "the reviewer's completion"

def prName (repo : String) (number : Int64) : String :=
  s!"{repo}#{number}"

def stuckMergeStateWords (pr : PullRequest) (outcome : MergeOutcome) : String := Id.run do
  let mut held := ""
  if outcome == .mergeWaitsToldNullMergeable then
    held := s!" GitHub has answered `mergeable` null for it on {pr.nullMergeableReads} read(s) in a row since {rfc3339Milli pr.nullMergeableSince}, and has not computed whether it merges cleanly into its base; the daemon reads it again."
  else if outcome == .mergeWaitsToldReviewRequested then
    held := s!" GitHub holds {pr.reviewRequests} review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet."
  return s!"the reviewer approved head {pr.head} on pull request {prName pr.repo pr.number}, and GitHub reports that head {pr.mergeState} rather than one it would merge.{held} {pr.checks}. The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"

/-- What a stuck round's words say of the review App's reviews under `PullRequest.commentReviews`, where the reviewer's
verdict at its completion decides its round (Go `commentReviewsDecideNothing`, `core/workflow/words_review.go:64` at
CoreDeletions-2's 20f9ea3c). -/
def commentReviewsDecideNothing : String :=
  "under review_on_github comment no review of the review App decides a round"

/-- What ends a round stuck on another head's approval under `PullRequest.commentReviews`, where the reviewer decides by
the verdict of its completion and not on GitHub (Go `verdictEnds`, `words_review.go:69-71` at 20f9ea3c). -/
def verdictEnds (head : String) : String :=
  s!"only the reviewer's verdict at its completion at {head} or a REQUEST_CHANGES ends the round"

/-- Go `personApprovalUnreadWords` (`words_review.go:73-83` at 20f9ea3c): under `commentReviews` the reviewer's verdict
ends the round (`verdictEnds`). -/
def personApprovalUnreadWords (completedAt approved : String) (pr : PullRequest) : String := Id.run do
  let mut completedAt := completedAt
  if completedAt == "" then
    completedAt := "no head"
  let ends := if pr.commentReviews then verdictEnds pr.head
    else s!"only the reviewer's own APPROVE of {pr.head} or a REQUEST_CHANGES ends the round"
  return s!"a person approved head {approved} on pull request {prName pr.repo pr.number}, and the reviewer completed its round at {completedAt}, so it has not read the approved code: {ends}"

/-- Go `undecidedWords` (`words_review.go:85-96` at 20f9ea3c): under `commentReviews` no review of the review App
decides, so the words name the reviewer's verdict at its completion and a writer's review. -/
def undecidedWords (d : ReviewDecision) (pr : PullRequest) : String := Id.run do
  let mut words :=
    s!"the reviewer completed its round on pull request {prName pr.repo pr.number} with no review that decides it: only an APPROVE of head {pr.head} or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing"
  if pr.commentReviews then
    words := s!"the reviewer completed its round on pull request {prName pr.repo pr.number} with no verdict that decides it: {commentReviewsDecideNothing}, so only the reviewer's verdict approve or changes at its completion at head {pr.head}, or an APPROVE of that head or a REQUEST_CHANGES from an account with write access to the repository, ends the round"
  if d.refused != "" then
    words := words ++ "; a review that would otherwise have decided this round was set aside - " ++ d.refused
  return words

/-- Go `setAsideWords` (`words_review.go:98-105` at 20f9ea3c): under `commentReviews` the reviewer's verdict ends the
round (`verdictEnds`). -/
def setAsideWords (approved : String) (pr : PullRequest) : String :=
  let ends := if pr.commentReviews then verdictEnds pr.head
    else s!"only an APPROVE of {pr.head} or a REQUEST_CHANGES ends the round"
  s!"the reviewer approved {approved} on pull request {prName pr.repo pr.number}, which does not approve head {pr.head}: a push since may have changed code, so {ends}"

def stuckRoleMessageWords (reason : String) : String :=
  "The round you approved is stuck: " ++ reason ++ "."

/-! ## S3's words: what caused a notice, and what the merger and the reviewer are told -/

/-- The summary of a round's notice: the fact that caused it (INFRA-3570 spec v109, R27; the engine's `by`). A
pull-request event's own cause is its summary, but for a read of GitHub's merge state, a failed read of it, a change of
the draft flag alone and a push to the branch, whose words are the engine's (`summaryOf`; `byMergeState`,
`internal/workflow/review.go:1337` at 0d2156a2; the others Go `core/workflow/words_review.go:15-22` at CoreDeletions-2's
1d26d7c0); the first two are the round's own. -/
def byAnswer : String := "the reviewer's review"
def byOtherReview : String := "a review that is not the reviewer's answer"
def byMergeState : String := "GitHub's merge state for the head"
def byMergeStateUnread : String := "a read of GitHub's merge state for the head that failed"
def byDraft : String := "GitHub's draft flag of the pull request"
def byPush : String := "a push"

/-- R13 (v117) and A8: the merger may merge the head, which the approval reads yes at. -/
def mergeMayWords (pr : PullRequest) (head : String) : String :=
  s!"The approval of pull request {prName pr.repo pr.number} reads yes at head {head}: merge that head only."

/-- A8: the merger holds while the approval reads no, or a stale step runs again. -/
def mergeHoldWords (pr : PullRequest) (why : String) : String :=
  s!"Do not merge pull request {prName pr.repo pr.number} now: {why}."

/-! ## The round -/

def codeOnItsWay (pr : PullRequest) : Bool :=
  pr.pushes.any fun p => p.sha != noCommit && (p.before == "" || p.before == pr.head)

/-- An approval of `reviewed` stands for the round, and no push is on its way: the review approves the pull request's
head (doc.go lines 717-718), or on the task's own pull request (`own`) R13's approval reads yes (spec v117), so a merge
of main since the review keeps the round's approval (R27: "A forward merge of main (R13) is no change of the task's
work"). It reads no commit an approval approved. -/
def approvalStands (pr : PullRequest) (own : Bool) (reviewed : String) : Bool :=
  reviewed != "" && (reviewed == pr.head || own && pr.approval.yes) && !codeOnItsWay pr

/-- An approval of `reviewed` is set aside where it does not stand and no push is on its way (doc.go line 725). -/
def approvalSetAside (pr : PullRequest) (own : Bool) (reviewed : String) : Bool :=
  reviewed != "" && !approvalStands pr own reviewed && !codeOnItsWay pr

def conflictRound (pr : PullRequest) : Bool :=
  pr.conflictingHead != "" && pr.conflictingHead == pr.head

def nullOutlived (nulls : Int64) (since last «at» : Core.Time) : Bool :=
  if nulls < 1 || since == 0 then false
  else nulls >= 2 && last - since >= nullMergeableFloor || «at» - since >= nullMergeableTellAfter

def mergeOutcomeOf (pr : PullRequest) («at» : Core.Time) : MergeOutcome := Id.run do
  if pr.mergeState == MergeStateClean || pr.mergeState == MergeStateUnstable || pr.mergeState == MergeStateHasHooks then
    return .mergeEndsRound
  else if pr.mergeState == "" || pr.conflictRead != "" && pr.conflictRead == pr.head || pr.checks == "" then
    return .mergeWaitsQuietly
  else if pr.mergeState != MergeStateBlocked && pr.mergeState != MergeStateUnknown then
    return .mergeWaitsTold
  let mut requests := pr.reviewRequests
  let mut read := pr.reviewRequestsRead
  let mut checks := pr.headChecks
  let mut nulls := pr.nullMergeableReads
  let mut since := pr.nullMergeableSince
  if pr.evidenceReadAt != pr.stateReadAt then
    requests := 0
    read := false
    checks := ""
    nulls := 0
    since := 0
  if checks == HeadChecksRunning then
    return .mergeWaitsQuietly
  else if pr.mergeability == MergeabilityUnknown && nullOutlived nulls since pr.stateReadAt «at» then
    return .mergeWaitsToldNullMergeable
  else if pr.mergeState == MergeStateUnknown || pr.mergeability != MergeabilityMergeable || checks == "" || !read then
    return .mergeWaitsQuietly
  else if requests > 0 then
    return .mergeWaitsToldReviewRequested
  return .mergeEndsRound

def roundWaitsOnMergeState (d : ReviewDecision) (pr : PullRequest) (own : Bool) : Bool :=
  pr.state == PullRequestOpen && d.state == DecisionApproved && approvalStands pr own d.head &&
    mergeOutcomeOf pr pr.stateReadAt != .mergeEndsRound && !conflictRound pr

def worksLinks (t : Task) : Bool :=
  t.id == "" || t.line.any fun step => step.phase == Merging

def pullRound («at» : Core.Time) (row : Row) (d : ReviewDecision) (pr : Option PullRequest) (own : Bool) : Round := Id.run do
  let completed := row.commit != "" || row.record != ""
  if d.state == DecisionChangesRequested then
    return { (default : Round) with outcome := .roundRejected, body := d.body }
  let some pr := pr | return default
  if d.state == DecisionApproved && approvalStands pr own d.head then
    if d.person then
      if !completed then
        return default
      if own && row.commit != d.head then
        return { (default : Round) with outcome := .roundStuck, cause := .stuckApprovedOtherCode, head := pr.head,
                                        reason := personApprovalUnreadWords row.commit d.head pr }
    if pr.state == PullRequestClosed then
      return default
    else if pr.state == PullRequestMerged then
      return { (default : Round) with outcome := .roundApproved }
    if !roundWaitsOnMergeState d pr own then
      return { (default : Round) with outcome := .roundApproved }
    let outcome := mergeOutcomeOf pr «at»
    if !outcome.told then
      return default
    return { (default : Round) with outcome := .roundStuck, cause := .stuckMergeState, head := pr.head,
                                    state := pr.mergeState, hold := outcome.hold, reason := stuckMergeStateWords pr outcome }
  else if !completed then
    return default
  else if d.state == "" then
    return { (default : Round) with outcome := .roundStuck, cause := .stuckUndecided, head := pr.head,
                                    reason := undecidedWords d pr }
  else if approvalSetAside pr own d.head then
    return { (default : Round) with outcome := .roundStuck, cause := .stuckApprovedOtherCode, head := pr.head,
                                    reason := setAsideWords d.head pr }
  return default

/-- `workflow.mergesInRound`, the engine's rule (`workflow/review.go`, `mergesInRound`): a linked draft merges in no
round, and the task's own pull request merges in its round, draft or not (LEGION, 2026-12-17 23:05Z). -/
def mergesInRound (pr : PullRequest) (own : Bool) : Bool := !pr.draft || own

/-- S3 (LEGION, 2026-12-17 23:31Z, point 2): the review step of `t` runs again in place at its merge: `t` stands at its
merge and the first of its stale places is its review step's. -/
def reviewRerun (t : Task) : Bool :=
  standing t == Merging && t.reruns.head? == some (rolePlace t Reviewer)

/-- A serial review stands at its step or at that step's rerun. A joined lead does not stand alone. -/
def roundStands (t : Task) : Bool :=
  let rerun := reviewRerun t
  let place := if rerun then t.reruns.headD 0 else t.«at»
  let (next, found) := stepAt t (place + 1)
  (rerun || standing t == Reviewing) && (!found || !next.together)

/-- The task `t` is held from its round's place: `TaskHeld` where, running there, its round would stand
(`roundStands`). The engine counts a hold from reviewing as standing there (`TaskScope.reviewRoundStands` reads
`standsAt`, `workflow/scope.go:158-161` at 3e5132c7), so a review given during the hold decides the held round: the
review event returns early only where the round does not stand so (`workflow/review.go:1170-1181` at 3e5132c7), and
both a person's decision and Legion's own are recorded (`reviewer.Decision = &decision`). The release keeps the same
run: the operator's retry (`workflow/engine_retry.go` on `origin/infra-3570/s3-review-round` at 4083fac6) runs the
held task again at its place (`releaseTask`) and hands the core the retry (`roundChanged(…, byRetry)`, lines 502-503),
whose round settles on the decision the reviewer's row kept. -/
def roundHeld (t : Task) : Bool :=
  t.state == TaskHeld && roundStands { t with state := TaskRunning }

def reviewRound (s : State) (t : Task) (row : Row) («at» : Core.Time) : Round := Id.run do
  if !roundStands t then
    return default
  let mut own : Option PullRequest := none
  if s.pullRequest.state != "" then
    own := some s.pullRequest
  let mut r := pullRound «at» row row.decision own true
  if r.outcome == .roundRejected || !worksLinks t then
    return r
  let mut i := 0
  for other in s.linked do
    if other.state != PullRequestOpen || !mergesInRound other false then
      i := i + 1
      continue
    let o := { pullRound «at» row other.decision (some other) false with other := i + 1 }
    if o.outcome == .roundRejected then
      return o
    else if o.outcome == .roundStuck && r.outcome != .roundStuck || o.outcome == .roundOpen && r.outcome == .roundApproved then
      r := o
    i := i + 1
  return r

def openMergeForHead (pr : PullRequest) : Bool :=
  let mf := pr.mergeForward
  pr.state == PullRequestOpen && mf.head != "" && mf.head == pr.head && mf.landed == "" && !mf.withdrawn

def reviewedConflictingHead (row : Row) (pr : PullRequest) : Bool :=
  pr.state == PullRequestOpen && conflictRound pr && row.record != "" && row.commit == pr.head && row.decision.state == ""

def reviewerClaimAt (s : State) (t : Task) (place : Int64) : String :=
  let (run, ran) := entryRun s.runs t.id place Reviewer
  if ran then run.claim else (stepAt t place).1.claim

def reviewerClaim (s : State) (t : Task) : String :=
  reviewerClaimAt s t (rolePlace t Reviewer)

def isLegionRole (role : String) : Bool :=
  role == Architect || role == Planner || role == Implementer || role == Tester || role == Reviewer || role == Merger

def keepsOneCommit (s : State) (role : String) : Bool :=
  !isLegionRole role && !s.planRoles.contains role

def decisionHeld (d : ReviewDecision) : Bool :=
  d.state != "" || d.head != "" || d.body != "" || d.person || d.refused != "" || d.deferred != default ||
    d.toldHead != "" || d.toldState != "" || d.told.length != 0

/-- Go's `cutLast` for a one-character separator, on characters. -/
def cutLast (s : String) (sep : Char) : String × String × Bool :=
  match splitOnce sep s.toList.reverse with
  | none => (s, "", false)
  | some (afterRev, beforeRev) => (String.ofList beforeRev.reverse, String.ofList afterRev.reverse, true)

def isIssueKey (key : String) : Bool := Id.run do
  let (project, number, ok) := cutLast key '-'
  let first := project.toList.headD ' '
  if !ok || project == "" || number == "" || first < 'A' || first > 'Z' then
    return false
  for c in project.toList do
    if (c < 'A' || c > 'Z') && (c < '0' || c > '9') then
      return false
  for c in number.toList do
    if c < '0' || c > '9' then
      return false
  return true

def reviewHistory (s : State) (t : Task) (row : Row) (role : String) : List ReviewRead := Id.run do
  if row.reviews.length != 0 || row.reviewedHead == "" || keepsOneCommit s role || isLegionRole row.role ||
      !isStepPlace t row.place then
    return row.reviews
  let mut proven : Run := default
  let mut found := false
  for run in s.runs do
    if run.task == row.task && run.place == row.place && run.role == row.role && run.given && run.entry > 0 &&
        run.reviewed == row.reviewedHead && (!found || run.entry > proven.entry) then
      proven := run
      found := true
  if !found then
    return []
  return [{ claim := proven.claim, head := row.reviewedHead, entry := proven.entry }]

/-- The newest of `reads` the claim `claim` read at a head, over `own`: Go's `newest` closure in
`enteredRow`. -/
def newestRead (claim : String) (own : ReviewRead) (reads : List ReviewRead) : ReviewRead := Id.run do
  let mut own := own
  for read in reads do
    if read.claim == claim && read.head != "" && (read.entry > own.entry || own.head == "") then
      own := read
  return own

def enteredRow (s : State) (t : Task) (step : LineStep) : Row × Bool := Id.run do
  let (found, kept) := rowOf s.rows t.id t.«at» step.role
  let mut row : Row := default
  if kept then
    row := { (default : Row) with task := found.task, place := found.place, role := found.role, claim := found.claim,
                                  reviewedHead := found.reviewedHead, reviews := found.reviews }
  else
    row := { (default : Row) with task := t.id, place := t.«at», role := step.role }
  if !isIssueKey s.issue || keepsOneCommit s step.role then
    return (row, kept)
  row := { row with reviews := reviewHistory s t row step.role }
  if step.claim == "" || t.id == "" then
    return (row, kept || row.reviews.length != 0)
  let mut own : ReviewRead := default
  for other in s.rows do
    if other.task == t.id && other.role == step.role && other.place != t.«at» then
      own := newestRead step.claim own (reviewHistory s t other step.role)
  own := newestRead step.claim own row.reviews
  if own.head != "" && !row.reviews.contains own then
    row := { row with reviews := put row.reviews own fun x y => compare x.claim y.claim }
  if own.head != "" || row.reviews.length != 0 then
    row := { row with reviewedHead := own.head }
  return (row, kept || row.reviewedHead != "" || row.reviews.length != 0)

/-- Go's `unreported`: `row`, a reviewer's row, holds only the completion a rejoin kept (`rejoinedRow`): a completion and
no report (no Commit and no Record), and no reviewer's own approval to decide its round. A person's approval on it waits
for a report on the current join (LEGION's ruling (A), 2026-12-19 12:50:38Z: "its reviewer row holding only the
completion the rejoin kept"). Another role's row is never unreported: its completion stands as it did. -/
def unreported (row : Row) : Bool :=
  row.role == Reviewer && row.completed != 0 && row.commit == "" && row.record == "" &&
    !(row.decision.state == DecisionApproved && !row.decision.person)

/-- Go's `rejoinedRow`: `row`, the row of the step a rejoin enters (`rejoinAttester`), as the rejoin leaves it: as an
entry leaves it (`enteredRow`), its completion and decision cleared and its claim and review history kept, but for the
completion's time and verdict, the report's two fields the settle's rejoin of a waiting task reads
(`settleAttestations`). The kept report so serves only as that rejoin's trigger: no round reads it as a report on the
new join, and no decision from before the rejoin stays to decide that round (LEGION 2026-12-19 11:30:16Z). One decision
stays: a person's approval on an `unreported` row, which waited for a report on the join this rejoin replaces; it stays
held for the report of the new join (LEGION's ruling (A), 2026-12-19 12:50:38Z). -/
def rejoinedRow (row : Row) : Row :=
  { (default : Row) with task := row.task, place := row.place, role := row.role, claim := row.claim,
                         verdict := row.verdict, completed := row.completed, reviewedHead := row.reviewedHead,
                         reviews := row.reviews,
                         decision := if unreported row && row.decision.state == DecisionApproved then row.decision
                                     else default }

def withoutLinkedDecisions (linked : List PullRequest) : List PullRequest :=
  if !linked.any (fun pr => decisionHeld pr.decision) then linked
  else linked.map fun pr => { pr with decision := default }

/-- Go's `clearRejoinedRound`: the round of `step`, at `place` of `t`'s line, as the rejoin of `t` that enters it leaves
it (`rejoinAttester`): each row of the step's role there is the `rejoinedRow`, and at a reviewer's step no linked pull
request holds a decision, as at a reviewer's start (`withoutLinkedDecisions`). It writes nothing else. -/
def clearRejoinedRound (st : Stepping) (t : Task) (place : Int64) (step : LineStep) : Stepping := Id.run do
  let mut st := { st with s.rows := st.s.rows.map fun row =>
    if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row else row }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  return st

def deferredFor (row : Row) (pr : PullRequest) : Bool :=
  let waiting := row.decision.deferred
  pr.state == PullRequestOpen && waiting.repo == pr.repo && waiting.number == pr.number && waiting.head == pr.head &&
    waiting.record == row.record && waiting.version == row.version

/-- The row with no deferred technical read. A decision left with no review is no decision; since S3 it keeps its
told marks of the stuck causes (N2). -/
def withoutDeferred (row : Row) : Row := Id.run do
  let mut d := row.decision
  d := { d with deferred := default }
  if d.refused == "" && d.state == "" then
    d := { (default : ReviewDecision) with stuck := d.stuck }
  return { row with decision := d }

/-- The decision of a round member: the task's own review row or a linked pull request it reviews. -/
def roundDecision (t : Task) (row : Row) (pr : PullRequest) (own : Bool) : ReviewDecision × Bool :=
  if own then (row.decision, pr.state != "")
  else (pr.decision, worksLinks t && pr.state == PullRequestOpen && mergesInRound pr false)

/-- An open member's standing approval asks for a new read unless a confirmed conflict decides it. -/
def approvalReads (t : Task) (row : Row) (pr : PullRequest) (own : Bool) : Bool :=
  let (d, member) := roundDecision t row pr own
  member && pr.state == PullRequestOpen && d.state == DecisionApproved &&
    approvalStands pr own d.head && !conflictRound pr

/-- The round of `t` waits on GitHub (N1, LEGION 2026-12-17 23:05Z; INFRA-3570 spec v109, R27, "The wait on GitHub"): a
report at a conflicting head defers its notice to GitHub's merge state (the core's rule 17), or an approval of a pull
request of the round waits on its merge state. The round's pull requests are `reviewRound`'s: the task's own and each
open linked one that merges in it, a linked draft not (`mergesInRound`; the engine owes no read of GitHub's merge state
for a linked pull request outside the round, `mergeStateOwed`, `workflow/review.go:2097` at 3e5132c7). -/
def roundWaits (s : State) (t : Task) : Bool :=
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  roundStands t &&
    (s.pullRequest.state != "" && deferredFor row s.pullRequest ||
     s.pullRequest.state != "" && roundWaitsOnMergeState row.decision s.pullRequest true ||
     worksLinks t && s.linked.any fun pr =>
       pr.state == PullRequestOpen && mergesInRound pr false && roundWaitsOnMergeState pr.decision pr false)

def toldFindings (d : ReviewDecision) (head : String) : List StuckTold :=
  if d.toldHead != head then []
  else if d.told.length == 0 && d.toldState != "" then [{ state := d.toldState, hold := "" }]
  else d.told

/-- Remember a new merge-state finding without choosing how to tell it. -/
def markStuckMergeState (st : Stepping) (row : Row) (r : Round) : Stepping × Bool :=
  let d := if r.other > 0 then (st.s.linked.getD (r.other - 1) default).decision else row.decision
  let finding : StuckTold := if r.hold == "" then ⟨r.state, ""⟩ else ⟨"", r.hold⟩
  let findings := toldFindings d r.head
  if findings.contains finding then (st, false)
  else
    let d := { d with toldHead := r.head, toldState := r.state, told := findings ++ [finding] }
    if r.other > 0 then
      let linked := st.s.linked
      let pr := { linked.getD (r.other - 1) default with decision := d }
      ({ st with s.linked := linked.set (r.other - 1) pr }, true)
    else
      ({ st with s.rows := putRow st.s.rows { row with decision := d } }, true)

/-- Recording a merge-state finding writes only the selected review decision. -/
theorem markStuckMergeState_frame (st : Stepping) (row : Row) (r : Round) :
    { (markStuckMergeState st row r).1 with s.rows := st.s.rows, s.linked := st.s.linked } = st := by
  let finding : StuckTold := if r.hold == "" then ⟨r.state, ""⟩ else ⟨"", r.hold⟩
  by_cases other : r.other > 0
  · by_cases seen : (toldFindings (st.s.linked.getD (r.other - 1) default).decision r.head).contains finding = true
    all_goals
      dsimp only [finding] at seen
      simp only [markStuckMergeState, other, seen, ↓reduceIte] <;> rfl
  · by_cases seen : (toldFindings row.decision r.head).contains finding = true
    all_goals
      dsimp only [finding] at seen
      simp only [markStuckMergeState, other, seen, ↓reduceIte] <;> rfl

def tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping := Id.run do
  let (marked, fresh) := markStuckMergeState st row r
  if !fresh then return marked
  let mut st := marked
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := reviewer, role := Reviewer, body := stuckRoleMessageWords r.reason } }).2
  let notice : Notice := { (default : Notice) with
    to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := by_, why := r.reason }
  return (emit st { (default : Effect) with kind := EffectNotice, notice }).2

/-! ## What a round attests -/

def approveAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  let inputs := attestedInputs st.s t t.«at»
  if inputs.length == 0 then
    return (true, st)
  let head := row.decision.head
  if head == "" || t.wait != "" then
    return (false, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let mut approvals : List Attestation := []
  for id in inputs do
    let (input, _) := taskOf st.s.tasks id
    let (a, read) := evidenceOf st.s.evidence id t.id t.«at»
    let «of» := a.entry == entry.entry && a.attempt == t.joinAttempt
    if read && «of» && a.verdict == VerdictFail then
      return (false, st)
    let read := read && «of» && a.sourceHead == input.passedHead && a.readHead == head && a.verdict == VerdictRead
    let constructed := head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs id == input.passedHead
    if input.passedHead == "" || id != t.id && !stepsPassed input || !constructed && !read then
      return (false, st)
    approvals := approvals ++ [{ task := id, attester := t.id, position := t.«at», entry := entry.entry,
                                 attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                 verdict := VerdictPass, report := row.record }]
  let mut st := st
  for a in approvals do
    st := { st with s.evidence := putAttestation st.s.evidence a }
  return (true, st)

/-- The pull request a rejected round names and the head of the decision that rejected it: the linked pull request at
`other` (`Round.other`, from 1), at its own decision's head, else at its head; or, where `other` is 0, `t`'s own, at the
head of the reviewer row's decision. -/
def rejectedPull (s : State) (t : Task) (row : Row) (other : Nat) : String × String :=
  if other > 0 then
    let pr := s.linked.getD (other - 1) default
    (prName pr.repo pr.number, if pr.decision.head != "" then pr.decision.head else pr.head)
  else (s!"task {t.id}'s pull request", row.decision.head)

/-- Tells `t`'s reviewer once what `words` says of the rejected pull request and head (`rejectedPull`): the told record
of `kind` is keyed on the issue, its generation, `t`, the entry of `t`'s reviewer run, `t`'s join attempt, the pull
request and the head, and a second rejection with the same key tells nothing. The words go to the reviewer's claim,
where the issue's key is an issue key: as a prompt (`EffectTell`, main's engine's cap prompt) where `prompt`, else as a
role message, where `tellStuckMergeState`'s goes. -/
def tellReviewerOnce (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String) (prompt : Bool)
    (words : String → String → String) : Stepping := Id.run do
  let (pull, head) := rejectedPull st.s t row other
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let told : Told := { kind, key := s!"{st.s.issue}:{st.s.generation}:{t.id}:{entry.entry}:{t.joinAttempt}:{pull}:{head}" }
  if st.s.told.contains told then
    return st
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    if prompt then
      st := (emit st { (default : Effect) with
        kind := EffectTell
        tell := { claim := reviewer, role := Reviewer, task := t.id, why := words pull head } }).2
    else
      st := (emit st { (default : Effect) with
        kind := EffectRoleMessage
        message := { «to» := reviewer, role := Reviewer, body := words pull head } }).2
  return st

/-- The engine's words of the clarification it asked a reviewer for (`clarifyAttestationFailure` at 3e5132c7,
`workflow/attestation.go:663-665`): the review of `task` at `head` requested changes, the round reads `inputs`, which
print as Go's `%v` of a `[]string` does (`fmtStrings`, `[a b]`), and no input returned. -/
def clarificationWords (task head : String) (inputs : List String) : String :=
  s!"Your review of task {task} at head {head} requested changes. It reads implementation tasks {fmtStrings inputs}. " ++
    "Complete the review with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. " ++
    "No input returned because the failure identifies no tasks."

/-- The told record of the clarification of a rejection of `t`'s round (`attestation.go:658-659` at 3e5132c7): of kind
`ToldFailureClarification`, keyed on the issue, its generation, `t`, the entry of `t`'s reviewer run, `t`'s join attempt
and the head of the reviewer row's decision. -/
def clarificationTold (s : State) (t : Task) (row : Row) : Told :=
  let (entry, _) := entryRun s.runs t.id (rolePlace t Reviewer) Reviewer
  { kind := ToldFailureClarification,
    key := s!"{s.issue}:{s.generation}:{t.id}:{entry.entry}:{t.joinAttempt}:{row.decision.head}" }

/-- The engine's `clarifyAttestationFailure` (3e5132c7, `workflow/attestation.go:649-667`): asks `t`'s reviewer once to
complete the review naming every failed input of the round, which reads `inputs` (`clarificationWords`). Its told record
is `clarificationTold`, and a second rejection with the same key tells nothing. The prompt goes to the reviewer's
claim, as the engine's cap prompt did (`EffectTell`), where the issue's key is an issue key. -/
def tellClarification (st : Stepping) (t : Task) (row : Row) (inputs : List String) : Stepping := Id.run do
  let told := clarificationTold st.s t row
  if st.s.told.contains told then
    return st
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectTell
      tell := { claim := reviewer, role := Reviewer, task := t.id, why := clarificationWords t.id row.decision.head inputs } }).2
  return st

/-- Go's `rejectedAttestation`: whether the rejection of `t`'s round returns work. LEGION's decisions of 2026-12-17
22:48Z and 22:52Z (INFRA-3570):

- `t`'s own pull request merged to main: no step changes `t` except to close it, and its own pull request alone decides
  that its work is on main, so no rejection returns it, a linked pull request's included.
- A task that implements is failed by the rejection, and returns.
- A task that implements nothing fails its inputs, never itself: the inputs its evidence of this entry and join
  attempt failed at the decision's head, or the one input it attests. Where every one is on main the failure is main's
  (`onMainFailure`), and no fail is written.

It writes only evidence; what a rejection that returns nothing tells the reviewer is `rejectionTell`. -/
def rejectedAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  if onMain t then
    return (false, st)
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
    return (!onMainFailure st.s failed, st)
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  if onMainFailure st.s [input.id] then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- What a rejection of `t`'s round that returns nothing tells `t`'s reviewer, `other` the round's linked pull request
(`Round.other`, 0 for `t`'s own): the kind of its told record and the tasks it names. LEGION's decisions of 2026-12-17
22:48Z ((i)(b), (iii), (iv)) and 22:52Z: `t`'s own pull request merged to main, or every task the rejection fails is on
main by its own pull request, tells that the failure is main's, naming those tasks; a linked pull request's rejection
where `t`'s own row holds no decision tells that it names no task. The engine at 3e5132c7 (`rejectedAttestation`,
`workflow/attestation.go:449-455`): where the reviewer's row holds a decision, no input failed and the round reads other
than exactly one input, it asks the reviewer to name the failed inputs (`ToldFailureClarification`, naming the inputs the
round reads; no input failed there, since a decided rejection that failed some input told before). Anything else tells
nothing. -/
def rejectionTell (s : State) (t : Task) (row : Row) (other : Nat) : Option (String × List String) := Id.run do
  if onMain t then
    return some (ToldFailureOnMain, [t.id])
  if implements t then
    return none
  let inputs := attestedInputs s t t.«at»
  if inputs.length == 0 then
    return none
  let (entry, _) := entryRun s.runs t.id (rolePlace t Reviewer) Reviewer
  let decided := decisionHeld row.decision
  let failed := failedInputs s t t.«at» entry.entry
  if failed.length > 0 && decided then
    return if onMainFailure s failed then some (ToldFailureOnMain, failed) else none
  if !decided && other > 0 then
    return some (ToldLinkedUndecided, [])
  if decided && inputs.length != 1 then
    return some (ToldFailureClarification, inputs)
  if inputs.length == 1 && decided && onMainFailure s inputs then
    return some (ToldFailureOnMain, inputs)
  return none

/-- Go's `tellRejection`: a rejection of `t`'s round that returns nothing tells `t`'s reviewer once what
`rejectionTell` says; `by_` names the fact that settles the round (`settleRound`'s `by_`). At the reviewer's completion
(`byCompletion`) it tells as main's core does (2b8147d7 `core/workflow/review.go:518-552`): a role message of the
failure on main or of the undecided linked pull request, and no clarification. At any other fact (a review, or the
round's re-ask at a pull-request fact) it tells what main's engine told there, which S3 deletes (2b8147d7
`workflow/attestation.go:541-575` `rejectionReturnsWork` and `757-776` `clarifyAttestationFailure`): the failure on main
and the clarification as a prompt to the reviewer's claim (`EffectTell`, carried as a cap prompt; `tellClarification`,
`tellReviewerOnce`), and the undecided linked pull request as the core's role message, which main's engine never told
(Go `review.go:741-767` at ee7c1f79). -/
def tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) : Stepping :=
  match rejectionTell st.s t row other with
  | some (kind, failed) =>
    if kind == ToldFailureClarification then
      if by_ != byCompletion then tellClarification st t row failed else st
    else
      tellReviewerOnce st t row other kind (kind == ToldFailureOnMain && by_ != byCompletion) fun pull head =>
        if kind == ToldLinkedUndecided then linkedUndecidedWords pull head t.id else failureOnMainWords pull head t.id failed
  | none => st

/-- The words of a review round of `task` at `place` that answered nothing (LEGION 2026-12-17 23:07Z), which the
route's work-point tell says to the reviewer; right also for an approval that waits on GitHub. -/
def roundWords (task : String) (place : Int64) : String :=
  s!"task {task}'s review round at place {place} has answered nothing: no task moved and none returned. " ++
    "Approve the task's own pull request or request changes there if you have not; if you have, the round waits on GitHub. " ++
    "The architect is told if the round stays open."

/-- The round effect of task `t`'s review whose completion `worked` records: the reviewer's claim, its task, place and
entry, and the words to the reviewer. -/
def roundEffect (t : Task) (worked : StepRecord) : Effect :=
  { (default : Effect) with
    kind := EffectRound
    owe := { (default : Owe) with claim := worked.claim, role := Reviewer, task := t.id, place := t.«at»,
                                  phase := Reviewing, entry := worked.entry }
    message := { «to» := worked.claim, role := Reviewer, body := roundWords t.id t.«at» } }

/-- The task at `ti` of `st` runs, waits for nothing, and is owed to no one. -/
def roundDue (st : Stepping) (ti : Nat) : Bool :=
  let t := st.s.tasks.getD ti default
  t.state == TaskRunning && t.wait == "" && st.s.owed.all (fun o => o.task != t.id)

/-- LEGION's progress decision of 2026-12-17 23:07Z (INFRA-3570), with INFRA-6532 spec R7 revised 2026-12-19: a
reviewer's completion whose review round answers nothing, its task running at its review, waiting for nothing, owed to
no one, its round standing (`roundStands`) and not waiting on GitHub (`roundWaits`), emits the round effect
(`roundEffect`) and records its id as the task's `round`. The composed route opens the round obligation on it (LEGION
2026-12-19 07:21:25Z, `Daemon.coreEffect`: kind round, subject `roundSubject`, the effect's id its episode, the start
limit, the issue's owner, its architect, told at its points), closes it `answered` at the reviewer's next report, which
clears the task's `round` (`clearRound`; `Daemon.answerRound`), and ends it at the core's round moot (`endRound`,
`rejoinAttester`). A round that waits on GitHub asks none: it holds no obligation, and its next move is GitHub's answer,
which the engine asks (`askMergeState`; CoreDeletions-2's 4acf7572 deleted the core's ask); nor does a completion with
no round standing (a rerun at the merge of a review-phase step of another role). `settleRound` calls it at each exit
that moves no task, through `roundOpens`. -/
def openRound (st : Stepping) (ti : Nat) (worked : StepRecord) : Stepping :=
  let t := st.s.tasks.getD ti default
  if roundDue st ti && roundStands t && !roundWaits st.s t then
    let (id, st) := emit st (roundEffect t worked)
    { st with s.tasks := putTask st.s.tasks ti { t with round := id } }
  else st

end Workflow
