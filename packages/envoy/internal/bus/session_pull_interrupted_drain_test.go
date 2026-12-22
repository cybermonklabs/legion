package bus

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A confirmed unsubscribe does not confirm that nats.go delivered the messages it
// already held. Closing that connection must not make an interrupted drain succeed.
// The row calls no Next, so the pull sends one request, at Pull, and the publishes reach the pull
// only on it, and its wait counts what nats.go holds for the inbox: that request draws deliveries
// alone while the row runs (pullsGetOnlyDeliveries, requirePullGetsOnlyDeliveries), since one that
// expired before the publishes would leave the server nothing to deliver them on, and a status held
// behind receive would count as a delivery.
func TestADrainWhoseConnectionClosesAfterItsFlushReportsUnreadMessages(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	holdDetachClock(t, consumers)
	pullsGetOnlyDeliveries(t, consumers)
	const session = "ses_close_during_drain"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	conn := consumers.client.Connection()
	flushed := make(chan SessionPullFlushEnd, 1)
	consumers.SetFlushObserver(func(end SessionPullFlushEnd) {
		if end == SessionPullFlushAnswered {
			conn.SetClosedHandler(nil)
			conn.Close()
		}
		flushed <- end
	})
	pull := pullSession(t, consumers, session)
	requirePullGetsOnlyDeliveries(t, pull)

	// Hold receive before any real message reaches pull.queue. The subscription's
	// pending count proves that nats.go still holds deliveries when the link closes.
	pull.mu.Lock()
	defer pull.mu.Unlock()
	for i := range 3 {
		publishStored(t, owner, agent, fmt.Sprint(i))
	}
	var pending int
	testwait.Until(t, "nats.go to hold at least two unread real messages", func() (string, bool) {
		var err error
		pending, _, err = pull.sub.Pending()
		return fmt.Sprintf("pending %d, error %v", pending, err), err == nil && pending >= 2
	})
	ended := make(chan error, 1)
	go func() { ended <- pull.Detach(testwait.Context(t)) }()
	err := testwait.Receive(t, "Detach after the confirmed flush closes its connection", ended)
	if end := testwait.Receive(t, "the flush outcome", flushed); end != SessionPullFlushAnswered {
		t.Fatalf("the flush ended %s, want the server's confirmation before the close", end)
	}
	if err == nil {
		t.Fatalf("Detach reported success after its connection closed with %d real messages still unread in nats.go", pending)
	}
}
