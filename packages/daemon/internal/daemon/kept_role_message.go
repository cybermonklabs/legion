package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	errKeptRoleMessageRoleNotComing = errors.New("the role's claim failed or was retired")
)

type pastItsHour struct{ after string }

func (e pastItsHour) Error() string { return "the hour after " + e.after + " has passed" }

func (pastItsHour) Is(target error) bool { return target == errKeptRoleMessagePastItsHour }

func (r *outbox) keptRoleMessageEnded(ctx context.Context, row record.OutboxRow, token claim.Token, wake claimWake, m keptRoleMessage) (*keptRoleMessageOutcome, time.Time, error) {
	start := row.CreatedAt
	state := wake.view.State
	if wake.machine == nil {
		stored, err := r.heldClaim(ctx, nil, token)
		if err != nil {
			return nil, time.Time{}, err
		}
		state = stored.State
	}
	if supervise.FailedOrRetired(state) {
		return &keptRoleMessageOutcome{what: m.what, cause: errKeptRoleMessageRoleNotComing,
			why: fmt.Sprintf("%s's claim is %s, so no session of it will hold the role again", m.who, state)}, time.Time{}, nil
	}
	if wake.machine != nil {
		coming, err := r.wakeComing(ctx, row.Issue, wake)
		if err != nil || coming {
			return nil, time.Time{}, err
		}
		if wake.view.LastReady.After(start) {
			start = wake.view.LastReady
		}
	}
	bound := start.Add(keptRoleMessageHoldBound)
	if !r.now().Before(bound) {
		return &keptRoleMessageOutcome{what: m.what, cause: pastItsHour{after: m.after},
			why: fmt.Sprintf("the hour after %s passed and no session of %s took %s", m.after, m.who, m.took)}, time.Time{}, nil
	}
	return nil, bound, nil
}

func (r *outbox) publishKeptToRole(ctx context.Context, row record.OutboxRow, token claim.Token, m keptRoleMessage) (*keptRoleMessageOutcome, error) {
	wake, err := r.claimWakeOf(ctx, token)
	if err != nil {
		return nil, err
	}
	ended, bound, err := r.keptRoleMessageEnded(ctx, row, token, wake, m)
	if err != nil || ended != nil {
		return ended, err
	}
	if err := r.deliveryWake(ctx, token, wake, m.subject, row.HeldByPause); err != nil {
		return nil, boundedRoleRetry{at: bound, err: err}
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
