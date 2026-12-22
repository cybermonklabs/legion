package bus

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"
)

// Each shape of cluster nats-server v2.15.4 names in an answer (clusterInfo), and whether the
// server that answered with it is the stream's leader (answeredByLeader).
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
