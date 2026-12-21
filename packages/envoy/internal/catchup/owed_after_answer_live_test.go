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

// owedReadHold is the longest the test holds the oldest-owed age's read of the session's mailboxes.
// It is no wait for a fact but the end of the hold, so that a tail check whose answer waits for that
// read is answered, late, rather than held until the test's deadline.
const owedReadHold = 10 * time.Second

// A tail check's answer does not wait for the oldest-owed age: with that age's read of the
// session's mailboxes held, the check is answered while the read is still held, and the
// observation ends once the read is let go.
func TestATailCheckIsAnsweredWhileItsOldestOwedReadIsHeld(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid, _ := r.registerContext(rigSession)
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var expired atomic.Bool
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream != native.MailboxStream || !strings.HasPrefix(read.Subject, native.SessionMailboxPrefix+rigSession+".") {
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
	c := r.client(1, cid)
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := newRequestID()
	body, ctx := encode(t, listenerwire.CatchupTailRequest{RequestID: id}), testnats.Context(t)
	type reply struct {
		data []byte
		err  error
	}
	replies := make(chan reply, 1)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			replies <- reply{err: err}
			return
		}
		replies <- reply{data: msg.Data}
	}()
	got := testwait.Receive(t, "the tail check's answer", replies)
	late := expired.Load()
	close(release)
	if got.err != nil {
		t.Fatalf("ask the tail check: %v", got.err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](got.data)
	if err != nil || answer.RequestID != id || answer.Result == nil {
		t.Fatalf("the tail check answered %q (%v), want its registered result", got.data, err)
	}
	testwait.Until(t, "the replica to run no handler once the oldest-owed read is let go", func() (int64, bool) {
		n := catchup.HandlersRunning(a.service)
		return n, n == 0
	})
	select {
	case <-held:
	default:
		t.Fatal("the tail check read none of the session's mailboxes for its oldest-owed age, so nothing was held")
	}
	if late {
		t.Errorf("the tail check was answered only once its oldest-owed read had been held %s: the answer waited for the gauge", owedReadHold)
	}
}
