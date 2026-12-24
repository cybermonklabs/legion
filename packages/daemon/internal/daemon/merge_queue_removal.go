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
	"github.com/sjawhar/legion/daemon/internal/record"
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
		if raised, err := r.noticeRaised(ctx, row.ID); err != nil || !raised {
			if err == nil {
				r.log.Info("outbox merge-queue removal finished undelivered: the issue left merging at that head", append(attributes, "why", left)...)
			}
			return err
		}
	}
	repo := payload.RepoOf(issue.GitHubRepo)
	if pr != nil {
		repo = pr.Repo
	}
	return r.deliverHeld(ctx, row, heldMessage{issue: issue, token: token, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, repo), attributes: attributes,
		delivered: "outbox merge-queue removal delivered to the merger", stale: left,
		mergeRules: supervise.MergerRulesApply(claim.RoleMerger, issue.Phase)})
}

type heldMessage struct {
	issue               record.Issue
	token               claim.Token
	role                claim.Role
	what                string
	message             string
	attributes          []any
	delivered           string
	end                 func(context.Context, heldMessageResult) error
	creditUnnamedHolder bool
	sentLaunch          uint64
	mergeRules          bool
	reviews             bool
	stale               string
}

type heldMessageResult struct {
	delivered   bool
	told        uint64
	afterLaunch uint64
}

func (r *outbox) deliverHeld(ctx context.Context, row record.OutboxRow, m heldMessage) error {
	var prepared supervise.ClaimView
	if m.stale == "" {
		var err error
		prepared, err = r.heldClaim(ctx, nil, m.token)
		if err != nil {
			return err
		}
	}
	message, key := r.heldPublication(row, m, prepared.Claim)
	changed := m.stale == "" && row.FirstPublish != nil &&
		row.FirstPublish.DedupeKey != key && row.FirstPublish.Message != message
	var publishLaunch supervise.ClaimView
	var gateRead bool
	var gateErr error
	startHold := func(ctx context.Context) error {
		if !gateRead {
			gateErr = r.heldStartHold(ctx, m)
			gateRead = true
		}
		return gateErr
	}
	if changed {
		raised, err := r.noticeRaised(ctx, row.ID)
		if err != nil {
			return err
		}
		if !raised {
			if err := r.heldMessageHold(ctx, row, m, startHold); err != nil {
				return err
			}
			return r.replaceHeldPublication(ctx, row, m.token)
		}
	}
	return r.runRoleNotice(ctx, row, roleNotice{token: m.token, role: m.role, what: m.what, message: message, key: key, fields: m.attributes,
		hold: func(ctx context.Context) error {
			if err := r.heldMessageHold(ctx, row, m, startHold); err != nil {
				return err
			}
			if changed {
				return wait.Routine(wait.Errorf("%s will not republish its previous contract while the notice is still pending", m.what))
			}
			var err error
			publishLaunch, err = r.heldClaim(ctx, nil, m.token)
			if err != nil {
				return err
			}
			if publishLaunch.Generation != prepared.Generation ||
				publishLaunch.Role != prepared.Role || publishLaunch.ReviewLaunchHead != prepared.ReviewLaunchHead {
				return wait.Routine(wait.Errorf("%s waits for the current launch's contract to be read again", m.what))
			}
			return nil
		},
		startHold: startHold,
		acceptedLaunch: func(delivery notify.Delivery) (uint64, string) {
			holder := delivery.Holder
			if holder == "" && m.creditUnnamedHolder {
				holder = publishLaunch.Session
			}
			if holder != "" && publishLaunch.HoldsSession(holder) {
				return publishLaunch.Generation, holder
			}
			return 0, ""
		},
		ended: func(ctx context.Context, how string, told uint64) error {
			if how != noticeReached {
				r.releaseReviewHold(row.Issue, m.token, row.ID)
				var afterLaunch uint64
				if how == noticeToIssue || how == noticeIssueUnavailable {
					afterLaunch = told
					if afterLaunch == 0 {
						afterLaunch = prepared.Generation
					}
				}
				return r.endUndelivered(ctx, row, m.end, afterLaunch)
			}
			r.log.Info(m.delivered, m.attributes...)
			if m.end == nil {
				return nil
			}
			return m.end(ctx, heldMessageResult{delivered: true, told: told})
		},
	})
}

func (r *outbox) heldMessageHold(ctx context.Context, row record.OutboxRow, m heldMessage, startHold func(context.Context) error) error {
	if m.stale != "" {
		return wait.Routine(wait.Errorf("%s is no longer owed (%s): it is not published", m.what, m.stale))
	}
	held, err := r.heldClaim(ctx, nil, m.token)
	if err != nil {
		return err
	}
	if r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
		if reviewWait := r.supervisor.deps.DeliveryWaits(held.Claim, m.reviews, outboxHoldSource(row.ID)); reviewWait != nil {
			return reviewWait
		}
	}
	if held.Released() {
		if err := startHold(ctx); err != nil {
			return err
		}
		return wait.Routine(wait.Errorf("%s waits for its released %s to register", m.what, m.role))
	}
	if supervise.FailedOrRetired(held.State) {
		if err := startHold(ctx); err != nil {
			return err
		}
		return wait.Errorf("%s waits for a new %s launch to register: the previous launch is %s", m.what, m.role, held.State)
	}
	if held.Generation == 0 {
		return wait.Errorf("%s waits for its %s's claim's first launch to register its session: no launch of that claim holds the role yet",
			m.what, m.role)
	}
	if supervise.Unregistered(held.State) {
		return wait.Errorf("%s waits for its %s's launch %d, which is %s, to register its session: a publish now would reach an earlier launch's session or none",
			m.what, m.role, held.Generation, held.State)
	}
	if held.Generation < m.sentLaunch {
		return wait.Errorf("%s was sent at launch %d of its %s, and launch %d holds the role: it is not published to an earlier launch, and is written on its issue at the core's bound",
			m.what, m.sentLaunch, m.role, held.Generation)
	}
	if held.Generation > 1 && held.Session != "" {
		holder, _, err := r.notices.RoleHolder(ctx, string(m.token))
		if err != nil {
			return fmt.Errorf("read the holder of %s before publishing %s: %w", m.token, m.what, err)
		}
		if holder != "" && !held.HoldsSession(holder) {
			return wait.Errorf("%s waits for the session of launch %d to hold %s; Envoy still names %s",
				m.what, held.Generation, m.token, holder)
		}
	}
	if m.reviews {
		return r.reviewerAtRecordedHead(ctx, m)
	}
	return nil
}

func (r *outbox) heldStartHold(ctx context.Context, m heldMessage) error {
	if m.stale != "" {
		return wait.Routine(wait.Errorf("%s is no longer owed (%s): its released %s is not woken for it", m.what, m.stale, m.role))
	}
	if m.role == claim.RoleMerger {
		return r.mergerWaitsForTheDesignGate(ctx, m.issue, m.role)
	}
	closed, err := r.designGateClosed(ctx, m.issue)
	if err != nil {
		return err
	}
	if closed {
		return wait.Errorf("%s waits for the design gate of %s to open before it wakes the released %s", m.what, m.issue.Tree, m.role)
	}
	return nil
}

func (r *outbox) heldPublication(row record.OutboxRow, m heldMessage, held supervise.Claim) (message, key string) {
	key = record.OutboxPublishKey(row.ID, row.CreatedAt)
	message = m.message
	if m.stale != "" {
		return message, key
	}
	if held.Role == claim.RoleReviewer {
		message += held.ReviewContract(r.commentReviews())
	}
	if m.mergeRules {
		message = supervise.MergingTask(message, m.issue.Key, r.commentReviews())
	}
	if message != m.message {
		key = heldKey(key, message)
	}
	return message, key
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

func (r *outbox) endUndelivered(ctx context.Context, row record.OutboxRow, end func(context.Context, heldMessageResult) error, afterLaunch uint64) error {
	if r.beforeUndeliveredEnd != nil {
		r.beforeUndeliveredEnd(row)
	}
	if end == nil {
		return nil
	}
	return end(ctx, heldMessageResult{afterLaunch: afterLaunch})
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
