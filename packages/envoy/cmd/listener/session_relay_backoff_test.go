package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run that served the session for at least relayRetryMax since its restart took the lock puts
// the retry backoff back to relayRetryFirst. Three failed creates raise the wait to 1, 2 and 4 s
// on the relay's fake clock, leaving an 8 s wait after the fourth restart succeeds. The session
// then receives its held frame, the clock advances past relayRetryMax, and deleting the consumer
// ends the pull. Its next retry waits relayRetryFirst, not 8 s.
func TestARelayBackoffAfterAHealthyRunStartsAgainFromTheFirst(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_relay_backoff_reset_")
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed create", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitCreateFailure(t, failed)
		}
	}
	// The fourth restart creates the consumer at the floor it read, and the relay serves the
	// session: the message it was holding comes again, and the session writes it this time.
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	// A healthy run longer than relayRetryMax, then the pull's end.
	fake.Advance(relayRetryMax + time.Second)
	name, _ := bus.SessionConsumerName(sessionID)
	if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("delete the consumer of %s under its pull: %v", sessionID, err)
	}
	now := fake.Now()
	first, doubled := now.Add(relayRetryFirst), now.Add(8*relayRetryFirst)
	testwait.Until(t, "the relay to arm its retry backoff after the pull's end", func() (string, bool) {
		armed := fake.Armed()
		if slices.ContainsFunc(armed, doubled.Equal) {
			t.Fatalf("after a healthy run of %s, the relay's retry backoff is %s, want %s: the backoff its failed creates doubled was never put back",
				relayRetryMax+time.Second, doubled.Sub(now), relayRetryFirst)
		}
		return fmt.Sprintf("armed %v", armed), slices.ContainsFunc(armed, first.Equal)
	})
}
