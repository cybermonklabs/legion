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

/-- A review completion is the source of a verdict, even when GitHub has reviews. -/
def verdictEnds (head : String) : String :=
  s!"complete the review with approve or changes and commit {head} through handoff_complete; GitHub reviews do not decide the round"

def undecidedWords (pr : PullRequest) : String :=
  s!"the reviewer has not recorded a verdict on pull request {prName pr.repo pr.number}: {verdictEnds pr.head}"

def setAsideWords (approved : String) (pr : PullRequest) : String :=
  s!"the reviewer approved {approved} on pull request {prName pr.repo pr.number}, which does not approve head {pr.head}: a push since may have changed code, so {verdictEnds pr.head}"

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

def byDeferredReviewExpired : String := "the wait for a merge-state answer expired"

/-- R13 (v117) and A8: the merger may merge the head, which the approval reads yes at. -/
def mergeMayWords (pr : PullRequest) (head : String) : String :=
  s!"The approval of pull request {prName pr.repo pr.number} reads yes at head {head}: merge that head only."

/-- A8: the merger holds while the approval reads no, or a stale step runs again. -/
def mergeHoldWords (pr : PullRequest) (why : String) : String :=
  s!"Do not merge pull request {prName pr.repo pr.number} now: {why}."

/-! ## The round -/

def codeOnItsWay (pr : PullRequest) : Bool :=
  pr.pushes.any fun p => p.sha != noCommit && (p.before == "" || p.before == pr.head)

/-- The task's own approval stays valid across a merge of main, but a pending push prevents it from standing. -/
def approvalStands (pr : PullRequest) (own : Bool) (reviewed : String) : Bool :=
  reviewed != "" && (own && pr.approval.yes && reviewed == pr.approval.head || !own && reviewed == pr.head) &&
    !codeOnItsWay pr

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
    (conflictRound pr || mergeOutcomeOf pr pr.stateReadAt != .mergeEndsRound)

def worksLinks (t : Task) : Bool :=
  t.id == "" || t.line.any fun step => step.phase == Merging

def deferredFor (row : Row) (pr : PullRequest) : Bool :=
  let waiting := row.decision.deferred
  pr.state == PullRequestOpen && waiting.repo == pr.repo && waiting.number == pr.number && waiting.head == pr.head &&
    waiting.record == row.record && waiting.version == row.version

def completionApproves (row : Row) (head : String) : Bool :=
  row.decision.state == DecisionApproved && row.decision.head == head && completionDecided row row.decision

/-- A recorded failure on main does not start rework unless this run already revoked an input. -/
def waitingReviewRejected (evidence : List Attestation) (phase : Phase) (t : Task) (row : Row) : Bool :=
  let rejected := row.verdict == VerdictFail || row.decision.state == DecisionChangesRequested
  if rejected && phase == Reviewing && onMain t && completionDecided row row.decision then
    evidence.any fun a => a.attester == t.id && a.position == t.«at» && a.entry == row.decision.entry &&
      a.attempt == t.joinAttempt && a.verdict == VerdictFail
  else rejected


/-- The event's pull request can carry its bound approval or a proven move, but not during a pending push. -/
def reviewAttestationStands (pr : PullRequest) (t : Task) (row : Row) : Bool :=
  if t.pullNumber != 0 && t.pullNumber == pr.number && t.pullRepo == pr.repo then
    approvalStands pr true row.commit || row.commit != t.pullHead && carriedTo t row.commit && !codeOnItsWay pr
  else carriedTo t row.commit

def approvedOnReport (row : Row) : Bool :=
  row.decision.state == DecisionApproved && completionDecided row row.decision

/-- Releasing an attestation wait cannot reuse a decision from a different run. -/
def reviewAttestationApproved (phase : Phase) (row : Row) (entry : Run) (ran : Bool) : Bool :=
  phase == Reviewing && ran && row.decision.entry == entry.entry && approvedOnReport row

def settledApprovalHead (approved : Bool) (row : Row) (entry : Run) : String :=
  if approved && entry.pullRequest > 0 then row.decision.head else ""

def linkedReadWords (pr : PullRequest) : String :=
  s!"the completed review did not decide head {pr.head} of linked pull request {prName pr.repo pr.number}: start a new review run to read that head"

def pullRound («at» : Core.Time) (row : Row) (d : ReviewDecision) (pr : Option PullRequest) (own : Bool) : Round := Id.run do
  let completed := row.completed != 0 && row.commit != ""
  let decided := if own then completionDecided row d else d.state != ""
  if decided && d.state == DecisionChangesRequested then
    return { (default : Round) with outcome := .roundRejected, body := d.body }
  let some pr := pr | return default
  if decided && d.state == DecisionApproved && approvalStands pr own d.head then
    if pr.state == PullRequestClosed then
      return default
    else if pr.state == PullRequestMerged then
      return { (default : Round) with outcome := .roundApproved }
    if deferredFor row pr then
      return default
    if !roundWaitsOnMergeState d pr own then
      return { (default : Round) with outcome := .roundApproved }
    let outcome := mergeOutcomeOf pr «at»
    if !outcome.told then
      return default
    return { (default : Round) with outcome := .roundStuck, cause := .stuckMergeState, head := pr.head,
                                    state := pr.mergeState, hold := outcome.hold, reason := stuckMergeStateWords pr outcome }
  else if !completed then
    return default
  else if !decided then
    return { (default : Round) with outcome := .roundStuck, cause := .stuckUndecided, head := pr.head,
                                    reason := if own then undecidedWords pr else linkedReadWords pr }
  else if approvalSetAside pr own d.head then
    return { (default : Round) with outcome := .roundStuck, cause := .stuckApprovedOtherCode, head := pr.head,
                                    reason := if own then setAsideWords d.head pr else linkedReadWords pr }
  return default

/-- `workflow.mergesInRound`, the engine's rule (`workflow/review.go`, `mergesInRound`): a linked draft merges in no
round, and the task's own pull request merges in its round, draft or not (LEGION, 2026-12-17 23:05Z). -/
def mergesInRound (pr : PullRequest) (own : Bool) : Bool := !pr.draft || own

/-- The active review may be a configured step or the first stale step at a merge. -/
def currentReviewStep (t : Task) : Int64 × LineStep × Bool :=
  let p := standing t
  let place := if p == Reviewing || p == StepPhase then some t.«at»
    else if p == Merging then t.reruns.head? else none
  match place with
  | none => (0, default, false)
  | some place =>
    let (step, ok) := stepAt t place
    (place, step, ok && reviewStep step)

def reviewRoundRow (s : State) (t : Task) : Row :=
  let (place, step, _) := currentReviewStep t
  rowAt s.rows t.id place step.role

def reviewRerun (t : Task) : Bool := standing t == Merging && (currentReviewStep t).2.2

/-- Verification holds both an ordinary review and a review rerun at the merge. -/
def roundStands (t : Task) : Bool :=
  t.wait != WaitVerifying && (currentReviewStep t).2.2

/-- Facts can still update the pull request of a task held at its review place. -/
def roundHeld (t : Task) : Bool :=
  t.state == TaskHeld && roundStands { t with state := TaskRunning }

def reviewRerunDecisionCurrent (s : State) (t : Task) (row : Row) : Bool :=
  if !reviewRerun t then true
  else
    let (run, ok) := entryRun s.runs t.id row.place row.role
    ok && row.decision.entry == run.entry

def linkedInRound (pr : PullRequest) : Bool := pr.state == PullRequestOpen && !pr.draft

/-- The merge reads approval from its bound pull request, never an unbound replacement. -/
def taskOwnsApproval (t : Task) (pr : PullRequest) : Bool :=
  pr.task == t.id && ((stepAt t t.«at»).1.phase != Merging || t.mergePull == 0 ||
    pr.number == t.mergePull && pr.repo == t.pullRepo)

-- Go's Unicode 17 CaseRanges and caseOrbit give these offsets to the least
-- code point in each simple-fold class. The final field is the stride.
private def repoFoldRanges : Array (Nat × Nat × Int × Nat) := #[
  (0xE0, 0xF6, -32, 1), (0xF8, 0xFE, -32, 1), (0x101, 0x12F, -1, 2), (0x133, 0x137, -1, 2),
  (0x13A, 0x148, -1, 2), (0x14B, 0x177, -1, 2), (0x178, 0x178, -121, 1), (0x17A, 0x17E, -1, 2),
  (0x17F, 0x17F, -300, 1), (0x183, 0x185, -1, 2), (0x188, 0x188, -1, 1), (0x18C, 0x18C, -1, 1),
  (0x192, 0x192, -1, 1), (0x199, 0x199, -1, 1), (0x1A1, 0x1A5, -1, 2), (0x1A8, 0x1A8, -1, 1),
  (0x1AD, 0x1AD, -1, 1), (0x1B0, 0x1B0, -1, 1), (0x1B4, 0x1B6, -1, 2), (0x1B9, 0x1B9, -1, 1),
  (0x1BD, 0x1BD, -1, 1), (0x1C5, 0x1C5, -1, 1), (0x1C6, 0x1C6, -2, 1), (0x1C8, 0x1C8, -1, 1),
  (0x1C9, 0x1C9, -2, 1), (0x1CB, 0x1CB, -1, 1), (0x1CC, 0x1CC, -2, 1), (0x1CE, 0x1DC, -1, 2),
  (0x1DD, 0x1DD, -79, 1), (0x1DF, 0x1EF, -1, 2), (0x1F2, 0x1F2, -1, 1), (0x1F3, 0x1F3, -2, 1),
  (0x1F5, 0x1F5, -1, 1), (0x1F6, 0x1F6, -97, 1), (0x1F7, 0x1F7, -56, 1), (0x1F9, 0x21F, -1, 2),
  (0x220, 0x220, -130, 1), (0x223, 0x233, -1, 2), (0x23C, 0x23C, -1, 1), (0x23D, 0x23D, -163, 1),
  (0x242, 0x242, -1, 1), (0x243, 0x243, -195, 1), (0x247, 0x24F, -1, 2), (0x253, 0x253, -210, 1),
  (0x254, 0x254, -206, 1), (0x256, 0x257, -205, 1), (0x259, 0x259, -202, 1), (0x25B, 0x25B, -203, 1),
  (0x260, 0x260, -205, 1), (0x263, 0x263, -207, 1), (0x268, 0x268, -209, 1), (0x269, 0x269, -211, 1),
  (0x26F, 0x26F, -211, 1), (0x272, 0x272, -213, 1), (0x275, 0x275, -214, 1), (0x280, 0x280, -218, 1),
  (0x283, 0x283, -218, 1), (0x288, 0x288, -218, 1), (0x289, 0x289, -69, 1), (0x28A, 0x28B, -217, 1),
  (0x28C, 0x28C, -71, 1), (0x292, 0x292, -219, 1), (0x371, 0x373, -1, 2), (0x377, 0x377, -1, 1),
  (0x399, 0x399, -84, 1), (0x39C, 0x39C, -743, 1), (0x3AC, 0x3AC, -38, 1), (0x3AD, 0x3AF, -37, 1),
  (0x3B1, 0x3B8, -32, 1), (0x3B9, 0x3B9, -116, 1), (0x3BA, 0x3BB, -32, 1), (0x3BC, 0x3BC, -775, 1),
  (0x3BD, 0x3C1, -32, 1), (0x3C2, 0x3C2, -31, 1), (0x3C3, 0x3CB, -32, 1), (0x3CC, 0x3CC, -64, 1),
  (0x3CD, 0x3CE, -63, 1), (0x3D0, 0x3D0, -62, 1), (0x3D1, 0x3D1, -57, 1), (0x3D5, 0x3D5, -47, 1),
  (0x3D6, 0x3D6, -54, 1), (0x3D7, 0x3D7, -8, 1), (0x3D9, 0x3EF, -1, 2), (0x3F0, 0x3F0, -86, 1),
  (0x3F1, 0x3F1, -80, 1), (0x3F3, 0x3F3, -116, 1), (0x3F4, 0x3F4, -92, 1), (0x3F5, 0x3F5, -96, 1),
  (0x3F8, 0x3F8, -1, 1), (0x3F9, 0x3F9, -7, 1), (0x3FB, 0x3FB, -1, 1), (0x3FD, 0x3FF, -130, 1),
  (0x430, 0x44F, -32, 1), (0x450, 0x45F, -80, 1), (0x461, 0x481, -1, 2), (0x48B, 0x4BF, -1, 2),
  (0x4C2, 0x4CE, -1, 2), (0x4CF, 0x4CF, -15, 1), (0x4D1, 0x52F, -1, 2), (0x561, 0x586, -48, 1),
  (0x13F8, 0x13FD, -8, 1), (0x1C80, 0x1C80, -6254, 1), (0x1C81, 0x1C81, -6253, 1), (0x1C82, 0x1C82, -6244, 1),
  (0x1C83, 0x1C84, -6242, 1), (0x1C85, 0x1C85, -6243, 1), (0x1C86, 0x1C86, -6236, 1), (0x1C87, 0x1C87, -6181, 1),
  (0x1C8A, 0x1C8A, -1, 1), (0x1C90, 0x1CBA, -3008, 1), (0x1CBD, 0x1CBF, -3008, 1), (0x1E01, 0x1E95, -1, 2),
  (0x1E9B, 0x1E9B, -59, 1), (0x1E9E, 0x1E9E, -7615, 1), (0x1EA1, 0x1EFF, -1, 2), (0x1F08, 0x1F0F, -8, 1),
  (0x1F18, 0x1F1D, -8, 1), (0x1F28, 0x1F2F, -8, 1), (0x1F38, 0x1F3F, -8, 1), (0x1F48, 0x1F4D, -8, 1),
  (0x1F59, 0x1F5F, -8, 2), (0x1F68, 0x1F6F, -8, 1), (0x1F88, 0x1F8F, -8, 1), (0x1F98, 0x1F9F, -8, 1),
  (0x1FA8, 0x1FAF, -8, 1), (0x1FB8, 0x1FB9, -8, 1), (0x1FBA, 0x1FBB, -74, 1), (0x1FBC, 0x1FBC, -9, 1),
  (0x1FBE, 0x1FBE, -7289, 1), (0x1FC8, 0x1FCB, -86, 1), (0x1FCC, 0x1FCC, -9, 1), (0x1FD3, 0x1FD3, -7235, 1),
  (0x1FD8, 0x1FD9, -8, 1), (0x1FDA, 0x1FDB, -100, 1), (0x1FE3, 0x1FE3, -7219, 1), (0x1FE8, 0x1FE9, -8, 1),
  (0x1FEA, 0x1FEB, -112, 1), (0x1FEC, 0x1FEC, -7, 1), (0x1FF8, 0x1FF9, -128, 1), (0x1FFA, 0x1FFB, -126, 1),
  (0x1FFC, 0x1FFC, -9, 1), (0x2126, 0x2126, -7549, 1), (0x212A, 0x212A, -8415, 1), (0x212B, 0x212B, -8294, 1),
  (0x214E, 0x214E, -28, 1), (0x2170, 0x217F, -16, 1), (0x2184, 0x2184, -1, 1), (0x24D0, 0x24E9, -26, 1),
  (0x2C30, 0x2C5F, -48, 1), (0x2C61, 0x2C61, -1, 1), (0x2C62, 0x2C62, -10743, 1), (0x2C63, 0x2C63, -3814, 1),
  (0x2C64, 0x2C64, -10727, 1), (0x2C65, 0x2C65, -10795, 1), (0x2C66, 0x2C66, -10792, 1), (0x2C68, 0x2C6C, -1, 2),
  (0x2C6D, 0x2C6D, -10780, 1), (0x2C6E, 0x2C6E, -10749, 1), (0x2C6F, 0x2C6F, -10783, 1), (0x2C70, 0x2C70, -10782, 1),
  (0x2C73, 0x2C73, -1, 1), (0x2C76, 0x2C76, -1, 1), (0x2C7E, 0x2C7F, -10815, 1), (0x2C81, 0x2CE3, -1, 2),
  (0x2CEC, 0x2CEE, -1, 2), (0x2CF3, 0x2CF3, -1, 1), (0x2D00, 0x2D25, -7264, 1), (0x2D27, 0x2D27, -7264, 1),
  (0x2D2D, 0x2D2D, -7264, 1), (0xA641, 0xA649, -1, 2), (0xA64A, 0xA64A, -35266, 1), (0xA64B, 0xA64B, -35267, 1),
  (0xA64D, 0xA66D, -1, 2), (0xA681, 0xA69B, -1, 2), (0xA723, 0xA72F, -1, 2), (0xA733, 0xA76F, -1, 2),
  (0xA77A, 0xA77C, -1, 2), (0xA77D, 0xA77D, -35332, 1), (0xA77F, 0xA787, -1, 2), (0xA78C, 0xA78C, -1, 1),
  (0xA78D, 0xA78D, -42280, 1), (0xA791, 0xA793, -1, 2), (0xA797, 0xA7A9, -1, 2), (0xA7AA, 0xA7AA, -42308, 1),
  (0xA7AB, 0xA7AB, -42319, 1), (0xA7AC, 0xA7AC, -42315, 1), (0xA7AD, 0xA7AD, -42305, 1), (0xA7AE, 0xA7AE, -42308, 1),
  (0xA7B0, 0xA7B0, -42258, 1), (0xA7B1, 0xA7B1, -42282, 1), (0xA7B2, 0xA7B2, -42261, 1), (0xA7B5, 0xA7C3, -1, 2),
  (0xA7C4, 0xA7C4, -48, 1), (0xA7C5, 0xA7C5, -42307, 1), (0xA7C6, 0xA7C6, -35384, 1), (0xA7C8, 0xA7CA, -1, 2),
  (0xA7CB, 0xA7CB, -42343, 1), (0xA7CD, 0xA7DB, -1, 2), (0xA7DC, 0xA7DC, -42561, 1), (0xA7F6, 0xA7F6, -1, 1),
  (0xAB53, 0xAB53, -928, 1), (0xAB70, 0xABBF, -38864, 1), (0xFB06, 0xFB06, -1, 1), (0xFF41, 0xFF5A, -32, 1),
  (0x10428, 0x1044F, -40, 1), (0x104D8, 0x104FB, -40, 1), (0x10597, 0x105A1, -39, 1), (0x105A3, 0x105B1, -39, 1),
  (0x105B3, 0x105B9, -39, 1), (0x105BB, 0x105BC, -39, 1), (0x10CC0, 0x10CF2, -64, 1), (0x10D70, 0x10D85, -32, 1),
  (0x118C0, 0x118DF, -32, 1), (0x16E60, 0x16E7F, -32, 1), (0x16EBB, 0x16ED3, -27, 1), (0x1E922, 0x1E943, -34, 1)]

private def foldRuneRange (r : Nat) : Nat → Nat → Nat → Nat
  | 0, _, _ => r
  | fuel + 1, lo, hi =>
    if lo >= hi then r
    else
      let mid := (lo + hi) / 2
      let (first, last, delta, stride) := repoFoldRanges[mid]!
      if r < first then foldRuneRange r fuel lo mid
      else if r > last then foldRuneRange r fuel (mid + 1) hi
      else if (r - first) % stride == 0 then (Int.ofNat r + delta).toNat
      else r

private def foldRepoRune (c : Char) : Nat :=
  let r := c.toNat
  if r < 128 then c.toUpper.toNat
  else foldRuneRange r repoFoldRanges.size 0 repoFoldRanges.size

def linkedRepoEqual (a b : String) : Bool :=
  a == b || go (a.utf8ByteSize + 1) a.startPos b.startPos
where
  go : Nat → a.Pos → b.Pos → Bool
    | 0, _, _ => false
    | fuel + 1, ap, bp =>
      if ha : ap = a.endPos then bp == b.endPos
      else if hb : bp = b.endPos then false
      else foldRepoRune (ap.get ha) == foldRepoRune (bp.get hb) && go fuel (ap.next ha) (bp.next hb)

/-- Stored link decisions count only when the current completion read that exact link head. -/
def linkedRoundDecision (row : Row) (entry : Run) (pr : PullRequest) : ReviewDecision :=
  let d := pr.decision
  if completionDecided row row.decision && d.entry == row.decision.entry && d.entry == entry.entry &&
      d.state == row.decision.state && d.review == 0 && !d.person && d.head != "" &&
      entry.linkedPulls.any (fun read => read.head == d.head && read.number == pr.number &&
        linkedRepoEqual read.repo pr.repo) then d
  else default

def chooseLinkedRound (current next : Round) : Round :=
  if next.outcome == .roundStuck && current.outcome != .roundStuck ||
      next.outcome == .roundOpen && current.outcome == .roundApproved then next else current

def linkedRounds («at» : Core.Time) (row : Row) (entry : Run) : List PullRequest → Nat → Round → Round
  | [], _, current => current
  | pr :: rest, index, current =>
    if linkedInRound pr then
      let next := { pullRound «at» row (linkedRoundDecision row entry pr) (some pr) false with other := index }
      if next.outcome == .roundRejected then next
      else linkedRounds «at» row entry rest (index + 1) (chooseLinkedRound current next)
    else linkedRounds «at» row entry rest (index + 1) current

def reviewRound (s : State) (t : Task) (row : Row) («at» : Core.Time) : Round :=
  if !roundStands t || !reviewRerunDecisionCurrent s t row then default
  else
    let own := if s.pullRequest.state != "" && taskOwnsApproval t s.pullRequest then some s.pullRequest else none
    let r := pullRound «at» row row.decision own true
    let r := if s.pullRequest.state == "" && standing t == StepPhase && completionApproves row row.commit then
      { r with outcome := .roundApproved } else r
    if r.outcome == .roundRejected || !worksLinks t then r
    else linkedRounds «at» row (entryRun s.runs t.id row.place row.role).1 s.linked 1 r

def openMergeForHead (pr : PullRequest) : Bool :=
  let mf := pr.mergeForward
  pr.state == PullRequestOpen && mf.head != "" && mf.head == pr.head && mf.landed == "" && !mf.withdrawn

def reviewedConflictingHead (row : Row) (pr : PullRequest) : Bool :=
  pr.state == PullRequestOpen && conflictRound pr && row.record != "" && row.commit == pr.head &&
    row.decision.state == DecisionApproved && row.verdict == VerdictPass

def reviewerClaim (s : State) (t : Task) : String :=
  let (place, step, _) := currentReviewStep t
  let (run, ran) := entryRun s.runs t.id place step.role
  if ran then run.claim else step.claim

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

/-- The rejoin kept a completion time, but not a report that can decide the new round. -/
def unreported (row : Row) : Bool :=
  row.role == Reviewer && row.completed != 0 && row.commit == "" && row.record == ""

/-- Keep the old completion as a rejoin trigger, except at an acceptance where it is a prior visit's sign-off. -/
def rejoinedRow (row : Row) (p : Phase) : Row :=
  { (default : Row) with task := row.task, place := row.place, role := row.role, claim := row.claim,
                         verdict := row.verdict, completed := if p == Accepting then 0 else row.completed,
                         reviewedHead := row.reviewedHead, reviews := row.reviews }

def withoutLinkedDecisions (linked : List PullRequest) : List PullRequest :=
  if !linked.any (fun pr => let d := pr.decision
      decisionHeld d || d.review != 0 || d.entry != 0 || d.base != "" || d.told != [] || d.stuck != []) then linked
  else linked.map fun pr => { pr with decision := default }

/-- Go's `clearRejoinedRound`: the round of `step`, at `place` of `t`'s line, as the rejoin of `t` that enters it leaves
it (`rejoinAttester`): each row of the step's role there is the `rejoinedRow`, and at a reviewer's step no linked pull
request holds a decision, as at a reviewer's start (`withoutLinkedDecisions`). It writes nothing else. -/
def clearRejoinedRound (st : Stepping) (t : Task) (place : Int64) (step : LineStep) : Stepping := Id.run do
  let mut st := { st with s.rows := st.s.rows.map fun row =>
    if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row step.phase else row }
  if reviewStep step then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  return st


/-- The row with no deferred technical read. A decision left with no review is no decision; since S3 it keeps its
told marks of the stuck causes (N2). -/
def withoutDeferred (row : Row) : Row := Id.run do
  let mut d := row.decision
  d := { d with deferred := default }
  if d.refused == "" && d.state == "" then
    d := { (default : ReviewDecision) with stuck := d.stuck }
  return { row with decision := d }

/-- The round waits only on merge-state evidence for a verdict that still stands. -/
def roundWaits (s : State) (t : Task) : Bool :=
  let row := reviewRoundRow s t
  roundStands t && reviewRerunDecisionCurrent s t row &&
    (s.pullRequest.state != "" && taskOwnsApproval t s.pullRequest && (deferredFor row s.pullRequest ||
      completionDecided row row.decision && roundWaitsOnMergeState row.decision s.pullRequest true) ||
    worksLinks t &&
      let (entry, _) := entryRun s.runs t.id row.place row.role
      s.linked.any fun pr => linkedInRound pr && roundWaitsOnMergeState (linkedRoundDecision row entry pr) pr false)

def toldFindings (d : ReviewDecision) (head : String) : List StuckTold :=
  if d.toldHead != head then []
  else if d.told.length == 0 && d.toldState != "" then [{ state := d.toldState, hold := "" }]
  else d.told

def tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping := Id.run do
  let pr := st.s.pullRequest
  if r.other == 0 && by_ != byAnswer && reviewedConflictingHead row pr && owedMergeForward st.s pr Reviewing then
    return st
  let mut st := st
  let mut row := row
  let mut d := row.decision
  if r.other > 0 then
    d := (st.s.linked.getD (r.other - 1) default).decision
  let mut finding : StuckTold := { state := r.state, hold := "" }
  if r.hold != "" then
    finding := { state := "", hold := r.hold }
  let findings := toldFindings d r.head
  if findings.contains finding then
    return st
  let mut topic := ""
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    if by_ == byDeferredReviewExpired then
      topic := roleTopicPrefix ++ reviewer
    else
      st := (emit st { (default : Effect) with
        kind := EffectRoleMessage
        message := { «to» := reviewer, role := row.role, body := stuckRoleMessageWords r.reason } }).2
  d := { d with toldHead := r.head, toldState := r.state, told := findings ++ [finding] }
  if r.other > 0 then
    let linked := st.s.linked
    st := { st with s.linked := linked.set (r.other - 1) { linked.getD (r.other - 1) default with decision := d } }
  else
    row := { row with decision := d }
    st := { st with s.rows := putRow st.s.rows row }
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := by_, why := r.reason,
      topic } }).2
  return st

/-! ## What a round attests -/

def approveAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  let place := if reviewRerun t then row.place else t.«at»
  let inputs := attestedInputs st.s t place
  if inputs.length == 0 then
    return (true, st)
  let head := row.decision.head
  if head == "" || t.wait != "" then
    return (false, st)
  let (_, step, _) := currentReviewStep t
  let (entry, _) := entryRun st.s.runs t.id place step.role
  let mut approvals : List Attestation := []
  for id in inputs do
    let (input, _) := taskOf st.s.tasks id
    let (a, read) := evidenceOf st.s.evidence id t.id place
    let «of» := a.entry == entry.entry && a.attempt == t.joinAttempt
    if read && «of» && a.verdict == VerdictFail then
      return (false, st)
    let read := read && «of» && a.sourceHead == input.passedHead && a.readHead == head && a.verdict == VerdictRead
    let constructed := head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs id == input.passedHead
    if input.passedHead == "" || id != t.id && !stepsPassed input || !constructed && !read then
      return (false, st)
    approvals := approvals ++ [{ task := id, attester := t.id, position := place, entry := entry.entry,
                                 stepID := if read then a.stepID else entry.stepID,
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

/-- Tell the reviewer once per issue generation, run, join, pull request and head. -/
def tellReviewerOnce (st : Stepping) (t : Task) (row : Row) (other : Nat) (kind : String)
    (words : String → String → String) : Stepping := Id.run do
  let (pull, head) := rejectedPull st.s t row other
  let (entry, _) := entryRun st.s.runs t.id row.place row.role
  let told : Told := { kind, key := s!"{st.s.issue}:{st.s.generation}:{t.id}:{entry.entry}:{t.joinAttempt}:{pull}:{head}" }
  if st.s.told.contains told then
    return st
  let mut st := { st with s.told := putTold st.s.told told }
  let reviewer := reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := reviewer, role := row.role, body := words pull head } }).2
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
  let (entry, _) := entryRun s.runs t.id row.place row.role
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
      tell := { claim := reviewer, role := row.role, task := t.id, why := clarificationWords t.id row.decision.head inputs } }).2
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
  let (entry, _) := entryRun st.s.runs t.id row.place row.role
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
                                  stepID := entry.stepID,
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
  let (entry, _) := entryRun s.runs t.id row.place row.role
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

/-- Notify the reviewer without asking them to send another verdict for the same run. -/
def tellRejection (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) : Stepping :=
  match rejectionTell st.s t row other with
  | some (kind, failed) =>
    if kind == ToldFailureClarification then
      if by_ != byCompletion then tellClarification st t row failed else st
    else
      tellReviewerOnce st t row other kind fun pull head =>
        if kind == ToldLinkedUndecided then linkedUndecidedWords pull head t.id else failureOnMainWords pull head t.id failed
  | none => st

/-- A round opens an obligation for the issue owner at the next effect's episode. -/
def roundEffect (s : State) (t : Task) : Effect :=
  { (default : Effect) with
    kind := EffectOpen
    «open» := { kind := ObligationRound, subject := roundSubject s.issue t.id, episode := s.lastEffect + 1,
                owner := s.owner, workLimit := Core.StartBound, «until» := 0 } }

/-- The task at `ti` of `st` runs, waits for nothing, and is owed to no one. -/
def roundDue (st : Stepping) (ti : Nat) : Bool :=
  let t := st.s.tasks.getD ti default
  t.state == TaskRunning && t.wait == "" && st.s.owed.all (fun o => o.task != t.id)

/-- A free review round opens an obligation only when it is not waiting for merge-state evidence. -/
def openRound (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if roundDue st ti && roundStands t && !roundWaits st.s t then
    let (id, st) := emit st (roundEffect st.s t)
    { st with s.tasks := putTask st.s.tasks ti { t with round := id } }
  else st

end Workflow
