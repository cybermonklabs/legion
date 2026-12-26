//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func budgetPartBody(t *testing.T, size int) (native.ContextPartRequest, []byte) {
	t.Helper()
	request := native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: bytes.Repeat([]byte("p"), size)}}}
	body, err := native.EncodeContextPartRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	return request, body
}

func budgetPartAnswer(t *testing.T, answer collectionResponse) {
	t.Helper()
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	if _, err := native.DecodeContextPartAnswer(answer.body); err != nil {
		t.Fatalf("part answered %s: %v", answer.body, err)
	}
}

func TestAChargeWhoseAnswerIsDroppedIsChargedOnce(t *testing.T) {
	f := newBudgetFaultRig(t)
	standbyBudgetReplica(t, f.r, replicaConfig{})
	var charge, stores atomic.Int64
	var lost atomic.Bool
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == f.subject() {
			charge.Add(1)
		}
		if strings.Contains(write.Subject, ".staged.") {
			stores.Add(1)
		}
		ack, err := real()
		if write.Subject == f.subject() && err == nil && lost.CompareAndSwap(false, true) {
			return ack, bus.ErrUnacknowledged
		}
		return ack, err
	}, nil)
	budgetPartAnswer(t, f.part())
	if charge.Load() != 1 || stores.Load() != 1 {
		t.Errorf("charge sends=%d stores=%d, want one each", charge.Load(), stores.Load())
	}
	if got := budgetValue(t, f.r, f.c).Balance; got != 1000000-2308 {
		t.Errorf("balance = %d, want one charge", got)
	}
	f.fault("unanswered_counted", 0)
}

func TestAChargeWithNoAnswerIsCountedAsUnansweredAndStoresOnce(t *testing.T) {
	f := newBudgetFaultRig(t)
	standbyBudgetReplica(t, f.r, replicaConfig{})
	var charges, stores atomic.Int64
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == f.subject() {
			charges.Add(1)
			return bus.StoredAck{}, bus.ErrUnacknowledged
		}
		if strings.Contains(write.Subject, ".staged.") {
			stores.Add(1)
		}
		return real()
	}, nil)
	began := time.Now()
	budgetPartAnswer(t, f.part())
	if time.Since(began) >= time.Second {
		t.Error("request waited for an unanswered charge rather than counting it")
	}
	if charges.Load() != 1 || stores.Load() != 1 {
		t.Errorf("charge sends=%d stores=%d, want one each", charges.Load(), stores.Load())
	}
	f.fault("unanswered_counted", 1)
}

func TestARefundGivesTheUnstoredChargeBackOnce(t *testing.T) {
	for _, shape := range []string{"refused_store", "refilled_then_smaller_charge", "lost_refund_with_slow_clock"} {
		t.Run(shape, func(t *testing.T) {
			f := newBudgetFaultRig(t)
			standbyBudgetReplica(t, f.r, replicaConfig{})
			_, body := budgetPartBody(t, 262144)
			var failed atomic.Bool
			var refundWrites atomic.Int64
			entered, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			t.Cleanup(let)
			var charged atomic.Bool
			f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if strings.Contains(write.Subject, ".staged.") && failed.CompareAndSwap(false, true) {
					if shape == "lost_refund_with_slow_clock" {
						f.clock.set(f.clock.now().Add(-5 * time.Minute))
					}
					return bus.StoredAck{}, bus.ErrStreamRefused
				}
				if write.Subject == f.subject() {
					if !charged.Swap(true) {
						return real()
					}
					n := refundWrites.Add(1)
					if shape == "refilled_then_smaller_charge" && n == 1 {
						close(entered)
						<-release
					}
					ack, err := real()
					if shape == "lost_refund_with_slow_clock" && err == nil {
						return ack, bus.ErrUnacknowledged
					}
					return ack, err
				}
				return real()
			}, nil)
			answer := testwait.Receive(t, "the refused part's answer", collectionAsync(f.c, listenerwire.CatchupVerbFollow, body))
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			refusal, err := native.DecodeContextRefusal(answer.body)
			if err != nil || refusal.Refused != native.ContextRefusalUnavailable {
				t.Fatalf("refused store answered %s, %v", answer.body, err)
			}
			want := int64(1000000)
			if shape == "refilled_then_smaller_charge" {
				testwait.Receive(t, "the refund held before its write", entered)
				f.clock.set(f.clock.now().Add(6 * time.Hour))
				setBudget(t, f.r, f.c, 20157440, f.clock.now())
				budgetPartAnswer(t, f.part())
				timer := time.NewTimer(1100 * time.Millisecond)
				<-timer.C
				let()
				want = 20157440
			}
			f.refunded()
			if got := budgetValue(t, f.r, f.c).Balance; got != want {
				t.Errorf("refunded balance = %d, want %d", got, want)
			}
			f.fault("refunded", 1)
			f.fault("refund_unknown", 0)
			if shape == "refilled_then_smaller_charge" {
				f.fault("refund_late", 1)
			}
			if shape != "refilled_then_smaller_charge" && refundWrites.Load() != 1 {
				t.Errorf("refund sent %d times, want one", refundWrites.Load())
			}
		})
	}
}

func TestARefundLandsOnTheNextConnection(t *testing.T) {
	const requestTime = 2 * time.Second
	for _, shape := range []string{"early", "at_request_time", "with_charge_answer"} {
		t.Run(shape, func(t *testing.T) {
			f := newBudgetFaultRig(t)
			standbyBudgetReplica(t, f.r, replicaConfig{})
			if shape == "at_request_time" {
				catchup.SetRequestTimeForTest(f.a.service, requestTime)
			}
			var ended atomic.Bool
			var original atomic.Pointer[bus.Client]
			charged := make(chan struct{})
			f.arm(func(client *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if shape == "at_request_time" && strings.Contains(write.Subject, ".staged.") {
					<-charged
					return bus.StoredAck{}, bus.ErrConnectionEnded
				}
				ack, err := real()
				if write.Subject == f.subject() && err == nil && ended.CompareAndSwap(false, true) {
					original.Store(client)
					if shape == "at_request_time" {
						timer := time.NewTimer(requestTime + 500*time.Millisecond)
						go func() { <-timer.C; client.Close(); close(charged) }()
						return ack, err
					}
					client.Close()
					if shape == "with_charge_answer" {
						return ack, bus.ErrUnacknowledged
					}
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
			f.settled(f.a.service)
			if catchup.PinnedClientForTest(f.a.service) == original.Load() {
				t.Error("refund used the ended pinned connection")
			}
			if got := budgetValue(t, f.r, f.c).Balance; got != 1000000 {
				t.Errorf("next connection refunded to %d", got)
			}
			f.fault("refunded", 1)
			f.fault("unanswered_counted", 0)
		})
	}
}

// A refund owed while the replica's hub check refuses waits and is not dropped: while the check
// refuses, the replica neither writes the balance nor reads it, and once the check passes the refund
// lands, counted refunded once.
func TestARefundWaitsWhileTheHubCheckRefuses(t *testing.T) {
	const owed = 4096
	var refuse atomic.Bool
	clock := &testClock{}
	clock.set(time.Now())
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{hubGate: refusingHubGate(t, &refuse), hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	f := &budgetFaultRig{t: t, r: r, a: a, c: c, clock: clock}
	f.refunded()
	setBudget(t, r, c, 1000000, clock.now())
	refunds := counter(t, a.service, `envoy_catchup_budget_faults_total{kind="refunded"}`)
	refuseHub(t, a, &refuse)
	before, published := budgetValue(t, r, c), len(a.pinnedSubjects(t))
	f.refund(owed)
	testwait.Span(t, time.Second, "a refund held back shows only as the absence of its reads and its write")
	if n := catchup.PendingContextRefundsForTest(a.service); n != 1 {
		t.Errorf("while the hub check refuses, %d refunds are pending, want the one owed", n)
	}
	var sent []string
	for _, subject := range a.pinnedSubjects(t)[published:] {
		if strings.Contains(subject, "KV_"+native.ContextRecordsBucket) || strings.HasPrefix(subject, "$KV.") {
			sent = append(sent, subject)
		}
	}
	if len(sent) != 0 {
		t.Errorf("while the hub check refuses, the held refund published %d requests, the first %s, want none", len(sent), sent[0])
	}
	if got := budgetValue(t, r, c); got != before {
		t.Errorf("while the hub check refuses, the budget went from %+v to %+v, want it as it was", before, got)
	}
	passHub(t, a, &refuse)
	f.refunded()
	if got := budgetValue(t, r, c).Balance; got != before.Balance+owed {
		t.Errorf("once the hub check passed, the balance is %d, want %d with the refund", got, before.Balance+owed)
	}
	f.fault("refunded", refunds+1)
	f.fault("refund_dropped", 0)
	f.fault("refund_unknown", 0)
}

func TestAStoreWhoseAnswerIsDroppedIsRefundedAndPaysNothingOnRetry(t *testing.T) {
	f := newBudgetFaultRig(t)
	standbyBudgetReplica(t, f.r, replicaConfig{})
	request, body := budgetPartBody(t, 4096)
	var lost atomic.Bool
	var charges atomic.Int64
	f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
		if write.Subject == f.subject() {
			charges.Add(1)
		}
		ack, err := real()
		if strings.Contains(write.Subject, ".staged.") && err == nil && lost.CompareAndSwap(false, true) {
			return ack, bus.ErrUnacknowledged
		}
		return ack, err
	}, nil)
	budgetPartAnswer(t, testwait.Receive(t, "the unanswered store's result", collectionAsync(f.c, listenerwire.CatchupVerbFollow, body)))
	f.refunded()
	key, _ := native.ContextStagedKey(f.c.sid, f.c.ctx, request.Change, 0)
	stored := collectionPresent(t, f.r, key)
	before := budgetValue(t, f.r, f.c)
	sends := charges.Load()
	budgetPartAnswer(t, testwait.Receive(t, "the stored part's retry", collectionAsync(f.c, listenerwire.CatchupVerbFollow, body)))
	if after := budgetValue(t, f.r, f.c); after != before || charges.Load() != sends {
		t.Errorf("stored retry charged again: before %+v after %+v", before, after)
	}
	if got := collectionPresent(t, f.r, key); got.Sequence != stored.Sequence {
		t.Error("retry stored the part again")
	}
	f.fault("store_unanswered", 1)
	f.fault("refunded", 1)
}

func TestALostRefundIsCountedAndLogged(t *testing.T) {
	for _, shape := range []string{"unknown", "dropped_before_scrape"} {
		t.Run(shape, func(t *testing.T) {
			f := newBudgetFaultRig(t)
			standbyBudgetReplica(t, f.r, replicaConfig{})
			var sent atomic.Bool
			f.arm(func(_ *bus.Client, write bus.StoredWrite, real func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if write.Subject != f.subject() {
					return real()
				}
				if shape == "unknown" {
					sent.Store(true)
					return bus.StoredAck{}, bus.ErrUnacknowledged
				}
				sent.Store(true)
				return bus.StoredAck{}, bus.ErrBucketFull
			}, nil)
			f.refund(100)
			kind := "refund_unknown"
			if shape == "unknown" {
				f.refunded()
			} else {
				testwait.Until(t, "a refused refund before stop", func() (bool, bool) { return sent.Load(), sent.Load() })
				ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
				defer cancel()
				if err := f.a.service.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("stop = %v", err)
				}
				kind = "refund_dropped"
			}
			lines := f.logs.Lines("budget refund lost")
			if strings.Count(lines, `"msg":"budget refund lost"`) != 1 || !strings.Contains(lines, `"kind":"`+kind+`"`) || !strings.Contains(lines, `"ctx":"`+f.c.ctx+`"`) {
				t.Fatalf("lost refund log = %s", lines)
			}
			f.fault(kind, 1)
		})
	}
}

func TestAContextStoresAtMostBPlusCTimesItsWindow(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	start := time.Now()
	clock.set(start)
	var mu sync.Mutex
	var stored int64
	costs := make(map[string]int64)
	storedHook := func(_ context.Context, subject string) {
		mu.Lock()
		defer mu.Unlock()
		if cost, ok := costs[subject]; ok {
			stored += cost
			delete(costs, subject)
		}
	}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now, BucketWritten: storedHook}})
	b := r.start("b", 2, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now, BucketWritten: storedHook}})
	r.standDown(b)
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	setBudget(t, r, c, 20157440, clock.now())
	type sample struct {
		at    time.Duration
		bytes int64
	}
	samples := []sample{{}}
	var rateAnswers int64
	for window := 0; window <= 18; window++ {
		clock.set(start.Add(time.Duration(window) * 10 * time.Minute))
		for batch := range 6 {
			items := make([]native.ContextPartItem, 64)
			for n := range items {
				topic := fmt.Sprintf("notifications.test.%s.w%d.b%d.n%d", strings.Repeat("x", 3000), window, batch, n)
				text, err := listenerwire.EncodeCatchupTopicText(topic)
				if err != nil {
					t.Fatal(err)
				}
				items[n] = native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text}
				keys, err := listenerwire.EncodeCatchupFollowerIndex(c.sid, c.ctx)
				if err != nil {
					t.Fatal(err)
				}
				digest, _ := native.TopicDigest(topic)
				key, _ := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
				follower, _ := listenerwire.CatchupFollowerIndexKey(digest, mustContextKey(t, c))
				mu.Lock()
				costs[key] = int64(len(text) + 2560)
				costs["$KV."+native.ContextRecordsBucket+"."+follower] = int64(len(keys) + 2560)
				mu.Unlock()
			}
			body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: newChangeID(), Items: items})
			if err != nil {
				t.Fatal(err)
			}
			answer := testwait.Receive(t, "the continuously offered topic stores", collectionAsync(c, listenerwire.CatchupVerbFollow, body))
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			if refusal, err := native.DecodeContextRefusal(answer.body); err == nil {
				if refusal.Refused != native.ContextRefusalUnavailable {
					t.Fatalf("store offer answered %s", answer.body)
				}
				rateAnswers++
			} else if _, err := native.DecodeContextPartAnswer(answer.body); err != nil {
				t.Fatalf("store offer answered %s", answer.body)
			}
		}
		mu.Lock()
		bytes := stored
		mu.Unlock()
		samples = append(samples, sample{at: time.Duration(window) * 10 * time.Minute, bytes: bytes})
		for _, before := range samples[:len(samples)-1] {
			bound := int64(20157440) + int64((samples[len(samples)-1].at-before.at)/time.Millisecond)*3937/4000 + 19685
			if bytes-before.bytes > bound {
				t.Errorf("window %s stored %d, bound %d", samples[len(samples)-1].at-before.at, bytes-before.bytes, bound)
			}
		}
	}
	if rateAnswers == 0 {
		t.Error("three hours of continuously offered new texts never exhausted the budget")
	}
	if got := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); got != rateAnswers {
		t.Errorf("context_rate %d, refused offers %d", got, rateAnswers)
	}
}

func mustContextKey(t *testing.T, c *contextClient) string {
	t.Helper()
	key, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func standbyBudgetReplica(t *testing.T, r *rig, config replicaConfig) *replica {
	t.Helper()
	b := r.start("b", 2, config)
	r.standDown(b)
	return b
}
