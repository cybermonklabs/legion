//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func budgetKey(t *testing.T, c *contextClient) string {
	t.Helper()
	key, err := native.ContextBudgetKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func budgetValue(t *testing.T, r *rig, c *contextClient) listenerwire.CatchupContextByteBudget {
	t.Helper()
	msg := collectionPresent(t, r, budgetKey(t, c))
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextByteBudget](msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func setBudget(t *testing.T, r *rig, c *contextClient, balance int64, at time.Time) uint64 {
	t.Helper()
	key := budgetKey(t, c)
	msg, held := collectionKey(t, r, key)
	var revision uint64
	if held {
		revision = msg.Sequence
	}
	return r.writer.WriteKey(key, encode(t, listenerwire.CatchupContextByteBudget{Balance: balance, AtMs: uint64(at.UnixMilli()), Nonce: "0123456789abcdef"}), revision)
}

func expectedTopicCost(t *testing.T, c *contextClient, topic string) int64 {
	t.Helper()
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		t.Fatal(err)
	}
	follower, err := listenerwire.EncodeCatchupFollowerIndex(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	cost := int64(len(text) + len(follower) + 2*2560)
	if strings.Contains(topic, "*") {
		pattern, err := listenerwire.EncodeCatchupPatternIndex(c.sid, c.ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		cost += int64(len(pattern) + 2560)
	}
	return cost
}

func TestAChangeIsChargedBeforeItsStoresAndAStoredTextPaysNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	collection := &collectionClock{}
	var recording atomic.Bool
	var mu sync.Mutex
	var sends []string
	a := r.start("a", 0, replicaConfig{now: collection.now, hooks: catchup.Hooks{BudgetClock: clock.now, BucketWriting: func(_ context.Context, subject string) {
		if recording.Load() {
			mu.Lock()
			sends = append(sends, subject)
			mu.Unlock()
		}
	}}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	before := budgetValue(t, r, c)
	recording.Store(true)
	c.followed(alphaTopic)
	recording.Store(false)
	after := budgetValue(t, r, c)
	if want := before.Balance - expectedTopicCost(t, c, alphaTopic); after.Balance != want {
		t.Errorf("balance = %d, want %d", after.Balance, want)
	}
	mu.Lock()
	if len(sends) == 0 || sends[0] != "$KV."+native.ContextRecordsBucket+"."+budgetKey(t, c) {
		t.Errorf("stores = %v, want budget before first text", sends)
	}
	mu.Unlock()
	for _, age := range []time.Duration{0, 25 * time.Hour} {
		collection.advance(age)
		before := collectionPresent(t, r, budgetKey(t, c)).Sequence
		c.followed(alphaTopic)
		if after := collectionPresent(t, r, budgetKey(t, c)).Sequence; after != before {
			t.Errorf("follow of stored text at age %s wrote budget revision %d after %d", age, after, before)
		}
	}
	_ = a
}

func TestARequestOverItsBalanceStoresWhatItAdmitsAndAnswersContextRate(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	setBudget(t, r, c, 1, clock.now())
	change := newChangeID()
	topics := []string{alphaTopic, betaTopic, gammaTopic}
	_, refusal := c.followAs(change, topics...)
	if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs == 0 {
		t.Fatalf("over-budget request = %+v", refusal)
	}
	first := collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic))
	for _, topic := range topics[1:] {
		if _, held := collectionKey(t, r, collectionTopic(t, c.ctx, topic)); held {
			t.Errorf("unadmitted topic %s was stored", topic)
		}
	}
	wantBalance := int64(1) - expectedTopicCost(t, c, alphaTopic)
	if got := budgetValue(t, r, c).Balance; got != wantBalance {
		t.Errorf("partial balance = %d, want %d", got, wantBalance)
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); n != 1 {
		t.Errorf("context_rate = %d, want one", n)
	}
	clock.set(clock.now().Add(time.Hour))
	result, refusal := c.followAs(change, topics...)
	if result == nil || refusal != nil {
		t.Fatalf("retry = %+v, %+v", result, refusal)
	}
	if got := collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic)); got.Sequence != first.Sequence {
		t.Error("retry stored the admitted text again")
	}
	for _, topic := range topics[1:] {
		collectionPresent(t, r, collectionTopic(t, c.ctx, topic))
	}
}

func TestAPartialRegistrationKeepsItsAdmissionAcrossNestedStores(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	var watched atomic.Value
	watched.Store("")
	var suffixReads atomic.Int64
	var armed, charged atomic.Bool
	var firstText, skippedText string
	written := make(chan error, 1)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		BudgetClock: clock.now,
		EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
			if !charged.Load() && subject == watched.Load().(string) {
				suffixReads.Add(1)
			}
			return status, nil
		},
		BucketWriting: func(ctx context.Context, subject string) {
			if !armed.Load() {
				return
			}
			if strings.HasSuffix(subject, ".budget") {
				charged.Store(true)
			} else if subject == firstText && armed.CompareAndSwap(true, false) {
				_, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(ctx, catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: skippedText, Data: []byte(betaTopic)}, "", 0)
				written <- err
			}
		},
	}})
	c := r.contextOf(1, rigSession, 0)
	first := c.registerRequest(alphaTopic, betaTopic, gammaTopic)
	first = acknowledging(first, challenged(t, "the new context", c.registerWith(first)).Challenge)
	setBudget(t, r, c, 1, clock.now())
	digest, err := native.TopicDigest(gammaTopic)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	watched.Store(subject)
	firstText = "$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, c.ctx, alphaTopic)
	skippedText = "$KV." + native.ContextRecordsBucket + "." + collectionTopic(t, c.ctx, betaTopic)
	armed.Store(true)
	answer := c.registerWith(first)
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("partial registration answered %+v", answer)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, alphaTopic))
	if err := testwait.Receive(t, "the other writer's intervening text", written); err != nil {
		t.Fatal(err)
	}
	if got := suffixReads.Load(); got != 0 {
		t.Errorf("read the unadmitted suffix %d times, want none", got)
	}
	if got, want := budgetValue(t, r, c).Balance, int64(1)-expectedTopicCost(t, c, alphaTopic); got != want {
		t.Errorf("partial balance = %d, want %d", got, want)
	}
	if got := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); got != 1 {
		t.Errorf("context_rate = %d, want one", got)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, betaTopic))
	if _, held := collectionKey(t, r, collectionTopic(t, c.ctx, gammaTopic)); held {
		t.Error("nested store wrote the unvisited, unadmitted suffix")
	}
}

func TestARefundRetriesAnUnreadableRecordAndWritesAMissingOneFull(t *testing.T) {
	for _, shape := range []string{"unreadable", "missing"} {
		t.Run(shape, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &testClock{}
			clock.set(time.Now())
			seam := &guardSeam{}
			a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now, GuardReads: seam.api, GuardWriting: seam.guardWriting}})
			c := r.contextOf(1, rigSession, 0)
			c.registered()
			setBudget(t, r, c, 100, clock.now())
			subject := "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c)
			if shape == "unreadable" {
				seam.hold(subject)
				t.Cleanup(seam.release)
			} else {
				stream, err := r.js.Stream(testnats.Context(t), catchuptest.ContextRecordsStream)
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSubject(subject)); err != nil {
					t.Fatal(err)
				}
			}
			before := len(a.pinnedSubjects(t))
			catchup.StartContextRefundForTest(a.service, c.sid, c.ctx, 50, time.Now())
			if shape == "unreadable" {
				testwait.Until(t, "the refund's unreadable record to be counted", func() (int64, bool) {
					n := counter(t, a.service, `envoy_unreadable_subject_total{stream="KV_envoy_context_records",writer="catchup"}`)
					return n, n > 0
				})
				for _, sent := range a.pinnedSubjects(t)[before:] {
					if sent == subject {
						t.Error("unreadable refund sent a write")
					}
				}
				seam.release()
			}
			testwait.Until(t, "the refund to finish", func() (int, bool) {
				n := catchup.PendingContextRefundsForTest(a.service)
				return n, n == 0
			})
			want := int64(150)
			if shape == "missing" {
				want = 20157440
				_, guarded := seam.readsOf("byte-budget-first", subject)
				if guarded < 1 {
					t.Error("missing refund did not pass through the guard")
				}
			}
			if got := budgetValue(t, r, c).Balance; got != want {
				t.Errorf("refunded balance = %d, want %d", got, want)
			}
		})
	}
}

func TestTheAnswerDoesNotWaitForTheRefund(t *testing.T) {
	for n := range 5 {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			var armed atomic.Bool
			var c *contextClient
			var a *replica
			var hold *testnats.Withheld
			reached := make(chan time.Time, 1)
			a = r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(_ context.Context, subject string) {
				if c == nil || subject != "$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, betaTopic) || !armed.CompareAndSwap(true, false) {
					return
				}
				hold = a.pinned.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+budgetKey(t, c))
				t.Cleanup(hold.Release)
				h := r.writer.Head(c.sid, c.ctx)
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision))
				reached <- time.Now()
			}}})
			c = r.contextOf(1, rigSession, 0)
			c.registered()
			armed.Store(true)
			text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
			if err != nil {
				t.Fatal(err)
			}
			body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: newChangeID(), Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
			if err != nil {
				t.Fatal(err)
			}
			done := collectionAsync(c, listenerwire.CatchupVerbFollow, body)
			at := testwait.Receive(t, "the refused store's send", reached)
			timer := time.NewTimer(time.Until(at.Add(time.Second)))
			defer timer.Stop()
			var answer collectionResponse
			select {
			case answer = <-done:
			case <-timer.C:
				select {
				case answer = <-done:
				default:
					t.Fatal("no answer within 1s of the refused store's send while the refund's read is held")
				}
			}
			if answer.err != nil || time.Since(at) >= time.Second {
				t.Fatalf("answer after %s = %s, %v", time.Since(at), answer.body, answer.err)
			}
			refusal, err := native.DecodeContextRefusal(answer.body)
			if err != nil || refusal.Refused != native.ContextRefusalUnavailable {
				t.Fatalf("refused part answer = %s, %v", answer.body, err)
			}
			testwait.Receive(t, "the pending refund's held guard read", hold.Held())
			hold.Release()
			testwait.Until(t, "the refund after the answer", func() (int64, bool) {
				v := counter(t, a.service, `envoy_catchup_budget_faults_total{kind="refunded"}`)
				return v, v == 1
			})
			if v := counter(t, a.service, `envoy_catchup_budget_faults_total{kind="refund_late"}`); v != 0 {
				t.Errorf("refund_late = %d", v)
			}
		})
	}
}

// A part that names one topic twice stores and pays for it once (R7: "a key that already holds its
// bytes being neither stored nor charged again"): a follow part of beta's text twice is answered
// with both items stored, the balance falls by one charge of beta's text and its follower index
// key, the replica publishes each of those keys once, and the bucket's stream takes three messages,
// the budget's charge and the one batch of the text and its index key.
func TestAPartThatNamesATopicTwiceStoresAndPaysForItOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	text, err := listenerwire.EncodeCatchupTopicText(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	follower, _ := indexKeysOf(t, c, betaTopic, false)
	prefix := "$KV." + native.ContextRecordsBucket + "."
	before := budgetValue(t, r, c)
	last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	item := native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text}
	sendContextPart(c, listenerwire.CatchupVerbFollow, newChangeID(), item, item)
	if got, want := budgetValue(t, r, c).Balance, before.Balance-expectedTopicCost(t, c, betaTopic); got != want {
		t.Errorf("balance = %d, want %d: one charge of beta's text and its index key", got, want)
	}
	for _, key := range []string{collectionTopic(t, c.ctx, betaTopic), follower} {
		if n := a.count(t, prefix+key); n != 1 {
			t.Errorf("the replica published %s %d times, want once", key, n)
		}
	}
	if added := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq - last; added != 3 {
		t.Errorf("the part added %d messages to the bucket's stream, want 3: the charge, beta's text and its index key", added)
	}
}

// A registration that finds a topic's text stored and its index keys missing charges each index key
// it stores, so at a balance of 0 it stores none (R7: each index key of a topic text "costs its
// value's bytes plus its header bound"): an unfollow part of a registered context stores gamma's
// text alone, the balance is set to 0, and a registration of the context with gamma is answered
// unavailable for context_rate and leaves gamma's follower index key unwritten.
func TestARegistrationOfAStoredTextAtAnEmptyBalanceStoresNoIndexKey(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	text, err := listenerwire.EncodeCatchupTopicText(gammaTopic)
	if err != nil {
		t.Fatal(err)
	}
	sendContextPart(c, listenerwire.CatchupVerbUnfollow, newChangeID(), native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
	collectionPresent(t, r, collectionTopic(t, c.ctx, gammaTopic))
	follower, _ := indexKeysOf(t, c, gammaTopic, false)
	if msg, held := collectionKey(t, r, follower); held {
		t.Fatalf("the unfollow part stored gamma's follower index key at %d, want its text alone", msg.Sequence)
	}
	setBudget(t, r, c, 0, clock.now())
	answer := c.registerWith(c.registerRequest(gammaTopic))
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("the registration at a balance of 0 was answered %+v, want unavailable", answer)
	}
	if msg, held := collectionKey(t, r, follower); held {
		t.Errorf("the registration at a balance of 0 stored gamma's follower index key at %d, want none", msg.Sequence)
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); n != 1 {
		t.Errorf("context_rate = %d, want one", n)
	}
}

// A registration over its balance stores the topics it names first, in the order it names them,
// not in byte order (R7: "in the order that the request names them"): at a balance of 1 byte, a
// registration naming gamma and then alpha stores gamma's text, not alpha's, and answers
// unavailable for context_rate.
func TestAPartialRegistrationStoresTheTopicsItNamesFirst(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	setBudget(t, r, c, 1, clock.now())
	answer := c.registerWith(c.registerRequest(gammaTopic, alphaTopic))
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("the registration over its balance was answered %+v, want unavailable", answer)
	}
	collectionPresent(t, r, collectionTopic(t, c.ctx, gammaTopic))
	if msg, held := collectionKey(t, r, collectionTopic(t, c.ctx, alphaTopic)); held {
		t.Errorf("the registration over its balance stored alpha's text at %d, which it names second", msg.Sequence)
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`); n != 1 {
		t.Errorf("context_rate = %d, want one", n)
	}
}

// indexKeySubjects are the subjects of topic's index keys in c's context.
func indexKeySubjects(t *testing.T, c *contextClient, topic string) []string {
	t.Helper()
	prefix := "$KV." + native.ContextRecordsBucket + "."
	pattern := strings.Contains(topic, "*")
	follower, patternKey := indexKeysOf(t, c, topic, pattern)
	if !pattern {
		return []string{prefix + follower}
	}
	return []string{prefix + follower, prefix + patternKey}
}

// expectedIndexCost is the charge of topic's index keys alone in c's context, whose text is stored.
func expectedIndexCost(t *testing.T, c *contextClient, topic string) int64 {
	t.Helper()
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		t.Fatal(err)
	}
	return expectedTopicCost(t, c, topic) - int64(len(text)+2560)
}

// settledStores is bucketStores of change once each refund it started has ended too.
func settledStores(t *testing.T, a *replica, change func()) map[string]int {
	t.Helper()
	return bucketStores(t, a, func() {
		change()
		testwait.Until(t, "the change's refunds to end", func() (int, bool) {
			n := catchup.PendingContextRefundsForTest(a.service)
			return n, n == 0
		})
	})
}

// A topic whose text is stored without its index keys, as an unfollow part leaves it and as the
// collector leaves a topic unfollowed 72 hours ago, is charged and stored in its place in the
// request (R7: "in the order that the request names them", "As many keys are charged and stored as
// the balance admits while it is above 0, in one write of the budget record"). A registration and a
// follow of a registered context each name such a topic with new ones, over a balance that ends in
// the last key the row stores. The change answers unavailable for context_rate, and the replica
// stores the keys the balance admits, each once, after one write of the budget, which falls by their
// charge with nothing given back. Sent again an hour later, the same change commits, and stores each
// other key once. Each row's context retires at its end, which gives the next one its slot.
func TestATextWithoutItsIndexKeysIsChargedInItsPlaceInTheRequest(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	const textOnly, first, second = betaTopic, alphaTopic, gammaTopic
	rows := []struct {
		name             string
		topics, admitted []string
	}{
		{"a new topic and then the stored text", []string{first, textOnly}, []string{first}},
		{"the stored text and then a new topic", []string{textOnly, first}, []string{textOnly}},
		{"the stored text and two new topics", []string{textOnly, first, second}, []string{textOnly, first}},
	}
	for n, change := range []string{"registration", "follow"} {
		for i, row := range rows {
			t.Run(change+"/"+row.name, func(t *testing.T) {
				c := r.contextOf(1, rigSession, n*len(rows)+i)
				c.t = t
				c.registered()
				text, err := listenerwire.EncodeCatchupTopicText(textOnly)
				if err != nil {
					t.Fatal(err)
				}
				sendContextPart(c, listenerwire.CatchupVerbUnfollow, newChangeID(), native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
				budget := "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c)
				lacks := func(topic string) []string {
					if topic == textOnly {
						return indexKeySubjects(t, c, topic)
					}
					return append(indexKeySubjects(t, c, topic), "$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, topic))
				}
				want := map[string]int{budget: 1}
				balance, last := int64(1), int64(0)
				for _, topic := range row.admitted {
					balance += last
					if last = expectedTopicCost(t, c, topic); topic == textOnly {
						last = expectedIndexCost(t, c, topic)
					}
					for _, subject := range lacks(topic) {
						want[subject] = 1
					}
				}
				setBudget(t, r, c, balance, clock.now())
				rated := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`)

				registration := c.registerRequest(row.topics...)
				send := func() (registrationReply, *native.ContextCommitAnswer, *native.ContextRefusal) {
					if change == "registration" {
						answer := c.registerWith(retryOf(registration))
						return answer, nil, answer.Refusal
					}
					result, refusal := c.followAs(registration.Change, row.topics...)
					return registrationReply{}, result, refusal
				}
				var refusal *native.ContextRefusal
				stores := settledStores(t, a, func() { _, _, refusal = send() })
				if refusal == nil || refusal.Refused != native.ContextRefusalUnavailable {
					t.Fatalf("the %s over its balance was refused %+v, want unavailable", change, refusal)
				}
				if !maps.Equal(stores, want) {
					t.Errorf("the %s over a balance of %d stored %v, want %v: the keys the balance admits, after one write of the budget", change, balance, stores, want)
				}
				if got := budgetValue(t, r, c).Balance; got != 1-last {
					t.Errorf("the %s left a balance of %d, want %d: the charge of the keys it stored", change, got, 1-last)
				}
				if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_rate"}`) - rated; n != 1 {
					t.Errorf("the %s counted %d answers for context_rate, want one", change, n)
				}

				clock.set(clock.now().Add(time.Hour))
				var answer registrationReply
				var commit *native.ContextCommitAnswer
				again := settledStores(t, a, func() { answer, commit, refusal = send() })
				if change == "registration" {
					admitted(t, "the registration sent again", answer)
				} else {
					stored(t, "the follow sent again", commit, refusal)
				}
				if again[budget] != 1 {
					t.Errorf("the %s sent again wrote the budget %d times, want once", change, again[budget])
				}
				for _, topic := range row.topics {
					for _, subject := range lacks(topic) {
						if again[subject] != 1-want[subject] {
							t.Errorf("the %s sent again stored %s %d times, want %d", change, subject, again[subject], 1-want[subject])
						}
					}
				}
				c.retired()
			})
		}
	}
}

// A change charges the index keys that its topics' stored texts lack in one write of the budget
// record, whatever their number (R7: "in one write of the budget record"): a registration and a
// follow of a registered context, and a registration in parts of a new one, each name three topics
// whose texts alone are stored, over a full balance. Each commits with every index key stored once
// and no text stored again, after one write of the budget, which falls by the charge of those index
// keys, and for the registration in parts of its authority part, which that write charges too.
func TestStoredTextsWithoutTheirIndexKeysAreChargedInOneWrite(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &testClock{}
	clock.set(time.Now())
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BudgetClock: clock.now}})
	topics := []string{betaTopic, patternTopic, gammaTopic}
	register := func(t *testing.T, c *contextClient) (int64, func()) {
		c.registered()
		return 0, func() { admitted(t, "the registration", c.registerWith(c.registerRequest(topics...))) }
	}
	follow := func(t *testing.T, c *contextClient) (int64, func()) {
		c.registered()
		return 0, func() {
			result, refusal := c.followAs(newChangeID(), topics...)
			stored(t, "the follow", result, refusal)
		}
	}
	registerInParts := func(t *testing.T, c *contextClient) (int64, func()) {
		parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
		if err != nil {
			t.Fatal(err)
		}
		stage := func(change string) {
			sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]})
		}
		manifest := func(change string, binding *native.ContextBinding) registrationReply {
			msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbRegister),
				acknowledgingManifest(t, change, native.ContextChangeRegistration, 1, binding, topics...))
			if err != nil {
				t.Fatal(err)
			}
			return registrationAnswer(t, msg)
		}
		change := newChangeID()
		stage(change)
		binding := challenged(t, "the manifest of a new context", manifest(change, nil)).Challenge
		acknowledged := newChangeID()
		stage(acknowledged)
		return int64(len(parts[0])) + 2304, func() { admitted(t, "the acknowledged manifest", manifest(acknowledged, &binding)) }
	}
	for n, row := range []struct {
		change  string
		prepare func(t *testing.T, c *contextClient) (beside int64, send func())
	}{{"registration", register}, {"follow", follow}, {"registration in parts", registerInParts}} {
		t.Run(row.change, func(t *testing.T) {
			c := r.contextOf(1, rigSession, n)
			c.t = t
			charge, send := row.prepare(t, c)
			for _, topic := range topics {
				r.writer.WriteKey(collectionTopic(t, c.ctx, topic), []byte(topic), 0)
				charge += expectedIndexCost(t, c, topic)
			}
			before := budgetValue(t, r, c).Balance
			stores := settledStores(t, a, send)
			if writes := stores["$KV."+native.ContextRecordsBucket+"."+budgetKey(t, c)]; writes != 1 {
				t.Errorf("the %s of three stored texts without their index keys wrote the budget %d times, want once", row.change, writes)
			}
			for _, topic := range topics {
				if n := stores["$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, topic)]; n != 0 {
					t.Errorf("the %s stored %s's text %d times, want none", row.change, topic, n)
				}
				for _, subject := range indexKeySubjects(t, c, topic) {
					if stores[subject] != 1 {
						t.Errorf("the %s stored %s %d times, want once", row.change, subject, stores[subject])
					}
				}
			}
			if got := budgetValue(t, r, c).Balance; got != before-charge {
				t.Errorf("the %s left a balance of %d, want %d", row.change, got, before-charge)
			}
		})
	}
}
