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

const issueRead = 30 * time.Second

func (w *workflowRuntime) readIssuePullRequest(ctx context.Context, issue, task string) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequest(ctx, issue, task)
	if err != nil || recorded == nil {
		return false, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

func (w *workflowRuntime) readNumberedPullRequest(ctx context.Context, pull pullRead) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.pullRequestRow(ctx, pull)
	if err != nil || recorded == nil || recorded.State != record.PullRequestOpen {
		return false, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

func (w *workflowRuntime) readLeftPullRequest(ctx context.Context, pull pullRead) error {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.pullRequestRow(ctx, pull)
	if err != nil || recorded == nil || recorded.State != record.PullRequestOpen {
		return err
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	_, got, err := w.readPullRequest(read, *recorded)
	cancel()
	if err != nil {
		return fmt.Errorf("read pull request %s#%d, which its issue left on another repository: %w", recorded.Repo, recorded.Number, err)
	}
	_, err = w.recordReadEnd(ctx, *recorded, got, time.Now().UTC())
	return err
}

func (w *workflowRuntime) readRecordedPullRequest(ctx context.Context, pr record.PullRequest) (bool, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := w.readPullRequest(read, pr)
	cancel()
	if err != nil {
		return false, fmt.Errorf("read pull request %s#%d and its mergeability: %w", pr.Repo, pr.Number, err)
	}

	answeredAt := time.Now().UTC()
	readAt := answeredAt
	if !pull.Merged {
		if pr, err = w.followHead(ctx, github, pr, pull); err != nil {
			if ctx.Err() != nil {
				return false, nil
			}

			w.log.Warn("follow the head GitHub shows for an issue's pull request; this read judges it at the recorded head",
				"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "recorded", pr.HeadSHA, "head", pull.Head.SHA, "error", err)
		}
		pull, readAt = w.readMergeabilityAnswer(ctx, pr, pull, readAt)
	}
	if ended, err := w.recordReadEnd(ctx, pr, pull, answeredAt); ended {
		return false, err
	}
	fact, err := w.applyMergeabilityAnswer(ctx, pr, pull, readAt, w.mergeabilityEventID(pr, answeredAt))
	if err != nil && ctx.Err() == nil {
		w.log.Warn("apply whether a pull request's head can be merged into its base; the issue's next read applies it again",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pull.Head.SHA, "error", err)
	}
	return pull.State == "open" && (pull.mergeability() == record.MergeabilityUnknown || answerIncomplete(fact)), nil
}

func (w *workflowRuntime) startReadOwed(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (bool, error) {
	if pr.MergeState == record.MergeStateUnread ||
		pr.Mergeability != record.MergeabilityMergeable && pr.Mergeability != record.MergeabilityConflicting ||
		classify.MergeAnswerIncomplete(pr) || pr.BaseMoved != "" {
		return true, nil
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("open the savepoint the start's debt of pull request %s#%d is read under: %w", pr.Repo, pr.Number, err)
	}
	owed, err := w.engine.MergeStateReadOwed(ctx, savepoint, pr)
	if err == nil {
		return owed, savepoint.Commit(ctx)
	}
	if ended := savepoint.Rollback(ctx); ended != nil {
		return false, errors.Join(err, fmt.Errorf("roll back the savepoint of the start's debt of pull request %s#%d: %w", pr.Repo, pr.Number, ended))
	}
	if ctx.Err() == nil {
		w.log.Warn("cannot decide whether the start owes a pull request a read; reading it",
			"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "error", err)
	}
	return true, nil
}

type retainedReviewPullTarget struct {
	issue   record.Issue
	task    record.PlanTask
	run     record.Run
	receipt record.RetainedReviewReceipt
}

func (w *workflowRuntime) retainedReviewPullTarget(ctx context.Context, tx pgx.Tx, key string, payload record.PullRequestBranchRead) (*retainedReviewPullTarget, error) {
	request := payload.Retained
	if request == nil || len(payload.Branches) != 1 {
		return nil, nil
	}
	issue, err := w.records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	if issue.Generation != payload.Generation || record.Stopped(*issue) || !strings.EqualFold(issue.GitHubRepo, payload.Repo) {
		return nil, nil
	}
	plan, err := w.records.Plan(ctx, tx, key, issue.Generation)
	if err != nil || plan == nil {
		return nil, err
	}
	task, found := plan.TaskOf(request.Task)
	if !found || task.BranchOf(key) != payload.Branches[0] {
		return nil, nil
	}
	run, found, err := w.records.LatestRun(ctx, tx, key, task.Place.StepPlace(task.Task))
	if err != nil || !found {
		return nil, err
	}
	if run.Ref.Task() != task.ID || run.Claim != request.Claim || run.Entry.Entry != request.Entry {
		return nil, nil
	}
	target, ok := record.RetainedReviewOf(*issue, plan, run)
	if !ok || target.ResultOf(&request.Receipt) != record.RetainedReviewChanged {
		return nil, nil
	}
	input, found := plan.TaskOf(task.Needs[0])
	if !found || input.PassedHead != target.InputHead || !input.State.StepsPassed() {
		return nil, nil
	}
	receipt, err := w.records.RetainedReview(ctx, tx, run.Ref)
	if err != nil || receipt == nil || *receipt != request.Receipt {
		return nil, err
	}
	return &retainedReviewPullTarget{issue: *issue, task: task, run: run, receipt: *receipt}, nil
}

var errRetainedReviewPullStale = errors.New("the retained review's pull read no longer names its open attempt")

type retainedReviewOpenFence struct {
	workflow *workflowRuntime
	key      string
	payload  record.PullRequestBranchRead
}

func (f retainedReviewOpenFence) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, opened := fact.(intake.PullRequestOpened); !opened {
		return intake.Result{}, nil
	}
	retained, err := f.workflow.retainedReviewPullTarget(ctx, tx, f.key, f.payload)
	if err != nil {
		return intake.Result{}, err
	}
	if retained == nil {
		return intake.Result{}, errRetainedReviewPullStale
	}
	return intake.Result{}, nil
}

func (w *workflowRuntime) readRetainedReviewPullRequest(ctx context.Context, key string, payload record.PullRequestBranchRead) error {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	var retained *retainedReviewPullTarget
	var prs []record.PullRequest
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		retained, err = w.retainedReviewPullTarget(ctx, tx, key, payload)
		if err != nil || retained == nil {
			return err
		}
		prs, err = w.records.TaskPullRequestRows(ctx, tx, key)
		return err
	})
	if err != nil || retained == nil {
		return err
	}
	recorded := issueRecords{
		issue: &retained.issue, task: retained.task.Task, branch: retained.task.BranchOf(key),
		judged: true, ran: true, prs: prs,
	}
	fence := retainedReviewOpenFence{workflow: w, key: key, payload: payload}
	pull, err := w.discoverIssuePullRequest(ctx, recorded, append([]intake.Handler{fence}, w.handlers...))
	if errors.Is(err, errRetainedReviewPullStale) {
		return nil
	}
	if err != nil {
		return err
	}
	if pull == nil {
		return w.readRetainedMergedPullRequest(ctx, retained.issue, retained.task, retained.run, retained.receipt, payload)
	}
	_, err = w.readRecordedPullRequest(ctx, *pull)
	return err
}

func (w *workflowRuntime) issuePullRequest(ctx context.Context, key, task string) (*record.PullRequest, error) {
	recorded, err := issueRecord(ctx, w.pool, w.records, key, task)
	if err != nil || recorded.issue == nil || !recorded.judged {
		return nil, err
	}
	return w.discoverIssuePullRequest(ctx, recorded, w.handlers)
}

func (w *workflowRuntime) discoverIssuePullRequest(ctx context.Context, recorded issueRecords, handlers []intake.Handler) (*record.PullRequest, error) {
	issue, pr := recorded.issue, recorded.pullRequest()
	if pr != nil && pr.State == record.PullRequestOpen {
		return pr, nil
	}
	if issue.GitHubRepo == "" {
		return nil, nil
	}
	key, branch := issue.Key, recorded.branch

	at, err := w.streamAt(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the stream's position before the list of the open pull requests of %s on %s: %w", issue.GitHubRepo, branch, err)
	}
	read, cancel := context.WithTimeout(ctx, issueRead)
	pulls, err := w.openPullRequestsOn(read, issue.GitHubRepo, branch)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("list the open pull requests of %s on %s: %w", issue.GitHubRepo, branch, err)
	}
	if len(pulls) == 0 {
		w.tellMissing(ctx, recorded, pr)
		return nil, nil
	}
	repo := w.heardSpelling(issue.GitHubRepo)

	slices.SortFunc(pulls, func(a, b githubrest.PullRequest) int { return cmp.Compare(a.Number, b.Number) })
	for _, pull := range pulls {

		w.log.Warn("workflow: GitHub holds an open pull request for an issue the daemon records none for; applying the opened its webhook would",
			"repo", repo, "pullRequest", pull.Number, "issue", key, "branch", branch, "head", pull.Head.SHA, "updated_at", pull.UpdatedAt)

		fact := intake.OpenedOn(repo, branch, pull)
		fact.Reopened = recorded.numbered(repo, pull.Number) != nil
		fact.StreamAt = at
		eventID := fmt.Sprintf("opened-read:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, repo, pull.Number, time.Now().UnixNano())
		if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, handlers...); err != nil {
			return nil, fmt.Errorf("apply the open pull request %s#%d read from GitHub: %w", repo, pull.Number, err)
		}
	}
	again, err := issueRecord(ctx, w.pool, w.records, key, recorded.task)
	if err != nil {
		return nil, err
	}
	after := again.pullRequest()
	if after == nil || after.State != record.PullRequestOpen {
		w.log.Info("workflow: the workflow did not record the open pull request this read found; the next read of the issue applies it again",
			"repo", repo, "pullRequest", pulls[0].Number, "issue", key)
		return nil, nil
	}
	return after, nil
}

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
	implementer, _ := record.StepRowOf(rows, claim.RoleImplementer, step.Task, step.Place)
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

type issueRecords struct {
	issue  *record.Issue
	task   string
	branch string
	judged bool
	plan   *record.StoredPlan
	ran    bool
	named  *record.RunPullRequest
	prs    []record.PullRequest
}

func (r issueRecords) pullRequest() *record.PullRequest {
	if !r.judged {
		return nil
	}
	if r.ran {
		return record.PullRequestOfRunIn(r.prs, r.named)
	}
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool { return pr.Task == r.task && (r.plan != nil || pr.Branch == r.branch) })
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

func judgedRun(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, task record.PlanTask, runs []record.Run,
	read bool,
) (bool, *record.RunPullRequest, error) {
	if !task.Place.Started() {
		return false, nil, nil
	}
	if read {
		place := task.Place.StepPlace(task.Task)
		for i := range runs {
			run := &runs[i]
			if run.Ref.Place() == place && run.Ref.Generation() == issue.Generation {
				return true, run.PullRequest, nil
			}
		}
		return false, nil, nil
	}
	named, ran, err := records.LatestRunPullRequest(ctx, tx, task.ID, task.Place)
	return ran, named, err
}

func (r issueRecords) numbered(repo string, number int) *record.PullRequest {
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool { return pr.Number == number && strings.EqualFold(pr.Repo, repo) })
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

func (r issueRecords) implementing() (record.StepPlace, bool) {
	if r.plan == nil {
		return record.StepPlace{}, false
	}
	task, found := r.plan.TaskOf(r.task)
	if !found || task.StepWait != record.StepWaitNone {
		return record.StepPlace{}, false
	}
	merging, _ := r.plan.MergingTask()
	at, _ := record.StandingOfTask(*r.issue, task, record.Line(r.plan.Steps[task.Task], task.Task == merging))
	return task.Place.StepPlace(task.Task), at == phase.Implementing
}

func judgedTask(stored *record.StoredPlan, implementer, named string) (record.PlanTask, bool) {
	switch {
	case stored == nil:
		return record.PlanTask{}, true
	case named != "":
		return stored.TaskOf(named)
	}
	if task, ok := stored.TaskOf(implementer); ok {
		return task, true
	}
	merging, _ := stored.MergingTask()
	return stored.TaskOf(merging)
}

func implementerTask(issue record.Issue, runs []record.Run) string {
	task := ""
	for _, run := range runs {
		if run.Role != claim.RoleImplementer || run.Ref.Generation() != issue.Generation {
			continue
		}
		if of := run.Ref.Task().String(); task == "" {
			task = of
		} else if of != task {
			return ""
		}
	}
	return task
}

func implementerDecides(stored *record.StoredPlan, named string) bool {
	if stored == nil || named != "" {
		return false
	}
	merging, _ := stored.MergingTask()
	return slices.ContainsFunc(stored.Tasks, func(task record.PlanTask) bool { return task.Task != merging })
}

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
		var implementer string
		var runs []record.Run
		runsRead := implementerDecides(stored, named)
		if runsRead {
			if runs, err = records.Runs(ctx, tx, []string{key}); err != nil {
				return err
			}
			implementer = implementerTask(*read.issue, runs)
		}
		task, judged := judgedTask(stored, implementer, named)
		read.task, read.branch, read.judged, read.plan = task.Task, task.BranchOf(key), judged, stored
		if judged && stored != nil {
			if read.ran, read.named, err = judgedRun(ctx, tx, records, *read.issue, task, runs, runsRead); err != nil {
				return err
			}
		}
		read.prs, err = records.TaskPullRequestRows(ctx, tx, key)
		return err
	}); err != nil {
		return issueRecords{}, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return read, nil
}

func (w *workflowRuntime) readIssuesAtStart(ctx context.Context) {
	caughtUp := w.awaitGitHubBacklog(ctx)
	if ctx.Err() != nil {
		return
	}
	reads, skipped, err := w.issuesInWorkflow(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("list the issues to read the pull request of as the daemon starts", "error", err)
		}
		return
	}
	owed, failed := 0, 0
	for _, read := range reads {
		if read.pull.number > 0 {
			owed++
		}
	}
	defer func() {
		w.log.Info("boot_read_summary", "owed", owed, "skipped", skipped, "failed", failed, "backlog_caught_up", caughtUp)
	}()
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

			w.log.Error("read an issue's pull request as the daemon starts: GitHub's rate limit; the start reads no more issues: each one left with an open pull request goes to the reads of its base, and one with none open is read at its next handoff",
				"issue", read.issue, "task", read.task, "left", len(reads)-i, "error", err)
			for _, left := range reads[i:] {
				if left.pull.number > 0 {
					failed++
				}
				w.startReadFailed(ctx, left)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		if read.pull.number > 0 {
			failed++
		}
		if read.left {
			w.log.Warn("read a pull request its issue left on another repository as the daemon starts; the next start reads it again",
				"issue", read.issue, "repo", read.pull.repo, "pullRequest", read.pull.number, "error", err)
		} else {
			w.log.Warn("read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again, and with none its next handoff does",
				"issue", read.issue, "task", read.task, "error", err)
		}
		w.startReadFailed(ctx, read)
	}
}

func (w *workflowRuntime) readStartRead(ctx context.Context, read startRead) (bool, error) {
	if read.left {
		return false, w.readLeftPullRequest(ctx, read.pull)
	}
	if read.pull.number > 0 {
		return w.readNumberedPullRequest(ctx, read.pull)
	}
	return w.readIssuePullRequest(ctx, read.issue, read.task)
}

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

func (w *workflowRuntime) startReadFailed(ctx context.Context, read startRead) {
	if read.left {
		return
	}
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

func (w *workflowRuntime) issuesInWorkflow(ctx context.Context) ([]startRead, int, error) {
	var reads []startRead
	var skipped int
	var waiting []record.HandedOff
	var unrecorded []taskRead
	var passedOver, unnamed int
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		passedOver, unnamed, skipped = 0, 0, 0
		prs, err := w.records.OpenPullRequests(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		issues, err := w.unlinkedRowIssues(ctx, tx, prs)
		if err != nil {
			return err
		}
		reads = reads[:0]
		for at := range prs {
			pr := &prs[at]
			issue := issues[pr.Issue]
			if !pr.Linked && issue != nil && issue.GitHubRepo == "" {
				unnamed++
				continue
			}
			if w.engine.LeftBehind(issue, pr) {
				if record.InWorkflow(*issue) {
					reads = append(reads, startRead{issue: pr.Issue, pull: pullReadOf(pr.Repo, pr.Number), left: true})
				} else {
					passedOver++
				}
				continue
			}
			owed, err := w.startReadOwed(ctx, tx, *pr)
			if err != nil {
				return err
			}
			if owed {
				reads = append(reads, startRead{issue: pr.Issue, pull: pullReadOf(pr.Repo, pr.Number)})
			} else {
				skipped++
			}
		}
		if waiting, err = w.records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, w.dispatchProject); err != nil {
			return err
		}
		unrecorded, err = w.taskBranchesUnrecorded(ctx, tx)
		return err
	}); err != nil {
		return nil, 0, err
	}
	if passedOver > 0 {
		w.log.Info("the start reads no open pull request its issue left on another repository, since the issue is out of the workflow",
			"pullRequests", passedOver)
	}
	if unnamed > 0 {
		w.log.Info("the start reads no open pull request whose issue's record names no GitHub repository yet",
			"pullRequests", unnamed)
	}
	for _, handedOff := range waiting {
		reads = append(reads, startRead{issue: handedOff.Issue.Key, task: handedOff.Run.Task().String()})
	}
	for _, read := range unrecorded {
		reads = append(reads, startRead{issue: read.issue, task: read.task})
	}
	slices.SortFunc(reads, compareStartReads)
	return slices.Compact(reads), skipped, nil
}

func (w *workflowRuntime) unlinkedRowIssues(ctx context.Context, tx pgx.Tx, prs []record.PullRequest) (map[string]*record.Issue, error) {
	keys := make([]string, 0, len(prs))
	for at := range prs {
		if !prs[at].Linked {
			keys = append(keys, prs[at].Issue)
		}
	}
	issues, err := w.records.IssuesOf(ctx, tx, w.dispatchProject, keys)
	if err != nil {
		return nil, err
	}
	return recordsByKey(issues), nil
}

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
			unrecorded = append(unrecorded, taskRead{issue: issue.Key, task: task.Task})
		}
	}
	return unrecorded, nil
}

type pullRead struct {
	repo   string
	number int
}

func pullReadOf(repo string, number int) pullRead {
	return pullRead{repo: strings.ToLower(repo), number: number}
}

func comparePullReads(a, b pullRead) int {
	return cmp.Or(cmp.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number))
}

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

type startRead struct {
	issue string
	task  string
	pull  pullRead
	left  bool
}

func compareStartReads(a, b startRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.task, b.task), comparePullReads(a.pull, b.pull))
}

type taskRead struct {
	issue, task string
}

func compareTaskReads(a, b taskRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.task, b.task))
}

func (w *workflowRuntime) queueTaskPullRequest(issue, task string) {
	w.taskPullReads.add(taskRead{issue: issue, task: task})
}

func (w *workflowRuntime) readQueuedTaskPullRequests(ctx context.Context) {
	for {
		reads, ok := w.taskPullReads.take(ctx)
		if !ok {
			return
		}
		for _, read := range reads {
			if ctx.Err() != nil {
				return
			}
			if _, err := w.readIssuePullRequest(ctx, read.issue, read.task); err != nil {
				w.log.Warn("read the pull request of the queued task; the record stands as it was until the next read",
					"issue", read.issue, "task", read.task, "error", err)
			}
		}
	}
}
