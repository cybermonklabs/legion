//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type budgetFaultRig struct {
	t       *testing.T
	r       *rig
	a       *replica
	c       *contextClient
	clock   *testClock
	logs    *logtest.Buffer
	armed   atomic.Bool
	mu      sync.Mutex
	stores  func(*bus.Client, bus.StoredWrite, func() (bus.StoredAck, error)) (bus.StoredAck, error)
	reads   func(context.Context, string, []byte, guardRequests) (*natsgo.Msg, error)
	sending func(ctx context.Context, subject string)
}

type budgetFaultReads struct {
	f    *budgetFaultRig
	next guardRequests
}

func (r budgetFaultReads) RequestWithContext(ctx context.Context, subject string, body []byte) (*natsgo.Msg, error) {
	r.f.mu.Lock()
	fn := r.f.reads
	r.f.mu.Unlock()
	if r.f.armed.Load() && fn != nil {
		return fn(ctx, subject, body, r.next)
	}
	return r.next.RequestWithContext(ctx, subject, body)
}

func newBudgetFaultRig(t *testing.T, env ...string) *budgetFaultRig {
	t.Helper()
	f := &budgetFaultRig{t: t, clock: &testClock{}, logs: &logtest.Buffer{}}
	f.clock.set(time.Now())
	f.r = newRig(t, rigConfig{})
	f.a = f.r.start("a", 0, replicaConfig{env: env, logger: slog.New(slog.NewJSONHandler(f.logs, nil)), hooks: catchup.Hooks{
		BudgetClock: f.clock.now,
		GuardReads: func(api bus.JetStreamAPI) bus.JetStreamAPI {
			api.Requests = budgetFaultReads{f: f, next: api.Requests}
			return api
		},
		BucketSending: func(ctx context.Context, subject string, _ bool) error {
			f.mu.Lock()
			fn := f.sending
			f.mu.Unlock()
			if f.armed.Load() && fn != nil {
				fn(ctx, subject)
			}
			return nil
		},
		ClientDialed: func(client *bus.Client) {
			client.AnswerStoresForTest(func(write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				f.mu.Lock()
				fn := f.stores
				f.mu.Unlock()
				if f.armed.Load() && fn != nil {
					return fn(client, write, real)
				}
				return real()
			})
		},
	}})
	f.c = f.r.contextOf(1, rigSession, 0)
	f.c.registered()
	setBudget(t, f.r, f.c, 1000000, f.clock.now())
	return f
}

func (f *budgetFaultRig) subject() string {
	return "$KV." + native.ContextRecordsBucket + "." + budgetKey(f.t, f.c)
}

func (f *budgetFaultRig) arm(store func(*bus.Client, bus.StoredWrite, func() (bus.StoredAck, error)) (bus.StoredAck, error), reads func(context.Context, string, []byte, guardRequests) (*natsgo.Msg, error)) {
	f.mu.Lock()
	f.stores, f.reads = store, reads
	f.mu.Unlock()
	f.armed.Store(true)
}

func (f *budgetFaultRig) refund(charge int64) {
	catchup.StartContextRefundForTest(f.a.service, f.c.sid, f.c.ctx, charge, time.Now())
}

func (f *budgetFaultRig) refunded() {
	f.t.Helper()
	testwait.Until(f.t, "the refund set to empty", func() (int, bool) {
		n := catchup.PendingContextRefundsForTest(f.a.service)
		return n, n == 0
	})
}

func (f *budgetFaultRig) fault(kind string, want int64) {
	f.t.Helper()
	if got := counter(f.t, f.a.service, `envoy_catchup_budget_faults_total{kind="`+kind+`"}`); got != want {
		f.t.Errorf("%s = %d, want %d", kind, got, want)
	}
}

func (f *budgetFaultRig) part() collectionResponse {
	f.t.Helper()
	return testwait.Receive(f.t, "the part request's answer", f.partRequest())
}

func (f *budgetFaultRig) partRequest() <-chan collectionResponse {
	f.t.Helper()
	body, _ := f.stagedPart()
	return collectionAsync(f.c, listenerwire.CatchupVerbFollow, body)
}

// stagedPart is a follow part of one staged authority part of f.c, whose store the guard writes
// where the part's key holds nothing: its body and the subject of that key.
func (f *budgetFaultRig) stagedPart() ([]byte, string) {
	f.t.Helper()
	change := newChangeID()
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: []byte("part")}}})
	if err != nil {
		f.t.Fatal(err)
	}
	subject, err := native.ContextStagedKeySubject(f.c.sid, f.c.ctx, change, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	return body, subject
}

// authorityRegistration makes f.c another context of the session, which holds no registration, with
// a budget of its own, and is the registration of no topic that acknowledges its challenge, whose one
// charged store is its authority part: its body and the subject of that part's key.
func (f *budgetFaultRig) authorityRegistration() ([]byte, string) {
	f.t.Helper()
	f.c = f.r.contextOf(1, rigSession, 1)
	request := f.c.registerRequest()
	challenge := challenged(f.t, "the registration of a context with no head", f.c.registerWith(request))
	subject, err := native.ContextAuthorityKeySubject(f.c.sid, f.c.ctx, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	setBudget(f.t, f.r, f.c, 1000000, f.clock.now())
	return encode(f.t, acknowledging(request, challenge.Challenge)), subject
}

func (f *budgetFaultRig) armSending(sending func(ctx context.Context, subject string)) {
	f.mu.Lock()
	f.sending = sending
	f.mu.Unlock()
}

// textPart is an unfollow part of one topic text of f.c, whose store puts the text's key under the
// head's revision alone, so a store of the key by another replica refuses none of it: its body, the
// subject of the text's key and the charge of that store.
func (f *budgetFaultRig) textPart() ([]byte, string, int64) {
	f.t.Helper()
	topic := "notifications.test.inflight"
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		f.t.Fatal(err)
	}
	digest, err := native.TopicDigest(topic)
	if err != nil {
		f.t.Fatal(err)
	}
	subject, err := native.ContextTopicKeySubject(f.c.sid, f.c.ctx, digest)
	if err != nil {
		f.t.Fatal(err)
	}
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
	if err != nil {
		f.t.Fatal(err)
	}
	return body, subject, int64(len(text)) + 2560
}

// timedAnswer is a request's answer, or why none came, and when it came.
type timedAnswer struct {
	body []byte
	err  error
	at   time.Time
}

// request sends body as f.c's request of verb and returns the channel its answer comes on.
func (f *budgetFaultRig) request(verb listenerwire.CatchupVerb, body []byte) <-chan timedAnswer {
	f.t.Helper()
	ctx, subject := testnats.Context(f.t), f.c.subject(verb)
	answers := make(chan timedAnswer, 1)
	go func() {
		msg, err := f.c.conn.RequestWithContext(ctx, subject, body)
		if err != nil {
			answers <- timedAnswer{err: err, at: time.Now()}
			return
		}
		answers <- timedAnswer{body: msg.Data, at: time.Now()}
	}()
	return answers
}

// answerBy is the answer on answers where it comes by by, and otherwise fails the test and reports
// none.
func (f *budgetFaultRig) answerBy(what string, answers <-chan timedAnswer, by time.Time) (timedAnswer, bool) {
	f.t.Helper()
	late := time.NewTimer(time.Until(by))
	defer late.Stop()
	select {
	case got := <-answers:
		return got, true
	case <-late.C:
		f.t.Errorf("%s was not answered by %s", what, by.Format(time.RFC3339Nano))
		return timedAnswer{}, false
	}
}

// unavailable is got's refusal, which must be unavailable.
func (f *budgetFaultRig) unavailable(what string, got timedAnswer) native.ContextRefusal {
	f.t.Helper()
	refusal, err := native.DecodeContextRefusal(got.body)
	if got.err != nil || err != nil || refusal.Refused != native.ContextRefusalUnavailable {
		f.t.Errorf("%s was answered %q (%v, %v), want unavailable", what, got.body, got.err, err)
	}
	return refusal
}

// settled waits until s holds no charged store in flight and no pending refund.
func (f *budgetFaultRig) settled(s *catchup.Service) {
	f.t.Helper()
	testwait.Until(f.t, "the stores in flight and the refunds to settle", func() (int, bool) {
		n := catchup.InFlightStoresForTest(s) + catchup.PendingContextRefundsForTest(s)
		return n, n == 0
	})
}

// heldText is the first store of a text's key, which the replica's pinned proxy holds from its
// dispatch until release.
type heldText struct {
	sent    chan time.Time
	ends    chan time.Time
	release func()
	sends   atomic.Int64
}

// holdText holds the first store of text on the replica's pinned proxy until release, once the
// replica has handed it to the connection, reporting when the proxy took it on sent. atRequestTime
// sets the replica's request_time to two seconds and reports on ends that request_time, the
// head-write deadline of the text's first send.
func (f *budgetFaultRig) holdText(text string, atRequestTime bool) *heldText {
	h := &heldText{sent: make(chan time.Time, 1), ends: make(chan time.Time, 1)}
	withheld := f.a.pinned.Withhold(text, "")
	h.release = withheld.Release
	f.t.Cleanup(h.release)
	go func() {
		select {
		case <-withheld.Held():
			h.sent <- time.Now()
		case <-testnats.Context(f.t).Done():
		}
	}()
	if atRequestTime {
		catchup.SetRequestTimeForTest(f.a.service, 2*time.Second)
		f.armSending(func(ctx context.Context, subject string) {
			if subject != text {
				return
			}
			select {
			case h.ends <- catchup.HeadWriteDeadlineForTest(ctx):
			default:
			}
		})
	}
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == text {
			h.sends.Add(1)
		}
		return real()
	}, nil)
	return h
}

// storeHeld is BF14's 4th row, atStop, and its 5th: the pinned proxy holds a change's charged store,
// sent, until 2 seconds after its send, and the stop signal comes 0.5 seconds after that send, or
// request_time ends then. The change answers unavailable within a second of it, with the
// retry of a change whose store is in flight, and sends nothing more; the store then lands and its
// charge is kept, or a write of the head that landed first refuses it and its charge is refunded, at
// the stop before Stop returns, with no refund dropped.
func (f *budgetFaultRig) storeHeld(atStop, landed bool) {
	t := f.t
	t.Helper()
	body, text, charge := f.textPart()
	before := budgetValue(t, f.r, f.c)
	held := f.holdText(text, !atStop)
	if !atStop {
		f.sendAhead(text, 500*time.Millisecond)
	}
	answers := f.request(listenerwire.CatchupVerbUnfollow, body)
	sent := testwait.Receive(t, "the text's held store", held.sent)
	released := f.releaseAt(held, sent.Add(2*time.Second))
	stopped := make(chan error, 1)
	var signal time.Time
	if atStop {
		signal = sent.Add(500 * time.Millisecond)
		go func() {
			at := time.NewTimer(time.Until(signal))
			defer at.Stop()
			<-at.C
			ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
			defer cancel()
			stopped <- f.a.service.Stop(ctx)
		}()
	} else {
		signal = testwait.Receive(t, "the change's request_time", held.ends)
	}
	got, answered := f.answerBy("the change held at its store", answers, signal.Add(time.Second))
	if !landed {
		head := f.r.writer.Head(f.c.sid, f.c.ctx)
		f.r.writer.WriteHead(f.c.sid, f.c.ctx, *head.Value, head.Revision)
	}
	if !answered {
		got = testwait.Receive(t, "the change held at its store", answers)
	}
	if at := testwait.Receive(t, "the held store's release", released); !got.at.Before(at) {
		t.Errorf("the change held at its store answered at %s, not before its store's release at %s, 2s after its send", got.at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	if atStop {
		if err := testwait.Receive(t, "the stop", stopped); err != nil {
			t.Errorf("stop = %v", err)
		}
	} else {
		f.settled(f.a.service)
	}
	if n := held.sends.Load(); n != 1 {
		t.Errorf("the change sent its store %d times, want once", n)
	}
	want, refunded := before.Balance-charge, int64(0)
	if !landed {
		want, refunded = before.Balance, 1
	}
	if got := budgetValue(t, f.r, f.c).Balance; got != want {
		t.Errorf("balance = %d, want %d", got, want)
	}
	f.fault("refunded", refunded)
	f.fault("refund_dropped", 0)
	f.fault("store_unanswered", 0)
}

// sendAhead holds the first send of text, after what f's sending hook does there, until ahead
// before its change's head-write deadline, request_time.
func (f *budgetFaultRig) sendAhead(text string, ahead time.Duration) {
	f.mu.Lock()
	reported := f.sending
	f.mu.Unlock()
	var first atomic.Bool
	f.armSending(func(ctx context.Context, subject string) {
		if reported != nil {
			reported(ctx, subject)
		}
		if subject != text || !first.CompareAndSwap(false, true) {
			return
		}
		send := time.NewTimer(time.Until(catchup.HeadWriteDeadlineForTest(ctx).Add(-ahead)))
		defer send.Stop()
		select {
		case <-send.C:
		case <-ctx.Done():
		}
	})
}

// releaseAt releases h's store at at, by a timer, and reports on the channel it returns when it
// released it.
func (f *budgetFaultRig) releaseAt(h *heldText, at time.Time) <-chan time.Time {
	released := make(chan time.Time, 1)
	timer := time.AfterFunc(time.Until(at), func() {
		released <- time.Now()
		h.release()
	})
	f.t.Cleanup(func() { timer.Stop() })
	return released
}

func budgetReadNames(body []byte, subject string) bool {
	var request struct {
		Filter string `json:"subjects_filter"`
		Last   string `json:"last_by_subj"`
	}
	return json.Unmarshal(body, &request) == nil && (request.Filter == subject || request.Last == subject)
}

func TestTheBudgetsFaultsBF1(t *testing.T) {
	for _, shape := range []string{"stays", "connection_ended", "reread_timeout"} {
		t.Run(shape, func(t *testing.T) {
			f := newBudgetFaultRig(t)
			var dropped atomic.Bool
			var chargeSends atomic.Int64
			f.arm(func(client *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if write.Subject == f.subject() && !dropped.Load() {
					chargeSends.Add(1)
					ack, err := real()
					if err == nil && dropped.CompareAndSwap(false, true) {
						if shape == "connection_ended" {
							client.Close()
						}
						return ack, bus.ErrUnacknowledged
					}
					return ack, err
				}
				return real()
			}, func(ctx context.Context, api string, body []byte, next guardRequests) (*natsgo.Msg, error) {
				if shape == "reread_timeout" && dropped.Load() && budgetReadNames(body, f.subject()) {
					return nil, context.DeadlineExceeded
				}
				return next.RequestWithContext(ctx, api, body)
			})
			answer := f.part()
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			if shape == "connection_ended" {
				refusal, err := native.DecodeContextRefusal(answer.body)
				if err != nil || refusal.Refused != native.ContextRefusalUnavailable {
					t.Fatalf("ended charge answered %s, %v", answer.body, err)
				}
				f.refunded()
			} else if _, err := native.DecodeContextPartAnswer(answer.body); err != nil {
				t.Fatalf("unanswered charge answered %s, %v", answer.body, err)
			}
			if chargeSends.Load() != 1 {
				t.Errorf("charge sent %d times, want once", chargeSends.Load())
			}
			want := int64(0)
			if shape == "reread_timeout" {
				want = 1
			}
			f.fault("unanswered_counted", want)
		})
	}
}

func TestTheBudgetsFaultsBF2(t *testing.T) { budgetLostChargeRun(t, "BF2") }

func TestTheBudgetsFaultsBF3(t *testing.T) { budgetLostChargeRun(t, "BF3") }

func budgetLostChargeRun(t *testing.T, name string) {
	f := newBudgetFaultRig(t)
	if name == "BF3" {
		stream, err := f.r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(f.subject())); err != nil {
			t.Fatal(err)
		}
	}
	var lost atomic.Bool
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == f.subject() && lost.CompareAndSwap(false, true) {
			if name == "BF2" {
				setBudget(t, f.r, f.c, 900000, f.clock.now())
			}
			return bus.StoredAck{}, bus.ErrUnacknowledged
		}
		return real()
	}, nil)
	answer := f.part()
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	if _, err := native.DecodeContextPartAnswer(answer.body); err != nil {
		t.Fatalf("lost charge answered %s, %v", answer.body, err)
	}
	f.fault("unanswered_counted", 1)
}

func TestTheBudgetsFaultsBF4(t *testing.T) { budgetRefusedStoreRun(t, "BF4") }

func TestTheBudgetsFaultsBF8(t *testing.T) { budgetRefusedStoreRun(t, "BF8") }

func TestTheBudgetsFaultsBF9(t *testing.T) { budgetRefusedStoreRun(t, "BF9") }

func TestTheBudgetsFaultsBF11(t *testing.T) { budgetRefusedStoreRun(t, "BF11") }

func budgetRefusedStoreRun(t *testing.T, name string) {
	f := newBudgetFaultRig(t)
	before := budgetValue(t, f.r, f.c)
	var refused atomic.Bool
	stored, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if strings.Contains(write.Subject, ".staged.") && refused.CompareAndSwap(false, true) {
			switch name {
			case "BF8":
				f.clock.set(f.clock.now().Add(6 * time.Hour))
			case "BF9":
				f.clock.set(f.clock.now().Add(-5 * time.Minute))
			case "BF11":
				close(stored)
				<-gate
			}
			return bus.StoredAck{}, bus.ErrStreamRefused
		}
		return real()
	}, nil)
	answers := f.partRequest()
	if name == "BF11" {
		testwait.Receive(t, "the part's held store", stored)
		testwait.Span(t, 5*time.Second, "refund_late is counted on the wall clock from the request's answer, and a build that counts it from the charge reads the charge's time on that clock too; no state or clock of this test reaches either, so only real time between the charge and the store's refusal, BF11's 5 seconds, tells the two builds apart")
		release()
	}
	answer := testwait.Receive(t, "the part request's answer", answers)
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	f.refunded()
	got := budgetValue(t, f.r, f.c)
	want := before.Balance
	if name == "BF8" {
		want = 20157440
	}
	if got.Balance != want || got.AtMs < before.AtMs {
		t.Errorf("after refund = %+v, want balance %d and t >= %d", got, want, before.AtMs)
	}
	f.fault("refunded", 1)
	f.fault("refund_late", 0)
}

func TestTheBudgetsFaultsBF5(t *testing.T) {
	f := newBudgetFaultRig(t)
	var ended atomic.Bool
	f.arm(func(client *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := real()
		if write.Subject == f.subject() && err == nil && ended.CompareAndSwap(false, true) {
			client.Close()
		}
		return ack, err
	}, nil)
	answer := f.part()
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	refusal, err := native.DecodeContextRefusal(answer.body)
	if err != nil || refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("ended attempt answered %s, %v", answer.body, err)
	}
	f.refunded()
	if got := budgetValue(t, f.r, f.c).Balance; got != 1000000 {
		t.Errorf("refunded balance = %d", got)
	}
	f.fault("refunded", 1)
}

func TestTheBudgetsFaultsBF6(t *testing.T) {
	f := newBudgetFaultRig(t)
	var lost atomic.Bool
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		ack, err := real()
		if strings.Contains(write.Subject, ".staged.") && err == nil && lost.CompareAndSwap(false, true) {
			return ack, bus.ErrUnacknowledged
		}
		return ack, err
	}, nil)
	answer := f.part()
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	f.refunded()
	if got := budgetValue(t, f.r, f.c).Balance; got != 1000000 {
		t.Errorf("unanswered store balance = %d", got)
	}
	f.fault("store_unanswered", 1)
	f.fault("refunded", 1)
}

func TestTheBudgetsFaultsBF7(t *testing.T) {
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprint(landed), func(t *testing.T) {
			f := newBudgetFaultRig(t)
			var sends atomic.Int64
			f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if write.Subject == f.subject() {
					sends.Add(1)
					if landed {
						if _, err := real(); err != nil {
							return bus.StoredAck{}, err
						}
					}
					return bus.StoredAck{}, bus.ErrUnacknowledged
				}
				return real()
			}, nil)
			f.refund(100)
			f.refunded()
			if sends.Load() != 1 {
				t.Errorf("refund sent %d times", sends.Load())
			}
			want, unknown := int64(1000100), int64(0)
			if !landed {
				want, unknown = 1000000, 1
			}
			if got := budgetValue(t, f.r, f.c).Balance; got != want {
				t.Errorf("balance = %d, want %d", got, want)
			}
			f.fault("refund_unknown", unknown)
		})
	}
}

func TestTheBudgetsFaultsBF10(t *testing.T) {
	f := newBudgetFaultRig(t)
	setBudget(t, f.r, f.c, 20157440-264448, f.clock.now())
	entered, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == f.subject() && first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return real()
	}, nil)
	catchup.StartContextRefundForTest(f.a.service, f.c.sid, f.c.ctx, 264448, time.Now().Add(-1100*time.Millisecond))
	testwait.Receive(t, "the delayed refund", entered)
	f.clock.set(f.clock.now().Add(269 * time.Second))
	setBudget(t, f.r, f.c, 20157440-3*264448, f.clock.now())
	close(release)
	f.refunded()
	if got := budgetValue(t, f.r, f.c).Balance; got != 20157440-2*264448 {
		t.Errorf("refund counted its refill twice: %d", got)
	}
	f.fault("refund_late", 1)
}

func TestTheBudgetsFaultsBF12(t *testing.T) {
	for _, shape := range []string{"read_timeout", "connection_ended"} {
		t.Run(shape, func(t *testing.T) {
			f := newBudgetFaultRig(t)
			var failed atomic.Bool
			f.arm(func(client *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if shape == "connection_ended" && write.Subject == f.subject() && failed.CompareAndSwap(false, true) {
					client.Close()
					return bus.StoredAck{}, bus.ErrConnectionEnded
				}
				return real()
			}, func(ctx context.Context, api string, body []byte, next guardRequests) (*natsgo.Msg, error) {
				if shape == "read_timeout" && budgetReadNames(body, f.subject()) && failed.CompareAndSwap(false, true) {
					return nil, context.DeadlineExceeded
				}
				return next.RequestWithContext(ctx, api, body)
			})
			f.refund(100)
			f.refunded()
			f.fault("refund_unknown", 0)
			f.fault("refunded", 1)
		})
	}
}

func TestTheBudgetsFaultsBF13(t *testing.T) {
	f := newBudgetFaultRig(t)
	var sent atomic.Bool
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == f.subject() {
			if _, err := real(); err != nil {
				return bus.StoredAck{}, err
			}
			sent.Store(true)
			return bus.StoredAck{}, bus.ErrUnacknowledged
		}
		return real()
	}, func(ctx context.Context, api string, body []byte, next guardRequests) (*natsgo.Msg, error) {
		if sent.Load() && budgetReadNames(body, f.subject()) {
			return nil, context.DeadlineExceeded
		}
		return next.RequestWithContext(ctx, api, body)
	})
	f.refund(100)
	f.refunded()
	f.fault("refund_unknown", 1)
	logtest.AwaitLogged(t, f.logs, "the lost refund line", `"msg":"budget refund lost"`, `"kind":"refund_unknown"`, `"sid":"`+f.c.sid+`"`, `"ctx":"`+f.c.ctx+`"`, `"charge":100`, `"nonce":"`)
	if line := f.logs.Lines("budget refund lost"); strings.Contains(line, `"nonce":""`) {
		t.Errorf("unknown refund logged no nonce, though its write was sent: %s", line)
	}
}

func TestTheBudgetsFaultsBF14RefundsAtTheStop(t *testing.T) {
	f := newBudgetFaultRig(t)
	entered := make(chan struct{})
	var first atomic.Bool
	f.arm(nil, func(ctx context.Context, api string, body []byte, next guardRequests) (*natsgo.Msg, error) {
		if budgetReadNames(body, f.subject()) {
			if first.CompareAndSwap(false, true) {
				close(entered)
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return next.RequestWithContext(ctx, api, body)
	})
	landing := f.r.contextOf(1, rigSession, 1)
	landing.registered()
	before := budgetValue(t, f.r, landing)
	held := collectionPresent(t, f.r, budgetKey(t, f.c))
	f.refund(100)
	catchup.StartContextRefundForTest(f.a.service, landing.sid, landing.ctx, 100, time.Now())
	testwait.Receive(t, "the held refund's first read", entered)
	ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
	defer cancel()
	if err := f.a.service.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("stop = %v", err)
	}
	f.fault("refunded", 1)
	f.fault("refund_dropped", 1)
	logged := f.logs.String()
	lines := logtest.JSONLines(t, logged)
	lost := 0
	for _, line := range lines {
		if line["msg"] == "budget refund lost" {
			lost++
		}
	}
	line, found := logtest.LineWhere(lines, func(line map[string]any) bool {
		return line["msg"] == "budget refund lost"
	})
	if lost != 1 || !found || line["kind"] != "refund_dropped" || line["sid"] != f.c.sid || line["ctx"] != f.c.ctx || line["charge"] != float64(100) || line["nonce"] != "" {
		t.Errorf("lost refund lines = %d, line = %+v; want one refund_dropped for %s/%s, charge 100, empty nonce; log:\n%s", lost, line, f.c.sid, f.c.ctx, logged)
	}
	if got, want := budgetValue(t, f.r, landing).Balance, before.Balance+100; got != want {
		t.Errorf("completed refund balance = %d, want %d", got, want)
	}
	if got := collectionPresent(t, f.r, budgetKey(t, f.c)).Sequence; got != held.Sequence {
		t.Errorf("unsent refund changed the budget revision from %d to %d", held.Sequence, got)
	}
}

func TestTheBudgetsFaultsBF14StoreHeldAtTheStop(t *testing.T) { budgetStoreHeldRuns(t, true) }

func TestTheBudgetsFaultsBF14StoreHeldPastRequestTime(t *testing.T) { budgetStoreHeldRuns(t, false) }

func budgetStoreHeldRuns(t *testing.T, atStop bool) {
	for _, form := range []struct {
		name   string
		landed bool
	}{{"lands", true}, {"refused", false}} {
		t.Run(form.name, func(t *testing.T) {
			newBudgetFaultRig(t).storeHeld(atStop, form.landed)
		})
	}
}

func TestTheBudgetsFaultsBF14StoreUnansweredAtTheStop(t *testing.T) {
	f := newBudgetFaultRig(t)
	body, text, _ := f.textPart()
	before := budgetValue(t, f.r, f.c)
	sent := make(chan time.Time, 1)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	var sends atomic.Int64
	var refundSent atomic.Pointer[time.Time]
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		switch {
		case write.Subject == text && sends.Add(1) == 1:
			sent <- time.Now()
			<-gate
			return bus.StoredAck{}, bus.ErrUnacknowledged
		case write.Subject == f.subject() && sends.Load() > 0:
			at := time.Now()
			refundSent.CompareAndSwap(nil, &at)
		}
		return real()
	}, nil)
	answers := f.request(listenerwire.CatchupVerbUnfollow, body)
	sentAt := testwait.Receive(t, "the text's held store", sent)
	stopped := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(testnats.Context(t), 20*time.Second)
		defer cancel()
		stopped <- f.a.service.Stop(ctx)
	}()
	f.unavailable("the change held at its store", testwait.Receive(t, "the change held at its store", answers))
	within := sentAt.Add(4 * time.Second)
	testwait.UntilBeforeAnswer(t, "store_unanswered counted", "the stop", stopped, func() (int64, bool) {
		n := counter(t, f.a.service, `envoy_catchup_budget_faults_total{kind="store_unanswered"}`)
		return n, n == 1
	})
	if at := time.Now(); at.After(within) {
		t.Errorf("store_unanswered was not counted within 4s of the store's send, but %s after it", at.Sub(sentAt))
	}
	if err := testwait.Receive(t, "the stop", stopped); err != nil {
		t.Errorf("stop = %v", err)
	}
	release()
	switch at := refundSent.Load(); {
	case at == nil:
		t.Error("the unanswered store's refund was never sent")
	case at.After(within):
		t.Errorf("the unanswered store's refund was sent %s after the store's send, want within 4s", at.Sub(sentAt))
	}
	if got := budgetValue(t, f.r, f.c).Balance; got != before.Balance {
		t.Errorf("balance = %d, want %d", got, before.Balance)
	}
	f.fault("refunded", 1)
	f.fault("store_unanswered", 1)
	f.fault("refund_dropped", 0)
}

// BF14's 7th row: after the 5th row's answer, the same change is retried on a second replica once
// the retry interval it was answered has passed, while the first replica's store, held from its
// send, lands 2 seconds after it, before the retry: the key holds one charge.
func TestTheBudgetsFaultsBF14RetryOnASecondReplica(t *testing.T) {
	f := newBudgetFaultRig(t)
	b := f.r.start("b", 1, replicaConfig{hooks: catchup.Hooks{BudgetClock: f.clock.now}})
	f.r.standDown(b)
	body, text, charge := f.textPart()
	before := budgetValue(t, f.r, f.c)
	held := f.holdText(text, true)
	f.sendAhead(text, 500*time.Millisecond)
	answers := f.request(listenerwire.CatchupVerbUnfollow, body)
	sent := testwait.Receive(t, "the text's held store", held.sent)
	released := f.releaseAt(held, sent.Add(2*time.Second))
	ends := testwait.Receive(t, "the change's request_time", held.ends)
	got, answered := f.answerBy("the change held past its request_time", answers, ends.Add(time.Second))
	if !answered {
		got = testwait.Receive(t, "the change held past its request_time", answers)
	}
	refusal := f.unavailable("the change held past its request_time", got)
	if err := catchup.ServeContextEndpointsForTest(testnats.Context(t), b.service); err != nil {
		t.Fatal(err)
	}
	f.r.standDown(f.a)
	retryAt := got.at.Add(time.Duration(refusal.RetryAfterMs) * time.Millisecond)
	testwait.Span(t, max(0, time.Until(retryAt)), "a client retries once the retry interval of its answer has passed, which only real time measures")
	retried := time.Now()
	again := testwait.Receive(t, "the retry's answer", f.request(listenerwire.CatchupVerbUnfollow, body))
	if _, err := native.DecodeContextPartAnswer(again.body); again.err != nil || err != nil {
		t.Fatalf("the retry on the second replica was answered %q (%v, %v)", again.body, again.err, err)
	}
	if at := testwait.Receive(t, "the held store's release", released); !got.at.Before(at) {
		t.Errorf("the change held past its request_time answered at %s, not before its store's release at %s, 2s after its send", got.at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
	f.settled(f.a.service)
	f.settled(b.service)
	if msg, stored := collectionKey(t, f.r, strings.TrimPrefix(text, "$KV."+native.ContextRecordsBucket+".")); !stored || !msg.Time.Before(retried) {
		t.Errorf("the text's key holds its last message (%t) from %s, want the first replica's store landed before the retry at %s", stored, msg.Time.Format(time.RFC3339Nano), retried.Format(time.RFC3339Nano))
	}
	if got := budgetValue(t, f.r, f.c).Balance; got != before.Balance-charge {
		t.Errorf("balance = %d, want %d: one charge for the key", got, before.Balance-charge)
	}
	f.fault("refunded", 0)
}

// A store its change scheduled before its request_time sends nothing when it reaches its dispatch
// after that request_time (R7: a change "sends no write on the head subject after its
// request_time"): the seam holds a text's charged store before the replica hands it to its
// connection, past the change's request_time of two seconds, and releases it once the change has
// answered unavailable. No connection of the replica publishes the store, the text's key holds no
// value, and the store's charge is refunded, counted refunded and not store_unanswered.
func TestTheBudgetsFaultsBF14StoreDispatchedAfterRequestTimeSendsNothing(t *testing.T) {
	f := newBudgetFaultRig(t)
	body, text, _ := f.textPart()
	before := budgetValue(t, f.r, f.c)
	catchup.SetRequestTimeForTest(f.a.service, 2*time.Second)
	scheduled := make(chan struct{})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	var first atomic.Bool
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == text && first.CompareAndSwap(false, true) {
			close(scheduled)
			<-gate
		}
		return real()
	}, nil)
	answers := f.request(listenerwire.CatchupVerbUnfollow, body)
	testwait.Receive(t, "the text's store held before its dispatch", scheduled)
	f.unavailable("the change whose store waits for its dispatch", testwait.Receive(t, "the change's answer", answers))
	release()
	f.settled(f.a.service)
	f.sentNothing(text, before.Balance)
}

// A store delayed on the goroutine that sends it, after its change's last check of its deadline,
// sends nothing once the change has answered (R7: a change "sends no write on the head subject after
// its request_time"): the bus holds the change's charged store on that goroutine past the change's
// request_time of two seconds and lets it go once the change has answered unavailable. That is so for
// each store a change sends as one message: a staged part, which the guard writes, and a topic text
// and a registration's authority part, which expect the head. No connection of the replica publishes
// the store, its key holds no value, and its charge is refunded, counted refunded and not
// store_unanswered.
func TestTheBudgetsFaultsBF14StoreDelayedAfterItsLastCheckSendsNothing(t *testing.T) {
	for _, row := range []struct {
		name   string
		verb   listenerwire.CatchupVerb
		change func(f *budgetFaultRig) (body []byte, subject string)
	}{
		{"staged_part", listenerwire.CatchupVerbFollow, (*budgetFaultRig).stagedPart},
		{"text", listenerwire.CatchupVerbUnfollow, func(f *budgetFaultRig) ([]byte, string) {
			body, subject, _ := f.textPart()
			return body, subject
		}},
		{"authority_part", listenerwire.CatchupVerbRegister, (*budgetFaultRig).authorityRegistration},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newBudgetFaultRig(t)
			body, subject := row.change(f)
			before := budgetValue(t, f.r, f.c)
			catchup.SetRequestTimeForTest(f.a.service, 2*time.Second)
			delayed := make(chan struct{})
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			t.Cleanup(release)
			var first atomic.Bool
			t.Cleanup(catchup.PinnedClientForTest(f.a.service).HoldStoresForTest(func(write bus.StoredWrite) {
				if write.Subject == subject && first.CompareAndSwap(false, true) {
					close(delayed)
					<-gate
				}
			}))
			answers := f.request(row.verb, body)
			testwait.Receive(t, "the store delayed on the goroutine that sends it", delayed)
			f.unavailable("the change whose store is delayed", testwait.Receive(t, "the change's answer", answers))
			release()
			f.settled(f.a.service)
			f.sentNothing(subject, before.Balance)
		})
	}
}

// sentNothing fails the test unless the one charged store of f.c's change, of the key on subject,
// was never published, its key holds no value, and its charge was refunded in time, so that the
// balance is balance again.
func (f *budgetFaultRig) sentNothing(subject string, balance int64) {
	f.t.Helper()
	if n := f.a.count(f.t, subject); n != 0 {
		f.t.Errorf("the replica published the store of %s %d times after its change answered, want none", subject, n)
	}
	if msg, held := collectionKey(f.t, f.r, strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+".")); held {
		f.t.Errorf("%s holds the message %d, stored after its change answered, want none", subject, msg.Sequence)
	}
	if got := budgetValue(f.t, f.r, f.c).Balance; got != balance {
		f.t.Errorf("balance = %d, want %d: the unsent store's charge refunded", got, balance)
	}
	f.fault("refunded", 1)
	f.fault("store_unanswered", 0)
	f.fault("refund_dropped", 0)
}

// A store that settles after its change answered starts its refund with the time of that answer,
// so refund_late counts by the time since the answer alone (R7): with request_time at one second,
// the pinned proxy holds the text's charged store, sent, so it settles unanswered at its 3-second
// bound, about two seconds after the change answered unavailable, and the refund it starts lands
// more than a second after that answer. refund_late counts it beside store_unanswered, and the
// balance is whole again.
func TestTheBudgetsFaultsBF14RefundOfAStoreSettledAfterTheAnswerCountsFromTheAnswer(t *testing.T) {
	f := newBudgetFaultRig(t)
	body, text, _ := f.textPart()
	before := budgetValue(t, f.r, f.c)
	catchup.SetRequestTimeForTest(f.a.service, time.Second)
	withheld := f.a.pinned.Withhold(text, "")
	t.Cleanup(withheld.Drop)
	answers := f.request(listenerwire.CatchupVerbUnfollow, body)
	testwait.Receive(t, "the text's store at the pinned proxy", withheld.Held())
	f.unavailable("the change whose store is held", testwait.Receive(t, "the change's answer", answers))
	testwait.Until(t, "the unanswered store's refund", func() (int64, bool) {
		n := counter(t, f.a.service, `envoy_catchup_budget_faults_total{kind="refunded"}`)
		return n, n == 1
	})
	f.settled(f.a.service)
	f.fault("store_unanswered", 1)
	f.fault("refund_late", 1)
	if got := budgetValue(t, f.r, f.c).Balance; got != before.Balance {
		t.Errorf("balance = %d, want %d: the unanswered store's charge refunded", got, before.Balance)
	}
}
