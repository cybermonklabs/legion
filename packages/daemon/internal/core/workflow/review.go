package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// ReviewDecision (including linked decisions) records the head the reviewer read.
// Review, Person and Refused are read from existing records but cannot supply a completion verdict.
// The stuck marks keep repeated observations from sending the same notice again.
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

func (r round) needsNewReview() bool {
	return r.cause == stuckApprovedOtherCode || r.other > 0 && r.cause == stuckUndecided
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

// A linked draft is not in the round even when its launch head carries a verdict.
func reviewRound(s State, t Task, row Row, at core.Time) round {
	if !roundStands(t) || !reviewRerunDecisionCurrent(s, t, row) {
		return round{}
	}
	var own *PullRequest
	if pr := s.PullRequest; pr.State != "" && taskOwnsApproval(t, pr) {
		own = &s.PullRequest
	}
	r := pullRound(at, row, row.Decision, own, true)
	// A configured review can read work with no pull request. It still reads any linked pull requests in its round.
	if s.PullRequest.State == "" && standing(t) == StepPhase && completionApproves(row, row.Commit) {
		r.outcome = roundApproved
	}
	if r.outcome == roundRejected || r.needsNewReview() || own != nil && codeOnItsWay(*own) || !worksLinks(t) {
		return r
	}
	entry, _ := entryRun(s.Runs, t.ID, row.Place, row.Role)
	for i := range s.Linked {
		pr := &s.Linked[i]
		if !linkedInRound(pr) {
			continue
		}
		next := pullRound(at, row, linkedRoundDecision(row, entry, pr), pr, false)
		next.other = i + 1
		if next.needsNewReview() && completionApproves(row, row.Commit) {
			return next
		}
		switch {
		case next.outcome == roundStuck && r.outcome != roundStuck,
			next.outcome == roundOpen && r.outcome == roundApproved:
			r = next
		}
	}
	return r
}

func worksLinks(t Task) bool {
	return t.ID == "" || slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })
}

func linkedInRound(pr *PullRequest) bool {
	return pr.State == PullRequestOpen && !pr.Draft
}

// A completion can write the reads it was given, not the heads a later observation holds.
func (st *stepping) recordLinkedReview(t Task, entry Run, decision ReviewDecision) {
	place, step, reviewing := currentReviewStep(t)
	if t.Wait == WaitVerifying || !reviewing || place != entry.Place || step.Role != entry.Role || !worksLinks(t) {
		return
	}
	linked := st.s.Linked
	cloned := false
	for _, read := range entry.LinkedPulls {
		i := slices.IndexFunc(linked, func(pr PullRequest) bool {
			return pr.Number == read.Number && strings.EqualFold(pr.Repo, read.Repo)
		})
		if i < 0 || read.Head == "" {
			continue
		}
		if !cloned {
			linked, cloned = slices.Clone(linked), true
		}
		linked[i].Decision = withToldOf(ReviewDecision{
			State: decision.State, Head: read.Head, Body: decision.Body, Entry: entry.Entry,
		}, linked[i].Decision)
	}
	st.s.Linked = linked
}

func linkedRoundDecision(row Row, entry Run, pr *PullRequest) ReviewDecision {
	d := pr.Decision
	if completionDecided(row, row.Decision) && d.Entry == row.Decision.Entry && d.Entry == entry.Entry &&
		d.State == row.Decision.State && d.Review == 0 && !d.Person && d.Head != "" &&
		slices.ContainsFunc(entry.LinkedPulls, func(read PullRead) bool {
			return read.Head == d.Head && read.Number == pr.Number && strings.EqualFold(read.Repo, pr.Repo)
		}) {
		return d
	}
	return ReviewDecision{}
}

func reviewRerunDecisionCurrent(s State, t Task, row Row) bool {
	if !reviewRerun(t) {
		return true
	}
	run, ok := entryRun(s.Runs, t.ID, row.Place, row.Role)
	return ok && row.Decision.Entry == run.Entry && rerunEntryRaised(s, t, row.Place, run)
}

// StuckReason lets retries explain what the round still waits for.
func StuckReason(s State, task string, at core.Time) string {
	ti, ok := taskIndex(s.Tasks, task)
	if !ok {
		return ""
	}
	t := s.Tasks[ti]
	if r := reviewRound(s, t, reviewRoundRow(s, t), at); r.outcome == roundStuck {
		return r.reason
	}
	return ""
}

// For a link, d has already passed linkedRoundDecision; the own PR uses its completion row.
func pullRound(at core.Time, row Row, d ReviewDecision, pr *PullRequest, own bool) round {
	completed := row.Completed != 0 && row.Commit != ""
	decided := d.State != ""
	if own {
		decided = completionDecided(row, d)
	}
	if decided && d.State == DecisionChangesRequested {
		return round{outcome: roundRejected, body: d.Body}
	}
	if pr == nil {
		return round{}
	}
	switch {
	case decided && d.State == DecisionApproved && approvalStands(*pr, own, d.Head):
		switch pr.State {
		case PullRequestClosed:
			return round{}
		case PullRequestMerged:
			return round{outcome: roundApproved}
		}
		if deferredFor(row, *pr) {
			return round{}
		}
		if !roundWaitsOnMergeState(d, *pr, own) {
			return round{outcome: roundApproved}
		}
		outcome := mergeOutcomeOf(*pr, at)
		if !outcome.told() {
			return round{}
		}
		return round{outcome: roundStuck, cause: stuckMergeState, head: pr.Head, state: pr.MergeState, hold: outcome.hold(),
			reason: stuckMergeStateWords(*pr, outcome)}
	case !completed || codeOnItsWay(*pr):
		return round{}
	case !decided:
		if !own {
			return round{outcome: roundStuck, cause: stuckUndecided, head: pr.Head, reason: linkedReadWords(*pr)}
		}
		return round{outcome: roundStuck, cause: stuckUndecided, head: pr.Head, reason: undecidedWords(*pr)}
	case approvalSetAside(*pr, own, d.Head):
		if !own {
			return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.Head, reason: linkedReadWords(*pr)}
		}
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.Head, reason: setAsideWords(d.Head, *pr)}
	}
	return round{}
}

func completionDecided(row Row, d ReviewDecision) bool {
	return row.Completed != 0 && row.Commit != "" && d.Head == row.Commit && d.Entry > 0 &&
		d.Review == 0 && !d.Person &&
		(row.Verdict == VerdictPass && d.State == DecisionApproved || row.Verdict == VerdictFail && d.State == DecisionChangesRequested)
}

// A kept approval can carry its own reviewed head through forward merges, not a different review.
func approvalStands(pr PullRequest, own bool, reviewed string) bool {
	return reviewed != "" && (own && pr.Approval.Yes && reviewed == pr.Approval.Head || !own && reviewed == pr.Head) && !codeOnItsWay(pr)
}

// While a push's head has not arrived, the reviewer cannot read it yet.
func approvalSetAside(pr PullRequest, own bool, reviewed string) bool {
	return reviewed != "" && !approvalStands(pr, own, reviewed) && !codeOnItsWay(pr)
}

func decidedHeadStands(s State, t Task, d ReviewDecision) bool {
	pr := s.PullRequest
	return pr.State == "" || pr.Head == "" || !taskOwnsApproval(t, pr) || pr.Head == d.Head ||
		d.State == DecisionApproved && pr.Approval.Yes && pr.Approval.Head == d.Head
}

func reviewStep(step LineStep) bool {
	return !step.Owner && step.Phase != Accepting && (step.Phase == Reviewing || step.Type == TypeReview)
}

func currentReviewStep(t Task) (int64, LineStep, bool) {
	place := t.At
	switch standing(t) {
	case Reviewing, StepPhase:
	case Merging:
		if len(t.Reruns) == 0 {
			return 0, LineStep{}, false
		}
		place = t.Reruns[0]
	default:
		return 0, LineStep{}, false
	}
	step, ok := stepAt(t, place)
	return place, step, ok && reviewStep(step)
}

func reviewRoundRow(s State, t Task) Row {
	place, step, _ := currentReviewStep(t)
	return rowAt(s.Rows, t.ID, place, step.Role)
}

func reviewRerun(t Task) bool {
	if standing(t) != Merging {
		return false
	}
	_, _, reviewing := currentReviewStep(t)
	return reviewing
}

// Verification holds both an ordinary review round and a review rerun at the merge.
func roundStands(t Task) bool {
	_, _, reviewing := currentReviewStep(t)
	return t.Wait != WaitVerifying && reviewing
}

// A held round can still receive pull request observations for when the task is released.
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
// at the record's own read time; own says whether pr is the task's own (approvalStands).
func roundWaitsOnMergeState(d ReviewDecision, pr PullRequest, own bool) bool {
	return pr.State == PullRequestOpen && d.State == DecisionApproved && approvalStands(pr, own, d.Head) &&
		(conflictRound(pr) || mergeOutcomeOf(pr, pr.StateReadAt) != mergeEndsRound)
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

// A confirmed conflict can prevent GitHub from running required checks at the reported head.
func reviewedConflictingHead(row Row, pr PullRequest) bool {
	return pr.State == PullRequestOpen && conflictRound(pr) && row.Record != "" && row.Commit == pr.Head &&
		row.Decision.State == DecisionApproved && row.Verdict == VerdictPass
}

// settleRound also runs on pull request observations, but only the completion that decided a
// round can give it an explicit return target.
func (st *stepping) settleRound(ti int, row Row, by string, at core.Time, carried Handoff, ended Notice, worked StepRecord, returnTo int64) {
	t := st.s.Tasks[ti]
	r := reviewRound(st.s, t, row, at)
	switch r.outcome {
	case roundRejected:
		if failed, merged := mergedReviewFailures(st.s, t, row); merged {
			if len(failed) == 0 {
				failed = []string{t.ID}
			}
			st.tellReviewFailureOnMain(t, row, failed)
			if by != byCompletion {
				return
			}
			worked.Result = ResultFailed
			if reviewRerun(t) {
				st.rerunPassed(ti, row.Place, worked)
				return
			}
			st.moveOn(ti, carried, ended, worked)
			return
		}
		if !st.rejectedAttestation(t, row) {
			if by != byCompletion && !implements(t) {
				inputs := attestedInputs(st.s, t, row.Place)
				if len(inputs) > 1 && len(failedInputs(st.s, t, row.Place, row.Decision.Entry)) == 0 {
					st.tellClarification(t, row, inputs)
				}
			}
			st.roundOpens(ti, by)
			return
		}
		if reviewRerun(t) {
			st.clearReruns(ti)
		}
		st.returnWork(ti, returnTo, carried, r.body, ended, worked)
		if heldInput(st.s, ti) {
			st.waitVerifying(ti)
		}
	case roundApproved:
		if !st.approveAttestation(t, row) {
			st.roundOpens(ti, by)
			return
		}
		if reviewRerun(t) {
			st.rerunPassed(ti, row.Place, worked)
			return
		}
		if row.Role != Reviewer && (!worksLinks(t) || st.s.PullRequest.State == "" || !taskOwnsApproval(t, st.s.PullRequest)) {
			st.moveOn(ti, carried, ended, worked)
			return
		}
		st.moveOnWithApproval(ti, carried, ended, worked, row.Decision.Head, st.s.PullRequest.Number)
	case roundStuck:
		if r.needsNewReview() && completionApproves(row, row.Commit) {
			st.restartReviewRound(ti, row, r.reason)
			return
		}
		st.tellStuck(t, row, r, by)
		st.roundOpens(ti, by)
	default:
		st.roundOpens(ti, by)
	}
}

func (st *stepping) restartReviewRound(ti int, row Row, reason string) {
	t := st.s.Tasks[ti]
	if pr := &st.s.PullRequest; taskOwnsApproval(t, *pr) && pr.Approval.Head == row.Decision.Head {
		pr.Approval = Approval{}
	}
	if reviewRerun(t) {
		st.oweRerun(ti)
		return
	}
	_, step, _ := currentReviewStep(t)
	st.rerunStart(t, step, claimOf(st.s, t, row.Place), reason)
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
	if st.s.Lingers || !taskOwnsApproval(t, pr) {
		return
	}
	i := slices.IndexFunc(st.s.Rows, func(row Row) bool {
		return row.Task == t.ID && row.Decision.Deferred != (DeferredStuck{}) && deferredFor(row, pr)
	})
	if i < 0 {
		return
	}
	row := withoutDeferred(st.s.Rows[i])
	st.s.Rows = putRow(st.s.Rows, row)
	place, step, reviewing := currentReviewStep(t)
	if !reviewing || row.Place != place || row.Role != step.Role || owedMergeForward(st.s, pr, Reviewing) {
		return
	}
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

// An outstanding merge-forward or merge-state read already explains why the round waits.
func (st *stepping) stuckRound(t Task, row Row, r round, by string) {
	if stuck := st.s.PullRequest; r.other == 0 && r.cause == stuckUndecided && stuck.State != "" {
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
	if slices.Contains(d.Stuck, word) {
		return
	}
	d.Stuck = append(slices.Clone(d.Stuck), word)
	if r.other > 0 {
		linked := slices.Clone(st.s.Linked)
		linked[r.other-1].Decision = d
		st.s.Linked = linked
	} else {
		row.Decision = d
		st.s.Rows = putRow(st.s.Rows, row)
	}
	topic := ""
	if reviewer := reviewerClaim(st.s, t); !r.needsNewReview() && reviewer != "" && isIssueKey(st.s.Issue) {
		topic = roleTopicPrefix + reviewer
	}
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID, Place: t.At,
		Summary: by, Why: r.reason, Topic: topic}})
}

// The notice is once per cause and head even when GitHub sends repeated observations.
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

func roundWaits(s State, t Task) bool {
	pr := s.PullRequest
	own := pr.State != "" && taskOwnsApproval(t, pr)
	if !own && len(s.Linked) == 0 {
		return false
	}
	row := reviewRoundRow(s, t)
	if !roundStands(t) || !reviewRerunDecisionCurrent(s, t, row) {
		return false
	}
	if own && (deferredFor(row, pr) || completionDecided(row, row.Decision) && roundWaitsOnMergeState(row.Decision, pr, true)) {
		return true
	}
	if len(s.Linked) == 0 || !worksLinks(t) {
		return false
	}
	entry, _ := entryRun(s.Runs, t.ID, row.Place, row.Role)
	for i := range s.Linked {
		pr := &s.Linked[i]
		if linkedInRound(pr) && roundWaitsOnMergeState(linkedRoundDecision(row, entry, pr), *pr, false) {
			return true
		}
	}
	return false
}

// RoundWaitsOnMergeState reports whether the next merge-state answer is needed to settle the approval.
func RoundWaitsOnMergeState(s State, task string, pr PullRequestKey) bool {
	return roundAsks(s, task, pr, true)
}

// RoundReadOwed also covers a CI settlement that makes the stored state sufficient, because only
// the merge-state event can move the round.
func RoundReadOwed(s State, task string, pr PullRequestKey) bool {
	return roundAsks(s, task, pr, false)
}

func roundAsks(s State, task string, key PullRequestKey, waitsOnly bool) bool {
	ti, ok := taskIndex(s.Tasks, task)
	if !ok || !roundStands(s.Tasks[ti]) {
		return false
	}
	t := s.Tasks[ti]
	row := reviewRoundRow(s, t)
	if !reviewRerunDecisionCurrent(s, t, row) {
		return false
	}
	pr := &s.PullRequest
	own := taskOwnsApproval(t, *pr) && s.OwnsPullRequest(PullRequest{Repo: key.Repo, Number: key.Number})
	d := row.Decision
	if own {
		if !completionDecided(row, d) {
			return false
		}
	} else {
		li, ok := linkedIndex(s.Linked, key.Repo, key.Number)
		if !ok || !worksLinks(t) || !linkedInRound(&s.Linked[li]) {
			return false
		}
		pr = &s.Linked[li]
		entry, _ := entryRun(s.Runs, t.ID, row.Place, row.Role)
		d = linkedRoundDecision(row, entry, pr)
	}
	return pr.State == PullRequestOpen && d.State == DecisionApproved && approvalStands(*pr, own, d.Head) &&
		!conflictRound(*pr) && (!waitsOnly || roundWaitsOnMergeState(d, *pr, own))
}

// approveAttestation records what the approval attests of the work the round's step reads, and says
// whether the round may move on: a step that attests nothing may; else the approval must name a head
// and its task wait for nothing, and each input must be passed at a head the approval read — the
// head itself, the head the task's join took for it, or a read of this entry and join attempt
// recorded at that pair — and none of them failed at this entry and attempt. Each input it reads is
// recorded passed, attested by the approval's handoff record.
func (st *stepping) approveAttestation(t Task, row Row) bool {
	place := t.At
	if reviewRerun(t) {
		place = row.Place
	}
	inputs := attestedInputs(st.s, t, place)
	if len(inputs) == 0 {
		return true
	}
	head := row.Decision.Head
	if head == "" || t.Wait != "" {
		return false
	}
	_, step, _ := currentReviewStep(t)
	entry, _ := entryRun(st.s.Runs, t.ID, place, step.Role)
	var approvals []Attestation
	for _, id := range inputs {
		input, _ := taskOf(st.s.Tasks, id)
		a, read := evidenceOf(st.s.Evidence, id, t.ID, place)
		of := a.Entry == entry.Entry && a.Attempt == t.JoinAttempt
		if read && of && a.Verdict == VerdictFail {
			return false
		}
		read = read && of && a.SourceHead == input.PassedHead && a.ReadHead == head && a.Verdict == VerdictRead
		constructed := head == input.PassedHead || t.JoinedHead == head && headOf(t.JoinedInputs, id) == input.PassedHead
		if input.PassedHead == "" || id != t.ID && !stepsPassed(input) || !constructed && !read {
			return false
		}
		stepID := entry.StepID
		if read {
			// A launch on a different profile can create another run of the same entry.
			stepID = a.StepID
		}
		approvals = append(approvals, Attestation{Task: id, Attester: t.ID, Position: place, Entry: entry.Entry, StepID: stepID,
			Attempt: t.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: VerdictPass, Report: row.Record})
	}
	for _, a := range approvals {
		st.s.Evidence = putAttestation(st.s.Evidence, a)
	}
	return true
}

// A rejection cannot return an input using evidence from another read or an earlier join.
func (st *stepping) rejectedAttestation(t Task, row Row) bool {
	if implements(t) {
		return true
	}
	inputs := attestedInputs(st.s, t, row.Place)
	if len(inputs) == 0 {
		return true
	}
	entry, _ := entryRun(st.s.Runs, t.ID, row.Place, row.Role)
	decided := decisionHeld(row.Decision)
	if failed := failedInputs(st.s, t, row.Place, entry.Entry); len(failed) > 0 && decided {
		for _, id := range failed {
			a, _ := evidenceOf(st.s.Evidence, id, t.ID, row.Place)
			input, _ := taskOf(st.s.Tasks, id)
			if a.ReadHead != row.Decision.Head || a.SourceHead != input.PassedHead {
				return false
			}
		}
		return true
	}
	if len(inputs) != 1 || !decided {
		return false
	}
	input, _ := taskOf(st.s.Tasks, inputs[0])
	head := row.Decision.Head
	if input.PassedHead == "" || !(head == input.PassedHead || t.JoinedHead == head && headOf(t.JoinedInputs, input.ID) == input.PassedHead) {
		return false
	}
	st.s.Evidence = putAttestation(st.s.Evidence, Attestation{Task: input.ID, Attester: t.ID, Position: row.Place, Entry: entry.Entry, StepID: entry.StepID,
		Attempt: t.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: VerdictFail, Report: row.Record})
	return true
}

const NoticeReviewFailureOnMain = "review-failure-on-main"

type ReviewFailure struct {
	Pull        PullRead
	FailedTasks []string
}

func (st *stepping) tellReviewFailureOnMain(t Task, row Row, failed []string) {
	pull, head := fmt.Sprintf("task %s's pull request", t.ID), row.Decision.Head
	entry, _ := entryRun(st.s.Runs, t.ID, row.Place, row.Role)
	told := Told{Kind: ToldFailureOnMain, Key: fmt.Sprintf("%s:%d:%s:%d:%d:%s:%s", st.s.Issue, st.s.Generation, t.ID, entry.Entry, t.JoinAttempt, pull, head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	pr := PullRead{Repo: t.PullRepo, Number: t.PullNumber, Head: head}
	if own := st.s.PullRequest; own.State != "" && taskOwnsApproval(t, own) {
		pr.Repo, pr.Number = own.Repo, own.Number
	}
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{
		To: st.s.Owner, Kind: NoticeReviewFailureOnMain, Task: t.ID, Place: row.Place, Role: row.Role,
		Why: architectReviewFailureWords(t.ID, pr, failed), ReviewFailure: &ReviewFailure{Pull: pr, FailedTasks: failed},
	}})
	reviewer := reviewerClaim(st.s, t)
	if reviewer == "" || !isIssueKey(st.s.Issue) {
		return
	}
	st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: reviewer, Role: row.Role, Body: failureOnMainWords(pull, head, t.ID, failed)}})
}

// A clarification names the missing inputs; it cannot change a completion already accepted.
func clarificationWords(task, head string, inputs []string) string {
	return fmt.Sprintf("Your review of task %s at head %s requested changes without identifying which implementation tasks failed. Nothing was sent back. The review covered %v.", task, head, inputs)
}

// The reviewer can get the same clarification from several pull request observations.
func (st *stepping) tellClarification(t Task, row Row, inputs []string) {
	entry, _ := entryRun(st.s.Runs, t.ID, row.Place, row.Role)
	told := Told{Kind: ToldFailureClarification, Key: fmt.Sprintf("%s:%d:%s:%d:%d:%s", st.s.Issue, st.s.Generation, t.ID, entry.Entry,
		t.JoinAttempt, row.Decision.Head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
		st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: reviewer, Role: row.Role, Task: t.ID, Why: clarificationWords(t.ID, row.Decision.Head, inputs)}})
	}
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

// An owed merge-forward ask already tells the reviewer and owner why the conflicting head is held.
func (st *stepping) tellStuckMergeState(t Task, row Row, r round, by string) {
	if pr := st.s.PullRequest; r.other == 0 && reviewedConflictingHead(row, pr) && owedMergeForward(st.s, pr, Reviewing) {
		return
	}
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
			st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: reviewer, Role: row.Role, Body: stuckRoleMessageWords(r.reason)}})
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
	place, step, _ := currentReviewStep(t)
	if run, ran := entryRun(s.Runs, t.ID, place, step.Role); ran {
		return run.Claim
	}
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

// A rejoined reviewer keeps the completion time and verdict only to settle the old wait.
// An acceptance cannot keep its completion time, because its sign-off only serves the old visit.
func rejoinedRow(row Row, p Phase) Row {
	out := Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim, Verdict: row.Verdict, Completed: row.Completed,
		ReviewedHead: row.ReviewedHead, Reviews: row.Reviews}
	if p == Accepting {
		out.Completed = 0
	}
	return out
}

// A rejoin retains the prior completion time to settle the old wait, not as a report on the new join.
func unreported(row Row) bool {
	return row.Role == Reviewer && row.Completed != 0 && row.Commit == "" && row.Record == ""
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
			rows[i] = rejoinedRow(row, step.Phase)
		}
	}
	st.s.Rows = rows
	if reviewStep(step) {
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
