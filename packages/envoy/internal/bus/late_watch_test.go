package bus

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file are the late watch's (C2): a request whose reply the drop lost after its
// send fails at the drop, however late the watch beside its call reaches the wait. Each row holds
// the watch beside a generic watched call (besideWatchBegins) until the facts the row needs are in
// place, so the watch runs only after the drop, and requires the call's answer before anything that
// would end it on the code before the loss epoch: the life's drain, a reconnect attempt's hold of
// nats.go's connection lock, a later status report, the client's disconnect callback. The helpers
// that read what only the loss epoch's code has (followedConnLife, captureOf, the terminal worker)
// are in late_watch_epoch_test.go.

const (
	// lateKey and lateValue are the one key and value of each row's bucket, which a KeyValue.Get
	// with no cut answers.
	lateKey   = "late-key"
	lateValue = "late-value"
	// lateReply is what the responder of a row's raw subject answers (lateResponder).
	lateReply = "late-reply"
	// lateBucket and lateRaw are the bucket and the raw request subject of an N1 row, made in that
	// row's own account of the shared server (lateFixture).
	lateBucket = "late_bucket"
	lateRaw    = "late.raw"
)

// lateGate is a seam a row holds: entered is closed the first time the code reaches it, and each
// pass through it waits until the row opens it, after which every pass goes straight through.
type lateGate struct {
	entered  chan struct{}
	enter    sync.Once
	released chan struct{}
	release  sync.Once
}

func newLateGate() *lateGate {
	return &lateGate{entered: make(chan struct{}), released: make(chan struct{})}
}

// pass is the seam's body: it records the entry and waits for the gate to open.
func (g *lateGate) pass() {
	g.enter.Do(func() { close(g.entered) })
	<-g.released
}

// open lets every pass through, now and from now on.
func (g *lateGate) open() { g.release.Do(func() { close(g.released) }) }

// opened reports whether the row has opened the gate.
func (g *lateGate) opened() bool { return lateClosed(g.released) }

// lateClosed reports whether ch is closed, without waiting; a nil ch is never closed.
func lateClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// lateHoldBesideWatch holds every watch beside a generic watched call of client (watchedBy,
// BoundedOn, BoundedOnConnection: besideWatchBegins) before it reads anything, until the row opens
// the gate it returns. The test's end opens it, and takes the seam away, before the client closes.
func lateHoldBesideWatch(t *testing.T, client *Client) *lateGate {
	t.Helper()
	gate := newLateGate()
	begins := gate.pass
	client.besideWatchBegins.Store(&begins)
	t.Cleanup(func() {
		client.besideWatchBegins.Store(nil)
		gate.open()
	})
	return gate
}

// lateHoldDrain follows conn when nothing follows it yet and holds its life's drain at each report
// nats.go sends it, before the drain ends the life (BeforeReportEndsLife), until the row opens the
// gate it returns. The test's end opens it before the client closes, whose CLOSED report the drain
// then takes.
func lateHoldDrain(t *testing.T, conn *nats.Conn) *lateGate {
	t.Helper()
	gate := newLateGate()
	BeforeReportEndsLife(conn, gate.pass)
	t.Cleanup(gate.open)
	return gate
}

// lateRig is a row's client and the links its connection crosses: a handshake hold (testnats's
// HandshakeHold, a proxy whose Cut drops the connection and whose Hold holds a reconnect's
// handshake), behind it a relay that counts and, once armed, drops the client's sends on one
// subject (testnats's UnansweredRelay), and the server. reports is a status listener of the row's
// own on the connection, for RECONNECTING and CONNECTED, which follows nothing of the bus's.
type lateRig struct {
	client  *Client
	conn    *nats.Conn
	hold    *testnats.HandshakeHold
	relay   *testnats.UnansweredRelay
	reports <-chan nats.Status
}

// lateRigOn is a lateRig whose relay counts the sends on subject: a client of its own owning the
// stream, whose keeper and stream-subjects reads run an hour apart, so nothing of the client's
// sends on the connection while the row runs, with options after those. The hold is released and
// its proxy restored before the listener is removed and the client closes, since both wait for
// nats.go's connection lock, which a held handshake holds.
func lateRigOn(t *testing.T, subject string, options ...ConnectOption) *lateRig {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), subject)
	hold := testnats.StartHandshakeHold(t, relay.URL())
	own := append([]ConnectOption{WithReplicas(1), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour)}, options...)
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, own...)...)
	if err != nil {
		t.Fatalf("connect through the handshake hold and the relay: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	reports := conn.StatusChanged(nats.RECONNECTING, nats.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	return &lateRig{client: client, conn: conn, hold: hold, relay: relay, reports: reports}
}

// lateAwaitReport waits until reports, a row's own status listener, hands it want. A report of
// another status first fails the row: the only one a row's cut can draw before want is none.
func lateAwaitReport(t *testing.T, reports <-chan nats.Status, want nats.Status) {
	t.Helper()
	got := testwait.Receive(t, fmt.Sprintf("nats.go's %s report to the row's own status listener", want), reports)
	if got != want {
		t.Fatalf("nats.go reported %s to the row's own status listener, want %s first", got, want)
	}
}

// lateRequireNoConnectedReport fails the row when reports, a row's own status listener, holds a
// CONNECTED report: the connection came back before the row read its call's answer.
func lateRequireNoConnectedReport(t *testing.T, reports <-chan nats.Status, what string) {
	t.Helper()
	for {
		select {
		case status := <-reports:
			if status == nats.CONNECTED {
				t.Fatalf("%s answered only once nats.go had reported the connection CONNECTED again, want it answered while the connection was down", what)
			}
		default:
			return
		}
	}
}

// lateBucketWithKey creates bucket on the server at uri through a connection of its own, which no
// client owns and nothing of the bus follows, holding lateKey at lateValue, and deletes it at the
// test's end.
func lateBucketWithKey(t *testing.T, uri, bucket string) {
	t.Helper()
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the admin connection: %v", err)
	}
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("create the bucket %s: %v", bucket, err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
	if _, err := kv.Put(lateKey, []byte(lateValue)); err != nil {
		t.Fatalf("write %s in the bucket %s: %v", lateKey, bucket, err)
	}
}

// lateResponder answers every request on subject with lateReply, from a connection of its own to
// the server at uri, until the test's end.
func lateResponder(t *testing.T, uri, subject string) {
	t.Helper()
	responder := testnats.Connect(t, uri)
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe(subject, func(m *nats.Msg) { _ = m.Respond([]byte(lateReply)) }); err != nil {
		t.Fatalf("subscribe the responder to %s: %v", subject, err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatalf("flush the responder's subscription to %s: %v", subject, err)
	}
}

// lateFixture makes what N1's calls need in the account testnats.URL gives t, which is t's alone
// (each subtest gets an account of its own): lateBucket holding lateKey, and a responder on lateRaw.
func lateFixture(t *testing.T) {
	t.Helper()
	uri := testnats.URL(t)
	lateBucketWithKey(t, uri, lateBucket)
	lateResponder(t, uri, lateRaw)
}

// lateRawKeyValue is a KeyValue handle on bucket built around raw handles of conn (NewKeyValue):
// nats.go's legacy handle, whose requests wait wait (nats.MaxWait), the jetstream package's handle,
// and the jetstream context they share the connection through. Each raw handle's open is a request
// of nats.go's own, which no watch of the bus follows, so building it follows nothing; the handle's
// owner is the client that owns conn (clientOwning), as any handle of conn has.
func lateRawKeyValue(t *testing.T, conn *nats.Conn, bucket string, wait time.Duration) KeyValue {
	t.Helper()
	legacy, err := conn.JetStream(nats.MaxWait(wait))
	if err != nil {
		t.Fatalf("open a raw legacy JetStream context on the client's connection: %v", err)
	}
	legacyKV, err := legacy.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the raw legacy handle of %s: %v", bucket, err)
	}
	streams, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open a raw jetstream context on the client's connection: %v", err)
	}
	watchKV, err := streams.KeyValue(testwait.Context(t), bucket)
	if err != nil {
		t.Fatalf("open the raw jetstream handle of %s: %v", bucket, err)
	}
	return NewKeyValue(legacyKV, watchKV, streams)
}

// lateRawRequest is a request on subject made with nats.go's own RequestWithContext on conn under
// ctx: no watch of the bus follows it, so a BoundedOn or BoundedOnConnection that makes it is ended
// at the loss by its own wait alone, and nothing inside it can end it first.
func lateRawRequest(conn *nats.Conn, ctx context.Context, subject string) func() (string, error) {
	return func() (string, error) {
		msg, err := conn.RequestWithContext(ctx, subject, nil)
		if err != nil {
			return "", err
		}
		return string(msg.Data), nil
	}
}

// lateAnswer is what a row's call answered, when, and whether its own deadline had fired by then.
type lateAnswer struct {
	value    string
	err      error
	at       time.Time
	ownEnded bool
}

// lateStart makes call under ctx on a goroutine of its own and returns where its answer comes.
func lateStart(ctx context.Context, call func(context.Context) (string, error)) <-chan lateAnswer {
	answers := make(chan lateAnswer, 1)
	go func() {
		value, err := call(ctx)
		answers <- lateAnswer{value: value, err: err, at: time.Now(), ownEnded: ctx.Err() != nil}
	}()
	return answers
}

// lateAnswerBy is the answer on answers, which a call made under own gives. A call that has not
// answered when own's deadline fires has waited past the drop; an answer that comes within
// heldMargin of that deadline is the deadline's and is returned for the row to report, and none at
// all fails the row naming what it waited for.
func lateAnswerBy(t *testing.T, what string, answers <-chan lateAnswer, own context.Context) lateAnswer {
	t.Helper()
	select {
	case got := <-answers:
		return got
	case <-own.Done():
	}
	if got, ok := testwait.Within(answers, heldMargin); ok {
		return got
	}
	t.Fatalf("%s had not answered when its own deadline fired, nor %s after: it waited past the drop, want ErrRequestLostWithConnection at the drop", what, heldMargin)
	return lateAnswer{}
}

// lateRequireLossAtTheDrop fails the row unless got, the answer of what, whose request the relay
// counted sent before the cut at cut, is ErrRequestLostWithConnection, with its send not known to
// have failed (RequestUnsent false), while its own deadline still ran.
func lateRequireLossAtTheDrop(t *testing.T, what string, got lateAnswer, cut time.Time) {
	t.Helper()
	if !errors.Is(got.err, ErrRequestLostWithConnection) || got.ownEnded {
		t.Fatalf("%s whose reply the drop lost answered %v %s after the drop (its own deadline had fired: %t); want ErrRequestLostWithConnection at the drop, its own deadline still running",
			what, got.err, got.at.Sub(cut).Round(time.Millisecond), got.ownEnded)
	}
	if RequestUnsent(got.err) {
		t.Fatalf("%s answered the loss as unsent (%v), though the relay counted its send before the cut", what, got.err)
	}
}

// lateCall is one generic watched call of N1: what it is, the subject of the one request it sends,
// which the rig's relay counts and drops, the reply it answers when that request is answered, and
// prepare, which readies it on a rig (its handles' opens are made then, before the row arms the
// relay, and a legacy handle's requests wait wait) and returns it, to be made under its ctx.
type lateCall struct {
	name    string
	subject string
	reply   string
	prepare func(t *testing.T, rig *lateRig, wait time.Duration) func(context.Context) (string, error)
}

// lateCalls are N1's four calls on lateBucket and lateRaw: a read of the stream's configuration
// through the client's JetStream context (watchedBy, under the read's nats.Context), a KeyValue.Get
// through a handle of the client's connection (watchedOn, under no context, its legacy handle's
// wait its bound), and a BoundedOnConnection and a BoundedOn read whose call is a raw request on
// lateRaw that no watch of its own follows (lateRawRequest), so the row reads that helper's own
// wait.
func lateCalls() []lateCall {
	const bucket, raw = lateBucket, lateRaw
	return []lateCall{
		{
			name: "client.JS().StreamInfo", subject: streamInfoSubject, reply: Stream,
			prepare: func(_ *testing.T, rig *lateRig, _ time.Duration) func(context.Context) (string, error) {
				return func(ctx context.Context) (string, error) {
					info, err := rig.client.JS().StreamInfo(Stream, nats.Context(ctx))
					if err != nil {
						return "", err
					}
					return info.Config.Name, nil
				}
			},
		},
		{
			name: "KeyValue.Get", subject: "$JS.API.DIRECT.GET.KV_" + bucket + ".$KV." + bucket + "." + lateKey, reply: lateValue,
			prepare: func(t *testing.T, rig *lateRig, wait time.Duration) func(context.Context) (string, error) {
				kv := lateRawKeyValue(t, rig.conn, bucket, wait)
				return func(context.Context) (string, error) {
					entry, err := kv.Get(lateKey)
					if err != nil {
						return "", err
					}
					return string(entry.Value()), nil
				}
			},
		},
		{
			name: "BoundedOnConnection", subject: raw, reply: lateReply,
			prepare: func(_ *testing.T, rig *lateRig, _ time.Duration) func(context.Context) (string, error) {
				return func(ctx context.Context) (string, error) {
					value, _, err := BoundedOnConnection(ctx, rig.client, lateRawRequest(rig.conn, ctx, raw))
					return value, err
				}
			},
		},
		{
			name: "BoundedOn", subject: raw, reply: lateReply,
			prepare: func(t *testing.T, rig *lateRig, wait time.Duration) func(context.Context) (string, error) {
				kv := lateRawKeyValue(t, rig.conn, bucket, wait)
				return func(ctx context.Context) (string, error) {
					value, _, err := BoundedOn(ctx, kv, lateRawRequest(rig.conn, ctx, raw))
					return value, err
				}
			},
		},
	}
}

// lateOrder is one of N1's orders: whether the life's drain is held at the cut's report, and
// whether the cut is a reconnect whose handshake holds nats.go's connection lock.
type lateOrder struct {
	name                string
	drainHeld, lockHeld bool
}

var lateOrders = []lateOrder{
	{name: "(i) nothing follows the connection"},
	{name: "(ii) the life's drain held at the cut's report", drainHeld: true},
	{name: "(iii) a reconnect attempt holds nats.go's lock", lockHeld: true},
	{name: "(iv) the drain held and an attempt holding the lock", drainHeld: true, lockHeld: true},
}

// A generic watched call whose watch runs only after the drop fails at the drop (C2), in each of
// the four orders of the late watch: (i) a fresh client whose connection nothing follows when the
// call starts (checked in-package); (ii) the connection's life followed, its drain held at the
// cut's RECONNECTING report; (iii) the cut is a reconnect whose handshake the hold holds
// (HoldReconnectUntilEnded), so nats.go holds its connection lock through the answer
// (RequireLockHeld); (iv) both. The calls are the client's JetStream read of the stream
// (watchedBy), a KeyValue.Get on a handle of the client's connection (watchedOn), and a
// BoundedOnConnection and a BoundedOn read whose call is a raw request no watch of its own follows,
// so the row reads each helper's own wait.
//
// The interleaving each order forces: the relay drops the call's request and counts it sent; the
// watch beside the call is held at its seam (besideWatchBegins) before it reads anything; the link
// is cut; the row waits for its own status listener's RECONNECTING, for nats.go to read the
// connection down (conn.Status, which waits out the hold of nats.go's lock that reported the drop
// and closed the socket) or for the held attempt to hold the lock, for the drain's hold where the
// order holds it, and for the client's disconnect callback (its connection event), so no event
// reaches a watch taken after it; only then does the watch run. Nothing else can end the call: in
// (i) and (ii) the client waits longer than the row between reconnect attempts, so nats.go makes
// none and reports nothing more, where an attempt through the cut proxy, which accepts a dial and
// closes it, would fail its handshake and report RECONNECTING again; in (ii) and (iv) the drain
// stays held, and in (iii) and (iv) the lock stays held, until the row has read the answer. The
// answer must be ErrRequestLostWithConnection, not known unsent, with the call's own deadline
// (ownWait) still running and the connection still down. The design's order (ii) released the
// drain once the cut was seen; under the loss epoch nothing waits for the drain, so the row asks
// more of it: the loss comes while the drain is still held, and the row releases it after.
//
// The controls, for each call: with no cut, the call answers its reply while its watch is held at
// the seam, so the seam alone ends nothing; and a call made once the cut is seen, with no reconnect,
// answers bus: NATS is reconnecting (ErrReconnecting), never the loss, so a drop before the call
// is not taken for one under it (BoundedOn and BoundedOnConnection wait for the connection first,
// within heldBound).
//
// On the code before the loss epoch each order fails: the late watch reads the connection down
// and follows nothing (watchedBy, life nil or not yet ended), takes a life the drain has not ended
// or one that follows only reports to come (BoundedOn, BoundedOnConnection), or waits for nats.go's
// lock (iii, iv); the call then answers at its own deadline, or not at all while the lock is held.
// Mutation M1 (no early signals) fails every order; RM1 (the epoch only on a connection something
// follows) fails (i) and (iii), where nothing follows the connection.
func TestAWatchedCallWhoseWatchRunsAfterTheDropFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, call := range lateCalls() {
		t.Run(call.name, func(t *testing.T) {
			t.Parallel()
			for _, order := range lateOrders {
				t.Run(order.name, func(t *testing.T) {
					t.Parallel()
					lateLostAtTheDrop(t, call, order)
				})
			}
			t.Run("control: with no cut the call answers its reply", func(t *testing.T) {
				t.Parallel()
				lateAnsweredWithNoCut(t, call)
			})
			t.Run("control: a call made once the cut is seen answers ErrReconnecting", func(t *testing.T) {
				t.Parallel()
				lateRefusedAfterTheCut(t, call)
			})
		})
	}
}

// lateLostAtTheDrop is one order of N1 for call (TestAWatchedCallWhoseWatchRunsAfterTheDropFailsAtTheDrop).
func lateLostAtTheDrop(t *testing.T, call lateCall, order lateOrder) {
	t.Helper()
	lateFixture(t)
	var options []ConnectOption
	if !order.lockHeld {
		options = append(options, WithReconnectWait(testwait.PastTheRun))
	}
	rig := lateRigOn(t, call.subject, options...)
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	deadline, _ := own.Deadline()
	made := call.prepare(t, rig, time.Until(deadline))
	var drain *lateGate
	if order.drainHeld {
		drain = lateHoldDrain(t, rig.conn)
	} else if lateFollowed(rig.conn) {
		t.Fatal("precondition: something follows the client's connection before the call, where this order makes the call on a connection nothing follows")
	}
	watch := lateHoldBesideWatch(t, rig.client)
	changed := rig.client.ConnectionChanged()
	rig.relay.Arm(1)
	answers := lateStart(own, made)
	awaitRelaySent(t, rig.relay, 1)
	testwait.Receive(t, "the watch beside the call to reach its seam", watch.entered)
	cut := time.Now()
	if order.lockHeld {
		rig.hold.HoldReconnectUntilEnded(t, rig.conn)
	} else {
		rig.hold.Cut()
	}
	lateAwaitReport(t, rig.reports, nats.RECONNECTING)
	if !order.lockHeld && rig.conn.Status() == nats.CONNECTED {
		t.Fatal("nats.go read the connection connected after the cut, with no reconnect attempt made")
	}
	if drain != nil {
		testwait.Receive(t, "the life's drain to take the cut's report and hold there", drain.entered)
	}
	testwait.Receive(t, "the client's disconnect callback to report the drop as a connection event", changed)
	watch.open()
	got := lateAnswerBy(t, call.name, answers, own)
	lateRequireLossAtTheDrop(t, call.name, got, cut)
	if drain != nil && drain.opened() {
		t.Fatal("the life's drain was let go before the answer was read")
	}
	if order.lockHeld {
		testnats.RequireLockHeld(t, rig.conn)
	} else if rig.conn.Status() == nats.CONNECTED {
		t.Fatalf("%s answered the loss once the connection was back, want it answered while the connection was down", call.name)
	}
	lateRequireNoConnectedReport(t, rig.reports, call.name)
	if drain != nil {
		drain.open()
	}
}

// lateAnsweredWithNoCut is N1's first control for call: the relay drops nothing, the watch beside
// the call is held at its seam, and the call answers its reply.
func lateAnsweredWithNoCut(t *testing.T, call lateCall) {
	t.Helper()
	lateFixture(t)
	rig := lateRigOn(t, call.subject)
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	deadline, _ := own.Deadline()
	made := call.prepare(t, rig, time.Until(deadline))
	lateHoldBesideWatch(t, rig.client)
	got := lateAnswerBy(t, "control: "+call.name+" with no cut", lateStart(own, made), own)
	if got.err != nil || got.value != call.reply {
		t.Fatalf("control: %s with no cut and its watch held at the seam answered %q, %v; want the reply %q", call.name, got.value, got.err, call.reply)
	}
}

// lateRefusedAfterTheCut is N1's second control for call: the link is cut, no reconnect attempt is
// made, and the call, made once nats.go reads the connection down, answers ErrReconnecting, never
// the loss. It is made within heldBound, since BoundedOn and BoundedOnConnection wait for the
// connection first.
func lateRefusedAfterTheCut(t *testing.T, call lateCall) {
	t.Helper()
	lateFixture(t)
	rig := lateRigOn(t, call.subject, WithReconnectWait(testwait.PastTheRun))
	made := call.prepare(t, rig, ownWait(t))
	rig.hold.Cut()
	lateAwaitReport(t, rig.reports, nats.RECONNECTING)
	if rig.conn.Status() == nats.CONNECTED {
		t.Fatal("nats.go read the connection connected after the cut, with no reconnect attempt made")
	}
	ctx, cancel := context.WithTimeout(context.Background(), heldBound)
	defer cancel()
	got := lateAnswerBy(t, "control: "+call.name+" made after the cut", lateStart(ctx, made), ctx)
	if !errors.Is(got.err, ErrReconnecting) || errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("control: %s made once the cut was seen, with no reconnect, answered %v; want bus: NATS is reconnecting (ErrReconnecting), never the loss", call.name, got.err)
	}
}

// A background client's first socket is observed from the start (§R.2): a generic read made at
// once on a connection that connects in the background (WithConnectInBackground), before anything
// has followed it, fails at the drop of that first socket. The background connection's first
// connect goes through a handshake hold, held until the row releases it; the client's first-connect
// callback is held (HoldFirstConnectForTest), so the client's own first-connect work (the read of
// the deployed subjects, which would follow the connection) does not run; the row checks in-package
// that nothing follows the connection, then reads the stream's configuration through the client's
// JetStream context with the watch beside it held at its seam, the relay counting the read's
// request and dropping it, and cuts the link before any other call. The client waits longer than
// the row between reconnect attempts, so nats.go makes none and reports nothing more, and the held
// first-connect callback holds nats.go's callback goroutine, so the client's disconnect callback
// does not run either. Once the row's own listener has RECONNECTING and nats.go reads the
// connection down, the watch runs. The read must answer ErrRequestLostWithConnection, its own
// deadline still running, the connection still down.
//
// On the code before the loss epoch the late watch reads the connection down and follows nothing
// (no life was followed before the call), so the read waits out its own deadline. Mutation RM1
// (the epoch only on a connection something already follows) fails it the same way, since nothing
// does; M1 fails it too.
func TestABackgroundConnectionsFirstSocketEndsAWatchedCallAtItsDrop(t *testing.T) {
	// Not parallel: HoldFirstConnectForTest holds the first-connect callback of every client that connects in the background, through a package variable.
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	relay := testnats.StartUnansweredRelayOn(t, uri, streamInfoSubject)
	hold := testnats.StartHandshakeHold(t, relay.URL())
	held := hold.Hold()
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	gate := make(chan struct{})
	restore := HoldFirstConnectForTest(gate)
	letFirstConnectGo := sync.OnceFunc(func() {
		close(gate)
		restore()
	})
	t.Cleanup(letFirstConnectGo)
	type constructed struct {
		client *Client
		err    error
	}
	constructs := make(chan constructed, 1)
	go func() {
		client, err := Connect([]string{hold.URL()}, answered(t, WithConnectInBackground(), WithReconnectWait(testwait.PastTheRun), WithStreamSubjectsRefresh(time.Hour))...)
		constructs <- constructed{client: client, err: err}
	}()
	testwait.Receive(t, "the background connection's first CONNECT to reach the server through the hold", held)
	hold.Release()
	built := testwait.Receive(t, "the background constructor to return once its first connect was released", constructs)
	if built.err != nil {
		t.Fatalf("connect in the background through the handshake hold: %v", built.err)
	}
	client := built.client
	t.Cleanup(func() { closeClient(t, client) })
	// The first-connect callback is let go before the client closes, which is registered after it.
	t.Cleanup(letFirstConnectGo)
	conn := client.Connection()
	testwait.Until(t, "nats.go to read the background connection connected", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.CONNECTED
	})
	if lateFollowed(conn) {
		t.Fatal("precondition: something follows the background connection before the row's read, which must be the first call on it")
	}
	reports := conn.StatusChanged(nats.RECONNECTING, nats.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	watch := lateHoldBesideWatch(t, client)
	relay.Arm(1)
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answers := lateStart(own, func(ctx context.Context) (string, error) {
		info, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
		if err != nil {
			return "", err
		}
		return info.Config.Name, nil
	})
	awaitRelaySent(t, relay, 1)
	testwait.Receive(t, "the watch beside the read to reach its seam", watch.entered)
	cut := time.Now()
	hold.Cut()
	lateAwaitReport(t, reports, nats.RECONNECTING)
	if conn.Status() == nats.CONNECTED {
		t.Fatal("nats.go read the background connection connected after the cut, with no reconnect attempt made")
	}
	watch.open()
	const what = "the background connection's first read"
	got := lateAnswerBy(t, what, answers, own)
	lateRequireLossAtTheDrop(t, what, got, cut)
	if conn.Status() == nats.CONNECTED {
		t.Fatalf("%s answered the loss once the connection was back, want it answered while the connection was down", what)
	}
	lateRequireNoConnectedReport(t, reports, what)
}

// A watcher's stop on a handle built around raw handles of an owned client's connection
// (NewKeyValue) ends at the drop with nats.go's connection lock held (C2, C12): the stop is a
// generic watched call (KeyWatcher.Stop, watchedOn), so it ends at the loss however late its watch
// runs. The stop's consumer delete reaches the server and the hold withholds its reply; the watch
// beside the stop is held at its seam, which the row sees reached, so the stop is entered; the link
// is cut as a reconnect whose handshake the hold holds (HoldReconnectUntilEnded), so nats.go holds
// its connection lock from then until the row releases it. Once the row's own listener has
// RECONNECTING, the attempt holds the lock and the client's disconnect callback has run, the watch
// runs, and waits for that lock. The stop must answer ErrRequestLostWithConnection while the lock
// is still held (RequireLockHeld); once the hold is released, the watcher's updates close: its stop
// unsubscribed the watch.
//
// On the code before the loss epoch the stop's late watch waits for nats.go's lock (order iii) and
// the delete's own wait ends only behind that lock too, so the stop answers nothing while the
// handshake is held and the row's bound (the stop's own deadline, ownWait) fails it. M1 fails it the
// same way.
func TestAWatchersStopOnARawHandleEndsAtTheDropWithTheLockHeld(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	bucket := fmt.Sprintf("late_n8_%d", time.Now().UnixNano())
	lateBucketWithKey(t, uri, bucket)
	replies := testnats.StartReplyHold(t, uri)
	hold := testnats.StartHandshakeHold(t, replies.URL())
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect through the handshake hold and the reply hold: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	reports := conn.StatusChanged(nats.RECONNECTING, nats.CONNECTED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	kv := lateRawKeyValue(t, conn, bucket, ownWait(t))
	watching, endWatching := context.WithCancel(context.Background())
	t.Cleanup(endWatching)
	watcher, err := kv.WatchKeys(watching, jetstream.AllKeys)
	if err != nil {
		t.Fatalf("watch the bucket's keys through the raw handles: %v", err)
	}
	delivered, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		marked := false
		for entry := range watcher.Updates() {
			if entry == nil && !marked {
				marked = true
				close(delivered)
			}
		}
	}()
	testwait.Receive(t, "the watch to deliver the bucket's keys", delivered)
	if lateClosed(ended) {
		t.Fatal("the watch's updates closed before its stop")
	}
	watch := lateHoldBesideWatch(t, client)
	withheld := replies.Hold("$JS.API.CONSUMER.DELETE.KV_" + bucket + ".")
	changed := client.ConnectionChanged()
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answers := lateStart(own, func(context.Context) (string, error) { return "", watcher.Stop() })
	testwait.Receive(t, "the stop to enter its watched wait: the watch beside it at its seam", watch.entered)
	testwait.Receive(t, "the hold to withhold the reply to the stop's consumer delete", withheld.Withheld())
	cut := time.Now()
	hold.HoldReconnectUntilEnded(t, conn)
	lateAwaitReport(t, reports, nats.RECONNECTING)
	testwait.Receive(t, "the client's disconnect callback to report the drop as a connection event", changed)
	watch.open()
	const what = "the watcher's stop"
	got := lateAnswerBy(t, what, answers, own)
	lateRequireLossAtTheDrop(t, what, got, cut)
	testnats.RequireLockHeld(t, conn)
	lateRequireNoConnectedReport(t, reports, what)
	hold.Release()
	testwait.Receive(t, "the watcher's updates to close once the hold was released: its stop unsubscribed the watch", ended)
}

// lateCallKey marks the context of a row's own call, so the closeAnswerWaitBegins seam, which every
// boundedBeside of the process runs, acts on that call alone.
type lateCallKey struct{}

// lateCloseAnswerWaitOf is closed once a boundedBeside whose ctx carries mark under lateCallKey has
// a close answer that came before its watch and enters its wait for that watch
// (closeAnswerWaitBegins). The test's end takes the seam away.
func lateCloseAnswerWaitOf(t *testing.T, mark *int) <-chan struct{} {
	t.Helper()
	entered := make(chan struct{})
	var once sync.Once
	seam := func(ctx context.Context) {
		if ctx.Value(lateCallKey{}) == mark {
			once.Do(func() { close(entered) })
		}
	}
	closeAnswerWaitBegins.Store(&seam)
	t.Cleanup(func() { closeAnswerWaitBegins.Store(nil) })
	return entered
}

// lateSocketless reports whether nats.go holds no socket for conn (its conn field is nil), read
// under nats.go's connection lock (its mu field), as testnats reads that lock: nats.go sets it nil
// when it gives an established socket up (processOpErr) and holds none until its next attempt
// dials. A nats.go whose Conn holds no such fields fails the row, naming them.
func lateSocketless(t *testing.T, conn *nats.Conn) bool {
	t.Helper()
	fields := reflect.ValueOf(conn).Elem()
	mu, socket := fields.FieldByName("mu"), fields.FieldByName("conn")
	if !mu.IsValid() || mu.Type() != reflect.TypeFor[sync.RWMutex]() || !socket.IsValid() || socket.Kind() != reflect.Interface {
		t.Fatal("nats.go's Conn holds no mu sync.RWMutex and conn net.Conn, the lock and the socket the row reads (nats.go v1.55.0)")
	}
	lock := (*sync.RWMutex)(unsafe.Pointer(mu.UnsafeAddr()))
	lock.RLock()
	defer lock.RUnlock()
	return socket.IsNil()
}

// A generic watched call whose native close answer comes before its watch ends at the early
// signals (§R4.3), not at the watch or its own deadline: boundedBeside's wait for a pending watch,
// which a close answer that came first enters, also ends at the client's stop, the connection's
// loss epoch and its close for good, the last one also when the terminal worker publishes it only
// after that wait began. In each sub-row the watch beside the call is held at its seam until the
// row has read the answer.
//
//   - The owner's Close: a read of the stream's configuration through the client's JetStream
//     context waits for its reply, which the relay drops; the owner closes the client, and nats.go
//     answers the read with its close (nats.ErrConnectionClosed). The read must answer
//     nats.ErrConnectionClosed, not the loss, its own deadline still running.
//   - conn.Close on the running owner: the same read; the row closes the client's connection itself,
//     not the client. The read must answer ErrRequestLostWithConnection, its own deadline still
//     running.
//   - A late publication with no socket: nothing follows the connection (checked in-package); the
//     link is cut, and the client waits longer than the row between reconnect attempts, so nats.go
//     holds no socket for the connection (checked under its lock). The call is made then, with the
//     terminal worker that follows the connection for it held at its seam (terminalWorkerBegins):
//     a wait on a subscription's next message (NextMsgWithContext) through the generic watched call
//     (watchedRequest), since a request made while the connection is down is refused at once, and a
//     close answer of a call made then comes from a wait nats.go's close ends. The row closes the
//     connection (conn.Close, not the client), which closes no socket and so moves no epoch (checked
//     in-package); nats.go ends the wait with its close, whose answer enters the wait for the watch
//     (closeAnswerWaitBegins, on the row's marked ctx). Only then is the worker let go: it follows
//     the connection, reads it closed, and publishes a closed channel. The call must answer
//     ErrRequestLostWithConnection with the watch still held, its own deadline still running.
//
// On the code before the loss epoch each sub-row fails: the wait for the pending watch ends only
// at the watch, held, or at ctx, so each call answers nats.go's close at its own deadline. M1 (no
// early signals) fails each sub-row the same way.
func TestAGenericCallsCloseAnswerBeforeItsWatchEndsAtTheEarlySignals(t *testing.T) {
	// Not parallel: the late publication's sub-row sets closeAnswerWaitBegins, a package variable every boundedBeside of the process runs; the sub-rows run beside each other and beside no other test.
	t.Run("the owner's Close answers nats.ErrConnectionClosed", func(t *testing.T) {
		t.Parallel()
		lateCloseAnswerBeforeTheWatch(t, true)
	})
	t.Run("conn.Close on the running owner answers the loss", func(t *testing.T) {
		t.Parallel()
		lateCloseAnswerBeforeTheWatch(t, false)
	})
	t.Run("a late terminal publication with no socket answers the loss", func(t *testing.T) {
		t.Parallel()
		lateTerminalPublishedLate(t)
	})
}

// lateCloseAnswerBeforeTheWatch is R4-4's first two sub-rows: the owner's Close when owners is
// true, conn.Close on the running owner otherwise.
func lateCloseAnswerBeforeTheWatch(t *testing.T, owners bool) {
	t.Helper()
	rig := lateRigOn(t, streamInfoSubject)
	watch := lateHoldBesideWatch(t, rig.client)
	rig.relay.Arm(1)
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answers := lateStart(own, func(ctx context.Context) (string, error) {
		info, err := rig.client.JS().StreamInfo(Stream, nats.Context(ctx))
		if err != nil {
			return "", err
		}
		return info.Config.Name, nil
	})
	awaitRelaySent(t, rig.relay, 1)
	testwait.Receive(t, "the watch beside the read to reach its seam", watch.entered)
	closed := make(chan struct{})
	what := "a read whose connection the running owner's connection closed"
	if owners {
		what = "a read whose client its owner closed"
		go func() {
			defer close(closed)
			rig.client.Close()
		}()
	} else {
		rig.conn.Close()
		close(closed)
	}
	got := lateAnswerBy(t, what, answers, own)
	if watch.opened() {
		t.Fatal("the watch beside the read was let go before its answer was read")
	}
	if owners {
		if !errors.Is(got.err, nats.ErrConnectionClosed) || errors.Is(got.err, ErrRequestLostWithConnection) || got.ownEnded {
			t.Fatalf("%s answered %v (its own deadline had fired: %t); want nats.ErrConnectionClosed at the close, with its watch held and its own deadline still running", what, got.err, got.ownEnded)
		}
	} else if !errors.Is(got.err, ErrRequestLostWithConnection) || got.ownEnded {
		t.Fatalf("%s answered %v (its own deadline had fired: %t); want ErrRequestLostWithConnection at the close, with its watch held and its own deadline still running", what, got.err, got.ownEnded)
	}
	testwait.Receive(t, "the close to return", closed)
	watch.open()
}

// lateTerminalPublishedLate is R4-4's third sub-row, the late publication with no socket.
func lateTerminalPublishedLate(t *testing.T) {
	t.Helper()
	subject := fmt.Sprintf("late.r44.next.%d", time.Now().UnixNano())
	rig := lateRigOn(t, subject, WithReconnectWait(testwait.PastTheRun))
	sub, err := rig.conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	rig.hold.Cut()
	lateAwaitReport(t, rig.reports, nats.RECONNECTING)
	if rig.conn.Status() == nats.CONNECTED {
		t.Fatal("nats.go read the connection connected after the cut, with no reconnect attempt made")
	}
	if !lateSocketless(t, rig.conn) {
		t.Fatal("precondition: nats.go holds a socket for the connection between attempts, where the row needs none, so that conn.Close closes no socket")
	}
	if lateFollowed(rig.conn) {
		t.Fatal("precondition: something follows the client's connection before the call, where the row needs the terminal worker to follow it")
	}
	watch := lateHoldBesideWatch(t, rig.client)
	worker := lateHoldTerminalWorker(t, rig.client)
	mark := new(int)
	waitEntered := lateCloseAnswerWaitOf(t, mark)
	own, cancel := context.WithTimeout(context.WithValue(context.Background(), lateCallKey{}, mark), ownWait(t))
	defer cancel()
	epoch := lateEpochOf(t, rig.conn)
	answers := lateStart(own, func(ctx context.Context) (string, error) {
		msg, err := watchedRequest(namedRequests{conn: rig.conn}, ctx, func() (*nats.Msg, error) { return sub.NextMsgWithContext(ctx) })
		if err != nil {
			return "", err
		}
		return string(msg.Data), nil
	})
	testwait.Receive(t, "the watch beside the call to reach its seam", watch.entered)
	rig.conn.Close()
	testwait.Receive(t, "nats.go's close answer to enter the call's wait for its watch (closeAnswerWaitBegins)", waitEntered)
	if lateClosed(epoch) {
		t.Fatal("conn.Close moved the connection's loss epoch, where the row needs a close of a connection with no socket, which moves none")
	}
	worker.open()
	const what = "a call whose connection the running owner's connection closed with no socket"
	got := lateAnswerBy(t, what, answers, own)
	if watch.opened() {
		t.Fatal("the watch beside the call was let go before its answer was read")
	}
	if !errors.Is(got.err, ErrRequestLostWithConnection) || got.ownEnded {
		t.Fatalf("%s answered %v (its own deadline had fired: %t); want ErrRequestLostWithConnection once the terminal worker published the close, with its watch held and its own deadline still running", what, got.err, got.ownEnded)
	}
	// The seam holds the worker from the call's start, whenever its goroutine gets there, so the row
	// reads that it got there only now: a worker that never ran could publish nothing, and a call
	// that answered the loss without its publication answered it some other way.
	if !lateClosed(worker.entered) {
		t.Fatalf("%s answered the loss, but its terminal worker never reached its seam, so the loss did not come from the worker's publication", what)
	}
	watch.open()
}
