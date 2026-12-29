package bus_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const deniedRequests = 8

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it calls t.Setenv (NATS_NKEY_SEED, in grantedClient).
func TestEveryDeniedRequestOfOneWindowNamesItsOwnSubject(t *testing.T) {
	const timeout = 3 * time.Second
	client, _ := grantedClient(t)
	window := client.WindowUntil(nil)

	type answered struct {
		subject string
		err     error
		elapsed time.Duration
	}
	answers := make(chan answered, deniedRequests)
	var wg sync.WaitGroup
	for index := range deniedRequests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			subject := fmt.Sprintf("%s-%d", deniedRole, index)
			started := time.Now()
			err := <-window.Request(subject, roleEnvelope(subject), bus.RequestOptions{MsgID: bus.ForwardMsgID(subject, subject), Timeout: timeout})
			answers <- answered{subject: subject, err: err, elapsed: time.Since(started)}
		}()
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
		if got.elapsed > timeout+2*time.Second {
			t.Errorf("the Request to %s was answered after %s, past its %s timeout", got.subject, got.elapsed, timeout)
		}
	}
}
