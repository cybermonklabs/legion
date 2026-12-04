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
// order. The task is the one a completion names, or the one an open pull request is of at the
// start (taskRead), and "" reads the task the record judges (judgedTask); a run with no plan rows
// reads the issue's own pull request. A task whose record holds no open pull request is looked up
// by its branch instead (openPullRequestOn), and the opened its webhook would have carried is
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
// It answers whether GitHub is still computing the merge of the pull request's head: its read
// found the pull request open with `mergeable` null, or an answer the readers read again
// (answerIncomplete: `unknown`, or `blocked` missing part of what the round decides it on). The
// start read queues a ladder of reads for such an issue unless it stands in merging
// (readIssuesAtStart, ladderAtStart), which a handoff's read does not.
// A read whose reviews read must stop - ctx ended, or GitHub's rate limit, which the ladder's reads
// would meet as well - answers false.
func (w *workflowRuntime) readIssuePullRequest(ctx context.Context, issue, task string) (bool, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequest(ctx, issue, task)
	if err != nil || recorded == nil {
		return false, err
	}
	pr := *recorded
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

// issuePullRequest is the open pull request the per-issue read judges for key and task (task ""
// for the task the record judges): the pull request of the task the read judges
// (issueRecords.task), the record's when it holds one open, and otherwise the one GitHub shows open
// on that task's branch (openPullRequestOn), applied as the intake.PullRequestOpened its webhook
// would have carried - naming the repository as that webhook's fact would (heardSpelling), a reopen
// when the record holds the same pull request closed - and read back as the workflow recorded it.
// It is nil for an issue the daemon does not record, one with no task to judge, one with no
// repository to read, one whose task's branch GitHub holds no open pull request on - which an
// implementing task's architect is told of (tellMissing) - and one whose opened the workflow
// declined, which leaves the record as it was and nothing for the reads that follow to judge.
func (w *workflowRuntime) issuePullRequest(ctx context.Context, key, task string) (*record.PullRequest, error) {
	recorded, err := issueRecord(ctx, w.pool, w.records, key, task)
	if err != nil || recorded.issue == nil || !recorded.judged {
		return nil, err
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
	again, err := issueRecord(ctx, w.pool, w.records, key, recorded.task)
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
// then is the handoff commit read, in a read-only transaction of its own, off the implementer's row
// where the task stands (issueRecords.implementerRow): an implementer that has recorded no handoff
// commit there is told nothing either. The event id names the issue's generation and the handoff
// commit, so the architect is told once per handoff commit, whichever read finds it, and again only
// for a completion at another commit. A failed apply is logged, and the next read of the issue
// tells it.
func (w *workflowRuntime) tellMissing(ctx context.Context, recorded issueRecords, pr *record.PullRequest) {
	if !recorded.implementing() || record.LetsImplementationMove(pr) {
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
	// The commit is that of the row the workflow compares it with (pullRequestMissing, on the
	// task's walk): of a plan, the row of the judged task's implementer's step, above which another
	// task's implementer's row can stand where that task's implementer started since; of a run with
	// no plan rows, the implementer's row now. The start's list of what to read
	// (Store.HandedOffWithoutOpenOrMergedPullRequest) lists each task of a plan of several at that
	// same row, and a run with no plan rows or a plan of one task at the implementer's row now, which
	// for a plan of one task is its implementer's step's row while the task stands there: the step's
	// entry raised that row above every row of the role.
	commit := recorded.implementerRow(rows).HandoffCommit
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
// and whether it has one (judgedTask); the plan of its run at its generation, nil where the issue
// has no plan rows there; and each pull request of the issue, by task, as its row alone
// (record.Store.TaskPullRequestRows).
type issueRecords struct {
	issue  *record.Issue
	task   string
	branch string
	judged bool
	plan   *record.StoredPlan
	prs    []record.PullRequest
}

// pullRequest is the pull request of the task the per-issue read judges (record.PullRequest.Task),
// nil for none: for a run with no plan rows, the issue's own, its row on the issue's branch.
func (r issueRecords) pullRequest() *record.PullRequest {
	if !r.judged {
		return nil
	}
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool { return pr.Task == r.task && (r.plan != nil || pr.Branch == r.branch) })
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

// implementing says whether the task the per-issue read judges stands in implementing: for an issue
// whose plan holds any count of tasks, one among them, a running step of that task stands there
// unheld (record.Issue.RunningAt), and a held task, which waits on its owner, does not; for an issue
// with no plan rows, the issue does.
func (r issueRecords) implementing() bool {
	if r.plan == nil {
		return r.issue.Phase == phase.Implementing
	}
	return slices.ContainsFunc(r.issue.RunningAt(phase.Implementing), func(step record.RunningStep) bool { return step.Task == r.task && !step.Held })
}

// implementerRow is the implementer's row among rows, the issue's phases rows, where the task the
// per-issue read judges stands (record.PhaseRowAt): the row of that task's step on the line the
// task walks, at its place, the issue standing where it stands for that task
// (record.StandingOfTask), as the workflow reads a role's row on the task's walk (its roleRowIn)
// and compares a missing pull request's commit with it (pullRequestMissing). Another task's
// implementer's row can stand above it, as the implementer's row now (record.PhaseRowOf), where
// that task's implementer started since. A run with no plan rows reads the implementer's row now,
// as the workflow does, and a read that judges no task of the plan reads the zero row.
func (r issueRecords) implementerRow(rows []record.PhaseRow) record.PhaseRow {
	if r.plan == nil {
		return record.PhaseRowOf(rows, claim.RoleImplementer)
	}
	task, ok := r.plan.TaskOf(r.task)
	if !ok {
		return record.PhaseRow{}
	}
	merging, _ := r.plan.MergingTask()
	steps, merges := r.plan.Steps[task.Task], task.Task == merging
	standing := *r.issue
	standing.Phase, standing.Hold = record.StandingOfTask(*r.issue, r.plan, task, record.Line(steps, merges))
	return record.PhaseRowAt(rows, claim.RoleImplementer, task.Task, task.Place, steps, merges, record.StandsAt(standing))
}

// judgedTask is the task of stored, the plan of an issue at its generation, whose pull request the
// per-issue read judges, and whether it has one, for a plan of any count of tasks, one among them:
// the task named, which a completion names (handoffCompleted) or an open pull request is of at the
// start (issuesInWorkflow), none where the plan holds no such task; else the task whose step the
// issue's implementer runs or ran last (implementer's record.PhaseRow.StepTask), where the plan
// holds it; else, for an implementer's row raised before the plan, which names no step, or one of a
// task a later version took off the plan, the task that merges (record.StoredPlan.MergingTask),
// none where no one task merges. So the one task of a plan of one is judged whatever the row names,
// as the issue's own pull request was. An issue with no plan rows judges its own work, the zero
// task, on the issue's branch.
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
// transaction, for the task named (judgedTask; "" for the task the record judges): what the
// per-issue read and the merge-state ladder read before they read GitHub (issuePullRequest,
// readMergeState, readBase). The implementer's phases row is read only where it can change the
// task judged (implementerDecides). The pull requests are their rows alone
// (record.Store.TaskPullRequestRows), with none of what they remember of their settled heads: each
// caller reads their columns to decide what to read of GitHub and builds the facts it applies from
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
		read.task, read.branch, read.judged, read.plan = task.Task, task.BranchOf(key), judged, stored
		read.prs, err = records.TaskPullRequestRows(ctx, tx, key)
		return err
	}); err != nil {
		return issueRecords{}, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return read, nil
}

// readIssuesAtStart reads the pull request of each task of each issue in the workflow once as the
// runtime starts (readIssuePullRequest): every open pull request recorded, each as its own task's,
// and the pull request of every task whose implementer completed with none open or merged recorded
// on its branch, which this read looks up by the branch of the task the start lists. It is what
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
// of what the round decides it on) - queues a ladder of reads for the issue (ladderAtStart), which
// climbs and then hands the head to the reads of its base, which follow it while GitHub goes on
// answering so (followOnBase, followBase).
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
		computing, err := w.readIssuePullRequest(ctx, read.issue, read.task)
		if err == nil {
			if computing {
				w.ladderAtStart(ctx, read.issue)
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
				"issue", read.issue, "task", read.task, "left", len(reads)-i, "error", err)
			for _, left := range reads[i:] {
				w.startReadFailed(ctx, left)
			}
			return
		}
		w.log.Warn("read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again, and with none its next handoff does", "issue", read.issue, "task", read.task, "error", err)
		w.startReadFailed(ctx, read)
	}
}

// startReadFailed hands the open pull request the record holds for read's task to the reads of its
// base after the start read of it failed, and asks its round again for a run of null `mergeable`
// reads the record holds (readFailed), so the head is read, and a persistent null is told, though
// no handoff is coming. The pull request is the one the read judged (issueRecord, by read's task),
// so another task's pull request on the issue is not handed in its place. The reads of its base
// follow the head (followOnBase), except for an issue that stands in merging
// (classify.MergeStateReadOnce): its head sits in the merge queue, where GitHub answers `unknown`,
// and the start read was to be its one read, so its base's batch makes that one read in its place
// (readOnceOnBase). A task whose record cannot be read, or holds no open pull request, has nothing
// to hand.
func (w *workflowRuntime) startReadFailed(ctx context.Context, read taskRead) {
	recorded, err := issueRecord(ctx, w.pool, w.records, read.issue, read.task)
	pr := recorded.pullRequest()
	if err != nil || pr == nil || pr.State != record.PullRequestOpen {
		if err != nil && ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read failed; its next handoff reads it", "issue", read.issue, "task", read.task, "error", err)
		}
		return
	}
	if classify.MergeStateReadOnce(*recorded.issue) {
		w.readOnceOnBase(read.issue, *pr)
	} else {
		w.followOnBase(read.issue, *pr)
	}
	w.readFailed(ctx, *pr)
}

// ladderAtStart queues the ladder of reads for issue whose start read found GitHub still computing
// its head's merge (readIssuesAtStart, queueMergeState): `unknown`, `mergeable` null, or a
// `blocked` answer missing part of what the round decides it on (answerIncomplete). It queues
// none when that read was the one read the issue is owed: it reads the issue's record once more,
// as it stands after the start read applied what it found, and asks classify.MergeStateReadOnce,
// which holds for an issue that stands in merging, whose head sits in the merge queue. For such an
// issue the start read is its one read whichever of those answers it found. The decision is that
// one rule's, which a base push of the same issue asks as well, so the daemon tests no phase of
// its own. If the record read fails, queue the ladder so the pull request is still read again.
func (w *workflowRuntime) ladderAtStart(ctx context.Context, issue string) {
	recorded, err := w.recordedIssue(ctx, issue)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			w.log.Warn("read the record of an issue whose start read found GitHub still computing its merge state; a ladder reads the pull request again", "issue", issue, "error", err)
		}
		w.queueMergeState(issue)
	case recorded != nil && classify.MergeStateReadOnce(*recorded):
		w.log.Info("github: the start read found GitHub still computing the merge state of an issue in merging, whose head sits in the merge queue; that read was its one read", "issue", issue)
	default:
		w.log.Info("github: the start read found GitHub still computing the merge state; a ladder reads the pull request again", "issue", issue)
		w.queueMergeState(issue)
	}
}

// issuesInWorkflow is every read of a task's pull request the start makes (taskRead), in the order
// of their issues and then their tasks: the task of each open pull request recorded
// (record.PullRequest.Task), so each task's open pull request is read, and each task whose
// implementer completed with none open or merged recorded on that task's branch, though another
// task's may be open (record.Store.HandedOffWithoutOpenOrMergedPullRequest), whose pull request
// GitHub may hold open with its opened lost: of a plan of several tasks that task by its id, read
// off its own implementer's step's row, and of a run with no plan rows or a plan of one task the
// task the record judges (""), which is the task of the implementer's row now. An issue with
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
		reads = append(reads, taskRead{issue: pr.Issue, task: pr.Task})
	}
	for _, handedOff := range waiting {
		reads = append(reads, taskRead{issue: handedOff.Issue.Key, task: handedOff.Task})
	}
	slices.SortFunc(reads, compareTaskReads)
	return slices.Compact(reads), nil
}

// taskRead is one read of the pull request of one task of an issue: one a completion asks for
// (handoffCompleted), naming the task of its plan whose step completed, or one the start makes
// (issuesInWorkflow), naming the task of an open pull request or of an implementer's handoff that
// waits for one; "" for an issue with no plan rows, and for a read of the task the record judges
// (judgedTask).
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
