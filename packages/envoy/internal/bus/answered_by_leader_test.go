package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnAnswerIsTheLeadersExactlyWhenItNamesALeaderAndNoPeerOfThatName(t *testing.T) {
	t.Parallel()
	peers := func(names ...string) []*jetstream.PeerInfo {
		var replicas []*jetstream.PeerInfo
		for _, name := range names {
			replicas = append(replicas, &jetstream.PeerInfo{Name: name, Current: true})
		}
		return replicas
	}
	elected := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		cluster *jetstream.ClusterInfo
		copies  int
		leader  bool
	}{
		{name: "no cluster in the answer", cluster: nil},
		{name: "a member answering while the stream has no leader, listing itself", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Replicas: peers("n1", "n2", "n3")}, copies: 3},
		{name: "the preferred member of a scale-up, naming the real leader among the peers", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1", Replicas: peers("n1", "n3")}, copies: 3},
		{name: "a member that follows, naming the real leader and its term among the peers", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1", LeaderSince: &elected, Replicas: peers("n1", "n3")}, copies: 3},
		{name: "a member with no Raft node yet, naming itself alone", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n2"}, copies: 3},
		{name: "the leader, naming itself and every other peer", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1", LeaderSince: &elected, Replicas: peers("n2", "n3")}, copies: 3, leader: true},
		{name: "the member that holds a stream's only copy, naming itself", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n2"}, copies: 1, leader: true},
		{name: "a server that runs no cluster, naming itself", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1"}, copies: 1, leader: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := answeredByLeader(tc.cluster, tc.copies); (err == nil) != tc.leader || errors.Is(err, ErrNotFromLeader) == tc.leader {
				t.Fatalf("answeredByLeader(%+v, %d) = %v; want the leader's answer %t, and ErrNotFromLeader for any other", tc.cluster, tc.copies, err, tc.leader)
			}
		})
	}
}

func TestTwoReadsNameOneLeaderOnlyWhereTheySayItIsOneTerm(t *testing.T) {
	t.Parallel()
	elected := time.Date(2026, 12, 28, 3, 0, 0, 7, time.UTC)
	again := elected.Add(time.Nanosecond)
	elsewhere := elected.In(time.FixedZone("elsewhere", 3600))
	peers := []*jetstream.PeerInfo{{Name: "n2"}, {Name: "n3"}}
	led := func(name string, since *time.Time, peers []*jetstream.PeerInfo) StreamLeader {
		return leaderStreamInfo{Config: &leaderStreamConfig{}, Cluster: &jetstream.ClusterInfo{Leader: name, LeaderSince: since, Replicas: peers}}.leader()
	}
	of := func(identity string) StreamLeader {
		config := &leaderStreamConfig{Metadata: map[string]string{StreamIDMetadataKey: identity}}
		return leaderStreamInfo{Config: config, Cluster: &jetstream.ClusterInfo{Leader: "n1"}}.leader()
	}
	for _, tc := range []struct {
		name        string
		first, next StreamLeader
		one         bool
	}{
		{name: "one server, elected once", first: led("n1", &elected, peers), next: led("n1", &elsewhere, peers), one: true},
		{name: "one server, elected twice", first: led("n1", &elected, peers), next: led("n1", &again, peers)},
		{name: "two servers", first: led("n1", &elected, peers), next: led("n2", &elected, peers)},
		{name: "a replicated stream whose leader gives no time", first: led("n1", nil, peers), next: led("n1", nil, peers)},
		{name: "the stream's only copy", first: led("n1", nil, nil), next: led("n1", nil, nil), one: true},
		{name: "the only copy of a stream, before and after its recovery", first: of("before"), next: of("after")},
		{name: "no leader read", first: StreamLeader{}, next: StreamLeader{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if one := tc.first.Is(tc.next); one != tc.one {
				t.Fatalf("%+v is %+v: %t, want %t", tc.first, tc.next, one, tc.one)
			}
		})
	}
}

// A server whose copy of a replicated stream is behind can still hold a stream that was deleted
// and created again, and nats-server lets a member answer STREAM.INFO while its group has no
// leader. Its answer gives the old creation time, so only the leader's answer is an epoch.
func TestAStreamsEpochIsReadOnlyFromItsLeadersAnswer(t *testing.T) {
	t.Parallel()
	// The fixture's creation time, 2026-12-28T21:36:48.123456Z, in Unix microseconds: the expected
	// epoch is written out, not computed with the StreamEpoch the code under test calls.
	const created = 1798493808123456
	info := func(copies int, cluster string) []byte {
		return fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.stream_info_response","created":"2026-12-28T21:36:48.123456Z","config":{"name":"ENVOY_CI_COPIES","num_replicas":%d},"cluster":%s}`, copies, cluster)
	}
	for _, tc := range []struct {
		name      string
		answer    []byte
		epoch     int64
		fails     bool
		notLeader bool
	}{
		{name: "the leader of a replicated stream", answer: info(3, `{"name":"envoy-nats","leader":"n1","leader_since":"2026-12-28T21:36:47Z","replicas":[{"name":"n2","current":true},{"name":"n3","current":true}]}`), epoch: created},
		{name: "a server that runs no cluster", answer: info(1, `{"leader":"n1"}`), epoch: created},
		{name: "a member with no Raft node yet", answer: info(3, `{"name":"envoy-nats","leader":"n2"}`), fails: true, notLeader: true},
		{name: "a member answering while its group has no leader", answer: info(3, `{"name":"envoy-nats","replicas":[{"name":"n1"},{"name":"n2"},{"name":"n3"}]}`), fails: true, notLeader: true},
		{name: "a member naming another peer as the leader", answer: info(3, `{"name":"envoy-nats","leader":"n1","replicas":[{"name":"n1","current":true},{"name":"n3","current":true}]}`), fails: true, notLeader: true},
		{name: "no stream", answer: []byte(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`), fails: true},
		{name: "another error", answer: []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`), fails: true},
		{name: "no creation time", answer: []byte(`{"config":{"name":"ENVOY_CI_COPIES"},"cluster":{"leader":"n1"}}`), fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			epoch, err := streamEpochAnswer("ENVOY_CI_COPIES", tc.answer)
			if (err != nil) != tc.fails || epoch != tc.epoch {
				t.Fatalf("the answer %s reads as epoch %d, error %v; want epoch %d, an error %t", tc.answer, epoch, err, tc.epoch, tc.fails)
			}
			if errors.Is(err, ErrNotFromLeader) != tc.notLeader {
				t.Fatalf("the answer %s fails with %v; want ErrNotFromLeader %t", tc.answer, err, tc.notLeader)
			}
		})
	}
}

func TestAStreamEpochLeaderRequestRefusedByTheGrantEndsBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_CI_COPIES"
	const subject = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, subject)
	operator := testnats.Connect(t, uri)
	t.Cleanup(operator.Close)
	js, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
		t.Fatal(err)
	}
	client, err := Connect([]string{uri}, WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type answer struct {
		epoch int64
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		epoch, _, err := StreamEpochFromLeader(ctx, client.Connection(), stream)
		answered <- answer{epoch, err}
	}()
	got, returned := testwait.Within(answered, 5*time.Second)
	if !returned {
		t.Fatal("the refused leader request did not return within 5 s; its request deadline is one minute")
	}
	if got.epoch != 0 || !errors.Is(got.err, ErrPublishDenied) || !errors.Is(got.err, nats.ErrPermissionViolation) {
		t.Fatalf("the refused leader request = epoch %d, error %v; want no epoch and the named publish refusal", got.epoch, got.err)
	}
	if ctx.Err() != nil || errors.Is(got.err, context.DeadlineExceeded) || errors.Is(got.err, nats.ErrTimeout) {
		t.Fatalf("the refused leader request became a timeout: %v (request context: %v)", got.err, ctx.Err())
	}
	if !strings.Contains(got.err.Error(), subject) {
		t.Fatalf("the refused leader request = %v, want the refused subject %s", got.err, subject)
	}
}

// TestAQuestionThatEndsWithItsSecondIsNoAnswer: a request compares its deadline with the time itself, so one
// that starts right at the end of the second fails before its context has ended. The caller gets the first
// answer, and the others of its reads take the first answer too.
func TestAQuestionThatEndsWithItsSecondIsNoAnswer(t *testing.T) {
	t.Parallel()
	var later atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	owner := &Client{clock: clocktest.WithNow(clock.Real(), now)}
	unavailable := &jetstream.APIError{Code: 503, ErrorCode: clusterNotAvailable, Description: "JetStream system temporarily unavailable"}
	asks := new(LeaderAsks)
	asked := 0
	got, err := askLeader(asks.Share(testwait.Context(t)), owner, func(_ string, err error) bool { return !notTheLeaders(err) },
		func(ctx context.Context) (string, error) {
			if asked++; asked == 1 {
				return "first", unavailable
			}
			later.Store(int64(leaderAskLimit))
			if err := ctx.Err(); err != nil {
				t.Errorf("control: the context of the question ended: %v", err)
			}
			return "", context.DeadlineExceeded
		})
	if got != "first" || !errors.Is(err, unavailable) || asked != 2 {
		t.Errorf("askLeader = %q (%v) after %d questions, want the first answer after two", got, err, asked)
	}
	if !asks.unanswered.Load() {
		t.Error("the caller's other reads ask for a second of their own")
	}
}
