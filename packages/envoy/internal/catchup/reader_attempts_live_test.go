//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// heldAtFirstFrame is a Framed hook that holds the read of request id at its first frame: it
// closes framed, then waits until release closes or ctx, the read's own bound, ends.
func heldAtFirstFrame(id string, framed, release chan struct{}) func(context.Context, listenerwire.CatchupQueuedRequest, uint64) {
	var once sync.Once
	return func(ctx context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
		if request.Request.RequestID != id {
			return
		}
		once.Do(func() {
			close(framed)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}
}

// A run's answer is published within the minute after its reads end, and deleting its reader is no
// read: with the reader's delete held at the proxy, the minute the answer is due in ends within one
// minute of that delete's send, which comes after the reads.
func TestARunsAnswerMinuteStartsAsItsReadsEnd(t *testing.T) {
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	id := newRequestID()
	framed, armed := make(chan struct{}), make(chan struct{})
	due := make(chan time.Time, 1)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		Framed: heldAtFirstFrame(id, framed, armed),
		Answering: func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
			if request.Request.RequestID == id {
				deadline, _ := ctx.Deadline()
				due <- deadline
			}
		},
	}})
	c := r.client(1, cid)
	c.send(own(id, 0))
	testwait.Receive(t, "the read's frame", framed)
	readers := r.readers()
	if len(readers) != 1 {
		t.Fatalf("ENVOY_MAILBOXES holds the consumers %v during the read, want its one reader", readers)
	}
	held := a.proxy.Withhold("$JS.API.CONSUMER.DELETE."+native.MailboxStream+"."+readers[0], "")
	t.Cleanup(held.Release)
	close(armed)
	testwait.Receive(t, "the reader's delete to be sent", held.Held())
	sent := time.Now()
	deadline := testwait.Receive(t, "the run's answer to be due", due)
	if !deadline.Before(sent.Add(time.Minute)) {
		t.Errorf("the answer's minute ends %s after the reader's delete was sent, want less than a minute: the minute starts as the reads end, before that delete", deadline.Sub(sent))
	}
	held.Release()
	answer, _ := c.answerOf(id)
	resultOf(t, "the run whose reader's delete was held", id, answer)
}

// A read whose recapture of ENVOY_MAILBOXES' identity, after its frames, draws no answer fails: its
// frames named an identity no read confirmed, so it answers unavailable, not its result.
func TestAReadWhoseIdentityRecaptureFailsIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	id := newRequestID()
	framed, armed := make(chan struct{}), make(chan struct{})
	a := r.start("a", 0, replicaConfig{
		env:   []string{catchup.ReadBoundSetting + "=3s"},
		hooks: catchup.Hooks{Framed: heldAtFirstFrame(id, framed, armed)},
	})
	c := r.client(1, cid)
	c.send(own(id, 0))
	testwait.Receive(t, "the read's frame", framed)
	held := a.proxy.Withhold("$JS.API.STREAM.INFO."+native.MailboxStream, "")
	t.Cleanup(held.Release)
	close(armed)
	answer, _ := c.answerOf(id)
	held.Release()
	select {
	case <-held.Held():
	default:
		t.Fatal("the read read ENVOY_MAILBOXES' state no more after its frame, so nothing recaptured its identity")
	}
	refusedUnavailable(t, "the read whose identity recapture drew no answer", id, answer)
}

// A read that reaches its bound still checks its identity: one whose identity changed while it ran
// starts again from a new capture, and its answer names the new identity, never the one its first
// frames went out under.
func TestABoundEndedReadWhoseIdentityChangedStartsAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	for range 2 {
		r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid})
	}
	id := newRequestID()
	framed, changed := make(chan struct{}), make(chan struct{})
	r.start("a", 0, replicaConfig{
		env: []string{catchup.ReadBoundSetting + "=5s"},
		hooks: catchup.Hooks{Framed: func() func(context.Context, listenerwire.CatchupQueuedRequest, uint64) {
			var once sync.Once
			return func(ctx context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
				if request.Request.RequestID != id {
					return
				}
				once.Do(func() {
					close(framed)
					<-changed
					<-ctx.Done()
				})
			}
		}()},
	})
	c := r.client(1, cid)
	old := r.writer.MailboxIdentity()
	c.send(own(id, 0))
	testwait.Receive(t, "the read's first frame", framed)
	r.writer.SetMailboxIdentity("identity-after-the-change")
	close(changed)
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the bound-ended read whose identity changed", id, answer)
	if result.MailboxStreamID != "identity-after-the-change" || !result.BoundEnded {
		t.Errorf("the read whose identity changed from %q before it reached its bound answered %s, want bound_ended under the new identity", old, encoded(answer))
	}
}

// An operator's replay whose identity changes while it runs starts again from a new capture: its
// answer names the new identity and its last frame.
func TestAReplayWhoseIdentityChangesDuringItStartsAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	id := newRequestID()
	framed, changed := make(chan struct{}), make(chan struct{})
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{Framed: heldAtFirstFrame(id, framed, changed)}})
	r.client(1, cid)
	subject, err := listenerwire.CatchupReplaySubject(replayOperator)
	if err != nil {
		t.Fatalf("the replay subject: %v", err)
	}
	operator := r.cluster.Connect(t, 2, r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	type reply struct {
		msg *natsgo.Msg
		err error
	}
	replies := make(chan reply, 1)
	body, ctx := encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: cid, AfterSeq: 0}), testnats.Context(t)
	go func() {
		msg, err := operator.RequestWithContext(ctx, subject, body)
		replies <- reply{msg, err}
	}()
	testwait.Receive(t, "the replay's first frame", framed)
	r.writer.SetMailboxIdentity("identity-after-the-change")
	close(changed)
	got := testwait.Receive(t, "the replay's answer", replies)
	if got.err != nil {
		t.Fatalf("ask the replay as the operator: %v", got.err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](got.msg.Data)
	if err != nil {
		t.Fatalf("the replay's answer %q does not decode: %v", got.msg.Data, err)
	}
	if answer.Result == nil || answer.Result.MailboxStreamID != "identity-after-the-change" || answer.Result.LastFrameSeq != copies[1] {
		t.Errorf("the replay whose identity changed answered %s, want its last frame %d under the new identity", got.msg.Data, copies[1])
	}
}

// An inherited read whose recapture of ENVOY_MAILBOXES' identity, after its selection, draws no
// answer fails as a catch-up read does: it answers unavailable, not its result. The recapture ends at
// the replica's request timeout, a second into the read's 3-second bound, so a build that went on
// past it would still answer its result in time.
func TestAnInheritedReadWhoseIdentityRecaptureFailsIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), "pgone"+strings.Repeat("s", native.NativeSessionIDMaxBytes-5))...)
	var proxy atomic.Pointer[testnats.Proxy]
	holds := make(chan *testnats.Withheld, 1)
	var once sync.Once
	a := r.start("a", 0, replicaConfig{
		chain: chains,
		env:   []string{catchup.ReadBoundSetting + "=3s"},
		hooks: catchup.Hooks{RequestTimeout: time.Second, Captured: func(_ context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
			if request.Inherited != nil {
				once.Do(func() { holds <- proxy.Load().Withhold("$JS.API.STREAM.INFO."+native.MailboxStream, "") })
			}
		}},
	})
	proxy.Store(a.proxy)
	cid, _ := r.registerContext(rigSession)
	c := r.client(1, cid)
	answer, _ := c.inherit("", native.ProgressReport{})
	held := testwait.Receive(t, "the inherited read's capture", holds)
	held.Release()
	select {
	case <-held.Held():
	default:
		t.Fatal("the inherited read read ENVOY_MAILBOXES' state no more after its capture, so nothing recaptured its identity")
	}
	if answer.Result != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable {
		t.Errorf("the inherited read whose identity recapture drew no answer was answered %s, want unavailable", encoded(answer))
	}
}

// A reader reads only its own filter: when the captured tail is a copy of another mailbox behind a
// backlog of that mailbox's copies, the reader is delivered none of them, and still completes
// through the tail with every copy of its own.
func TestAReaderIsDeliveredNoCopyOfItsTailsOtherMailbox(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	cid := r.ownContext()
	mailbox, err := native.SessionMailboxSubject(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	other := newContext()
	var tail uint64
	for range 40 {
		tail = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_witness", ContextID: other})
	}
	var delivered, foreign atomic.Int64
	restore := catchup.AnswerReaderReadsForTest(a.service, func(_ bus.ReaderRead, consumer func() ([]bus.SubjectMessage, uint64, error)) ([]bus.SubjectMessage, uint64, error) {
		batch, pending, err := consumer()
		for _, msg := range batch {
			delivered.Add(1)
			if msg.Subject != mailbox {
				foreign.Add(1)
			}
		}
		return batch, pending, err
	})
	defer restore()
	c := r.client(1, cid)
	id := newRequestID()
	c.send(own(id, 0))
	answer, end := c.answerOf(id)
	result := resultOf(t, "the read whose tail is another mailbox's copy", id, answer)
	var got []uint64
	for _, frame := range c.framesOf(id, end) {
		got = append(got, frame.frame.Sequence)
	}
	if len(got) != len(copies) || got[0] != copies[0] || got[1] != copies[1] || result.LastFrameSeq != copies[1] || result.TailSeq != copies[1] || result.BoundEnded {
		t.Errorf("the read answered %s with frames %v, want its copies %v and mailbox tail %d below unrelated stream tail %d", encoded(answer), got, copies, copies[1], tail)
	}
	if delivered.Load() == 0 {
		t.Fatal("the reader was delivered nothing, so its filter was never read")
	}
	if n := foreign.Load(); n != 0 {
		t.Errorf("the reader was delivered %d copies of the tail's other mailbox, want none: that mailbox's backlog is no part of the read", n)
	}
}

// heldFirstReaderDelete holds back, at a's proxy, the delete of the one reader ENVOY_MAILBOXES holds
// now, that of a read's first attempt, and answers that reader's name, the hold, and the moment the
// test saw the delete sent.
func heldFirstReaderDelete(t *testing.T, r *rig, a *replica) (string, *testnats.Withheld, <-chan time.Time) {
	t.Helper()
	a.requireProxies(t)
	readers := r.readers()
	if len(readers) != 1 {
		t.Fatalf("ENVOY_MAILBOXES holds the consumers %v during the first attempt, want its one reader", readers)
	}
	held := a.proxy.Withhold("$JS.API.CONSUMER.DELETE."+native.MailboxStream+"."+readers[0], "")
	t.Cleanup(held.Release)
	sent := make(chan time.Time, 1)
	go func() {
		select {
		case <-held.Held():
			sent <- time.Now()
		case <-t.Context().Done():
		}
	}()
	return readers[0], held, sent
}

// readersDeletedAfterTheAnswer fails t unless, once a read whose first attempt's reader's delete
// is held has answered, that delete has been sent and ENVOY_MAILBOXES holds that reader alone, the
// later attempt's deleted before the answer, and then holds no reader once the held delete reaches
// the server.
func readersDeletedAfterTheAnswer(t *testing.T, r *rig, first string, held *testnats.Withheld) {
	t.Helper()
	select {
	case <-held.Held():
	default:
		t.Fatalf("the first attempt's reader %s was not deleted before the answer", first)
	}
	if left := r.readers(); !slices.Equal(left, []string{first}) {
		t.Fatalf("ENVOY_MAILBOXES holds the consumers %v once the read answered, want the first attempt's reader %s alone, whose delete is held", left, first)
	}
	held.Release()
	testwait.Until(t, "ENVOY_MAILBOXES to hold no reader of either attempt", func() ([]string, bool) {
		left := r.readers()
		return left, len(left) == 0
	})
}

// A read whose identity changed after its first attempt's frames starts again at once and deletes
// no reader within its reads: with the first attempt's reader's delete held at the proxy for the
// whole of that delete's own bound, the second attempt still reads to its tail within D, the
// answer's minute starts as the reads end, before that delete was sent, and every attempt's reader
// is deleted after.
func TestAReadWhoseIdentityChangedDeletesNoReaderWithinItsBound(t *testing.T) {
	const bound = 5 * time.Second
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	id := newRequestID()
	framed, changed := make(chan struct{}), make(chan struct{})
	started, due := make(chan time.Time, 1), make(chan time.Time, 1)
	a := r.start("a", 0, replicaConfig{
		env: []string{catchup.ReadBoundSetting + "=" + bound.String()},
		hooks: catchup.Hooks{
			Started: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
				if request.Request.RequestID == id {
					started <- time.Now()
				}
			},
			Framed: heldAtFirstFrame(id, framed, changed),
			Answering: func(ctx context.Context, request listenerwire.CatchupQueuedRequest) {
				if request.Request.RequestID == id {
					deadline, _ := ctx.Deadline()
					due <- deadline
				}
			},
		},
	})
	c := r.client(1, cid)
	c.send(own(id, 0))
	testwait.Receive(t, "the first attempt's first frame", framed)
	first, held, deleteSent := heldFirstReaderDelete(t, r, a)
	r.writer.SetMailboxIdentity("identity-after-the-change")
	close(changed)
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the read whose identity changed while its first reader's delete was held", id, answer)
	if result.MailboxStreamID != "identity-after-the-change" || result.LastFrameSeq != copies[1] || result.BoundEnded {
		t.Errorf("the read whose identity changed answered %s, want its last frame %d under the new identity, within its bound", encoded(answer), copies[1])
	}
	readsEnded := testwait.Receive(t, "the run's answer to be due", due).Add(-time.Minute)
	if took := readsEnded.Sub(testwait.Receive(t, "the run's start", started)); took > bound {
		t.Errorf("the reads ended %s after the run started, past the read bound %s", took, bound)
	}
	select {
	case <-held.Held():
		if at := testwait.Receive(t, "the moment the first attempt's reader's delete was seen", deleteSent); at.Before(readsEnded) {
			t.Errorf("the first attempt's reader's delete was sent %s before the reads ended, where the answer's minute starts: the reads waited for it", readsEnded.Sub(at))
		}
	default:
	}
	readersDeletedAfterTheAnswer(t, r, first, held)
}

// An operator's replay whose identity changed after its first attempt's frames starts again at once
// and deletes no reader within its read: with the first attempt's reader's delete held at the proxy
// for the whole of that delete's own bound, the second attempt still reads to its tail within D,
// and every attempt's reader is deleted after.
func TestAReplayWhoseIdentityChangedDeletesNoReaderWithinItsBound(t *testing.T) {
	r := newRig(t, rigConfig{})
	cid := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: cid}))
	}
	id := newRequestID()
	framed, changed := make(chan struct{}), make(chan struct{})
	a := r.start("a", 0, replicaConfig{
		env:   []string{catchup.ReadBoundSetting + "=5s"},
		hooks: catchup.Hooks{Framed: heldAtFirstFrame(id, framed, changed)},
	})
	r.client(1, cid)
	subject, err := listenerwire.CatchupReplaySubject(replayOperator)
	if err != nil {
		t.Fatalf("the replay subject: %v", err)
	}
	operator := r.cluster.Connect(t, 2, r.cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	type reply struct {
		msg *natsgo.Msg
		err error
	}
	replies := make(chan reply, 1)
	body, ctx := encode(t, listenerwire.CatchupReplayRequest{RequestID: id, SessionID: rigSession, ContextID: cid, AfterSeq: 0}), testnats.Context(t)
	go func() {
		msg, err := operator.RequestWithContext(ctx, subject, body)
		replies <- reply{msg, err}
	}()
	testwait.Receive(t, "the replay's first frame", framed)
	first, held, _ := heldFirstReaderDelete(t, r, a)
	r.writer.SetMailboxIdentity("identity-after-the-change")
	close(changed)
	got := testwait.Receive(t, "the replay's answer", replies)
	if got.err != nil {
		t.Fatalf("ask the replay as the operator: %v", got.err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupReplayAnswer](got.msg.Data)
	if err != nil {
		t.Fatalf("the replay's answer %q does not decode: %v", got.msg.Data, err)
	}
	if answer.Result == nil || answer.Result.MailboxStreamID != "identity-after-the-change" || answer.Result.LastFrameSeq != copies[1] || answer.Result.BoundEnded {
		t.Fatalf("the replay whose identity changed while its first reader's delete was held answered %s, want its last frame %d under the new identity, within its bound", got.msg.Data, copies[1])
	}
	readersDeletedAfterTheAnswer(t, r, first, held)
}
