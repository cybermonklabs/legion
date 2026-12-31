package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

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
	// SubmittedOn is the pull request the review was submitted on. Only the review app's approval
	// submitted on the task's own pull request carries to a later head of it (ownApprovalCarryable).
	SubmittedOn PullRequestKey
}

type DeferredStuck struct {
	Repo    string
	Number  int64
	Head    string
	Record  string
	Version int64
}

type StuckTold struct {
	State string
	Hold  string
}

type ReviewRead struct {
	Claim string
	Head  string
	Entry int64
}

type Push struct {
	Before string
	SHA    string
}

type Message struct {
	To   string
	Role string
	Body string
}

const (
	MergeStateClean    = "clean"
	MergeStateUnstable = "unstable"
	MergeStateHasHooks = "has_hooks"
	MergeStateBlocked  = "blocked"
	MergeStateUnknown  = "unknown"

	MergeabilityUnknown   = "UNKNOWN"
	MergeabilityMergeable = "MERGEABLE"

	HeadChecksRunning = "running"
)

const (
	TypePlanning       = "planning"
	TypeImplementation = "implementation"
	TypeTesting        = "testing"
	TypeReview         = "review"
)

const noCommit = "0000000000000000000000000000000000000000"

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

func (r round) stuckAs(o round) bool {
	return r.outcome == roundStuck && o.outcome == roundStuck && r.cause == o.cause && r.head == o.head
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

func reviewRound(s State, t Task, row Row, at core.Time) round {
	if standing(t) != Reviewing {
		return round{}
	}
	var own *PullRequest
	if s.PullRequest.State != "" {
		pr := s.PullRequest
		own = &pr
	}
	r := pullRound(at, row, row.Decision, own, true, own != nil && carriesApproval(t, *own, row.Decision))
	if r.outcome == roundStuck && r.cause == stuckApprovedOtherCode && own != nil &&
		(approvalAsks(t, *own, row.Decision) || approvalPending(t, *own, row.Decision)) {
		r = round{}
	}
	if r.outcome == roundRejected || !worksLinks(t) {
		return r
	}
	for i := range s.Linked {
		other := s.Linked[i]
		if other.State != PullRequestOpen || !mergesInRound(other, false) {
			continue
		}
		o := pullRound(at, row, other.Decision, &other, false, false)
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

func mergesInRound(pr PullRequest, own bool) bool {
	return !pr.Draft || own
}

func worksLinks(t Task) bool {
	return t.ID == "" || slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })
}

// pullRound reads one pull request's part of a review round. carried says that Dispatch answered
// that the pull request's head adds only merges of its base to the approved commit (carriesApproval),
// so the approval stands at the head as one given there does.
func pullRound(at core.Time, row Row, d ReviewDecision, pr *PullRequest, own, carried bool) round {
	completed := row.Commit != "" || row.Record != ""
	if d.State == DecisionChangesRequested {
		return round{outcome: roundRejected, body: d.Body}
	}
	if pr == nil {
		return round{}
	}
	stands := approvalStands(*pr, d.Head) || carried && d.Head != "" && !codeOnItsWay(*pr)
	switch {
	case d.State == DecisionApproved && stands:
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
		if !roundWaitsOnMergeState(d, *pr, stands) {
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
	case approvalSetAside(*pr, d.Head):
		return round{outcome: roundStuck, cause: stuckApprovedOtherCode, head: pr.Head, reason: setAsideWords(d.Head, *pr)}
	}
	return round{}
}

func approvalStands(pr PullRequest, reviewed string) bool {
	return reviewed != "" && reviewed == pr.Head && !codeOnItsWay(pr)
}

func approvalSetAside(pr PullRequest, reviewed string) bool {
	return reviewed != "" && !approvalStands(pr, reviewed) && !codeOnItsWay(pr)
}

func codeOnItsWay(pr PullRequest) bool {
	return slices.ContainsFunc(pr.Pushes, func(p Push) bool {
		return p.SHA != noCommit && (p.Before == "" || p.Before == pr.Head)
	})
}

func conflictRound(pr PullRequest) bool {
	return pr.ConflictingHead != "" && pr.ConflictingHead == pr.Head
}

func roundWaitsOnMergeState(d ReviewDecision, pr PullRequest, stands bool) bool {
	return pr.State == PullRequestOpen && d.State == DecisionApproved && stands &&
		mergeOutcomeOf(pr, pr.StateReadAt) != mergeEndsRound && !conflictRound(pr)
}

// ownApprovalCarryable says that d, the review app's approval of a commit other than the head of pr,
// the run's open pull request, can carry to that head: pr is the task's own pull request at the head
// the task names, on a base, d was submitted on pr itself, and no push is on its way. A person's
// approval, one of another pull request, one copied from another pull request at the same head, or one
// that names no pull request it was submitted on counts only at the head it names.
func ownApprovalCarryable(t Task, pr PullRequest, d ReviewDecision) bool {
	return d.State == DecisionApproved && !d.Person && d.Head != "" && d.Head != pr.Head && pr.State == PullRequestOpen &&
		pr.Repo == t.PullRepo && pr.Number == t.PullNumber && pr.Head == t.PullHead && pr.Base != "" && !codeOnItsWay(pr) &&
		d.SubmittedOn != PullRequestKey{} && d.SubmittedOn.Number == pr.Number && strings.EqualFold(d.SubmittedOn.Repo, pr.Repo)
}

// carriesApproval says that Dispatch answered on pr, the task's own pull request, and on its base that
// its head adds only merges of the base to the approved commit (ownApprovalCarryable).
func carriesApproval(t Task, pr PullRequest, d ReviewDecision) bool {
	return ownApprovalCarryable(t, pr, d) && pr.Forward == Forward{From: d.Head, To: pr.Head, Carries: true}
}

// approvalAsks says that the round asks Dispatch whether pr's head adds only merges of its base to the
// approved commit, and waits for the answer: pr holds no read of that pair that is answered, deciding
// or not, or that a round or an attestation waits for. An answered read fails closed: it is never
// asked again.
func approvalAsks(t Task, pr PullRequest, d ReviewDecision) bool {
	a := pr.ForwardAsk
	return ownApprovalCarryable(t, pr, d) && !(a.From == d.Head && a.To == pr.Head && (a.Answered || a.Carry))
}

// approvalPending says that the read asked for this approval (Approval) is not answered yet: the round
// waits for it, and its answer settles the round again. An attestation's read of the pair does not hold
// the round.
func approvalPending(t Task, pr PullRequest, d ReviewDecision) bool {
	return ownApprovalCarryable(t, pr, d) && pr.ForwardAsk == ForwardAsk{From: d.Head, To: pr.Head, Carry: true, Approval: true}
}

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

func reviewedConflictingHead(row Row, pr PullRequest) bool {
	return pr.State == PullRequestOpen && conflictRound(pr) && row.Record != "" && row.Commit == pr.Head && row.Decision.State == ""
}

func (st *stepping) settleRound(ti int, row Row, before round, at core.Time, carried Handoff, ended Notice, worked StepRecord) {
	t := st.s.Tasks[ti]
	r := reviewRound(st.s, t, row, at)
	if own := st.s.PullRequest; standing(t) == Reviewing && approvalAsks(t, own, row.Decision) {
		st.readApprovalForward(t, row.Decision.Head, own)
	}
	switch r.outcome {
	case roundRejected:
		if !st.rejectedAttestation(t, row) {
			st.tellRejection(t, row, r.other)
			st.openRound(ti, worked)
			return
		}
		st.returnWork(ti, 0, carried, r.body, ended, worked)
	case roundApproved:
		if !st.approveAttestation(t, row) {
			st.openRound(ti, worked)
			return
		}
		st.moveOn(ti, carried, ended, worked)
	case roundStuck:
		if r.cause == stuckMergeState {
			st.tellStuckMergeState(t, row, r)
			st.openRound(ti, worked)
			return
		}
		stuck, has := st.s.PullRequest, st.s.PullRequest.State != ""
		if r.other > 0 {
			stuck, has = st.s.Linked[r.other-1], true
		}
		if r.cause == stuckUndecided && has {
			if row.Decision.Deferred != (DeferredStuck{}) {
				if deferredFor(row, stuck) {
					st.openRound(ti, worked)
					return
				}
				st.s.Rows = putRow(st.s.Rows, withoutDeferred(row))
			}
			if reviewedConflictingHead(row, stuck) && owedMergeForward(st.s, stuck, Reviewing) {
				st.openRound(ti, worked)
				return
			}
		}
		if r.stuckAs(before) {
			st.openRound(ti, worked)
			return
		}
		topic := ""
		if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
			topic = core.RoleTopicPrefix + reviewer
		}
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID, Place: t.At,
			Summary: byCompletion, Why: r.reason, Topic: topic}})
		st.openRound(ti, worked)
	default:
		st.openRound(ti, worked)
	}
}

func (st *stepping) openRound(ti int, worked StepRecord) {
	t := st.s.Tasks[ti]
	if t.State != TaskRunning || t.Wait != "" || slices.ContainsFunc(st.s.Owed, func(o Owed) bool { return o.Task == t.ID }) {
		return
	}
	st.emit(Effect{Kind: EffectRound,
		Owe:     Owe{Claim: worked.Claim, Role: Reviewer, Task: t.ID, Place: t.At, Phase: Reviewing, Entry: worked.Entry},
		Message: Message{To: worked.Claim, Role: Reviewer, Body: roundWords(t.ID, t.At)}})
}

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
	case len(inputs) == 1 && decided && onMainFailure(s, inputs):
		return ToldFailureOnMain, inputs, true
	}
	return "", nil, false
}

func (st *stepping) tellRejection(t Task, row Row, other int) {
	kind, failed, tells := rejectionTell(st.s, t, row, other)
	if !tells {
		return
	}
	st.tellReviewerOnce(t, row, other, kind, func(pull, head string) string {
		if kind == ToldLinkedUndecided {
			return linkedUndecidedWords(pull, head, t.ID)
		}
		return failureOnMainWords(pull, head, t.ID, failed)
	})
}

func (st *stepping) tellReviewerOnce(t Task, row Row, other int, kind string, words func(pull, head string) string) {
	pull, head := rejectedPull(st.s, t, row, other)
	entry, _ := entryRun(st.s.Runs, t.ID, rolePlace(t, Reviewer), Reviewer)
	told := Told{Kind: kind, Key: fmt.Sprintf("%s:%d:%s:%d:%d:%s:%s", st.s.Issue, st.s.Generation, t.ID, entry.Entry, t.JoinAttempt, pull, head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
		st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: reviewer, Role: Reviewer, Body: words(pull, head)}})
	}
}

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

func deferredFor(row Row, pr PullRequest) bool {
	waiting := row.Decision.Deferred
	return pr.State == PullRequestOpen && waiting.Repo == pr.Repo && waiting.Number == pr.Number && waiting.Head == pr.Head &&
		waiting.Record == row.Record && waiting.Version == row.Version
}

func withoutDeferred(row Row) Row {
	d := row.Decision
	d.Deferred = DeferredStuck{}
	if d.Refused == "" && d.State == "" {
		d = ReviewDecision{}
	}
	row.Decision = d
	return row
}

func (st *stepping) tellStuckMergeState(t Task, row Row, r round) {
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
	if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
		st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: reviewer, Role: Reviewer, Body: stuckRoleMessageWords(r.reason)}})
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
		Summary: byCompletion, Why: r.reason}})
}

func toldFindings(d ReviewDecision, head string) []StuckTold {
	switch {
	case d.ToldHead != head:
		return nil
	case len(d.Told) == 0 && d.ToldState != "":
		return []StuckTold{{State: d.ToldState}}
	}
	return d.Told
}

func reviewerClaim(s State, t Task) string {
	place := rolePlace(t, Reviewer)
	if run, ran := entryRun(s.Runs, t.ID, place, Reviewer); ran {
		return run.Claim
	}
	step, _ := stepAt(t, place)
	return step.Claim
}

func isLegionRole(role string) bool {
	switch role {
	case Architect, Planner, Implementer, Tester, Reviewer, Merger:
		return true
	}
	return false
}

func reviewHistory(s State, t Task, row Row) []ReviewRead {
	if len(row.Reviews) != 0 || row.ReviewedHead == "" || isLegionRole(row.Role) || !isStepPlace(t, row.Place) {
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

func enteredRow(s State, t Task, step LineStep) (Row, bool) {
	row, kept := rowOf(s.Rows, t.ID, t.At, step.Role)
	if kept {
		row = Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim, ReviewedHead: row.ReviewedHead, Reviews: row.Reviews}
	} else {
		row = Row{Task: t.ID, Place: t.At, Role: step.Role}
	}
	if !isIssueKey(s.Issue) {
		return row, kept
	}
	row.Reviews = reviewHistory(s, t, row)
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
			newest(reviewHistory(s, t, other))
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

func rejoinedRow(row Row, p Phase) Row {
	if row.MainFailureRecorded {
		return row
	}
	out := Row{Task: row.Task, Place: row.Place, Role: row.Role, Claim: row.Claim, Verdict: row.Verdict, Completed: row.Completed,
		ReviewedHead: row.ReviewedHead, Reviews: row.Reviews}
	if p == Accepting {
		out.Completed = 0
	}
	if unreported(row) && row.Decision.State == DecisionApproved {
		out.Decision = row.Decision
	}
	return out
}

func unreported(row Row) bool {
	return row.Role == Reviewer && row.Completed != 0 && row.Commit == "" && row.Record == "" &&
		!(row.Decision.State == DecisionApproved && !row.Decision.Person)
}

func withoutLinkedDecisions(linked []PullRequest) []PullRequest {
	if !slices.ContainsFunc(linked, func(pr PullRequest) bool { return decisionHeld(pr.Decision) }) {
		return linked
	}
	out := slices.Clone(linked)
	for i := range out {
		out[i].Decision = ReviewDecision{}
	}
	return out
}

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
	if step.Role == Reviewer {
		st.s.Linked = withoutLinkedDecisions(st.s.Linked)
	}
}

func decisionHeld(d ReviewDecision) bool {
	return d.State != "" || d.Head != "" || d.Body != "" || d.Person || d.Refused != "" || d.Deferred != (DeferredStuck{}) ||
		d.ToldHead != "" || d.ToldState != "" || len(d.Told) != 0
}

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
