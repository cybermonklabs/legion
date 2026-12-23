package bus

import (
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/natscred"
)

const (
	credentialRetryFirst = time.Second
	credentialRetryCap   = 10 * time.Second
)

// connect (authorizationRefusal), or a request that the credential's grant does not cover
// (ErrPublishDenied, the server's permissions violation, recordPublishDenial). A start waits out
// the second kind at its start check alone: an owning client's ensure of the stream that the grant
// refuses got in past the connect, so the start ends at it at once and its caller tries again by
// its own rule (startRefusal, cmd/listener's connectListener).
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

func waitOutCredentialRefusals(bound time.Duration, refused func(err error, next time.Duration), clock startClock, try func() (*Client, error)) (*Client, error) {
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
			<-clock.After(connectRetryWait)
			if others == connectTries {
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
		<-clock.After(next)
		if late := clock.Now().Sub(end); late > 0 && (!atBound || late > startTryLateness) {
			return nil, credentialWaitEnded(bound, err)
		}
	}
}

func credentialWaitEnded(bound time.Duration, refusal error) error {
	return fmt.Errorf("bus: the NATS server still refused the credential when the start's %s wait ran out: %w", bound, refusal)
}

// than by a refusal, or of a try that ended the start at once (endsStart), naming refusal, the last
// refusal of the credential before it, when there was one. It wraps both, err first: errors.Is
// still finds the refusal (AuthorizationRefused), and a judge of the start's last try reads the
// chain of err alone (FinalTryChain, which follows only the first error of an error that wraps
// several), so cmd/listener's later connects try err again by the start rule rather than end on
// the refusal, and its main connect does not try again as a grant's refusal an error that a
// setting alone decides.
func withLastRefusal(err, refusal error) error {
	if refusal == nil {
		return err
	}
	return lastRefusalError{err: err, refusal: refusal}
}

// lastRefusalError is the error withLastRefusal makes: err, the error the start's last try ended
// with, and refusal, the last refusal of the credential before it, which the words after err name.
type lastRefusalError struct{ err, refusal error }

func (e lastRefusalError) Error() string {
	return e.err.Error() + " (last refusal of the credential: " + e.refusal.Error() + ")"
}

func (e lastRefusalError) Unwrap() []error { return []error{e.err, e.refusal} }

// LastTryError is err, the error a connect ended with, without the earlier refusal it names beside
// the error its last try failed with (withLastRefusal): that error alone, found along the
// connect's last try's chain (FinalTryChain). A start that waited out a refusal and then failed by
// another error is judged by that error, which says what the listener does next (cmd/listener's
// startStep.classify), and the refusal stays in the error the listener logs, for the operator who
// reads why the start waited. An error that names no earlier refusal is returned as it is.
func LastTryError(err error) error {
	for link := range FinalTryChain(err) {
		if named, ok := link.(lastRefusalError); ok {
			return named.err
		}
	}
	return err
}

// CredentialName names the configured credential without exposing its seed or token.
var CredentialName = natscred.CredentialName
