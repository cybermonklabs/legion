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
def HeadChecksRunning : String := "running"

def TypePlanning : String := "planning"
def TypeImplementation : String := "implementation"
def TypeTesting : String := "testing"
def TypeReview : String := "review"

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

/-- Go's `capAgent`. -/
structure CapAgent where
  claim : String
  role : String
  types : List String
  deriving DecidableEq, Repr, Inhabited

def capPromptTypes : List String := [TypePlanning, TypeImplementation, TypeTesting, TypeReview]

/-! ## The words -/

def byCompletion : String := "the reviewer's completion"

def stalledWorkWords : String :=
  "The work is not converging: load skill://legion-stalled-work and diagnose why before you act."

def clarifyKey (issue : String) (generation : Int64) (task : String) (entry attempt : Int64) (head : String) : String :=
  s!"{issue}:{generation}:{task}:{entry}:{attempt}:{head}"

def clarifyWords (task head : String) (inputs : List String) : String :=
  s!"Your review of task {task} at head {head} requested changes. It reads implementation tasks {fmtStrings inputs}. " ++
    "Complete the review with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. " ++
    "No input returned because the failure identifies no tasks."

def prName (repo : String) (number : Int64) : String :=
  s!"{repo}#{number}"

def stuckMergeStateWords (pr : PullRequest) (outcome : MergeOutcome) : String := Id.run do
  let mut held := ""
  if outcome == .mergeWaitsToldNullMergeable then
    held := s!" GitHub has answered `mergeable` null for it on {pr.nullMergeableReads} read(s) in a row since {rfc3339Milli pr.nullMergeableSince}, and has not computed whether it merges cleanly into its base; the daemon reads it again."
  else if outcome == .mergeWaitsToldReviewRequested then
    held := s!" GitHub holds {pr.reviewRequests} review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet."
  return s!"the reviewer approved head {pr.head} on pull request {prName pr.repo pr.number}, and GitHub reports that head {pr.mergeState} rather than one it would merge.{held} {pr.checks}. The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open"

def personApprovalUnreadWords (completedAt approved : String) (pr : PullRequest) : String := Id.run do
  let mut completedAt := completedAt
  if completedAt == "" then
    completedAt := "no head"
  return s!"a person approved head {approved} on pull request {prName pr.repo pr.number}, and the reviewer completed its round at {completedAt}, so it has not read the approved code: only the reviewer's own APPROVE of {pr.head} or a REQUEST_CHANGES ends the round"

def undecidedWords (d : ReviewDecision) (pr : PullRequest) : String := Id.run do
  let mut words :=
    s!"the reviewer completed its round on pull request {prName pr.repo pr.number} with no review that decides it: only an APPROVE of head {pr.head} or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing"
  if d.refused != "" then
    words := words ++ "; a review that would otherwise have decided this round was set aside - " ++ d.refused
  return words

def setAsideWords (approved : String) (pr : PullRequest) : String :=
  s!"the reviewer approved {approved} on pull request {prName pr.repo pr.number}, which does not approve head {pr.head}: a push since may have changed code, so only an APPROVE of {pr.head} or a REQUEST_CHANGES ends the round"

def stuckRoleMessageWords (reason : String) : String :=
  "The round you approved is stuck: " ++ reason ++ "."

def capReachedWords (value counted conflicts : Int64) : String :=
  s!"Issue reached review_round_cap={value}: {counted} rounds counted, {conflicts} conflict rounds not counted."

def taskLabel (t : Task) : String :=
  if t.id == "" then "" else "task " ++ t.id ++ ": "

def taskSentence (t : Task) : String :=
  if t.id == "" then "" else s!" Task: {t.id}."

def agentOf (role claim : String) : String :=
  let parts := splitN claim '-' 5
  if parts.length == 5 && parts.headD "" == "legion" && parts.getD 4 "" != "" then parts.getD 4 "" else role

def listed (words : List String) (conjunction : String) : String :=
  if words.length < 2 then "".intercalate words
  else ", ".intercalate (words.take (words.length - 1)) ++ " " ++ conjunction ++ " " ++ words.getLastD ""

def capNamed (agents : List CapAgent) (types : List String) : List String := Id.run do
  let mut named : List String := []
  for a in agents do
    if a.types.any (fun typ => types.contains typ) then
      named := named ++ ["the " ++ agentOf a.role a.claim]
  return named

def capRemedy (t : Task) (agents : List CapAgent) : List String × List String × Bool := Id.run do
  let mut planned := false
  let mut place : Int64 := 1
  for step in t.line do
    if isStepPlace t place && step.type == TypePlanning then
      planned := true
    place := place + 1
  let mut given := capNamed agents [TypePlanning, TypeTesting]
  if planned && (capNamed agents [TypePlanning]).length == 0 then
    given := "the agent of the task's planning step" :: given
  if !planned then
    return (given, "the architect" :: given, false)
  return (given, given, true)

def capPromptWords (issue : String) (t : Task) (value counted : Int64) (agents : List CapAgent) : String := Id.run do
  let topics := agents.map fun a => s!"the {agentOf a.role a.claim} at `{roleTopicPrefix}{a.claim}`"
  let mut b :=
    s!"Task {t.id} of {issue} reached review_round_cap={value} with {counted} counted review rounds. " ++
      s!"Legion prompts each agent of the task's planning, implementation, testing and review steps: {listed topics "and"}."
  let (given, revisers, planned) := capRemedy t agents
  if !planned then
    b := b ++ " The task has no planner step, so the architect, who writes its plan, takes the planner's part."
  if given.length == 0 then
    b := b ++ " The architect writes a revised plan that applies its choice of remedy and answers every finding."
  else if revisers.length == 1 then
    b := b ++ s!" The architect gives its choice of remedy to {revisers.headD ""}. With it, {revisers.headD ""} writes a revised plan that answers every finding."
  else
    b := b ++ s!" The architect gives its choice of remedy to {listed given "and"}. With it, {listed revisers "and"} agree on Envoy a revised plan that answers every finding."
  let finishers := capNamed agents [TypeImplementation, TypeTesting, TypeReview]
  if finishers.length == 0 then
    b := b ++ " Then the agents of the task's implementation, testing and review steps finish it together on Envoy, in place of another review round."
  else if finishers.length == 1 then
    b := b ++ s!" Then {finishers.headD ""} finishes it on Envoy, in place of another review round."
  else
    b := b ++ s!" Then {listed finishers "and"} finish it together on Envoy, in place of another review round."
  b := b ++ " This prompt moves no phase and holds no step."
  return b

def capPromptedWords (t : Task) (agents : List CapAgent) : String :=
  if agents.length == 0 then ""
  else
    let «of» := if t.id != "" then " of task " ++ t.id else ""
    s!" Legion prompted {listed (capNamed agents capPromptTypes) "and"}{«of»} to revise the plan and finish it together on Envoy, in place of another review round."

/-! ## The round -/

def codeOnItsWay (pr : PullRequest) : Bool :=
  pr.pushes.any fun p => p.sha != noCommit && (p.before == "" || p.before == pr.head)

def approvalStands (pr : PullRequest) (reviewed : String) : Bool :=
  reviewed != "" && reviewed == pr.head && !codeOnItsWay pr

def approvalSetAside (pr : PullRequest) (reviewed : String) : Bool :=
  reviewed != "" && !approvalStands pr reviewed && !codeOnItsWay pr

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

def roundWaitsOnMergeState (d : ReviewDecision) (pr : PullRequest) : Bool :=
  pr.state == PullRequestOpen && d.state == DecisionApproved && approvalStands pr d.head &&
    mergeOutcomeOf pr pr.stateReadAt != .mergeEndsRound && !conflictRound pr

def worksLinks (t : Task) : Bool :=
  t.id == "" || t.line.any fun step => step.phase == Merging

def pullRound («at» : Core.Time) (row : Row) (d : ReviewDecision) (pr : Option PullRequest) (own : Bool) : Round := Id.run do
  let completed := row.commit != "" || row.record != ""
  if d.state == DecisionChangesRequested then
    return { (default : Round) with outcome := .roundRejected, body := d.body }
  let some pr := pr | return default
  if d.state == DecisionApproved && approvalStands pr d.head then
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
    if !roundWaitsOnMergeState d pr then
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
  else if approvalSetAside pr d.head then
    return { (default : Round) with outcome := .roundStuck, cause := .stuckApprovedOtherCode, head := pr.head,
                                    reason := setAsideWords d.head pr }
  return default

def reviewRound (s : State) (t : Task) (row : Row) («at» : Core.Time) : Round := Id.run do
  if standing t != Reviewing then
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

def openMergeForHead (pr : PullRequest) : Bool :=
  let mf := pr.mergeForward
  pr.state == PullRequestOpen && mf.head != "" && mf.head == pr.head && mf.landed == "" && !mf.withdrawn

def reviewedConflictingHead (row : Row) (pr : PullRequest) : Bool :=
  pr.state == PullRequestOpen && conflictRound pr && row.record != "" && row.commit == pr.head && row.decision.state == ""

def reviewerClaim (s : State) (t : Task) : String :=
  let place := rolePlace t Reviewer
  let (run, ran) := entryRun s.runs t.id place Reviewer
  if ran then run.claim else (stepAt t place).1.claim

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

def reviewFails (t : Task) : Bool :=
  let (step, ok) := stepAt t t.«at»
  ok && t.id != "" && step.type == TypeReview && step.role != Architect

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

def withoutLinkedDecisions (linked : List PullRequest) : List PullRequest :=
  if !linked.any (fun pr => decisionHeld pr.decision) then linked
  else linked.map fun pr => { pr with decision := default }

def deferredFor (row : Row) (pr : PullRequest) : Bool :=
  let waiting := row.decision.deferred
  pr.state == PullRequestOpen && waiting.repo == pr.repo && waiting.number == pr.number && waiting.head == pr.head &&
    waiting.record == row.record && waiting.version == row.version

def withoutDeferred (row : Row) : Row := Id.run do
  let mut d := row.decision
  d := { d with deferred := default }
  if d.refused == "" && d.state == "" then
    d := default
  return { row with decision := d }

def toldFindings (d : ReviewDecision) (head : String) : List StuckTold :=
  if d.toldHead != head then []
  else if d.told.length == 0 && d.toldState != "" then [{ state := d.toldState, hold := "" }]
  else d.told

def tellStuckMergeState (st : Stepping) (t : Task) (row : Row) (r : Round) : Stepping := Id.run do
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
    row := { row with decision := d }
    st := { st with s.rows := putRow st.s.rows row }
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := byCompletion, why := r.reason } }).2
  return st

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

def clarifyAttestationFailure (st : Stepping) (t : Task) (row : Row) (inputs : List String) (entry : Int64) :
    Stepping :=
  let told : Told := { kind := "attestation-failure-clarification",
                       key := clarifyKey st.s.issue st.s.generation t.id entry t.joinAttempt row.decision.head }
  if st.s.told.contains told then st
  else
    let st := { st with s.told := putTold st.s.told told }
    (emit st { (default : Effect) with
      kind := EffectTell
      tell := { claim := reviewerClaim st.s t, role := Reviewer, task := t.id,
                why := clarifyWords t.id row.decision.head inputs } }).2

def rejectedAttestation (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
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
    return (true, st)
  if inputs.length != 1 || !decided then
    if decided then
      return (false, clarifyAttestationFailure st t row inputs entry.entry)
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

/-! ## The round cap -/

def capAgents (s : State) (t : Task) : List CapAgent := Id.run do
  let mut agents : List CapAgent := []
  let mut place : Int64 := 1
  for step in t.line do
    if !isStepPlace t place || !capPromptTypes.contains step.type || step.owner then
      place := place + 1
      continue
    let mut claim := step.claim
    let mut latest : Run := default
    let mut ran := false
    for run in s.runs do
      if run.task == t.id && run.place == place && (!ran || run.entry > latest.entry) then
        latest := run
        ran := true
    if ran then
      claim := latest.claim
    if claim == "" then
      place := place + 1
      continue
    let mut index : Option Nat := none
    let mut i := 0
    for a in agents do
      if index.isNone && a.claim == claim then
        index := some i
      i := i + 1
    if let some at_ := index then
      let a := agents.getD at_ default
      if !a.types.contains step.type then
        agents := agents.set at_ { a with types := a.types ++ [step.type] }
      place := place + 1
      continue
    agents := agents ++ [{ claim, role := step.role, types := [step.type] }]
    place := place + 1
  return agents

def countRound (s : State) (t : Task) (pr : PullRequest) (place : Int64) : Task × List Effect := Id.run do
  let mut t := { t with rounds := t.rounds + 1 }
  if openMergeForHead pr then
    return ({ t with conflictRounds := t.conflictRounds + 1 }, [])
  let counted := t.rounds - t.conflictRounds
  let capped := s.roundCap > 0 && counted >= s.roundCap
  let tell := capped && t.capTold != s.roundCap
  if tell then
    t := { t with capTold := s.roundCap }
  if !capped then
    return (t, [])
  let mut message := capReachedWords s.roundCap counted t.conflictRounds
  let mut tells : List Effect := []
  let mut agents : List CapAgent := []
  if tell then
    agents := capAgents s t
    message := message ++ capPromptedWords t agents
    tells := tells ++ [{ (default : Effect) with
      kind := EffectPost
      message := { (default : Message) with body := message ++ taskSentence t } }]
  tells := tells ++ [{ (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := s.owner, kind := NoticePullRequestBlocked, task := t.id, place,
      why := taskLabel t ++ message ++ " " ++ stalledWorkWords } }]
  if tell then
    let prompt := capPromptWords s.issue t s.roundCap counted agents
    for «to» in agents do
      tells := tells ++ [{ (default : Effect) with
        kind := EffectTell
        tell := { claim := «to».claim, role := «to».role, task := t.id, why := prompt } }]
  return (t, tells)

end Workflow
