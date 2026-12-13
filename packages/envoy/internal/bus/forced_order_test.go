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

	"github.com/sjawhar/envoy/internal/clock"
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
	markers   map[uint64]bool
	// applied runs makeSelection's barrier directly unless a row wraps it to prove its wait.
	applied func(testing.TB, func(testing.TB))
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
	r := &forcedRig{
		Servers: forcedorder.Start(t, topo),
		applied: func(t testing.TB, barrier func(testing.TB)) { barrier(t) },
	}
	for _, srv := range r.Servers.Servers {
		r.urls = append(r.urls, srv.URL())
	}
	owner, err := ConnectOwningStream(r.urls, answered(t, append([]ConnectOption{WithReplicas(topo.Replicas)}, ownerOptions...)...)...)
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
		r.applied(t, func(t testing.TB) {
			r.Cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, forcedSelectionStream)
		})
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
	// Restart proves readiness on its own connection, not the owner's, which has no
	// reconnect publish buffer. Wait for the connection the next publish actually uses.
	if err := r.owner.ensureConnWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the stream's owner to reconnect after the restart: %v", err)
	}
	testwait.Until(t, "the stream's owner and the session consumers to come back from the restart", func() (string, bool) {
		ownerRead, ownerBack := cameBack(owner)
		consumersRead, consumersBack := cameBack(consumers)
		return "the owner: " + ownerRead + "; the session consumers: " + consumersRead, ownerBack && consumersBack
	})
	// Restart waits for the notification stream, not the selection bucket. Restore
	// makeSelection's applied-and-led precondition before the next session call reads it.
	if r.Cluster != nil {
		r.Cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, forcedSelectionStream)
	}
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

// infoSend makes one INFO send, which waits at most wait inside ctx. An INFO sent across a
// consumer's election can draw no answer, so an unanswered send ends alone and the shared wait that
// calls infoSend reads again, while ctx keeps its give-up. A send whose wait or ctx had ended when
// it returned reports that end in place of its answer, which cannot then be told from one that
// came too late.
func infoSend[T any](ctx context.Context, wait time.Duration, send func(context.Context) (T, error)) (T, error) {
	attempt, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	answer, err := send(attempt)
	// ctx is read first: its cancellation reaches attempt only after ctx itself has ended.
	if ended := ctx.Err(); ended != nil {
		err = ended
	} else if ended := attempt.Err(); ended != nil {
		err = ended
	}
	return answer, err
}

// publish stores n messages on subject and answers their stream sequences. A publish no server
// answers is sent again until one does, with sends and retries ending at the test's shared give-up
// (testwait.Context): after a restart (forcedorder's Restart
// waits until the stream and its consumers answer on a connection of its own) the owner's
// connection can still reach a member that holds no interest in the stream's subjects yet, which
// answers no responders, and on a loaded machine past nats.go's two retries at 250 ms ("nats: no
// response from stream": TestForcedOrderARelayRestartUnderAHeldWriteDeliversEveryRequestedMessage/R3
// at load 1,600, its first publish after the same-name control's restart). A publish no server
// answered was stored by none, so the sequences are the stream's own.
func (r *forcedRig) publish(t *testing.T, subject string, n int) []uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	seqs := make([]uint64, n)
	for i := range seqs {
		ack, err := r.owner.JS().Publish(subject, fmt.Appendf(nil, "m%d", i+1),
			natsgo.Context(ctx), natsgo.RetryAttempts(-1), natsgo.RetryWait(100*time.Millisecond))
		if err != nil {
			t.Fatalf("publish message %d: %v", i+1, err)
		}
		seqs[i] = ack.Sequence
	}
	return seqs
}

// deliveryMarker stores a later message on the session's own subject. Keep every marker's
// sequence: a later registration may start before an earlier marker, which is still no fixture
// message and must not enter either an exact delivery set or a subset comparison.
func (r *forcedRig) deliveryMarker(t *testing.T, subject string) uint64 {
	t.Helper()
	marker := r.publish(t, subject, 1)[0]
	if r.markers == nil {
		r.markers = make(map[uint64]bool)
	}
	r.markers[marker] = true
	return marker
}

// delivered reads through a later stored marker on subject, acknowledging each delivery and
// returning the non-marker sequences sorted and deduplicated. NATS consumes matching stored
// messages in sequence order (consumer.getNextMsg); a message the held state marked pending
// cannot return ahead of the marker on the ack timer, which forcedProcess puts past the binary's
// deadline. Seeing the marker therefore closes the set without a delivery window. A pull that
// ends early, for example on a connection the restart replaced, is started again.
func delivered(t *testing.T, r *forcedRig, subject string, pull func(context.Context) (*SessionPull, error)) []uint64 {
	t.Helper()
	marker := r.deliveryMarker(t, subject)
	ctx := testwait.Context(t)
	var p *SessionPull
	defer func() {
		if p != nil {
			p.Stop()
		}
	}()
	var seqs []uint64
	testwait.Until(t, fmt.Sprintf("the delivery marker at %d on %s", marker, subject), func() (string, bool) {
		var err error
		if p == nil {
			p, err = pull(ctx)
			if err != nil {
				p = nil
				return fmt.Sprintf("start pull: %v; delivered %v", err, seqs), false
			}
		}
		msg, err := p.Next(ctx)
		if err != nil {
			p.Stop()
			p = nil
			return fmt.Sprintf("read pull: %v; delivered %v", err, seqs), false
		}
		_ = msg.Ack()
		if !r.markers[msg.StreamSeq] {
			seqs = append(seqs, msg.StreamSeq)
		}
		return fmt.Sprintf("sequence %d; delivered %v", msg.StreamSeq, seqs), msg.StreamSeq == marker
	})
	slices.Sort(seqs)
	return slices.Compact(seqs)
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

// sameNameControl is every family-1 row's control: a raw consumer whose write of its 21st ack is
// held on every host, a delete and a create of the same name at the same start, the held writes
// released after the new consumer's own, and a restart. The new consumer must lose the messages the
// old one had acked (the measured M4): otherwise this topology does not reproduce the collision,
// and no row's pass means anything. A later stored marker closes the delivery set; the leader's
// drained state then confirms every message through that marker was acknowledged.
func (r *forcedRig) sameNameControl(t *testing.T) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	const session = "ses_forced_control"
	name := "s-" + session
	subject := contracts.LegacyAgentSubject(session)
	seqs := r.publish(t, subject, forcedMessages)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	config := &natsgo.ConsumerConfig{Durable: name, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy, AckWait: pastTheDeadline(t),
		DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: seqs[0]}
	if _, err := js.AddConsumer(Stream, config, natsgo.Context(ctx)); err != nil {
		t.Fatalf("control: create %s: %v", name, err)
	}
	// Explicit INFO gives requests the shared parent and preserves this plain-pull bind's
	// active validation and subscription state. Tolerated lookup errors retry until the parent
	// ends instead of allowing the SDK's unvalidated fallback.
	bindControl := func() (*natsgo.Subscription, error) {
		var info *natsgo.ConsumerInfo
		lookupErr := testwait.Until(t, "the same-name control's INFO for "+name, func() (error, bool) {
			if err := ctx.Err(); err != nil {
				return err, true
			}
			var err error
			info, err = infoSend(ctx, 5*time.Second, func(attempt context.Context) (*natsgo.ConsumerInfo, error) {
				return js.ConsumerInfo(Stream, name, natsgo.Context(attempt))
			})
			if err := ctx.Err(); err != nil {
				return err, true
			}
			retry := err == natsgo.ErrJetStreamNotEnabled || errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)
			return err, !retry
		})
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if lookupErr != nil {
			return nil, lookupErr
		}
		if info.Config.FilterSubject != "" && info.Config.FilterSubject != subject {
			return nil, natsgo.ErrSubjectMismatch
		}
		if info.Config.DeliverSubject != "" {
			return nil, natsgo.ErrPullSubscribeToPushConsumer
		}
		if info.Config.Durable != name {
			return nil, fmt.Errorf("nats: configuration requests durable to be %v, but consumer's value is %v", name, info.Config.Durable)
		}
		opts := []natsgo.SubOpt{
			natsgo.Bind(Stream, name),
			natsgo.SkipConsumerLookup(),
			natsgo.MaxAckPending(info.Config.MaxAckPending),
			natsgo.IdleHeartbeat(info.Config.Heartbeat),
		}
		if info.Config.FlowControl {
			opts = append(opts, natsgo.EnableFlowControl())
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return js.PullSubscribe(subject, name, opts...)
	}
	fetchAck := func(n int) {
		sub, err := bindControl()
		if err != nil {
			t.Fatalf("control: bind %s: %v", name, err)
		}
		defer func() { _ = sub.Unsubscribe() }()
		msgs, err := sub.Fetch(n, natsgo.Context(ctx))
		if err != nil || len(msgs) != n {
			t.Fatalf("control: fetch %d of %s: %d, %v", n, name, len(msgs), err)
		}
		for _, msg := range msgs {
			if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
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
	if err := js.DeleteConsumer(Stream, name, natsgo.Context(ctx)); err != nil {
		t.Fatalf("control: delete %s: %v", name, err)
	}
	if _, err := js.AddConsumer(Stream, config, natsgo.Context(ctx)); err != nil {
		t.Fatalf("control: create %s again: %v", name, err)
	}
	r.awaitNewerWrites(t, mark, held.Stores)
	r.ReleaseAndLand(t, held)
	r.restart(t)
	if js, err = r.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatal(err)
	}
	sub, err := bindControl()
	if err != nil {
		t.Fatalf("control: bind %s after the restart: %v", name, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	marker := r.deliveryMarker(t, subject)
	var got []uint64
	testwait.Until(t, fmt.Sprintf("the same-name control's delivery marker at %d", marker), func() (string, bool) {
		msgs, err := sub.Fetch(1, natsgo.Context(ctx))
		if err != nil {
			return fmt.Sprintf("fetch: %v; delivered %v", err, got), false
		}
		msg := msgs[0]
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatalf("control: delivery metadata: %v", err)
		}
		_ = msg.Ack()
		seq := meta.Sequence.Stream
		if !r.markers[seq] {
			got = append(got, seq)
		}
		return fmt.Sprintf("sequence %d; delivered %v", seq, got), seq == marker
	})
	reads := testnats.NewReadLimit()
	testwait.Until(t, fmt.Sprintf("the same-name control's leader to report every message through %d acknowledged", marker), func() (string, bool) {
		complete := drained(ctx, js, name, marker, r.Cluster != nil, reads)
		return fmt.Sprintf("drained %t; delivered %v", complete, got), complete
	})
	slices.Sort(got)
	got = slices.Compact(got)
	if slices.Contains(got, seqs[0]) {
		t.Fatalf("control: the same-name re-creation delivered %v after the restart, its first message included: the held write did not reach it, so this topology does not reproduce the collision", got)
	}
	t.Logf("control: the same-name re-creation delivered %v after the restart, losing %d..%d as measured", got, seqs[0], seqs[forcedAcked])
}

// drained requires the leader's state: an unapplied assignment can answer INFO with all zeroes.
// Delivered and ack-floor sequences through last, no new messages pending and no unacknowledged
// deliveries together rule out any further delivery before another publish.
func drained(ctx context.Context, js natsgo.JetStreamContext, name string, last uint64, clustered bool, reads *testnats.ReadLimit) bool {
	if ctx.Err() != nil {
		return false
	}
	info, err := testnats.ReadWithin(ctx, reads, func(send context.Context) (*natsgo.ConsumerInfo, error) {
		return infoSend(send, 5*time.Second, func(attempt context.Context) (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(Stream, name, natsgo.Context(attempt))
		})
	})
	if ctx.Err() != nil || err != nil || clustered && (info.Cluster == nil || info.Cluster.Leader == "") {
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
}

func (r *forcedRig) heldSession(t *testing.T, id string) *heldSession {
	t.Helper()
	ctx := testwait.Context(t)
	// Ensure reads and writes the selection bucket, whose store gives a ctx that shows no deadline
	// (ctx under -timeout 0) a timeout of its own, so it takes ctx's shown view; the pull keeps ctx.
	selectionCtx, _ := clock.WithShownDeadline(ctx)
	s := &heldSession{id: id, agent: contracts.LegacyAgentSubject(id)}
	s.seqs = r.publish(t, s.agent, forcedMessages)
	start, err := r.consumers.Ensure(selectionCtx, id, []string{s.agent}, s.seqs[0])
	if err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	s.start, s.name = start, forcedName(start, id)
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
// restart, retried once as the relay retries a failed restart.
func (r *forcedRig) restartUnder(t *testing.T, point testnats.Point, s *heldSession) SessionConsumerStart {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	held := r.HoldNewer(point, Stream, s.held.Stores)
	type answer struct {
		start SessionConsumerStart
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		start, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
		done <- answer{start, err}
	}()
	for _, hold := range held {
		t.Logf("held the replacement at %s: %s", point, hold.Reached(t))
	}
	r.ReleaseAndLand(t, s.held)
	for _, hold := range held {
		hold.Release()
	}
	a := testwait.Receive(t, "the restart's answer after the replacement's release", done)
	if a.err == nil {
		return a.start
	}
	t.Logf("the restart answered %v; the relay retries it", a.err)
	restarted, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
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
		got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) {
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
		ctx, _ := clock.WithShownDeadline(testwait.Context(t))
		mark := r.Hooks.Mark()
		restarted, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
		if err != nil {
			t.Fatalf("restart: %v", err)
		}
		if restarted.StartSeq != s.seqs[forcedAcked+1] {
			t.Fatalf("the restart starts at %d, want %d", restarted.StartSeq, s.seqs[forcedAcked+1])
		}
		r.awaitNewerWrites(t, mark, s.held.Stores)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) {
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
		got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) {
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
		ctx, _ := clock.WithShownDeadline(testwait.Context(t))
		floor, err := r.consumers.Delete(ctx, s.id, nil)
		if err != nil || floor != s.seqs[forcedAcked] {
			t.Fatalf("Delete = %d, %v; want the floor %d", floor, err, s.seqs[forcedAcked])
		}
		mark := r.Hooks.Mark()
		again, err := r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
		if err != nil {
			t.Fatalf("register again: %v", err)
		}
		if again.StartSeq != s.seqs[forcedAcked+1] {
			t.Fatalf("the registration after the delete starts at %d, want %d", again.StartSeq, s.seqs[forcedAcked+1])
		}
		r.awaitNewerWrites(t, mark, s.held.Stores)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
		requireDelivered(t, got, want, "the consumer registered after the delete")
	})
}

// A registration after the server removed the session's consumer (an inactivity removal, played by
// a raw delete of that consumer) creates it again at the start the session's own position proves.
// The removed consumer's held write must not reach the new one.
func TestForcedOrderARegistrationAfterAnOutsideRemovalUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_removed")
		js, err := r.conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		ctx, _ := clock.WithShownDeadline(testwait.Context(t))
		if err := js.DeleteConsumer(Stream, s.name, natsgo.Context(ctx)); err != nil {
			t.Fatalf("remove %s from outside: %v", s.name, err)
		}
		mark := r.Hooks.Mark()
		again, err := r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
		if err != nil {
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
		got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
		requireDelivered(t, got, want, "the consumer registered after the removal")
	})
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
		// The restarts read and write the selection bucket, whose store gives a ctx that shows no
		// deadline (ctx under -timeout 0) a timeout of its own, so they take ctx's shown view; the
		// pull keeps ctx.
		selectionCtx, _ := clock.WithShownDeadline(ctx)
		b, err := r.consumers.RestartAtFloor(selectionCtx, s.id, []string{s.agent})
		if err != nil {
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
		c, err := r.consumers.RestartAtFloor(selectionCtx, s.id, []string{s.agent})
		if err != nil {
			t.Fatalf("the second restart: %v", err)
		}
		r.awaitNewerWrites(t, mark, storesB)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, c, s.id) })
		requireDelivered(t, got, want, "the third consumer")
	})
}
