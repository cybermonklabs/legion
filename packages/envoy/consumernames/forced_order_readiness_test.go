//go:build odatrace

package consumernames

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestForcedOrderAHeldConsumerWaitsForItsExactPullSubscription(t *testing.T) {
	cluster := testnats.StartClusterConfig(t, 3, "trace: true\n")
	servers := &forcedorder.Servers{
		Topology: forcedorder.Topologies[1], Servers: cluster.Servers, Cluster: cluster,
		URL: cluster.URL(), Hooks: testnats.Hook(t),
	}
	r := &protocolRig{Servers: servers, live: newLiveStoreAt(t, servers.URL, &StoreState{Cutover: CutoverDone}, 1)}
	cluster.AwaitStreamApplied(t, "$G", "KV_"+SessionBucket)
	stream, err := r.live.js.Stream(context.Background(), testStream)
	if err != nil {
		t.Fatal(err)
	}
	info := stream.CachedInfo()
	if info.Cluster == nil || info.Cluster.Leader == "" {
		t.Fatalf("%s names no stream leader: %+v", testStream, info.Cluster)
	}
	host := cluster.Member(info.Cluster.Leader)
	if host < 0 {
		t.Fatalf("stream leader %q is no cluster member", info.Cluster.Leader)
	}
	client := (host + 1) % len(cluster.Servers)
	r.live = reconnectLiveStore(t, cluster.Servers[client].URL())
	seqs := r.publish(t, "names.withheld")
	const name = "withheld-pull"
	pull := "$JS.API.CONSUMER.MSG.NEXT.NAMES.withheld-pull"
	withheld := testnats.WithholdRoutedSubscription(t, r.live.conn, pull)
	if _, err := r.live.js.CreateConsumer(context.Background(), testStream, jetstream.ConsumerConfig{
		Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "names.withheld",
	}); err != nil {
		t.Fatal(err)
	}
	withheld.Reached(t)
	ctx := testwait.Context(t)
	limit := testnats.NewReadLimit()
	consumer := testwait.Until(t, "consumer info to name its leader while the exact pull subscription is withheld", func() (jetstream.Consumer, bool) {
		consumer, err := r.readConsumer(ctx, limit, name)
		return consumer, err == nil && led(r.live.conn, consumer.CachedInfo())
	})
	if consumer.CachedInfo().Cluster.Leader != cluster.Name(host) {
		t.Fatalf("consumer leader = %q, want remote stream host %s", consumer.CachedInfo().Cluster.Leader, cluster.Name(host))
	}
	if testnats.HasExactSubscription(t, r.live.conn, pull) {
		t.Fatalf("control: %s already holds the withheld exact subscription %s", cluster.Name(client), pull)
	}
	if slices.Contains(cluster.WithoutInterest(pull), cluster.Name(client)) {
		t.Fatalf("control: %s has no generic interest in %s; the service-import wildcard is absent", cluster.Name(client), pull)
	}
	t.Logf("nats-server %s: consumer info names leader %s while client server %s lacks exact %s but holds wildcard interest",
		natsserver.VERSION, cluster.Name(host), cluster.Name(client), pull)

	infoSubject := fmt.Sprintf("$JS.API.CONSUMER.INFO.%s.%s", testStream, name)
	ledReads := &ledReadCounter{JetStream: r.live.js, conn: r.live.conn}
	r.live.js = ledReads
	decision := r.Hooks.Hold(testnats.ClientPublish, testnats.OnServer(cluster.Servers[client]),
		testnats.Where("the first pull or the first readiness read after a led answer", func(e testnats.Event) bool {
			switch e.Subject {
			case infoSubject:
				return ledReads.answered.Load() > 0
			case pull:
				return true
			default:
				return false
			}
		}))
	decided := make(chan struct{})
	testnats.SetOnReached(decision, func() { close(decided) })
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	released := make(chan error, 1)
	go func() {
		select {
		case <-decided:
		case <-stop:
			return
		}
		err := withheld.ReleaseAndAwait()
		decision.Release()
		released <- err
	}()

	held := r.heldConsumer(t, name, seqs)
	r.ReleaseAndLand(t, held)
	if err := testwait.Receive(t, "the withheld subscription's release to finish", released); err != nil {
		t.Fatal(err)
	}
	if event := decision.Reached(t); event.Subject == pull {
		t.Errorf("%s (nats-server %s): heldConsumer attempted pull %s on %s while its exact subscription was withheld although consumer info named leader %s",
			t.Name(), natsserver.VERSION, pull, cluster.Name(client), cluster.Name(host))
	}
	t.Logf("after release, heldConsumer delivered all %d messages and applied its held acknowledgement", protocolMessages)
}

// ledReadCounter counts the consumer reads answered with a leader. The withheld-subscription row
// holds the first read sent after one: a read the server leaves unanswered is sent again
// (readConsumer), so a count of reads sent would take that second send for the wait's next
// attempt and release the subscription before the wait had read the consumer led without it.
type ledReadCounter struct {
	jetstream.JetStream
	conn     *natsgo.Conn
	answered atomic.Int32
}

func (c *ledReadCounter) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	consumer, err := c.JetStream.Consumer(ctx, stream, name)
	if err == nil && led(c.conn, consumer.CachedInfo()) {
		c.answered.Add(1)
	}
	return consumer, err
}

// awaitLed's first read of the consumer is dropped before it reaches the server, as nats-server
// v2.15.1 answers a CONSUMER.INFO from no member while a new consumer's group elects its leader
// (testnats.ReadWithin). The wait sends the read again rather than wait for its answer until the
// test binary's deadline less its margin. The control: the relay counted the dropped read and a
// read after it.
func TestForcedOrderAReadinessWaitSendsAgainAConsumerReadNoServerAnswers(t *testing.T) {
	r := newProtocolRig(t, forcedorder.Topologies[0])
	const name = "unanswered-read"
	if _, err := r.live.js.CreateConsumer(context.Background(), testStream, jetstream.ConsumerConfig{
		Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "names.unanswered",
	}); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, r.URL, fmt.Sprintf("$JS.API.CONSUMER.INFO.%s.%s", testStream, name))
	// The reads go through the relay; the subscription check reads the server behind it, which
	// testnats finds only by the address it started that server at.
	r.live = &liveStore{conn: r.live.conn, js: reconnectLiveStore(t, relay.URL()).js}
	relay.Arm(1)
	r.awaitLed(t, name)
	if sent := relay.Sent(); sent < 2 {
		t.Fatalf("control: awaitLed returned after %d reads of %s through the relay, which dropped the first", sent, name)
	}
}
