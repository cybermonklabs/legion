//go:build natslive

package catchup_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASingleRequestStoresOnlyTheKeysTheBalanceAdmits(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	topics := make([]string, 256)
	for n := range topics {
		topics[n] = fmt.Sprintf("notifications.test.budget.single.%d", n)
	}
	first := c.registerRequest(topics...)
	first = acknowledging(first, challenged(t, "the new context", c.registerWith(first)).Challenge)
	setBudget(t, r, c, 1, clock.now())
	answer := c.registerWith(first)
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("partial registration answered %+v", answer)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, topics[0]))
	for _, topic := range topics[1:] {
		if _, held := collectionKey(t, r, collectionTopic(t, c.ctx, topic)); held {
			t.Fatalf("unadmitted topic %s stored", topic)
		}
	}
}

func TestTheBudgetKeyOutlivesTheQuiet(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	msg := collectionPresent(t, r, budgetKey(t, c))
	ttl, err := time.ParseDuration(headerValueOf(msg.Header, "Nats-TTL"))
	if err != nil || ttl < 20749*time.Second {
		t.Fatalf("production budget TTL = %s, %v", msg.Header["Nats-TTL"], err)
	}
	_ = a
	const speed = 360
	b := r.start("b", 2, replicaConfig{hooks: catchup.Hooks{BudgetSpeedUp: speed}})
	setBudget(t, r, c, -264448, time.Now())
	catchup.StartContextRefundForTest(b.service, c.sid, c.ctx, 1, time.Now())
	testwait.Until(t, "the scaled refund", func() (int, bool) { n := catchup.PendingContextRefundsForTest(b.service); return n, n == 0 })
	stored := collectionPresent(t, r, budgetKey(t, c))
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextByteBudget](stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	due := time.NewTimer(55 * time.Second)
	defer due.Stop()
	select {
	case <-due.C:
	case <-testnats.Context(t).Done():
		t.Fatal("test ended before scaled quiet")
	}
	readAt := time.Now()
	valueAfter, _, err := catchup.ReadContextBudgetForTest(testnats.Context(t), b.service, c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if readAt.Sub(time.UnixMilli(int64(value.AtMs))) >= 20480*time.Second/speed {
		t.Fatal("quiet read reached full-refill time and decides nothing")
	}
	if valueAfter.Balance == 20157440 {
		t.Fatal("quiet budget expired and reset to B")
	}
	if valueAfter.Nonce != value.Nonce {
		t.Errorf("quiet rewrote budget nonce")
	}
}

func TestTwoReplicasWhoseClocksDifferChargeWithinTheBound(t *testing.T) {
	r := newRig(t, rigConfig{})
	first, second := &testClock{}, &testClock{}
	start := time.Now()
	first.set(start)
	second.set(start.Add(10 * time.Minute))
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: first.now}})
	b := r.start("b", 2, replicaConfig{hooks: catchup.Hooks{BudgetClock: second.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	before := budgetValue(t, r, c)
	var charged int64
	for n := range 20 {
		topic := fmt.Sprintf("notifications.test.budget.skew.%d", n)
		key, _ := native.ContextStagedKey(c.sid, c.ctx, newChangeID(), uint64(n))
		s := a.service
		if n%2 != 0 {
			s = b.service
		}
		if err := catchup.ChargeContextPartForTest(testnats.Context(t), s, c.sid, c.ctx, key, []byte(topic)); err != nil {
			t.Fatal(err)
		}
		charged += int64(len(topic) + 2304)
	}
	after := budgetValue(t, r, c)
	if after.AtMs < before.AtMs {
		t.Errorf("t moved back from %d to %d", before.AtMs, after.AtMs)
	}
	if charged > 20157440+3937*600/4+264448 {
		t.Errorf("skew admitted %d bytes beyond bound", charged)
	}
}

func TestThirtyThousandEmptyPartsStoreAtTheRefillRate(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	setBudget(t, r, c, 20157440, clock.now())
	items := make([]native.ContextPartItem, 30000)
	for n := range items {
		items[n] = native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: []byte{}}
	}
	request := native.ContextPartRequest{Change: newChangeID(), Items: items}
	body, err := native.EncodeContextPartRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the 30000-part admission", collectionAsync(c, listenerwire.CatchupVerbFollow, body))
	if answer.err != nil {
		t.Fatal(answer.err)
	}
	refusal, err := native.DecodeContextRefusal(answer.body)
	if err != nil || refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("large request answered %s, %v", answer.body, err)
	}
	if got := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); got != 1 {
		t.Errorf("first request context_rate = %d, want one", got)
	}
	var stored int
	for n := range items {
		key, _ := native.ContextStagedKey(c.sid, c.ctx, request.Change, uint64(n))
		if msg, held := collectionKey(t, r, key); held && len(msg.Header["KV-Operation"]) == 0 {
			stored++
		}
	}
	if stored != 8749 {
		t.Errorf("stored %d empty parts, want floor(B/2304)+1 = 8749", stored)
	}
	for stored < len(items) {
		clock.set(clock.now().Add(time.Hour))
		answer = testwait.Receive(t, "the large part request's retry", collectionAsync(c, listenerwire.CatchupVerbFollow, body))
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		if strings.Contains(string(answer.body), "too_many") {
			t.Fatalf("request refused its count: %s", answer.body)
		}
		stored = 0
		for n := range items {
			key, _ := native.ContextStagedKey(c.sid, c.ctx, request.Change, uint64(n))
			if msg, held := collectionKey(t, r, key); held && len(msg.Header["KV-Operation"]) == 0 {
				stored++
			}
		}
	}
}
