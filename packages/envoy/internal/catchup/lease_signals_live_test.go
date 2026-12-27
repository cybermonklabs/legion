//go:build natslive

package catchup_test

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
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

const (
	peerSampleEveryForTest = time.Second
	peerInactiveThreshold  = 15 * time.Second
	peerInactiveWithin     = 20 * time.Second
	natsLostQuorumInterval = 10 * time.Second
)

// The gauge follows a stopped ENVOY_NOTIFICATIONS peer: with the replica reading the stream's
// leader every second (SetPeerSampleEvery, 30 seconds in production),
// envoy_catchup_notifications_peer_inactive_seconds passes 15 within 20 seconds of the stop. The
// leader's Active is the time since it last heard the peer, with no cap, and 15 is above
// nats-server's 10-second lostQuorumInterval, so the gauge passes it on a peer that the leader
// reports not current, the server's state at the alert's 60; the alert's threshold is the promtool
// case's.
func TestThePeerInactiveGaugePassesFifteenWhenAPeerStops(t *testing.T) {
	if peerInactiveThreshold <= natsLostQuorumInterval {
		t.Fatalf("the threshold %s is not above nats-server's lostQuorumInterval %s, after which the leader reports a silent peer not current", peerInactiveThreshold, natsLostQuorumInterval)
	}
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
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
	js, err := jetstream.New(cluster.Connect(t, survivor, cluster.Operator))
	if err != nil {
		t.Fatalf("open the operator's JetStream on %s: %v", members[survivor].Name, err)
	}
	service := catchuptest.StartWith(t, cluster, func(c *catchup.Config) {
		catchup.SetPeerSampleEvery(c, peerSampleEveryForTest)
	}, catchup.NATSURLsSetting+"="+members[survivor].URL)
	testwait.Until(t, "the first peer sample to reach /metrics", func() (string, bool) {
		text := metricsText(t, service)
		_, ok := metricSample(text, catchup.PeerInactiveSeries)
		_, hasRead := metricSample(text, catchup.PeerLastReadSeries)
		return text, ok && hasRead
	})
	resume := cluster.PauseMemberProcess(t, member)
	defer resume()
	began := time.Now()
	testwait.Until(t, "the paused peer's inactivity to pass 15 seconds within 20 seconds", func() (string, bool) {
		text := metricsText(t, service)
		value, ok := metricSample(text, catchup.PeerInactiveSeries)
		if time.Since(began) > peerInactiveWithin {
			t.Fatalf("peer inactivity did not pass %s within %s of the stop: %s", peerInactiveThreshold, peerInactiveWithin, text)
		}
		return text, ok && value > peerInactiveThreshold.Seconds()
	})
	stream, err := js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s through %s: %v", bus.Stream, members[survivor].Name, err)
	}
	var paused *jetstream.PeerInfo
	if info := stream.CachedInfo(); info.Cluster != nil {
		for _, peer := range info.Cluster.Replicas {
			if peer.Name == status.Peers[0].Name {
				paused = peer
			}
		}
	}
	if paused == nil || paused.Current {
		t.Errorf("once the gauge passed %s, %s's leader reports the paused peer %s as %+v, want it not current", peerInactiveThreshold, bus.Stream, status.Peers[0].Name, paused)
	}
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

// The read of a witness back for the clock offset holds up no serving: with the leader's answer to it
// held, the replica serves, and once the answer comes the offset is exported.
func TestAReplicaServesWhileItsWitnessIsReadBackForTheClockOffset(t *testing.T) {
	held, release := make(chan struct{}), make(chan struct{})
	reached := sync.OnceFunc(func() { close(held) })
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	r := newRig(t, rigConfig{})
	p := r.made("a", 0, replicaConfig{hooks: catchup.Hooks{ClientDialed: func(client *bus.Client) {
		client.AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			msg, err := leader()
			if read.Stream == native.ControlStream && read.Seq != 0 && err == nil && msg.Subject == native.CatchupWitnessSubject {
				reached()
				<-release
			}
			return msg, err
		})
	}}})
	started := launched(t, p)
	testwait.Receive(t, "the replica's read of its witness back", held)
	holdsWithin(t, 3*time.Second, "the replica to serve while its witness's read is held, or three seconds", func() bool { return catchup.ServingForTest(p.service) })
	if !catchup.ServingForTest(p.service) {
		t.Error("the replica serves nothing three seconds into its witness's read for the clock offset, want it to serve without that read")
	}
	if _, ok := metricSample(metricsText(t, p.service), "envoy_catchup_clock_offset_seconds"); ok {
		t.Error("the replica exports a clock offset before its witness's read was answered")
	}
	free()
	if err := testwait.Receive(t, "the replica's Start", started); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the replica to export its clock offset", func() (string, bool) {
		text := metricsText(t, p.service)
		_, ok := metricSample(text, "envoy_catchup_clock_offset_seconds")
		return text, ok
	})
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
