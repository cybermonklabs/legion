//go:build natslive

package catchup_test

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestCatchupMemberProcess(t *testing.T) {
	if testnats.IsCatchupMemberProcess() {
		if err := testnats.ServeCatchupMemberProcess(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestThePeerInactiveGaugePassesSixtyWhenAPeerStops(t *testing.T) {
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: responseThreshold,
		MemberProcesses:   true,
	})
	for _, store := range catchuptest.Stores() {
		catchuptest.Create(t, cluster, store)
	}
	operator := cluster.Connect(t, 0, cluster.Operator)
	reader := &bus.Client{Conn: operator}
	status, err := reader.StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil || len(status.Peers) != 2 {
		t.Fatalf("notifications' leader reports peers %+v (%v), want two", status.Peers, err)
	}
	members := cluster.MemberProcessInfo()
	member := -1
	for i, process := range members {
		if process.Name == status.Peers[0].Name {
			member = i
			break
		}
	}
	if member < 0 {
		t.Fatalf("the notifications peer %q is no process member: %+v", status.Peers[0].Name, members)
	}
	survivor := (member + 1) % len(members)
	service := catchuptest.Start(t, cluster, catchup.NATSURLsSetting+"="+members[survivor].URL)
	testwait.Until(t, "the first peer sample to reach /metrics", func() (string, bool) {
		text := metricsText(t, service)
		_, ok := metricSample(text, "envoy_catchup_notifications_peer_inactive_seconds")
		return text, ok
	})
	resume := cluster.PauseMemberProcess(t, member)
	defer resume()
	began := time.Now()
	testwait.Until(t, "the paused peer's inactivity to pass 60 seconds within 90 seconds", func() (string, bool) {
		text := metricsText(t, service)
		value, ok := metricSample(text, "envoy_catchup_notifications_peer_inactive_seconds")
		if time.Since(began) > 90*time.Second {
			t.Fatalf("peer inactivity did not pass 60 within 90 seconds: %s", text)
		}
		return text, ok && value > 60
	})
}

func TestTheClockOffsetFollowsTheWitness(t *testing.T) {
	r := newRig(t, rigConfig{})
	for _, row := range []struct {
		name string
		skew time.Duration
		want float64
	}{
		{"two seconds ahead", 2 * time.Second, 2},
		{"true clock", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := func() time.Time { return time.Now().Add(row.skew) }
			p := r.start(row.name, 0, replicaConfig{now: now})
			pinned, err := catchup.PinnedForTest(p.service)
			if err != nil {
				t.Fatal(err)
			}
			js, err := jetstream.New(pinned.ConnectedConn(), testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			control, err := pinned.StreamStatus(testnats.Context(t), native.ControlStream, "")
			if err != nil {
				t.Fatal(err)
			}
			body, err := listenerwire.EncodeCatchup(listenerwire.CatchupWitness{StreamID: control.ID, Connection: id.New(), Attempt: 1})
			if err != nil {
				t.Fatal(err)
			}
			sent := now()
			ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: native.CatchupWitnessSubject, Data: body})
			acknowledged := now()
			if err != nil || ack.Stream != native.ControlStream || ack.Duplicate {
				t.Fatalf("store witness: %+v, %v; want a nonduplicate ENVOY_CONTROL acknowledgement", ack, err)
			}
			if err := catchup.ObserveWitnessForTest(testnats.Context(t), p.service, pinned, ack.Sequence, sent, acknowledged); err != nil {
				t.Fatal(err)
			}
			value, ok := metricSample(metricsText(t, p.service), "envoy_catchup_clock_offset_seconds")
			uncertainty := acknowledged.Sub(sent).Seconds() / 2
			if !ok || math.Abs(value-row.want) > uncertainty+0.05 {
				t.Fatalf("clock offset = %v (present %v), want %v within half the round trip %v plus 0.05 seconds", value, ok, row.want, uncertainty)
			}
			roundTrip, hasRoundTrip := metricSample(metricsText(t, p.service), "envoy_catchup_witness_round_trip_seconds")
			if !hasRoundTrip || roundTrip != acknowledged.Sub(sent).Seconds() {
				t.Fatalf("witness round trip = %v (present %v), want %v", roundTrip, hasRoundTrip, acknowledged.Sub(sent).Seconds())
			}
			stored, err := pinned.MessageAt(testnats.Context(t), native.ControlStream, ack.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if err := catchup.ObserveWitnessForTest(testnats.Context(t), p.service, pinned, ack.Sequence, stored.Time.Add(1750*time.Millisecond), stored.Time.Add(2250*time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if value, ok := metricSample(metricsText(t, p.service), "envoy_catchup_clock_offset_seconds"); !ok || value != 2 {
				t.Fatalf("the witness midpoint offset = %v (present %v), want exactly 2, not the acknowledgement's 2.25", value, ok)
			}
			if value, ok := metricSample(metricsText(t, p.service), "envoy_catchup_witness_round_trip_seconds"); !ok || value != 0.5 {
				t.Fatalf("the midpoint sample's round trip = %v (present %v), want 0.5", value, ok)
			}
			if err := catchup.ObserveWitnessForTest(testnats.Context(t), p.service, pinned, native.JSONSequenceMax, sent, acknowledged); !errors.Is(err, bus.ErrNoMessage) {
				t.Fatalf("a missing witness read = %v, want no message", err)
			}
			if !strings.Contains(strings.Join(p.pinnedSubjects(t), "\n"), "$JS.API.STREAM.MSG.GET.ENVOY_CONTROL") {
				t.Fatal("the witness observation made no leader read of ENVOY_CONTROL")
			}
		})
	}
}

func metricsText(t *testing.T, service *catchup.Service) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

func metricSample(text, name string) (float64, bool) {
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			n, err := strconv.ParseFloat(value, 64)
			return n, err == nil
		}
	}
	return 0, false
}
