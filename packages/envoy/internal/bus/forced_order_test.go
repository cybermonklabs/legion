//go:build odatrace

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// The held-write collision at every creation site of the session family (the plan's first
// forced-order family), on the hooked server (packages/envoy/scripts/forced-order.sh). nats-server
// returns from a consumer delete while the old consumer's state write can still land; a create of
// the same name writes the same file, and the late write gives the new consumer the old one's
// state, so after a restart it skips what it was created to deliver.
//
// Each row first runs its control, a raw delete and create of one name under the same held write,
// and requires the loss it shows; then it drives one site of SessionConsumers into the same order:
// the predecessor's write is held, the site replaces the consumer, the replacement's own state
// write lands, the held write is released and lands, and the servers restart. The row requires
// every message the replacement was created to deliver to arrive. Each hold is required reached.
// Run against the fixed build, whose sites create the same name again, every row fails.
//
// Every row runs on each of the plan's topologies (forcedorder.Topologies): one copy, a
// three-member cluster holding the stream at one copy, and the stream at three copies.

const (
	// forcedMessages are published on a session's agent subject before its consumer is made.
	forcedMessages = 30
	// forcedAcked is how many of them the predecessor has acked when its write is held; the held
	// write carries the ack of the one after them.
	forcedAcked = 20
	// forcedAckMargin is how much of the consumers' ack wait (SessionConsumerAckWait, which the
	// rig's session consumers keep) the row's steps before its read may spend. A row marks a
	// message pending before the read begins, in the held write or at the restart, and the server
	// delivers such a message again once its ack wait has passed since then; the read must end
	// before that, or it takes the message the loss took and hides the loss. Nothing holds those
	// steps to a span, so the margin is most of the ack wait and leaves the read eight seconds.
	forcedAckMargin = 52 * time.Second
	// forcedWindow is how long a read goes on once its first pull has started (delivered): the
	// consumers' ack wait less forcedAckMargin. The window is part of what the rows prove, not a
	// wait for a fact, so it keeps a bound where the shared wait's give-up would let the read pass
	// that ack wait. A read that has every message it waits for ends before the window does.
	forcedWindow = SessionConsumerAckWait - forcedAckMargin
	// forcedStoredSecond is how early a pending timestamp the file store wrote back can be: it
	// stores each in whole seconds, rounded down, so a message can come again a second before its
	// ack wait has passed on the moment the server stamped (deliveredAfter).
	forcedStoredSecond = time.Second
	// forcedLed bounds the wait a pull of forcedPull's makes for its consumer to be ready
	// (awaitPullReady) where its caller gives a context with no deadline, which is a context of a
	// row under -timeout 0. A read makes its own context and waits to the shared wait's give-up
	// (deliveredAfter).
	forcedLed = 60 * time.Second
)

// forcedTopology is where a row's stream lives (forcedorder.Topology).
type forcedTopology = forcedorder.Topology

// forEachTopology runs row on each of forcedorder.Topologies, as a subtest named for it. On a
// nats-server the session consumers refuse (natsversion.Refusal: every 2.10, v2.10.29 among them)
// no session consumer can exist, at this build or the one before it: the row confirms that the
// connection is refused for that reason, and skips itself, never a parent passing over subtests
// that skip.
func forEachTopology(t *testing.T, row func(t *testing.T, topo forcedTopology)) {
	t.Helper()
	skipOnARefusedServer(t)
	for _, topo := range forcedorder.Topologies {
		t.Run(topo.Name, func(t *testing.T) { row(t, topo) })
	}
}

func skipOnARefusedServer(t *testing.T) {
	t.Helper()
	refusal := natsversion.Refusal(natsserver.VERSION)
	if refusal == nil {
		return
	}
	_, uri := testnats.Start(t)
	_, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err == nil || !strings.Contains(err.Error(), refusal.Error()) {
		t.Fatalf("nats-server %s is refused by natsversion (%v), but the session consumers connected: %v", natsserver.VERSION, refusal, err)
	}
	t.Skipf("the session consumers refuse nats-server %s, so no session consumer exists to collide: %v", natsserver.VERSION, err)
}

// forcedRig is hooked servers in a topology, the notification stream on them, SessionConsumers of
// the build under test, and a plain connection of the test's own.
type forcedRig struct {
	*forcedorder.Servers
	// urls are the members' URLs, one each: the bus refuses a comma-joined list as a remote server.
	urls      []string
	owner     *Client
	consumers *SessionConsumers
	conn      *natsgo.Conn
}

func newForcedRig(t *testing.T, topo forcedTopology, ownerOptions ...ConnectOption) *forcedRig {
	t.Helper()
	r := startForcedRig(t, topo, ownerOptions...)
	r.makeSelection(t)
	return r
}

// startForcedRig is the rig before its selection bucket: the servers, the stream's owner and the
// test's own connection.
func startForcedRig(t *testing.T, topo forcedTopology, ownerOptions ...ConnectOption) *forcedRig {
	t.Helper()
	return startForcedRigOn(t, forcedorder.Start(t, topo), ownerOptions...)
}

// startForcedRigOn is startForcedRig on servers a test started itself. While the test's give-up is
// still ahead, the owner's start hang guard is the time left to that give-up (answered), and each
// of its JetStream requests keeps the bus's own wait (sendsAgain), at whose end a create a member of
// the topology leaves unanswered is sent again, and an unanswered update is read back and sent
// again only if the stream does not hold it.
func startForcedRigOn(t *testing.T, servers *forcedorder.Servers, ownerOptions ...ConnectOption) *forcedRig {
	t.Helper()
	r := &forcedRig{Servers: servers}
	for _, srv := range r.Servers.Servers {
		r.urls = append(r.urls, srv.URL())
	}
	// No shared wait: once nats.go ends an unanswered send at the request wait, the start sends a
	// create again (sentAgain) and reads the stream back after an update, sending it again only if
	// the stream does not hold it (updateStream).
	owner, err := ConnectOwningStream(r.urls, answered(t, sendsAgain(append([]ConnectOption{WithReplicas(servers.Topology.Replicas)}, ownerOptions...)...)...)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	r.owner = owner
	r.conn = testnats.Connect(t, r.URL)
	t.Cleanup(r.conn.Close)
	return r
}

// makeSelection makes the rig's selection bucket and the build's SessionConsumers over it
// (forcedSessionConsumers), then waits until every running member has applied the bucket's stream
// and one leads it (testnats.Cluster.AwaitStreamApplied), before any call reads the bucket: a meta
// leader that applies the bucket after its create answered refuses the first read "stream not
// found" (TestForcedOrderASelectionBucketIsReadOnlyOnceTheMetaLeaderHasAppliedIt).
func (r *forcedRig) makeSelection(t *testing.T) {
	t.Helper()
	r.consumers = forcedSessionConsumers(t, r.urls, r.conn, r.Topology.Replicas)
	if r.Cluster != nil {
		r.Cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, forcedSelectionStream)
	}
}

// forcedSelectionStream is the selection bucket's stream.
const forcedSelectionStream = "KV_envoy_session_consumers"

// The forcedorder steps on the notification stream, read on the rig's own connection.

func (r *forcedRig) awaitStoredFloor(t *testing.T, name string, floor uint64) {
	t.Helper()
	r.AwaitStoredFloor(t, r.conn, Stream, name, floor)
}

func (r *forcedRig) stores(t *testing.T, name string) []forcedorder.Store {
	t.Helper()
	return r.Stores(t, r.conn, Stream, name)
}

func (r *forcedRig) holdWrites(t *testing.T, name string, floor uint64) forcedorder.Held {
	t.Helper()
	return r.HoldWrites(t, r.conn, testnats.WritePreIO, Stream, name, floor)
}

func (r *forcedRig) awaitNewerWrites(t *testing.T, mark int, stores []forcedorder.Store) {
	t.Helper()
	r.AwaitNewerWrites(t, mark, Stream, stores)
}

// restart restarts the rig's servers (forcedorder's Restart) and waits until the build's two
// clients, the stream's owner and the session consumers, have each come back from it (cameBack).
// The restart drops their connections, and the bus refuses a publish while its connection
// reconnects (ReconnectBufSize -1, connect.go), so a row's next call on either would race the
// reconnect. Each client's connection and its reconnect count are read before the servers stop:
// the client's own flag (Client.Connected) follows the connection's events through callbacks that
// nats.go runs later, so it can still read connected while the connection reconnects.
func (r *forcedRig) restart(t *testing.T) {
	t.Helper()
	owner, consumers := r.owner.watchConnection(), r.consumers.client.watchConnection()
	r.conn = r.Restart(t, Stream)
	testwait.Until(t, "the stream's owner and the session consumers to come back from the restart", func() (string, bool) {
		ownerRead, ownerBack := cameBack(owner)
		consumersRead, consumersBack := cameBack(consumers)
		return "the owner: " + ownerRead + "; the session consumers: " + consumersRead, ownerBack && consumersBack
	})
}

// cameBack reports whether the client w watches has come back from a restart that began after w
// was taken, read from the connection itself: the client's connection is connected, and it is
// either another connection than w's, which the client dialled in its place, or w's own after a
// reconnect in place, which moves its reconnect count (as connWatch.lostRequest tells the two
// apart). It also says what it read.
func cameBack(w connWatch) (string, bool) {
	now := w.client.Connection()
	switch {
	case now == nil:
		return "no connection", false
	case now != w.conn:
		return fmt.Sprintf("a connection in place of the one before the restart, %s", now.Status()), now.IsConnected()
	}
	reconnects := now.Stats().Reconnects
	return fmt.Sprintf("the connection it had, %s, reconnected %d times, %d before the restart", now.Status(), reconnects, w.reconnects),
		reconnects > w.reconnects && now.IsConnected()
}

// publish stores n messages on subject and answers their stream sequences. A publish no server
// answers is sent again until one does, within the time left to the shared wait's give-up: after a
// restart (forcedorder's Restart waits until the stream and its consumers answer on a connection of
// its own) the owner's connection can still reach a member that holds no interest in the stream's
// subjects yet, which answers no responders, and on a loaded machine past nats.go's two retries at
// 250 ms ("nats: no response from stream"). A publish no server answered was stored by none, so the
// sequences are the stream's own. Under -timeout 0, whose waits have no end, a day stands for none.
func (r *forcedRig) publish(t *testing.T, subject string, n int) []uint64 {
	t.Helper()
	wait := 24 * time.Hour
	if end, bounded := testwait.GiveUpAt(t); bounded {
		wait = time.Until(end)
	}
	seqs := make([]uint64, n)
	for i := range seqs {
		ack, err := r.owner.JS().Publish(subject, fmt.Appendf(nil, "m%d", i+1),
			natsgo.AckWait(wait), natsgo.RetryAttempts(-1), natsgo.RetryWait(100*time.Millisecond))
		if err != nil {
			t.Fatalf("publish message %d: %v", i+1, err)
		}
		seqs[i] = ack.Sequence
	}
	return seqs
}

// delivered reads what a pull of the consumer delivers, acking each, until it has every one of
// until or forcedWindow passes from the read's start, and answers the stream sequences, sorted and
// once each. It is deliveredAfter for a row that leaves no message pending before its read, which
// passes no moment to measure the ack wait from.
func delivered(t *testing.T, until []uint64, pull func(context.Context) (*SessionPull, error)) []uint64 {
	t.Helper()
	return deliveredAfter(t, time.Time{}, until, pull)
}

// deliveredAfter is delivered for a row whose setup left messages pending on a consumer, pending
// since a delivery at or after pending (heldSession.pulledAt). pull starts a pull. A pull that
// ends early because a connection event lost its request (ErrSessionPullReconnected: a connection
// the restart replaced), because its next request was sent while the connection reconnected
// (ErrReconnecting), or because no server answered that request (ErrSessionConsumerNotFound:
// after a 409 leadership change the pull asks again at once, which can reach the client's server
// before the new leader's pull subscription does) is started again, once the consumer can be
// pulled on its connection again (forcedPull); a consumer that is really gone starts no pull, and
// the comparison of what arrived reports its loss. A pull that ends any other way fails t with
// its error, so that loss is reported where it happened.
//
// The window begins once the first pull has started, and that start waits to the shared wait's
// give-up (testwait.Context): a row proves that its window begins at the first pull, not that the
// consumer is led within a span, and the holds these rows force can keep a loaded runner minutes.
//
// The read must still end before the server delivers a pending message again, or it takes the
// message the loss took and the row passes on the defect it exists to fail. Under that defect the
// replacement consumer loads the predecessor's pending list with the predecessor's timestamps
// (nats-server v2.15.1 consumer.go:3441-3462), and checkPending (:6116) sends such a message
// again once its ack wait has passed on that timestamp, whether or not anything pulled the
// replacement. Every one of those timestamps is at or after pending, since the server stamps a
// delivery only once the pull request has reached it, and a timestamp the file store wrote back
// is at most forcedStoredSecond early, the second it rounds down to. So the read ends by
// pending plus SessionConsumerAckWait less forcedStoredSecond, and a read that cannot have its
// whole window before then judges nothing: the row fails as unknown, naming the setup, rather
// than reading a redelivery as the delivery.
func deliveredAfter(t *testing.T, pending time.Time, until []uint64, pull func(context.Context) (*SessionPull, error)) []uint64 {
	t.Helper()
	p, err := pull(testwait.Context(t))
	if err != nil {
		t.Logf("the first pull did not start before the shared wait's give-up: %v", err)
		p = nil
	}
	// One deadline decides the read: the moment it is taken plus the window, checked against the
	// cutoff and then given to the context, so nothing happens between the check and the bound. A
	// message is counted only while the deadline is still ahead, since a pull hands back what it
	// holds before it reads its context (SessionPull.take) and a descheduled reader can take one
	// after the deadline passed; a message read past it is dropped, and the row then fails on the
	// sequences it is missing rather than on a redelivery it counted.
	// No shared wait: the read's own window (forcedWindow), which the row's judgement is made over.
	end := time.Now().Add(forcedWindow)
	if !pending.IsZero() {
		cutoff := pending.Add(SessionConsumerAckWait - forcedStoredSecond)
		if !end.Add(forcedStoredSecond).Before(cutoff) {
			t.Fatalf("UNKNOWN: %s (nats-server %s): the setup outlasted the ack wait: %s of the consumers' %s is left since the predecessor's delivery, less than the %s window this read needs and the second its own timer may fire late, so a message the server sends again would read as one this consumer delivered and the row can judge nothing",
				t.Name(), natsserver.VERSION, time.Until(cutoff).Round(time.Millisecond), SessionConsumerAckWait, forcedWindow)
		}
	}
	// No shared wait: the read's own window (forcedWindow) is part of what the rows prove.
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	var seqs []uint64
	complete := func() bool {
		for _, seq := range until {
			if !slices.Contains(seqs, seq) {
				return false
			}
		}
		return true
	}
	for ctx.Err() == nil && !complete() {
		if p == nil {
			if p, err = pull(ctx); err != nil {
				p = nil
				time.Sleep(100 * time.Millisecond)
				continue
			}
		}
		for !complete() {
			msg, err := p.Next(ctx)
			if err != nil {
				if ctx.Err() == nil && !startedAgain(err) {
					p.Stop()
					t.Fatalf("%s (nats-server %s): the pull of %s ended: %v (delivered %v of %v)", t.Name(), natsserver.VERSION, p.name, err, seqs, until)
				}
				break
			}
			if time.Now().After(end) {
				t.Logf("%s: a message of %s arrived after the read's deadline and is left out: it can be one the server sent again", t.Name(), p.name)
				break
			}
			seqs = append(seqs, msg.StreamSeq)
			_ = msg.Ack()
		}
		p.Stop()
		p = nil
	}
	if p != nil {
		p.Stop()
	}
	slices.Sort(seqs)
	return slices.Compact(seqs)
}

// startedAgain reports whether a pull that ended with err is one delivered starts again: a
// connection event lost its request, its next request was sent while the connection reconnected,
// or no server answered that request.
func startedAgain(err error) bool {
	return errors.Is(err, ErrSessionPullReconnected) || errors.Is(err, ErrReconnecting) ||
		errors.Is(err, ErrSessionConsumerNotFound)
}

// requireDelivered fails t unless got is exactly want.
func requireDelivered(t *testing.T, got, want []uint64, what string) {
	t.Helper()
	if len(want) == 0 {
		t.Fatalf("%s: the expected message set is empty, so the row judges nothing", what)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s delivered %v; want every message it was created to deliver, %v", what, got, want)
	}
}

// pullReadiness is one read of a pull's readiness (pullReady): the server the pull's connection is
// on, the leader the consumer's info names, whether that server holds the consumer's exact pull
// subscription, and the read's error.
type pullReadiness struct {
	Server string
	Leader string
	Exact  bool
	Err    error
}

// pullReady reads once whether a pull of the consumer read answers, on connection c, can be served:
// the consumer answers led (consumerLed), and the server c is on holds the consumer's exact pull
// subscription subject (testnats.HasExactSubscription). The leader subscribes to the pull subject
// on its own server, and another member learns of that subscription over its route, which can come
// after the info names the leader. The $JS.API.> service-import wildcard matches the pull subject
// on every member but serves no pull, so generic interest is no readiness, and a pull sent before
// the routed subscription arrives is answered "no responders"
// (TestForcedOrderAPullWaitsForItsConsumersExactPullSubscription). The read of the info is sent
// again while the server leaves it unanswered (testnats.ReadAgain): nats-server v2.15.1 answers a
// CONSUMER.INFO from no member while a new consumer's group elects its leader, and nats.go sends a
// request once, so one send bound to the whole of ctx could wait out ctx with the consumer led.
func pullReady(t *testing.T, ctx context.Context, reads *testnats.ReadLimit, c *natsgo.Conn, subject string, read func(context.Context) (*jetstream.ConsumerInfo, error)) (pullReadiness, bool) {
	t.Helper()
	var reading pullReadiness
	info, err := testnats.ReadAgain(ctx, reads, read)
	if reading.Err = err; c == nil || err != nil {
		return reading, false
	}
	reading.Server = c.ConnectedServerName()
	if info.Cluster != nil {
		reading.Leader = info.Cluster.Leader
	}
	if consumerLed(c, info) && c.IsConnected() {
		reading.Exact = testnats.HasExactSubscription(t, c, subject)
	}
	return reading, reading.Exact
}

// awaitPullReady waits within ctx until a pull of consumer name on the connection conn answers can
// be served (pullReady), and returns an error naming what it last read once ctx ends: forcedPull's
// caller reads that error rather than failing the test.
func awaitPullReady(t *testing.T, ctx context.Context, conn func() *natsgo.Conn, name string, read func(context.Context) (*jetstream.ConsumerInfo, error)) error {
	t.Helper()
	subject := consumerAPI("MSG.NEXT", name)
	reads := testnats.NewReadLimit()
	for {
		reading, ready := pullReady(t, ctx, reads, conn(), subject, read)
		if ready {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s (nats-server %s): consumer %s was not led with the exact subscription of %s on the pull's server: %w (last read: %+v)",
				t.Name(), natsserver.VERSION, name, subject, ctx.Err(), reading)
		// No shared wait: the pace between two reads of a consumer's readiness, inside a wait ctx bounds.
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// sameNameControl is every family-1 row's control: a raw consumer whose write of its 21st ack is
// held on every host, a delete and a create of the same name at the same start, the held writes
// released after the new consumer's own, and a restart. The new consumer must lose the messages the
// old one had acked (the measured M4): otherwise this topology does not reproduce the collision,
// and no row's pass means anything. Each of its fetches starts once the consumer can be pulled on
// the rig's connection (controlConsumer) and fails on its batch's error, and its read after the
// restart must deliver something, so neither a fetch the server refused nor one that drew nothing
// can pass for the loss. Its read after the restart ends once the consumer's leader reports that
// it has delivered and had acked every message published (drained), or when forcedWindow passes.
// Its consumer's first create and its delete go through a legacy context that takes
// testnats.MaxWait as the control starts, and its DoubleAck through the JetStream context
// controlConsumer opens, which takes testnats.RequestTimeout: each is the span left, when it is
// read, to the end of a wait on the server's own fact, not a span of the control's own, which a
// loaded runner can outlast with nothing wrong. A request made later can wait past that end by the
// time the steps before it took, and when that passes the binary's deadline go test's own timeout
// ends it first. Its re-creation is sent again with each send bounded by testnats' read wait
// (testnats.AwaitReply).
func (r *forcedRig) sameNameControl(t *testing.T) {
	t.Helper()
	const session = "ses_forced_control"
	name := "s-" + session
	subject := contracts.LegacyAgentSubject(session)
	seqs := r.publish(t, subject, forcedMessages)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	config := &natsgo.ConsumerConfig{Durable: name, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Minute,
		DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: seqs[0]}
	if _, err := js.AddConsumer(Stream, config); err != nil {
		t.Fatalf("control: create %s: %v", name, err)
	}
	consumer := r.controlConsumer(t, name)
	fetchEnd := time.Now().Add(testwait.PastTheRun)
	if end, bounded := testwait.GiveUpAt(t); bounded {
		fetchEnd = end
	}
	// The acks of the fetched messages set the measurement up too, so each waits until the
	// deadline of testnats.Context, the end of a wait on the server's own fact (testDeadline).
	ackCtx := testnats.Context(t)
	fetchAck := func(n int) {
		// The fetch sets the control's measurement up; it is no part of what the control proves,
		// so it waits to the shared wait's give-up rather than a span of its own.
		batch, err := consumer.Fetch(n, jetstream.FetchMaxWait(time.Until(fetchEnd)))
		if err != nil {
			t.Fatalf("control: %s (nats-server %s): fetch %d of %s: %v", t.Name(), natsserver.VERSION, n, name, err)
		}
		var msgs []jetstream.Msg
		for msg := range batch.Messages() {
			msgs = append(msgs, msg)
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("control: %s (nats-server %s): fetch %d of %s batch: %v (delivered %d)", t.Name(), natsserver.VERSION, n, name, err, len(msgs))
		}
		if len(msgs) != n {
			t.Fatalf("control: fetch %d of %s delivered %d", n, name, len(msgs))
		}
		for _, msg := range msgs {
			if err := msg.DoubleAck(ackCtx); err != nil {
				t.Fatalf("control: ack: %v", err)
			}
		}
	}
	fetchAck(forcedAcked)
	r.awaitStoredFloor(t, name, seqs[forcedAcked-1])
	held := r.holdWrites(t, name, seqs[forcedAcked])
	fetchAck(1)
	held.Reached(t)
	mark := r.Hooks.Mark()
	if err := js.DeleteConsumer(Stream, name); err != nil {
		t.Fatalf("control: delete %s: %v", name, err)
	}
	// On a cluster, no member answers the consumer read AddConsumer sends before its create until
	// the meta leader has applied the delete, and nats.go sends that read once
	// (docs/testing/a-request-after-a-delete-on-a-cluster.md), so the create is sent again while no
	// server answers it.
	if err := testnats.AwaitReply(t, "control: create "+name+" again", func(wait time.Duration) error {
		_, err := js.AddConsumer(Stream, config, natsgo.MaxWait(wait))
		return err
	}); err != nil {
		t.Fatalf("control: create %s again: %v", name, err)
	}
	r.awaitNewerWrites(t, mark, held.Stores)
	r.ReleaseAndLand(t, held)
	r.restart(t)
	if js, err = r.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	consumer = r.controlConsumer(t, name)
	var got []uint64
	// No shared wait: the control's own window (forcedWindow), the same one the measured row reads over.
	deadline := time.Now().Add(forcedWindow)
	reads := testnats.NewReadLimit()
	for time.Now().Before(deadline) {
		batch, err := consumer.Fetch(forcedMessages, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatalf("control: %s (nats-server %s): fetch %s after the restart: %v (delivered %v)", t.Name(), natsserver.VERSION, name, err, got)
		}
		for msg := range batch.Messages() {
			if meta, err := msg.Metadata(); err == nil {
				got = append(got, meta.Sequence.Stream)
			}
			_ = msg.Ack()
		}
		if err := batch.Error(); errors.Is(err, jetstream.ErrConsumerLeadershipChanged) {
			// The leader that took the request is gone: pull from the new one once a pull of it
			// can be served on the rig's connection.
			consumer = r.controlConsumer(t, name)
			continue
		} else if err != nil {
			t.Fatalf("control: %s (nats-server %s): fetch %s after the restart batch: %v (delivered %v)", t.Name(), natsserver.VERSION, name, err, got)
		}
		if drained(js, name, seqs[len(seqs)-1], r.Cluster != nil, reads, deadline) {
			break
		}
	}
	slices.Sort(got)
	got = slices.Compact(got)
	if len(got) == 0 {
		t.Fatalf("control: %s (nats-server %s): the same-name re-creation delivered nothing within %s after the restart, so it shows no loss", t.Name(), natsserver.VERSION, forcedWindow)
	}
	if slices.Contains(got, seqs[0]) {
		t.Fatalf("control: the same-name re-creation delivered %v after the restart, its first message included: the held write did not reach it, so this topology does not reproduce the collision", got)
	}
	t.Logf("control: the same-name re-creation delivered %v after the restart, losing %d..%d as measured", got, seqs[0], seqs[forcedAcked])
}

// controlConsumer is consumer name of Stream on the rig's own connection, once a pull of it there
// can be served (pullReady). The control fails the test when it cannot, so the wait's one bound is
// the test's own deadline (testwait.Until). Its JetStream context takes testnats.RequestTimeout, so
// the control's DoubleAck, made with no deadline of its own, waits the span left, as the context
// opens, to the end of a wait on the server's own fact, not nats.go's five seconds.
func (r *forcedRig) controlConsumer(t *testing.T, name string) jetstream.Consumer {
	t.Helper()
	js, err := jetstream.New(r.conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	reads := testnats.NewReadLimit()
	subject := consumerAPI("MSG.NEXT", name)
	var consumer jetstream.Consumer
	read := func(ctx context.Context) (*jetstream.ConsumerInfo, error) {
		c, err := js.Consumer(ctx, Stream, name)
		if err != nil {
			return nil, err
		}
		consumer = c
		return c.CachedInfo(), nil
	}
	what := fmt.Sprintf("control: %s (nats-server %s): consumer %s led, and the exact subscription of %s on the rig's server",
		t.Name(), natsserver.VERSION, name, subject)
	testwait.Until(t, what, func() (pullReadiness, bool) {
		return pullReady(t, ctx, reads, r.conn, subject, read)
	})
	return consumer
}

// drained reports whether consumer name of Stream has delivered every message up to last, the last
// one published on its subject, and holds none of them for another delivery, as its own state
// reports: its delivered and ack-floor stream sequences have reached last, nothing past what it
// delivered is pending (NumPending), and nothing it delivered awaits an ack (NumAckPending). The
// server redelivers only a message the consumer holds as pending, and delivers a new one only past
// its delivered sequence, so with nothing published after last such a consumer delivers nothing
// more, and a read that has acked every message it got has read all it will deliver. On a cluster
// the info must name the consumer's leader: a member that has not created the consumer's Raft group
// yet answers the info from its assignment alone, with no cluster information and every count and
// sequence 0 (nats-server v2.15.1 jetstream_api.go:5685-5701), which is no state of the consumer's.
// Its read is one send, bounded by reads' run (testnats.ReadWithin) as well as by deadline: a send
// the server leaves unanswered reports nothing at the end of that bound, and the read goes on
// fetching rather than waiting out the rest of the window with its fetches stopped.
func drained(js natsgo.JetStreamContext, name string, last uint64, clustered bool, reads *testnats.ReadLimit, deadline time.Time) bool {
	// No shared wait: deadline is the caller's read window (forcedWindow), part of what the rows prove.
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	info, err := testnats.ReadWithin(ctx, reads, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
		return js.ConsumerInfo(Stream, name, natsgo.Context(ctx))
	})
	if err != nil || clustered && (info.Cluster == nil || info.Cluster.Leader == "") {
		return false
	}
	return info.Delivered.Stream >= last && info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
}

// heldSession is a session's consumer, made by the build under test, that has delivered every one of
// its forcedMessages and acked forcedAcked, with the write of its next ack held on every host.
type heldSession struct {
	id, agent string
	seqs      []uint64
	start     SessionConsumerStart
	name      string
	held      forcedorder.Held
	// pulledAt is read right before the pull that takes the session's messages, so it is at or
	// before every pending timestamp the server then stamps (deliveredAfter).
	pulledAt time.Time
}

// heldSession makes id's consumer through the build under test, has it deliver every one of its
// forcedMessages, acks forcedAcked of them, and holds the write of its next ack on every host. Its
// registration and its pull are made under the shared wait's context (testwait.Context), not under
// a bound the code under them arms for a caller with no deadline, the fresh mode's five-second
// selection store read among them, nor under forcedLed, which forcedPull gives a context with
// none: none of these steps is a row's subject, and a loaded runner can outlast either bound with
// nothing wrong. A call that sent nothing because the session consumers' client read its connection
// down (connForRequest), which a loaded runner can read for a connection that is up, is made again
// once the connection is back (madeAgainOnceBack).
func (r *forcedRig) heldSession(t *testing.T, id string) *heldSession {
	t.Helper()
	ctx := testwait.Context(t)
	s := &heldSession{id: id, agent: contracts.LegacyAgentSubject(id)}
	s.seqs = r.publish(t, s.agent, forcedMessages)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = r.consumers.Ensure(ctx, id, []string{s.agent}, s.seqs[0])
		return err
	}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	s.start, s.name = start, forcedName(start, id)
	s.pulledAt = time.Now()
	pull, err := forcedPull(t, ctx, r.consumers, start, id)
	if err != nil {
		t.Fatalf("pull %s: %v", s.name, err)
	}
	var msgs []SessionMessage
	for range forcedMessages {
		msgs = append(msgs, next(t, pull))
	}
	for _, msg := range msgs[:forcedAcked] {
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	r.awaitStoredFloor(t, s.name, s.seqs[forcedAcked-1])
	s.held = r.holdWrites(t, s.name, s.seqs[forcedAcked])
	if err := msgs[forcedAcked].Ack(); err != nil {
		t.Fatal(err)
	}
	s.held.Reached(t)
	pull.Stop()
	return s
}

// restartUnder runs the relay's restart of s while the replacement is held at point on every host,
// releases the predecessor's held writes first and the replacement's after them, and answers the
// restart, retried once as the relay retries a failed restart. Each restart is made under the
// shared wait's context (testwait.Context), and made again once the connection is back where it
// sent nothing because the session consumers' client read its connection down (connForRequest,
// madeAgainOnceBack), as the relay makes it: a restart that sent nothing created nothing, so no
// replacement would reach the hold. The answer of the first is waited for through the shared wait
// (testwait.Receive), not within a span of the row's own: a restart the released holds let answer
// late on a loaded runner is answered, and one that never answers fails the row, naming it.
func (r *forcedRig) restartUnder(t *testing.T, point testnats.Point, s *heldSession) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	held := r.HoldNewer(point, Stream, s.held.Stores)
	type answer struct {
		start SessionConsumerStart
		err   error
	}
	restart := func() (start SessionConsumerStart, err error) {
		err = madeAgainOnceBack(ctx, func() (err error) {
			start, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
			return err
		})
		return start, err
	}
	done := make(chan answer, 1)
	go func() {
		start, err := restart()
		done <- answer{start, err}
	}()
	for _, hold := range held {
		t.Logf("held the replacement at %s: %s", point, hold.Reached(t))
	}
	r.ReleaseAndLand(t, s.held)
	for _, hold := range held {
		hold.Release()
	}
	a := testwait.Receive(t, "the restart's answer once the replacement's held writes were released", done)
	if a.err == nil {
		return a.start
	}
	t.Logf("the restart answered %v; the relay retries it", a.err)
	restarted, err := restart()
	if err != nil {
		t.Fatalf("the retried restart: %v", err)
	}
	return restarted
}

// The create-error order (10012): the predecessor's write is held before its I/O, the
// replacement's creation write is held before its rename, then the predecessor's write is released
// into the directory and the replacement's rename after it. Of the same name, the replacement's
// create fails or keeps the predecessor's state; of a fresh name, the two writes touch different
// files. Every other row holds the predecessor's write before its I/O only: held before its rename,
// it does not land in a replacement of the same name, since the delete removes the temporary file
// with the consumer's directory and the rename answers ENOENT (measured on nats-server v2.15.1), so
// the rename hold is the replacement's own write's, here. The replacement must deliver every
// message after the predecessor's floor.
func TestForcedOrderARelayRestartInTheCreateErrorOrderDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites,
	// HoldNewer).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		if ok, why := testnats.WritePreRename.Exists(); !ok {
			t.Skipf("nats-server %s has no %s, so no create-error order: %s", natsserver.VERSION, testnats.WritePreRename, why)
		}
		s := r.heldSession(t, "ses_forced_create_error")
		restarted := r.restartUnder(t, testnats.WritePreRename, s)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) {
			return forcedPull(t, ctx, r.consumers, restarted, s.id)
		})
		requireDelivered(t, got, want, "the restarted consumer")
	})
}

// The relay restart of a consumer with messages awaiting an ack (RestartAtFloor) replaces it at
// the sequence after its floor. The held write of the predecessor's last ack must not reach the
// replacement, which must deliver every message after that floor again.
func TestForcedOrderARelayRestartUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_restart")
		mark := r.Hooks.Mark()
		ctx := testwait.Context(t)
		var restarted SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			restarted, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
			return err
		}); err != nil {
			t.Fatalf("restart: %v", err)
		}
		if restarted.StartSeq != s.seqs[forcedAcked+1] {
			t.Fatalf("the restart starts at %d, want %d", restarted.StartSeq, s.seqs[forcedAcked+1])
		}
		r.awaitNewerWrites(t, mark, s.held.Stores)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) {
			return forcedPull(t, ctx, r.consumers, restarted, s.id)
		})
		requireDelivered(t, got, want, "the restarted consumer")
	})
}

// The predecessor's held write released after the replacement's store is made and before it loads
// any state (store.create): the replacement must load nothing of the predecessor's.
func TestForcedOrderARelayRestartWhoseReplacementLoadsAfterTheHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites,
	// HoldNewer).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_adopt")
		restarted := r.restartUnder(t, testnats.StoreCreate, s)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) {
			return forcedPull(t, ctx, r.consumers, restarted, s.id)
		})
		requireDelivered(t, got, want, "the restarted consumer")
	})
}

// A registration after a delete (a deregistration's, the sweep's or the reaper's, which all reach
// SessionConsumers.Delete) creates the session's consumer again at the floor the delete recorded.
// The held write of the deleted consumer's last ack must not reach it.
func TestForcedOrderARegistrationAfterADeleteUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_reregister")
		ctx := testwait.Context(t)
		var floor uint64
		if err := madeAgainOnceBack(ctx, func() (err error) {
			floor, err = r.consumers.Delete(ctx, s.id, nil)
			return err
		}); err != nil || floor != s.seqs[forcedAcked] {
			t.Fatalf("Delete = %d, %v; want the floor %d", floor, err, s.seqs[forcedAcked])
		}
		mark := r.Hooks.Mark()
		var again SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			again, err = r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
			return err
		}); err != nil {
			t.Fatalf("register again: %v", err)
		}
		if again.StartSeq != s.seqs[forcedAcked+1] {
			t.Fatalf("the registration after the delete starts at %d, want %d", again.StartSeq, s.seqs[forcedAcked+1])
		}
		r.awaitNewerWrites(t, mark, s.held.Stores)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
		requireDelivered(t, got, want, "the consumer registered after the delete")
	})
}

// A registration after the server removed the session's consumer (an inactivity removal, played by
// a raw delete of that consumer, which forcedorder's RemoveFromOutside confirms the cluster has
// applied) creates it again at the start the session's own position proves. The removed consumer's
// held write must not reach the new one.
func TestForcedOrderARegistrationAfterAnOutsideRemovalUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_removed")
		r.RemoveFromOutside(t, r.conn, Stream, s.name)
		mark := r.Hooks.Mark()
		ctx := testwait.Context(t)
		var again SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			again, err = r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
			return err
		}); err != nil {
			t.Fatalf("register again: %v", err)
		}
		r.awaitNewerWrites(t, mark, s.held.Stores)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		var want []uint64
		for _, seq := range s.seqs {
			if seq >= again.StartSeq {
				want = append(want, seq)
			}
		}
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
		requireDelivered(t, got, want, "the consumer registered after the removal")
	})
}

// The outside-removal row's own order, forced on an R1 cluster
// (forcedorder.Servers.HoldTheMetaLeaderBeforeTheRemoval): until the meta leader applies the
// removal no member answers a read of the consumer, and the registration's read of its current,
// which consumernames sends once, waits out the whole request bound (storedMessageWait). The
// registration after the removal (forcedorder.Servers.RemoveFromOutside) must be answered with a new
// consumer. A removal that does not wait for the meta leader to apply it fails here every time, with
// the row's own error. The removal waits for the meta leader to apply it before the registration
// is sent, so a registration that passes reads an answered consumer and waits out no bound; its
// calls are made under the shared wait's context (testwait.Context), and made again once the
// connection is back where they sent nothing (madeAgainOnceBack). Under a removal that does not
// wait, the registration's read is sent and never answered, so it still fails the row, at the
// shared wait's end rather than at the request's own.
func TestForcedOrderARegistrationAfterAnOutsideRemovalReadsTheConsumerOnceTheMetaLeaderAppliedTheRemoval(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds the meta leader at that hook's MetaApply.
	skipOnARefusedServer(t)
	r := newForcedRig(t, forcedorder.Topologies[1])
	ctx := testwait.Context(t)
	const id = "ses_forced_removal_applied"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, 1)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
		return err
	}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	meta, reads := r.HoldTheMetaLeaderBeforeTheRemoval(t, r.conn, Stream, start.Name)
	r.RemoveFromOutside(t, r.conn, Stream, start.Name)
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = r.consumers.Ensure(ctx, id, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("register again: %v", err)
	}
	if again.Name == start.Name {
		t.Fatalf("the registration after the removal answered the removed consumer %s", start.Name)
	}
	if !meta.Released() {
		t.Fatalf("control: the meta leader's API worker took %d reads of %s and its meta layer is still held: the removal was applied before the order this row forces", reads(), start.Name)
	}
	t.Logf("the meta leader's meta layer was let go at its API worker's second read of %s, of %d in all with the registration's; the registration created %s", start.Name, reads(), again.Name)
}

// A→B→C: the first predecessor's write is held across two replacements, and released only once
// the third consumer stands; it must reach neither replacement.
func TestForcedOrderAReplacementOfAReplacementUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_abc")
		ctx := testwait.Context(t)
		var b SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			b, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
			return err
		}); err != nil {
			t.Fatalf("the first restart: %v", err)
		}
		pull, err := forcedPull(t, ctx, r.consumers, b, s.id)
		if err != nil {
			t.Fatal(err)
		}
		for range forcedMessages - forcedAcked - 1 {
			next(t, pull)
		}
		pull.Stop()
		waitForAckPending(t, r.consumers, s.id, forcedMessages-forcedAcked-1)
		storesB := r.stores(t, forcedName(b, s.id))
		mark := r.Hooks.Mark()
		var c SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			c, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
			return err
		}); err != nil {
			t.Fatalf("the second restart: %v", err)
		}
		r.awaitNewerWrites(t, mark, storesB)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, c, s.id) })
		requireDelivered(t, got, want, "the third consumer")
	})
}
