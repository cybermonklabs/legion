package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) mergeQueueRead(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRead) error {
	if r.readPullRequest == nil || r.applyMergeability == nil || r.mergeStateWait == nil {
		return errors.New("merge-queue read executor has no read of a pull request from GitHub")
	}
	at, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	if at.Left != "" {
		r.log.Info("outbox merge-queue read finished: the issue left merging at that head",
			"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "why", at.Left)
		return nil
	}
	pr := at.PullRequest
	attempt := row.Attempts + 1
	bounded, cancel := context.WithTimeout(ctx, issueRead)
	_, pull, failed := r.readPullRequest(bounded, *pr)
	cancel()
	readAt := r.now().UTC()
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "attempt", attempt}
	switch {
	case failed == nil && pull.Merged:
		r.log.Info("outbox merge-queue read: GitHub answered merged; the merge is applied", append(attributes, "mergeCommit", pull.MergeCommitSHA)...)
		if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-queue-merged:%s:%d", row.Issue, row.ID),
			intake.PullRequestMerged{Repo: pr.Repo, Number: payload.Number, MergeSHA: pull.MergeCommitSHA,
				HeadSHA: pull.Head.SHA, Base: pull.Base.Ref, MergedAt: pull.MergedAt}, r.handlers...); err != nil {
			return fmt.Errorf("apply the merge of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
		return nil
	case failed == nil:
		applied, err := r.applyMergeability(ctx, *pr, pull, readAt, fmt.Sprintf("merge-queue-mergeability:%s:%d:%d", row.Issue, row.ID, attempt))
		if err != nil {
			return fmt.Errorf("apply the mergeability of %s's pull request #%d: %w", row.Issue, payload.Number, err)
		}
		r.log.Info("outbox merge-queue read: GitHub answered not merged", append(attributes, "state", pull.State,
			"mergeable", string(applied.Mergeable), "mergeState", string(applied.MergeState))...)
	case attempt < mergeStateLadderReads:
		delay := r.readAgainAfter(failed)
		r.log.Warn("outbox merge-queue read: the read of GitHub failed; it reads again",
			append(attributes, "attempts", mergeStateLadderReads, "wait", delay, "error", failed)...)
		return wait.Until(readAt.Add(delay), fmt.Sprintf("the merge-queue read of %s's pull request #%d reads GitHub again in %s, after the read of attempt %d of %d failed: %v",
			row.Issue, payload.Number, delay, attempt, mergeStateLadderReads, failed))
	default:
		r.log.Error("outbox merge-queue read: the read of the last attempt failed",
			append(attributes, "attempts", mergeStateLadderReads, "error", failed)...)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-queue-read:%s:%d", row.Issue, row.ID),
		intake.MergeQueueReadDone{Issue: row.Issue, Repo: pr.Repo, Number: payload.Number, Head: payload.Head, Unread: failed != nil}, r.handlers...); err != nil {
		return fmt.Errorf("apply the merge-queue read of %s's pull request %s#%d: %w", row.Issue, pr.Repo, payload.Number, err)
	}
	return nil
}

func (r *outbox) mergeQueueRemoval(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRemoval) error {
	if r.supervisor == nil {
		return errors.New("merge-queue removal executor has no claim supervisor")
	}
	at, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "unread", payload.Unread}
	if why := at.NoticeLeft(); why != "" {
		r.log.Info("outbox merge-queue removal finished undelivered", append(attributes, "why", why)...)
		return nil
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, r.pool, row.Issue)
	if err != nil {
		return err
	}
	if stage.ID != "" {
		if !stage.Imported {
			return wait.Errorf("the merge-queue removal of %s waits for its task import", row.Issue)
		}
		return r.deliverConvertedMergeRemoval(ctx, row, at, payload, attributes)
	}
	if r.notices == nil {
		return errors.New("merge-queue removal executor has no Envoy publisher")
	}
	what := "the merge-queue removal of " + row.Issue
	return r.deliverHeld(ctx, row, heldMessage{token: at.Merger, role: claim.RoleMerger,
		what: what, message: payload.Message(row.Issue, at.PullRequest.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed",
		delivered:  "outbox merge-queue removal delivered to the merger", mergeRules: true})
}

func (r *outbox) deliverConvertedMergeRemoval(ctx context.Context, row record.OutboxRow, at workflow.MergeAt,
	payload record.MergeQueueRemoval, attributes []any,
) error {
	client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	st := r.supervisor.store
	if !ok || st == nil || r.reportSender == nil {
		return errors.New("the converted merge-queue removal executor has no task custody or session sender")
	}
	view, err := client.WorkflowSnapshot(ctx, row.Issue)
	if dispatch.Missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	attempt, found := taskAttemptOf(view, at.RunID)
	if view.Issue != row.Issue || !view.Open || !found || !attempt.Current || attempt.Report != nil ||
		attempt.Definition.Role != string(claim.RoleMerger) || attempt.TeamIssue != "" && attempt.TeamIssue != row.Issue {
		return nil
	}
	var slot dispatch.WorkflowTaskSlot
	for _, current := range view.Tasks {
		if current.Key == attempt.TaskKey && current.Attempt == attempt.ID && current.TeamRun == attempt.TeamRun {
			slot = current
			break
		}
	}
	if slot.Key == "" || slot.ClosedAt != nil || slot.Cancelled {
		return nil
	}
	pr := at.PullRequest
	pull := taskLaunchPull(view, pr.Repo, pr.Number)
	if pull == nil || pull.State != "open" || pull.Head != payload.Head {
		return nil
	}
	if len(attempt.Launches) == 0 {
		previous, found, err := st.ReadClaim(ctx, at.Merger)
		if err != nil {
			return err
		}
		if found && previous.Issue == row.Issue && previous.State == supervise.StateFailed {
			r.log.Info("outbox merge-queue removal finished undelivered: the merger's claim has failed", append(attributes, "state", previous.State)...)
			return nil
		}
		return wait.Errorf("the merge-queue removal of %s waits for its current merger to launch", row.Issue)
	}
	latest := attempt.Launches[len(attempt.Launches)-1]
	place := latest.Placement
	if place == nil || place.PullRequest != pr.Number || !strings.EqualFold(place.Repository, pr.Repo) || place.Revision != payload.Head {
		return nil
	}
	launch, err := st.ReadTaskLaunch(ctx, claim.TaskLaunch{
		Issue: row.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: latest.Number,
	}, slot.TeamRun)
	if err != nil {
		return err
	}
	if latest.Retired || latest.EndedAt != nil || launch.EndedAt != nil || latest.Session == "" ||
		launch.Session != latest.Session || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		return wait.Errorf("the merge-queue removal of %s waits for its current merger's registered session", row.Issue)
	}
	machine, unpin, exists, err := r.supervisor.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if !exists {
		return wait.Errorf("the merge-queue removal of %s waits for its merger's recorded process", row.Issue)
	}
	defer unpin()
	worker := machine.View().Claim
	if worker.State == supervise.StateFailed {
		r.log.Info("outbox merge-queue removal finished undelivered: the merger's claim has failed", append(attributes, "state", worker.State)...)
		return nil
	}
	if worker.Locator == nil || worker.Locator.Claim != launch.ProcessLocator.Claim ||
		worker.Locator.Incarnation != launch.ProcessLocator.Incarnation {
		return wait.Errorf("the merge-queue removal of %s waits for the merger's recorded process", row.Issue)
	}
	checking := false
	err = machine.SendReportReturn(ctx, row.Issue, launch.ProcessGeneration, launch.Session, func() error {
		checking = true
		eligible, err := client.TaskLaunchEligible(ctx, launch.TaskLaunch, launch.Session, launch.TaskLaunchProof)
		if taskCustodyRefusal(err) {
			return wait.Errorf("the merge-queue removal of %s waits for current merger custody: %w", row.Issue, err)
		}
		if err != nil || !eligible {
			return err
		}
		_, paused, err := st.OpenPause(ctx, r.dispatchProject)
		if err != nil {
			return err
		}
		release, released, err := st.ReadProjectRelease(ctx, r.project)
		if err != nil {
			return err
		}
		if paused || released && release.EndedAt.IsZero() {
			return wait.Errorf("the merge-queue removal of %s waits for its project to resume", row.Issue)
		}
		stoppedBy, err := st.IssueStopSource(ctx, row.Issue)
		if err != nil || stoppedBy != "" {
			return err
		}
		if err := r.reportSender(ctx, notify.Message{Target: launch.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			Text: payload.Message(row.Issue, pr.Repo), IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true}); err != nil {
			return err
		}
		r.log.Info("outbox merge-queue removal delivered to the merger", append(attributes, "claim", launch.Claim, "session", launch.Session)...)
		return nil
	})
	if errors.Is(err, supervise.ErrMachineBusy) || err == nil && !checking {
		return wait.Errorf("the merge-queue removal of %s waits for its merger's exact process and session", row.Issue)
	}
	return err
}

type heldMessage struct {
	token      claim.Token
	role       claim.Role
	what       string
	message    string
	attributes []any
	claimEnded string
	delivered  string
	end        func(ctx context.Context, delivered bool, told uint64) error
	mergeRules bool
	reviews    bool
}

func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	launch, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	gone, err := r.claimNotComing(ctx, launch)
	if err != nil {
		return err
	}
	if gone == "" {
		if r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
			if reviewWait := r.supervisor.deps.DeliveryWaits(launch.Claim, m.reviews, outboxHoldSource(row.ID)); reviewWait != nil {
				return reviewWait
			}
		}
		coming, err := r.deliveryLaunchOf(ctx, m.token)
		if err != nil {
			return err
		}
		if coming.parked {
			return r.parkedWait(coming.turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
				m.what, m.role, coming.turn.UTC().Format(time.RFC3339)))
		}
		if coming.bootStart {
			return bootStartWait(m.what, coming.view, coming.bootUntil)
		}
		launch, err = r.heldClaim(ctx, nil, m.token)
		if err != nil {
			return err
		}
		gone, err = r.claimNotComing(ctx, launch)
		if err != nil {
			return err
		}
	}
	if gone != "" {
		if m.end != nil {
			if err := m.end(ctx, false, 0); err != nil {
				return err
			}
		}
		r.log.Info(m.claimEnded, append(m.attributes, "state", launch.State)...)
		r.releaseReviewHold(row.Issue, m.token, row.ID)
		return nil
	}
	if launch.Generation == 0 {
		return wait.Errorf("%s waits for its %s's claim's first launch to register its session: no launch of that claim holds the role yet",
			m.what, m.role)
	}
	if launch.Session == "" || (supervise.Unregistered(launch.State) && launch.State != supervise.StateQueued) {
		return wait.Errorf("%s waits for its %s's launch %d, which is %s, to register its session: a publish now would reach an earlier launch's session or none",
			m.what, m.role, launch.Generation, launch.State)
	}
	message := m.message
	if m.reviews {
		if err := r.reviewerAtRecordedHead(ctx, m); err != nil {
			return err
		}
	}
	if r.supervisedClaim(m.token).Role == claim.RoleReviewer {
		message += reviewround.Contract("", r.commentReviews())
	}
	if m.mergeRules {
		message = supervise.MergingTask(message, row.Issue, r.commentReviews())
	}
	if err := r.launchHolds(ctx, m, launch); err != nil {
		return err
	}
	holder, published := r.publishTo(ctx, row, notify.RoleTopicPrefix+string(m.token), message, message, m.role)
	switch {
	case published == nil && holder != "" && !launch.HoldsSession(holder):
		if err := r.countAttempt(ctx, row); err != nil {
			return fmt.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d, and counting the take did not confirm its commit: %w",
				m.what, holder, launch.Session, m.role, launch.Generation, err)
		}
		return wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
			m.what, holder, launch.Session, m.role, launch.Generation)
	case published == nil:
		r.log.Info(m.delivered, m.attributes...)
		if m.end != nil {
			var told uint64
			if holder != "" && launch.HoldsSession(holder) {
				told = launch.Generation
			}
			return m.end(ctx, true, told)
		}
		return nil
	case errors.Is(published, notify.ErrNoHolder):
		return wait.Errorf("%s waits for a session to hold its %s's role: %w", m.what, m.role, published)
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return wait.Errorf("%s waits for its %s, whose session the listener reports %s: %w", m.what, m.role, notify.StateUnresponsive, published)
	}
	return fmt.Errorf("publish %s to its %s: %w", m.what, m.role, published)
}

func (r *outbox) launchHolds(ctx context.Context, m heldMessage, launch supervise.ClaimView) error {
	holder, state, err := r.notices.RoleHolder(ctx, string(m.token))
	if err != nil {
		return fmt.Errorf("read the holder of its %s's role before %s goes out: %w", m.role, m.what, err)
	}
	if holder != "" && !launch.HoldsSession(holder) {
		return wait.Errorf("%s waits for session %s of its %s's launch %d to hold the role (the listener names %s): a publish now would be handed to that session",
			m.what, launch.Session, m.role, launch.Generation, holderNamed(holder, state))
	}
	return nil
}

func (r *outbox) reviewerAtRecordedHead(ctx context.Context, m heldMessage) error {
	if r.supervisor == nil {
		return nil
	}
	machine, ok := r.supervisor.Machine(m.token)
	if !ok {
		return nil
	}
	holds, err := machine.ReviewHeadHolds(ctx)
	switch {
	case errors.Is(err, supervise.ErrMachineBusy):
		return wait.Errorf("%s waits for its %s's machine, which is deciding something else", m.what, m.role)
	case err != nil:
		return fmt.Errorf("read which head %s's %s works at: %w", m.what, m.role, err)
	case !holds:
		return wait.Errorf("%s waits for its %s to be started again at the head its record holds, the one head that process can read", m.what, m.role)
	}
	return nil
}

func (r *outbox) mergingAt(ctx context.Context, key string, repoOf func(issueRepo string) string, number int, head string) (workflow.MergeAt, error) {
	var at workflow.MergeAt
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		at, err = workflow.MergingAt(ctx, r.records, tx, key, repoOf, number, head)
		return err
	}); err != nil {
		return workflow.MergeAt{}, fmt.Errorf("read the merge of %s's pull request %d: %w", key, number, err)
	}
	if at.Issue == nil {
		at.Left = "the issue is not recorded"
	}
	return at, nil
}
