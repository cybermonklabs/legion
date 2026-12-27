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
	noun    string
	subject string
	who     string
	after   string
	took    string
	role    claim.Role
	message string
	kept    string
	fields  []any
}

type keptRoleMessageOutcome struct {
	what    string
	why     string
	cause   error
	refusal *roleRefusal
}

type keptRoleMessageUndelivered struct {
	what  string
	why   string
	cause error
}

func (e *keptRoleMessageUndelivered) Error() string {
	return e.what + " is not delivered, because " + e.why + ": " + e.cause.Error()
}

func (e *keptRoleMessageUndelivered) Unwrap() error { return e.cause }

var (
	errKeptRoleMessagePastItsHour   = errors.New("the message's hour has passed")
	errKeptRoleMessageRoleNotComing = errors.New("the role's claim failed to start or is over")
)

type pastItsHour struct{ after string }

func (e pastItsHour) Error() string { return "the hour after " + e.after + " has passed" }

func (pastItsHour) Is(target error) bool { return target == errKeptRoleMessagePastItsHour }

func (r *outbox) keptRoleMessageEnded(ctx context.Context, row record.OutboxRow, token claim.Token, launch claimLaunch, m keptRoleMessage) (*keptRoleMessageOutcome, time.Time, error) {
	start := row.CreatedAt
	view := launch.view
	if launch.machine == nil {
		stored, err := r.heldClaim(ctx, nil, token)
		if err != nil {
			return nil, time.Time{}, err
		}
		view = stored
	}
	gone, err := r.claimNotComing(ctx, view)
	if err != nil {
		return nil, time.Time{}, err
	}
	if gone != "" {
		return &keptRoleMessageOutcome{what: m.what, cause: errKeptRoleMessageRoleNotComing,
			why: fmt.Sprintf("%s's claim %s, so no session of it will hold the role again", m.who, gone)}, time.Time{}, nil
	}
	if launch.machine != nil {
		if launch.parked || launch.bootStart {
			return nil, time.Time{}, nil
		}
		if launch.view.LastReady.After(start) {
			start = launch.view.LastReady
		}
	}
	bound := start.Add(keptRoleMessageHoldBound)
	if !r.now().Before(bound) {
		return &keptRoleMessageOutcome{what: m.what, cause: pastItsHour{after: m.after},
			why: fmt.Sprintf("the hour after %s passed and no session of %s took %s", m.after, m.who, m.took)}, time.Time{}, nil
	}
	return nil, bound, nil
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

func (r *outbox) publishKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageOutcome, error) {
	launch, err := r.deliveryLaunchOf(ctx, token)
	if err != nil {
		return nil, err
	}
	ended, bound, err := r.keptRoleMessageEnded(ctx, row, token, launch, m)
	if err != nil || ended != nil {
		return ended, err
	}
	if launch.parked {
		return nil, r.parkedWait(launch.turn, fmt.Sprintf("%s waits for its %s's launch, which the wake pacing holds until %s",
			m.subject, m.role, launch.turn.UTC().Format(time.RFC3339)))
	}
	if launch.bootStart {
		return nil, bootStartWait(m.subject, launch.view, launch.bootUntil)
	}
	keeps, err := r.publishKept(ctx, row, notify.RoleTopicPrefix+string(token), m.message, m.message, record.OutboxPublishKey(row.ID, row.CreatedAt), m.role)
	refusal := classifyRoleRefusal(err)
	switch {
	case err == nil:
		if keeps {
			r.log.Info(m.kept, m.fields...)
		}
		return nil, nil
	case errors.Is(err, notify.ErrNoHolder), errors.Is(err, notify.ErrHolderUnresponsive):
		return nil, boundedRoleRetry{at: bound, err: wait.Errorf("%s waits for a session to hold its %s's role: %w", m.subject, m.role, err)}
	case refusal != nil:
		return &keptRoleMessageOutcome{what: m.what, cause: r.roleRefusalEndOf(refusal, m.noun, m.fields...), refusal: refusal}, nil
	}
	return nil, boundedRoleRetry{at: bound, err: fmt.Errorf("publish %s to its %s: %w", m.subject, m.role, err)}
}
