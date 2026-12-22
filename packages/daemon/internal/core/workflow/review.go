package workflow

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// ReviewDecision is the decision of a review round: the reviewer's row holds the one of the task's
// own pull request, and a linked pull request holds its own. State is "approved",
// "changes_requested" or "" for none; Head the head the review was given at; Body the review's
// words; Person, whether a person's approval decides it; Refused, why the daemon set aside a review
// that would otherwise have decided it; Deferred, the stuck notice a technical handoff defers;
// ToldHead, ToldState and Told, the head and the findings a stuck round of a merge state was told
// for. The fields after Told are S3's (INFRA-6532): the core writes a decision from the review event
// that gave it (LEGION's Q5), so it names that review (Review, GitHub's review id), the entry of the
// review run it was given in (Entry) and the base it was given on (Base). Stuck is the told mark of
// every stuck cause but the merge state's, one `<cause>@<head>` word each (N2; R27: "Legion tells the
// owner once for each head and cause"). The zero value is no decision.
type ReviewDecision struct {
	State     string
	Head      string
	Body      string
	Person    bool
	Refused   string
	Deferred  DeferredStuck
	ToldHead  string
	ToldState string
	Told      []StuckTold
	Review    int64
	Entry     int64
	Base      string
	Stuck     []string
}

// Approval records whether the task's own pull request is approved, and the commit the review
// approved. A forward merge leaves Head unchanged. A reset clears both fields.
type Approval struct {
	Yes  bool
	Head string
}

// DeferredStuck is the stuck notice of a round deferred until GitHub decides the head: the pull
// request and head it waits on, and the handoff record and version of the completion that deferred
// it. The zero value is none.
type DeferredStuck struct {
	Repo    string
	Number  int64
	Head    string
	Record  string
	Version int64
}

// StuckTold is one finding a stuck round of a merge state was told for: the hold beside the merge
// state where one holds the head, else the merge state.
type StuckTold struct {
	State string
	Hold  string
}

// ReviewRead is the head one claim's review read at a place, and the entry it read it on.
type ReviewRead struct {
	Claim string
	Head  string
	Entry int64
}

// Push is a push the record holds on a pull request's branch: the head it replaced and the head it
// left.
type Push struct {
	Before string
	SHA    string
}

// Message is the payload of a post on the issue (To and Role "") and of a role message to the claim
// To of an agent of Role.
type Message struct {
	To   string
	Role string
	Body string
}

// Merge states, mergeabilities and head check rollups the record holds, as GitHub spells them.
const (
	MergeStateClean    = "clean"
	MergeStateUnstable = "unstable"
	MergeStateHasHooks = "has_hooks"
	MergeStateBlocked  = "blocked"
	MergeStateUnknown  = "unknown"

	MergeabilityUnknown   = "UNKNOWN"
	MergeabilityMergeable = "MERGEABLE"
	// MergeabilityConflicting is GitHub's answer that the head conflicts with its base
	// (record.MergeabilityConflicting); a read of the merge state carries it in the pull request's
	// Mergeability.
	MergeabilityConflicting = "CONFLICTING"

	HeadChecksRunning = "running"
)

// Plan step types the core reads.
const (
	TypePlanning       = "planning"
	TypeImplementation = "implementation"
	TypeTesting        = "testing"
	TypeReview         = "review"
)

// noCommit is the head GitHub names for a deleted branch.
const noCommit = "0000000000000000000000000000000000000000"

// The two bounds of a run of null `mergeable` reads, in milliseconds: read to read, and from the
// first read by the event's time.
const (
	nullMergeableFloor     = 90 * 1000
	nullMergeableTellAfter = 30 * 60 * 1000
)

type roundOutcome int

const (
	roundOpen roundOutcome = iota
	roundApproved
	roundRejected
	roundStuck
)

type stuckCause int

const (
	stuckUndecided stuckCause = iota + 1
	stuckApprovedOtherCode
	stuckMergeState
)

// round is what a review round comes to. other is the place in State.Linked, counted from 1, of the
// linked pull request it is of, 0 for the task's own.
type round struct {
	outcome roundOutcome
	cause   stuckCause
	head    string
	state   string
	hold    string
	reason  string
	body    string
	other   int
}

type mergeOutcome int

const (
	mergeEndsRound mergeOutcome = iota + 1
	mergeWaitsQuietly
	mergeWaitsTold
	mergeWaitsToldNullMergeable
	mergeWaitsToldReviewRequested
)

func (o mergeOutcome) told() bool {
	return o == mergeWaitsTold || o == mergeWaitsToldNullMergeable || o == mergeWaitsToldReviewRequested
}

func (o mergeOutcome) hold() string {
	switch o {
	case mergeWaitsToldNullMergeable:
		return "mergeable-null"
	case mergeWaitsToldReviewRequested:
		return "review-requested"
	}
	return ""
}

// reviewRound is what the review round of t comes to at time at, row being its reviewer's: the
// round of the task's own pull request, and for the task that works the issue's links the round of
// each open linked pull request that merges in the round, a draft not (mergesInRound). A request
// for changes on any rejects the round; else a stuck one, the own first, makes it stuck; else an
// open one keeps it open; else it is approved. The round stands at the review step, or since S3 at
// its review step's rerun at its merge (roundStands).
func reviewRound(s State, t Task, row Row, at core.Time) round {
	if !roundStands(t) {
		return round{}
	}
	var own *PullRequest
	if s.PullRequest.State != "" {
		pr := s.PullRequest
		own = &pr
	}
	r := pullRound(at, row, row.Decision, own, true, t.Forward)
	if r.outcome == roundRejected || !worksLinks(t) {
		return r
	}
	for i := range s.Linked {
		other := s.Linked[i]
		if other.State != PullRequestOpen || !mergesInRound(other, false) {
			continue
		}
		o := pullRound(at, row, other.Decision, &other, false, Forward{})
		o.other = i + 1
		switch {
		case o.outcome == roundRejected:
			return o
		case o.outcome == roundStuck && r.outcome != roundStuck,
			o.outcome == roundOpen && r.outcome == roundApproved:
			r = o
		}
	}
	return r
}

// StuckReason is why the review round of task stands stuck in s at time at, the reason its
// review-stuck notice told the owner (the round's reason, reviewRound), and "" where the task has no
// round that stands stuck. It decides nothing: each restart of the reviewer tells it why, so it
// submits the decision rather than reviewing afresh, as the deleted engine's retry did: the engine's
// retry of a held stuck round (S6's RetryOrEscalate, no event of the core) through
// workflowcore's Events.StuckReason, and the core's own restarts, a retry and the re-owe after a
// lost worker, through restartWhy, on a state that holds the restarted task's pull request and
// links (RestartTask, which the loader reads them for).
func StuckReason(s State, task string, at core.Time) string {
	ti, ok := taskIndex(s.Tasks, task)
	if !ok {
		return ""
	}
	t := s.Tasks[ti]
	if r := reviewRound(s, t, rowAt(s.Rows, t.ID, t.At, Reviewer), at); r.outcome == roundStuck {
		return r.reason
	}
	return ""
}

// mergesInRound says whether pr merges in the review round of its task, the engine's rule
// (workflow's mergesInRound): a linked draft does not, so it neither blocks nor decides the round;
// the task's own pull request does, draft or not.
func mergesInRound(pr PullRequest, own bool) bool {
	return !pr.Draft || own
}

// worksLinks says whether t works the pull requests its issue links: the task whose line holds the
// merge, or the one task of a run with no plan rows.
func worksLinks(t Task) bool {
	return t.ID == "" || slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })
}

// pullRound is the round of one pull request pr (nil for none), judged on d and on row, the
// reviewer's row; own says whether pr is the task's own, and fwd is Dispatch's answer the task holds
// of its own pull request (Task.Forward), which an approval of an earlier head reads.
func pullRound(at core.Time, row Row, d ReviewDecision, pr *PullRequest, own bool, fwd Forward) round {
	completed := row.Commit != "" || row.Record != ""
	if d.State == DecisionChangesRequested {
		return round{outcome: roundRejected, body: d.Body}
	}
	if pr == nil {
		return round{}
	}
	switch {
	case d.State == DecisionApproved && approvalStands(*pr, own, fwd, d.Head):
		if d.Person {
			if !completed {
				return round{}
			}
			if own && row.Commit != d.Head {
				return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.Head, reason: personApprovalUnreadWords(row.Commit, d.Head, *pr)}
			}
		}
		switch pr.State {
		case PullRequestClosed:
			return round{}
		case PullRequestMerged:
			return round{outcome: roundApproved}
		}
		if !roundWaitsOnMergeState(d, *pr, own, fwd) {
			return round{outcome: roundApproved}
		}
		outcome := mergeOutcomeOf(*pr, at)
		if !outcome.told() {
			return round{}
		}
		return round{outcome: roundStuck, cause: stuckMergeState, head: pr.Head, state: pr.MergeState, hold: outcome.hold(),
			reason: stuckMergeStateWords(*pr, outcome)}
	case !completed:
		return round{}
	case d.State == "":
		return round{outcome: roundStuck, cause: stuckUndecided, head: pr.Head, reason: undecidedWords(d, *pr)}
	case approvalSetAside(*pr, own, fwd, d.Head):
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.Head, reason: setAsideWords(d.Head, *pr)}
	}
	return round{}
}

// A kept approval carries its own reviewed head to the head of the task's own pull request only
// where Dispatch answered that only merges of main lead from the one to the other (fwd, the task's
// Forward; readHead), not a different review.
func approvalStands(pr PullRequest, own bool, fwd Forward, reviewed string) bool {
	return reviewed != "" && (reviewed == pr.Head ||
		own && pr.Approval.Yes && reviewed == pr.Approval.Head && fwd == Forward{From: reviewed, To: pr.Head, Carries: true}) && !codeOnItsWay(pr)
}

// approvalSetAside says whether an approval of reviewed is set aside: it does not stand, no push
// is on its way (doc.go line 725), and it is no kept approval of the task's own open pull request that
// waits for Dispatch's answer of whether only merges of main lead from reviewed to its head
// (forwardOwed): that answer stands it or resets it (readHead).
func approvalSetAside(pr PullRequest, own bool, fwd Forward, reviewed string) bool {
	return reviewed != "" && !approvalStands(pr, own, fwd, reviewed) && !codeOnItsWay(pr) && !forwardOwed(pr, own, fwd, reviewed)
}

// forwardOwed says whether the kept approval of reviewed on pr, the task's own open pull request,
// waits for Dispatch's answer of whether only merges of main lead from reviewed to pr's head: no
// answer the task holds (fwd) names that pair.
func forwardOwed(pr PullRequest, own bool, fwd Forward, reviewed string) bool {
	return own && pr.State == PullRequestOpen && pr.Approval.Yes && reviewed == pr.Approval.Head && reviewed != pr.Head &&
		(fwd.From != reviewed || fwd.To != pr.Head)
}

// reviewRerun says whether the review step of t runs again in place at its merge (S3; LEGION,
// 2026-12-17 23:31Z, point 2): t stands at its merge and the first of its stale places is its review
// step's.
func reviewRerun(t Task) bool {
	return standing(t) == Merging && len(t.Reruns) > 0 && t.Reruns[0] == rolePlace(t, Reviewer)
}

// roundStands says whether the round of t stands: at its review step, or since S3 at its review
// step's rerun at its merge.
func roundStands(t Task) bool {
	return standing(t) == Reviewing || reviewRerun(t)
}

// roundHeld says whether t is held from its round's place: TaskHeld where, running there, its round
// would stand (roundStands). The engine counted a hold from reviewing as standing there
// (TaskScope.reviewRoundStands read standsAt, workflow/scope.go:158-161 at 3e5132c7), so a review
// given during the hold decides the held round, and the release's retry settles it (roundAfter;
// INFRA-6532 S3, commit B).
func roundHeld(t Task) bool {
	running := t
	running.State = TaskRunning
	return t.State == TaskHeld && roundStands(running)
}

// codeOnItsWay says whether a push the record holds leaves the head pr stands at, or names no head
// it replaced, its new head not arrived yet; a deletion of the branch names no code.
func codeOnItsWay(pr PullRequest) bool {
	return slices.ContainsFunc(pr.Pushes, func(p Push) bool {
		return p.SHA != noCommit && (p.Before == "" || p.Before == pr.Head)
	})
}

func conflictRound(pr PullRequest) bool {
	return pr.ConflictingHead != "" && pr.ConflictingHead == pr.Head
}

// roundWaitsOnMergeState says whether an approval d of pr's head waits on GitHub's merge state, read
// at the record's own read time; own says whether pr is the task's own, and fwd is the task's answer
// (approvalStands).
func roundWaitsOnMergeState(d ReviewDecision, pr PullRequest, own bool, fwd Forward) bool {
	return pr.State == PullRequestOpen && d.State == DecisionApproved && approvalStands(pr, own, fwd, d.Head) &&
		mergeOutcomeOf(pr, pr.StateReadAt) != mergeEndsRound && !conflictRound(pr)
}

// mergeOutcomeOf is what the merge state the record holds for pr's head comes to for an approved
// round at time at. The evidence beside a blocked or unknown state reads as unread unless the read
// that recorded the state wrote it.
func mergeOutcomeOf(pr PullRequest, at core.Time) mergeOutcome {
	switch {
	case pr.MergeState == MergeStateClean || pr.MergeState == MergeStateUnstable || pr.MergeState == MergeStateHasHooks:
		return mergeEndsRound
	case pr.MergeState == "", pr.ConflictRead != "" && pr.ConflictRead == pr.Head, pr.Checks == "":
		return mergeWaitsQuietly
	case pr.MergeState != MergeStateBlocked && pr.MergeState != MergeStateUnknown:
		return mergeWaitsTold
	}
	requests, read, checks, nulls, since := pr.ReviewRequests, pr.ReviewRequestsRead, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince
	if pr.EvidenceReadAt != pr.StateReadAt {
		requests, read, checks, nulls, since = 0, false, "", 0, 0
	}
	switch {
	case checks == HeadChecksRunning:
		return mergeWaitsQuietly
	case pr.Mergeability == MergeabilityUnknown && nullOutlived(nulls, since, pr.StateReadAt, at):
		return mergeWaitsToldNullMergeable
	case pr.MergeState == MergeStateUnknown, pr.Mergeability != MergeabilityMergeable, checks == "", !read:
		return mergeWaitsQuietly
	case requests > 0:
		return mergeWaitsToldReviewRequested
	}
	return mergeEndsRound
}

func nullOutlived(nulls int64, since, last, at core.Time) bool {
	if nulls < 1 || since == 0 {
		return false
	}
	return nulls >= 2 && last-since >= nullMergeableFloor || at-since >= nullMergeableTellAfter
}

// reviewedConflictingHead says whether row, the reviewer's, completed at the head pr stands at in a
// confirmed conflict with its base, with no decision.
func reviewedConflictingHead(row Row, pr PullRequest) bool {
	return pr.State == PullRequestOpen && conflictRound(pr) && row.Record != "" && row.Commit == pr.Head && row.Decision.State == ""
}

// settleRound settles the round of the task at ti on row, its review step's row, at time at; by
// names the fact that caused it, which a notice carries (INFRA-3570 spec v109, R27). A move it makes
// tells ended and ends the reviewer's run (worked). Each exit that moves no task opens the round at
// the reviewer's completion (roundOpens, LEGION 2026-12-17 23:07Z). S3 changes three things: a round
// stuck on any cause is told once for each head and cause (stuckRound, N2); a request for changes on
// work that is on main (onMain, LEGION 2026-12-18 00:51Z and 03:00Z) returns nothing, the reviewer is
// told once that the failure is main's (tellRejection, 22:48Z and 22:52Z), and at the reviewer's
// completion the step passes (N4, 23:05Z; R7: "its step passes"), while at any other fact nothing
// moves, as main's engine applied no such rejection; and the round of a review step that runs again
// at the merge ends there with no move of the task (point 2 of 23:31Z). At such a rerun "its step
// passes" means that run passes, so the rerun is read before the work on main (LEGION 2026-12-18
// 15:32Z): the rejected rerun on work already on main is rerunPassed, the reviewer is still told
// once that the failure is main's, the next stale step runs, and the merger is told only once every
// stale step passed again (R24's order; A8). A request for changes on a fact of GitHub that holds a
// passed input for a verifying (returnInput) holds the attester too, waiting for that verifying
// (heldInput, waitVerifying), as main's engine returnAttested does (#11141); at the reviewer's
// completion it waits for its attestation, as main's core does there.
func (st *stepping) settleRound(ti int, row Row, by string, at core.Time, carried Handoff, ended Notice, worked StepRecord) {
	t := st.s.Tasks[ti]
	r := reviewRound(st.s, t, row, at)
	switch r.outcome {
	case roundRejected:
		if onMain(t) {
			// The failure is main's. Outside the reviewer's completion nothing moves, as main's engine
			// applied no such rejection (2b8147d7 workflow/attestation.go:541-575): the reviewer is told
			// once, approves, then passes the step. At the completion the run passes: at a rerun that is
			// rerunPassed, the next stale step runs, and the merger is told once they all passed (LEGION
			// 2026-12-18 15:32Z); elsewhere the task moves on (N4).
			st.tellRejection(t, row, r.other, by)
			if by != byCompletion {
				return
			}
			if reviewRerun(t) {
				st.rerunPassed(ti, rolePlace(t, Reviewer), worked)
				return
			}
			st.moveOn(ti, carried, ended, worked)
			return
		}
		if !st.rejectedAttestation(t, row) {
			st.tellRejection(t, row, r.other, by)
			st.roundOpens(ti, by)
			return
		}
		if reviewRerun(t) {
			// Q2: the return leaves the merge, and the stale steps run again in order on the way back;
			// the request for changes already ended the approval (reviewOn, A5(d)).
			st.clearReruns(ti)
		}
		// A GitHub rejection can return work before the reviewer has a handoff to carry.
		if row.Commit == "" && row.Record == "" {
			carried = Handoff{}
		}
		st.returnWork(ti, 0, carried, r.body, ended, worked)
		if by != byCompletion && heldInput(st.s, ti) {
			st.waitVerifying(ti)
		}
	case roundApproved:
		if reviewRerun(t) {
			st.rerunPassed(ti, rolePlace(t, Reviewer), worked)
			return
		}
		if !st.approveAttestation(t, row) {
			st.roundOpens(ti, by)
			return
		}
		st.moveOnWithApproval(ti, carried, ended, worked, row.Decision.Head, st.s.PullRequest.Number)
	case roundStuck:
		st.tellStuck(t, row, r, by)
		st.roundOpens(ti, by)
	default:
		st.roundOpens(ti, by)
	}
}

// heldInput says whether an input the step of the task at index ti failed at its entry and join
// attempt (failedInputs) stands passed and waits for a verifying while a task verifies: the hold
// returnInput puts on each input it would return then.
func heldInput(s State, ti int) bool {
	t := s.Tasks[ti]
	step, ok := stepAt(t, t.At)
	if !ok || !aTaskVerifies(s.Tasks) {
		return false
	}
	entry, _ := entryRun(s.Runs, t.ID, t.At, step.Role)
	return slices.ContainsFunc(failedInputs(s, t, t.At, entry.Entry), func(id string) bool {
		input, _ := taskOf(s.Tasks, id)
		return input.State == TaskPassed && input.Wait == WaitVerifying
	})
}

// Only a completion can open a round; other events settle the episode it opened.
func (st *stepping) roundOpens(ti int, by string) {
	if by == byCompletion {
		st.openRound(ti)
	}
}

const byDeferredReviewExpired = "the wait for a merge-state answer expired"

// deferredReviewExpired is the expiry of the wait for GitHub's merge state that t's reviewer's row
// holds on pr (CauseDeferredReviewExpired). The engine's timer names the wait by the task, and by the
// pull request at the head the wait is of; the row's completion names the rest (deferredFor). Where
// the row holds that wait, the expiry ends it (withoutDeferred), wherever the task stands: the
// engine spends the expiry's key, so no later expiry reaches the wait. It then tells the owner why
// the round stands stuck, where it stands so (stuckRound, where an owed merge forward of the
// conflicting head takes the notice's place, and tellStuckMergeState), and moves no task. An expiry
// of a wait the row no longer holds, which an answer of GitHub's or a completion already ended or
// replaced, decides nothing, and a lingering tree leaves the wait pending.
func (st *stepping) deferredReviewExpired(t Task, pr PullRequest, at core.Time) {
	row := rowAt(st.s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	if st.s.Lingers || !deferredFor(row, pr) {
		return
	}
	row = withoutDeferred(row)
	st.s.Rows = putRow(st.s.Rows, row)
	if r := reviewRound(st.s, t, row, at); r.outcome == roundStuck {
		st.tellStuck(t, row, r, byDeferredReviewExpired)
	}
}

func (st *stepping) tellStuck(t Task, row Row, r round, by string) {
	if r.cause == stuckMergeState {
		st.tellStuckMergeState(t, row, r, by)
	} else {
		st.stuckRound(t, row, r, by)
	}
}

// stuckRound is settleRound's round stuck other than on the merge state (doc.go): a review deferred
// or owed a merge forward waits; else the owner hears the review is stuck, once for each head and
// cause, by a mark on the decision it is stuck on (N2; INFRA-3570 spec v109, R27, "A stuck round"),
// with the summary of the fact that caused it (by). The reviewer's own answer (byAnswer) tells each
// time it leaves the round stuck, and no deferral or owed merge forward holds it back (the engine's
// reviewersAnswer).
func (st *stepping) stuckRound(t Task, row Row, r round, by string) {
	answered := by == byAnswer
	stuck, has := st.s.PullRequest, st.s.PullRequest.State != ""
	if r.other > 0 {
		stuck, has = st.s.Linked[r.other-1], true
	}
	if r.cause == stuckUndecided && has && !answered {
		if row.Decision.Deferred != (DeferredStuck{}) {
			if deferredFor(row, stuck) {
				return
			}
			st.s.Rows = putRow(st.s.Rows, withoutDeferred(row))
		}
		if reviewedConflictingHead(row, stuck) && owedMergeForward(st.s, stuck, Reviewing) {
			return
		}
	}
	word := stuckWord(r)
	row = rowAt(st.s.Rows, row.Task, row.Place, row.Role)
	d := row.Decision
	if r.other > 0 {
		d = st.s.Linked[r.other-1].Decision
	}
	if !answered && slices.Contains(d.Stuck, word) {
		return
	}
	if !slices.Contains(d.Stuck, word) {
		d.Stuck = append(slices.Clone(d.Stuck), word)
	}
	if r.other > 0 {
		linked := slices.Clone(st.s.Linked)
		linked[r.other-1].Decision = d
		st.s.Linked = linked
	} else {
		row.Decision = d
		st.s.Rows = putRow(st.s.Rows, row)
	}
	topic := ""
	if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
		topic = roleTopicPrefix + reviewer
	}
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID, Place: t.At,
		Summary: by, Why: r.reason, Topic: topic}})
}

// stuckWord is the word of a stuck round's cause and head in its told mark (N2; INFRA-3570 spec
// v109, R27, "A stuck round": "Legion tells the owner once for each head and cause").
func stuckWord(r round) string {
	cause := "merge-state"
	switch r.cause {
	case stuckUndecided:
		cause = "undecided"
	case stuckApprovedOtherCode:
		cause = "other-code"
	}
	return cause + "@" + r.head
}

// openRound asks the table to time an unanswered review round that does not wait on GitHub.
func (st *stepping) openRound(ti int) {
	t := st.s.Tasks[ti]
	if !roundRuns(st.s, t) {
		return
	}
	t.Round = int64(st.s.LastEffect + 1)
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: ObligationRound, Subject: RoundSubject(st.s.Issue, t.ID),
		Episode: t.Round, Owner: st.s.Owner, WorkLimit: core.StartBound}})
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

// roundRuns says whether t's round obligation may stand open (INFRA-6532 spec R7, revised
// 2026-12-19; the copy's guard of openRound, which endRound negates): t runs, waits for nothing and
// is owed to no one, its round stands, and it does not wait on GitHub's merge state.
func roundRuns(s State, t Task) bool {
	return t.State == TaskRunning && t.Wait == "" && !slices.ContainsFunc(s.Owed, func(o Owed) bool { return o.Task == t.ID }) &&
		roundStands(t) && !roundWaits(s, t)
}

// RoundSubject identifies a task's review round in the obligation table.
func RoundSubject(issue, task string) string {
	return issue + "/" + task + "/" + Reviewer + "/" + ObligationRound
}

// endRound withdraws an episode that no longer stands, including a wait on GitHub.
func (st *stepping) endRound(ti int) {
	if t := st.s.Tasks[ti]; t.Round != 0 && !roundRuns(st.s, t) {
		st.mootRound(ti)
	}
}

// mootRound moots the open round obligation of the task at ti, and the task keeps no episode.
func (st *stepping) mootRound(ti int) {
	t := st.s.Tasks[ti]
	st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: ObligationRound, Subject: RoundSubject(st.s.Issue, t.ID), Episode: t.Round,
		By: core.NoLongerWanted}})
	t.Round = 0
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

// clearRound frees the task to open another episode and returns the one the report answered.
func (st *stepping) clearRound(ti int) int64 {
	t := st.s.Tasks[ti]
	if t.Round == 0 {
		return 0
	}
	episode := t.Round
	t.Round = 0
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	return episode
}

// roundWaits says whether the round of t waits on GitHub (N1, LEGION 2026-12-17 23:05Z; INFRA-3570
// spec v109, R27, "The wait on GitHub"): a report at a conflicting head defers its notice to
// GitHub's merge state (the core's rule 17), or an approval of a pull request of the round waits on
// its merge state (approvalWaits).
func roundWaits(s State, t Task) bool {
	row := rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	return roundStands(t) &&
		(s.PullRequest.State != "" && deferredFor(row, s.PullRequest) ||
			approvalWaits(t, row, s.PullRequest, true) ||
			slices.ContainsFunc(s.Linked, func(pr PullRequest) bool { return approvalWaits(t, row, pr, false) }))
}

// approvalWaits says whether an approval of pr, a pull request of the round of t, waits on GitHub's
// merge state (roundWaitsOnMergeState), judged on the decision of pr's round (roundDecision).
func approvalWaits(t Task, row Row, pr PullRequest, own bool) bool {
	d, member := roundDecision(t, row, pr, own)
	return member && roundWaitsOnMergeState(d, pr, own, t.Forward)
}

// approvalReads says whether GitHub's next answer about pr's head can end the round of t on an
// approval: pr is open and a member of the round, its round's approval stands (approvalStands, an
// approval a forward merge carried among them; roundDecision), and the record holds no confirmed
// conflict at the head, which decides the round whatever GitHub answers (conflictRound). It reads
// no merge state, as approvalWaits does: a CI settlement that concludes the head's last check can
// turn the state the record holds into one the round ends on, and a settlement moves no round, so
// GitHub's next answer is the fact that ends it.
func approvalReads(t Task, row Row, pr PullRequest, own bool) bool {
	d, member := roundDecision(t, row, pr, own)
	return member && pr.State == PullRequestOpen && d.State == DecisionApproved && approvalStands(pr, own, t.Forward, d.Head) && !conflictRound(pr)
}

// roundDecision is the decision an approval of pr is judged on in the round of t, and whether pr is
// a member of that round: the task's own where own, judged on row, the reviewer's row, where the
// record holds it; else a linked one, judged on its own decision, where t works the links
// (worksLinks) and pr is open and merges in the round (mergesInRound).
func roundDecision(t Task, row Row, pr PullRequest, own bool) (ReviewDecision, bool) {
	if own {
		return row.Decision, pr.State != ""
	}
	return pr.Decision, worksLinks(t) && pr.State == PullRequestOpen && mergesInRound(pr, false)
}

// RoundWaitsOnMergeState says whether the review round of task stands in s (roundStands) and waits
// on GitHub's merge state for the pull request pr names: an approval of it stands, an approval a
// forward merge carried among them (approvalStands), and the merge state the record holds for its
// head does not end the round (approvalWaits). pr is the task's own pull request
// (State.OwnsPullRequest) or one of its linked ones; a pull request the round does not hold waits on
// nothing. The state serves the round's mergeWait where it holds (projection's mergeWaitView). It
// decides nothing.
func RoundWaitsOnMergeState(s State, task string, pr PullRequestKey) bool {
	return roundAsks(s, task, pr, approvalWaits)
}

// RoundReadOwed says whether the review round of task stands in s (roundStands) on an approval of
// the pull request pr names that GitHub's next answer about its head can end (approvalReads),
// whatever merge state the record holds: the read of GitHub's merge state the engine asks for that
// round (the engine's mergeStateOwed). It holds wherever RoundWaitsOnMergeState does, and also where
// the state the record holds would end the round that no event has moved yet. It decides nothing.
func RoundReadOwed(s State, task string, pr PullRequestKey) bool {
	return roundAsks(s, task, pr, approvalReads)
}

// roundAsks is judge over the review round of task in s and the pull request key names, the task's
// own (State.OwnsPullRequest) or one of its linked ones (linkedIndex): false where the task is not in
// s, its round does not stand (roundStands), or the round holds no such pull request.
func roundAsks(s State, task string, key PullRequestKey, judge func(t Task, row Row, pr PullRequest, own bool) bool) bool {
	ti, ok := taskIndex(s.Tasks, task)
	if !ok || !roundStands(s.Tasks[ti]) {
		return false
	}
	t := s.Tasks[ti]
	row := rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	if s.OwnsPullRequest(PullRequest{Repo: key.Repo, Number: key.Number}) {
		return judge(t, row, s.PullRequest, true)
	}
	if li, ok := linkedIndex(s.Linked, key.Repo, key.Number); ok {
		return judge(t, row, s.Linked[li], false)
	}
	return false
}

// approveAttestation records what the approval attests of the work the round's step reads, and says
// whether the round may move on: a step that attests nothing may; else the approval must name a head
// and its task wait for nothing, and each input must be passed at a head the approval read — the
// head itself, the head the task's join took for it, or a read of this entry and join attempt
// recorded at that pair — and none of them failed at this entry and attempt. Each input it reads is
// recorded passed, attested by the approval's handoff record.
func (st *stepping) approveAttestation(t Task, row Row) bool {
	inputs := attestedInputs(st.s, t, t.At)
	if len(inputs) == 0 {
		return true
	}
	head := row.Decision.Head
	if head == "" || t.Wait != "" {
		return false
	}
	entry, _ := entryRun(st.s.Runs, t.ID, rolePlace(t, Reviewer), Reviewer)
	var approvals []Attestation
	for _, id := range inputs {
		input, _ := taskOf(st.s.Tasks, id)
		a, read := evidenceOf(st.s.Evidence, id, t.ID, t.At)
		of := a.Entry == entry.Entry && a.Attempt == t.JoinAttempt
		if read && of && a.Verdict == VerdictFail {
			return false
		}
		read = read && of && a.SourceHead == input.PassedHead && a.ReadHead == head && a.Verdict == VerdictRead
		constructed := head == input.PassedHead || t.JoinedHead == head && headOf(t.JoinedInputs, id) == input.PassedHead
		if input.PassedHead == "" || id != t.ID && !stepsPassed(input) || !constructed && !read {
			return false
		}
		approvals = append(approvals, Attestation{Task: id, Attester: t.ID, Position: t.At, Entry: entry.Entry,
			Attempt: t.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: VerdictPass, Report: row.Record})
	}
	for _, a := range approvals {
		st.s.Evidence = putAttestation(st.s.Evidence, a)
	}
	return true
}

// rejectedAttestation says whether a request for changes returns the work. A task whose own pull
// request merged to main returns nothing: no step changes it except to close it, and its own pull
// request alone decides that its work is on main, so no rejection returns it, a linked pull request's
// included. A task that implements its own work, or a step that attests nothing, returns as any
// other. Else the failure must name the inputs it failed — evidence of this entry and join attempt,
// read at the head the decision was given at and of the input's passed head — or, where the step
// attests one input alone and the decision read a head that input's work is at, that input is
// recorded failed; where every input it fails is on main by its own pull request the failure is
// main's (onMainFailure), and no fail is written. A completion that names no input of a step that
// attests several is refused before the round (rule 14c), so no completion reaches the engine's ask
// to name them, which only the review event sends. It writes only evidence; what a rejection that
// returns nothing tells the reviewer is rejectionTell's.
func (st *stepping) rejectedAttestation(t Task, row Row) bool {
	if onMain(t) {
		return false
	}
	if implements(t) {
		return true
	}
	inputs := attestedInputs(st.s, t, t.At)
	if len(inputs) == 0 {
		return true
	}
	entry, _ := entryRun(st.s.Runs, t.ID, rolePlace(t, Reviewer), Reviewer)
	decided := decisionHeld(row.Decision)
	if failed := failedInputs(st.s, t, t.At, entry.Entry); len(failed) > 0 && decided {
		for _, id := range failed {
			a, _ := evidenceOf(st.s.Evidence, id, t.ID, t.At)
			input, _ := taskOf(st.s.Tasks, id)
			if a.ReadHead != row.Decision.Head || a.SourceHead != input.PassedHead {
				return false
			}
		}
		return !onMainFailure(st.s, failed)
	}
	if len(inputs) != 1 || !decided {
		return false
	}
	input, _ := taskOf(st.s.Tasks, inputs[0])
	head := row.Decision.Head
	if input.PassedHead == "" || !(head == input.PassedHead || t.JoinedHead == head && headOf(t.JoinedInputs, input.ID) == input.PassedHead) {
		return false
	}
	if onMainFailure(st.s, []string{input.ID}) {
		return false
	}
	st.s.Evidence = putAttestation(st.s.Evidence, Attestation{Task: input.ID, Attester: t.ID, Position: t.At, Entry: entry.Entry,
		Attempt: t.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: VerdictFail, Report: row.Record})
	return true
}

// rejectionTell is what a rejection of t's round that returns nothing tells t's reviewer, other the
// round's linked pull request (round.other, 0 for t's own): the kind of its told record, the tasks it
// names, and whether it tells at all: t's own pull request merged to main, or every task the
// rejection fails is on main by its own pull request, tells that the failure is main's, naming those
// tasks; a linked pull request's rejection where t's own row holds no decision tells that it names
// no task. As the engine's rejectedAttestation did, where the reviewer's row holds a decision, no
// input failed and the round reads other than exactly one input, it asks the reviewer to name the
// failed inputs (ToldFailureClarification, naming the inputs the round reads). Anything else tells
// nothing.
func rejectionTell(s State, t Task, row Row, other int) (string, []string, bool) {
	if onMain(t) {
		return ToldFailureOnMain, []string{t.ID}, true
	}
	if implements(t) {
		return "", nil, false
	}
	inputs := attestedInputs(s, t, t.At)
	if len(inputs) == 0 {
		return "", nil, false
	}
	entry, _ := entryRun(s.Runs, t.ID, rolePlace(t, Reviewer), Reviewer)
	decided := decisionHeld(row.Decision)
	failed := failedInputs(s, t, t.At, entry.Entry)
	switch {
	case len(failed) > 0 && decided:
		if onMainFailure(s, failed) {
			return ToldFailureOnMain, failed, true
		}
		return "", nil, false
	case !decided && other > 0:
		return ToldLinkedUndecided, nil, true
	case decided && len(inputs) != 1:
		return ToldFailureClarification, inputs, true
	case len(inputs) == 1 && decided && onMainFailure(s, inputs):
		return ToldFailureOnMain, inputs, true
	}
	return "", nil, false
}

// tellRejection tells t's reviewer once what rejectionTell says of a rejection of t's round that
// returns nothing; by names the fact that settles the round (settleRound's by). At the reviewer's
// completion it tells as main's core does (2b8147d7 core/workflow/review.go:518-552): a role message
// of the failure on main or of the undecided linked pull request, and no clarification. At any other
// fact (a review, or the round's re-ask at a pull-request fact) it tells what main's engine told
// there, which S3 deletes (2b8147d7 workflow/attestation.go:541-575 rejectionReturnsWork and 757-776
// clarifyAttestationFailure): the failure on main and the clarification as a prompt to the
// reviewer's claim (EffectTell, carried as a cap prompt), and the undecided linked pull request as
// the core's role message, which main's engine never told.
func (st *stepping) tellRejection(t Task, row Row, other int, by string) {
	kind, failed, tells := rejectionTell(st.s, t, row, other)
	if !tells {
		return
	}
	if kind == ToldFailureClarification {
		if by != byCompletion {
			st.tellClarification(t, row, failed)
		}
		return
	}
	st.tellReviewerOnce(t, row, other, kind, kind == ToldFailureOnMain && by != byCompletion, func(pull, head string) string {
		if kind == ToldLinkedUndecided {
			return linkedUndecidedWords(pull, head, t.ID)
		}
		return failureOnMainWords(pull, head, t.ID, failed)
	})
}

// clarificationWords is the engine's words of the clarification it asked a reviewer for
// (clarifyAttestationFailure at 3e5132c7, workflow/attestation.go:663-665): the review of task at head
// requested changes, the round reads inputs, and no input returned.
func clarificationWords(task, head string, inputs []string) string {
	return fmt.Sprintf("Your review of task %s at head %s requested changes. It reads implementation tasks %v. ", task, head, inputs) +
		"Complete the review with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. " +
		"No input returned because the failure identifies no tasks."
}

// tellClarification is the engine's clarifyAttestationFailure (3e5132c7,
// workflow/attestation.go:649-667): it asks t's reviewer once to complete the review naming every
// failed input of the round, which reads inputs (clarificationWords). Its told record is of kind
// ToldFailureClarification, keyed on the issue, its generation, t, the entry of t's reviewer run, t's
// join attempt and the head of the reviewer row's decision, and a second rejection with the same key
// tells nothing. The prompt goes to the reviewer's claim, as the engine's cap prompt did (EffectTell),
// where the issue's key is an issue key.
func (st *stepping) tellClarification(t Task, row Row, inputs []string) {
	entry, _ := entryRun(st.s.Runs, t.ID, rolePlace(t, Reviewer), Reviewer)
	told := Told{Kind: ToldFailureClarification, Key: fmt.Sprintf("%s:%d:%s:%d:%d:%s", st.s.Issue, st.s.Generation, t.ID, entry.Entry,
		t.JoinAttempt, row.Decision.Head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
		st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: reviewer, Role: Reviewer, Task: t.ID, Why: clarificationWords(t.ID, row.Decision.Head, inputs)}})
	}
}

// tellReviewerOnce tells t's reviewer once what words says of the rejected pull request and head
// (rejectedPull): the told record of kind is keyed on the issue, its generation, t, the entry of t's
// reviewer run, t's join attempt, the pull request and the head, and a second rejection with the same
// key tells nothing. The words go to the reviewer's claim, where the issue's key is an issue key: as
// a prompt (EffectTell, main's engine's cap prompt) where prompt, else as a role message, where
// tellStuckMergeState's goes.
func (st *stepping) tellReviewerOnce(t Task, row Row, other int, kind string, prompt bool, words func(pull, head string) string) {
	pull, head := rejectedPull(st.s, t, row, other)
	entry, _ := entryRun(st.s.Runs, t.ID, rolePlace(t, Reviewer), Reviewer)
	told := Told{Kind: kind, Key: fmt.Sprintf("%s:%d:%s:%d:%d:%s:%s", st.s.Issue, st.s.Generation, t.ID, entry.Entry, t.JoinAttempt, pull, head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	reviewer := reviewerClaim(st.s, t)
	if reviewer == "" || !isIssueKey(st.s.Issue) {
		return
	}
	if prompt {
		st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: reviewer, Role: Reviewer, Task: t.ID, Why: words(pull, head)}})
		return
	}
	st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: reviewer, Role: Reviewer, Body: words(pull, head)}})
}

// rejectedPull is the pull request a rejected round names and the head of the decision that rejected
// it: the linked pull request at other (round.other, from 1), at its own decision's head, else at its
// head; or, where other is 0, t's own, at the head of the reviewer row's decision.
func rejectedPull(s State, t Task, row Row, other int) (string, string) {
	if other > 0 {
		pr := s.Linked[other-1]
		head := pr.Decision.Head
		if head == "" {
			head = pr.Head
		}
		return prName(pr.Repo, pr.Number), head
	}
	return fmt.Sprintf("task %s's pull request", t.ID), row.Decision.Head
}

// deferredFor says whether the stuck notice row's decision defers is of pr as it stands and of the
// completion row holds.
func deferredFor(row Row, pr PullRequest) bool {
	waiting := row.Decision.Deferred
	return pr.State == PullRequestOpen && waiting.Repo == pr.Repo && waiting.Number == pr.Number && waiting.Head == pr.Head &&
		waiting.Record == row.Record && waiting.Version == row.Version
}

// withoutDeferred is row with its deferred notice dropped, and with no decision where the deferral
// was all it held beside its refusal and state; since S3 that empty decision keeps its told marks of
// the stuck causes (N2).
func withoutDeferred(row Row) Row {
	d := row.Decision
	d.Deferred = DeferredStuck{}
	if d.Refused == "" && d.State == "" {
		d = ReviewDecision{Stuck: d.Stuck}
	}
	row.Decision = d
	return row
}

// tellStuckMergeState tells the reviewer and the owner, once for each head and finding, of an
// approval whose head GitHub will not merge from, and marks the decision it is stuck on told. by is
// the notice's summary: the fact that caused it (S3; R27).
func (st *stepping) tellStuckMergeState(t Task, row Row, r round, by string) {
	d := row.Decision
	if r.other > 0 {
		d = st.s.Linked[r.other-1].Decision
	}
	finding := StuckTold{State: r.state}
	if r.hold != "" {
		finding = StuckTold{Hold: r.hold}
	}
	findings := toldFindings(d, r.head)
	if slices.Contains(findings, finding) {
		return
	}
	var topic string
	if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
		if by == byDeferredReviewExpired {
			topic = roleTopicPrefix + reviewer
		} else {
			st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: reviewer, Role: Reviewer, Body: stuckRoleMessageWords(r.reason)}})
		}
	}
	d.ToldHead, d.ToldState = r.head, r.state
	d.Told = append(slices.Clone(findings), finding)
	if r.other > 0 {
		linked := slices.Clone(st.s.Linked)
		linked[r.other-1].Decision = d
		st.s.Linked = linked
	} else {
		row.Decision = d
		st.s.Rows = putRow(st.s.Rows, row)
	}
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID, Place: t.At,
		Summary: by, Why: r.reason, Topic: topic}})
}

// toldFindings is every finding d was told for head: none for another head, the one state of a mark
// that holds no list, and its list otherwise.
func toldFindings(d ReviewDecision, head string) []StuckTold {
	switch {
	case d.ToldHead != head:
		return nil
	case len(d.Told) == 0 && d.ToldState != "":
		return []StuckTold{{State: d.ToldState}}
	}
	return d.Told
}

// reviewerClaim is the claim of the worker on t's reviewer step: its run's of the highest entry,
// else the claim its start runs under.
func reviewerClaim(s State, t Task) string {
	place := rolePlace(t, Reviewer)
	if run, ran := entryRun(s.Runs, t.ID, place, Reviewer); ran {
		return run.Claim
	}
	step, _ := stepAt(t, place)
	return step.Claim
}

// keepsOneCommit says whether a review step of role keeps one reviewed commit on its row rather than
// a history of each agent's: a role neither Legion's nor the plan's, which the deployment defines.
func keepsOneCommit(s State, role string) bool {
	return !isLegionRole(role) && !slices.Contains(s.PlanRoles, role)
}

func isLegionRole(role string) bool {
	switch role {
	case Architect, Planner, Implementer, Tester, Reviewer, Merger:
		return true
	}
	return false
}

// reviewHistory is the review history of row, the row of role on t, once a head row holds from
// before the history is credited: to the run of the highest entry at row's step place whose ended
// review is proven at that head, for a role the plan defines. A row with a history, with no head,
// of a role that keeps one commit or of Legion's own keeps the history it holds.
func reviewHistory(s State, t Task, row Row, role string) []ReviewRead {
	if len(row.Reviews) != 0 || row.ReviewedHead == "" || keepsOneCommit(s, role) || isLegionRole(row.Role) || !isStepPlace(t, row.Place) {
		return row.Reviews
	}
	var proven Run
	found := false
	for _, run := range s.Runs {
		if run.Task == row.Task && run.Place == row.Place && run.Role == row.Role && run.Given && run.Entry > 0 &&
			run.Reviewed == row.ReviewedHead && (!found || run.Entry > proven.Entry) {
			proven, found = run, true
		}
	}
	if !found {
		return nil
	}
	return []ReviewRead{{Claim: proven.Claim, Head: row.ReviewedHead, Entry: proven.Entry}}
}

// enteredRow is the row of step's role at t's place as a start of the step leaves it, and whether a
// row stands there: the row's completion and decision cleared, its claim and review history kept.
// For a role whose agents each keep a history, on an issue whose key names claims, a head the row
// holds from before the history is credited, and the row names the head of the entering claim's
// newest review on the task, "" where the row holds only other agents' history. A place with no
// row gains one only where that names a head or a history.
func enteredRow(s State, t Task, step LineStep) (Row, bool) {
	row, kept := rowOf(s.Rows, t.ID, t.At, step.Role)
	if kept {
		row = Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim, ReviewedHead: row.ReviewedHead, Reviews: row.Reviews}
	} else {
		row = Row{Task: t.ID, Place: t.At, Role: step.Role}
	}
	if !isIssueKey(s.Issue) || keepsOneCommit(s, step.Role) {
		return row, kept
	}
	row.Reviews = reviewHistory(s, t, row, step.Role)
	if step.Claim == "" || t.ID == "" {
		return row, kept || len(row.Reviews) != 0
	}
	var own ReviewRead
	newest := func(reads []ReviewRead) {
		for _, read := range reads {
			if read.Claim == step.Claim && read.Head != "" && (read.Entry > own.Entry || own.Head == "") {
				own = read
			}
		}
	}
	for _, other := range s.Rows {
		if other.Task == t.ID && other.Role == step.Role && other.Place != t.At {
			newest(reviewHistory(s, t, other, step.Role))
		}
	}
	newest(row.Reviews)
	if own.Head != "" && !slices.Contains(row.Reviews, own) {
		row.Reviews = put(row.Reviews, own, func(x, y ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
	}
	if own.Head != "" || len(row.Reviews) != 0 {
		row.ReviewedHead = own.Head
	}
	return row, kept || row.ReviewedHead != "" || len(row.Reviews) != 0
}

// rejoinedRow is row, the row of the step a rejoin enters (rejoinAttester), as the rejoin leaves it:
// as an entry leaves it (enteredRow), its completion and decision cleared and its claim and review
// history kept, but for the completion's time and verdict, the report's two fields the settle's
// rejoin of a waiting task reads (settleAttestations). The kept report so serves only as that rejoin's
// trigger: no round reads it as a report on the new join, and no decision from before the rejoin
// stays to decide that round. One decision stays: a person's approval on a row that holds only a
// kept completion (unreported), which waited for a report on the join this rejoin replaces; it stays
// held for the report of the new join.
func rejoinedRow(row Row) Row {
	out := Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim, Verdict: row.Verdict, Completed: row.Completed,
		ReviewedHead: row.ReviewedHead, Reviews: row.Reviews}
	if unreported(row) && row.Decision.State == DecisionApproved {
		out.Decision = row.Decision
	}
	return out
}

// unreported says whether row, a reviewer's row, holds only the completion a rejoin kept (rejoinedRow):
// a completion and no report (no Commit and no Record), and no reviewer's own approval to decide its
// round. A person's approval on it waits for a report on the current join. Another role's row is
// never unreported: a tester's completion with no Commit or Record still stands.
func unreported(row Row) bool {
	return row.Role == Reviewer && row.Completed != 0 && row.Commit == "" && row.Record == "" &&
		!(row.Decision.State == DecisionApproved && !row.Decision.Person)
}

// A new reviewer entry forgets linked decisions and their per-round notice marks.
func withoutLinkedDecisions(linked []PullRequest) []PullRequest {
	if !slices.ContainsFunc(linked, func(pr PullRequest) bool {
		d := pr.Decision
		return decisionHeld(d) || d.Review != 0 || d.Entry != 0 || d.Base != "" || d.Told != nil || d.Stuck != nil
	}) {
		return linked
	}
	out := slices.Clone(linked)
	for i := range out {
		out[i].Decision = ReviewDecision{}
	}
	return out
}

// clearRejoinedRound clears the round of step, at place of t's line, as the rejoin of t that enters
// it leaves it (rejoinAttester): each row of the step's role there is the rejoinedRow, and at a
// reviewer's step no linked pull request holds a decision, as at a reviewer's start
// (withoutLinkedDecisions). It writes nothing else.
func (st *stepping) clearRejoinedRound(t Task, place int64, step LineStep) {
	rows, cloned := st.s.Rows, false
	for i, row := range st.s.Rows {
		if row.Task == t.ID && row.Place == place && row.Role == step.Role {
			if !cloned {
				rows, cloned = slices.Clone(st.s.Rows), true
			}
			rows[i] = rejoinedRow(row)
		}
	}
	st.s.Rows = rows
	if step.Role == Reviewer {
		st.s.Linked = withoutLinkedDecisions(st.s.Linked)
	}
}

func decisionHeld(d ReviewDecision) bool {
	return d.State != "" || d.Head != "" || d.Body != "" || d.Person || d.Refused != "" || d.Deferred != (DeferredStuck{}) ||
		d.ToldHead != "" || d.ToldState != "" || len(d.Told) != 0
}

// isIssueKey says whether key is a Dispatch issue key: upper-case letters and digits, a letter
// first, a dash, and digits.
func isIssueKey(key string) bool {
	project, number, ok := cutLast(key, '-')
	if !ok || project == "" || number == "" || project[0] < 'A' || project[0] > 'Z' {
		return false
	}
	for _, c := range project {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	for _, c := range number {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func cutLast(s string, sep byte) (before, after string, ok bool) {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == sep {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}
