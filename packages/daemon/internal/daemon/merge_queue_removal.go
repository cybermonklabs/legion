package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) mergeQueueRead(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRead) error {
	if r.readPullRequest == nil || r.applyMergeability == nil || r.mergeStateWait == nil {
		return errors.New("merge-queue read executor has no read of a pull request from GitHub")
	}
	_, pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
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
	github, pull, failed := r.readPullRequest(bounded, *pr)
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
		applied, err := r.applyMergeability(ctx, github, *pr, pull, readAt, fmt.Sprintf("merge-queue-mergeability:%s:%d:%d", row.Issue, row.ID, attempt))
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
	issue, pr, left, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "pullRequest", payload.Number, "head", payload.Head, "unread", payload.Unread}
	if left != "" {
		r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
		return nil
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: issue, phase: issue.Phase, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, pr.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed or retired",
		delivered:  "outbox merge-queue removal delivered to the merger", mergeRules: supervise.MergerRulesApply(claim.RoleMerger, issue.Phase)})
}

type heldMessage struct {
	issue               record.Issue
	phase               phase.Phase
	token               claim.Token
	role                claim.Role
	what                string
	message             string
	attributes          []any
	claimEnded          string
	delivered           string
	end                 func(ctx context.Context, delivered bool, told uint64) error
	creditUnnamedHolder bool
	sentLaunch          uint64
	toldAlready         string
	mergeRules          bool
	reviews             bool
}

func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	held, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	if supervise.FailedOrRetired(held.State) {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return err
		}
		r.log.Info(m.claimEnded, append(m.attributes, "state", held.State)...)
		r.releaseReviewHold(row.Issue, m.token, row.ID)
		return nil
	}
	var reviewWait error
	if r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
		reviewWait = r.supervisor.deps.DeliveryWaits(held.Claim, m.reviews, outboxHoldSource(row.ID))
		if reviewWait != nil && !held.Released() {
			return reviewWait
		}
	}
	if held.Released() {
		if m.role == claim.RoleMerger {
			if err := r.mergerWaitsForTheDesignGate(ctx, m.issue, m.role); err != nil {
				return err
			}
		} else if closed, err := r.designGateClosed(ctx, m.issue); err != nil {
			return err
		} else if closed {
			return wait.Errorf("%s waits for the design gate of %s to open before it wakes the released %s", m.what, m.issue.Tree, m.role)
		}
	}
	if err := r.wakeForDelivery(ctx, m.token, m.what, row.HeldByPause); err != nil {
		if reviewWait != nil && errors.Is(err, runtime.ErrAwaitingPodRound) {
			return reviewWait
		}
		return err
	}
	if reviewWait != nil {
		return reviewWait
	}
	launch, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	if launch.Generation == 0 {
		return wait.Errorf("%s waits for its %s's claim's first launch to register its session: no launch of that claim holds the role yet",
			m.what, m.role)
	}
	if supervise.Unregistered(launch.State) {
		return wait.Errorf("%s waits for its %s's launch %d, which is %s, to register its session: a publish now would reach an earlier launch's session or none",
			m.what, m.role, launch.Generation, launch.State)
	}
	if launch.Generation < m.sentLaunch {
		if err := r.endUndelivered(ctx, row, m.end); err != nil {
			return err
		}
		r.log.Info(m.toldAlready, append(m.attributes, "launch", launch.Generation, "sentLaunch", m.sentLaunch)...)
		return nil
	}
	message := m.message
	if m.reviews {
		if err := r.reviewerAtRecordedHead(ctx, m); err != nil {
			return err
		}
	}
	if contracted := r.supervisedClaim(m.token); contracted.Role == claim.RoleReviewer {
		message += contracted.ReviewContract(r.commentReviews())
	}
	if m.mergeRules {
		message = supervise.MergingTask(message, m.issue.Key, r.commentReviews())
	}
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	if message != m.message {
		key = heldKey(key, message)
	}
	if first := row.FirstPublish; first != nil && first.DedupeKey != key {
		return r.replaceHeldPublication(ctx, row, m.token)
	}
	holder, published := r.publishTo(ctx, row, notify.RoleTopicPrefix+string(m.token), message, message, key, m.role)
	switch {
	case published == nil && holder != "" && launch.Session != "" && !launch.HoldsSession(holder):
		return wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
			m.what, holder, launch.Session, m.role, launch.Generation)
	case published == nil:
		r.log.Info(m.delivered, m.attributes...)
		if m.end != nil {
			var told uint64
			if (holder == "" && m.creditUnnamedHolder) || (holder != "" && launch.HoldsSession(holder)) {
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

var errHeldPublicationReplaced = errors.New("the held message's changed contract was queued as a new publication")

func (r *outbox) replaceHeldPublication(ctx context.Context, row record.OutboxRow, token claim.Token) error {
	var successor int64
	if err := store.TransactScoped(ctx, r.pool, "replace a held message publication", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.recordOwedNotice(ctx, tx, row); err != nil {
			return err
		}
		if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
			return err
		}
		var err error
		successor, err = r.records.EnqueueID(ctx, tx, record.OutboxRow{
			Kind: row.Kind, Issue: row.Issue, Payload: row.Payload, NextAt: r.nowFor(row.Kind),
		})
		return err
	}); err != nil {
		return fmt.Errorf("replace held publication of outbox row %d: %w", row.ID, err)
	}
	r.releaseReviewHold(row.Issue, token, row.ID)
	r.log.Info("outbox held publication replaced without sending the old text again", "row", row.ID, "successor", successor, "issue", row.Issue)
	return errHeldPublicationReplaced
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

func heldKey(key, message string) string {
	sum := sha256.Sum256([]byte(message))
	return key + ":" + hex.EncodeToString(sum[:6])
}

func (r *outbox) endUndelivered(ctx context.Context, row record.OutboxRow, end func(context.Context, bool, uint64) error) error {
	if r.beforeUndeliveredEnd != nil {
		r.beforeUndeliveredEnd(row)
	}
	if end == nil {
		return nil
	}
	return end(ctx, false, 0)
}

func (r *outbox) mergingAt(ctx context.Context, key string, repoOf func(issueRepo string) string, number int, head string) (record.Issue, *record.PullRequest, string, error) {
	var issue *record.Issue
	var pr *record.PullRequest
	var left string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, left, err = workflow.MergingAt(ctx, r.records, tx, key, repoOf, number, head)
		return err
	}); err != nil {
		return record.Issue{}, nil, "", fmt.Errorf("read the merging phase of %s: %w", key, err)
	}
	if issue == nil {
		return record.Issue{}, nil, "the issue is not recorded", nil
	}
	return *issue, pr, left, nil
}
