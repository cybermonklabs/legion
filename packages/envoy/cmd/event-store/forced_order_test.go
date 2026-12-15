//go:build odatrace && unix

// The forced-order rows of the writer on a three-member NATS cluster: each holds one follower's
// apply of a committed message of the notification stream (testnats.StreamApply) on the hooked
// nats-server, an order the cluster's own scheduling gives only sometimes.
// packages/envoy/scripts/forced-order.sh runs them; ClickHouse is the package's fake replicas.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// forcedRig is a three-member cluster holding the notification stream on every member, with its
// hooks installed, and the two fake replicas a writer stores in.
type forcedRig struct {
	cluster *testnats.Cluster
	hooks   *testnats.Hooks
	conn    *nats.Conn
	js      nats.JetStreamContext
	a, b    *fakeReplica
	// leader and follower are members of the stream's group: its leader and another.
	leader, follower int
}

// newForcedRig starts the cluster and installs the server's forced-order hook (testnats.Hook), a
// process-wide CompareAndSwap that refuses a second test hooking the server at once, so no row
// runs in parallel.
func newForcedRig(t *testing.T, id string) *forcedRig {
	t.Helper()
	r := &forcedRig{cluster: testnats.StartCluster(t, 3)}
	r.hooks = testnats.Hook(t)
	r.conn = testnats.Connect(t, r.cluster.URL())
	t.Cleanup(r.conn.Close)
	var err error
	if r.js, err = r.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.AddStream(&nats.StreamConfig{Name: streamName, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3, Metadata: map[string]string{bus.StreamIDMetadataKey: id}}); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitStreamApplied(t, "$G", streamName)
	info, err := r.js.StreamInfo(streamName)
	if err != nil || info.Cluster == nil {
		t.Fatalf("the stream's cluster information: %+v, %v", info, err)
	}
	r.leader = r.cluster.Member(info.Cluster.Leader)
	r.follower = (r.leader + 1) % len(r.cluster.Servers)
	fakes := newFakeCluster(t)
	r.a, r.b = fakes.replica("a"), fakes.replica("b")
	return r
}

// storedOnBoth reports whether both fake replicas hold payload once.
func (r *forcedRig) storedOnBoth(payload string) bool {
	return r.a.raws()[payload] == 1 && r.b.raws()[payload] == 1
}

// holdFollower holds the follower's apply of sequence seq of the stream, once every member
// stored every sequence below it, and returns the hold.
func (r *forcedRig) holdFollower(t *testing.T, seq uint64) *testnats.Hold {
	t.Helper()
	r.cluster.AwaitStreamStored(t, "$G", streamName, len(r.cluster.Servers), seq-1)
	return r.hooks.Hold(testnats.StreamApply, testnats.OnServer(r.cluster.Servers[r.follower]), testnats.Stream(streamName),
		testnats.Where(fmt.Sprintf("sequence %d", seq), func(e testnats.Event) bool { return e.Seq == seq && !e.Recovering }))
}

// TestForcedOrderTheWriterStoresAMessageAFollowerHasNotApplied: with a follower's apply of
// sequence 2 held, the stream's leader has acknowledged held-2 to its publisher and the follower
// has not stored it. A writer whose requests enter the cluster at that follower reads the stream's
// info and its messages from the leader, so its round stores held-2 and marks through 2.
func TestForcedOrderTheWriterStoresAMessageAFollowerHasNotApplied(t *testing.T) {
	r := newForcedRig(t, "forced-follower")
	w := stepWriter(t, r.cluster.MemberJetStream(t, r.follower), r.cluster.Servers[r.follower].URL(), defaultTiming(), r.a, r.b)
	ctx := context.Background()
	publishAll(t, r.js, "notifications.legion.p.state", "before-1")
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.round(ctx); err != nil || !r.storedOnBoth("before-1") {
		t.Fatalf("the round before the hold: %v; stored %v and %v", err, r.a.raws(), r.b.raws())
	}

	hold := r.holdFollower(t, 2)
	ack, err := r.js.Publish("notifications.legion.p.state", []byte("held-2"))
	if err != nil || ack.Sequence != 2 {
		t.Fatalf("the publish of held-2: %+v, %v; want acknowledged at sequence 2", ack, err)
	}
	t.Logf("held %s", hold.Reached(t))
	info, err := r.js.StreamInfo(streamName)
	if err != nil || info.Cluster == nil || info.Cluster.Leader == r.cluster.Name(r.follower) || info.State.LastSeq != 2 {
		t.Fatalf("with %s's apply of sequence 2 held, the stream answers %+v (%v), want it led by another member through sequence 2: the hold did not make the order", r.cluster.Name(r.follower), info, err)
	}
	out, err := w.round(ctx)
	if err != nil || !r.storedOnBoth("held-2") || w.view().p != 2 || out.mark != roundMark {
		t.Fatalf("the round while %s had not applied held-2: %+v, %v; stored %v and %v, p %d; want held-2 stored on both and a mark through 2",
			r.cluster.Name(r.follower), out, err, r.a.raws(), r.b.raws(), w.view().p)
	}
	hold.Release()
}

// stepDownTo asks the stream's leader to step down with member i, whose apply may be held,
// preferred, and reads the stream's info for up to within, from the members the reads reach. It
// returns each distinct answer it read (leader and last sequence, or the error) and the lowest last
// sequence any answer named. It asks once, and again only while no answer names another leader
// than the one it asked.
func (r *forcedRig) stepDownTo(t *testing.T, i int, within time.Duration) ([]string, uint64) {
	t.Helper()
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": r.cluster.Name(i)}})
	if err != nil {
		t.Fatal(err)
	}
	asked := ""
	lowest := uint64(math.MaxUint64)
	var answers []string
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		info, err := r.js.StreamInfo(streamName, nats.MaxWait(2*time.Second))
		answer := fmt.Sprint(err)
		if err == nil && info.Cluster != nil {
			answer = fmt.Sprintf("led by %q through %d", info.Cluster.Leader, info.State.LastSeq)
			lowest = min(lowest, info.State.LastSeq)
			if info.Cluster.Leader != "" && (asked == "" || info.Cluster.Leader == asked) {
				asked = info.Cluster.Leader
				_, _ = r.conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+streamName, request, 2*time.Second)
			}
		}
		if len(answers) == 0 || answers[len(answers)-1] != answer {
			answers = append(answers, answer)
		}
	}
	return answers, lowest
}

// TestForcedOrderNoMarkPassesSequencesANewLeaderHasNotApplied: the stream's leader is asked to step
// down, between a round's two infos, to a follower whose apply of sequence 2 is held. The round's
// first info read sequence 2 at the old leader; should its gets and second info reach a member that
// answers the stream below 2, the round appends no mark over sequence 2 and goes back to setup.
// Either way no mark claims m-2 before it is stored, and once the follower applies it the writer
// stores it. On a server that lets no member answer below a sequence it acknowledged (nats-server
// 2.15 withholds a new leader's leadership until it applied its log, raft.go switchToLeader), the
// order cannot be made, and the row says so by skipping after its assertions.
func TestForcedOrderNoMarkPassesSequencesANewLeaderHasNotApplied(t *testing.T) {
	r := newForcedRig(t, "forced-stepdown")
	// The writer's requests enter at the third member, neither the old leader nor the held one.
	third := 3 - r.leader - r.follower
	w := stepWriter(t, r.cluster.MemberJetStream(t, third), r.cluster.Servers[third].URL(), defaultTiming(), r.a, r.b)
	ctx := context.Background()
	publishAll(t, r.js, "notifications.legion.p.state", "m-1")
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := w.round(ctx); err != nil || !r.storedOnBoth("m-1") {
		t.Fatalf("the round before the hold: %v; stored %v and %v", err, r.a.raws(), r.b.raws())
	}

	hold := r.holdFollower(t, 2)
	if ack, err := r.js.Publish("notifications.legion.p.state", []byte("m-2")); err != nil || ack.Sequence != 2 {
		t.Fatalf("the publish of m-2: %+v, %v; want acknowledged at sequence 2", ack, err)
	}
	t.Logf("held %s", hold.Reached(t))
	var moved atomic.Bool
	var answers []string
	lowest := uint64(math.MaxUint64)
	w.hooks.beforeGet = func(_ context.Context, at getPoint) {
		if at.loop == loopRound && moved.CompareAndSwap(false, true) {
			answers, lowest = r.stepDownTo(t, r.follower, 20*time.Second)
		}
	}
	out, err := w.round(ctx)
	w.hooks.beforeGet = nil
	if !moved.Load() {
		t.Fatalf("the round made no get: %+v, %v", out, err)
	}
	t.Logf("asked to step down to %s, the stream answered %q; the round: %+v, %v", r.cluster.Name(r.follower), answers, out, err)
	if r.a.raws()["m-2"] == 0 {
		for _, m := range r.a.marksFinal() {
			if m.Through >= 2 {
				t.Fatalf("a mark claims through %d while m-2 is stored nowhere: marks %v", m.Through, heldMarks(r.a))
			}
		}
	}
	ordered := lowest < 2
	if ordered && err == nil {
		t.Fatalf("the round across an answer of the stream through %d ended %+v without going back to setup", lowest, out)
	}

	hold.Release()
	r.cluster.AwaitStreamStored(t, "$G", streamName, len(r.cluster.Servers), 2)
	ready := false
	for attempt := 0; attempt < 10 && !r.storedOnBoth("m-2"); attempt++ {
		if !ready {
			ready = w.setup(ctx) == nil
			continue
		}
		if _, err := w.round(ctx); err != nil {
			ready = false
		}
	}
	if !r.storedOnBoth("m-2") {
		t.Fatalf("m-2 not stored once %s applied it: %v and %v", r.cluster.Name(r.follower), r.a.raws(), r.b.raws())
	}
	if !ordered {
		t.Skipf("no member answered the stream below sequence 2, which the leader acknowledged, while %s had not applied it (answers %q): the order this row needs cannot be made on this nats-server", r.cluster.Name(r.follower), answers)
	}
}
