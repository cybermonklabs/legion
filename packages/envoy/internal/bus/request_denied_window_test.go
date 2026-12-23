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

const deniedRequests = 8

// If this test fails because it is brittle, delete it.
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
