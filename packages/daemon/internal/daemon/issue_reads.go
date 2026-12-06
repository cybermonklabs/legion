package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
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

// readIssuePullRequest reads the pull request of one task of an issue from GitHub and applies what
// it shows, as the webhook would have: the head GitHub holds it at (followHead, and the pushes that
// reached it), whether that head can be merged into its base and GitHub's own merge state
// (applyMergeability), and a deciding review the daemon has not recorded (readReviews), in that
// order. The task is the one a completion names, or the one of an implementer's handoff the start
// lists that waits for its pull request (taskRead). A read naming no task calls
// readIssuePullRequestSelectedTask, which reads the record-selected task or the issue's own pull
// request for a run with no plan rows, and an open pull request the start lists is read by its
// branch (readIssuePullRequestOnBranch). A task with no open pull request recorded is looked up by
// its branch instead (openPullRequestOn).
// The opened its webhook would have carried is
// applied first, so the reads that follow judge the pull request that leaves.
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
// Every fact it applies goes through intake.ApplyFact under an event id of its own, and the
// workflow's own fences decide each against the record: a second read of a pull request nothing
// changed on records the moment of the read and nothing else (applyMergeability,
// record.PullRequest.StateReadAt), which is what tells a head read a minute ago from one nothing
// has read for a day. A failed read is returned to the caller, which
// logs it; the record then stands as it was, and the next read of the issue asks again.
//
// It answers the pull request it read when GitHub is still computing the merge of its head: its
// read found the pull request open with `mergeable` null, or an answer the readers read again
// (answerIncomplete: `unknown`, or `blocked` missing part of what the round decides it on), and
// nil for any other answer. The start read queues a ladder of reads for that pull request
// (mergeTargetOf), unless its issue stands in merging (readIssuesAtStart, ladderAtStart), which a
// handoff's read does not.
// A read whose reviews read must stop - ctx ended, or GitHub's rate limit, which the ladder's reads
// would meet as well - answers nil.
func (w *workflowRuntime) readIssuePullRequest(ctx context.Context, issue string, task record.TaskID) (*record.PullRequest, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequest(ctx, issue, task)
	if err != nil || recorded == nil {
		return nil, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

// readIssuePullRequestSelectedTask reads the task selected by the issue's record.
func (w *workflowRuntime) readIssuePullRequestSelectedTask(ctx context.Context, issue string) (*record.PullRequest, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequestSelectedTask(ctx, issue)
	if err != nil || recorded == nil {
		return nil, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

// readIssuePullRequestOnBranch reads the pull request of issue on branch, the record's key for it,
// whatever task the branch holds or none (issuePullRequestOnBranch): the start read of an open pull
// request it lists.
func (w *workflowRuntime) readIssuePullRequestOnBranch(ctx context.Context, issue, branch string) (*record.PullRequest, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequestOnBranch(ctx, issue, branch)
	if err != nil || recorded == nil {
		return nil, err
	}
	return w.readRecordedPullRequest(ctx, *recorded)
}

// readRecordedPullRequest applies GitHub's current observation of the selected row, and answers
// that row when GitHub is still computing the merge of its head (readIssuePullRequest).
func (w *workflowRuntime) readRecordedPullRequest(ctx context.Context, pr record.PullRequest) (*record.PullRequest, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := w.readPullRequest(read, pr)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("read pull request %s#%d and its mergeability: %w", pr.Repo, pr.Number, err)
	}
	// The moment GitHub's answer was in hand, taken before the head follow below: that follow can
	// make more GitHub calls and wait on the fact lock, and the stamp is the age of this answer, not
	// of the work that came after it (applyMergeability, record.PullRequest.StateReadAt).
	answeredAt := time.Now().UTC()
	if pr, err = w.followHead(ctx, github, pr, pull); err != nil {
		if ctx.Err() != nil {
			return nil, nil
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
		return nil, nil
	}
	if pull.State == "open" && (pull.mergeability() == record.MergeabilityUnknown || answerIncomplete(fact)) {
		return &pr, nil
	}
	return nil, nil
}

// issuePullRequest is the open pull request the per-issue read judges for key and the named task:
// the pull request of the task the read judges
// (issueRecords.task), the record's when it holds one open, and otherwise the one GitHub shows open
// on that task's branch (openPullRequestOn), applied as the intake.PullRequestOpened its webhook
// would have carried - naming the repository as that webhook's fact would (heardSpelling), a reopen
// when the record holds the same pull request closed - and read back as the workflow recorded it.
// It is nil for an issue the daemon does not record, one with no task to judge, one with no
// repository to read, one whose task's branch GitHub holds no open pull request on - which an
// implementing task's architect is told of (tellMissing) - and one whose opened the workflow
// declined, which leaves the record as it was and nothing for the reads that follow to judge.
func (w *workflowRuntime) issuePullRequest(ctx context.Context, key string, task record.TaskID) (*record.PullRequest, error) {
	recorded, err := issueRecord(ctx, w.pool, w.records, key, task)
	if err != nil {
		return nil, err
	}
	return w.issuePullRequestFromRecord(ctx, key, recorded)
}

// issuePullRequestSelectedTask finds the pull request of the record-selected task.
func (w *workflowRuntime) issuePullRequestSelectedTask(ctx context.Context, key string) (*record.PullRequest, error) {
	recorded, err := issueRecordSelectedTask(ctx, w.pool, w.records, key)
	if err != nil {
		return nil, err
	}
	return w.issuePullRequestFromRecord(ctx, key, recorded)
}

// issuePullRequestOnBranch finds the pull request of key on branch, the row of that branch
// (issueRecordOnBranch), as issuePullRequest finds a task's.
func (w *workflowRuntime) issuePullRequestOnBranch(ctx context.Context, key, branch string) (*record.PullRequest, error) {
	recorded, err := issueRecordOnBranch(ctx, w.pool, w.records, key, branch)
	if err != nil {
		return nil, err
	}
	return w.issuePullRequestFromRecord(ctx, key, recorded)
}

// issuePullRequestFromRecord finds and records the pull request on the branch recorded judges, and
// reads it back from the row of that branch (issueRecordOnBranch), the row the opened it applies
// writes.
func (w *workflowRuntime) issuePullRequestFromRecord(ctx context.Context, key string, recorded issueRecords) (*record.PullRequest, error) {
	if recorded.issue == nil || !recorded.judged {
		return nil, nil
	}
	issue, pr := recorded.issue, recorded.pullRequest()
	if pr != nil && pr.State == record.PullRequestOpen {
		return pr, nil
	}
	if issue.GitHubRepo == "" {
		return nil, nil
	}
	branch := recorded.branch
	read, cancel := context.WithTimeout(ctx, issueRead)
	pull, found, err := w.openPullRequestOn(read, issue.GitHubRepo, branch)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("list the open pull requests of %s on %s: %w", issue.GitHubRepo, branch, err)
	}
	if !found {
		w.tellMissing(ctx, recorded, pr)
		return nil, nil
	}
	repo := w.heardSpelling(issue.GitHubRepo)
	// The opened this read applies carries GitHub's updated_at and nothing of when the head
	// arrived: a listed review names the head it read in its own Legion footer
	// (intake.PullRequestReview), so no clock of this read is weighed against a review's.
	w.log.Warn("workflow: GitHub holds an open pull request for an issue the daemon records none for; applying the opened its webhook would",
		"repo", repo, "pullRequest", pull.Number, "issue", key, "branch", branch, "head", pull.Head.SHA, "updated_at", pull.UpdatedAt)
	// The base the list answer names goes with it, so a record found this way has the base its
	// reads of the merge state follow on (followOnBase) even when the detail read after it fails.
	fact := intake.PullRequestOpened{Repo: repo, Number: pull.Number, Branch: branch, Base: pull.Base.Ref, HeadSHA: pull.Head.SHA,
		Body: pull.Body, URL: pull.HTMLURL, UpdatedAt: pull.UpdatedAt, Reopened: pr != nil && pr.Number == pull.Number}
	eventID := fmt.Sprintf("opened-read:%s:%s:%s#%d:%d", w.dispatchProject, w.bootID, repo, pull.Number, time.Now().UnixNano())
	if _, err := intake.ApplyFact(ctx, w.pool, "github", eventID, fact, w.handlers...); err != nil {
		return nil, fmt.Errorf("apply the open pull request %s#%d read from GitHub: %w", repo, pull.Number, err)
	}
	again, err := issueRecordOnBranch(ctx, w.pool, w.records, key, branch)
	if err != nil {
		return nil, err
	}
	after := again.pullRequest()
	if after == nil || after.State != record.PullRequestOpen || after.Number != pull.Number {
		w.log.Info("workflow: the workflow did not record the open pull request this read found; the next read of the issue applies it again",
			"repo", repo, "pullRequest", pull.Number, "issue", key)
		return nil, nil
	}
	return after, nil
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
// implementer's one row for a run with no plan rows (record.NoPlanRowsRowOf): an implementer that
// has recorded no handoff commit there is told nothing either. The event id names the issue's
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
	implementer := record.NoPlanRowsRowOf(rows, claim.RoleImplementer)
	if recorded.planned {
		implementer, _ = record.StepRowOf(rows, claim.RoleImplementer, step.TaskID(), step.Place.Position)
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
// pull request of the issue, by task, as its row alone (record.Store.TaskPullRequestRows). A read
// of one branch (issueRecordOnBranch, onBranch) holds that branch and the row of that branch
// alone, and holds the task the branch holds and whether the issue has plan rows only when that
// row is missing or not open.
type issueRecords struct {
	issue    *record.Issue
	task     record.TaskID
	branch   string
	judged   bool
	planned  bool
	onBranch bool
	prs      []record.PullRequest
}

// pullRequest is the pull request of the task the per-issue read judges (record.PullRequest.Task),
// nil for none: for a run with no plan rows, the issue's own, its row on the issue's branch; and
// for a read of one branch, the row of that branch, whatever task it holds or none.
func (r issueRecords) pullRequest() *record.PullRequest {
	if !r.judged {
		return nil
	}
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool {
		if r.onBranch {
			return pr.Branch == r.branch
		}
		return pr.Task == r.task.String() && (r.planned || pr.Branch == r.branch)
	})
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

// implementing is the running step at implementing of the task the per-issue read judges, and
// whether that task stands there: for an issue whose plan holds any count of tasks, one among them,
// that task's running step there that no hold holds (record.Issue.RunningAt, HoldsStep), and a held
// task, which waits on its owner, has none, nor has a task whose step a hold of the issue from
// implementing holds; for an issue with no plan rows, the zero step, where the issue stands in
// implementing.
func (r issueRecords) implementing() (record.RunningStep, bool) {
	if !r.planned {
		return record.RunningStep{}, r.issue.Phase == phase.Implementing
	}
	steps := r.issue.RunningAt(phase.Implementing)
	at := slices.IndexFunc(steps, func(step record.RunningStep) bool { return step.Task == r.task.String() && !r.issue.HoldsStep(step) })
	if at < 0 {
		return record.RunningStep{}, false
	}
	return steps[at], true
}

// judgedTask reads the named task of stored, or the issue's own work for a run with no plan rows.
// It never selects another task when the plan does not hold the named task.
func judgedTask(stored *record.StoredPlan, named record.TaskID) (record.PlanTask, bool) {
	if stored == nil {
		return record.PlanTask{}, true
	}
	return stored.TaskOf(named)
}

// judgedTaskSelectedByRecord is the task a read that names no task judges: the issue's own work for
// a run with no plan rows, else the task that merges, which is the one task of a plan of one. Every
// such read is of a run with no plan rows or of a plan of one task (taskRead).
func judgedTaskSelectedByRecord(stored *record.StoredPlan) (record.PlanTask, bool) {
	if stored == nil {
		return record.PlanTask{}, true
	}
	merging, _ := stored.MergingTask()
	return stored.TaskOf(merging)
}

// issueRecord reads key's records for the named task in one read-only transaction.
// Pull requests are rows alone, with no settled-head history, and are never written back.
func issueRecord(ctx context.Context, pool *store.Pool, records record.Store, key string, named record.TaskID) (issueRecords, error) {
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
		task, judged := judgedTask(stored, named)
		read.task, read.branch, read.judged, read.planned = task.TaskID(), task.BranchOf(key), judged, stored != nil
		read.prs, err = records.TaskPullRequestRows(ctx, tx, key)
		return err
	}); err != nil {
		return issueRecords{}, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return read, nil
}

// issueRecordOnBranch reads key's records for the pull request on branch, in one read-only
// transaction: the row of that branch, the record's key for a pull request
// (record.Store.PullRequestRowOnBranch), whatever task the branch holds or none, so each pull
// request of an issue whose branch names no plan task is read on its own, as each task's is. It
// reads the plan only when that row is missing or not open, since only a read that finds no open
// pull request reads the task and the plan rows (issuePullRequestFromRecord: tellMissing,
// implementing): then its task is the one the branch holds (record.StoredPlan.TaskOfBranch), the
// zero TaskID for a branch no task holds and for a run with no plan rows, and planned says whether
// the issue has plan rows. A read whose row is open holds neither. It reads no implementer row and
// selects no task. The pull request is its row alone, as issueRecord reads them.
func issueRecordOnBranch(ctx context.Context, pool *store.Pool, records record.Store, key, branch string) (issueRecords, error) {
	read := issueRecords{branch: branch, judged: true, onBranch: true}
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if read.issue, err = records.Issue(ctx, tx, key); err != nil || read.issue == nil {
			return err
		}
		pr, err := records.PullRequestRowOnBranch(ctx, tx, key, branch)
		if err != nil {
			return err
		}
		if pr != nil {
			read.prs = []record.PullRequest{*pr}
			if pr.State == record.PullRequestOpen {
				return nil
			}
		}
		stored, err := records.Plan(ctx, tx, key, read.issue.Generation)
		if err != nil {
			return err
		}
		if read.planned = stored != nil; read.planned {
			read.task, _ = stored.TaskOfBranch(key, branch)
		}
		return nil
	}); err != nil {
		return issueRecords{}, fmt.Errorf("read the record of %s on %s: %w", key, branch, err)
	}
	return read, nil
}

// issueRecordSelectedTask reads key's records for a read that names no task, in one read-only
// transaction: what issueRecord reads, of the task judgedTaskSelectedByRecord judges.
func issueRecordSelectedTask(ctx context.Context, pool *store.Pool, records record.Store, key string) (issueRecords, error) {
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
		task, judged := judgedTaskSelectedByRecord(stored)
		read.task, read.branch, read.judged, read.planned = task.TaskID(), task.BranchOf(key), judged, stored != nil
		read.prs, err = records.TaskPullRequestRows(ctx, tx, key)
		return err
	}); err != nil {
		return issueRecords{}, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return read, nil
}

// readIssuesAtStart reads the pull request of each task of each issue in the workflow once as the
// runtime starts: every open pull request recorded, each by its branch, the record's key for it,
// whatever task that branch holds or none (readIssuePullRequestOnBranch), and the pull request of
// every task whose implementer completed with none open or merged recorded on its branch, which
// this read looks up by the branch of the task the start lists (readIssuePullRequest). It is what
// covers a daemon that was down while GitHub made the deliveries nothing redelivers. A read that
// fails is logged and the boot goes on; the open pull request the record holds for that task is
// handed to the reads of its base (startReadFailed): a follow of its head (followOnBase), or for an
// issue in merging the one read the start read did not make (classify.MergeStateReadOnce). A run of
// null `mergeable` reads the record holds asks the round again (readFailed): a round that waits
// quietly on the head has no handoff coming that would read it. GitHub's rate limit ends the start
// read there, because every read after it on the same installation meets the same limit, and the
// panes share it; the hand-off makes no GitHub call, so the limited task and every one after it are
// handed to the reads of their base all the same, which wait out the limit.
//
// A read that finds GitHub still computing the merge of an open pull request's head - `mergeable`
// null, or an answer the readers read again (answerIncomplete: `unknown`, or `blocked` missing part
// of what the round decides it on) - queues a ladder of reads for the pull request it read
// (ladderAtStart, mergeTargetOf), which climbs and then hands the head to the reads of its base,
// which follow it while GitHub goes on answering so (followOnBase, followBase).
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
		var computing *record.PullRequest
		var err error
		switch {
		case read.branch != "":
			computing, err = w.readIssuePullRequestOnBranch(ctx, read.issue, read.branch)
		case read.task == (record.TaskID{}):
			computing, err = w.readIssuePullRequestSelectedTask(ctx, read.issue)
		default:
			computing, err = w.readIssuePullRequest(ctx, read.issue, read.task)
		}
		if err == nil {
			if computing != nil {
				w.ladderAtStart(ctx, mergeTargetOf(*computing))
			}
			continue
		}
		var answer *githubrest.Answer
		if errors.As(err, &answer) && answer.RateLimited {
			// Every read after this one on the same installation meets the same limit, so the start
			// reads no more issues; the hand-off below makes no GitHub call, so this task and each
			// one after it with an open pull request recorded go to the reads of their base, which
			// wait out the limit, and one handed off with none open is read at its next handoff.
			w.log.Error("read an issue's pull request as the daemon starts: GitHub's rate limit; the start reads no more issues: each one left with an open pull request goes to the reads of its base, and one with none open is read at its next handoff",
				"issue", read.issue, "branch", read.branch, "task", read.task, "left", len(reads)-i, "error", err)
			for _, left := range reads[i:] {
				w.startReadFailed(ctx, left)
			}
			return
		}
		w.log.Warn("read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again, and with none its next handoff does",
			"issue", read.issue, "branch", read.branch, "task", read.task, "error", err)
		w.startReadFailed(ctx, read)
	}
}

// startReadFailed hands the open pull request the record holds for read to the reads of its base
// after the start read of it failed, and asks its round again for a run of null `mergeable` reads
// the record holds (readFailed), so the head is read, and a persistent null is told, though no
// handoff is coming. The pull request is the one the read judged: the row of the branch of a listed
// pull request (issueRecordOnBranch), the pull request of a handoff's task (issueRecord), and for a
// handoff that names no task, of a run with no plan rows or a plan of one task, the one the record
// selects (issueRecordSelectedTask), which is that run's one; so another pull request of the issue
// is not handed in its place, and it is handed by its own target (mergeTargetOf), so its base's
// batch reads that pull request and no other. The reads of its base
// follow the head (followOnBase), except for an issue that stands in merging
// (classify.MergeStateReadOnce): its head sits in the merge queue, where GitHub answers `unknown`,
// and the start read was to be its one read, so its base's batch makes that one read in its place
// (readOnceOnBase). A read whose record cannot be read, or holds no open pull request, has nothing
// to hand.
func (w *workflowRuntime) startReadFailed(ctx context.Context, read taskRead) {
	var recorded issueRecords
	var err error
	switch {
	case read.branch != "":
		recorded, err = issueRecordOnBranch(ctx, w.pool, w.records, read.issue, read.branch)
	case read.task == (record.TaskID{}):
		recorded, err = issueRecordSelectedTask(ctx, w.pool, w.records, read.issue)
	default:
		recorded, err = issueRecord(ctx, w.pool, w.records, read.issue, read.task)
	}
	pr := recorded.pullRequest()
	if err != nil || pr == nil || pr.State != record.PullRequestOpen {
		if err != nil && ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read failed; its next handoff reads it",
				"issue", read.issue, "branch", read.branch, "task", read.task, "error", err)
		}
		return
	}
	if classify.MergeStateReadOnce(*recorded.issue) {
		w.readOnceOnBase(mergeTargetOf(*pr), *pr)
	} else {
		w.followOnBase(mergeTargetOf(*pr), *pr)
	}
	w.readFailed(ctx, *pr)
}

// ladderAtStart queues the ladder of reads for target, the pull request whose start read found
// GitHub still computing its head's merge (readIssuesAtStart, queueMergeStateFollow): `unknown`,
// `mergeable` null, or a `blocked` answer missing part of what the round decides it on
// (answerIncomplete). It queues none when that read was the one read the pull request is owed: it
// reads the record of target's issue once more, as it stands after the start read applied what it
// found, and asks classify.MergeStateReadOnce, which holds for an issue that stands in merging,
// whose head sits in the merge queue. For such an issue the start read is its one read whichever
// of those answers it found. The decision is that one rule's, which a base push of the same issue
// asks as well, so the daemon tests no phase of its own. If the record read fails, queue the
// ladder so the pull request is still read again.
func (w *workflowRuntime) ladderAtStart(ctx context.Context, target mergeTarget) {
	recorded, err := w.recordedIssue(ctx, target.issue)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read found GitHub still computing its merge state; a ladder reads the pull request again",
				"issue", target.issue, "branch", target.branch, "error", err)
		}
		w.queueMergeStateFollow(target, nil)
	case recorded != nil && classify.MergeStateReadOnce(*recorded):
		w.log.Info("github: the start read found GitHub still computing the merge state of an issue in merging, whose head sits in the merge queue; that read was its one read",
			"issue", target.issue, "branch", target.branch)
	default:
		w.log.Info("github: the start read found GitHub still computing the merge state; a ladder reads the pull request again",
			"issue", target.issue, "branch", target.branch)
		w.queueMergeStateFollow(target, nil)
	}
}

// issuesInWorkflow is every read of a pull request the start makes (taskRead), in the order of
// their issues, their branches and their tasks: each open pull request recorded, by its branch,
// whatever task that branch holds or none (record.PullRequest.Branch), so each open pull request
// is read, two of one issue whose branches name no task among them; and each task whose
// implementer completed with none open or merged recorded on that task's branch, though another
// task's may be open (record.Store.HandedOffWithoutOpenOrMergedPullRequest), whose pull request
// GitHub may hold open with its opened lost: of a plan of several tasks that task by its id, read
// off its own implementer's step's row, and of a run with no plan rows or a plan of one task the
// task the record judges (""): the plan's one task, or the issue's own work. An issue with
// neither - one still being planned - has no pull request to read, and costs no GitHub call.
func (w *workflowRuntime) issuesInWorkflow(ctx context.Context) ([]taskRead, error) {
	var open []record.PullRequest
	var waiting []record.HandedOff
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if open, err = w.records.OpenPullRequests(ctx, tx, w.dispatchProject); err != nil {
			return err
		}
		waiting, err = w.records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, w.dispatchProject)
		return err
	}); err != nil {
		return nil, err
	}
	reads := make([]taskRead, 0, len(open)+len(waiting))
	for _, pr := range open {
		reads = append(reads, taskRead{issue: pr.Issue, branch: pr.Branch})
	}
	for _, handedOff := range waiting {
		task, _ := record.TaskOf(handedOff.Task)
		reads = append(reads, taskRead{issue: handedOff.Issue.Key, task: task})
	}
	slices.SortFunc(reads, compareTaskReads)
	return slices.Compact(reads), nil
}

// taskRead is one read of a pull request of an issue: one the start makes of an open pull request
// it lists (issuesInWorkflow), by its branch, the record's key for it, whatever task that branch
// holds or none; or one of a task, by its id: the task of its plan whose step completed, which a
// completion asks for (handoffCompleted), or the task of an implementer's handoff that waits for a
// pull request, which the start lists. A read of the zero task and no branch calls the
// record-selected read (issueRecordSelectedTask), rather than passing an empty selector to a
// named-task helper: a completion of a run with no plan rows, and a handoff of such a run or of a
// plan of one task, whose one pull request it selects.
type taskRead struct {
	issue  string
	task   record.TaskID
	branch string
}

// compareTaskReads orders reads by their issues, then their branches, then their tasks.
func compareTaskReads(a, b taskRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.branch, b.branch), cmp.Compare(a.task.String(), b.task.String()))
}

// handoffCompleted queues the read of the pull request of task, the task of issue's plan whose step
// completed (the zero TaskID for a run with no plan rows), for readHandedOff, once the API has recorded a
// worker's completion of its phase (the handoff route's own hook): the daemon decides that task's
// next step on its pull request's state, and this is when it is read. It only records the read and
// wakes it, so the route answers the agent without waiting for GitHub, and the read runs on the
// runtime's own goroutine, outside the completion's transaction.
func (w *workflowRuntime) handoffCompleted(issue string, task record.TaskID) {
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
			var err error
			if read.task == (record.TaskID{}) {
				_, err = w.readIssuePullRequestSelectedTask(ctx, read.issue)
			} else {
				_, err = w.readIssuePullRequest(ctx, read.issue, read.task)
			}
			if err != nil {
				w.log.Warn("read the pull request of an issue whose agent handed off; the record stands as it was until the next read",
					"issue", read.issue, "task", read.task, "error", err)
			}
		}
	}
}
