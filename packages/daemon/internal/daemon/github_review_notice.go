package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (q *taskIssueQueue) queueGitHubReview(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, events *reconcileEvents) error {
	review, found, err := intake.ReadGitHubReview(ctx, events.read, hint)
	if err != nil || !found {
		return err
	}
	w := q.work
	owner, project := snapshot.Issue, snapshot.Project
	task, err := branchReviewTask(ctx, w.bootStore, snapshot, review)
	if err != nil {
		return err
	}
	if task != nil {
		owner, project = cmp.Or(task.TeamIssue, owner), cmp.Or(task.TeamProject, project)
	}
	if project != w.dispatchProject || !claim.KeyOfProject(project, owner) {
		return nil
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, owner)
		if err != nil || issue == nil || issue.Project != project || issue.Tree == "" {
			return err
		}
		key := fmt.Sprintf("%d/%d/%d", review.RepositoryID, review.PullID, review.ReviewID)
		fresh, err := w.records.MarkProcessed(ctx, tx, "github-review-notice", key)
		if err != nil || !fresh {
			return err
		}
		payload := record.Notice{Kind: record.GitHubReviewNoticeKind, Role: claim.RoleArchitect,
			GitHubReview: &record.GitHubReviewNotice{SourceIssue: snapshot.Issue, SourceEvent: hint.Event,
				SourceRevision: hint.Revision, GitHubReviewSubmitted: review}}
		row, err := record.NewOutboxRow(owner, payload, w.clockNow())
		if err != nil {
			return err
		}
		if err := w.records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { w.wakeOutbox(owner, row.Kind) })
		return nil
	})
}

func branchReviewTask(ctx context.Context, launches *store.Store, snapshot dispatch.WorkflowSnapshot, review wireevents.GitHubReviewSubmitted) (*dispatch.WorkflowAttempt, error) {
	var owner *dispatch.WorkflowAttempt
	for _, slot := range snapshot.Tasks {
		if slot.Attempt == "" || slot.TeamRun == "" || slot.Cancelled || slot.ClosedAt != nil || slot.Child != nil {
			continue
		}
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || !attempt.Current || attempt.TaskKey != slot.Key || attempt.TeamRun != slot.TeamRun ||
			!verificationBranchProducer(attempt.Definition) || attempt.Definition.Role != slot.Role {
			continue
		}
		if len(attempt.Launches) == 0 {
			continue
		}
		launch := &attempt.Launches[len(attempt.Launches)-1]
		matches, err := reviewTaskBranch(ctx, launches, snapshot.Issue, attempt, launch, review)
		if err != nil {
			return nil, err
		}
		if !matches {
			continue
		}
		if owner != nil {
			return nil, nil
		}
		owner = &attempt
	}
	return owner, nil
}

func reviewTaskBranch(ctx context.Context, launches *store.Store, issue string, attempt dispatch.WorkflowAttempt,
	launch *dispatch.WorkflowLaunch, review wireevents.GitHubReviewSubmitted,
) (bool, error) {
	if launch.BindingID == "" || launch.Session == "" || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
		return false, nil
	}
	placement := launch.Placement
	if placement == nil || !strings.EqualFold(placement.Repository, review.Repo) ||
		placement.RepositoryID != 0 && placement.RepositoryID != review.RepositoryID ||
		placement.PullID != 0 && placement.PullID != review.PullID {
		return false, nil
	}
	if placement.PullRequest != 0 {
		return placement.PullRequest == review.Number &&
			placement.RepositoryID == review.RepositoryID && placement.PullID == review.PullID, nil
	}
	key := claim.TaskLaunch{Issue: issue, Task: attempt.TaskKey, Attempt: attempt.ID, Launch: launch.Number}
	saved, err := launches.ReadTaskLaunch(ctx, key, attempt.TeamRun)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return false, nil
	}
	return err == nil && saved.BindingID == launch.BindingID && saved.Session == launch.Session &&
		saved.EndedAt == nil && saved.ExecutionEndedAt == nil && saved.ScopeEnd == nil &&
		saved.Branch != nil && *saved.Branch == review.Branch, err
}

func (r *outbox) deliverGitHubReview(ctx context.Context, row record.OutboxRow, payload record.Notice) error {
	review := payload.GitHubReview
	client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok || r.supervisor == nil || r.supervisor.store == nil || r.notices == nil || r.reviewSender == nil || r.resolveReviewSend == nil {
		return errors.New("a GitHub review notice requires Dispatch custody, supervision and an Envoy sender")
	}
	if first := row.FirstPublish; first != nil && first.ReviewSession != "" {
		accepted, err := r.resolveReviewSend(ctx, first.ReviewSession, first.DedupeKey)
		if err != nil || accepted {
			return err
		}
		row, err = r.replaceReviewPublish(ctx, row, record.FirstPublish{Message: first.Message, Payload: first.Payload, DedupeKey: first.DedupeKey})
		if err != nil {
			return err
		}
	}
	if row.FirstPublish != nil && row.FirstPublish.Topic == "" {
		head, err := r.readReviewHead(ctx, *review)
		if err != nil {
			return err
		}
		payload.Reason = gitHubReviewText(*review, head)
		return r.notice(ctx, row, payload)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, review.SourceIssue)
	if dispatch.Missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if snapshot.Issue != review.SourceIssue {
		return fmt.Errorf("read GitHub review custody of %s: Dispatch returned %s", review.SourceIssue, snapshot.Issue)
	}
	head, err := r.readReviewHead(ctx, *review)
	if err != nil {
		return err
	}
	attempt, err := branchReviewTask(ctx, r.supervisor.store, snapshot, review.GitHubReviewSubmitted)
	if err != nil {
		return err
	}
	if attempt != nil && (cmp.Or(attempt.TeamIssue, snapshot.Issue) != row.Issue ||
		cmp.Or(attempt.TeamProject, snapshot.Project) != r.dispatchProject) {
		attempt = nil
	}
	payload.Reason = gitHubReviewText(*review, head)
	sent, err := r.sendGitHubReviewToBranch(ctx, client, snapshot, &row, payload, attempt)
	if sent && err == nil || err != nil && !errors.Is(err, notify.ErrRefused) {
		return err
	}
	if first := row.FirstPublish; first != nil && first.Topic != "" {
		target, direct := strings.CutPrefix(first.Topic, "session.")
		if !direct || target == "" {
			return fmt.Errorf("review outbox row %d has an invalid direct destination %q", row.ID, first.Topic)
		}
		accepted, err := r.resolveReviewSend(ctx, target, first.DedupeKey)
		if err != nil || accepted {
			return err
		}
		row, err = r.keepReviewArchitectPublish(ctx, row, payload)
		if err != nil {
			return err
		}
	}
	return r.notice(ctx, row, payload)
}

func (r *outbox) readReviewHead(ctx context.Context, queued record.GitHubReviewNotice) (string, error) {
	if queued.SourceEvent == 0 {
		return "", nil
	}
	review, found, err := intake.ReadGitHubReview(ctx, r.dispatch.IssueEvent, intake.IssueHint{
		Issue: queued.SourceIssue, Event: queued.SourceEvent, Revision: queued.SourceRevision, Kind: intake.GitHubReviewSubmittedEvent,
	})
	if err != nil {
		return "", err
	}
	if !found || review.RepositoryID != queued.RepositoryID || review.PullID != queued.PullID ||
		review.ReviewID != queued.ReviewID || !strings.EqualFold(review.Repo, queued.Repo) || review.Number != queued.Number {
		return "", fmt.Errorf("Dispatch did not return the recorded GitHub review %d of %s", queued.ReviewID, queued.SourceIssue)
	}
	return review.CurrentHead, nil
}

func (r *outbox) keepReviewArchitectPublish(ctx context.Context, row record.OutboxRow, payload record.Notice) (record.OutboxRow, error) {
	notice, _ := payload.Published(row.ID)
	encoded, err := json.Marshal(notice)
	if err != nil {
		return row, err
	}
	fallback := record.FirstPublish{Message: noticeSummary(payload.Kind, row.Issue), Payload: string(encoded), DedupeKey: row.FirstPublish.DedupeKey}
	return r.replaceReviewPublish(ctx, row, fallback)
}

func (r *outbox) replaceReviewPublish(ctx context.Context, row record.OutboxRow, next record.FirstPublish) (record.OutboxRow, error) {
	keeping, cancel := pg.BoundAfterAcquire(ctx, firstPublishAcquire, firstPublishWrite)
	defer cancel()
	if err := store.Transact(keeping, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ReplaceReviewDirectPublish(ctx, tx, row, next)
	}); err != nil {
		return row, err
	}
	row.FirstPublish = &next
	return row, nil
}

func (r *outbox) reviewSendKey(row record.OutboxRow) string {
	micros := r.now().UnixMicro()
	if first := row.FirstPublish; first != nil {
		if prior, err := strconv.ParseInt(first.DedupeKey[strings.LastIndexByte(first.DedupeKey, ':')+1:], 10, 64); err == nil && micros <= prior {
			micros = prior + 1
		}
	}
	return fmt.Sprintf("legion-review:%s:%d:%d", r.dispatchProject, row.ID, micros)
}

func (r *outbox) deliverReviewArchitect(ctx context.Context, row record.OutboxRow, payload, notice record.Notice,
	tree treeSnapshot, architect claim.Token,
) error {
	role := string(architect)
	holder, err := r.notices.RoleHolder(ctx, role)
	if err != nil {
		return err
	}
	if holder.Session == "" {
		role = string(claim.ControllerToken(r.project))
		if holder, err = r.notices.RoleHolder(ctx, role); err != nil {
			return err
		}
	}
	if holder.State == notify.StateUnresponsive {
		return r.noticeAnswered(ctx, row, payload, tree, architect, notify.Published{}, notify.ErrHolderUnresponsive)
	}
	if holder.Gone || holder.State != notify.StateLive || holder.Session == "" {
		return r.noticeAnswered(ctx, row, payload, tree, architect, notify.Published{}, notify.ErrNoHolder)
	}
	topic := notify.RoleTopicPrefix + role
	first := record.FirstPublish{Topic: topic, ReviewSession: holder.Session, Message: noticeSummary(payload.Kind, row.Issue), DedupeKey: r.reviewSendKey(row)}
	if err := r.heldBack(ctx, topic, first.DedupeKey); err != nil {
		return r.noticeAnswered(ctx, row, payload, tree, architect, notify.Published{}, err)
	}
	if row.FirstPublish != nil {
		encoded, err := json.Marshal(notice)
		if err != nil {
			return err
		}
		first.Payload = string(encoded)
		if _, err := r.replaceReviewPublish(ctx, row, first); err != nil {
			return err
		}
	} else {
		first, _, err = r.firstPublish(ctx, row, first, notice, nil, nil)
		if err != nil {
			return err
		}
	}
	if first.ReviewSession != holder.Session || first.Topic != topic {
		return wait.Errorf("the GitHub review notice for %s has an earlier architect send to resolve", row.Issue)
	}
	err = r.reviewSender(ctx, notify.Message{Target: first.ReviewSession, SourceSession: dispatch.DaemonSession(r.dispatchProject),
		ReviewRole: role, Text: first.Message, Payload: first.Payload, IdempotencyKey: first.DedupeKey, LiveOnly: true, ConnectedOnly: true})
	if err != nil {
		return err
	}
	return r.noticeAnswered(ctx, row, payload, tree, architect, notify.Published{Holder: first.ReviewSession}, nil)
}

func (r *outbox) sendGitHubReviewToBranch(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot,
	row *record.OutboxRow, payload record.Notice, attempt *dispatch.WorkflowAttempt,
) (bool, error) {
	if attempt == nil || !snapshot.Open || attempt.Report != nil || len(attempt.Launches) == 0 {
		return false, nil
	}
	launch := attempt.Launches[len(attempt.Launches)-1]
	if launch.BindingID == "" || launch.Session == "" || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil {
		return false, nil
	}
	team := snapshot
	if row.Issue != snapshot.Issue {
		var err error
		team, err = client.WorkflowSnapshot(ctx, row.Issue)
		if err != nil {
			return false, err
		}
	}
	if team.Issue != row.Issue || !holdsOwnPlan(team, r.dispatchProject, attempt.TeamRun) {
		return false, nil
	}
	key := claim.TaskLaunch{Issue: snapshot.Issue, Task: attempt.TaskKey, Attempt: attempt.ID, Launch: launch.Number}
	saved, err := r.supervisor.store.ReadTaskLaunch(ctx, key, attempt.TeamRun)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return false, nil
	}
	if err != nil || saved.Session != launch.Session || saved.BindingID != launch.BindingID ||
		saved.EndedAt != nil || saved.ScopeEnd != nil || saved.ExecutionEndedAt != nil {
		return false, err
	}
	machine, found := r.supervisor.Machine(saved.Claim)
	if !found {
		return false, nil
	}
	worker := machine.View().Claim
	if worker.Issue != row.Issue || worker.Role != taskRuntimeRole(attempt.Definition.Role) || !taskSessionOwnsLaunch(worker, saved, attempt.TeamRun) {
		return false, nil
	}
	holder, err := r.notices.RoleHolder(ctx, payload.GitHubReview.Branch)
	if err != nil || holder.Gone || holder.State != notify.StateLive || holder.Session != saved.Session {
		return false, err
	}
	const directPrefix = "session."
	topic := directPrefix + saved.Session
	if first := row.FirstPublish; first != nil && (first.Topic != topic || first.Launch != saved.ProcessGeneration ||
		first.ReviewBinding != saved.BindingID) {
		return false, nil
	}
	var sent bool
	err = machine.SendToLiveSession(ctx, row.Issue, saved.ProcessGeneration, saved.Session, func() error {
		first, _, err := r.firstPublish(ctx, *row, record.FirstPublish{Topic: topic, Message: payload.Reason,
			DedupeKey: r.reviewSendKey(record.OutboxRow{ID: row.ID}),
			Launch:    saved.ProcessGeneration, ReviewBinding: saved.BindingID}, payload, nil, nil)
		if err != nil {
			return err
		}
		row.FirstPublish = &first
		if first.Topic != topic || first.Launch != saved.ProcessGeneration || first.ReviewBinding != saved.BindingID {
			return nil
		}
		sent = true
		return r.reviewSender(ctx, notify.Message{Target: saved.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			ReviewRole: string(saved.Claim), Text: payload.Reason, IdempotencyKey: first.DedupeKey, LiveOnly: true, ConnectedOnly: true})
	})
	if errors.Is(err, supervise.ErrMachineBusy) {
		return false, wait.Errorf("the GitHub review notice waits for claim %s: %w", saved.Claim, err)
	}
	return sent, err
}

func gitHubReviewText(review record.GitHubReviewNotice, head string) string {
	text := fmt.Sprintf("GitHub review %d on %s#%d (%s), by %s, submitted at %s.\nReviewed commit %s. GitHub's head in the review event was %s.",
		review.ReviewID, review.Repo, review.Number, review.State, review.Author, review.SubmittedAt.Format(time.RFC3339Nano),
		review.ReviewedCommit, review.WebhookHead)
	if head == "" {
		text += " Dispatch could not verify the current head."
	} else {
		text += " Current head " + head + "."
		if !strings.EqualFold(review.ReviewedCommit, head) {
			text += " The reviewed head has been superseded."
		}
	}
	return text + "\n\nReview body supplied by GitHub:\n" + review.Body
}
