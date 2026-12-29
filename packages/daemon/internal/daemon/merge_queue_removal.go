package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reviewround"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func (r *outbox) mergeQueueRead(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRead) error {
	if r.readPullRequest == nil || r.applyMergeability == nil || r.mergeStateWait == nil {
		return errors.New("merge-queue read executor has no read of a pull request from GitHub")
	}
	pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	if left != "" {
		r.log.Info("outbox merge-queue read finished: the issue left merging at that head",
			"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "why", left)
		return nil
	}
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
		r.log.Info("outbox merge-queue read: GitHub answered not merged; the merger is told", append(attributes, "state", pull.State,
			"mergeable", string(applied.Mergeable), "mergeState", string(applied.MergeState))...)
	case attempt < mergeStateLadderReads:
		delay := r.readAgainAfter(failed)
		r.log.Warn("outbox merge-queue read: the read of GitHub failed; it reads again",
			append(attributes, "attempts", mergeStateLadderReads, "wait", delay, "error", failed)...)
		return wait.Until(readAt.Add(delay), fmt.Sprintf("the merge-queue read of %s's pull request #%d reads GitHub again in %s, after the read of attempt %d of %d failed: %v",
			row.Issue, payload.Number, delay, attempt, mergeStateLadderReads, failed))
	default:
		r.log.Error("outbox merge-queue read: the read of the last attempt failed; the merger is told that no read succeeded",
			append(attributes, "attempts", mergeStateLadderReads, "error", failed)...)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-queue-read:%s:%d", row.Issue, row.ID),
		intake.MergeQueueReadDone{Issue: row.Issue, Repo: pr.Repo, Number: payload.Number, Head: payload.Head, Unread: failed != nil}, r.handlers...); err != nil {
		return fmt.Errorf("apply the merge-queue read of %s's pull request %s#%d: %w", row.Issue, pr.Repo, payload.Number, err)
	}
	return nil
}

func (r *outbox) mergeQueueRemoval(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRemoval) error {
	if r.notices == nil {
		return errors.New("merge-queue removal executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return errors.New("merge-queue removal executor has no claim supervisor")
	}
	token, err := r.workerToken(ctx, row.Issue, claim.RoleMerger)
	if err != nil {
		return err
	}
	pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "unread", payload.Unread}
	if left != "" {
		r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
		return nil
	}
	return r.deliverHeld(ctx, row, heldMessage{token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, pr.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed",
		delivered:  "outbox merge-queue removal delivered to the merger", mergeRules: true})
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
	meantFor := launch.Generation
	if first := row.FirstPublish; first != nil && first.Launch != 0 {
		meantFor = first.Launch
	}
	taken, published := r.sendAttempt(ctx, row, notify.RoleTopicPrefix+string(m.token), message, message, false, []claim.Role{m.role}, meantFor)
	if outcome, over := unreadEnd(taken, published); over {
		r.log.Info("outbox message to a role finished with no session told", append(m.attributes, "outcome", outcome)...)
		if m.end != nil {
			return m.end(ctx, false, meantFor)
		}
		return nil
	}
	switch {
	case published == nil && taken.Holder != "" && !launch.HoldsSession(taken.Holder):
		if err := r.countAttempt(ctx, row); err != nil {
			return fmt.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d, and counting the take did not confirm its commit: %w",
				m.what, taken.Holder, launch.Session, m.role, launch.Generation, err)
		}
		return wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
			m.what, taken.Holder, launch.Session, m.role, launch.Generation)
	case published == nil:
		r.log.Info(m.delivered, m.attributes...)
		if m.end != nil {
			var told uint64
			if taken.Holder != "" && launch.HoldsSession(taken.Holder) {
				told = launch.Generation
			}
			return m.end(ctx, true, told)
		}
		return nil
	case errors.Is(published, notify.ErrNoHolder):
		return wait.Errorf("%s waits for a session to hold its %s's role: %w", m.what, m.role, published)
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return wait.Errorf("%s waits for its %s, whose session is %s: %w", m.what, m.role, notify.StateUnresponsive, published)
	}
	return fmt.Errorf("publish %s to its %s: %w", m.what, m.role, published)
}

func (r *outbox) launchHolds(ctx context.Context, m heldMessage, launch supervise.ClaimView) error {
	holder, err := r.notices.RoleHolder(ctx, string(m.token))
	if err != nil {
		return fmt.Errorf("read the holder of its %s's role before %s goes out: %w", m.role, m.what, err)
	}
	if holder.Session != "" && !launch.HoldsSession(holder.Session) {
		return wait.Errorf("%s waits for session %s of its %s's launch %d to hold the role (%s): a publish now would be handed to that session",
			m.what, launch.Session, m.role, launch.Generation, holderNamed(holder))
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

func (r *outbox) mergingAt(ctx context.Context, key string, repoOf func(issueRepo string) string, number int, head string) (*record.PullRequest, string, error) {
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergingAt(ctx, r.records, tx, key, repoOf, number, head)
		return err
	}); err != nil {
		return nil, "", fmt.Errorf("read the merging phase of %s: %w", key, err)
	}
	if issue == nil {
		return nil, "the issue is not recorded", nil
	}
	return pr, left, nil
}
