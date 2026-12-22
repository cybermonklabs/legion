package record

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// MergeQueueRead is the daemon's one read of a pull request that GitHub reported leaving the merge
// queue (intake.PullRequestDequeued). The transaction that applies that event writes it, while the
// issue is in merging at the head the event names and GitHub gives no reason, or a reason other
// than the merge (intake.DequeuedByMerge), and its executor reads the pull request from
// GitHub once, retrying only a read that failed. A merged answer applies the merge, as the
// webhook's merge would. Any other answer, or no answer from any read the executor makes, applies
// the fact that writes the merger's message (MergeQueueRemoval), and ends this row. Number is the
// pull request, and Head the head that left the queue.
//
// The read and the message are two rows because no row's payload is rewritten and every retry is
// an attempt: one row that both read and waited for the merger's session would read GitHub again
// at each of those waits, and a later failed read would hold back a message an earlier read had
// already decided. A durable row, rather than a read held in memory, is what a restart between the
// event and the read cannot lose, since the event is acknowledged once its transaction commits.
// repoOrIssues is the repository a row names, repo, and its issue's, issueRepo, for a row that
// names none: a payload that names a pull request by its number names its repository, and the
// release before read each such row in its issue's repository, so a row it wrote means that one.
func repoOrIssues(repo, issueRepo string) string {
	if repo == "" {
		return issueRepo
	}
	return repo
}

type MergeQueueRead struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Reason string `json:"reason,omitempty"`
}

func (MergeQueueRead) OutboxKind() OutboxKind { return OutboxKindMergeQueueRead }

// RepoOf is the repository of the pull request the row reads, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p MergeQueueRead) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// MergeQueueRemoval tells the issue's merger, on the merger's own role topic, that the pull request
// left the merge queue at Head. The fact the merge-queue read applies writes it when GitHub did not
// report the pull request merged (MergeQueueRead). Repo and Number are the pull request, its
// repository "" in a row of the release before, which means the issue's (RepoOf), and Head the head
// that left the queue. Unread is that no read of GitHub succeeded, so the daemon does not know
// whether GitHub merged the pull request, and the message says so. The row carries no reason for
// the removal, so the merger reads the reason on GitHub itself. The row names no role: the
// merger is the one role it is ever for.
//
// The row is held as an architect's notice is held, not ended as a hook prompt nobody holds is:
// it wakes a released merger and waits until the merger's session holds its role, since
// a merger whose pod was released would otherwise never learn that its pull request is out of the
// queue. While the root's design gate is closed, or while the merger is owed news of the approved
// design whose change set is not recorded yet, it neither wakes nor tells a released merger, which
// could enqueue the pull request again against the gate or before it reads what changed, and it
// waits as the merger's start waits; a merger whose session holds its role is told at once. The
// row ends undelivered when the issue has left merging at Head (its phase is not merging, it is
// out of the workflow, its tree lingers, or its pull request is not open at Head), and when the
// merger's claim is failed or retired. A merger with no claim yet is no end: the row waits for it.
type MergeQueueRemoval struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Unread bool   `json:"unread,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (MergeQueueRemoval) OutboxKind() OutboxKind { return OutboxKindMergeQueueRemoval }

// RepoOf is the repository of the pull request that left the queue, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p MergeQueueRemoval) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// Message is what the runner publishes for issue to its merger, where repo is the repository the
// record holds the pull request under (PullRequest.Repo): it starts with the issue key, as a merge
// forward's message does, names the pull request as `owner/name#n` and the head, and says that it
// gives no reason for the removal, so the merger reads the reason on GitHub as the message says.
// With Unread it also says that the daemon could not read the pull request, so the merger does not
// take the message to mean that GitHub did not merge it. The sentences are short and plain, one
// instruction to a sentence, because an agent reads them (ASD-STE100).
func (p MergeQueueRemoval) Message(issue, repo string) string {
	unread := ""
	if p.Unread {
		unread = " The daemon could not read the pull request from GitHub. So it does not know if GitHub merged it."
	}
	reason := " This message does not give the reason for the removal."
	if p.Reason != "" {
		reason = fmt.Sprintf(" GitHub reports this reason: %q.", p.Reason)
	}
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s.%s%s"+
		" Read the pull request and its removals on GitHub."+
		" Then act on what you read.",
		issue, repo, p.Number, p.Head, unread, reason)
}

// ConflictConfirm is the daemon's second read of a pull request whose head a first read found
// conflicting with its base (PullRequest.ConflictRead). The transaction
// that records the first read writes it, due a minute after that read (workflow's mergeability),
// and its executor reads the pull request from GitHub again. GitHub computes mergeability in a
// background job and can answer CONFLICTING about a base it has not caught up with, so one read
// acts on nothing: a CONFLICTING answer about the same head and base branch, a minute or more
// after the first read, confirms the conflict, and a MERGEABLE answer releases it, each through
// the mergeability fact every read of the pull request applies. An UNKNOWN answer is read again,
// a bounded number of times; when the last read still answers UNKNOWN, or no read succeeded, the
// row applies the fact that releases the first read (intake.ConflictConfirmDone). Number is the
// pull request, Head the head the first read found conflicting, and FirstReadAt when that first
// read was made (PullRequest.ConflictRead.At).
//
// A first read a MERGEABLE read released and a later CONFLICTING read of the same head made again
// is a new first read with a row of its own, so the head alone does not say which first read a row
// is the second read of: FirstReadAt does. Its executor finishes without a read once the record's
// first read was made at another time, and the fact its last attempt applies carries the time
// (intake.ConflictConfirmDone.FirstReadAt), so a row of a released first read can neither read for
// nor release the newer one. Both this payload and pull_requests.conflict_read are jsonb, where
// Go's time is kept to the nanosecond, so the two times compare equal for the same read.
//
// It is a durable row rather than a timer held in memory for the reason MergeQueueRead is: a
// restart between the two reads loses nothing, since the first read's fact is acknowledged once
// its transaction commits.
type ConflictConfirm struct {
	Repo        string    `json:"repo,omitempty"`
	Number      int       `json:"number"`
	Head        string    `json:"head"`
	FirstReadAt time.Time `json:"firstReadAt"`
}

func (ConflictConfirm) OutboxKind() OutboxKind { return OutboxKindConflictConfirm }

// RepoOf is the repository of the pull request the row reads again, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p ConflictConfirm) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// TestingWait names one tester's report a testing move of the workflow core waits on
// (workflow.TestingWait): the plan Task, the Entry of the tester's run, when the report was taken
// (CompletedAt), its test Record and the check states Serial it carries, the head it tested
// (Tested), and the task's own pull request (Repo, Number), "" and 0 where the task had none. The
// core acts on the end of a wait only while that report still stands, so a row of an earlier report
// moves nothing. CompletedAt is the core's time of the report, to the millisecond, which the jsonb of
// a payload keeps whole.
// A bound on a CI fix uses FixCheck and Generation instead of a test record and serial.
type TestingWait struct {
	Task        string    `json:"task,omitempty"`
	Entry       int64     `json:"entry"`
	CompletedAt time.Time `json:"completed_at"`
	Record      string    `json:"record"`
	Serial      int64     `json:"serial"`
	Tested      string    `json:"tested"`
	Repo        string    `json:"repo,omitempty"`
	Number      int       `json:"number,omitempty"`
	Reason      string    `json:"-"`
	FixCheck    string    `json:"fix_check,omitempty"`
	Generation  int64     `json:"generation,omitempty"`
}

// TestingHeadRead is the daemon's read from GitHub of the pull request a testing move waits on: the
// tester tested TestingWait.Tested while the record held the pull request open at another head that
// no read answered after the report (PullRequest.StateReadAt), and the move sends the work back for
// that other head only on such a read. The step that decides the move at the report, or on a move
// of the pull request's head, writes it due 30 seconds later (workflow's testingHeadReadAfter), so
// the read the report or the head move already asks for decides first as a rule, and the row then
// finishes with no read. A read that fails is made again a bounded number of times, and at the
// bound the row applies intake.TestingHeadUnread, which tells the architect where the move still
// waits for the head. It is a durable row so that a restart loses no read the move waits on.
type TestingHeadRead struct {
	TestingWait
}

func (TestingHeadRead) OutboxKind() OutboxKind { return OutboxKindTestingHeadRead }

// TestingWaitBound is the bound of a testing move's wait for the report TestingWait names: the step
// that takes the report writes it where the move waits, due StrandedReleaseWake later (workflow's
// testingWaitBound), since a wait that no event of Dispatch or GitHub ends would otherwise hold the
// task in testing with nobody told. Its one act is intake.TestingWaitBound, which tells the
// architect once where that report still waits, and moves nothing. It is a durable row so that a
// restart keeps the bound.
type TestingWaitBound struct {
	TestingWait
}

func (TestingWaitBound) OutboxKind() OutboxKind { return OutboxKindTestingWaitBound }

// MergeForwardStep is which message of a merge forward a MergeForwardMessage carries
// (PullRequest.MergeForward): the two the act on a confirmed conflict writes, the withdrawal it
// writes where the merger's ask ends the implementer's, the landed the landing of a new head
// writes, and the review, which nothing writes.
type MergeForwardStep string

const (
	// MergeForwardAsk asks the role the daemon asks, before merging the agent of the task's step
	// that does its implementation work and in merging the merger, to merge the base forward onto
	// the head and push (workflow's mergeForward).
	MergeForwardAsk MergeForwardStep = "ask"
	// MergeForwardHold tells the worker of the phase the issue stays in, when that is the
	// planner, the tester, the reviewer, the merger or, at step, the role of the running step, to
	// stop writing the workspace while the merge runs.
	MergeForwardHold MergeForwardStep = "hold"
	// MergeForwardLanded tells that same worker that the merge landed, and which head it left.
	MergeForwardLanded MergeForwardStep = "landed"
	// MergeForwardReview is written by nothing: the daemon starts no review round for a forward
	// merge, and the merger merges the head it left as MergedHeadApproval says. A
	// stored review row, which asks the reviewer to approve the head a landed merge left, can still
	// be in the table at deploy. The outbox
	// decodes and validates each row it runs (DecodeOutboxPayload, validateOutboxPayload), and a
	// payload the decode refuses is a row that retries for ever, so the step stays decodable; and
	// such a row is delivered as written (MessageOf), because a merger task composed with it waits
	// for that review's approval.
	MergeForwardReview MergeForwardStep = "review"
	// MergeForwardWithdrawn tells the agent of the task's implementation step (the implementer of
	// the default steps) that the merge forward it was asked for is no longer its work: the merger
	// is asked for the same head (workflow's mergeForward), and one merge of one head has one asked
	// role at a time.
	MergeForwardWithdrawn MergeForwardStep = "withdrawn"
)

// MergeForwardReaches says whether step of a merge forward goes to role (mergeForwardRoles): the
// one list MergeForwardWorker reads for the hold and the landed and a row is validated against
// (validateOutboxPayload), a merge-forward message by its step and the dropped merge forward a
// phase-ended message names by the ask. The ask, the hold, the landed and the withdrawal also go
// to a role the deployment or the plan defines: the ask and the withdrawal to the agent of a step
// of the type implementation whose role has another name than implementer (workflow's
// implementationAgent), which a role's name alone does not tell, and the hold and the landed to the
// worker of a step that runs as step, which reads the head as the tester and the reviewer do.
func MergeForwardReaches(step MergeForwardStep, role claim.Role) bool {
	if (step == MergeForwardAsk || step == MergeForwardHold || step == MergeForwardLanded || step == MergeForwardWithdrawn) && claim.IsDeploymentRole(role) {
		return true
	}
	return slices.Contains(mergeForwardRoles[step], role)
}

// MergeForwardWorker is the worker of issue at the phase at, the role that works the step of task
// there: the role of the first running step of that task at at whose run is open among runs, the
// issue's open runs, else of the first running step of that task the plan names there
// (Issue.RunWorkerAt), which at step is the role the plan names, and none where no step of that
// task runs there. It answers whether step of a merge forward, a hold or a landed, goes to that
// worker (MergeForwardReaches). The workflow addresses the hold and the landed by (workflow's
// mergeForward, heldWorker, which the start's hold and the completion fence read, and
// mergeForwardLanded): each goes to the worker of the phase it names, and to no other role. A row
// of either is validated against the phase it names alone (validateOutboxPayload), which holds no
// issue and no run: outside step its role must be one whose step runs as that phase (roleRunsAs),
// and at step a role the deployment defines.
func MergeForwardWorker(step MergeForwardStep, issue Issue, runs []Run, task string, at phase.Phase) (claim.Role, bool) {
	worker := issue.RunWorkerAt(runs, task, at)
	return worker, MergeForwardReaches(step, worker)
}

// OpenMergeForward is the merge forward pr's record holds while it is the open ask of the head pr
// stands at - an ask of that head that has not landed (MergeForward.Landed), on a pull request
// that is open - and whether it is. A close keeps the record's ask (workflow's Engine.closed), and
// so does a reopen (pullRequestOpened). While the pull request is closed, the record retains the
// ask but treats no merge as owed, and no worker is told to wait. A delivery attempt while the
// pull request is closed ends the row undelivered. When the pull request reopens, the workflow
// queues the ask again if the merge is still owed (askAtReopen). Every reader of the record's open
// ask reads this one rule, including the workflow's drop of it on a move into awaiting_children.
// Two checks of the state stand apart, on purpose, since neither reads the record's ask: the
// workflow's mergeForward refuses to write a new ask for a closed pull request. Its
// leftMergeForwardAt tells the daemon to end a queued row undelivered if the pull request is not
// open, even for a message that says the merge forward landed.
func OpenMergeForward(pr PullRequest) (MergeForward, bool) {
	asked := pr.MergeForward
	if pr.State != PullRequestOpen || asked == nil || asked.Head != pr.HeadSHA || asked.Landed != "" {
		return MergeForward{}, false
	}
	return *asked, true
}

// MergeForwardOwedAt says whether the role asked names (MergeForward.Asked) still owes the merge
// while issue stands at at (StandsAt): the merger's ask while the issue stands in merging, where
// the merge is its own; the ask made at the task's implementation step (MergeForward.Own) while
// the task stands in the phase it was made in and that task's worker (Issue.RunWorkerAt over runs)
// is the role asked, which that ask covers alone; any other ask of the
// implementation step's agent (the implementer, or a role of the type implementation under
// another name) wherever the issue stands, merging included, where the merger is held for it; and
// never once that agent was told that the ask is no longer its work (MergeForward.Withdrawn). An
// ask that records no asked role, which a daemon before cybermonklabs/legion#4979 wrote, reads as
// the implementer's. An asked role whose claim ended still owes it: the head still conflicts, a
// worker that goes on at it makes work the merge replaces, and the ready of that role's next
// launch asks it again (workflow's askAgainAtLaunch).
func MergeForwardOwedAt(asked MergeForward, issue Issue, runs []Run, task string, at phase.Phase) bool {
	switch {
	case asked.Withdrawn:
		return false
	case asked.Asked() == claim.RoleMerger:
		return at == phase.Merging
	case asked.Own:
		return at == asked.Phase && issue.RunWorkerAt(runs, task, at) == asked.Asked()
	}
	return true
}

// OwedMergeForward is the record's open ask of the head pr stands at (OpenMergeForward) while its
// asked role owes the merge where issue stands at at (MergeForwardOwedAt), and whether it is.
// It is the one rule of whether the merge of that head is owed to a role, which every reader of the
// ask reads: the workflow's mergeForward, which asks no second role while it is; the hold at each
// start and the completion fence (MergeForwardHolds); the landed message (mergeForwardLanded); the
// delivery of each row (leftMergeForwardAt); the ask sent again at the asked role's next launch
// (askAgainAtLaunch) and to the merger's launch at the move into merging (askMergerAtEntry); and
// the ask queued at a reopen (askAtReopen).
func OwedMergeForward(pr PullRequest, issue Issue, runs []Run, at phase.Phase) (MergeForward, bool) {
	asked, open := OpenMergeForward(pr)
	return asked, open && MergeForwardOwedAt(asked, issue, runs, pr.Task, at)
}

// MergeForwardHolds says whether the merge forward pr records (PullRequest.MergeForward) holds
// role while issue stands at at (StandsAt): the merge of the head pr stands at is owed
// (OwedMergeForward: an open ask of that head, not landed, whose asked role still owes it at at),
// role is the worker of pr's task at at that the ask's hold reaches (MergeForwardWorker over runs,
// the issue's open runs), and role is not the role the ask names (MergeForward.Asked).
// The hold tells that worker to stop writing its workspace until the landed message, not to
// complete at the conflicting head. An ask made away from the implementation step holds the
// task's current worker; an ask made at that step (MergeForward.Own) holds nobody, because it
// covers only that step and its worker is the agent asked. The merger's ask likewise holds no
// other worker in merging. An ask that records no asked role reads as the implementer's.
// The asked agent is never held: its merge is its open work. The architect in accepting is held
// by nothing; the checks-red notice tells it. A pull request with no open ask, a closed pull
// request, a landed ask or a withdrawn ask holds no worker.
//
// It is the one rule the daemon holds a role to while a merge forward waits to land:
// the hold of each worker a move, a retry, a launch's ready, the
// silence repair or admission's owed-entry send starts (workflow's heldWorker, holdStartedWorker);
// the owed route (api's owedBy), which tells a held role that it owes no completion; the idle
// release's reminder hold and the backstop of a released or pause-stopped worker, through the idle
// view (FillIdleClaims, PhaseOwed); and the completion fence of a merge forward (the workflow core's
// mergedForwardRefusal), which tells a held role that completes to wait for the landed message
// rather than to complete at the head pr stands at.
func MergeForwardHolds(pr *PullRequest, issue Issue, runs []Run, at phase.Phase, role claim.Role) bool {
	if pr == nil {
		return false
	}
	asked, owed := OwedMergeForward(*pr, issue, runs, at)
	if !owed {
		return false
	}
	worker, reaches := MergeForwardWorker(MergeForwardHold, issue, runs, pr.Task, at)
	return reaches && worker == role && role != asked.Asked()
}

// ConflictNotice is the informational message for a confirmed conflict that has no merge request.
func ConflictNotice(pr *PullRequest) string {
	return fmt.Sprintf("Pull request https://github.com/%s/pull/%d at %s conflicts with %s. No merge forward request is open.",
		pr.Repo, pr.Number, pr.HeadSHA, pr.Base)
}

// MergeForwardMessage is one message of a merge forward (PullRequest.MergeForward) to one role of
// the issue, on that role's own Envoy topic. The daemon acts on a confirmed conflict
// without moving the issue out of its phase: it asks the agent of the
// task's implementation step (workflow's implementationAgent: the implementer of the default
// steps), or in merging the merger, to merge Base
// forward onto Head in the issue workspace and push (MergeForwardAsk), and tells the worker of the
// phase the issue stays in, where that is another role, to stop writing that workspace while the
// merge runs (MergeForwardHold). Once a new head lands it tells that worker so
// (MergeForwardLanded). Where the merger is asked for a head the agent of the implementation step
// was asked to merge forward, it tells that agent that the merge is no longer its work
// (MergeForwardWithdrawn).
//
// Role is the recipient, and Step the message (mergeForwardRoles says which role each step goes
// to). Head is the head that conflicted, Landed the head the merge left ("" before it lands), Base
// the base branch, Phase the phase the issue stays in, PullRequest the pull request's number, and
// Why the first of R0's reasons that held (MergeForward.Why), which the ask and the hold state.
// Checks is the required checks that had no pass on the head when the ask was made
// (MergeForward.Checks), for why ConflictCheckNotGreen, and empty for every other why: the ask
// and the hold name each of them (mergeForwardReason). A row of that why that names none, as
// every row a release before Checks queued does, gives the reason without the names. A row is
// decoded strictly (DecodeOutboxPayload, DisallowUnknownFields), so a release before Checks
// refuses a row that carries `checks`, and its rollback takes that key off the queued
// merge_forward rows first (docs/rollbacks/sections/rolling-back-the-release-that-names-the-checks-a-merge-forward-waits-on.md, "Rolling back the release that names the checks a
// merge forward waits on").
//
// SentLaunch is carried by an ask the workflow sent again at a launch of the asked role's claim
// (workflow's askAgain): that launch. An ask queued at a reopen carries the launch after the
// one the record's ask was last told (workflow's askAtReopen). The daemon ends the row undelivered
// rather than telling a launch below SentLaunch (the daemon's mergeForwardMessage and
// heldMessage.sentLaunch). When a delivered row still belongs to the record's ask, the record
// keeps the latest of SentLaunch, the launch the row reached, and the launch the record's ask was
// last told (workflow's MergeForwardAskEnded). If the listener names no holder, the delivery is
// credited to the launch the daemon read before the publish. Every other row carries none.
// A release before the key refuses a row that carries it
// (DecodeOutboxPayload, DisallowUnknownFields), so its rollback takes the key off such rows first,
// leaving a plain ask (docs/rollbacks/sections/rolling-back-the-release-that-holds-every-worker-while-a-merge-forward-is-owed.md, "Rolling back the release that holds every worker while
// a merge forward is owed").
//
// It is a row of its own kind rather than a RoleMessage, because a RoleMessage ends undelivered on
// a released claim, and a released agent of the implementation step must still be woken for the
// merge; its executor follows the merge-queue removal's (MergeQueueRemoval).
type MergeForwardMessage struct {
	Role        claim.Role       `json:"role"`
	Step        MergeForwardStep `json:"step"`
	Head        string           `json:"head"`
	Landed      string           `json:"landed,omitempty"`
	Base        string           `json:"base"`
	Phase       phase.Phase      `json:"phase"`
	Repo        string           `json:"repo,omitempty"`
	PullRequest int              `json:"pullRequest"`
	Why         ConflictWhy      `json:"why,omitempty"`
	Checks      []string         `json:"checks,omitempty"`
	SentLaunch  uint64           `json:"sentLaunch,omitempty"`
	// Claim is the claim the message is for, the agent that works Role's step when the workflow
	// writes it, where it is not Role's own token (SuperviseClaimNamed). A row that names none, a
	// row a release before wrote among them, is for Role's own token (ClaimOrOwn). A release before
	// this field refuses a row that carries it (DisallowUnknownFields).
	Claim claim.Token `json:"claim,omitempty"`
}

func (MergeForwardMessage) OutboxKind() OutboxKind { return OutboxKindMergeForward }

// RepoOf is the repository of the pull request the merge forward is of, for a row of an issue
// whose repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p MergeForwardMessage) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// mergeForwardReason is the sentence the ask and the hold give for why, one of R0's reasons
// (ConflictWhy), of the base branch base, and "" for any other word. validateOutboxPayload refuses
// a row whose why this answers "" for, save the empty why of a landed or a review, which gives no
// reason, so no message can go out with a reason it cannot state.
//
// For ConflictCheckNotGreen it says that the head conflicts with its base and names each of
// checks, the required checks with no pass on the head (MergeForwardMessage.Checks), and with no
// checks, as a row a release before them queued carries, it says that a check the base requires
// has no pass on the head. A check's name is whoever wrote the workflow's text, and the sentence
// is read into an agent's prompt, so each name is quoted as a Go string (strconv.Quote), as
// workflow's settledChecks quotes the names it lists. Neither form says what GitHub runs: a head
// that conflicts with its base can still have checks running.
func mergeForwardReason(why ConflictWhy, base string, checks []string) string {
	switch why {
	case ConflictMergeNext:
		return "The next step of the issue is the merge, and GitHub cannot merge a head that conflicts with its base."
	case ConflictRulesUnread:
		return fmt.Sprintf("The daemon could not read the rules of %s, so it cannot tell if every check that %s requires passed on this head.", base, base)
	case ConflictRequiresCurrent:
		return fmt.Sprintf("A ruleset of %s requires a pull request to be current with %s before it merges.", base, base)
	case ConflictCheckNotGreen:
		switch len(checks) {
		case 0:
			return fmt.Sprintf("This head conflicts with its base branch %s, and a check that %s requires has no pass on this head.", base, base)
		case 1:
			return fmt.Sprintf("This head conflicts with its base branch %s, and this check that %s requires has no pass on this head: %s.", base, base, strconv.Quote(checks[0]))
		}
		quoted := make([]string, len(checks))
		for i, name := range checks {
			quoted[i] = strconv.Quote(name)
		}
		return fmt.Sprintf("This head conflicts with its base branch %s, and each of these checks that %s requires has no pass on this head: %s.", base, base, strings.Join(quoted, ", "))
	}
	return ""
}

// MessageOf is what the runner publishes for issue to Role, where pr is the pull request as the
// record holds it when the row is delivered: the repository it is held under (PullRequest.Repo),
// and its merge forward (PullRequest.MergeForward), whose Own says whether the ask was made at the
// step of the agent it asks. It starts with the issue key, as every message of this lane does, and
// names the pull request as `owner/name#n`. The sentences are short and plain, one instruction to
// a sentence, because an agent reads them (ASD-STE100).
//
// The ask names the pull request, the head, the base and the phase the issue stays in, gives why
// the daemon acted, and tells the role asked (the agent of the task's implementation step, or in
// merging the merger) to merge the base forward in the issue workspace every role of the issue
// shares, as its role's text says for a forward merge, and to push the issue branch, with no
// handoff and no completion for the merge. Where the record holds that ask as made at the asked
// agent's own step, in the phase the row names (implementing on today's steps), it also says that
// the agent's own assignment there and its completion stand: the act starts no phase entry there.
// To the merger it also says that the merge is its own to resolve, that it restarts no phase, how
// it merges the new head (MergedHeadApproval), and that the repository's own required checks and
// reviews still apply.
//
// The hold gives why the daemon acted, and tells the worker that the agent of the task's
// implementation step is asked to merge the head forward in the workspace they share and that the
// issue stays in its phase, to stop writing the workspace now (the merger also: not to merge the
// pull request or put it in the merge queue), not to complete its phase at the old head but at the
// new head the daemon names, to keep its session and its turn's jobs, that it is told the new head
// when it lands, and that a result it recorded at the old head stays a result of the old head. The
// reviewer also stops its review and preserves local edits before a relaunch. The daemon starts
// that process again at the record's head, on its session, before it tells the reviewer that head
// (supervise's ReviewHeadHolds). The relaunch keeps the session but ends the process and its jobs.
//
// The landed names both heads and how to read what changed (readMerge): for a merge of the base,
// `git show --remerge-diff` for how the merge resolved the conflict and `git diff --stat` against
// the merge's first parent for the files the base brought in, and for any other new head `git
// diff` from the old head to the new. The reviewer also checks the full pull request at the
// recorded head and distinguishes recorded reads from locally edited runs. The daemon publishes
// a reviewer's landed only to a process launched at the record's head
// (internal/daemon's deliverHeld). Then the worker goes on at the new head. To the merger in
// merging it also says how to merge the new head (MergedHeadApproval), as the merger's task does
// (workflow's startReport), and that the repository's own required checks and reviews still
// apply, which the task does not say.
//
// The stored review row (MergeForwardReview) names both heads and the phase, tells the reviewer to
// read the merge the same way and to approve the new head, or to request changes, with
// submit_review, which the daemon posts at the head its record holds, with no handoff and no
// completion, and then to tell what it decided, on their role topics, to the architect and to the
// worker of the phase the issue stands in (tells).
//
// The withdrawal names the head, the base and the phase the issue stands in, and tells the agent
// of the task's implementation step that the merge forward it was asked for is no longer its work
// - the merger is asked for that head, or the issue moved where the ask no longer stands
// (workflow's withdrawUnowed) - and
// to merge and push nothing for that ask, with no handoff and no completion for the message: the
// daemon asks the role whose merge it is where the next step needs it.
//
// reviews says whether p.Role is a review role on issue: the reviewer, or a role of type review
// the deployment or the issue's plan defines (plan.RoleCommits.ReviewsRecordedHead, which the
// daemon's delivery reads for the issue, since this package holds no deployment). A review role's
// hold says that the daemon starts its process again at the new head, and its landed and review
// read the recorded head (readMerge), as the reviewer's do.
func (p MergeForwardMessage) MessageOf(issue string, pr PullRequest, reviews bool) string {
	pull := fmt.Sprintf("pull request %s#%d", pr.Repo, p.PullRequest)
	switch p.Step {
	case MergeForwardAsk:
		own := ""
		switch {
		case pr.MergeForward != nil && pr.MergeForward.Own && pr.MergeForward.Phase == p.Phase:
			own = fmt.Sprintf(" Your own assignment in %s stands, and so does its completion.", p.Phase)
		case p.Role == claim.RoleMerger:
			own = " The merge and its conflict are yours to resolve, as your role says." +
				" Your merge restarts no phase." + MergedHeadApproval("the new head your merge leaves") +
				" The repository's required checks and reviews still apply."
		}
		return fmt.Sprintf("%s: %s at head %s conflicts with its base branch %s, and a second read of GitHub confirmed it."+
			" The issue stays in %s. %s"+
			" Merge %s forward in the shared issue workspace, $LEGION_WORKSPACE."+
			" Coordinate workspace writes with the active phase worker through its role topic before changing the working copy."+
			" Preserve that worker's tracked and untracked local edits and evidence before the merge or a relaunch."+
			" Do not remove or restore another role's files."+
			" Merge as your role's text says for a forward merge, and push the issue branch."+
			" Write no handoff and make no completion for this forward merge.%s",
			issue, pull, p.Head, p.Base, p.Phase, mergeForwardReason(p.Why, p.Base, p.Checks), p.Base, own)
	case MergeForwardHold:
		where := fmt.Sprintf(" The agent of the task's implementation step is asked to merge %s forward in the issue workspace, $LEGION_WORKSPACE, which you share with it.", p.Base)
		stop, merger, keep := " Stop writing the workspace now.", "", " Keep your session and the jobs of your turn."
		switch {
		case p.Role == claim.RoleMerger:
			merger = " Do not merge the pull request, and do not put it in the merge queue."
		case reviews:
			where = fmt.Sprintf(" The agent of the task's implementation step is asked to merge %s forward in the shared issue workspace."+
				" The daemon starts your process again at the new head, on this session, before it tells you that head.", p.Base)
			stop = " Stop your review and workspace writes now, including your jobs' writes."
			keep = " Preserve your tracked and untracked local edits and evidence before the merge or relaunch." +
				" Tell the agent of the task's implementation step which paths you changed and where you saved them through its role topic." +
				" Your session is kept, but it does not preserve uncommitted files." +
				" The relaunch at the new head ends this process and the jobs of your turn."
		}
		return fmt.Sprintf("%s: %s at head %s conflicts with its base branch %s. %s%s"+
			" The issue stays in %s.%s%s"+
			" Do not complete your phase at head %s. Complete it at the new head that the daemon names.%s"+
			" The daemon tells you the new head when it lands."+
			" A result you recorded at head %s stays a result of head %s.",
			issue, pull, p.Head, p.Base, mergeForwardReason(p.Why, p.Base, p.Checks), where, p.Phase, stop, merger, p.Head, keep, p.Head, p.Head)
	case MergeForwardLanded:
		merge := ""
		if p.Role == claim.RoleMerger && p.Phase == phase.Merging {
			merge = MergedHeadApproval("head "+p.Landed) + " The repository's required checks and reviews still apply."
		}
		return fmt.Sprintf("%s: the merge of %s forward landed on %s. The old head is %s, and the new head is %s."+
			" The issue stays in %s. Read what changed since the old head: %s Then go on with your work at the new head.%s",
			issue, p.Base, pull, p.Head, p.Landed, p.Phase, p.readMerge(reviews), merge)
	case MergeForwardWithdrawn:
		return fmt.Sprintf("%s: the merge of %s forward onto head %s of %s is no longer your work."+
			" The issue stands in %s. Merge nothing for the merge-forward message about head %s, and push no merge of %s for it."+
			" The daemon asks the role whose merge it is when the next step needs the merge."+
			" Write no handoff and make no completion for this message.",
			issue, p.Base, p.Head, pull, p.Phase, p.Head, p.Base)
	default: // MergeForwardReview, the one step left: validateOutboxPayload admits no other.
		tell := "the architect what you decided, on its role topic"
		if worker := p.tells(); worker != "" {
			tell = fmt.Sprintf("the architect and the %s what you decided, each on its own role topic", worker)
		}
		return fmt.Sprintf("%s: the merge of %s forward landed on %s, and the issue stands in %s. The old head is %s, and the new head is %s."+
			" Read what the merge changed since the old head: %s"+
			" Then approve the new head %s, or request changes, with submit_review, which the daemon posts at the head its record holds."+
			" Write no handoff and make no completion for this review. Then tell %s.",
			issue, p.Base, pull, p.Phase, p.Head, p.Landed, p.readMerge(reviews), p.Landed, tell)
	}
}

// tells is the worker of the phase a review names that the reviewer tells what it decided beside
// the architect (MessageOf): the row names a phase and no run, so it is the one of Legion's own
// roles but the architect whose step runs as that phase (roleRunsAs), the planner, the implementer,
// the tester, the implementer in retro or the merger, and "" where that is the reviewer itself or no
// such role, as in accepting. It is "" for every other step, which tells nobody.
func (p MergeForwardMessage) tells() claim.Role {
	if p.Step != MergeForwardReview {
		return ""
	}
	for _, worker := range claim.Roles {
		if worker != claim.RoleArchitect && worker != p.Role && roleRunsAs(worker, p.Phase) {
			return worker
		}
	}
	return ""
}

// roleRunsAs says whether a step role works runs as p, read from the role as a run's phase is read
// from the role the run stores (pods.RunPhase): p for a step whose role runs as p (plan.RunsAs, the
// architect at the owner's acceptance), the retro for the role of a retro (PlaceRole) and merging for
// the merger.
func roleRunsAs(role claim.Role, p phase.Phase) bool {
	if at, ok := pods.RunPhase(PlaceStep, role); ok && at == p {
		return true
	}
	return p == phase.Retro && role == PlaceRole(PlaceRetro, PlanStep{}) || p == phase.Merging && role == PlaceRole(PlaceMerge, PlanStep{})
}

// readMerge is how the landed and the review tell their role to read what a landed merge forward
// changed (MessageOf): for a merge of the base, `git show --remerge-diff` for how the merge resolved
// the conflict (cybermonklabs/legion#4979), and `git diff --stat` against the merge's first parent
// for the files the base brought in; for any other new head, `git diff` from the old head to the
// new, whose diff holds the base's own changes too. A review role (reviews, MessageOf) also checks
// the full pull request at the recorded launch head and identifies the source commit and edits of
// local runs.
func (p MergeForwardMessage) readMerge(reviews bool) string {
	if reviews {
		return fmt.Sprintf("use ordinary Git after the relaunch at recorded head %s."+
			" Read `git diff %s %s` and, for a base merge, `git show --remerge-diff %s`."+
			" Read the full pull request with `git diff \"$LEGION_REVIEW_BASE...$LEGION_REVIEW_HEAD\"`."+
			" Name the recorded base, head and range in your evidence."+
			" Distinguish recorded-commit reads from local edits and name the source commit and edits for builds, tests and debugging.",
			p.Landed, p.Head, p.Landed, p.Landed)
	}
	return fmt.Sprintf("for a merge of the base, `git show --remerge-diff %s` shows how the merge resolved the conflict,"+
		" and `git diff --stat %s^1 %s` lists the files the base brought in; for any other new head, run `git diff %s %s`.",
		p.Landed, p.Landed, p.Landed, p.Head, p.Landed)
}

// MergedHeadApproval tells the merger to merge the pull request at head once the repository's
// required checks pass, with no new review. The head is the one a merge of the base forward left,
// named as its message names it ("head <sha>", or "the new head your merge leaves" in the ask).
// The merger's merge-forward ask and landed message (MergeForwardMessage.MessageOf) and its task at
// a head a merge forward left (workflow's startReport) state that rule with it and nowhere else.
func MergedHeadApproval(head string) string {
	return " Merge the pull request at " + head + ", or put it in the merge queue there, once the checks that the repository requires pass." +
		" Ask no new review."
}

// PullRequestLinkRead is the daemon's read of a pull request that the row's issue links in Dispatch
// (PullRequestLink): Repo and Number name it, in its own repository, which need not be the issue's.
// A link whose pull request the record holds no row of is a link whose read is still owed, and the
// read is what records it, or what refuses the link (LinkRefusal). It is a durable row rather than
// a read held in memory for the reason MergeQueueRead is: a restart between the link and its read
// loses nothing. The daemon's outbox runs it on the role-message lane (LaneRoleMessage).
//
// Cleared marks the read a clear of the issue's generation queues (workflow's rereadLinks), which
// records the pull request only where GitHub shows it open: a merge or a
// close the clear deleted is the earlier run's, and does not come back. Every other read, a new
// link's, a link change's, a refused link's again or an event's of a pull request the record holds
// no row of, carries none and records what GitHub shows, save a read of a link marked read with
// nothing recorded (PullRequestLink.ClearedRead), which records nothing of a pull request GitHub
// shows merged or closed either, and a read of a pull request GitHub merged or closed before the
// issue's run began, which records nothing of it. The executor carries it onto the read's fact
// (intake.PullRequestLinkReadDone.Cleared). It is left out where false, so a read that is not a
// clear's is written as before. No earlier release decodes the kind at all, and the way back of
// 20261204192929 deletes every row of it, so the key needs no way back of its own.
type PullRequestLinkRead struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Cleared bool   `json:"cleared,omitempty"`
}

func (PullRequestLinkRead) OutboxKind() OutboxKind { return OutboxKindPullRequestLinkRead }

// PullRequestBranchRead is the daemon's read from GitHub, in the row's issue's repository and with
// the implement App, of the open pull requests on each branch a task of the issue holds there
// (Branches), as the per-issue read lists a task's branch. The workflow
// queues it where Number of Repo, the last open pull request of the issue's set that held its close
// (a link that holds it, or a task's own pull request), closed without a merge at the issue's
// generation Generation, and decides nothing of that close in that transaction. It is a durable row
// for the reason MergeQueueRead is: a restart between the close and the read loses nothing.
type PullRequestBranchRead struct {
	// Generation is the issue's generation at the close: the fact of a read queued at another
	// generation decides nothing.
	Generation uint64 `json:"generation"`
	// Repo and Number name the pull request that closed, in its own repository, which need not be
	// the issue's: a linked pull request is of the set too.
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Branches is each branch a task of the issue holds in the issue's repository
	// (StoredPlan.HoldsBranch), in name order: the issue's own branch for an issue with no plan
	// rows.
	Branches []string `json:"branches"`
}

func (PullRequestBranchRead) OutboxKind() OutboxKind { return OutboxKindPullRequestBranchRead }

// StackedCarryRead is the daemon's read of whether a merge into an issue's default branch holds
// the change a done issue's production check waits for on a branch of another task of that issue:
// GitHub's compare of Commit and Head, in Repo with the implement App (workflow's
// readStackedCarry queues it at the merge of the issue's task that merges, the merge that may
// carry the wait). The row's issue is the issue whose check waits. Branch, Base and After are its
// wait as the row was queued: the branch of its pull request that holds the wait
// (StackedCheckWait.Branch), the branch the wait is on, and the time after which a merge of that
// branch carries it. Commit is the merge commit at which the change stands on Base (the waiting
// merge), and Number and Head the pull request that merged into the default branch and its head
// at that merge, whose tree the merge puts on the default branch whether GitHub made a merge
// commit or a squash commit. The read answers whether Commit is an ancestor of Head or Head itself
// (ahead or identical), applied as intake.StackedCarryReadDone. It is a durable row for the reason
// MergeQueueRead is: a restart between the merge and the read loses nothing. No earlier release
// decodes the kind, so a rollback deletes its unsent rows first (store's
// stacked_carry_read_way_back.sql;
// docs/rollbacks/sections/rolling-back-the-release-that-reads-whether-a-stacked-change-reached-the-default-branch.md).
type StackedCarryRead struct {
	Repo   string    `json:"repo"`
	Branch string    `json:"branch"`
	Base   string    `json:"base"`
	After  time.Time `json:"after"`
	Commit string    `json:"commit"`
	Number int       `json:"number"`
	Head   string    `json:"head"`
}

func (StackedCarryRead) OutboxKind() OutboxKind { return OutboxKindStackedCarryRead }
