package catchup

import (
	"context"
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

func TestThePeerReadTimestampChangesOnlyAfterANotificationLeaderRead(t *testing.T) {
	var signals operationsSignals
	registry := metrics.New()
	signals.register(registry)
	const series = "envoy_catchup_notifications_peer_last_read_timestamp_seconds"
	if text := string(registry.Text(series)); strings.Contains(text, "\n"+series+" ") {
		t.Fatalf("before a good leader read the timestamp has a sample:\n%s", text)
	}
	at := time.Unix(1_700_000_000, 0)
	signals.observeStream(bus.Stream, bus.StreamStatus{}, at)
	for range 3 {
		if text := string(registry.Text(series)); !strings.Contains(text, "\n"+series+" 1.7e+09\n") {
			t.Fatalf("a cached scrape must keep the last good read's timestamp:\n%s", text)
		}
	}
	signals.observeStream(native.MailboxStream, bus.StreamStatus{}, at.Add(time.Hour))
	if text := string(registry.Text(series)); !strings.Contains(text, "\n"+series+" 1.7e+09\n") {
		t.Fatalf("a mailbox read changed the notification read's timestamp:\n%s", text)
	}
	signals.observeStream(bus.Stream, bus.StreamStatus{}, at.Add(time.Minute))
	if text := string(registry.Text(series)); !strings.Contains(text, "\n"+series+" 1.70000006e+09\n") {
		t.Fatalf("a later good read did not advance the timestamp:\n%s", text)
	}
}

type operationsStartFacts bool

func (f operationsStartFacts) StepOn(context.Context) (bool, string) { return bool(f), "" }
func (f operationsStartFacts) Owned(context.Context) (bool, string)  { return bool(f), "" }
func (operationsStartFacts) ReadProfile(context.Context, string) (ProfileReading, error) {
	return ProfileReading{}, nil
}

func TestARecoveryReadFailureDoesNotCountAsWaitingForDispatchOrFanout(t *testing.T) {
	for _, row := range []struct {
		name      string
		on, owned bool
		want      string
	}{
		{"only the recovery read fails", true, true, "0"},
		{"Dispatch is off", false, true, "1"},
		{"fanout is not owned", true, false, "1"},
		{"both startup facts fail", false, false, "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, err := New(Config{
				Settings: Values{
					NATSURLs: []string{"nats://127.0.0.1:4222"}, Identity: "operations",
					NATSTokenFile: "unused-before-start", HealthPort: 8080, ContextCap: 2,
					ReadBound: 5 * time.Minute, MaxQueueAge: 5 * time.Minute,
					ResponseThreshold: 30 * time.Minute, DrainLimit: 45 * time.Second,
					LandingWait: 10 * time.Second, RequestTime: 40 * time.Second, FollowsRate: 40,
				},
				ProfileHistory: operationsStartFacts(true),
				Step:           operationsStartFacts(row.on), Ownership: operationsStartFacts(row.owned),
			})
			if err != nil {
				t.Fatal(err)
			}
			service.gate.notHolding[servingHubCheck] = false
			if service.startCheck(context.Background()) {
				t.Fatal("the start check passed with no pinned connection for its recovery read")
			}
			text := string(service.registry.Text(StartWaitingSeries))
			if !strings.Contains(text, "\n"+StartWaitingSeries+" "+row.want+"\n") {
				t.Fatalf("the recovery read failed, with step=%t and owned=%t; want start_waiting %s:\n%s", row.on, row.owned, row.want, text)
			}
			service.confirmation.formBad = true
			if text := string(service.registry.Text(StartWaitingSeries)); !strings.Contains(text, "\n"+StartWaitingSeries+" 0\n") {
				t.Fatalf("a bad confirmation record must not suppress the no-slot alert:\n%s", text)
			}
		})
	}
}

func TestReadDispatchHealthURLRefusesEmptyHostnameAndOutOfRangePorts(t *testing.T) {
	for _, valid := range []string{
		"http://dispatch.internal.example/healthz",
		"http://dispatch.internal.example:1/healthz",
		"https://dispatch.internal.example:65535/healthz",
	} {
		if got, err := readDispatchHealthURL(valid); err != nil || got != valid {
			t.Errorf("readDispatchHealthURL(%q) = %q, %v; want valid", valid, got, err)
		}
	}
	for _, bad := range []string{
		"http://:8766/healthz",
		"http://dispatch.internal.example:0/healthz",
		"https://dispatch.internal.example:65536/healthz",
		"http://dispatch.internal.example:99999/healthz",
	} {
		if _, err := readDispatchHealthURL(bad); err == nil || !strings.Contains(err.Error(), DispatchHealthURLSetting) {
			t.Errorf("readDispatchHealthURL(%q) = %v; want refusal naming %s", bad, err, DispatchHealthURLSetting)
		}
	}
}
