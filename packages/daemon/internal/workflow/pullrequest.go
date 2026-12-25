package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) putPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	to, err := e.issueSpelling(ctx, tx, pr)
	if err != nil {
		return err
	}
	if to != "" {
		if err := e.store.MovePullRequest(ctx, tx, pr.Repo, pr.Number, to); err != nil {
			return err
		}
		pr.Repo = to
	}
	recorded, err := e.store.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	if notice := pr.ConflictNotice; notice != nil && (notice.Head != pr.HeadSHA || (recorded != nil && recorded.HeadSHA != pr.HeadSHA)) {
		pr.ConflictNotice = nil
	}
	recording := false
	if recorded == nil {
		other, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, pr.Repo, pr.Number)
		if err != nil {
			return err
		}
		recording = other == nil
		issue, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil {
			return err
		}
		if issue != nil && issue.SlotBinding != nil {
			ends, err := e.endsSlotBinding(ctx, tx, *issue, pr)
			if err != nil {
				return err
			}
			if ends {
				stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return err
				}
				if stored != nil {
					task, held := stored.TaskOfBranch(*issue, pr.Repo, pr.Branch)
					if !held {
						task, _ = stored.MergingTask()
					}
					ends = task == issue.SlotBinding.Task
				}
			}
			if ends {
				if err := e.endSlotBinding(ctx, tx, issue); err != nil {
					return err
				}
			}
		}
	}
	if err := e.store.PutPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	if recording {
		if err := e.noteRecorded(ctx, tx, pr); err != nil {
			return err
		}
	}
	if recorded != nil && !pullRequestNews(*recorded, pr) {
		return nil
	}
	return e.store.MarkIssueMoved(ctx, tx, pr.Issue, e.now())
}

func (e *Engine) endsSlotBinding(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (bool, error) {
	bound := issue.SlotBinding.PullRequest
	if pr.Number != bound {
		return true, nil
	}
	repositories, err := e.store.PullRequestRepositoriesOfNumber(ctx, tx, issue.Key, bound)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(repositories, func(repo string) bool {
		return !e.sameRepository(repo, pr.Repo)
	}), nil
}

func (e *Engine) issueSpelling(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (string, error) {
	if _, paired := e.cfg.RepositoryRenames.Partner(pr.Repo); !paired {
		return "", nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return "", err
	}
	return e.issueNameOf(*issue, pr.Repo), nil
}

func (e *Engine) issueNameOf(issue record.Issue, repo string) string {
	if strings.EqualFold(issue.GitHubRepo, repo) || !e.sameRepository(issue.GitHubRepo, repo) {
		return ""
	}
	return issue.GitHubRepo
}

func pullRequestNews(before, after record.PullRequest) bool {
	return classify.JudgementChanged(before, after) ||
		(before.Run == nil) != (after.Run == nil) ||
		!slices.Equal(before.Pushes, after.Pushes) ||
		before.State != after.State ||
		before.Base != after.Base ||
		before.ReviewSeen != after.ReviewSeen ||
		before.Mergeability != after.Mergeability ||
		before.MergeState != after.MergeState ||
		!classify.SameCount(before.ReviewsRequested, after.ReviewsRequested) ||
		before.HeadChecks != after.HeadChecks ||
		before.ConflictingHead != after.ConflictingHead ||
		before.MergeSHA != after.MergeSHA
}

func (e *Engine) raisePullRequest(ctx context.Context, tx pgx.Tx, s TaskScope, kind string, pr record.PullRequest, tells bool, at time.Time) error {
	return e.coreEvents.PullRequest(ctx, tx, s.issue.Key, pullRequestEventKey(kind, pr, at), s.taskID.String(), pr, tells, at)
}

func (e *Engine) ownOfTask(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest) (bool, error) {
	own, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || own == nil {
		return false, err
	}
	return e.samePullRequest(*own, pr), nil
}

func (e *Engine) reaskRound(ctx context.Context, tx pgx.Tx, s TaskScope, pr *record.PullRequest, prior record.PullRequest, by string) error {
	if !s.reviewRoundOpen() {
		if by == byPush || by == byReopen {
			_, err := e.applyDirectReview(ctx, tx, s, pr)
			return err
		}
		return nil
	}
	batch, _ := ctx.Value(heldRoundsKey{}).(*heldBatch)
	pending := batch != nil && slices.ContainsFunc(batch.rounds, func(pending heldRound) bool {
		return pending.scope.issue.Key == s.issue.Key && pending.scope.walk.Task == s.walk.Task
	})
	var reviewer record.PhaseRow
	var pulls roundPulls
	var before round
	if !pending {
		var err error
		if reviewer, err = e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer); err != nil {
			return err
		}
		if pulls, err = e.roundPullsAt(ctx, tx, s, pr); err != nil {
			return err
		}
		found := e.withPull(pulls, prior)
		if batch != nil {
			for _, held := range batch.priors {
				found = e.withPull(found, held)
			}
		}
		before = e.reviewRound(s.roundAt(), reviewer, found)
	}
	applied := false
	if by == byPush || by == byReopen {
		var err error
		if applied, err = e.applyDirectReview(ctx, tx, s, pr); err != nil {
			return err
		}
	}
	switch {
	case pending:
		return nil
	case batch != nil:
		batch.rounds = append(batch.rounds, heldRound{scope: s, before: before, by: by})
		return nil
	case applied:
		var err error
		if reviewer, err = e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer); err != nil {
			return err
		}
		if pulls, err = e.roundPullsAt(ctx, tx, s, pr); err != nil {
			return err
		}
	}
	_, err := e.settleRound(ctx, tx, s, reviewer, pulls, before, by)
	return err
}

type heldRound struct {
	scope  TaskScope
	before round
	by     string
}

type heldBatch struct {
	rounds []heldRound
	priors map[PullRequestKey]record.PullRequest
}

type heldRoundsKey struct{}

func (e *Engine) merged(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMerged) (intake.Result, error) {
	pr, err := e.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil {
		left, err := e.writeLeftRow(ctx, tx, fact.Repo, fact.Number, func(left *record.PullRequest) bool {
			if left.State == record.PullRequestMerged {
				return false
			}
			markMerged(left, fact)
			return true
		})
		if err != nil || left {
			return intake.Result{}, err
		}
		return intake.Result{}, e.readUnrecordedLink(ctx, tx, fact.Repo, fact.Number, "merged")
	}
	if pr.State == record.PullRequestMerged {
		return intake.Result{}, nil
	}
	if earlier, err := e.earlierRunChange(ctx, tx, *pr, "merged", fact.MergedAt); err != nil || earlier {
		return intake.Result{}, err
	}
	prior := *pr
	if fact.HeadSHA != "" {
		if fact.HeadSHA != pr.HeadSHA {
			*pr = classify.AdvancePullRequestHead(*pr, classify.Arrival{}, fact.HeadSHA)
		}
		pr.Pushes = nil
	}
	markMerged(pr, fact)
	if fact.Base != "" {
		pr.Base = fact.Base
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if err := e.putPullRequest(ctx, tx, *pr); err != nil {
		return intake.Result{}, err
	}
	if err := e.store.ObserveFlowMerge(ctx, tx, issue.Project, *pr, e.now()); err != nil {
		return intake.Result{}, err
	}
	s, err := pullRequestScope(ctx, e.store, tx, *issue, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	issue = &s.issue
	own, err := e.ownOfTask(ctx, tx, s, *pr)
	if err != nil {
		return intake.Result{}, err
	}
	if own {
		pr.Linked = false
		pr.MergedAsOwn = true
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return intake.Result{}, err
		}
		if s.walk.Merges {
			if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *pr, false); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if err := e.raisePullRequest(ctx, tx, s, "merged", *pr, false, fact.MergedAt); err != nil {
		return intake.Result{}, err
	}
	if !own {
		return intake.Result{}, e.mergedNotOwn(ctx, tx, s, pr, prior)
	}
	if s.awaitsMerge() {
		return intake.Result{}, nil
	}
	if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("pull request %s of %s merged while its task %q was in %s, not merging", prName(pr.Repo, pr.Number), issue.Key, s.Task(), s.at())}); err != nil {
		return intake.Result{}, err
	}
	if err := e.reaskRound(ctx, tx, s, pr, prior, byMerge); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

func markMerged(pr *record.PullRequest, fact intake.PullRequestMerged) {
	pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fact.MergeSHA, fact.MergedAt
	pr.ConflictingHead, pr.ConflictRead, pr.ConflictNotice = "", nil, nil
}

func (e *Engine) closeMerged(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	if !s.awaitsMerge() {
		return nil, nil
	}
	if pr.Linked && pr.Task == "" {
		return e.takeMerge(ctx, tx, s, pr, applied)
	}
	if err := e.raisePullRequest(ctx, tx, s, "reconsider-merge", *pr, false, e.now()); err != nil {
		return nil, err
	}
	return setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, s.issue.Key)
}

func (e *Engine) takeMerge(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) ([]heldLink, error) {
	s.walk.State, s.walk.HoldReason, s.walk.HoldOriginUnknown = record.TaskRunning, "", false
	if err := e.completeSnapshotFromRow(ctx, tx, &s.issue, pr); err != nil {
		return nil, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree)
	if err != nil {
		return nil, err
	}
	holds, err := setHolds(ctx, e.store, e.cfg.RepositoryRenames, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if len(holds) > 0 {
		e.logOnCommit(ctx, "workflow: a merged issue's close waits for the pull requests of its set that hold it", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "holds", len(holds), "lingers", lingers)
		return holds, e.tellHolds(ctx, tx, s.issue, holds)
	}
	waits, err := e.awaitsBoot(ctx, tx)
	if err != nil {
		return nil, err
	}
	if waits {
		e.logOnCommit(ctx, "workflow: a merged issue waits in merging until the boot has taken the links of the running issues", "issue", s.issue.Key,
			"tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "lingers", lingers)
		return nil, nil
	}
	merge, err := e.newestMergeOfRun(ctx, tx, s.issue, applied)
	if err != nil {
		return nil, err
	}
	if merge == nil {
		e.logOnCommit(ctx, "workflow: no merge of the issue's run counts and its snapshot names none the record holds merged, so the merge applied moves the issue as main does (D10)",
			"issue", s.issue.Key, "tree", s.issue.Tree, "pullRequest", prName(pr.Repo, pr.Number), "mergedAt", pr.MergedAt)
		merge = pr
	}
	if _, err := e.keepMergeOfRun(ctx, tx, &s.issue, *merge, pr.Linked && pr.Task == ""); err != nil {
		return nil, err
	}
	if !lingers {
		return nil, e.transition(ctx, tx, s, TriggerPullRequestMerged, record.TaskPlace{}, record.PhaseRow{}, pr, "")
	}
	w := s.walk
	now := e.now()
	ended, err := e.mergedEntry(ctx, tx, &s, pr, now)
	if err != nil {
		return nil, err
	}
	row, ok := w.row(phase.Merging, TriggerPullRequestMerged, record.TaskPlace{}, Snapshot{Phase: phase.Merging})
	if !ok {
		return nil, nil
	}
	if err := e.endSlotBinding(ctx, tx, &s.issue); err != nil {
		return nil, err
	}
	status := PhaseStatus(row.To)
	if err := e.status(ctx, tx, s.issue, status, ""); err != nil {
		return nil, err
	}
	if err := e.nameMoveEnd(ctx, s, TriggerPullRequestMerged, placeNamed(row.ToPlace, row.To), record.PhaseRow{}); err != nil {
		return nil, err
	}
	if err := e.moveTask(ctx, tx, &s, row.To, row.ToPlace, record.TaskDone); err != nil {
		return nil, err
	}
	if status != "" {
		s.issue.Status = status
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return nil, err
	}
	issue, view, err := e.storeEnteredWait(ctx, tx, &s, ended, now)
	if err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: a lingering tree's member waits in verifying at its merge", "issue", issue.Key, "tree", issue.Tree, "pullRequest", pr.Number, "status", issue.Status)
	return nil, e.waitEntered(ctx, tx, issue, view, pr)
}

func (e *Engine) writeLeftRow(ctx context.Context, tx pgx.Tx, repo string, number int, end func(left *record.PullRequest) bool) (bool, error) {
	left, issue, err := e.leftRow(ctx, tx, repo, number)
	if err != nil || left == nil {
		return false, err
	}
	if !end(left) {
		return true, nil
	}
	e.logOnCommit(ctx, "workflow: GitHub ended a pull request its issue left on another repository; the record writes the end on that row alone and tells nobody",
		"issue", left.Issue, "issueRepo", issue.Repo, "pullRequest", prName(left.Repo, left.Number), "state", left.State)
	if err := e.store.PutPullRequest(ctx, tx, *left); err != nil {
		return true, err
	}
	if left.State == record.PullRequestMerged {
		if err := e.store.ObserveFlowMerge(ctx, tx, issue.Project, *left, e.now()); err != nil {
			return true, err
		}
	}
	return true, e.store.MarkPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number)
}

func (e *Engine) earlierRunChange(ctx context.Context, tx pgx.Tx, pr record.PullRequest, what string, made time.Time) (bool, error) {
	if pr.State == record.PullRequestMerged || made.IsZero() {
		return false, nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	run, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	own, atMerge, err := e.ownOfRow(ctx, tx, *issue, pr)
	if err != nil || atMerge || changedInRun(made, own, *issue, run) {
		return false, err
	}
	if err := e.store.ClearEarlierRunPullRequest(ctx, tx, issue.Key, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	name := prName(pr.Repo, pr.Number)
	began := "its run has no start recorded and stands in " + string(issue.Phase)
	if run != nil {
		began = "its run began at " + run.StartedAt.UTC().Format(time.RFC3339)
	}
	e.logOnCommit(ctx, "workflow: a merge or a close GitHub made before the issue's run began records nothing of the pull request",
		"issue", issue.Key, "pullRequest", name, "cause", fmt.Sprintf("GitHub %s it at %s, before %s", what, made.UTC().Format(time.RFC3339), began),
		"own", own, "linked", pr.Linked)
	if !pr.Linked {
		return true, nil
	}
	if err := e.store.MarkPullRequestLinkClearedRead(ctx, tx, pr.Repo, pr.Number); err != nil {
		return false, err
	}
	_, err = e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its linked %s, %s before this run began, is recorded no more", name, what))
	return true, err
}

func (e *Engine) lastClosed(ctx context.Context, tx pgx.Tx, s TaskScope, closed string) error {
	issue := s.issue
	judged, err := e.judgeMergeWait(ctx, tx, issue.Key, nil, fmt.Sprintf("its last open pull request %s closed without a merge", closed))
	if err != nil || judged.moved || judged.waits || len(judged.holds) > 0 {
		return err
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("pull request %s of %s closed without merging while its task %q was in %s", closed, issue.Key, s.Task(), s.at())})
}

func (e *Engine) dequeued(ctx context.Context, tx pgx.Tx, fact intake.PullRequestDequeued) (intake.Result, error) {
	pr, err := e.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Reason == intake.DequeuedByMerge && fact.Merge != nil {
		if pr != nil {
			message := "workflow: a pull request left the merge queue by its merge, which the event reports; the merge is applied, and nothing is read"
			if pr.State == record.PullRequestMerged {
				message = "workflow: a pull request left the merge queue after its merge was already recorded"
			}
			e.logOnCommit(ctx, message, "issue", pr.Issue, "pullRequest", fact.Number, "head", fact.HeadSHA,
				"reason", fact.Reason, "merge_queue_reads", 0, "mergeCommit", fact.Merge.MergeSHA)
		}
		return e.merged(ctx, tx, *fact.Merge)
	}
	if pr == nil {
		return intake.Result{}, nil
	}
	read := record.MergeQueueRead{Repo: pr.Repo, Number: fact.Number, Head: fact.HeadSHA}
	at, err := MergingAt(ctx, e.store, tx, pr.Issue, read.RepoOf, read.Number, read.Head)
	issue, why := at.Issue, at.Left
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	logRemoval := func(message string, reads int, extra ...any) {
		e.logOnCommit(ctx, message, append([]any{
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.HeadSHA,
			"reason", fact.Reason, "merging_at_head", why == "", "merge_queue_reads", reads,
		}, extra...)...)
	}
	if why != "" {
		logRemoval("workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read", 0, "why", why)
		return intake.Result{}, nil
	}
	if fact.Reason == intake.DequeuedByMerge {
		logRemoval("workflow: a pull request in merging left the merge queue by its merge; nothing is read, and its closed applies the merge", 0)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, read); err != nil {
		return intake.Result{}, err
	}
	logRemoval("workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once", 1)
	return intake.Result{}, nil
}

func (e *Engine) mergeQueueReadDone(ctx context.Context, tx pgx.Tx, fact intake.MergeQueueReadDone) (intake.Result, error) {
	removal := record.MergeQueueRemoval{Repo: fact.Repo, Number: fact.Number, Head: fact.Head, Unread: fact.Unread}
	at, err := MergingAt(ctx, e.store, tx, fact.Issue, removal.RepoOf, removal.Number, removal.Head)
	issue, why := at.Issue, at.NoticeLeft()
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if why != "" {
		e.logOnCommit(ctx, "workflow: the merge-queue read finished without a merger to tell",
			"issue", issue.Key, "pullRequest", fact.Number, "head", fact.Head, "unread", fact.Unread, "why", why)
		return intake.Result{}, nil
	}
	if err := e.enqueue(ctx, tx, issue.Key, removal); err != nil {
		return intake.Result{}, err
	}
	e.logOnCommit(ctx, "workflow: the merger is owed word that its pull request left the merge queue",
		"issue", issue.Key, "pullRequest", fact.Number, "head", fact.Head, "unread", fact.Unread)
	return intake.Result{}, nil
}

type MergeAt struct {
	Issue       *record.Issue
	PullRequest *record.PullRequest
	Task        string
	Merger      claim.Token
	Left        string
}

func (at MergeAt) NoticeLeft() string {
	if at.Left != "" {
		return at.Left
	}
	if at.Merger == "" {
		return "the pull request has no open merger run"
	}
	return ""
}

func MergingAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, repoOf func(string) string, number int, head string) (MergeAt, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return MergeAt{}, err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return MergeAt{}, err
	}
	stored, err := store.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return MergeAt{}, err
	}
	repo := repoOf(issue.GitHubRepo)
	rows, err := store.MergeRunPullRequestRows(ctx, tx, key)
	if err != nil {
		return MergeAt{}, err
	}
	at := MergeAt{Issue: issue}
	for i := range rows {
		if rows[i].Number == number && strings.EqualFold(rows[i].Repo, repo) {
			at.PullRequest, at.Task = &rows[i], rows[i].Task
			break
		}
	}
	var assignedLink bool
	if at.PullRequest == nil {
		if task, sole := stored.MergingTask(); sole || stored == nil {
			linked, err := store.PullRequestRowByNumber(ctx, tx, repo, number)
			if err != nil {
				return MergeAt{}, err
			}
			at.Task = task
			if linked != nil && linked.Issue == key && linked.Linked {
				at.PullRequest = linked
				assignedLink = true
			}
		}
	}
	standing := *issue
	runTask := at.Task
	if stored == nil {
		runTask = defaultTask
	} else if s, ok := scopeOn(*issue, stored, at.Task); ok {
		standing.Phase = s.at()
	}
	at.Left = leftMergingAt(standing, lingers, at.PullRequest, repo, number, head)
	if at.Left != "" || runTask == "" {
		return at, nil
	}
	place := record.StepPlace{Task: runTask, Kind: record.PlaceMerge}
	run, ran, err := store.LatestRun(ctx, tx, key, place)
	if err != nil {
		return MergeAt{}, err
	}
	if ran && run.Mark == record.RunOpen && run.Ref.Generation() == issue.Generation && run.Role == claim.RoleMerger &&
		(assignedLink || run.PullRequest.Names(repo, number)) {
		at.Task, at.Merger = runTask, run.Claim
	}
	return at, nil
}

func leftMergingAt(issue record.Issue, lingers bool, pr *record.PullRequest, repo string, number int, head string) string {
	switch {
	case issue.Phase != phase.Merging:
		return fmt.Sprintf("the issue stands in %s, not merging", issue.Phase)
	case record.OutOfWorkflow(issue.Status):
		return fmt.Sprintf("the issue is out of the workflow at status %s", issue.Status)
	case lingers:
		return "the issue's tree lingers or has closed"
	case pr == nil:
		return "the record holds no pull request for the issue"
	case pr.Number != number || !strings.EqualFold(pr.Repo, repo):
		return fmt.Sprintf("the record holds pull request %s for the issue", prName(pr.Repo, pr.Number))
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA != head:
		return fmt.Sprintf("the record holds the pull request at %s", pr.HeadSHA)
	}
	return ""
}
