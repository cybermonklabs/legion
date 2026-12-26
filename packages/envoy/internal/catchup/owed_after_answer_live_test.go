//go:build natslive

package catchup_test

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// owedReadHold is the longest the tests hold the oldest-owed age's read of the session's mailboxes.
// It is no wait for a fact but the end of the hold, so that a tail check whose answer waits for that
// read is answered, late, rather than held until the test's deadline.
const owedReadHold = 10 * time.Second

// inFlightSeries is the gauge of the catch-up requests whose handler runs now.
const inFlightSeries = "envoy_catchup_requests_in_flight"

// heldOwedRead holds the oldest-owed age's first read of rigSession's mailboxes on a's pinned
// connection until release closes or owedReadHold ends, and answers the channel that closes as that
// read is held and a reading of whether the hold ended by itself.
func heldOwedRead(t *testing.T, a *replica, release <-chan struct{}) (<-chan struct{}, func() bool) {
	t.Helper()
	held := make(chan struct{})
	var once sync.Once
	var expired atomic.Bool
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream != native.MailboxStream || read.Seq == 0 || !strings.HasPrefix(read.Subject, native.SessionMailboxPrefix+rigSession+".") {
			return leader()
		}
		once.Do(func() { close(held) })
		select {
		case <-release:
		case <-time.After(owedReadHold):
			expired.Store(true)
		}
		return leader()
	})
	return held, expired.Load
}

// askTail sends a tail check of c, and answers its request id and the channel its answer comes on.
func askTail(t *testing.T, c *client) (string, <-chan tailReply) {
	t.Helper()
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := newRequestID()
	body, ctx := encode(t, listenerwire.CatchupTailRequest{RequestID: id}), testnats.Context(t)
	replies := make(chan tailReply, 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			replies <- tailReply{err: err}
			return
		}
		replies <- tailReply{data: msg.Data}
	}()
	return id, replies
}

// tailReply is a tail check's answer as its request took it.
type tailReply struct {
	data []byte
	err  error
}

// A tail check's answer does not wait for the oldest-owed age, and the age's reads are no request:
// with that age's read of the session's mailboxes held, the check is answered and the in-flight
// gauge reads no request while the read is still held, and the observation ends once the read is
// let go.
func TestATailCheckIsAnsweredWhileItsOldestOwedReadIsHeld(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid, _ := r.registerContext(rigSession)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	release := make(chan struct{})
	var released sync.Once
	t.Cleanup(func() { released.Do(func() { close(release) }) })
	held, expired := heldOwedRead(t, a, release)
	id, replies := askTail(t, r.client(1, cid))
	got := testwait.Receive(t, "the tail check's answer", replies)
	if expired() {
		t.Errorf("the tail check was answered only once its oldest-owed read had been held %s: the answer waited for the gauge", owedReadHold)
	}
	if got.err != nil {
		t.Fatalf("ask the tail check: %v", got.err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](got.data)
	if err != nil || answer.RequestID != id || answer.Result == nil {
		t.Fatalf("the tail check answered %q (%v), want its registered result", got.data, err)
	}
	testwait.Until(t, "the oldest-owed observation to read the session's mailboxes, or to end", func() (int64, bool) {
		select {
		case <-held:
			return 1, true
		default:
		}
		n, _ := catchup.OwedObservationsRunning(a.service)
		return n, n == 0
	})
	select {
	case <-held:
	default:
		t.Fatal("the tail check read none of the session's mailboxes for its oldest-owed age, so nothing was held")
	}
	testwait.Until(t, "the in-flight gauge to read no request once the tail check is answered", func() (int64, bool) {
		n := scrape(t, a.service).values[inFlightSeries]
		return n, n == 0
	})
	if expired() {
		t.Errorf("%s read no request only once the oldest-owed read's hold of %s had ended: it counted the observation as a request", inFlightSeries, owedReadHold)
	}
	if running, _ := catchup.OwedObservationsRunning(a.service); running != 1 {
		t.Errorf("%d oldest-owed observations run while the tail check's read is held, want its one", running)
	}
	released.Do(func() { close(release) })
	testwait.Until(t, "the oldest-owed observation to end once its read is let go", func() (int64, bool) {
		n, _ := catchup.OwedObservationsRunning(a.service)
		return n, n == 0
	})
}

// Stop waits for a tail check's oldest-owed observation, which no request counts: with that
// observation's read held, Stop returns only once the read's hold has ended.
func TestStopWaitsForATailChecksOldestOwedObservation(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid, _ := r.registerContext(rigSession)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	held, expired := heldOwedRead(t, a, nil)
	_, replies := askTail(t, r.client(1, cid))
	testwait.Receive(t, "the oldest-owed read to be held", held)
	if got := testwait.Receive(t, "the tail check's answer", replies); got.err != nil {
		t.Fatalf("ask the tail check: %v", got.err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- a.service.Stop(testwait.Context(t)) }()
	if err := testwait.Receive(t, "the replica's stop", stopped); err != nil {
		t.Fatalf("stop the replica: %v", err)
	}
	if !expired() {
		t.Errorf("Stop returned while the tail check's oldest-owed read was still held: it did not wait for the observation")
	}
}
