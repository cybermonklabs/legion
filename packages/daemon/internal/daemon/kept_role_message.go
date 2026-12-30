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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const keptRoleMessageHoldBound = time.Hour

type keptRoleMessage struct {
	what    string
	subject string
	who     string
	after   string
	took    string
	role    claim.Role
	message string
	kept    string
	fields  []any
}

type keptRoleMessageUndelivered struct {
	what    string
	why     string
	cause   error
	refusal error
}

func (e *keptRoleMessageUndelivered) Error() string {
	return e.what + " is not delivered, because " + e.why + ": " + e.cause.Error()
}

func (r *outbox) logUndelivered(message string, ended *keptRoleMessageUndelivered, fields []any) {
	line, why := "no live session holds the role", ended.why
	if ended.refusal != nil {
		line, why = "its last send was refused", why+"; the refusal: "+ended.refusal.Error()
	}
	r.log.Info(message+" finished undelivered: "+line, append(fields, "why", why)...)
}

func (e *keptRoleMessageUndelivered) Unwrap() error { return e.cause }

var (
	errKeptRoleMessagePastItsHour   = errors.New("the message's hour has passed")
	errKeptRoleMessageRoleNotComing = errors.New("the role's claim failed to start or is over")
)

type pastItsHour struct{ after string }

func (e pastItsHour) Error() string { return "the hour after " + e.after + " has passed" }

func (pastItsHour) Is(target error) bool { return target == errKeptRoleMessagePastItsHour }

func (r *outbox) keptRoleMessageEnded(ctx context.Context, token claim.Token, launch claimLaunch, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	view := launch.view
	if launch.machine == nil {
		stored, err := r.heldClaim(ctx, nil, token)
		if err != nil {
			return nil, err
		}
		view = stored
	}
	gone, err := r.claimNotComing(ctx, view)
	if err != nil {
		return nil, err
	}
	if gone != "" {
		return &keptRoleMessageUndelivered{what: m.what, cause: errKeptRoleMessageRoleNotComing,
			why: fmt.Sprintf("%s's claim %s, so no session of it will hold the role again", m.who, gone)}, nil
	}
	return nil, nil
}

func (r *outbox) keptRoleMessagePastItsHour(row record.OutboxRow, launch claimLaunch, m keptRoleMessage) *keptRoleMessageUndelivered {
	start := row.CreatedAt
	if launch.machine != nil && launch.view.LastReady.After(start) {
		start = launch.view.LastReady
	}
	if r.now().Sub(start) < keptRoleMessageHoldBound {
		return nil
	}
	return &keptRoleMessageUndelivered{what: m.what, cause: pastItsHour{after: m.after},
		why: fmt.Sprintf("the hour after %s passed and no session of %s took %s", m.after, m.who, m.took)}
}

func refusesMessage(err error) bool {
	if fault := (*notify.SetupError)(nil); errors.As(err, &fault) {
		return false
	}
	var notDelivered notify.ErrNotDelivered
	return errors.Is(err, notify.ErrPublishRefused) || errors.Is(err, notify.ErrNoHolder) ||
		errors.As(err, &notDelivered) && notDelivered.Reason == notify.ReasonReceiptTimeout
}

func (r *outbox) claimNotComing(ctx context.Context, view supervise.ClaimView) (string, error) {
	switch view.State {
	case supervise.StateFailed:
		return "failed to start", nil
	case supervise.StateQueued:
		over, err := r.overClaimsOf(ctx, view.Issue)
		if err != nil {
			return "", fmt.Errorf("read whether claim %s is over: %w", view.Token, err)
		}
		if over[view.Token] {
			return "is over", nil
		}
	}
	return "", nil
}

func (r *outbox) overClaimsOf(ctx context.Context, issue string) (map[claim.Token]bool, error) {
	var claims []record.IssueClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		claims, err = r.records.IssueClaims(ctx, tx, r.project, issue)
		return err
	}); err != nil {
		return nil, err
	}
	over := make(map[claim.Token]bool)
	for _, c := range claims {
		if c.Over {
			over[c.Token] = true
		}
	}
	return over, nil
}

func (r *outbox) publishKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageUndelivered, error) {
	launch, err := r.deliveryLaunchOf(ctx, token)
	if err != nil {
		return nil, err
	}
	if ended, err := r.keptRoleMessageEnded(ctx, token, launch, m); err != nil || ended != nil {
		return ended, err
	}
	if launch.parked {
		return nil, r.parkedWait(launch.turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			m.subject, m.role, launch.turn.UTC().Format(time.RFC3339)))
	}
	if launch.bootStart {
		return nil, bootStartWait(m.subject, launch.view, launch.bootUntil)
	}
	taken, err := r.publishKept(ctx, row, notify.RoleTopicPrefix+string(token), m.message, m.message, m.role)
	if refusesMessage(err) {
		if ended := r.keptRoleMessagePastItsHour(row, launch, m); ended != nil {
			if !errors.Is(err, notify.ErrNoHolder) && !errors.Is(err, notify.ErrHolderUnresponsive) {
				ended.refusal = err
			}
			return ended, nil
		}
	}
	switch _, over := unreadEnd(taken, err); {
	case over || err == nil:
		if taken.Kept {
			r.log.Info(m.kept, m.fields...)
		}
		return nil, nil
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return nil, wait.Errorf("%s waits for a session to hold its %s's role: %w", m.subject, m.role, err)
	}
	return nil, fmt.Errorf("publish %s to its %s: %w", m.subject, m.role, err)
}
