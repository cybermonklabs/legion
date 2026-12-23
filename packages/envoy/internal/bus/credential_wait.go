package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/natscred"
)

const (
	credentialRetryFirst = time.Second
	credentialRetryCap   = 10 * time.Second
)

func credentialRefusal(err error) bool {
	return authorizationRefusal(err) || errors.Is(err, ErrPublishDenied)
}

type endsStart struct{ err error }

func (e endsStart) Error() string { return e.err.Error() }
func (e endsStart) Unwrap() error { return e.err }

type startClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

const startTryLateness = time.Second

func waitOutCredentialRefusals(ctx context.Context, tries int, bound time.Duration, refused func(err error, next time.Duration), clock startClock, try func() (*Client, error)) (*Client, error) {
	end := clock.Now().Add(bound)
	retry := credentialRetryFirst
	var lastRefusal error
	others := 0
	for {
		client, err := try()
		if err == nil {
			return client, nil
		}
		var final endsStart
		if errors.As(err, &final) {
			return nil, withLastRefusal(final.err, lastRefusal)
		}
		if !credentialRefusal(err) {
			others++
			if !waitedOut(ctx, clock.After(connectRetryWait)) {
				return nil, withLastRefusal(ctx.Err(), lastRefusal)
			}
			if others == tries {
				return nil, withLastRefusal(err, lastRefusal)
			}
			continue
		}
		lastRefusal, others = err, 0
		next := retry
		retry = min(retry*2, credentialRetryCap)
		left := end.Sub(clock.Now())
		if left <= 0 {
			if refused != nil {
				refused(err, 0)
			}
			return nil, credentialWaitEnded(bound, err)
		}
		atBound := next >= left
		next = min(next, left)
		if refused != nil {
			refused(err, next)
		}
		if !waitedOut(ctx, clock.After(next)) {
			return nil, withLastRefusal(ctx.Err(), lastRefusal)
		}
		if late := clock.Now().Sub(end); late > 0 && (!atBound || late > startTryLateness) {
			return nil, credentialWaitEnded(bound, err)
		}
	}
}

func waitedOut(ctx context.Context, wait <-chan time.Time) bool {
	select {
	case <-wait:
		return true
	case <-ctx.Done():
		return false
	}
}

func credentialWaitEnded(bound time.Duration, refusal error) error {
	return fmt.Errorf("bus: the NATS server still refused the credential when the start's %s wait ran out: %w", bound, refusal)
}

func withLastRefusal(err, refusal error) error {
	if refusal == nil {
		return err
	}
	return fmt.Errorf("%w (last refusal of the credential: %w)", err, refusal)
}

// CredentialName names the configured credential without exposing its seed or token.
var CredentialName = natscred.CredentialName
