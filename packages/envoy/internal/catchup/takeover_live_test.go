//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

const (
	// leaderlessTakeoverWithin is the time from a replica's kill within which another replica starts
	// and answers its request where the requests durable has lost its leader too.
	leaderlessTakeoverWithin = 120 * time.Second
	// serverStopsAfter is how long after the replica's kill the later kill of the durable's leader
	// comes. The durable offers the request again its 10-second AckWait after the replica's last
	// progress update, which comes at most a third of AckWait before the kill, so no sooner than 6.7
	// seconds after the kill.
	serverStopsAfter = 6 * time.Second
	// serverStopRuns bounds the runs of the later stop, each on a rig of its own, until one whose
	// request is not offered again before the stop.
	serverStopRuns = 3
	// durableMember is the member that leads the requests durable and is killed. The rig's operator
	// and writer and the run's client are on member 0, and a replica on each of the other two.
	durableMember = 1
	// electedReadWait bounds each read that looks for the durable's new leader. A read sent while
	// the durable has no leader can go unanswered, so the election is seen at most this much late.
	electedReadWait = 250 * time.Millisecond
)

// A replica is killed in the middle of a catch-up, and at the same moment the NATS server that leads
// the requests durable is killed too, so it hands its leadership to no other: the two servers left
// elect a leader, and the request starts reading on the other replica, connected to one of those two
// alone, and is answered from there with every copy, within 120 seconds of the kill.
func TestAKilledReplicasRequestFinishesOnTheOtherWhenTheDurablesLeaderIsKilledWithIt(t *testing.T) {
	if takeOverWithoutTheLeader(t, 0) {
		t.Fatal("the request was offered again before the durable's leader was killed with the replica")
	}
}

// The durable's leader is killed 6 seconds after the replica, before the durable's AckWait lets it
// offer the request again: the other replica takes the request over as when both are killed at once.
// A run whose request was offered again before the server's kill proves nothing of it, and is made
// again on a rig of its own.
func TestAKilledReplicasRequestFinishesOnTheOtherWhenTheDurablesLeaderIsKilledSixSecondsLater(t *testing.T) {
	for n := range serverStopRuns {
		offered := false
		t.Run(fmt.Sprintf("run_%d", n+1), func(t *testing.T) {
			offered = takeOverWithoutTheLeader(t, serverStopsAfter)
		})
		if t.Failed() || !offered {
			return
		}
	}
	t.Fatalf("each of %d runs offered the request again before the server's kill, %s after the replica's", serverStopRuns, serverStopsAfter)
}

// takeoverReplica is a replica of a takeover run on member, and when it first started the run's
// request and first published its answer.
type takeoverReplica struct {
	*replica
	member            int
	started, answered chan time.Time
}

// first sends now on at unless at holds a time already.
func first(at chan time.Time) {
	select {
	case at <- time.Now():
	default:
	}
}

// takeOverWithoutTheLeader kills the replica that reads a request once it has sent a frame, and
// durableMember, which leads the requests durable, after later, and checks the takeover. It reports
// whether the request was offered again before the server's kill, and then checks no takeover.
func takeOverWithoutTheLeader(t *testing.T, later time.Duration) bool {
	t.Helper()
	r := newRig(t, rigConfig{memberProcesses: true})
	members := r.cluster.MemberProcessInfo()
	leadRequestsDurable(r, durableMember)
	ctx := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	framed, release := make(chan *takeoverReplica, 1), make(chan struct{})
	var replicas []*takeoverReplica
	for _, place := range []struct {
		name   string
		member int
	}{{"a", 0}, {"b", 2}} {
		p := &takeoverReplica{member: place.member, started: make(chan time.Time, 1), answered: make(chan time.Time, 1)}
		p.replica = r.start(place.name, place.member, replicaConfig{hooks: catchup.Hooks{
			Started: func(context.Context, listenerwire.CatchupQueuedRequest) { first(p.started) },
			Framed: func(ctx context.Context, _ listenerwire.CatchupQueuedRequest, _ uint64) {
				select {
				case framed <- p:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
				}
			},
			Answered: func(context.Context, listenerwire.CatchupQueuedRequest) { first(p.answered) },
		}})
		replicas = append(replicas, p)
	}
	c := r.client(0, ctx)
	testwait.Until(t, "a pull of each replica to wait at the durable's leader", func() (int, bool) {
		waiting := r.durable().NumWaiting
		return waiting, waiting >= len(replicas)
	})
	id := newRequestID()
	c.send(own(id, 0))
	killed := testwait.Receive(t, "a replica to send a frame of the request", framed)
	survivor := replicas[0]
	if killed == survivor {
		survivor = replicas[1]
	}
	survivor.requireOnItsMember(t, r.cluster, "before the kills")

	durable := r.durable()
	kill := time.Now()
	killed.proxy.Cut()
	killed.pinned.Cut()
	close(release)
	if later > 0 {
		testwait.Span(t, time.Until(kill.Add(later)), "the time between the two kills is the run's subject, and no state of the servers marks its end")
		durable = r.durable()
	}
	stop := time.Now()
	r.cluster.KillMemberProcess(t, durableMember)

	if leader := durable.Cluster.Leader; leader != r.cluster.Name(durableMember) {
		t.Fatalf("%s led the requests durable just before the kill of %s, want the killed server to lead it", leader, r.cluster.Name(durableMember))
	}
	if durable.Delivered.Consumer != 1 || len(survivor.started) != 0 {
		t.Logf("the request was offered again before the server's kill, %s after the replica's: %d deliveries", stop.Sub(kill), durable.Delivered.Consumer)
		return true
	}

	leader := testwait.Until(t, "the two servers left to elect the durable's leader", func() (string, bool) {
		info, err := readRequestsDurable(r, electedReadWait)
		if err != nil {
			return err.Error(), false
		}
		return info.Cluster.Leader, info.Cluster.Leader != "" && info.Cluster.Leader != r.cluster.Name(durableMember)
	})
	elected := time.Now()
	within := func(what string, done <-chan time.Time) time.Time {
		t.Helper()
		at, ok := testwait.Within(done, testwait.Bounded(t, time.Until(kill.Add(leaderlessTakeoverWithin)), testwait.Margin()))
		if !ok {
			t.Fatalf("the replica %s had not %s the request %s after the replica %s was killed and %s after %s was elected to lead the durable, want it within %s of the kill (the wait ends sooner where the test's own deadline is nearer)",
				survivor.name, what, time.Since(kill).Round(time.Millisecond), killed.name, time.Since(elected).Round(time.Millisecond), leader, leaderlessTakeoverWithin)
		}
		return at
	}
	start := within("started", survivor.started)
	if start.Before(stop) {
		t.Logf("the request started on the other replica %s before the server's kill", stop.Sub(start))
		return true
	}
	answered := within("answered", survivor.answered)
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the killed replica's request", id, answer)
	after := func(at time.Time) time.Duration { return at.Sub(kill).Round(time.Millisecond) }
	t.Logf("after the replica's kill: the server's kill %s, with %d delivery of the request made before it; %s leads the durable %s; the surviving replica starts the request %s, and answers it %s: %s",
		after(stop), durable.Delivered.Consumer, leader, after(elected), after(start), after(answered), encoded(answer))
	if len(killed.answered) != 0 {
		t.Errorf("the killed replica %s answered the request, want the surviving replica %s alone", killed.name, survivor.name)
	}
	switch last := copies[len(copies)-1]; {
	case result.LastFrameSeq != last && !result.BoundEnded:
		t.Errorf("lost without being told: the surviving replica answered %s, which ends below the last copy %d and does not say bound_ended", encoded(answer), last)
	case result.LastFrameSeq != last || result.BoundEnded:
		t.Errorf("the surviving replica answered %s, want its last frame the last copy %d and no bound_ended", encoded(answer), last)
	}
	survivor.requireOnItsMember(t, r.cluster, "after its answer")
	if running, want := runningMembers(t, members), []string{r.cluster.Name(0), r.cluster.Name(2)}; !slices.Equal(running, want) {
		t.Errorf("the servers %v run once the request is answered, want %v", running, want)
	}
	return false
}

// requireOnItsMember fails t unless each connection of p, its storage, answering, sending and pinned
// one, is to p's member at when.
func (p *takeoverReplica) requireOnItsMember(t *testing.T, cluster *testnats.CatchupCluster, when string) {
	t.Helper()
	pinned, err := catchup.PinnedForTest(p.service)
	if err != nil {
		t.Fatalf("%s the surviving replica %s has no pinned connection: %v", when, p.name, err)
	}
	for kind, client := range map[string]*bus.Client{
		"storage":   catchup.StoreClientForTest(p.service),
		"answering": catchup.AnswerClientForTest(p.service),
		"sending":   catchup.SendingClientForTest(p.service),
		"pinned":    pinned,
	} {
		if client == nil || client.ConnectedConn() == nil {
			t.Fatalf("%s the surviving replica %s has no %s connection up", when, p.name, kind)
		}
		if server := client.ConnectedConn().ConnectedServerName(); server != cluster.Name(p.member) {
			t.Fatalf("%s the surviving replica %s's %s connection is to %s, want %s, which does not lead the durable", when, p.name, kind, server, cluster.Name(p.member))
		}
	}
}

// readRequestsDurable is one read of the requests durable, bounded by within, since only the
// durable's leader answers it.
func readRequestsDurable(r *rig, within time.Duration) (*jetstream.ConsumerInfo, error) {
	r.t.Helper()
	read, cancel := context.WithTimeout(testnats.Context(r.t), within)
	defer cancel()
	durable, err := r.js.Consumer(read, topology.CatchupRequestsStream, topology.CatchupRequestsDurable)
	if err != nil {
		return nil, err
	}
	return durable.CachedInfo(), nil
}

// leadRequestsDurable makes member lead the requests durable with every copy of it current, stepping
// down another leader for it, as leadOn does of a stream.
func leadRequestsDurable(r *rig, member int) {
	r.t.Helper()
	want := r.cluster.Name(member)
	testwait.Until(r.t, "the requests durable to be led by "+want+" with every copy current", func() (*jetstream.ConsumerInfo, bool) {
		info, err := readRequestsDurable(r, leadReadWait)
		if err != nil || info.Cluster.Leader == "" {
			return info, false
		}
		if info.Cluster.Leader == want {
			lagging := func(peer *jetstream.PeerInfo) bool { return !peer.Current }
			return info, len(info.Cluster.Replicas) == 2 && !slices.ContainsFunc(info.Cluster.Replicas, lagging)
		}
		ask, cancel := context.WithTimeout(testnats.Context(r.t), leadReadWait)
		defer cancel()
		_, _ = r.operator.RequestWithContext(ask, "$JS.API.CONSUMER.LEADER.STEPDOWN."+topology.CatchupRequestsStream+"."+topology.CatchupRequestsDurable,
			[]byte(`{"placement":{"preferred":"`+want+`"}}`))
		return info, false
	})
}

// runningMembers is the name of each of members whose monitoring endpoint answers, in their order.
func runningMembers(t *testing.T, members []testnats.CatchupMemberProcess) []string {
	t.Helper()
	var running []string
	for _, member := range members {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, member.MonitorURL+"/varz", nil)
		if err != nil {
			t.Fatalf("the varz request of member %s: %v", member.Name, err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			continue
		}
		var varz struct {
			ServerName string `json:"server_name"`
		}
		err = json.NewDecoder(response.Body).Decode(&varz)
		_ = response.Body.Close()
		if err == nil && varz.ServerName == member.Name {
			running = append(running, member.Name)
		}
	}
	return running
}
