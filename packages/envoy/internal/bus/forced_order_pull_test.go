//go:build odatrace

package bus

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pull waits until the server its connection is on holds the consumer's exact pull subscription
// (awaitPullReady), not only until the consumer's info names a leader. The leader subscribes to the
// pull subject on its own server, and another member learns of that subscription over its route,
// which can come after the info names the leader. The $JS.API.> service-import wildcard matches the
// pull subject on every member but serves no pull, so a pull sent before the routed subscription
// arrives is answered "no responders". Held here on an R1 cluster, with the pull's connection on a
// member that does not host the stream: that member's route parser is parked before it inserts the
// consumer's routed pull subscription, and the connection is held at its first pull or at its first
// readiness read after one the server answered led, whichever comes first; only then is the
// subscription released. A wait that let the pull go once the consumer was led sends the pull
// first. The control: the info names the remote leader while the pull's member lacks the exact
// subscription and holds the wildcard's interest.
func TestForcedOrderAPullWaitsForItsConsumersExactPullSubscription(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once, and holds the pull's
	// connection at that hook's ClientPublish point.
	skipOnARefusedServer(t)
	// A route parser can be parked only on a cluster started with trace on
	// (testnats.WithholdRoutedSubscription). Its stores are in memory, as forcedorder.Start's are.
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3, "trace: true\n")
	r := startForcedRigOn(t, &forcedorder.Servers{
		Topology: forcedorder.Topologies[1], Servers: cluster.Servers, Cluster: cluster, URL: cluster.URL(), Hooks: testnats.Hook(t),
	})
	r.makeSelection(t)
	js, err := r.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	if stream.Cluster == nil || stream.Cluster.Leader == "" {
		t.Fatalf("%s names no leader: %+v", Stream, stream.Cluster)
	}
	host := cluster.Member(stream.Cluster.Leader)
	if host < 0 {
		t.Fatalf("stream leader %q is no cluster member", stream.Cluster.Leader)
	}
	client := (host + 1) % len(cluster.Servers)
	consumers := forcedProcess(t, []string{cluster.Servers[client].URL()})
	conn := consumers.client.Connection()

	const session = "ses_forced_withheld"
	name := "s-" + session
	subject := contracts.LegacyAgentSubject(session)
	seqs := r.publish(t, subject, 3)
	pull := consumerAPI("MSG.NEXT", name)
	withheld := testnats.WithholdRoutedSubscription(t, conn, pull)
	if _, err := js.AddConsumer(Stream, &natsgo.ConsumerConfig{
		Durable: name, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Minute,
	}); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	withheld.Reached(t)
	ctx := testwait.Context(t)
	reads := testnats.NewReadLimit()
	info := testwait.Until(t, "consumer info to name its leader while the exact pull subscription is withheld", func() (*jetstream.ConsumerInfo, bool) {
		info, err := testnats.ReadAgain(ctx, reads, func(ctx context.Context) (*jetstream.ConsumerInfo, error) { return consumers.info(ctx, name) })
		return info, err == nil && consumerLed(conn, info)
	})
	// consumerLed holds with no cluster information on a connection that names no cluster, so the
	// info is read for its leader only once it carries some.
	if info.Cluster == nil || info.Cluster.Leader != cluster.Name(host) {
		t.Fatalf("consumer info = %+v, want the stream's host %s named as its leader", info.Cluster, cluster.Name(host))
	}
	if testnats.HasExactSubscription(t, conn, pull) {
		t.Fatalf("control: %s already holds the withheld exact subscription %s", cluster.Name(client), pull)
	}
	if slices.Contains(cluster.WithoutInterest(pull), cluster.Name(client)) {
		t.Fatalf("control: %s has no generic interest in %s; the service-import wildcard is absent", cluster.Name(client), pull)
	}
	t.Logf("nats-server %s: consumer info names leader %s while the pull's server %s lacks exact %s but holds wildcard interest",
		natsserver.VERSION, cluster.Name(host), cluster.Name(client), pull)

	// ledReads counts the readiness reads answered led, not the reads sent: a read the server leaves
	// unanswered is sent again (testnats.ReadAgain), and a count of sends would take that second
	// send for the wait's next read and release the subscription before the wait had read the
	// consumer led without it.
	var ledReads atomic.Int32
	read := func(ctx context.Context) (*jetstream.ConsumerInfo, error) {
		info, err := consumers.info(ctx, name)
		if err == nil && consumerLed(conn, info) {
			ledReads.Add(1)
		}
		return info, err
	}
	infoSubject := consumerAPI("INFO", name)
	decision := r.Hooks.Hold(testnats.ClientPublish, testnats.OnServer(cluster.Servers[client]),
		testnats.Where("the first pull or the first readiness read after a led answer", func(e testnats.Event) bool {
			switch e.Subject {
			case infoSubject:
				return ledReads.Load() > 0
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

	if err := awaitPullReady(t, ctx, consumers.client.Connection, name, read); err != nil {
		t.Fatal(err)
	}
	p, err := consumers.Pull(ctx, session, name)
	if err != nil {
		t.Fatalf("pull %s: %v", name, err)
	}
	var got []uint64
	for range seqs {
		got = append(got, next(t, p).StreamSeq)
	}
	p.Stop()
	if err := testwait.Receive(t, "the withheld subscription's release to finish", released); err != nil {
		t.Fatal(err)
	}
	if event := decision.Reached(t); event.Subject == pull {
		t.Errorf("%s (nats-server %s): the wait let pull %s go on %s while its exact subscription was withheld, the consumer's info naming leader %s",
			t.Name(), natsserver.VERSION, pull, cluster.Name(client), cluster.Name(host))
	} else {
		t.Logf("the wait read %s led without its exact subscription and read it again before any pull: held %s", name, event)
	}
	requireDelivered(t, got, seqs, name)
}
