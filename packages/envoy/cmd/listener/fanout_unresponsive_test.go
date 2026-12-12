package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

// envoy_fanout_unresponsive_skipped_total counts what its name and its help say: one for each
// topic delivery the fan-out did not make because the session that follows the topic is past the
// live window, so a message to two such sessions counts two. A session the same fan-out reaches
// while it is live counts nothing, and neither does any session before it stopped answering.
//
// The sessions past the live window hold the record an earlier build left, with no consumer of
// their own (registerFanoutTarget), which is what brings the durable's message to the fan-out at
// all: a session whose consumer holds the message is acknowledged before the fan-out reads it
// (durableNeedsDelivery).
func TestFanoutSkipsOfAnUnresponsiveSessionAreCounted(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const topic = "notifications.team.fanout-unresponsive"
	stalled := []string{"ses_stalled_first", "ses_stalled_second"}
	for _, sessionID := range stalled {
		harness.registerFanoutTarget(t, sessionID, topic, nil)
	}
	met := metrics.New()
	cfg := harness.config
	cfg.fanoutUnresponsiveSkips = met.NewCounter("envoy_fanout_unresponsive_skipped_total", "Topic deliveries to a session past the live window that were not made: a push not sent, or an ad-hoc topic send's receipt not waited for; the message is stored for the session either way")
	handler := durableTestHandler(t, wireTestRoleForwarder(t, cfg))
	skipped := func() string {
		t.Helper()
		scrape := httptest.NewRecorder()
		met.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.SplitSeq(scrape.Body.String(), "\n") {
			if value, ok := strings.CutPrefix(line, "envoy_fanout_unresponsive_skipped_total "); ok {
				return value
			}
		}
		return "0"
	}
	fanOut := func(dedupeKey string) {
		t.Helper()
		handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, listenerTestEnvelope(topic, dedupeKey))})
	}

	// Both sessions are live: the fan-out tries each, and skips none.
	fanOut("fanout-while-live")
	if got := skipped(); got != "0" {
		t.Fatalf("envoy_fanout_unresponsive_skipped_total = %s after a fan-out to live sessions, want 0", got)
	}

	harness.sessionClock.Advance(session.LiveWindow + time.Minute)
	for _, sessionID := range stalled {
		if _, state := harness.sessions.Lookup(sessionID); state != session.Unresponsive {
			t.Fatalf("%s reads %s after the live window, want %s", sessionID, state, session.Unresponsive)
		}
	}
	// A session that registers now is live, and its own consumer holds the message: the fan-out
	// counts it skipped as relayed, never as unresponsive.
	harness.registerConsumerTarget(t, "ses_live", topic, nil)

	for message := 1; message <= 2; message++ {
		fanOut(fmt.Sprintf("fanout-past-the-live-window-%d", message))
		if got, want := skipped(), fmt.Sprint(len(stalled)*message); got != want {
			t.Fatalf("envoy_fanout_unresponsive_skipped_total = %s after %d messages to %d sessions past the live window and one live session, want %s",
				got, message, len(stalled), want)
		}
	}
}
