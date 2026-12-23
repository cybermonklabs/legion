package bus_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deniedRequests is how many Requests the test below has in flight on one window at once, each to
// a denied subject of its own. The outbox forwards one role route per event and sends a whole
// batch through one window, so a grant that withholds several holders' subjects has this shape.
const deniedRequests = 8

// Every Request of one window the server denied is answered ErrPublishDenied naming the subject it
// sent.
//
// The flush cannot name them all: nats.go keeps one last error per connection, so a violation of
// another subject recorded between a request's publish and its flush's read leaves that flush
// unable to confirm the publish (confirmPublished), and every request but the one the connection
// kept the violation of ended as a send nobody acknowledged, carrying another subject's violation
// - which its caller reports as a bus that did not answer rather than a grant that refused it.
// The request reads the violation the connection recorded under its own subject instead
// (deniedPublish), on the goroutine that waits for its answer: when the flush comes back unable
// to confirm the publish, and once more before the timeout is answered, since the connection
// records the violation on nats.go's error callback, which often runs after the flush returns.
// So a denial found at the first read answers at once, and one found at the second answers with
// the request's timeout, each naming the subject it sent.
//
// The row fires each Request's timeout itself (WithRequestExpiry): only once the Request's flush
// has come back unable to name the denial and the connection has recorded the Request's own
// violation (AwaitRefusalRecorded), so the timeout's read of the record finds it there, as the
// refusal's signal that wakes the Request beside it does (refusalSignal), whichever the Request
// takes first. Each Request's own timeout is the test's give-up, so nothing but its denial answers
// it before the row gives up. A Request is sent under the row's lock, held until its wait has taken
// its expiry, so that expiry knows the Request's subject; the Requests still wait for their answers
// all at once.
//
//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestEveryDeniedRequestOfOneWindowNamesItsOwnSubject(t *testing.T) {
	type sending struct {
		subject  string
		expiring chan struct{}
	}
	ctx := testwait.Context(t)
	var (
		sendMu sync.Mutex
		sent   sending
		client *bus.Client
	)
	client, _ = grantedClient(t, bus.WithRequestExpiry(func(time.Time) (<-chan time.Time, func()) {
		request := sent
		if request.expiring == nil {
			return nil, nil
		}
		request.expiring <- struct{}{}
		expired := make(chan time.Time, 1)
		return expired, func() {
			if client.AwaitRefusalRecorded(ctx, request.subject) {
				expired <- time.Now()
			}
		}
	}))
	window := client.WindowUntil(nil)

	type answered struct {
		subject string
		err     error
	}
	answers := make(chan answered, deniedRequests)
	var wg sync.WaitGroup
	for index := range deniedRequests {
		wg.Go(func() {
			subject := fmt.Sprintf("%s-%d", deniedRole, index)
			sendMu.Lock()
			sent = sending{subject: subject, expiring: make(chan struct{}, 1)}
			expiring := sent.expiring
			outcome := window.Request(subject, roleEnvelope(subject), bus.RequestOptions{MsgID: bus.ForwardMsgID(subject, subject), Timeout: testwait.UntilGiveUp(t)})
			var err error
			ended := false
			select {
			case <-expiring:
			case err = <-outcome:
				ended = true
			}
			sendMu.Unlock()
			if !ended {
				err = <-outcome
			}
			answers <- answered{subject: subject, err: err}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	testwait.Until(t, fmt.Sprintf("all %d denied Requests to be answered (the last read is how many were)", deniedRequests), func() (int, bool) {
		select {
		case <-done:
			return len(answers), true
		default:
			return len(answers), false
		}
	})
	close(answers)

	for got := range answers {
		if !errors.Is(got.err, bus.ErrPublishDenied) || !errors.Is(got.err, natsgo.ErrPermissionViolation) {
			t.Errorf("the Request to %s answered %v, want ErrPublishDenied wrapping the permissions violation", got.subject, got.err)
			continue
		}
		if errors.Is(got.err, bus.ErrNotAcknowledged) {
			t.Errorf("the Request to %s answered %v, which reads as a send nobody acknowledged", got.subject, got.err)
		}
		if !strings.Contains(got.err.Error(), fmt.Sprintf("Publish to %q", got.subject)) {
			t.Errorf("the Request to %s answered %v, which carries another subject's violation", got.subject, got.err)
		}
	}
}
