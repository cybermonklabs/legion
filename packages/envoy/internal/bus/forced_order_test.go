//go:build odatrace

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/forcedorder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	forcedMessages     = 30
	forcedAcked        = 20
	forcedAckMargin    = 52 * time.Second
	forcedWindow       = SessionConsumerAckWait - forcedAckMargin
	forcedStoredSecond = time.Second
	forcedLed          = 60 * time.Second
)

type forcedTopology = forcedorder.Topology

func forEachTopology(t *testing.T, row func(t *testing.T, topo forcedTopology)) {
	t.Helper()
	skipOnARefusedServer(t)
	for _, topo := range forcedorder.Topologies {
		t.Run(topo.Name, func(t *testing.T) { row(t, topo) })
	}
}

func skipOnARefusedServer(t *testing.T) {
	t.Helper()
	refusal := natsversion.ListenerRefusal(natsserver.VERSION)
	if refusal == nil {
		return
	}
	_, uri := testnats.Start(t)
	_, err := ConnectSessionConsumers([]string{uri}, 0, nil)
	if err == nil || !strings.Contains(err.Error(), refusal.Error()) {
		t.Fatalf("nats-server %s is refused by natsversion (%v), but the session consumers connected: %v", natsserver.VERSION, refusal, err)
	}
	t.Skipf("the session consumers refuse nats-server %s, so no session consumer exists to collide: %v", natsserver.VERSION, err)
}

type forcedRig struct {
	*forcedorder.Servers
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

func startForcedRig(t *testing.T, topo forcedTopology, ownerOptions ...ConnectOption) *forcedRig {
	t.Helper()
	return startForcedRigOn(t, forcedorder.Start(t, topo), ownerOptions...)
}

func startForcedRigOn(t *testing.T, servers *forcedorder.Servers, ownerOptions ...ConnectOption) *forcedRig {
	t.Helper()
	r := &forcedRig{Servers: servers}
	for _, srv := range r.Servers.Servers {
		r.urls = append(r.urls, srv.URL())
	}
	owner, err := ConnectOwningStream(r.urls, append([]ConnectOption{WithReplicas(servers.Topology.Replicas)}, ownerOptions...)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	r.owner = owner
	r.conn = testnats.Connect(t, r.URL)
	t.Cleanup(r.conn.Close)
	return r
}

func (r *forcedRig) makeSelection(t *testing.T) {
	t.Helper()
	r.consumers = forcedSessionConsumers(t, r.urls, r.conn, r.Topology.Replicas)
	if r.Cluster != nil {
		r.Cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, forcedSelectionStream)
	}
}

const forcedSelectionStream = "KV_envoy_session_consumers"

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

func delivered(t *testing.T, until []uint64, pull func(context.Context) (*SessionPull, error)) []uint64 {
	t.Helper()
	return deliveredAfter(t, time.Time{}, until, pull)
}

func deliveredAfter(t *testing.T, pending time.Time, until []uint64, pull func(context.Context) (*SessionPull, error)) []uint64 {
	t.Helper()
	p, err := pull(testwait.Context(t))
	if err != nil {
		t.Logf("the first pull did not start before the shared wait's give-up: %v", err)
		p = nil
	}
	end := time.Now().Add(forcedWindow)
	if !pending.IsZero() {
		cutoff := pending.Add(SessionConsumerAckWait - forcedStoredSecond)
		if !end.Add(forcedStoredSecond).Before(cutoff) {
			t.Fatalf("UNKNOWN: %s (nats-server %s): the setup outlasted the ack wait: %s of the consumers' %s is left since the predecessor's delivery, less than the %s window this read needs and the second its own timer may fire late, so a message the server sends again would read as one this consumer delivered and the row can judge nothing",
				t.Name(), natsserver.VERSION, time.Until(cutoff).Round(time.Millisecond), SessionConsumerAckWait, forcedWindow)
		}
	}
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

func startedAgain(err error) bool {
	return errors.Is(err, ErrSessionPullReconnected) || errors.Is(err, ErrReconnecting) ||
		errors.Is(err, ErrSessionConsumerNotFound)
}

func requireDelivered(t *testing.T, got, want []uint64, what string) {
	t.Helper()
	if len(want) == 0 {
		t.Fatalf("%s: the expected message set is empty, so the row judges nothing", what)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s delivered %v; want every message it was created to deliver, %v", what, got, want)
	}
}

type pullReadiness struct {
	Server string
	Leader string
	Exact  bool
	Err    error
}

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
		case <-time.After(50 * time.Millisecond):
		}
	}
}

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
	fetchAck := func(n int) {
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
			if err := msg.DoubleAck(testwait.Context(t)); err != nil {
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

func drained(js natsgo.JetStreamContext, name string, last uint64, clustered bool, reads *testnats.ReadLimit, deadline time.Time) bool {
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

type heldSession struct {
	id, agent string
	seqs      []uint64
	start     SessionConsumerStart
	name      string
	held      forcedorder.Held
	pulledAt  time.Time
}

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

func awaitWaiting(t *testing.T, consumers *SessionConsumers, id string, want int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("the consumer of %s to hold %d waiting pull requests", id, want), func() (bool, string) {
		waiting := consumerInfo(t, consumers, id).NumWaiting
		return waiting == want, fmt.Sprintf("it holds %d", waiting)
	})
}

// leavePullWaiting leaves a pull request waiting on the session's consumer until the test ends:
// RestartAtFloor keeps no consumer that has one while messages are unconfirmed. The request names
// that consumer alone, so it takes nothing that the consumer made in its place delivers.
func (r *forcedRig) leavePullWaiting(t *testing.T, id string, current SessionConsumerStart) {
	t.Helper()
	awaitWaiting(t, r.consumers, id, 0)
	pull, err := forcedPull(t, testwait.Context(t), r.consumers, current, id)
	if err != nil {
		t.Fatalf("leave a pull waiting on %s: %v", forcedName(current, id), err)
	}
	t.Cleanup(pull.Stop)
	awaitWaiting(t, r.consumers, id, 1)
}

func (r *forcedRig) restartWithAPullWaiting(t *testing.T, id string, current SessionConsumerStart) SessionConsumerStart {
	t.Helper()
	r.leavePullWaiting(t, id, current)
	ctx := testwait.Context(t)
	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = r.consumers.RestartAtFloor(ctx, id, []string{contracts.LegacyAgentSubject(id)})
		return err
	}); err != nil {
		t.Fatalf("restart %s: %v", forcedName(current, id), err)
	}
	r.requireMadeAgain(t, id, restarted)
	return restarted
}

func (r *forcedRig) requireMadeAgain(t *testing.T, id string, restarted SessionConsumerStart) {
	t.Helper()
	if !restarted.Created {
		t.Fatalf("the restart = %+v, want the consumer made again: a kept one leaves this row nothing to test. It holds %d waiting pull requests now: with none, the request was gone before the restart, as after a change of the consumer's leader", restarted, consumerInfo(t, r.consumers, id).NumWaiting)
	}
}

func (r *forcedRig) restartUnder(t *testing.T, point testnats.Point, s *heldSession) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	r.leavePullWaiting(t, s.id, s.start)
	held := r.HoldNewer(point, Stream, s.held.Stores)
	var reached atomic.Int32
	for _, hold := range held {
		testnats.SetOnReached(hold, func() { reached.Add(1) })
	}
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
	done, kept := make(chan answer, 1), make(chan SessionConsumerStart, 1)
	go func() {
		start, err := restart()
		if err == nil && !start.Created {
			kept <- start
		}
		done <- answer{start, err}
	}()
	// A kept consumer reaches no hold, so a wait for the holds alone would only run out of time.
	testwait.UntilBeforeAnswer(t, fmt.Sprintf("the replacement to be held at %s on %d servers", point, len(held)), "the restart that kept the consumer", kept, func() (int, bool) {
		n := int(reached.Load())
		return n, n == len(held)
	})
	for _, hold := range held {
		t.Logf("held the replacement at %s: %s", point, hold.Reached(t))
	}
	r.ReleaseAndLand(t, s.held)
	for _, hold := range held {
		hold.Release()
	}
	a := testwait.Receive(t, "the restart's answer once the replacement's held writes were released", done)
	if a.err != nil {
		t.Logf("the restart answered %v; the relay retries it", a.err)
		if a.start, a.err = restart(); a.err != nil {
			t.Fatalf("the retried restart: %v", a.err)
		}
	}
	r.requireMadeAgain(t, s.id, a.start)
	return a.start
}

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds writes at that hook's hold points (HoldWrites, HoldNewer).
func TestForcedOrderARelayRestartInTheCreateErrorOrderDeliversEveryRequestedMessage(t *testing.T) {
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
func TestForcedOrderARelayRestartUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_restart")
		mark := r.Hooks.Mark()
		restarted := r.restartWithAPullWaiting(t, s.id, s.start)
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds writes at that hook's hold points (HoldWrites, HoldNewer).
func TestForcedOrderARelayRestartWhoseReplacementLoadsAfterTheHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
func TestForcedOrderARegistrationAfterADeleteUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_reregister")
		ctx := testwait.Context(t)
		var deleted SessionConsumerDelete
		if err := madeAgainOnceBack(ctx, func() (err error) {
			deleted, err = r.consumers.Delete(ctx, s.id, nil)
			return err
		}); err != nil || deleted.Floor != s.seqs[forcedAcked] {
			t.Fatalf("Delete = %+v, %v; want the floor %d", deleted, err, s.seqs[forcedAcked])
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
func TestForcedOrderARegistrationAfterAnOutsideRemovalUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_removed")
		r.RemoveFromOutside(t, r.conn, Stream, s.name, testnats.MaxWait(t))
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the meta leader at that hook's MetaApply.
func TestForcedOrderARegistrationAfterAnOutsideRemovalReadsTheConsumerOnceTheMetaLeaderAppliedTheRemoval(t *testing.T) {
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
	r.RemoveFromOutside(t, r.conn, Stream, start.Name, testnats.MaxWait(t))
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds writes at that hook's hold points (HoldWrites).
func TestForcedOrderAReplacementOfAReplacementUnderAHeldWriteDeliversEveryRequestedMessage(t *testing.T) {
	forEachTopology(t, func(t *testing.T, topo forcedTopology) {
		r := newForcedRig(t, topo)
		r.sameNameControl(t)
		s := r.heldSession(t, "ses_forced_abc")
		ctx := testwait.Context(t)
		b := r.restartWithAPullWaiting(t, s.id, s.start)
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
		c := r.restartWithAPullWaiting(t, s.id, b)
		r.awaitNewerWrites(t, mark, storesB)
		r.ReleaseAndLand(t, s.held)
		r.restart(t)
		want := s.seqs[forcedAcked+1:]
		got := deliveredAfter(t, s.pulledAt, want, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, c, s.id) })
		requireDelivered(t, got, want, "the third consumer")
	})
}
