package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// issueRead bounds one GitHub read the per-issue read makes: the pull request itself, the list of
// the issue's branch when the record holds none, the reviews, and the compare of an approved head
// with the head. Each is a single answer that comes in well under a second, so a read that runs
// this long holds a request GitHub never answered.
const issueRead = 30 * time.Second

// readIssuePullRequest reads one issue's pull request from GitHub and applies what it shows, as the
// webhook would have (readRecordedPullRequest). The pull request is the task's own, chosen by the
// record's rule (dispatch://INFRA-5910 decision 5, record.Store.TaskPullRequestRows): the first
// opened of the open pull requests on its branch, the base the task's start fixed first. An issue
// whose record holds no open pull request is looked up by its branch instead (issuePullRequest,
// openPullRequestsOn), and the opened each pull request GitHub lists on it would have carried is
// applied first, so the reads that follow judge the pull request that leaves.
//
// It is the backstop for a webhook that never arrived: GitHub can fail to deliver one, and
// Dispatch's redelivery sweep gives up after five attempts, which leaves the record holding a head,
// a review or a mergeability GitHub has moved past, and every later decision judged against it.
//
// It runs at two moments and at no other: as the workflow runtime starts (readIssuesAtStart), which
// covers the deliveries made while the daemon was down, and once an agent's handoff has been
// recorded (readHandedOff), the moment the daemon next decides on the pull request's state. It
// reads one issue's pull request, not every open pull request, so a handoff costs the reads of its
// own pull request alone.
//
// A failed read is returned to the caller, which logs it; the record then stands as it was, and the
// next read of the issue asks again. It answers whether GitHub is still computing the merge of the
// pull request's head (readRecordedPullRequest).
func (w *workflowRuntime) readIssuePullRequest(ctx context.Context, issue string) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequest(ctx, issue)
	if err != nil || recorded == nil {
		return false, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

// readNumberedPullRequest is readRecordedPullRequest of pull request pull, as the record holds it:
// the read of one pull request by its repository and number, whichever issue it is of (a linked
// pull request in another repository, or a second pull request of a branch). It reads nothing, and
// answers false, for a pull request the record holds no row of or holds no longer open.
func (w *workflowRuntime) readNumberedPullRequest(ctx context.Context, pull pullRead) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.pullRequestRow(ctx, pull)
	if err != nil || recorded == nil || recorded.State != record.PullRequestOpen {
		return false, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

// readRecordedPullRequest reads pr, an open pull request the record holds, from GitHub in its own
// repository and applies what it shows, as the webhook would have: the head GitHub holds it at
// (followHead, and the pushes that reached it), whether that head can be merged into its base and
// GitHub's own merge state (applyMergeability), and a deciding review the daemon has not recorded
// (readReviews), in that order.
//
// Every fact it applies goes through intake.ApplyFact under an event id of its own, and the
// workflow's own fences decide each against the record: a second read of a pull request nothing
// changed on records the moment of the read and nothing else (applyMergeability,
// record.PullRequest.StateReadAt), which is what tells a head read a minute ago from one nothing
// has read for a day.
//
// It answers whether GitHub is still computing the merge of the pull request's head: its read
// found the pull request open with `mergeable` null, or an answer the readers read again
// (answerIncomplete: `unknown`, or `blocked` missing part of what the round decides it on). The
// start read queues a ladder of reads for such a pull request unless its issue stands in merging
// (readIssuesAtStart, ladderAtStart), which a handoff's read does not.
// A read whose reviews read must stop - ctx ended, or GitHub's rate limit, which the ladder's reads
// would meet as well - answers false.
func (w *workflowRuntime) readRecordedPullRequest(ctx context.Context, pr record.PullRequest) (bool, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := w.readPullRequest(read, pr)
	cancel()
	if err != nil {
		return false, fmt.Errorf("read pull request %s#%d and its mergeability: %w", pr.Repo, pr.Number, err)
	}
	// The moment GitHub's answer was in hand, taken before the head follow below: that follow can
	// make more GitHub calls and wait on the fact lock, and the stamp is the age of this answer, not
	// of the work that came after it (applyMergeability, record.PullRequest.StateReadAt).
	answeredAt := time.Now().UTC()
	if pr, err = w.followHead(ctx, github, pr, pull); err != nil {
		if ctx.Err() != nil {
			return false, nil
		}
		// The reads below go on against the record as it stands when a comparison GitHub keeps
		// failing stops this one following the head: the next read of the issue follows it.
		w.log.Warn("follow the head GitHub shows for an issue's pull request; this read judges it at the recorded head",
			"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "recorded", pr.HeadSHA, "head", pull.Head.SHA, "error", err)
	}
	// The reads after the head start their bound only now: following a head waits on the fact lock,
	// which the GitHub consumer's backlog can hold for a while.
	prCtx, cancelReads := context.WithTimeout(ctx, issueRead)
	defer cancelReads()
	fact, err := w.applyMergeability(ctx, github, pr, pull, answeredAt, w.mergeabilityEventID(pr, answeredAt))
	if err != nil && ctx.Err() == nil {
		w.log.Warn("apply whether a pull request's head can be merged into its base; the issue's next read applies it again",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pull.Head.SHA, "error", err)
	}
	if w.readReviews(ctx, prCtx, github, pr) {
		return false, nil
	}
	return pull.State == "open" && (pull.mergeability() == record.MergeabilityUnknown || answerIncomplete(fact)), nil
}

// issuePullRequest is the open pull request the per-issue read judges for key: the task's own pull
// request (issueBranchRecords.own, decision 5), the record's when it holds one open, and otherwise
// one of those GitHub shows open on that task's branch (openPullRequestsOn). Of those it lists,
// each is applied, oldest first, as the intake.PullRequestOpened its webhook would have carried -
// naming the repository as that webhook's fact would (heardSpelling), a reopen when the record
// holds the same pull request closed - so the record holds each open pull request on the branch
// (dispatch://INFRA-5910 decision 20) and not only the one GitHub lists first, and the task's own
// is then read back as the workflow recorded it. It is nil for an issue the daemon does not record,
// one with no repository to read, one whose branch GitHub holds no open pull request on - which an
// implementing issue's architect is told of (tellMissing) - and one whose opened the workflow
// declined, which leaves the record as it was and nothing for the reads that follow to judge.
func (w *workflowRuntime) issuePullRequest(ctx context.Context, key string) (*record.PullRequest, error) {
	recorded, err := issueBranchRecord(ctx, w.pool, w.records, key)
	if err != nil || recorded.issue == nil {
		return nil, err
	}
	pr := recorded.own()
	if pr != nil && pr.State == record.PullRequestOpen {
		return pr, nil
	}
	if recorded.issue.GitHubRepo == "" {
		return nil, nil
	}
	branch := recorded.branch
	read, cancel := context.WithTimeout(ctx, issueRead)
	pulls, err := w.openPullRequestsOn(read, recorded.issue.GitHubRepo, branch)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("list the open pull requests of %s on %s: %w", recorded.issue.GitHubRepo, branch, err)
	}
	if len(pulls) == 0 {
		w.tellMissing(ctx, *recorded.issue, branch, pr)
		return nil, nil
	}
	repo := w.heardSpelling(recorded.issue.GitHubRepo)
	// Oldest first, the order GitHub opened them in, which is the order the record's choice of the
	// task's own reads them by (record.Store.TaskPullRequestRows).
	slices.SortFunc(pulls, func(a, b githubrest.PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	for _, pull := range pulls {
		// The opened this read applies carries GitHub's updated_at and nothing of when the head
		// arrived: a listed review names the head it read in its own Legion footer
		// (intake.PullRequestReview), so no clock of this read is weighed against a review's.
		w.log.Warn("workflow: GitHub holds an open pull request for an issue the daemon records none for; applying the opened its webhook would",
			"repo", repo, "pullRequest", pull.Number, "issue", key, "branch", branch, "head", pull.Head.SHA, "updated_at", pull.UpdatedAt)
		// The base the list answer names goes with it (intake.OpenedOn), so a record found this way
		// has the base its reads of the merge state follow on (followOnBase) even when the detail
		// read after it fails.
		fact := intake.OpenedOn(repo, branch, pull)
		fact.Reopened = recorded.numbered(repo, pull.Number) != nil
		eventID := fmt.Sprintf("opened-read:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, repo, pull.Number, time.Now().UnixNano())
		if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
			return nil, fmt.Errorf("apply the open pull request %s#%d read from GitHub: %w", repo, pull.Number, err)
		}
	}
	again, err := issueBranchRecord(ctx, w.pool, w.records, key)
	if err != nil {
		return nil, err
	}
	after := again.own()
	if after == nil || after.State != record.PullRequestOpen {
		w.log.Info("workflow: the workflow did not record the open pull request this read found; the next read of the issue applies it again",
			"repo", repo, "pullRequest", pulls[0].Number, "issue", key)
		return nil, nil
	}
	return after, nil
}

// tellMissing tells issue's architect that its implementer completed and GitHub lists no open pull
// request on branch, with none open or merged recorded either
// (intake.PullRequestMissing, which the workflow decides and tells: workflow's pullRequestMissing).
// The per-issue read reaches it where the pass once did: an implementer's completion queues the
// read of its own issue (handoffCompleted), and the daemon's start reads every issue whose
// implementer completed with no pull request recorded (readIssuesAtStart). An issue in any other
// phase, or one whose record lets the implementation move, is told nothing. The event id names the
// issue's generation and the handoff commit, so the architect is told once per handoff commit,
// whichever read finds it, and again only for a completion at another commit. A failed read or
// apply is logged, and the next read of the issue tells it.
func (w *workflowRuntime) tellMissing(ctx context.Context, issue record.Issue, branch string, pr *record.PullRequest) {
	if issue.Phase != phase.Implementing || record.LetsImplementationMove(pr) {
		return
	}
	var rows []record.PhaseRow
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = w.records.Phases(ctx, tx, issue.Key)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("read the phases of an issue GitHub lists no open pull request for", "issue", issue.Key, "error", err)
		}
		return
	}
	// Store.HandedOffWithoutOpenOrMergedPullRequest lists an issue only where the implementer's row
	// now (phaseRowNowOrder) holds a commit, and this read tells that same row's commit.
	commit := record.PhaseRowOf(rows, claim.RoleImplementer).HandoffCommit
	if commit == "" {
		return
	}
	eventID := fmt.Sprintf("pull-request-missing:%s:%s:%d:%s", w.dispatchProject, issue.Key, issue.Generation, commit)
	w.log.Warn("workflow: GitHub lists no open pull request on the branch of an issue whose implementer completed; telling its architect",
		"repo", issue.GitHubRepo, "issue", issue.Key, "branch", branch, "handoff", commit)
	fact := intake.PullRequestMissing{Issue: issue.Key, Repo: issue.GitHubRepo, Branch: branch, HandoffCommit: commit}
	if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
		w.log.Warn("apply a missing pull request read from GitHub", "repo", issue.GitHubRepo, "issue", issue.Key, "error", err)
	}
}

// issueBranchRecords is key's records as the per-issue read reads them in one transaction
// (issueBranchRecord): the issue, nil where it is not recorded; the branch of its task at its
// generation (record.PlanTask.BranchOf, or claim.IssueBranch where the generation holds no plan
// rows); and each pull request of the issue's task, its own first (record.Store.TaskPullRequestRows).
type issueBranchRecords struct {
	issue  *record.Issue
	branch string
	pulls  []record.PullRequest
}

// own is the task's own pull request among r's rows (record.Store.TaskPullRequestRows orders it
// first), nil for none.
func (r issueBranchRecords) own() *record.PullRequest {
	if len(r.pulls) == 0 {
		return nil
	}
	pr := r.pulls[0]
	return &pr
}

// numbered is the pull request numbered number of repo among the issue's task pull requests, repo
// compared without case, nil for none.
func (r issueBranchRecords) numbered(repo string, number int) *record.PullRequest {
	for i := range r.pulls {
		if r.pulls[i].Number == number && strings.EqualFold(r.pulls[i].Repo, repo) {
			pr := r.pulls[i]
			return &pr
		}
	}
	return nil
}

// issueBranchRecord is key's records as the per-issue read reads them (issueBranchRecords), in one
// read-only transaction: what issuePullRequest reads before it reads GitHub and again after it
// records what it read, and what the start's reads read by branch (startReadPull, startReadFailed).
// Each caller reads the pull requests' columns to decide what to read of GitHub, or which pull
// request to hand on, and none writes the record back.
func issueBranchRecord(ctx context.Context, pool *store.Pool, records record.Store, key string) (issueBranchRecords, error) {
	var read issueBranchRecords
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if read.issue, err = records.Issue(ctx, tx, key); err != nil || read.issue == nil {
			return err
		}
		read.branch = claim.IssueBranch(key)
		stored, err := records.Plan(ctx, tx, key, read.issue.Generation)
		if err != nil {
			return err
		}
		if stored != nil && len(stored.Tasks) > 0 {
			read.branch = stored.Tasks[0].BranchOf(key)
		}
		read.pulls, err = records.TaskPullRequestRows(ctx, tx, key)
		return err
	}); err != nil {
		return issueBranchRecords{}, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return read, nil
}

// readIssuesAtStart reads the pull requests the daemon works once as the runtime starts: every open
// pull request recorded, each by its repository and number (readNumberedPullRequest), the linked
// ones in other repositories and the second pull requests of a branch among them, and the pull
// request GitHub holds for each issue whose branch the record holds none open or merged for
// (readIssuePullRequest), which this read looks up by the task's branch. It is what covers a daemon
// that was down while GitHub made the deliveries nothing redelivers. A read that fails is logged
// and the boot goes on; the record's open pull request is handed to the reads of its base
// (startReadFailed), under its own repository and number, so a second pull request of the same
// issue whose read fails too is followed beside it: a follow of its head (followOnBase), or for an
// issue in merging the one read the start read did not make (classify.MergeStateReadOnce). A run of
// null `mergeable` reads the record holds asks the round again (readFailed): a round that waits
// quietly on the head has no handoff coming that would read it. GitHub's rate limit ends the start
// read there, because every read after it on the same installation meets the same limit, and the
// panes share it; the hand-off makes no GitHub call, so the limited read and every one after it are
// handed to the reads of their base all the same, which wait out the limit.
//
// A read that finds GitHub still computing the merge of an open pull request's head - `mergeable`
// null, or an answer the readers read again (answerIncomplete: `unknown`, or `blocked` missing part
// of what the round decides it on) - queues a ladder of reads for that pull request (ladderAtStart),
// which climbs and then hands the head to the reads of its base, which follow it while GitHub goes
// on answering so (followOnBase, followBase).
// The reads that followed GitHub's merge state before the daemon stopped were held in memory, and
// this is what goes on with them after a restart. A computed merge state queues nothing.
// An issue in merging queues nothing whatever the start read found, since that was its one read
// (classify.MergeStateReadOnce).
func (w *workflowRuntime) readIssuesAtStart(ctx context.Context) {
	reads, err := w.issuesInWorkflow(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("list the issues to read the pull request of as the daemon starts", "error", err)
		}
		return
	}
	for i, read := range reads {
		if ctx.Err() != nil {
			return
		}
		computing, err := w.readStartRead(ctx, read)
		if err == nil {
			if computing {
				if pull, ok := w.startReadPull(ctx, read); ok {
					w.ladderAtStart(ctx, read.issue, pull)
				}
			}
			continue
		}
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.RateLimited {
			// Every read after this one on the same installation meets the same limit, so the start
			// reads no more issues; the hand-off below makes no GitHub call, so this read and each
			// one after it with an open pull request recorded go to the reads of their base, which
			// wait out the limit, and one handed off with none open is read at its next handoff.
			w.log.Error("read an issue's pull request as the daemon starts: GitHub's rate limit; the start reads no more issues: each one left with an open pull request goes to the reads of its base, and one with none open is read at its next handoff",
				"issue", read.issue, "left", len(reads)-i, "error", err)
			for _, left := range reads[i:] {
				w.startReadFailed(ctx, left)
			}
			return
		}
		w.log.Warn("read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again, and with none its next handoff does",
			"issue", read.issue, "error", err)
		w.startReadFailed(ctx, read)
	}
}

// readStartRead makes one read of the start (startRead): of the open pull request it names by its
// repository and number, or of the issue's pull request it looks up by its task's branch.
func (w *workflowRuntime) readStartRead(ctx context.Context, read startRead) (bool, error) {
	if read.pull.number > 0 {
		return w.readNumberedPullRequest(ctx, read.pull)
	}
	return w.readIssuePullRequest(ctx, read.issue)
}

// startReadPull is the pull request read's start read judged, the one a ladder of reads is queued
// for: the pull request it names, or the issue's own pull request the record holds now, and false
// for none.
func (w *workflowRuntime) startReadPull(ctx context.Context, read startRead) (pullRead, bool) {
	if read.pull.number > 0 {
		return read.pull, true
	}
	recorded, err := issueBranchRecord(ctx, w.pool, w.records, read.issue)
	if err != nil {
		return pullRead{}, false
	}
	pr := recorded.own()
	if pr == nil || pr.State != record.PullRequestOpen {
		return pullRead{}, false
	}
	return pullReadOf(pr.Repo, pr.Number), true
}

// startReadFailed hands the open pull request the record holds for read to the reads of its base
// after the start read of it failed, and asks its round again for a run of null `mergeable` reads
// the record holds (readFailed), so the head is read, and a persistent null is told, though no
// handoff is coming. The reads of its base follow the head (followOnBase), except for an issue that
// stands in merging (classify.MergeStateReadOnce): its head sits in the merge queue, where GitHub
// answers `unknown`, and the start read was to be its one read, so its base's batch makes that one
// read in its place (readOnceOnBase). A read whose record cannot be read, or holds no open pull
// request, has nothing to hand.
func (w *workflowRuntime) startReadFailed(ctx context.Context, read startRead) {
	var recorded *record.Issue
	var pr *record.PullRequest
	var err error
	if read.pull.number > 0 {
		err = store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var txErr error
			if recorded, txErr = w.records.Issue(ctx, tx, read.issue); txErr != nil {
				return txErr
			}
			pr, txErr = w.records.PullRequestRowByNumber(ctx, tx, read.pull.repo, read.pull.number)
			return txErr
		})
	} else {
		var branch issueBranchRecords
		branch, err = issueBranchRecord(ctx, w.pool, w.records, read.issue)
		recorded, pr = branch.issue, branch.own()
	}
	if err != nil || pr == nil || pr.State != record.PullRequestOpen {
		if err != nil && ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read failed; its next handoff reads it", "issue", read.issue, "error", err)
		}
		return
	}
	if recorded != nil && classify.MergeStateReadOnce(*recorded) {
		w.readOnceOnBase(*pr)
	} else {
		w.followOnBase(*pr)
	}
	w.readFailed(ctx, *pr)
}

// ladderAtStart queues the ladder of reads for pull of issue whose start read found GitHub still
// computing its head's merge (readIssuesAtStart, queueMergeState): `unknown`, `mergeable` null, or
// a `blocked` answer missing part of what the round decides it on (answerIncomplete). It queues
// none when that read was the one read the issue is owed: it reads the issue's record once more,
// as it stands after the start read applied what it found, and asks classify.MergeStateReadOnce,
// which holds for an issue that stands in merging, whose head sits in the merge queue. For such an
// issue the start read is its one read whichever of those answers it found. The decision is that
// one rule's, which a base push of the same issue asks as well, so the daemon tests no phase of
// its own. If the record read fails, queue the ladder so the pull request is still read again.
func (w *workflowRuntime) ladderAtStart(ctx context.Context, issue string, pull pullRead) {
	recorded, err := w.recordedIssue(ctx, issue)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read found GitHub still computing its merge state; a ladder reads the pull request again",
				"issue", issue, "repo", pull.repo, "pullRequest", pull.number, "error", err)
		}
		w.queueMergeState(pull)
	case recorded != nil && classify.MergeStateReadOnce(*recorded):
		w.log.Info("github: the start read found GitHub still computing the merge state of an issue in merging, whose head sits in the merge queue; that read was its one read",
			"issue", issue, "repo", pull.repo, "pullRequest", pull.number)
	default:
		w.log.Info("github: the start read found GitHub still computing the merge state; a ladder reads the pull request again",
			"issue", issue, "repo", pull.repo, "pullRequest", pull.number)
		w.queueMergeState(pull)
	}
}

// issuesInWorkflow is every read the start makes (startRead), in the order of their issues and pull
// requests: each open pull request recorded, by its repository and number, whichever issue it is of
// (a linked pull request in another repository and a second pull request of a branch among them),
// so each is read; each issue whose implementer completed with none open or merged recorded
// (record.Store.HandedOffWithoutOpenOrMergedPullRequest), whose pull request GitHub may hold open
// with its opened lost; and each issue in the workflow whose plan task has begun and whose branch
// the record holds no open or merged pull request on (taskBranchesUnrecorded), whose branch GitHub
// may hold an open pull request on with its opened lost (dispatch://INFRA-5910 D3). An issue with
// none of these - one still being planned - has no pull request to read, and costs no GitHub call.
func (w *workflowRuntime) issuesInWorkflow(ctx context.Context) ([]startRead, error) {
	var open []record.PullRequest
	var waiting []record.HandedOff
	var unrecorded []string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if open, err = w.records.OpenPullRequests(ctx, tx, w.dispatchProject); err != nil {
			return err
		}
		if waiting, err = w.records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, w.dispatchProject); err != nil {
			return err
		}
		unrecorded, err = w.taskBranchesUnrecorded(ctx, tx)
		return err
	}); err != nil {
		return nil, err
	}
	reads := make([]startRead, 0, len(open)+len(waiting)+len(unrecorded))
	for _, pr := range open {
		reads = append(reads, startRead{issue: pr.Issue, pull: pullReadOf(pr.Repo, pr.Number)})
	}
	for _, handedOff := range waiting {
		reads = append(reads, startRead{issue: handedOff.Issue.Key})
	}
	for _, issue := range unrecorded {
		reads = append(reads, startRead{issue: issue})
	}
	slices.SortFunc(reads, compareStartReads)
	return slices.Compact(reads), nil
}

// taskBranchesUnrecorded is each issue of the project in the workflow whose plan names a task that
// has begun (running or done) and whose branch the record holds no open or merged pull request on,
// in the issue's repository: the issues whose pull request a webhook lost leaves the record
// without, and which the start reads by their branch (issuePullRequest). A task that has begun and
// opened no pull request yet costs one list of its branch and tells nobody (tellMissing tells only
// an implementing issue whose implementer completed).
func (w *workflowRuntime) taskBranchesUnrecorded(ctx context.Context, tx pgx.Tx) ([]string, error) {
	issues, err := w.records.LiveIssues(ctx, tx, w.dispatchProject)
	if err != nil {
		return nil, err
	}
	issues = slices.DeleteFunc(issues, func(issue record.Issue) bool { return !record.InWorkflow(issue) || issue.GitHubRepo == "" })
	if len(issues) == 0 {
		return nil, nil
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	pulls, err := w.records.TaskPullRequestRowsOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	var unrecorded []string
	for _, issue := range issues {
		stored, err := w.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return nil, err
		}
		if stored == nil {
			continue
		}
		for _, task := range stored.Tasks {
			if task.State != record.TaskRunning && task.State != record.TaskDone {
				continue
			}
			branch := task.BranchOf(issue.Key)
			if !slices.ContainsFunc(pulls[issue.Key], func(pr record.PullRequest) bool {
				return pr.Branch == branch && record.LetsImplementationMove(&pr)
			}) {
				unrecorded = append(unrecorded, issue.Key)
				break
			}
		}
	}
	return unrecorded, nil
}

// pullRead is the key of every read of GitHub's merge state, and of the start's read of an open
// pull request: the pull request's repository, lowercased, and its number, GitHub's own name of it
// and the record's key (dispatch://INFRA-5910 decision 16). An issue can hold several pull requests,
// on its branch and in other repositories, so a ladder (workflowRuntime.mergeStateRunning) and a
// place in a base's batch (baseRead.owed, workflowRuntime.baseReadOf) belong to one pull request,
// and what one's request asks for changes nothing another's asked for.
type pullRead struct {
	repo   string
	number int
}

// pullReadOf is pull request number of repo as the merge-state reads key it: repo lowercased, as
// the record compares a repository.
func pullReadOf(repo string, number int) pullRead {
	return pullRead{repo: strings.ToLower(repo), number: number}
}

// comparePullReads orders reads by their repositories and then their numbers.
func comparePullReads(a, b pullRead) int {
	return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number))
}

// pullRequestRow is the row the record holds of pull request pull, nil for none, read in one
// read-only transaction (record.Store.PullRequestRowByNumber): what the merge-state reads and the
// start's read of an open pull request judge by.
func (w *workflowRuntime) pullRequestRow(ctx context.Context, pull pullRead) (*record.PullRequest, error) {
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = w.records.PullRequestRowByNumber(ctx, tx, pull.repo, pull.number)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the record of pull request %s#%d: %w", pull.repo, pull.number, err)
	}
	return pr, nil
}

// startRead is one read the daemon's start makes (readIssuesAtStart): of the open pull request pull
// names by its repository and number, with the issue the record holds it for, or, with no pull
// request named, of the pull request of issue, which the read looks up by its task's branch.
type startRead struct {
	issue string
	pull  pullRead
}

// compareStartReads orders reads by their issues and pull requests.
func compareStartReads(a, b startRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), comparePullReads(a.pull, b.pull))
}

// handoffCompleted queues the read of issue's pull request for readHandedOff, once the API has
// recorded a worker's completion of its phase (the handoff route's own hook): the daemon decides
// the issue's next step on the pull request's state, and this is when it is read. It only records
// the issue and wakes the read, so the route answers the agent without waiting for GitHub, and the
// read runs on the runtime's own goroutine, outside the completion's transaction.
func (w *workflowRuntime) handoffCompleted(issue string) {
	w.handedOff.add(issue)
}

// readHandedOff reads the pull request of each issue handoffCompleted queued, until ctx ends: each
// wake takes every issue queued since the last one, in the order of their keys, and reads each once
// (readIssuePullRequest). A read that fails is logged and nothing is queued again: the issue's next
// handoff, and the daemon's next start, read it again. Unlike the start read, a read that finds
// GitHub still computing the head's merge queues no ladder of its own. The workflow
// decides separately whether a head or base move or a review round needs a read.
func (w *workflowRuntime) readHandedOff(ctx context.Context) {
	for {
		issues, ok := w.handedOff.take(ctx)
		if !ok {
			return
		}
		for _, issue := range issues {
			if ctx.Err() != nil {
				return
			}
			if _, err := w.readIssuePullRequest(ctx, issue); err != nil {
				w.log.Warn("read the pull request of an issue whose agent handed off; the record stands as it was until the next read",
					"issue", issue, "error", err)
			}
		}
	}
}
