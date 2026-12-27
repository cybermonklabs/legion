//go:build natslive

package catchup_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

const (
	activeReadersSeries  = "envoy_catchup_active_readers"
	answersGivenUpSeries = "envoy_catchup_answers_given_up_total"
)

type queuedReplyHold struct {
	r                         *rig
	a                         *replica
	cid, id, reply            string
	copied                    uint64
	run, minute               context.Context
	goroutine                 uint64
	dropping, dropped         <-chan struct{}
	releaseFlush, releaseDrop func()
}

func holdQueuedReply(t *testing.T, config replicaConfig) *queuedReplyHold {
	t.Helper()
	r := newRig(t, rigConfig{})
	id := newRequestID()
	runs, minutes, goroutines := make(chan context.Context, 1), make(chan context.Context, 1), make(chan uint64, 1)
	flushing, flush := make(chan struct{}, 1), make(chan struct{})
	dropping, drop := make(chan struct{}, 1), make(chan struct{})
	dropped := make(chan struct{})
	var flushArmed, dropArmed, stopping atomic.Bool
	var started, answering, settled sync.Once
	config.hooks = catchup.Hooks{
		Started: func(ctx context.Context, _ listenerwire.CatchupQueuedRequest) {
			started.Do(func() {
				goroutines <- goroutinetest.ID()
				runs <- ctx
			})
		},
		Answering: func(ctx context.Context, _ listenerwire.CatchupQueuedRequest) {
			answering.Do(func() {
				minutes <- ctx
				flushArmed.Store(true)
			})
		},
		FlushHeld: func(context.Context, string) {
			if flushArmed.CompareAndSwap(true, false) {
				flushing <- struct{}{}
				<-flush
			}
		},
		WorkDropping: func(ctx context.Context) {
			if !dropArmed.CompareAndSwap(true, false) {
				return
			}
			stopping.Store(true)
			dropping <- struct{}{}
			select {
			case <-drop:
			case <-ctx.Done():
			}
		},
		WorkSettled: func(_ context.Context, running bool) {
			if stopping.Load() && !running {
				settled.Do(func() { close(dropped) })
			}
		},
	}
	h := &queuedReplyHold{
		r: r, a: r.start("a", 0, config), cid: r.ownContext(), id: id, dropping: dropping, dropped: dropped,
		releaseFlush: sync.OnceFunc(func() { close(flush) }),
		releaseDrop:  sync.OnceFunc(func() { close(drop) }),
	}
	t.Cleanup(h.releaseDrop)
	t.Cleanup(h.releaseFlush)
	c := r.client(1, h.cid)
	const body = `{"copy":"sent before the answer"}`
	h.copied = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: h.cid, Data: []byte(body)})
	dropArmed.Store(true)
	h.reply = r.queue(rigSession, h.cid, own(id, 0))
	h.run = testwait.Receive(t, "the queued request's run", runs)
	h.goroutine = testwait.Receive(t, "the goroutine of the queued request's run", goroutines)
	h.minute = testwait.Receive(t, "the queued request's answer to fall due", minutes)
	testwait.Receive(t, "the flush before the queued request's answer", flushing)
	framed := waitFor(t, "the held request's content to reach the session before its answer", c.log, func(log []delivery) (delivery, bool) {
		for _, d := range log {
			if d.isFrame() && d.msg.Header.Get(native.HeaderFrameRequest) == id {
				return d, true
			}
		}
		return delivery{}, false
	})
	if framed.err != nil || framed.frame.Sequence != h.copied || framed.frame.Item.Type != native.ItemTypeCopy || string(framed.msg.Data) != body {
		t.Fatalf("the held request delivered frame %+v with body %q (%v), want copy %d with body %q", framed.frame, framed.msg.Data, framed.err, h.copied, body)
	}
	return h
}

func (h *queuedReplyHold) stoppedServing(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the stop of serving to reach the consumptions", h.dropping)
	h.requireRunning(t)
}

func (h *queuedReplyHold) requireRunning(t *testing.T) {
	t.Helper()
	if n, err := counter(t, h.a.service, activeReadersSeries), h.run.Err(); n != 1 || err != nil {
		t.Fatalf("the replica runs %d requests, and the held run's context reads %v, want the one run under a live context", n, err)
	}
}

func (h *queuedReplyHold) readBadConfirmation(t *testing.T, record string) uint64 {
	t.Helper()
	ack, err := h.r.js.Publish(testnats.Context(t), native.CatchupVisibilitySubject, []byte(record))
	if err != nil {
		t.Fatal(err)
	}
	if err := catchup.ConfirmationTryForTest(testnats.Context(t), h.a.service); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the replica to refuse the record's form", func() (int64, bool) {
		n := counter(t, h.a.service, catchup.RecordFormRefusedSeries)
		return n, n > 0
	})
	return ack.Sequence
}

func (h *queuedReplyHold) endRun(t *testing.T) int {
	t.Helper()
	h.releaseFlush()
	testwait.Until(t, "the queued request's run to end", func() (int64, bool) {
		n := counter(t, h.a.service, activeReadersSeries)
		return n, n == 0
	})
	if err := catchup.FlushForTest(testnats.Context(t), h.a.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	return h.a.count(t, h.reply)
}

func (h *queuedReplyHold) requireHandedBack(t *testing.T) {
	t.Helper()
	if n := h.endRun(t); n != 0 {
		t.Fatalf("the replica published %d answers after the refusal, want none", n)
	}
	h.releaseDrop()
	testwait.Receive(t, "the stop of the consumptions", h.dropped)
	givenUp := counter(t, h.a.service, answersGivenUpSeries)
	queue, acknowledged := h.r.requests().State, h.r.durable().AckFloor.Stream
	if givenUp != 0 || queue.Msgs != 1 || acknowledged >= queue.LastSeq {
		t.Fatalf("after the refusal the replica gave up %d answers, and the queue holds %d requests with %d of %d acknowledged; want none given up and the request still owed",
			givenUp, queue.Msgs, acknowledged, queue.LastSeq)
	}
}

func (h *queuedReplyHold) requireAnsweredByAnother(t *testing.T, b *replica) {
	t.Helper()
	result := resultOf(t, "the request handed back", h.id, h.r.queuedAnswerOf(h.id))
	if result.LastFrameSeq != h.copied {
		t.Errorf("the other replica's answer names the last frame %d, want the copy %d", result.LastFrameSeq, h.copied)
	}
	h.r.idle(h.cid)
	if err := catchup.FlushForTest(testnats.Context(t), b.service); err != nil {
		t.Fatalf("flush the other replica's connections: %v", err)
	}
	if n := b.count(t, h.reply); n == 0 {
		t.Error("the other replica published no answer to the request handed back")
	}
	if n := h.a.count(t, h.reply); n != 0 {
		t.Errorf("the replica that handed the request back published %d answers, want none", n)
	}
}

type heldHubCheck struct {
	armed    atomic.Bool
	checking chan struct{}
	release  func()
	gate     bus.HubGateMaker
}

func holdHubCheck(t *testing.T, rule natsversion.HubRule) *heldHubCheck {
	judge := make(chan struct{})
	held := &heldHubCheck{checking: make(chan struct{}), release: sync.OnceFunc(func() { close(judge) })}
	var first sync.Once
	held.gate = func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		if len(clients) < 2 || !held.armed.Load() {
			return bus.NewHubGateForTest(t, service, natsversion.HubRule{}, clients...)
		}
		first.Do(func() {
			close(held.checking)
			<-judge
		})
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
	return held
}

func (held *heldHubCheck) arm(service *catchup.Service) {
	held.armed.Store(true)
	forgotten := make(chan struct{})
	go func() {
		defer close(forgotten)
		catchup.ForgetHubVerdictForTest(service)
	}()
	select {
	case <-forgotten:
	case <-held.checking:
	}
}

func parkedAt(stack, state, frame string) bool {
	header, frames, _ := strings.Cut(stack, "\n")
	innermost, _, _ := strings.Cut(frames, "\n")
	return strings.Contains(header, "["+state) && strings.Contains(innermost, frame)
}

func (h *queuedReplyHold) awaitRefusedSend(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the run to pause after a refused send", func() (string, bool) {
		stack, _ := goroutinetest.Trace(h.goroutine)
		return stack, parkedAt(stack, "select", ".(*Service).publishAnswer(")
	})
}

func (h *queuedReplyHold) awaitAnswerOrHubCheck(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the run to publish its answer or to wait in a hub check", func() (string, bool) {
		stack, live := goroutinetest.Trace(h.goroutine)
		if h.a.count(t, h.reply) > 0 {
			return stack, true
		}
		if !live {
			t.Fatal("the run ended with no answer published and no hub check asked")
		}
		asked := strings.Contains(stack, ".(*Service).publishAnswer(") && strings.Contains(stack, ".(*Service).checkHub(")
		return stack, asked && (parkedAt(stack, "select", ".(*Service).checkHub(") || parkedAt(stack, "chan receive", ".holdHubCheck."))
	})
}

func TestABadConfirmationDuringAQueuedAnswersFlushLeavesTheRequestToAnotherReplica(t *testing.T) {
	t.Parallel()
	h := holdQueuedReply(t, replicaConfig{})
	runs := newHeldRuns(func(request listenerwire.CatchupQueuedRequest) bool { return request.Request.RequestID == h.id })
	var park atomic.Bool
	parked := make(chan struct{}, 1)
	b := h.r.start("b", 1, replicaConfig{hooks: catchup.Hooks{
		Started: runs.startedHook("b"),
		WriterTurn: func(ctx context.Context) {
			if park.Load() {
				parked <- struct{}{}
				<-ctx.Done()
			}
		},
	}})
	park.Store(true)
	testwait.Receive(t, "the serving replica's confirmation reader to park before the bad record", parked)
	const bad = `{"form":3,"stream_id":7}`
	stored := h.readBadConfirmation(t, bad)
	h.stoppedServing(t)
	h.requireHandedBack(t)
	runs.waitUntil(t, "the serving replica to hold the same handed-back request", func(holding, _ map[string]int, _ map[string][]string) bool {
		return holding["b"] == 1
	})
	runs.releaseRun(h.id)
	h.requireAnsweredByAnother(t, b)
	newest, err := (&bus.Client{Conn: h.r.operator}).LastBySubject(testnats.Context(t), native.ControlStream, native.CatchupVisibilitySubject)
	if err != nil || newest.Sequence != stored || string(newest.Data) != bad {
		t.Fatalf("the newest confirmation is %d %s (%v), want the bad record still stored at %d", newest.Sequence, newest.Data, err, stored)
	}
	if refused, serving := counter(t, b.service, catchup.RecordFormRefusedSeries), catchup.ServingForTest(b.service); refused != 0 || !serving {
		t.Fatalf("the other replica refused %d confirmation records and serves %t, want no bad-record read and still serving", refused, serving)
	}
}

func TestAQueuedAnswerWhoseStorageConnectionMovesToARefusedServerIsLeftToAnotherReplica(t *testing.T) {
	t.Parallel()
	hub := holdHubCheck(t, heldRule())
	defer hub.release()
	h := holdQueuedReply(t, replicaConfig{hubGate: hub.gate, announce: all(announced(listedBuild)).apply})
	announced(unlistedBuild)(h.a.proxy)
	hub.armed.Store(true)
	storage := catchup.StoreClientForTest(h.a.service)
	if err := storage.Connection().ForceReconnect(); err != nil {
		t.Fatalf("move the storage connection: %v", err)
	}
	testwait.Receive(t, "the replica's own check of the move", hub.checking)
	testwait.Until(t, "the storage connection to stand on the refused server", func() (natsversion.HubBuild, bool) {
		build, err := storage.HubBuild(testwait.Context(t))
		return build, err == nil && build == unlistedBuild
	})
	h.requireRunning(t)
	h.releaseFlush()
	h.awaitAnswerOrHubCheck(t)
	hub.release()
	h.requireHandedBack(t)
	h.requireAnsweredByAnother(t, h.r.start("b", 1, replicaConfig{}))
}

func holdBetweenTries(t *testing.T, config replicaConfig) *queuedReplyHold {
	t.Helper()
	h := holdQueuedReply(t, config)
	h.a.answer.Cut()
	h.awaitAnswering(t, false)
	h.stoppedServing(t)
	h.releaseFlush()
	h.awaitRefusedSend(t)
	h.requireRunning(t)
	return h
}

func (h *queuedReplyHold) restoreAnswering(t *testing.T) {
	t.Helper()
	h.a.answer.Restore()
	h.awaitAnswering(t, true)
}

func (h *queuedReplyHold) awaitAnswering(t *testing.T, connected bool) {
	t.Helper()
	client := catchup.AnswerClientForTest(h.a.service)
	testwait.Until(t, "the answering connection to drop or to stand again (the last read is whether it stands)", func() (bool, bool) {
		stands := client.Connected()
		return stands, stands == connected
	})
}

func TestABadConfirmationBetweenTwoTriesOfAQueuedAnswerHandsTheRequestBack(t *testing.T) {
	t.Parallel()
	h := holdBetweenTries(t, replicaConfig{})
	h.readBadConfirmation(t, `{"form":4,"stream_id":"control","confirmed":1}`)
	h.restoreAnswering(t)
	h.requireHandedBack(t)
}

func TestAHubRefusalBetweenTwoTriesOfAQueuedAnswerHandsTheRequestBack(t *testing.T) {
	t.Parallel()
	hub := holdHubCheck(t, heldRule())
	defer hub.release()
	h := holdBetweenTries(t, replicaConfig{hubGate: hub.gate})
	hub.arm(h.a.service)
	testwait.Receive(t, "a hub check of the replica to be held", hub.checking)
	h.restoreAnswering(t)
	h.awaitAnswerOrHubCheck(t)
	hub.release()
	h.requireHandedBack(t)
}

func TestAQueuedAnswerWhoseMinuteEndsInItsHubCheckIsGivenUp(t *testing.T) {
	t.Parallel()
	hub := holdHubCheck(t, natsversion.HubRule{})
	defer hub.release()
	h := holdQueuedReply(t, replicaConfig{hubGate: hub.gate, configure: func(c *catchup.Config) { catchup.SetAnswerMinute(c, 10*time.Second) }})
	hub.arm(h.a.service)
	h.releaseFlush()
	testwait.Receive(t, "a hub check to wait before the answer", hub.checking)
	testwait.Receive(t, "the answer's minute to end", h.minute.Done())
	hub.release()
	if n := h.endRun(t); n != 0 {
		t.Errorf("the replica published %d answers after the minute, want none", n)
	}
	h.r.idle(h.cid)
	if n := counter(t, h.a.service, answersGivenUpSeries); n != 1 {
		t.Errorf("the replica gave up %d answers, want 1", n)
	}
}

func TestAStopOfServingOnAHealthyHubLetsAQueuedRunAnswer(t *testing.T) {
	t.Parallel()
	h := holdQueuedReply(t, replicaConfig{})
	catchup.SetReplyPrefixForTest(h.a.service, false)
	h.stoppedServing(t)
	if n := h.endRun(t); n == 0 {
		t.Fatal("the replica published no answer, want the held run's")
	}
	result := resultOf(t, "the request whose replica stopped serving", h.id, h.r.queuedAnswerOf(h.id))
	if result.LastFrameSeq != h.copied {
		t.Errorf("the answer names the last frame %d, want the copy %d", result.LastFrameSeq, h.copied)
	}
	h.r.idle(h.cid)
	if n := counter(t, h.a.service, answersGivenUpSeries); n != 0 {
		t.Errorf("the replica gave up %d answers, want none", n)
	}
}
