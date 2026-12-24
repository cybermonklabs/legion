package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reconnectingRefusal is what the bus answers a send that nats.go refused while it reconnected the
// connection, the client keeping no reconnect buffer (bus.Reconnecting): nothing of it was sent.
func reconnectingRefusal() error { return bus.Reconnecting(natsgo.ErrReconnectBufExceeded) }

// refusedOnceAfterCut is a fault for one consumer call of a registration: the first call it is
// asked about for consumer tells the row (refusing), waits until the row has cut the session-consumer
// connection and read it down (cut), and fails that call with reconnectingRefusal, as nats.go
// refuses a send the bus read the connection up for just before the drop. Every other call goes on.
// It counts every call for consumer (calls).
type refusedOnceAfterCut struct {
	consumer string
	refusing chan struct{}
	cut      chan struct{}
	once     sync.Once
	cutOnce  sync.Once
	calls    atomic.Int32
}

func newRefusedOnceAfterCut(t *testing.T, sessionID string) *refusedOnceAfterCut {
	t.Helper()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	f := &refusedOnceAfterCut{consumer: consumer, refusing: make(chan struct{}), cut: make(chan struct{})}
	t.Cleanup(f.letGo)
	return f
}

func (f *refusedOnceAfterCut) fault(consumer string) error {
	refuse := false
	if consumer == f.consumer {
		f.calls.Add(1)
		f.once.Do(func() { refuse = true })
	}
	if !refuse {
		return nil
	}
	close(f.refusing)
	<-f.cut
	return reconnectingRefusal()
}

func (f *refusedOnceAfterCut) letGo() { f.cutOnce.Do(func() { close(f.cut) }) }

// refusalRig is a listener's /v1 routes whose session-consumer connection reaches the hub through a
// hold (testnats.ReplyHold), while its main client and the test's view of the session consumers
// reach it directly: a cut of the hold takes down the connection every consumer call of a
// registration goes on and no other.
func refusalRig(t *testing.T) (*sessionConsumerRig, *testnats.ReplyHold) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	return newSessionConsumerRigWithConnections(t, setupPublishTestClientOn(t, url), url, hold.URL(), nil, nil), hold
}

// cutSessionConsumers cuts the hold, refusing every reconnect through it until Restore or the
// test's end, and returns once a call on the session-consumer connection sends nothing and answers
// the loss at once (bus.RequestUnsent): the connection reads down, as every consumer call of a
// registration reads it before its send.
func cutSessionConsumers(t *testing.T, rig *sessionConsumerRig, hold *testnats.ReplyHold) {
	t.Helper()
	hold.Cut()
	t.Cleanup(hold.Restore)
	consumers := rig.deps.consumers.consumers
	testwait.Until(t, "a stream read on the session-consumer connection to answer the loss unsent once the hub was cut (the last read is its answer)", func() (string, bool) {
		_, err := consumers.StreamID(testwait.Context(t))
		return fmt.Sprint(err), bus.RequestUnsent(err)
	})
}

// postRegistrationAsync sends body to /v1/interests/subscribe on a goroutine of its own and returns
// the channel its answer comes on.
func postRegistrationAsync(rig *sessionConsumerRig, body string) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		answered <- recorder
	}()
	return answered
}

// A registration whose consumer call nats.go refused while it reconnected the session-consumer
// connection (bus.ErrReconnecting: nothing was sent) makes the call again, waits for the connection
// with the session's lock let go, and answers 200 once the hub is back. The row registers a session,
// then faults the consumer read of its next registration (SetInfoFault): the first read of that
// session's consumer waits for the row to cut the connection and read it down, and is refused as
// nats.go refuses a send then. While the hub is still cut, every reconnect refused, the session's
// lock has no user and the registration has not answered; once the hub is restored the registration
// answers 200. The routes' bounds are held (holdRouteBounds), so no budget ends the wait: the row
// decides the order, not a time.
//
// The control is consumerFor answering the refusal as it comes (no call made again after
// bus.ErrReconnecting): the registration answers 503 `envoy: the message bus did not answer: give
// <session> its session consumer: bus: NATS is reconnecting` once the settle of its filter, which
// waits for the connection, is done.
func TestARegistrationWhoseConsumerCallNATSRefusedWhileReconnectingAnswers200OnceTheHubIsBack(t *testing.T) {
	t.Parallel()
	rig, hold := refusalRig(t)
	const sessionID = "ses_refused_while_reconnecting"
	registration := consumerRegistration(sessionID, "epoch-1")
	rig.subscribe(t, registration)
	refusal := newRefusedOnceAfterCut(t, sessionID)
	consumers := rig.deps.consumers.consumers
	consumers.SetInfoFault(refusal.fault)
	t.Cleanup(func() { consumers.SetInfoFault(nil) })

	answered := postRegistrationAsync(rig, registration)
	testwait.Receive(t, "the registration's read of "+sessionID+"'s consumer to reach its fault", refusal.refusing)
	cutSessionConsumers(t, rig, hold)
	refusal.letGo()
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)
	select {
	case recorder := <-answered:
		t.Fatalf("the registration answered %d %s while the session-consumer connection was still cut, want it waiting for the connection", recorder.Code, recorder.Body.String())
	default:
	}

	hold.Restore()
	recorder := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose consumer read was refused while the connection reconnected answered %d %s, want 200 once the hub is back", recorder.Code, recorder.Body.String())
	}
}

// A registration whose consumer create nats.go refused while it reconnected the session-consumer
// connection sends the create again, lets the session's lock go while the create waits for the
// connection, and answers 200; the create lands once the hub is back. The row faults the first
// create of a session's consumer (SetCreateFault) as the consumer read is faulted above. The create
// runs on its own goroutine (runCreate) while its registration holds the session's lock for the
// create's grace (sendCreate), which runs on the delivery's clock: here a fake that the row moves
// once, past that grace and short of every other bound armed on it, once the create was sent again
// or has ended. While the hub is still cut, every reconnect refused, the session's lock has no
// user; the hub is then restored, the registration answers 200, and the create lands (afterLand)
// with the session's filter.
//
// The control is runCreate answering the refusal as it comes: the registration answers 503 `envoy:
// the message bus did not answer: give <session> its session consumer: bus: NATS is reconnecting`.
func TestARegistrationWhoseConsumerCreateNATSRefusedWhileReconnectingAnswers200OnceTheHubIsBack(t *testing.T) {
	t.Parallel()
	rig, hold := refusalRig(t)
	grace := clocktest.New(time.Now())
	rig.deps.consumers.clock = grace
	graceEnds := grace.Now().Add(consumerCreateGrace)
	const sessionID = "ses_create_refused_while_reconnecting"
	landed := make(chan struct{})
	var landedOnce sync.Once
	rig.deps.consumers.afterLand = func(landing string) {
		if landing == sessionID {
			landedOnce.Do(func() { close(landed) })
		}
	}
	refusal := newRefusedOnceAfterCut(t, sessionID)
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(refusal.fault)
	t.Cleanup(func() { consumers.SetCreateFault(nil) })

	answered := postRegistrationAsync(rig, consumerRegistration(sessionID, "epoch-1"))
	testwait.Receive(t, "the create of "+sessionID+"'s consumer to reach its fault", refusal.refusing)
	cutSessionConsumers(t, rig, hold)
	grace.AwaitArmedAt(t, "the registration's grace for the create of "+sessionID+"'s consumer", graceEnds)
	refusal.letGo()
	testwait.Until(t, "the refused create to be sent again or to end (the last read is how many of its sends reached the fault, and whether it was in flight)", func() (string, bool) {
		sends, inFlight := refusal.calls.Load(), rig.deps.consumers.inFlight(sessionID) != nil
		return fmt.Sprintf("%d sends, in flight %t", sends, inFlight), sends >= 2 || !inFlight
	})
	grace.Advance(consumerCreateGrace)
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)

	hold.Restore()
	recorder := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose consumer create was refused while the connection reconnected answered %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	testwait.Receive(t, "the create of "+sessionID+"'s consumer to land once the hub is back", landed)
	if filters := rig.filters(t, sessionID); len(filters) == 0 {
		t.Fatalf("the registration answered 200 and %s's consumer landed with no filter", sessionID)
	}
}

// A registration whose store request nats.go refused while it reconnected the listener's main
// connection plans its pass again, waits for the connection with the session's lock let go, and
// answers 200 once the hub is back. The row's listener reaches the hub through a hold on its main
// connection alone; its session consumers' connection is direct. The pass's first store call under
// the session's lock is its read of the interest row it writes over (registerPass, UpsertPlanned):
// once that read has found the main connection up (bus.AfterRequestReadUpForTest), the row cuts the
// hold and waits until nats.go reads the connection down, so nats.go refuses the read's send
// (bus.ErrReconnecting). The main client's watch, which would end that read at the drop, is held
// until the session's lock is free (bus.WithLifeEndGateForTest), so the read answers nats.go's
// refusal and not the loss. While the hub is still cut, every reconnect refused, the session's lock
// has no user and the registration has not answered; once the hub is restored the registration
// answers 200, and the listener's log names the pass it made again after the refusal.
//
// The control is registersAgain without its replan after a refusal: the registration answers 503
// `envoy: the message bus did not answer: bus: NATS is reconnecting` once the settle of its filter,
// which waits for the connection, is done.
func TestARegistrationWhoseStoreRequestNATSRefusedWhileReconnectingAnswers200OnceTheHubIsBack(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	gate := make(chan struct{})
	openGate := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(openGate)
	client := setupPublishTestClientOn(t, hold.URL(), bus.WithLifeEndGateForTest(func() { <-gate }))
	rig := newSessionConsumerRigWithConnections(t, client, url, url, nil, nil)
	const sessionID = "ses_store_refused_while_reconnecting_route"
	registration := consumerRegistration(sessionID, "epoch-1")
	rig.subscribe(t, registration)

	conn := client.Connection()
	var cut sync.Once
	refused := make(chan error, 1)
	restoreReadUp := bus.AfterRequestReadUpForTest(func(c *bus.Client) {
		if c != client {
			return
		}
		cut.Do(func() {
			hold.Cut()
			refused <- testwait.InHelper("registration_refused_reconnecting_test", "nats.go to read the listener's main connection down once the hub was cut", func() bool { return !conn.IsConnected() })
		})
	})
	t.Cleanup(restoreReadUp)
	t.Cleanup(hold.Restore)

	answered := postRegistrationAsync(rig, registration)
	if err := testwait.Receive(t, "the registration's first store call under the session's lock to read the main connection up", refused); err != nil {
		t.Fatal(err)
	}
	awaitLockUsers(t, &rig.deps.consumers.locks, sessionID, 0)
	openGate()
	if conn.IsConnected() {
		t.Fatal("the main connection read up again while the hold still refused every reconnect")
	}
	select {
	case recorder := <-answered:
		t.Fatalf("the registration answered %d %s while the main connection was still cut, want it waiting for the connection", recorder.Code, recorder.Body.String())
	default:
	}

	hold.Restore()
	recorder := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose store request was refused while the connection reconnected answered %d %s, want 200 once the hub is back", recorder.Code, recorder.Body.String())
	}
	const again = "listener registers the session again: NATS refused a store request while it reconnected"
	if lines := linesIn(rig.harness.logs.String(), again, map[string]any{"session_id": sessionID}); len(lines) != 1 {
		t.Errorf("the listener logged %d %q lines for %s, want the one pass made again after the refusal", len(lines), again, sessionID)
	}
}

// A registration whose admission read of its session's known-session record lost its request with
// the listener's main connection reads the record again once the hub is back, and answers 200
// (admitRegistration). The row's listener reaches the hub through a hold on its main connection,
// which its known-session store reads the record on, as main opens the store; its session
// consumers' connection is direct. The store's watcher reads nothing of its own while the row runs
// (kvwatch.WithStreamProbeInterval), so the only leader read of the bucket the route's admission
// makes is the one the hold sees. The row registers the session, holds the reply to every leader
// read of the bucket (testnats.ReplyHold.Hold), and sends the session's next registration; once
// the hold has withheld the reply to that registration's admission read, the row cuts the hub,
// refusing every reconnect, and waits until the main connection reads down, which ends the read
// with the loss. While the hub is still cut the registration has not answered; once the hub is
// restored it answers 200, and the listener's log names the read it made again. The routes' bounds
// are held (holdRouteBounds), so no budget ends the wait: the row decides the order, not a time.
//
// The control is the route answering the lost read as it came (no read made again after
// bus.Reconnected): the registration answers 503 `session: the registration's principal is not
// recorded, and the known-session record may name another: read the known-session record of
// <session>: ...: bus: the request was lost with its NATS connection`.
func TestARegistrationWhoseAdmissionReadLostItsConnectionAnswers200OnceTheHubIsBack(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client := setupPublishTestClientOn(t, hold.URL())
	rig := newKnownSessionRigOn(t, client, url)
	replaceWatcher(t, rig.known, "watcher", "known session store", unwrappedKV, kvwatch.WithStreamProbeInterval(backgroundReadsHeld))
	const sessionID = "ses_admission_read_lost"
	registration := consumerRegistration(sessionID, "epoch-1")
	rig.subscribe(t, registration)

	admission := hold.Hold("$JS.API.STREAM.MSG.GET.KV_" + bus.KnownSessionBucket)
	t.Cleanup(hold.Restore)
	answered := postRegistrationAsync(rig.sessionConsumerRig, registration)
	testwait.Receive(t, "the hold to withhold the reply to the admission read of "+sessionID+"'s registration", admission.Withheld())
	hold.Cut()
	testwait.Until(t, "the listener's main connection to read down once the hub was cut (the last read is whether it still read up)", func() (bool, bool) {
		up := client.Connected()
		return up, !up
	})
	select {
	case recorder := <-answered:
		t.Fatalf("the registration answered %d %s while the main connection was still cut, want it waiting for the connection", recorder.Code, recorder.Body.String())
	default:
	}

	hold.Restore()
	recorder := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose admission read lost its connection answered %d %s, want 200 once the hub is back", recorder.Code, recorder.Body.String())
	}
	if lines := linesIn(rig.harness.logs.String(), admissionReadAgain, map[string]any{"session_id": sessionID}); len(lines) != 1 {
		t.Errorf("the listener logged %d %q lines for %s, want the one read made again after the loss", len(lines), admissionReadAgain, sessionID)
	}
}

// An admission whose read the closing of the listener's main connection lost, where the client
// replaced that connection with one it dialled, reads the record again on the connection the
// known-session store moved to, once its move hook has run (admitRegistration, bus.Reconnected).
// The row withholds the read's reply, closes the client's connection itself, and holds the store's
// move hook, as main wires it (knownSessionMoveHook), once the client runs it on the replacement:
// the admission has not answered while the hook is held, and answers nil once it has moved the
// store.
//
// The control is the read on the store's handle unbounded (kv.ReadFromLeader in place of
// bus.BoundedOn): its loss names no handle, so the wait for the connection ends at the
// replacement, and the read made again on the old, closed connection answers `nats: connection
// closed`, which is made again no more.
func TestAnAdmissionReadLostToAReplacedConnectionIsReadAgainOnceTheStoreMoved(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client := setupPublishTestClientOn(t, hold.URL())
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	replaceWatcher(t, known, "watcher", "known session store", unwrappedKV, kvwatch.WithStreamProbeInterval(backgroundReadsHeld))
	logger := logging.New("test")
	move := knownSessionMoveHook(known, logger)
	var held atomic.Bool
	reached, release := make(chan struct{}), make(chan struct{})
	var reachOnce sync.Once
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
		if held.Load() {
			reachOnce.Do(func() { close(reached) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return move(ctx, conn)
	})
	deps := &listenerDeps{known: known, checkCounters: newProductionCheckCounters(metrics.New())}
	const sessionID = "ses_admission_read_replaced"
	old := client.Connection()
	withheld := hold.Hold("$JS.API.STREAM.MSG.GET.KV_" + bus.KnownSessionBucket)
	held.Store(true)
	admitted := make(chan error, 1)
	go func() {
		_, err := deps.admitRegistration(testwait.Context(t), sessionID, "", nil, logger)
		admitted <- err
	}()
	testwait.Receive(t, "the hold to withhold the reply to the admission read of "+sessionID, withheld.Withheld())
	hold.Release()
	old.Close()
	testwait.Receive(t, "the client to run the store's move hook on the connection it dialled in place of the closed one", reached)
	if client.Connection() == old {
		t.Fatal("the client ran its reconnect hooks on the closed connection, want them run on its replacement")
	}
	// An admission that does not wait for the move answers while the hook is held or just after its
	// release, depending on which of its own dial and the client's recovery replaces the connection
	// first, so its answer is checked first and the hold only for a nil answer.
	answeredWhileHeld := len(admitted) > 0
	letGo()
	if err := testwait.Receive(t, "the admission of "+sessionID, admitted); err != nil {
		t.Fatalf("the admission whose read was lost to a replaced connection answered %v, want nil once the store moved", err)
	}
	if answeredWhileHeld {
		t.Fatal("the admission answered nil while the store's move hook was held, want it waiting for the store to move")
	}
}

// admissionReadAgain is the line the listener logs for each admission read it makes again
// (admitRegistration).
const admissionReadAgain = "listener reads the session's known-session record again: the registration's admission read lost its NATS connection, or NATS refused it while it reconnected"

// leaderReadRefusal makes the first leader read of key through the known-session bucket's handle,
// once armed, cut the hub and answer as refuse says, and sends every other read to the bucket
// (bus.LeaderReads). It wraps each handle the store opens (session.WithKnownSessionBucketWrap).
type leaderReadRefusal struct {
	key    string
	armed  atomic.Bool
	refuse func() error
}

func (r *leaderReadRefusal) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(refusingLeaderReads{KeyValue: kv.Legacy(), kv: kv, r: r}, kv.WatchHandle(), kv.Streams())
}

// refusingLeaderReads is one handle leaderReadRefusal wraps: kv is the handle as the store opened
// it, which answers every read the refusal does not take.
type refusingLeaderReads struct {
	natsgo.KeyValue
	kv bus.KeyValue
	r  *leaderReadRefusal
}

func (h refusingLeaderReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == h.r.key && h.r.armed.CompareAndSwap(true, false) {
		return nil, h.r.refuse()
	}
	return h.kv.NewestFromLeader(ctx, key)
}

// A registration whose admission read nats.go refused while it reconnected the listener's main
// connection (bus.ErrReconnecting, not the loss) makes the read again, which waits for that
// connection, and answers 200 once the hub is back (admitRegistration). The row's listener reaches
// the hub through a hold on its main connection, which its known-session store reads the record
// on; the store's handle plants the refusal (leaderReadRefusal): the admission read of the
// session's second registration cuts the hold, waits until nats.go reads the main connection down,
// and answers the refusal nats.go gives a send made then. The main client's watch, which would end
// that read at the drop, is held until the route has taken the read's answer
// (bus.WithLifeEndGateForTest), so the read answers the refusal and not the loss. While the hub is
// still cut the registration has not answered; once the hub is restored it answers 200, and the
// listener's log names the one read it made again. The routes' bounds are held (holdRouteBounds),
// so no budget ends the wait.
//
// The control is the loop that makes again only a read lost with its connection (bus.Reconnected
// alone): the registration answers 503 `… read the known-session record of <session>: bus: NATS
// is reconnecting …`.
func TestARegistrationWhoseAdmissionReadNATSRefusedWhileReconnectingAnswers200OnceTheHubIsBack(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	gate := make(chan struct{})
	openGate := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(openGate)
	client := setupPublishTestClientOn(t, hold.URL(), bus.WithLifeEndGateForTest(func() { <-gate }))
	const sessionID = "ses_admission_read_refused"
	refused := make(chan error, 1)
	refusal := &leaderReadRefusal{key: sessionID, refuse: func() error {
		hold.Cut()
		refused <- testwait.InHelper("registration_refused_reconnecting_test", "nats.go to read the listener's main connection down once the hub was cut", func() bool { return !client.Connected() })
		return reconnectingRefusal()
	}}
	rig := newKnownSessionRigOn(t, client, url)
	rig.deps.known = openKnownSessionsOn(t, client.Conn, time.Now, session.WithKnownSessionBucketWrap(refusal.wrap))
	registration := consumerRegistration(sessionID, "epoch-1")
	rig.subscribe(t, registration)

	refusal.armed.Store(true)
	answered := postRegistrationAsync(rig.sessionConsumerRig, registration)
	if err := testwait.Receive(t, "the admission read of "+sessionID+"'s registration to meet the planted refusal", refused); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the route to take the admission read's refusal: a read made again, or an answer (the last read is how many reads it made again)", func() (int, bool) {
		again := len(linesIn(rig.harness.logs.String(), admissionReadAgain, map[string]any{"session_id": sessionID}))
		return again, again > 0 || len(answered) > 0
	})
	openGate()
	select {
	case recorder := <-answered:
		t.Fatalf("the registration answered %d %s while the main connection was still cut, want it waiting for the connection", recorder.Code, recorder.Body.String())
	default:
	}

	hold.Restore()
	recorder := testwait.Receive(t, "the answer of "+sessionID+"'s registration", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose admission read NATS refused while it reconnected answered %d %s, want 200 once the hub is back", recorder.Code, recorder.Body.String())
	}
	if lines := linesIn(rig.harness.logs.String(), admissionReadAgain, map[string]any{"session_id": sessionID}); len(lines) != 1 {
		t.Errorf("the listener logged %d %q lines for %s, want the one read made again after the refusal", len(lines), admissionReadAgain, sessionID)
	}
}

// A registration pass whose store request nats.go refused while it reconnected the main connection
// is made again (registersAgain), as a pass whose request lost its connection is once that
// connection is back: the refused request sent nothing, and the plan made again reads the bucket's
// row under no lock, a read that waits for the connection within the registration's budget. A
// refusal whose budget has ended, and a wait for the connection that the budget ended, are not made
// again.
//
// The control is registersAgain reading only the loss (bus.Reconnected): it reports false for the
// refusal, and the registration answers it as the bus-unavailable 503.
func TestARegistrationPassWhoseStoreRequestNATSRefusedWhileReconnectingIsMadeAgain(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_store_refused_while_reconnecting"
	logger := logging.New("test")
	if !registersAgain(testwait.Context(t), sessionID, reconnectingRefusal(), logger) {
		t.Errorf("a pass whose store request was refused while the connection reconnected is not made again, want it made again within the budget")
	}
	if !registersAgain(testwait.Context(t), sessionID, &sessionEntryWriteError{cause: reconnectingRefusal()}, logger) {
		t.Errorf("a pass whose session entry write was refused while the connection reconnected is not made again, want it made again within the budget")
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if registersAgain(ended, sessionID, reconnectingRefusal(), logger) {
		t.Errorf("a pass refused while the connection reconnected is made again after its budget ended")
	}
	waitEnded := fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded)
	if registersAgain(ended, sessionID, waitEnded, logger) {
		t.Errorf("a pass whose wait for the connection its budget ended (%v) is made again", waitEnded)
	}
}
