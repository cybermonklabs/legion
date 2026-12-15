package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// issueRead bounds one GitHub read the per-issue read makes: the pull request itself, the list of
// the issue's branch when the record holds none, the reviews, and the compare of an approved head
// with the head. Each is a single answer that comes in well under a second, so a read that runs
// this long holds a request GitHub never answered.
const issueRead = 30 * time.Second

// readIssuePullRequest reads the pull request of one task of an issue from GitHub and applies what
// it shows, as the webhook would have (readRecordedPullRequest). The task is the one a completion
// names, or the one the start lists (startRead), and "" reads the task the record judges
// (judgedTask); a run with no plan rows reads the issue's own pull request. The pull request is the
// task's own, chosen by the record's rule (dispatch://INFRA-5910 decision 5,
// record.Store.TaskPullRequestRows): the first opened of the open pull requests on its branch, the
// base the task's start fixed first. A task whose record holds no open pull request is looked up by
// its branch instead (issuePullRequest, openPullRequestsOn), and the opened each pull request
// GitHub lists on it would have carried is applied first, so the reads that follow judge the pull
// request that leaves.
//
// It is the backstop for a webhook that never arrived: GitHub can fail to deliver one, and
// Dispatch's redelivery sweep gives up after five attempts, which leaves the record holding a head,
// a review or a mergeability GitHub has moved past, and every later decision judged against it.
//
// It runs at two moments and at no other: as the workflow runtime starts (readIssuesAtStart), which
// covers the deliveries made while the daemon was down, and once an agent's handoff has been
// recorded (readHandedOff), the moment the daemon next decides on the pull request's state. It
// reads one task's pull request, not every open pull request, so a handoff costs the reads of its
// own task's pull request alone.
//
// A failed read is returned to the caller, which logs it; the record then stands as it was, and the
// next read of the issue asks again. It answers whether GitHub is still computing the merge of the
// pull request's head (readRecordedPullRequest).
func (w *workflowRuntime) readIssuePullRequest(ctx context.Context, issue, task string) (bool, error) {
	computing, _, err := w.readTaskPullRequest(ctx, issue, task)
	return computing, err
}

// readTaskPullRequest is readIssuePullRequest, answering too what the read found on GitHub that
// the record it started from lacked (readFinds).
func (w *workflowRuntime) readTaskPullRequest(ctx context.Context, issue, task string) (bool, readFinds, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, found, err := w.issuePullRequest(ctx, issue, task)
	if err != nil || recorded == nil {
		return false, found, err
	}
	computing, more, err := w.readRecordedPullRequest(ctx, *recorded)
	return computing, found | more, err
}

// readNumberedPullRequest is readRecordedPullRequest of pull request pull, as the record holds it:
// the read of one pull request by its repository and number, whichever issue and task it is of (a
// linked pull request in another repository, or a second pull request of a branch). It reads
// nothing, and answers false, for a pull request the record holds no row of or holds no longer
// open.
func (w *workflowRuntime) readNumberedPullRequest(ctx context.Context, pull pullRead) (bool, readFinds, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.pullRequestRow(ctx, pull)
	if err != nil || recorded == nil || recorded.State != record.PullRequestOpen {
		return false, readUnfinished, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

// readRecordedPullRequest reads pr, an open pull request the record holds, from GitHub in its own
// repository and applies what it shows, as the webhook would have: a merge at GitHub's actual
// head ends the read; otherwise the open head (followHead, and the pushes that reached it),
// whether it can merge into its base (applyMergeabilityAnswer), and an unrecorded deciding review
// (readReviews), in that order.
//
// Every fact it applies goes through intake.ApplyFact under an event id of its own, and the
// workflow's own fences decide each against the record: a second read of a pull request nothing
// changed on records the moment of the read and nothing else (applyMergeabilityAnswer,
// record.PullRequest.StateReadAt), which is what tells a head read a minute ago from one nothing
// has read for a day.
//
// It answers whether GitHub is still computing the merge of the pull request's head: its read
// found the pull request open with `mergeable` null, or an answer the readers read again
// (answerIncomplete: `unknown`, or `blocked` missing part of what the round decides it on). The
// start read queues a ladder of reads for such a pull request unless its issue stands in merging
// (readIssuesAtStart, ladderAtStart), which a handoff's read does not.
// A read whose reviews read must stop - ctx ended, or GitHub's rate limit, which the ladder's reads
// would meet as well - answers false. It answers too what GitHub's answers held that pr lacked
// (readFinds), and readUnfinished for a read that did not finish or whose answer the record did
// not take, which still answers whether GitHub is computing the merge, as a read applied does.
func (w *workflowRuntime) readRecordedPullRequest(ctx context.Context, pr record.PullRequest) (bool, readFinds, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := w.readPullRequest(read, pr)
	cancel()
	if err != nil {
		return false, 0, fmt.Errorf("read pull request %s#%d and its mergeability: %w", pr.Repo, pr.Number, err)
	}
	// What GitHub answers of an open pull request beside the record the read started from, as the
	// workflow compares a mergeability answer with the record (workflow's mergeability): its head,
	// its base by name, which a retarget moves with no other change, and its count of open review
	// requests where the answer counts them.
	var found readFinds
	if pull.State == "open" {
		if head := storetext.Text(pull.Head.SHA); head != "" && head != pr.HeadSHA {
			found |= foundHead
		}
		if pull.Base.Ref != "" && pull.Base.Ref != pr.Base {
			found |= foundBase
		}
		if count := pull.reviewsRequested(); count != nil && !classify.SameCount(pr.ReviewsRequested, count) {
			found |= foundReviewRequests
		}
	}
	// The moment GitHub's answer was in hand, taken before the head follow below: that follow can
	// make more GitHub calls and wait on the fact lock, and the stamp is the age of this answer, not
	// of the work that came after it (applyMergeabilityAnswer, record.PullRequest.StateReadAt).
	answeredAt := time.Now().UTC()
	readAt := answeredAt
	if !pull.Merged {
		if pr, err = w.followHead(ctx, github, pr, pull); err != nil {
			found |= readUnfinished
			if ctx.Err() != nil {
				return false, found, nil
			}
			// The reads below go on against the record as it stands when a comparison GitHub keeps
			// failing stops this one following the head: the next read of the issue follows it.
			w.log.Warn("follow the head GitHub shows for an issue's pull request; this read judges it at the recorded head",
				"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "recorded", pr.HeadSHA, "head", pull.Head.SHA, "error", err)
		}
		pull, readAt = w.readMergeabilityAnswer(ctx, pr, pull, readAt)
	}
	if ended, err := w.recordReadEnd(ctx, pr, pull, answeredAt); ended {
		if pull.Merged {
			return false, found | foundMerged, err
		}
		return false, found | foundClosed, err
	}
	fact, err := w.applyMergeabilityAnswer(ctx, github, pr, pull, readAt, w.mergeabilityEventID(pr, answeredAt))
	if err != nil {
		found |= readUnfinished
		if ctx.Err() == nil {
			w.log.Warn("apply whether a pull request's head can be merged into its base; the issue's next read applies it again",
				"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pull.Head.SHA, "error", err)
		}
	}
	// A merge-state apply can wait on the fact lock too. Give the review GET its own bound
	// only after that apply returns.
	prCtx, cancelReads := context.WithTimeout(ctx, issueRead)
	defer cancelReads()
	stop, reviews := w.readReviews(ctx, prCtx, github, pr)
	if stop {
		return false, found | reviews, nil
	}
	return pull.State == "open" && (pull.mergeability() == record.MergeabilityUnknown || answerIncomplete(fact)), found | reviews, nil
}

// issuePullRequest is the open pull request the per-issue read judges for key and task (task ""
// for the task the record judges): the own pull request of the task the read judges
// (issueRecords.pullRequest, decision 5), the record's when it holds one open, and otherwise one of
// those GitHub shows open on that task's branch (openPullRequestsOn). Of those it lists, each is
// applied, oldest first, as the intake.PullRequestOpened its webhook would have carried - naming
// the repository as that webhook's fact would (heardSpelling), a reopen when the record holds the
// same pull request closed - so the record holds each open pull request on the branch
// (dispatch://INFRA-5910 decision 20) and not only the one GitHub lists first, and the task's own
// is then read back as the workflow recorded it. It is nil for an issue the daemon does not record,
// one with no task to judge, one with no repository to read, one whose task's branch GitHub holds
// no open pull request on - which an implementing task's architect is told of (tellMissing) - and
// one whose opened the workflow declined, which leaves the record as it was and nothing for the
// reads that follow to judge. It answers foundOpened where GitHub listed an open pull request on
// the task's branch, which the record held none open on.
func (w *workflowRuntime) issuePullRequest(ctx context.Context, key, task string) (*record.PullRequest, readFinds, error) {
	recorded, err := issueRecord(ctx, w.pool, w.records, key, task)
	if err != nil || recorded.issue == nil || !recorded.judged {
		return nil, readUnfinished, err
	}
	issue, pr := recorded.issue, recorded.pullRequest()
	if pr != nil && pr.State == record.PullRequestOpen {
		return pr, 0, nil
	}
	if issue.GitHubRepo == "" {
		return nil, readUnfinished, nil
	}
	branch := recorded.branch
	// The stream's position just before the list is the point each opened it applies records its
	// pull request at (intake.PullRequestOpened.StreamAt), so the facts intake kept for it apply
	// in stream order; a position that cannot be read fails the read, as a failed list does.
	at, err := w.streamAt(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("read the stream's position before the list of the open pull requests of %s on %s: %w", issue.GitHubRepo, branch, err)
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	pulls, err := w.openPullRequestsOn(read, issue.GitHubRepo, branch)
	cancel()
	if err != nil {
		return nil, 0, fmt.Errorf("list the open pull requests of %s on %s: %w", issue.GitHubRepo, branch, err)
	}
	if len(pulls) == 0 {
		w.tellMissing(ctx, recorded, pr)
		return nil, 0, nil
	}
	repo := w.heardSpelling(issue.GitHubRepo)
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
		fact.StreamAt = at
		eventID := fmt.Sprintf("opened-read:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, repo, pull.Number, time.Now().UnixNano())
		if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
			return nil, foundOpened, fmt.Errorf("apply the open pull request %s#%d read from GitHub: %w", repo, pull.Number, err)
		}
	}
	again, err := issueRecord(ctx, w.pool, w.records, key, recorded.task)
	if err != nil {
		return nil, foundOpened, err
	}
	after := again.pullRequest()
	if after == nil || after.State != record.PullRequestOpen {
		w.log.Info("workflow: the workflow did not record the open pull request this read found; the next read of the issue applies it again",
			"repo", repo, "pullRequest", pulls[0].Number, "issue", key)
		return nil, foundOpened, nil
	}
	return after, foundOpened, nil
}

// tellMissing tells the architect of recorded's issue that the implementer of the task the read
// judges completed and GitHub lists no open pull request on that task's branch, with none open or
// merged recorded for that task either (intake.PullRequestMissing, which the workflow decides and
// tells: workflow's pullRequestMissing, which reads the task from the branch the fact names). The
// per-issue read reaches it where the pass once did: an implementer's completion queues the read
// of its own task's pull request (handoffCompleted), and the daemon's start reads each task whose
// implementer completed with no pull request recorded (readIssuesAtStart). A task in any other
// phase, a held one, or one whose record lets the implementation move, is told nothing, and only
// then is the handoff commit read, in a read-only transaction of its own, off the row of the
// implementer's step the task runs (issueRecords.implementing, record.StepRowOf), or the
// implementer's row now for a run with no plan rows (record.PhaseRowOf): an implementer that has
// recorded no handoff commit there is told nothing either. The event id names the issue's
// generation and the handoff commit, so the architect is told once per handoff commit, whichever
// read finds it, and again only for a completion at another commit. A failed apply is logged, and
// the next read of the issue tells it.
func (w *workflowRuntime) tellMissing(ctx context.Context, recorded issueRecords, pr *record.PullRequest) {
	step, implementing := recorded.implementing()
	if !implementing || record.LetsImplementationMove(pr) {
		return
	}
	issue := *recorded.issue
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
	implementer := record.PhaseRowOf(rows, claim.RoleImplementer)
	if recorded.planned {
		implementer, _ = record.StepRowOf(rows, claim.RoleImplementer, step.Task, step.Place.Position)
	}
	commit := implementer.HandoffCommit
	if commit == "" {
		return
	}
	branch := recorded.branch
	eventID := fmt.Sprintf("pull-request-missing:%s:%s:%d:%s", w.dispatchProject, issue.Key, issue.Generation, commit)
	w.log.Warn("workflow: GitHub lists no open pull request on the branch of a task whose implementer completed; telling its architect",
		"repo", issue.GitHubRepo, "issue", issue.Key, "task", recorded.task, "branch", branch, "handoff", commit)
	fact := intake.PullRequestMissing{Issue: issue.Key, Repo: issue.GitHubRepo, Branch: branch, HandoffCommit: commit}
	if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
		w.log.Warn("apply a missing pull request read from GitHub", "repo", issue.GitHubRepo, "issue", issue.Key, "error", err)
	}
}

// issueRecords is what the reads of an issue's pull requests read of its record, in one
// transaction (issueRecord): the issue, nil where it is not recorded; the task of its plan at its
// generation whose pull request the per-issue read judges, its branch (record.PlanTask.BranchOf)
// and whether it has one (judgedTask); whether the issue has plan rows at its generation; and each
// pull request of the issue's tasks, each task's own first among its rows, as its row alone
// (record.Store.TaskPullRequestRows).
type issueRecords struct {
	issue   *record.Issue
	task    string
	branch  string
	judged  bool
	planned bool
	prs     []record.PullRequest
}

// pullRequest is the own pull request of the task the per-issue read judges
// (record.PullRequest.Task, the first of that task's rows, record.Store.TaskPullRequestRows), nil
// for none: for a run with no plan rows, the issue's own, its row on the issue's branch.
func (r issueRecords) pullRequest() *record.PullRequest {
	if !r.judged {
		return nil
	}
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool { return pr.Task == r.task && (r.planned || pr.Branch == r.branch) })
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

// numbered is the pull request numbered number of repo among the issue's task pull requests, repo
// compared without case, nil for none.
func (r issueRecords) numbered(repo string, number int) *record.PullRequest {
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool { return pr.Number == number && strings.EqualFold(pr.Repo, repo) })
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

// implementing is the running step at implementing of the task the per-issue read judges, and
// whether that task stands there: for an issue whose plan holds any count of tasks, one among them,
// that task's running step there, unheld (record.Issue.RunningAt), and a held task, which waits on
// its owner, has none; for an issue with no plan rows, the zero step, where the issue stands in
// implementing.
func (r issueRecords) implementing() (record.RunningStep, bool) {
	if !r.planned {
		return record.RunningStep{}, r.issue.Phase == phase.Implementing
	}
	steps := r.issue.RunningAt(phase.Implementing)
	at := slices.IndexFunc(steps, func(step record.RunningStep) bool { return step.Task == r.task && !step.Held })
	if at < 0 {
		return record.RunningStep{}, false
	}
	return steps[at], true
}

// judgedTask is the task of stored, the plan of an issue at its generation, whose pull request the
// per-issue read judges, and whether it has one, for a plan of any count of tasks, one among them:
// the task named, which a completion names (handoffCompleted) or the start lists
// (issuesInWorkflow), none where the plan holds no such task; else the task whose step the issue's
// implementer runs or ran last (implementer's record.PhaseRow.StepTask), where the plan holds it;
// else, for an implementer's row raised before the plan, which names no step, or one of a task a
// later version took off the plan, the task that merges (record.StoredPlan.MergingTask), none where
// no one task merges. So the one task of a plan of one is judged whatever the row names, as the
// issue's own pull request was. An issue with no plan rows judges its own work, the zero task, on
// the issue's branch.
func judgedTask(stored *record.StoredPlan, implementer record.PhaseRow, named string) (record.PlanTask, bool) {
	switch {
	case stored == nil:
		return record.PlanTask{}, true
	case named != "":
		return stored.TaskOf(named)
	}
	if task, ok := stored.TaskOf(implementer.StepTask); ok {
		return task, true
	}
	merging, _ := stored.MergingTask()
	return stored.TaskOf(merging)
}

// implementerDecides says whether the implementer's phases row can change what judgedTask answers
// for stored and named, so that issueRecord reads the phases rows only where it can. judgedTask
// answers before it reads the row where stored is nil (the zero task) and where a task is named
// (TaskOf(named)). Otherwise it answers TaskOf(StepTask), StepTask being the task the row names
// ("" for no row, read as the zero row), where the plan holds that task, and else TaskOf(merging),
// merging being the task that merges ("" where no one task does). Where every task of the plan is
// merging - a plan of one task that merges, or a plan of none - TaskOf finds a task only for
// merging, so each row, and no row, is answered TaskOf(merging). So the row decides only where the
// plan holds a task other than the one that merges, as a plan of several tasks does.
func implementerDecides(stored *record.StoredPlan, named string) bool {
	if stored == nil || named != "" {
		return false
	}
	merging, _ := stored.MergingTask()
	return slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.Task != merging })
}

// issueRecord is key's records as the reads of its pull requests read them (issueRecords), in one
// read-only transaction, for the task named (judgedTask; "" for the task the record judges): what
// the per-issue read reads before it reads GitHub and again after it records what it read
// (issuePullRequest), and what the start's reads read by branch (startReadPull, startReadFailed).
// The implementer's phases row is read only where it can change the task judged
// (implementerDecides). The pull requests are their rows alone (record.Store.TaskPullRequestRows),
// with none of what they remember of their settled heads: each caller reads their columns to decide
// what to read of GitHub, or which pull request to hand on, and builds the facts it applies from
// them, and none writes the record back.
func issueRecord(ctx context.Context, pool *store.Pool, records record.Store, key, named string) (issueRecords, error) {
	var read issueRecords
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if read.issue, err = records.Issue(ctx, tx, key); err != nil || read.issue == nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, read.issue.Generation)
		if err != nil {
			return err
		}
		var implementer record.PhaseRow
		if implementerDecides(stored, named) {
			rows, err := records.Phases(ctx, tx, key)
			if err != nil {
				return err
			}
			implementer = record.PhaseRowOf(rows, claim.RoleImplementer)
		}
		task, judged := judgedTask(stored, implementer, named)
		read.task, read.branch, read.judged, read.planned = task.Task, task.BranchOf(key), judged, stored != nil
		read.prs, err = records.TaskPullRequestRows(ctx, tx, key)
		return err
	}); err != nil {
		return issueRecords{}, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return read, nil
}

// readIssuesAtStart reads the pull requests the daemon works once as the runtime starts: every open
// pull request recorded, each by its repository and number (readNumberedPullRequest), whichever
// task's it is, the linked ones in other repositories and the second pull requests of a branch
// among them, and the pull request GitHub holds for each task whose branch the record holds none
// open or merged for (readIssuePullRequest), which this read looks up by the branch of the task the
// start lists. It is what covers a daemon that was down while GitHub made the deliveries nothing
// redelivers. A read that fails is logged and the boot goes on; the record's open pull request is
// handed to the reads of its base (startReadFailed), under its own repository and number, so a
// second pull request of the same issue whose read fails too is followed beside it: a follow of
// its head (followOnBase), or for an issue in merging the one read the start read did not make
// (classify.MergeStateReadOnce). A run of null `mergeable` reads the record holds asks the round
// again (readFailed): a round that waits quietly on the head has no handoff coming that would read
// it. GitHub's rate limit ends the start read there, because every read after it on the same
// installation meets the same limit, and the panes share it; the hand-off makes no GitHub call, so
// the limited read and every one after it are handed to the reads of their base all the same,
// which wait out the limit.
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
//
// Once it has made every read, or stops, it logs what it saw of GitHub beside the record each read
// started from (startReadComparison), from the answers those reads had anyway.
func (w *workflowRuntime) readIssuesAtStart(ctx context.Context) {
	var compared startReadComparison
	defer compared.report(ctx, w.log)
	reads, err := w.issuesInWorkflow(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("list the issues to read the pull request of as the daemon starts", "error", err)
		}
		return
	}
	for i, read := range reads {
		if ctx.Err() != nil {
			compared.leave(reads[i:])
			return
		}
		computing, found, err := w.readStartRead(ctx, read)
		compared.add(read.name(), found, err)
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
				"issue", read.issue, "task", read.task, "left", len(reads)-i, "error", err)
			compared.leave(reads[i+1:])
			for _, left := range reads[i:] {
				w.startReadFailed(ctx, left)
			}
			return
		}
		w.log.Warn("read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again, and with none its next handoff does",
			"issue", read.issue, "task", read.task, "error", err)
		w.startReadFailed(ctx, read)
	}
}

// readStartRead makes one read of the start (startRead): of the open pull request it names by its
// repository and number, or of the pull request of its task, which it looks up by that task's
// branch. It answers what the read found that the record lacked (readFinds).
func (w *workflowRuntime) readStartRead(ctx context.Context, read startRead) (bool, readFinds, error) {
	if read.pull.number > 0 {
		return w.readNumberedPullRequest(ctx, read.pull)
	}
	return w.readTaskPullRequest(ctx, read.issue, read.task)
}

// startReadPull is the pull request read's start read judged, the one a ladder of reads is queued
// for: the pull request it names, or the own pull request of its task the record holds now, and
// false for none.
func (w *workflowRuntime) startReadPull(ctx context.Context, read startRead) (pullRead, bool) {
	if read.pull.number > 0 {
		return read.pull, true
	}
	recorded, err := issueRecord(ctx, w.pool, w.records, read.issue, read.task)
	if err != nil {
		return pullRead{}, false
	}
	pr := recorded.pullRequest()
	if pr == nil || pr.State != record.PullRequestOpen {
		return pullRead{}, false
	}
	return pullReadOf(pr.Repo, pr.Number), true
}

// startReadFailed hands the open pull request the record holds for read to the reads of its base
// after the start read of it failed, and asks its round again for a run of null `mergeable` reads
// the record holds (readFailed), so the head is read, and a persistent null is told, though no
// handoff is coming. The pull request is the one read names, or the own pull request of read's
// task (issueRecord), so another task's pull request on the issue is not handed in its place. The
// reads of its base follow the head (followOnBase), except for an issue that stands in merging
// (classify.MergeStateReadOnce): its head sits in the merge queue, where GitHub answers `unknown`,
// and the start read was to be its one read, so its base's batch makes that one read in its place
// (readOnceOnBase). A read whose record cannot be read, or holds no open pull request, has nothing
// to hand.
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
		var task issueRecords
		task, err = issueRecord(ctx, w.pool, w.records, read.issue, read.task)
		recorded, pr = task.issue, task.pullRequest()
	}
	if err != nil || pr == nil || pr.State != record.PullRequestOpen {
		if err != nil && ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read failed; its next handoff reads it", "issue", read.issue, "task", read.task, "error", err)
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

// issuesInWorkflow is every read the start makes (startRead), in the order of their issues, tasks
// and pull requests: each open pull request recorded, by its repository and number, whichever
// issue and task it is of (a linked pull request in another repository and a second pull request
// of a branch among them), so each is read; each task whose implementer completed with none open or
// merged recorded on that task's branch, though another task's may be open
// (record.Store.HandedOffWithoutOpenOrMergedPullRequest), whose pull request GitHub may hold open
// with its opened lost: of a plan of several tasks that task by its id, read off its own
// implementer's step's row, and of a run with no plan rows or a plan of one task the task the
// record judges (""); and each task of an issue in the workflow that has begun and whose branch the
// record holds no open or merged pull request on (taskBranchesUnrecorded), whose branch GitHub may
// hold an open pull request on with its opened lost (dispatch://INFRA-5910 D3). An issue with none
// of these - one still being planned - has no pull request to read, and costs no GitHub call.
func (w *workflowRuntime) issuesInWorkflow(ctx context.Context) ([]startRead, error) {
	var open []record.PullRequest
	var waiting []record.HandedOff
	var unrecorded []taskRead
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
		reads = append(reads, startRead{issue: handedOff.Issue.Key, task: handedOff.Task})
	}
	for _, read := range unrecorded {
		reads = append(reads, startRead{issue: read.issue, task: read.task})
	}
	slices.SortFunc(reads, compareStartReads)
	return slices.Compact(reads), nil
}

// taskBranchesUnrecorded is each task of each issue of the project in the workflow that has begun
// (running or done) and whose branch the record holds no open or merged pull request on, in the
// issue's repository: the tasks whose pull request a webhook lost leaves the record without, and
// which the start reads by their branch (issuePullRequest). A task of a plan of several is named by
// its id, and the one task of a plan of one as the task the record judges (""), as the hand-offs the
// start lists name it (record.Store.HandedOffWithoutOpenOrMergedPullRequest), so one read reads it.
// A task that has begun and opened no pull request yet costs one list of its branch and tells
// nobody (tellMissing tells only an implementing task whose implementer completed).
func (w *workflowRuntime) taskBranchesUnrecorded(ctx context.Context, tx pgx.Tx) ([]taskRead, error) {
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
	var unrecorded []taskRead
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
			if slices.ContainsFunc(pulls[issue.Key], func(pr record.PullRequest) bool {
				return pr.Branch == branch && record.LetsImplementationMove(&pr)
			}) {
				continue
			}
			read := taskRead{issue: issue.Key}
			if len(stored.Tasks) > 1 {
				read.task = task.Task
			}
			unrecorded = append(unrecorded, read)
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
// request named, of the own pull request of task of issue, which the read looks up by that task's
// branch ("" for the task the record judges: judgedTask).
type startRead struct {
	issue string
	task  string
	pull  pullRead
}

// compareStartReads orders reads by their issues, then their tasks, then their pull requests.
func compareStartReads(a, b startRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.task, b.task), comparePullReads(a.pull, b.pull))
}

// name is how the start read's comparison names read (startReadComparison): the pull request it
// reads, by its repository and number, or else its issue and the task whose branch it looks up.
func (read startRead) name() string {
	switch {
	case read.pull.number > 0:
		return fmt.Sprintf("%s#%d", read.pull.repo, read.pull.number)
	case read.task != "":
		return read.issue + " task " + read.task
	}
	return read.issue
}

// readFinds is what one read of a pull request saw on GitHub that the record it started from
// lacked, a bit for each kind of fact: a head (followHead's move), a deciding review
// (readReviews), an open pull request (issuePullRequest), a merge or an unmerged close
// (recordReadEnd), a base and a count of open review requests (applyMergeabilityAnswer).
// readUnfinished marks a missing comparison, including a row that disappeared between selecting
// it and starting its read, and a read whose head follow or apply failed, which saw what its other
// bits say and did not record it.
type readFinds uint8

const (
	foundHead readFinds = 1 << iota
	foundReview
	foundOpened
	foundMerged
	foundClosed
	foundBase
	foundReviewRequests
	readUnfinished
)

// startReadComparedLine is the line the start read logs once it has made every read
// (startReadComparison.report).
const startReadComparedLine = "github: the start read compared what GitHub holds with the record"

// startReadComparison is what the start read saw of GitHub beside the record each read started
// from, the evidence a change weighs before it drops the start read (dispatch://INFRA-3663,
// t-events-boot): how many reads finished, how many of those found nothing the record lacked, the
// reads that found each kind of fact (readFinds), and the reads that failed, did not finish or
// were not made. It is taken from the answers the reads had anyway, and asks GitHub nothing. A
// find is a delivery the stream never got, or one the replay, which runs beside the start read,
// had not applied yet.
type startReadComparison struct {
	read, matched                          int
	heads, reviews, opened, merged, closed []string
	bases, reviewRequests                  []string
	unread                                 []string
}

// add counts the start read named name: one that failed or did not finish as unread, any other
// as read, matched where it found nothing; and each under every kind of fact it found, so a find
// the read saw and did not record is listed beside its unread.
func (c *startReadComparison) add(name string, found readFinds, err error) {
	if err != nil || found&readUnfinished != 0 {
		c.unread = append(c.unread, name)
	} else {
		c.read++
		if found == 0 {
			c.matched++
		}
	}
	for _, kind := range [...]struct {
		bit   readFinds
		names *[]string
	}{{foundHead, &c.heads}, {foundReview, &c.reviews}, {foundOpened, &c.opened}, {foundMerged, &c.merged}, {foundClosed, &c.closed},
		{foundBase, &c.bases}, {foundReviewRequests, &c.reviewRequests}} {
		if found&kind.bit != 0 {
			*kind.names = append(*kind.names, name)
		}
	}
}

// leave counts each of reads, which the start read did not make, as unread.
func (c *startReadComparison) leave(reads []startRead) {
	for _, read := range reads {
		c.unread = append(c.unread, read.name())
	}
}

// report logs the comparison once (startReadComparedLine): complete only where every read
// finished and there was one, since a start read that compared nothing is no clean comparison;
// a warning where a read found something or did not finish, unless the daemon is stopping, whose
// stop cuts the start read short by design.
func (c *startReadComparison) report(ctx context.Context, log *slog.Logger) {
	level := slog.LevelInfo
	if ctx.Err() == nil && (len(c.unread) > 0 || c.matched < c.read) {
		level = slog.LevelWarn
	}
	log.Log(ctx, level, startReadComparedLine, "complete", c.read > 0 && len(c.unread) == 0, "read", c.read, "matched", c.matched,
		"heads", c.heads, "reviews", c.reviews, "opened", c.opened, "merged", c.merged, "closed", c.closed,
		"bases", c.bases, "reviewRequests", c.reviewRequests, "unread", c.unread)
}

// taskRead is one read of the pull request of one task of an issue: one a completion asks for
// (handoffCompleted), naming the task of its plan whose step completed, or one the start makes of a
// task whose branch the record holds no pull request open or merged on (taskBranchesUnrecorded);
// "" for an issue with no plan rows, and for a read of the task the record judges (judgedTask).
type taskRead struct {
	issue, task string
}

// compareTaskReads orders reads by their issues and then their tasks.
func compareTaskReads(a, b taskRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.task, b.task))
}

// handoffCompleted queues the read of the pull request of task, the task of issue's plan whose step
// completed ("" for an issue with no plan rows), for readHandedOff, once the API has recorded a
// worker's completion of its phase (the handoff route's own hook): the daemon decides that task's
// next step on its pull request's state, and this is when it is read. It only records the read and
// wakes it, so the route answers the agent without waiting for GitHub, and the read runs on the
// runtime's own goroutine, outside the completion's transaction.
func (w *workflowRuntime) handoffCompleted(issue, task string) {
	w.handedOff.add(taskRead{issue: issue, task: task})
}

// readHandedOff makes each read handoffCompleted queued, until ctx ends: each wake takes every read
// queued since the last one, in the order of their issues and tasks, and makes each once
// (readIssuePullRequest). A read that fails is logged and nothing is queued again: the task's next
// handoff, and the daemon's next start, read it again. Unlike the start read, a read that finds
// GitHub still computing the head's merge queues no ladder of its own. The workflow
// decides separately whether a head or base move or a review round needs a read.
func (w *workflowRuntime) readHandedOff(ctx context.Context) {
	for {
		reads, ok := w.handedOff.take(ctx)
		if !ok {
			return
		}
		for _, read := range reads {
			if ctx.Err() != nil {
				return
			}
			if _, err := w.readIssuePullRequest(ctx, read.issue, read.task); err != nil {
				w.log.Warn("read the pull request of an issue whose agent handed off; the record stands as it was until the next read",
					"issue", read.issue, "task", read.task, "error", err)
			}
		}
	}
}
