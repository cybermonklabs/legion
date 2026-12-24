package catchup

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestThePeerSignalTakesTheLargestLeaderReportedInactivityAndExpires(t *testing.T) {
	var signals operationsSignals
	at := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	if got := signals.peerSamples(at); len(got) != 0 {
		t.Fatalf("before a leader read the peer signal = %+v, want no sample", got)
	}
	signals.observeStream(bus.Stream, bus.StreamStatus{Peers: []bus.PeerActivity{
		{Name: "n2", Active: 61 * time.Second},
		{Name: "n3", Active: 125 * time.Millisecond},
	}}, at)
	if got := signals.peerSamples(at.Add(60 * time.Second)); len(got) != 1 || got[0].FloatValue != 61 {
		t.Fatalf("the last fresh peer signal = %+v, want 61 seconds", got)
	}
	if got := signals.peerSamples(at.Add(60*time.Second + time.Nanosecond)); len(got) != 0 {
		t.Fatalf("a peer sample older than 60 seconds is still served: %+v", got)
	}
	signals.observeStream(bus.Stream, bus.StreamStatus{}, at.Add(time.Minute))
	if got := signals.peerSamples(at.Add(time.Minute)); len(got) != 1 || got[0].FloatValue != 0 {
		t.Fatalf("a leader read without peers = %+v, want zero inactivity", got)
	}
}

func TestTheLostSignalKeepsEachStreamsLatestLeaderObservation(t *testing.T) {
	var signals operationsSignals
	registry := metrics.New()
	signals.register(registry)
	for _, observation := range []struct {
		stream string
		lost   uint64
	}{
		{bus.Stream, 9},
		{native.MailboxStream, 7},
		{bus.Stream, 3},
	} {
		signals.observeStream(observation.stream, bus.StreamStatus{LostMessages: observation.lost}, time.Now())
	}
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{
		`envoy_catchup_stream_lost_messages{stream="ENVOY_NOTIFICATIONS"} 3`,
		`envoy_catchup_stream_lost_messages{stream="ENVOY_MAILBOXES"} 7`,
	} {
		if !strings.Contains(recorder.Body.String(), want+"\n") {
			t.Errorf("/metrics lacks %s:\n%s", want, recorder.Body.String())
		}
	}
}
