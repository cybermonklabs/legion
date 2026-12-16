package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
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
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.issuePullRequest(ctx, issue, task)
	if err != nil || recorded == nil {
		return false, err
	}
	read, err := w.readRecordedPullRequest(ctx, *recorded)
	return read.computing, err
}

// readNumberedPullRequest is readRecordedPullRequest of pull request pull, as the record holds it:
// the read of one pull request by its repository and number, whichever issue and task it is of (a
// linked pull request in another repository, or a second pull request of a branch). It reads
// nothing, and answers the zero pullRequestRead, for a pull request the record holds no row of or
// holds no longer open.
func (w *workflowRuntime) readNumberedPullRequest(ctx context.Context, pull pullRead) (pullRequestRead, error) {
	ctx = githubrate.WithCaller(ctx, callerPullRequestReads)
	recorded, err := w.pullRequestRow(ctx, pull)
	if err != nil || recorded == nil || recorded.State != record.PullRequestOpen {
		return pullRequestRead{}, err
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
// It answers what it found (pullRequestRead): pr as the read started from it; GitHub's updated_at;
// each fact GitHub answered that pr did not hold (recoveredFacts, and a deciding review readReviews
// found unrecorded), which the start read logs and a handoff's read does not; and whether GitHub
// is still computing the merge of the pull request's head: its read found the pull request open
// with `mergeable` null, or an answer the readers read again (answerIncomplete: `unknown`, or
// `blocked` missing part of what the round decides it on). The start read queues a ladder of reads
// for such a pull request unless its issue stands in merging (readIssuesAtStart, ladderAtStart),
// which a handoff's read does not.
// A read whose reviews read must stop - ctx ended, or GitHub's rate limit, which the ladder's reads
// would meet as well - answers that GitHub is not computing it.
func (w *workflowRuntime) readRecordedPullRequest(ctx context.Context, pr record.PullRequest) (pullRequestRead, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	github, pull, err := w.readPullRequest(read, pr)
	cancel()
	if err != nil {
		return pullRequestRead{}, fmt.Errorf("read pull request %s#%d and its mergeability: %w", pr.Repo, pr.Number, err)
	}
	answer := pullRequestRead{held: pr, updatedAt: pull.UpdatedAt}
	// The moment GitHub's answer was in hand, taken before the head follow below: that follow can
	// make more GitHub calls and wait on the fact lock, and the stamp is the age of this answer, not
	// of the work that came after it (applyMergeabilityAnswer, record.PullRequest.StateReadAt).
	answeredAt := time.Now().UTC()
	readAt := answeredAt
	if !pull.Merged {
		if pr, err = w.followHead(ctx, github, pr, pull); err != nil {
			if ctx.Err() != nil {
				return pullRequestRead{}, nil
			}
			// The reads below go on against the record as it stands when a comparison GitHub keeps
			// failing stops this one following the head: the next read of the issue follows it.
			w.log.Warn("follow the head GitHub shows for an issue's pull request; this read judges it at the recorded head",
				"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "recorded", pr.HeadSHA, "head", pull.Head.SHA, "error", err)
		}
		pull, readAt = w.readMergeabilityAnswer(ctx, pr, pull, readAt)
	}
	answer.recovered = recoveredFacts(answer.held, pull)
	if ended, err := w.recordReadEnd(ctx, pr, pull, answeredAt); ended {
		return answer, err
	}
	fact, err := w.applyMergeabilityAnswer(ctx, github, pr, pull, readAt, w.mergeabilityEventID(pr, answeredAt))
	if err != nil && ctx.Err() == nil {
		w.log.Warn("apply whether a pull request's head can be merged into its base; the issue's next read applies it again",
			"issue", pr.Issue, "repo", pr.Repo, "pullRequest", pr.Number, "head", pull.Head.SHA, "error", err)
	}
	// A merge-state apply can wait on the fact lock too. Give the review GET its own bound
	// only after that apply returns.
	prCtx, cancelReads := context.WithTimeout(ctx, issueRead)
	defer cancelReads()
	review, stop := w.readReviews(ctx, prCtx, github, pr)
	if review != 0 {
		seen := ""
		if answer.held.ReviewSeen.ID != 0 {
			seen = strconv.FormatInt(answer.held.ReviewSeen.ID, 10)
		}
		answer.recovered = append(answer.recovered, recoveredFact{field: "review", recorded: seen, read: strconv.FormatInt(review, 10)})
	}
	if stop {
		return answer, nil
	}
	answer.computing = pull.State == "open" && (pull.mergeability() == record.MergeabilityUnknown || answerIncomplete(fact))
	return answer, nil
}

// pullRequestRead is what one read of an open pull request the record holds found
// (readRecordedPullRequest): held, the record the read started from, the zero record where it read
// nothing; updatedAt, GitHub's updated_at in its answer; recovered, each fact GitHub answered that
// held did not hold; and computing, whether GitHub is still computing the merge of the head.
type pullRequestRead struct {
	held      record.PullRequest
	updatedAt time.Time
	recovered []recoveredFact
	computing bool
}

// recoveredFact is one fact of a pull request that GitHub answered and its record did not hold:
// the field the recovered_by_boot_read line names it by, what the record held, and what GitHub
// answered.
type recoveredFact struct {
	field, recorded, read string
}

// recoveredFacts is each fact of pull, GitHub's answer for the pull request pr records, that pr did
// not hold, among those the read applies and an event brings: its state, a close or a merge (the
// pull_request webhook's closed); its head (its synchronize); its base (its edited, which intake
// decodes to no fact, so a read alone records the base); and whether its head merges into that
// base, which only a move of the head or of the base changes. Each of those moves owes a read the
// record keeps the debt of - a head move clears the answer, a push onto the base marks BaseMoved
// (mergeAnswerOwed) - so a changed answer on a record owed none is a push onto the base the daemon
// never got. So is `mergeable` null (UNKNOWN) for the head and base pr holds a computed answer
// for: GitHub recomputes whether a head merges after a push onto its base and starts that only
// once a client asks, so the start's read is often the first request after such a push, and is
// answered null
// (https://docs.github.com/en/rest/guides/using-the-rest-api-to-interact-with-your-git-database#checking-mergeability-of-pull-requests).
// A review comes from readReviews. GitHub's merge state is not among them: GitHub recomputes it as
// checks conclude and reviews are asked for, which owe a read only in an open review round
// (workflow's mergeStateOwed), so it differs at a start with no delivery lost.
func recoveredFacts(pr record.PullRequest, pull githubPullRequest) []recoveredFact {
	var facts []recoveredFact
	state := pull.State
	if pull.Merged {
		state = string(record.PullRequestMerged)
	}
	if state != string(pr.State) {
		facts = append(facts, recoveredFact{field: "state", recorded: string(pr.State), read: state})
	}
	head := storetext.Text(pull.Head.SHA)
	headMoved := head != "" && head != pr.HeadSHA
	if headMoved {
		facts = append(facts, recoveredFact{field: "head", recorded: pr.HeadSHA, read: head})
	}
	baseMoved := pr.Base != "" && pull.Base.Ref != "" && pull.Base.Ref != pr.Base
	if baseMoved {
		facts = append(facts, recoveredFact{field: "base", recorded: pr.Base, read: pull.Base.Ref})
	}
	if read := pull.mergeability(); state == string(record.PullRequestOpen) && mergeabilityComputed(pr.Mergeability) && read != pr.Mergeability &&
		(mergeabilityComputed(read) || !headMoved && !baseMoved) {
		facts = append(facts, recoveredFact{field: "mergeable", recorded: string(pr.Mergeability), read: string(read)})
	}
	return facts
}

// mergeabilityComputed says whether m is a verdict GitHub computed, MERGEABLE or CONFLICTING,
// rather than none ("") or `mergeable` null (UNKNOWN).
func mergeabilityComputed(m record.Mergeability) bool {
	return m == record.MergeabilityMergeable || m == record.MergeabilityConflicting
}

// mergeAnswerOwed says whether pr holds no answer about merging its head that the merge-state
// readers stop at: none read for its head (a head move clears it), `mergeable` null, an answer they
// read again (classify.MergeAnswerIncomplete: `unknown`, or `blocked` missing part of what the
// round decides it on), or one read before a push moved its base (BaseMoved).
func mergeAnswerOwed(pr record.PullRequest) bool {
	return pr.MergeState == record.MergeStateUnread || !mergeabilityComputed(pr.Mergeability) || classify.MergeAnswerIncomplete(pr) || pr.BaseMoved != ""
}

// startReadOwed says whether pr, an open pull request the record holds, is owed a read of GitHub
// that only the start read can make: its record holds no merge answer the readers stop at
// (mergeAnswerOwed), or a fact of it would owe the workflow a read of GitHub's merge state as it
// stands (workflow.Engine.MergeStateReadOwed). The reads such a record is owed - a ladder, a base's
// batch, a read a fact of the round asked for - are held in memory (queueMergeState,
// queueBaseMergeStates), so a restart ends them and the start read takes their place. A read of
// any other record repeats what the events brought, unless one was lost (readIssuesAtStart).
// A record whose debt the workflow's reads fail to work out is logged and owed one, so one record
// costs the start none of its reads; those reads run under a savepoint, which a statement the
// database refuses aborts in place of tx, the listing's transaction. It answers an error only
// where tx can be read no further: the savepoint could not be opened, released or rolled back.
func (w *workflowRuntime) startReadOwed(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (bool, error) {
	if mergeAnswerOwed(pr) {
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
		w.log.Warn("work out whether an open pull request's record owes the start a read; the start counts it owed and compares nothing of it",
			"repo", pr.Repo, "pullRequest", pr.Number, "issue", pr.Issue, "error", err)
	}
	return true, nil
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
// reads that follow to judge.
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
	// The stream's position just before the list is the point each opened it applies records its
	// pull request at (intake.PullRequestOpened.StreamAt), so the facts intake kept for it apply
	// in stream order; a position that cannot be read fails the read, as a failed list does.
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

// tellMissing tells the architect of recorded's issue that the implementer of the task the read
// judges completed and GitHub lists no open pull request on that task's branch, with none open or
// merged recorded for that task either (intake.PullRequestMissing, which the workflow decides and
// tells: workflow's pullRequestMissing, which reads the task from the branch the fact names). The
// per-issue read reaches it where the pass once did: an implementer's completion queues the read
// of its own task's pull request (handoffCompleted), and the daemon's start reads each task whose
// implementer completed with no pull request recorded (readIssuesAtStart). A task in any other
// phase, a held one, or one whose record lets the implementation move, is told nothing, and only
// then is the handoff commit read, in a read-only transaction of its own, off the row of the
// implementer's step the task runs (issueRecords.implementing, record.StepRowOf). The selected
// task's standing is computed from its plan and the issue's own waits, not the copied phase.
// An implementer that has recorded no handoff commit there is
// told nothing either. The event id names the issue's generation and the handoff commit, so the
// architect is told once per handoff commit, whichever read finds it, and again only for a
// completion at another commit. A failed apply is logged, and the next read of the issue tells it.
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

// issueRecords is what the reads of an issue's pull requests read of its record, in one
// transaction (issueRecord): the issue, nil where it is not recorded; the task of its plan at its
// generation whose pull request the per-issue read judges, its branch (record.PlanTask.BranchOf)
// and whether it has one (judgedTask); the plan at its generation; whether that task's place has a
// run at the issue's generation, open or ended, and the pull request that run names, nil for none
// (judgedRun); and each pull request of the issue's tasks, each task's own first among its rows,
// as its row alone (record.Store.TaskPullRequestRows).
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

// pullRequest is the own pull request of the task the per-issue read judges: the one its place's
// run names (record.PullRequestOfRunIn), nil where that run names none, and, where the place has no
// run yet, the first row of the task (record.PullRequest.Task, record.Store.TaskPullRequestRows),
// nil for none: for a run with no plan rows, the issue's own, its row on the issue's branch. A pull
// request the read finds on the branch beside it is the issue's (numbered), and no run's own.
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

// judgedRun is whether task, the task of issue's plan the per-issue read judges, has a run of its
// place at the issue's generation, open or ended, and the pull request that run names, nil for
// none. Where the caller read the issue's runs (read: record.Store.Runs, the latest run of each of
// its places, an empty answer among them), the run is the one of them at that place and
// generation, and nothing more is read; otherwise its two stored pull request identity columns
// are read alone (record.Store.LatestRunPullRequest), without decoding another run or loading a
// pull request row. A task that has not started stands at no place, and has none.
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

// numbered is the pull request numbered number of repo among the issue's task pull requests, repo
// compared without case, nil for none.
func (r issueRecords) numbered(repo string, number int) *record.PullRequest {
	at := slices.IndexFunc(r.prs, func(pr record.PullRequest) bool { return pr.Number == number && strings.EqualFold(pr.Repo, repo) })
	if at < 0 {
		return nil
	}
	return &r.prs[at]
}

// implementing is the place of the selected task's implementation step, if it stands there
// unheld and waiting for no agent. StandingOfTask reads its authoritative state and issue waits,
// so a stale copied issue phase or hold cannot suppress a missing-pull-request notice.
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

// judgedTask is the task of stored, the plan of an issue at its generation, whose pull request the
// per-issue read judges, and whether it has one, for a plan of any count of tasks, one among them:
// the task named, which a completion names (handoffCompleted) or the start lists
// (issuesInWorkflow), none where the plan holds no such task; else the task of the runs the issue's
// implementer runs or ran at the issue's generation (implementerTask), where they are of one task
// and the plan holds it; else, for an implementer that ran no step at the issue's generation, one
// that ran steps of two tasks, or one of a task a later version took off the plan, the task that
// merges (record.StoredPlan.MergingTask), none where no one task merges. So the one task of a plan
// of one is judged whatever the run names, as the issue's own pull request was. An issue with no
// plan rows judges its own work, the zero task, on the issue's branch.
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

// implementerTask is the task of the runs of issue the implementer works or worked at the issue's
// generation, among runs, the latest run of each place of the issue (record.Store.Runs), where they
// are all of one task; "" where it ran none at the issue's generation, and where it ran steps of two
// tasks, whose implementer neither run names alone.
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

// implementerDecides says whether the implementer's run can change what judgedTask answers for
// stored and named, so that issueRecord reads the runs only where it can. judgedTask answers before
// it reads the run's task where stored is nil (the zero task) and where a task is named
// (TaskOf(named)). Otherwise it answers TaskOf(the implementer's task), "" where it ran none, where
// the plan holds that task, and else TaskOf(merging), merging being the task that merges ("" where
// no one task does). Where every task of the plan is merging - a plan of one task that merges, or a
// plan of none - TaskOf finds a task only for merging, so each run, and no run, is answered
// TaskOf(merging). So the run decides only where the plan holds a task other than the one that
// merges, as a plan of several tasks does.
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
// The issue's runs, which say the implementer's task, are read only where they can change the task
// judged (implementerDecides), and then also say the run of the judged task's place; where they
// are not read, that run's pull request is read alone (judgedRun). The pull requests are their
// rows alone (record.Store.TaskPullRequestRows), with none of what they remember of their settled
// heads: each caller reads their columns to decide what to read of GitHub, or which pull request
// to hand on, and builds the facts it applies from them, and none writes the record back.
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
// Events keep each record current while the daemon runs, and the store keeps it across a restart,
// so a read of an open pull request whose record owes the start no read (startReadOwed) repeats
// what the events brought, unless one was lost. For each such record it logs one
// recovered_by_boot_read line naming each fact GitHub answered that the record did not hold
// (pullRequestRead.recovered), with what the record held and what GitHub answered, the clocks of
// the record's last lifecycle fact and last read, and GitHub's updated_at, between which the lost
// delivery lies; a record GitHub answers as it holds it logs nothing. Once its reads end it logs
// one boot_read_summary line counting the open pull requests read, those whose read failed or that
// a rate limit left unread, those whose record owed the start a read, and those a fact was
// recovered of (startReads).
func (w *workflowRuntime) readIssuesAtStart(ctx context.Context) {
	reads, err := w.issuesInWorkflow(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("list the issues to read the pull request of as the daemon starts", "error", err)
		}
		return
	}
	var counted startReads
	defer func() {
		w.log.Info("boot_read_summary", "read", counted.read, "failed", counted.failed, "owed", counted.owed, "recovered", counted.recovered)
	}()
	for i, read := range reads {
		if ctx.Err() != nil {
			return
		}
		answer, err := w.readStartRead(ctx, read)
		if err == nil {
			w.countStartRead(&counted, read.owed, answer)
			if answer.computing {
				if pull, ok := w.startReadPull(ctx, read); ok {
					w.ladderAtStart(ctx, read.issue, pull)
				}
			}
			continue
		}
		if read.pull.number > 0 {
			counted.failed++
		}
		var limit *githubrest.Answer
		if errors.As(err, &limit) && limit.RateLimited {
			// Every read after this one on the same installation meets the same limit, so the start
			// reads no more issues; the hand-off below makes no GitHub call, so this read and each
			// one after it with an open pull request recorded go to the reads of their base, which
			// wait out the limit, and one handed off with none open is read at its next handoff.
			w.log.Error("read an issue's pull request as the daemon starts: GitHub's rate limit; the start reads no more issues: each one left with an open pull request goes to the reads of its base, and one with none open is read at its next handoff",
				"issue", read.issue, "task", read.task, "left", len(reads)-i, "error", err)
			for at, left := range reads[i:] {
				if at > 0 && left.pull.number > 0 {
					counted.failed++
				}
				w.startReadFailed(ctx, left)
			}
			return
		}
		w.log.Warn("read an issue's pull request as the daemon starts; with an open pull request recorded the reads of its base read it again, and with none its next handoff does",
			"issue", read.issue, "task", read.task, "error", err)
		w.startReadFailed(ctx, read)
	}
}

// startReads is what the start read's boot_read_summary line counts of its reads of the open pull
// requests the record holds (readIssuesAtStart): read, those GitHub answered; failed, those whose
// read failed or that a rate limit left unread; owed, those of read whose record owed the start a
// read when it was listed or read (startReadOwed, countStartRead); and recovered, those of read
// whose record owed none and lacked a fact GitHub answered. A reader sums recovered over the
// starts of a stretch of days, and read and failed say how much of the record those starts read.
type startReads struct {
	read, failed, owed, recovered int
}

// countStartRead counts answer, the start's read of one open pull request, in counted, owed saying
// whether its record owed the start a read as the listing read it, and logs its
// recovered_by_boot_read line where it owed none and lacked a fact GitHub answered. A record that
// owes one by the time it is read (mergeAnswerOwed of answer.held) counts as owed too: the stream's
// replay runs beside the start read, and a push onto the base or a head move it applies after the
// listing is a fact an event brought. A read of a task's pull request, which looks the pull
// request up by its branch, is no read of a record (answer.held is the zero record), and counts
// nothing.
func (w *workflowRuntime) countStartRead(counted *startReads, owed bool, answer pullRequestRead) {
	held := answer.held
	if held.Number == 0 {
		return
	}
	counted.read++
	switch {
	case owed || mergeAnswerOwed(held):
		counted.owed++
		return
	case len(answer.recovered) == 0:
		return
	}
	counted.recovered++
	fields := make([]string, 0, len(answer.recovered))
	facts := make([]any, 0, len(answer.recovered))
	for _, fact := range answer.recovered {
		fields = append(fields, fact.field)
		facts = append(facts, slog.Group(fact.field, "recorded", fact.recorded, "read", fact.read))
	}
	w.log.Warn("recovered_by_boot_read", append([]any{"repo", held.Repo, "pullRequest", held.Number, "issue", held.Issue, "fields", fields,
		"head_updated_at", held.HeadUpdatedAt.UTC(), "state_read_at", held.StateReadAt.UTC(), "updated_at", answer.updatedAt.UTC()}, facts...)...)
}

// readStartRead makes one read of the start (startRead): of the open pull request it names by its
// repository and number, or of the pull request of its task, which it looks up by that task's
// branch and answers nothing of but whether GitHub is still computing its head's merge.
func (w *workflowRuntime) readStartRead(ctx context.Context, read startRead) (pullRequestRead, error) {
	if read.pull.number > 0 {
		return w.readNumberedPullRequest(ctx, read.pull)
	}
	computing, err := w.readIssuePullRequest(ctx, read.issue, read.task)
	return pullRequestRead{computing: computing}, err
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
// with its opened lost, named by the task of its stored run; and each task of an issue in the
// workflow that has begun and whose branch the record holds no open or merged pull request on
// (taskBranchesUnrecorded), named by its stored task, whose branch GitHub may hold an open pull
// request on with its opened lost. The stored task supplies the task's
// identity for one-task, default and multi-task plans alike, so the two lists name a task the same
// way and one read reads it. An issue with none of these - one still being planned - has no pull
// request to read, and costs no GitHub call. Each open pull request's read carries whether its
// record owes the start a read (startReadOwed), as the record stood in the same transaction.
func (w *workflowRuntime) issuesInWorkflow(ctx context.Context) ([]startRead, error) {
	var open []startRead
	var waiting []record.HandedOff
	var unrecorded []taskRead
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		prs, err := w.records.OpenPullRequests(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		open = make([]startRead, 0, len(prs))
		for _, pr := range prs {
			owed, err := w.startReadOwed(ctx, tx, pr)
			if err != nil {
				return err
			}
			open = append(open, startRead{issue: pr.Issue, pull: pullReadOf(pr.Repo, pr.Number), owed: owed})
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
	reads = append(reads, open...)
	for _, handedOff := range waiting {
		reads = append(reads, startRead{issue: handedOff.Issue.Key, task: handedOff.Run.Task().String()})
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
// which the start reads by their branch (issuePullRequest). Each is named by its stored task, as
// the hand-offs the start lists name it by the task of their run
// (record.Store.HandedOffWithoutOpenOrMergedPullRequest), so one read reads it.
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
			unrecorded = append(unrecorded, taskRead{issue: issue.Key, task: task.Task})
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
// names by its repository and number, with the issue the record holds it for and whether its record
// owes the start a read (owed, startReadOwed), or, with no pull request named, of the own pull
// request of task of issue, which the read looks up by that task's branch ("" for the task the
// record judges: judgedTask).
type startRead struct {
	issue string
	task  string
	pull  pullRead
	owed  bool
}

// compareStartReads orders reads by their issues, then their tasks, then their pull requests.
func compareStartReads(a, b startRead) int {
	return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.task, b.task), comparePullReads(a.pull, b.pull))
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
