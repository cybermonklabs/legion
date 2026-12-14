package workflow

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// ReviewDecision is the decision of a review round: the reviewer's row holds the one of the task's
// own pull request, and a linked pull request holds its own. State is "approved",
// "changes_requested" or "" for none; Head the head the review was given at; Body the review's
// words; Person, whether a person's approval decides it; Refused, why the daemon set aside a review
// that would otherwise have decided it; Deferred, the stuck notice a technical handoff defers;
// ToldHead, ToldState and Told, the head and the findings a stuck round of a merge state was told
// for. The zero value is no decision.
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

// Message is the payload of a post on the issue (To and Role ""), a role message to the claim To,
// and the round cap's prompt to the claim To of an agent of Role.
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

	HeadChecksRunning = "running"
)

// Plan step types the review round cap reads.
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

// reviewRound is what the review round of t comes to at time at, row being its reviewer's: the
// round of the task's own pull request, and for the task that works the issue's links the round of
// each open linked pull request. A request for changes on any rejects the round; else a stuck one,
// the own first, makes it stuck; else an open one keeps it open; else it is approved.
func reviewRound(s State, t Task, row Row, at core.Time) round {
	if standing(t) != Reviewing {
		return round{}
	}
	var own *PullRequest
	if s.PullRequest.State != "" {
		pr := s.PullRequest
		own = &pr
	}
	r := pullRound(at, row, row.Decision, own, true)
	if r.outcome == roundRejected || !worksLinks(t) {
		return r
	}
	for i := range s.Linked {
		other := s.Linked[i]
		if other.State != PullRequestOpen {
			continue
		}
		o := pullRound(at, row, other.Decision, &other, false)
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

// worksLinks says whether t works the pull requests its issue links: the task whose line holds the
// merge, or the one task of a run with no plan rows.
func worksLinks(t Task) bool {
	return t.ID == "" || slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })
}

// pullRound is the round of one pull request pr (nil for none), judged on d and on row, the
// reviewer's row; own says whether pr is the task's own.
func pullRound(at core.Time, row Row, d ReviewDecision, pr *PullRequest, own bool) round {
	completed := row.Commit != "" || row.Record != ""
	if d.State == DecisionChangesRequested {
		return round{outcome: roundRejected, body: d.Body}
	}
	if pr == nil {
		return round{}
	}
	switch {
	case d.State == DecisionApproved && approvalStands(*pr, d.Head):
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
		if !roundWaitsOnMergeState(d, *pr) {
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
// at the record's own read time.
func roundWaitsOnMergeState(d ReviewDecision, pr PullRequest) bool {
	return pr.State == PullRequestOpen && d.State == DecisionApproved && approvalStands(pr, d.Head) &&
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

// openMergeForHead says whether pr's record holds an open, unwithdrawn ask to merge forward the
// head pr stands at: a conflict round, which the round cap does not count.
func openMergeForHead(pr PullRequest) bool {
	mf := pr.MergeForward
	return pr.State == PullRequestOpen && mf.Head != "" && mf.Head == pr.Head && mf.Landed == "" && !mf.Withdrawn
}

// reviewedConflictingHead says whether row, the reviewer's, completed at the head pr stands at in a
// confirmed conflict with its base, with no decision.
func reviewedConflictingHead(row Row, pr PullRequest) bool {
	return pr.State == PullRequestOpen && conflictRound(pr) && row.Record != "" && row.Commit == pr.Head && row.Decision.State == ""
}

// settleRound acts on what the review round of the task at ti comes to after its reviewer's
// completion, row being the reviewer's row as the completion wrote it and before the round as the
// completion found it; a move it makes tells ended and ends the reviewer's run (worked).
func (st *stepping) settleRound(ti int, row Row, before round, at core.Time, carried Handoff, ended Notice, worked StepRecord) {
	t := st.s.Tasks[ti]
	r := reviewRound(st.s, t, row, at)
	switch r.outcome {
	case roundRejected:
		if !st.rejectedAttestation(t, row) {
			return
		}
		st.returnWork(ti, 0, carried, r.body, true, ended, worked)
	case roundApproved:
		if !st.approveAttestation(t, row) {
			return
		}
		st.moveOn(ti, carried, ended, worked)
	case roundStuck:
		if r.cause == stuckMergeState {
			st.tellStuckMergeState(t, row, r)
			return
		}
		stuck, has := st.s.PullRequest, st.s.PullRequest.State != ""
		if r.other > 0 {
			stuck, has = st.s.Linked[r.other-1], true
		}
		if r.cause == stuckUndecided && has {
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
		if r.stuckAs(before) {
			return
		}
		topic := ""
		if reviewer := reviewerClaim(st.s, t); reviewer != "" && isIssueKey(st.s.Issue) {
			topic = roleTopicPrefix + reviewer
		}
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID, Place: t.At,
			Summary: byCompletion, Why: r.reason, Topic: topic}})
	}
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

// rejectedAttestation says whether a request for changes returns the work: a task that implements
// its own work, or a step that attests nothing, returns as any other. Else the failure must name the
// inputs it failed — evidence of this entry and join attempt, read at the head the decision was
// given at and of the input's passed head — or, where the step attests one input alone and the
// decision read a head that input's work is at, that input is recorded failed. A decision that names
// no input of a step that attests several asks the reviewer to name them, once for the head, and
// returns nothing.
func (st *stepping) rejectedAttestation(t Task, row Row) bool {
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
		return true
	}
	if len(inputs) != 1 || !decided {
		if decided {
			st.clarifyAttestationFailure(t, row, inputs, entry.Entry)
		}
		return false
	}
	input, _ := taskOf(st.s.Tasks, inputs[0])
	head := row.Decision.Head
	if input.PassedHead == "" || !(head == input.PassedHead || t.JoinedHead == head && headOf(t.JoinedInputs, input.ID) == input.PassedHead) {
		return false
	}
	st.s.Evidence = putAttestation(st.s.Evidence, Attestation{Task: input.ID, Attester: t.ID, Position: t.At, Entry: entry.Entry,
		Attempt: t.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: VerdictFail, Report: row.Record})
	return true
}

// clarifyAttestationFailure asks the reviewer to complete again naming every failed input, once for
// the task, entry, join attempt and head the decision was given at.
func (st *stepping) clarifyAttestationFailure(t Task, row Row, inputs []string, entry int64) {
	told := Told{Kind: "attestation-failure-clarification",
		Key: clarifyKey(st.s.Issue, st.s.Generation, t.ID, entry, t.JoinAttempt, row.Decision.Head)}
	if slices.Contains(st.s.Told, told) {
		return
	}
	st.s.Told = putTold(st.s.Told, told)
	st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: reviewerClaim(st.s, t), Role: Reviewer, Task: t.ID,
		Why: clarifyWords(t.ID, row.Decision.Head, inputs)}})
}

// deferredFor says whether the stuck notice row's decision defers is of pr as it stands and of the
// completion row holds.
func deferredFor(row Row, pr PullRequest) bool {
	waiting := row.Decision.Deferred
	return pr.State == PullRequestOpen && waiting.Repo == pr.Repo && waiting.Number == pr.Number && waiting.Head == pr.Head &&
		waiting.Record == row.Record && waiting.Version == row.Version
}

// withoutDeferred is row with its deferred notice dropped, and with no decision where the deferral
// was all it held beside its refusal and state.
func withoutDeferred(row Row) Row {
	d := row.Decision
	d.Deferred = DeferredStuck{}
	if d.Refused == "" && d.State == "" {
		d = ReviewDecision{}
	}
	row.Decision = d
	return row
}

// tellStuckMergeState tells the reviewer and the owner, once for each head and finding, of an
// approval whose head GitHub will not merge from, and marks the decision it is stuck on told.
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

// reviewFails says whether a fail at t's place counts a review round: a step of the type review of
// a task of the plan, not the architect's.
func reviewFails(t Task) bool {
	step, ok := stepAt(t, t.At)
	return ok && t.ID != "" && step.Type == TypeReview && step.Role != Architect
}

// countRound is t counted one more review round, ended at place, and what the round cap tells of
// it. A round with an open merge forward of pr's head counts as a conflict round and tells nothing;
// from RoundCap on each counted round tells the owner, and the first counted round at each value of
// the cap also posts on the issue and prompts the task's agents.
func countRound(s State, t Task, pr PullRequest, place int64) (Task, []Effect) {
	t.Rounds++
	if openMergeForHead(pr) {
		t.ConflictRounds++
		return t, nil
	}
	counted := t.Rounds - t.ConflictRounds
	capped := s.RoundCap > 0 && counted >= s.RoundCap
	tell := capped && t.CapTold != s.RoundCap
	if tell {
		t.CapTold = s.RoundCap
	}
	if !capped {
		return t, nil
	}
	message := capReachedWords(s.RoundCap, counted, t.ConflictRounds)
	var tells []Effect
	var agents []capAgent
	if tell {
		agents = capAgents(s, t)
		message += capPromptedWords(t, agents)
		tells = append(tells, Effect{Kind: EffectPost, Message: Message{Body: message + taskSentence(t)}})
	}
	tells = append(tells, Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticePullRequestBlocked, Task: t.ID, Place: place,
		Why: taskLabel(t) + message + " " + stalledWorkWords}})
	if tell {
		prompt := capPromptWords(s.Issue, t, s.RoundCap, counted, agents)
		for _, to := range agents {
			tells = append(tells, Effect{Kind: EffectTell, Tell: Tell{Claim: to.claim, Role: to.role, Task: t.ID, Why: prompt}})
		}
	}
	return t, tells
}

// capAgent is one agent the round cap prompts: its claim, its role, and the types of the task's
// steps it works.
type capAgent struct {
	claim string
	role  string
	types []string
}

// capPromptTypes are the types of the steps whose agents the round cap prompts.
var capPromptTypes = []string{TypePlanning, TypeImplementation, TypeTesting, TypeReview}

// capAgents is each agent of t's steps of a type the cap prompts that the owner does not work, by
// the claim of the step's run of the highest entry, else the claim its start runs under; a claim
// that works two steps is one agent of both types.
func capAgents(s State, t Task) []capAgent {
	var agents []capAgent
	for place := int64(1); place <= int64(len(t.Line)); place++ {
		step := t.Line[place-1]
		if !isStepPlace(t, place) || !slices.Contains(capPromptTypes, step.Type) || step.Owner {
			continue
		}
		claim := step.Claim
		var latest Run
		ran := false
		for _, run := range s.Runs {
			if run.Task == t.ID && run.Place == place && (!ran || run.Entry > latest.Entry) {
				latest, ran = run, true
			}
		}
		if ran {
			claim = latest.Claim
		}
		if claim == "" {
			continue
		}
		if i := slices.IndexFunc(agents, func(a capAgent) bool { return a.claim == claim }); i >= 0 {
			if !slices.Contains(agents[i].types, step.Type) {
				agents[i].types = append(agents[i].types, step.Type)
			}
			continue
		}
		agents = append(agents, capAgent{claim: claim, role: step.Role, types: []string{step.Type}})
	}
	return agents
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

// withoutLinkedDecisions is linked with no decision held, as the reviewer's start on a new round
// leaves it.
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
