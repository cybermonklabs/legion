package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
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
	for _, tc := range []struct {
		name    string
		cluster *jetstream.ClusterInfo
		leader  bool
	}{
		{name: "no cluster in the answer", cluster: nil},
		{name: "a member answering while the stream has no leader, listing itself", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Replicas: peers("n1", "n2", "n3")}},
		{name: "the preferred member of a scale-up, naming the real leader among the peers", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1", Replicas: peers("n1", "n3")}},
		{name: "the leader, naming itself and every other peer", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1", Replicas: peers("n2", "n3")}, leader: true},
		{name: "a server that runs no cluster, naming itself", cluster: &jetstream.ClusterInfo{Name: "envoy-nats", Leader: "n1"}, leader: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := answeredByLeader(tc.cluster); (err == nil) != tc.leader {
				t.Fatalf("answeredByLeader(%+v) = %v; want the leader's answer %v", tc.cluster, err, tc.leader)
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
		return leaderStreamInfo{Cluster: &jetstream.ClusterInfo{Leader: name, LeaderSince: since, Replicas: peers}}.leader()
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
	info := func(cluster string) []byte {
		return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","created":"2026-12-28T21:36:48.123456Z","cluster":` + cluster + `}`)
	}
	for _, tc := range []struct {
		name   string
		answer []byte
		epoch  int64
		fails  bool
	}{
		{name: "the leader of a replicated stream", answer: info(`{"name":"envoy-nats","leader":"n1","replicas":[{"name":"n2","current":true},{"name":"n3","current":true}]}`), epoch: created},
		{name: "a server that runs no cluster", answer: info(`{"leader":"n1"}`), epoch: created},
		{name: "a member answering while its group has no leader", answer: info(`{"name":"envoy-nats","replicas":[{"name":"n1"},{"name":"n2"},{"name":"n3"}]}`), fails: true},
		{name: "a member naming another peer as the leader", answer: info(`{"name":"envoy-nats","leader":"n1","replicas":[{"name":"n1","current":true},{"name":"n3","current":true}]}`), fails: true},
		{name: "no stream", answer: []byte(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`), fails: true},
		{name: "another error", answer: []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`), fails: true},
		{name: "no creation time", answer: []byte(`{"cluster":{"leader":"n1"}}`), fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			epoch, err := streamEpochAnswer("ENVOY_CI_COPIES", tc.answer)
			if (err != nil) != tc.fails || epoch != tc.epoch {
				t.Fatalf("the answer %s reads as epoch %d, error %v; want epoch %d, an error %t", tc.answer, epoch, err, tc.epoch, tc.fails)
			}
		})
	}
}
