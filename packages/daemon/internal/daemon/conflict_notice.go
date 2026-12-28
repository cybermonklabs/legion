package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) conflictRoleMessage(ctx context.Context, row record.OutboxRow, payload record.RoleMessage) error {
	if r.supervisor == nil {
		return errors.New("conflict notice executor has no claim supervisor")
	}
	token := claim.Token(payload.Role)
	role, err := r.recipientRole(ctx, token)
	if err != nil {
		return err
	}
	notice := *payload.Conflict
	var issue *record.Issue
	var pr *record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, pr, err = workflow.ConflictNoticeAt(ctx, r.records, tx, row.Issue, notice, token)
		return err
	}); err != nil {
		return err
	}
	attributes := []any{"row", row.ID, "issue", row.Issue, "role", role, "head", notice.Head}
	if issue == nil {
		r.log.Info("outbox conflict notice finished undelivered: the workflow no longer owes it", attributes...)
		r.releaseReviewHold(row.Issue, token, row.ID)
		return nil
	}
	reviews, err := r.supervisor.deps.RoleCommits.ReviewsRecordedHead(ctx, row.Issue, role)
	if err != nil {
		return fmt.Errorf("the conflict notice for %s: read whether its %s reviews a recorded head: %w", row.Issue, role, err)
	}
	return r.deliverHeld(ctx, row, heldMessage{token: token, role: role,
		what: "the conflict notice for " + row.Issue, message: record.ConflictNotice(pr), attributes: attributes,
		claimEnded: "outbox conflict notice finished undelivered: the role's claim has failed or is over",
		delivered:  "outbox conflict notice delivered", reviews: reviews,
		end: func(ctx context.Context, delivered bool, told uint64) error {
			return store.TransactScoped(ctx, r.pool, "finish a conflict notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				if err := r.recordOwedNotice(ctx, tx, row); err != nil {
					return err
				}
				if err := r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken); err != nil {
					return err
				}
				var current uint64
				held, err := r.heldClaim(ctx, tx, token)
				if err != nil {
					return err
				}
				if held.State != supervise.StateFailed {
					current = held.Generation
				}
				return workflow.ConflictNoticeEnded(ctx, r.records, tx, row.Issue, notice, token, delivered, told, current, r.now().UTC())
			})
		},
	})
}

func (r *outbox) recipientRole(ctx context.Context, token claim.Token) (claim.Role, error) {
	held, err := r.heldClaim(ctx, nil, token)
	if err != nil {
		return "", err
	}
	if role := held.Role; role != "" {
		return role, nil
	}
	slot, _ := token.Slot()
	return claim.Role(slot), nil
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
	if r.supervisedClaim(m.token).Role == claim.RoleReviewer {
		message += reviewround.Contract("", r.commentReviews())
	}
	if m.mergeRules {
		message = supervise.MergingTask(message, row.Issue, r.commentReviews())
	}
	if err := r.launchHolds(ctx, m, launch); err != nil {
		return err
	}
	// The send key is the row's own (outbox.sendKey: record.SendKey starts from
	// record.OutboxPublishKey(row.ID, row.CreatedAt)), so a retry of this row is deduplicated.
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
