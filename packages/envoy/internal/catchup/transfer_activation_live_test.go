//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// activationsOf is the contexts among cs whose head names transfer transferID as its activation.
func activationsOf(r *rig, transferID string, cs ...*contextClient) []string {
	var activated []string
	for _, c := range cs {
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value != nil && h.Value.Registration.Transfer != nil && h.Value.Registration.Transfer.ID == transferID {
			activated = append(activated, c.ctx)
		}
	}
	return activated
}

// ordinaryRegistration fails t unless answer admits c's registration as ordinary: no transfer in the
// answer or in the head, which follows betaTopic, the topic the request asked.
func ordinaryRegistration(t *testing.T, r *rig, c *contextClient, what string, answer registrationReply) {
	t.Helper()
	result := admitted(t, what, answer)
	h := r.writer.Head(c.sid, c.ctx)
	if result.Transfer != nil || h.Value == nil || h.Value.Registration.Transfer != nil || h.Value.Registration.ID != result.Commit.Change {
		t.Fatalf("%s answered %+v and left the head %+v, want an ordinary registration in force", what, result, h)
	}
	if topics := r.headTopics(c.sid, c.ctx, h.Value.Follows); len(topics) != 1 || topics[0] != betaTopic {
		t.Fatalf("%s follows %v, want the topic it asked, %s", what, topics, betaTopic)
	}
}

// Two registrations of one moved session, on two contexts, meet one open transfer. The second
// passes the transfer gate's lookup of an activation before the first commits its activation, and
// is held at its first topic text until the first has answered. The first activates the transfer;
// the second's commit is conditional on a last sequence of the bucket that already holds that
// activation, so it may not activate the transfer again, and its registration is ordinary.
func TestTwoContextsOfAMovedSessionActivateAnOpenTransferOnce(t *testing.T) {
	const sid = "ses_activation_race"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	ckey, err := native.ContextCkey(sid, contextIDOf(t, sid, 1))
	if err != nil {
		t.Fatal(err)
	}
	texts := "$KV." + native.ContextRecordsBucket + "." + ckey + "." + native.ContextTopicKeyToken + "."
	var armed atomic.Bool
	reached, release := make(chan struct{}), make(chan struct{})
	hooks := catchup.Hooks{BucketWriting: func(ctx context.Context, subject string) {
		if !strings.HasPrefix(subject, texts) || !armed.CompareAndSwap(true, false) {
			return
		}
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}
	histories := catchuptest.NewHistories()
	r.start("a", 0, replicaConfig{histories: histories, hooks: hooks})
	g := &gate{t: t, r: r, histories: histories, sid: sid, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(sid, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	first, second := r.contextOf(1, sid, 0), r.contextOf(1, sid, 1)

	request := second.registerRequest(betaTopic)
	challenge := challenged(t, "the second context's registration", second.registerWith(request))
	request = acknowledging(request, challenge.Challenge)
	armed.Store(true)
	answers := askContextAsync[listenerwire.CatchupRegisterResult](second, listenerwire.CatchupVerbRegister, encode(t, request))
	testwait.Receive(t, "the second context's acknowledged registration to reach its first topic text", reached)
	answer, _ := first.admit(first.registerRequest(betaTopic))
	g.activation(first, answer, key)
	close(release)

	got := testwait.Receive(t, "the second context's acknowledged registration", answers)
	if got.err != nil {
		t.Fatalf("the second context's acknowledged registration: %v", got.err)
	}
	if got.answer.Result != nil && got.answer.Result.Transfer != nil {
		raw, _ := json.Marshal(got.answer.Result)
		t.Fatalf("the second context's registration, whose commit followed the first's activation, answered %s, activating transfer %s again", raw, transferID)
	}
	for range acknowledgementRounds {
		if got.answer.Challenge == nil {
			break
		}
		request = acknowledging(request, got.answer.Challenge.Challenge)
		got.answer = second.registerWith(request)
	}
	ordinaryRegistration(t, r, second, "the second context's registration", got.answer)
	if activated := activationsOf(r, transferID, first, second); len(activated) != 1 || activated[0] != first.ctx {
		t.Fatalf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", activated, transferID, first.ctx)
	}
}

// A registered context of a moved session registers again, for betaTopic, after the session moved
// again to a newer open transfer. Its first attempt stores the newer transfer's topics, and its next
// is held just before its commit, while a new context activates that transfer. The held commit is
// refused, since the activation moved the bucket's last sequence, and the next attempt finds the
// activation, so the registration is ordinary: its step 1 runs again for the topic it asked, whose
// text its head then names.
func TestARegisteredContextThatLosesAnActivationStoresTheTopicItAsked(t *testing.T) {
	const sid = "ses_activation_race_again"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	subject, err := native.ContextSubject(sid, contextIDOf(t, sid, 1))
	if err != nil {
		t.Fatal(err)
	}
	var armed atomic.Bool
	reached, release := make(chan struct{}), make(chan struct{})
	hooks := catchup.Hooks{RecordWriting: func(ctx context.Context, written string) {
		if written != subject || !armed.CompareAndSwap(true, false) {
			return
		}
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}}
	histories := catchuptest.NewHistories()
	a := r.start("a", 0, replicaConfig{histories: histories, hooks: hooks})
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	earlier := id.New()
	histories.Set(sid, moved(t, earlier))
	earlierKey := g.put(g.key(native.TransferOpen, earlier, ""))
	second, answer := g.register(1, nil)
	g.activation(second, answer, earlierKey)
	newer := id.New()
	move := transition(catchup.ProfileNative, 9, moveReason(t, newer))
	histories.Set(sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
	key := g.put(g.key(native.TransferOpen, newer, ""))

	armed.Store(true)
	answers := askContextAsync[listenerwire.CatchupRegisterResult](second, listenerwire.CatchupVerbRegister, encode(t, second.registerRequest(betaTopic)))
	testwait.Receive(t, "the second context's registration to reach its commit", reached)
	first := r.contextOf(1, sid, 0)
	answer, _ = first.admit(first.registerRequest(betaTopic))
	g.activation(first, answer, key)
	close(release)

	got := testwait.Receive(t, "the second context's registration", answers)
	if got.err != nil {
		t.Fatalf("the second context's registration: %v", got.err)
	}
	ordinaryRegistration(t, r, second, "the second context's registration after the first activated the newer transfer", got.answer)
	if activated := activationsOf(r, newer, first, second); len(activated) != 1 || activated[0] != first.ctx {
		t.Fatalf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", activated, newer, first.ctx)
	}
}

// The activation follows the subjects of the transfer's topic keys, which the gate lists from the
// bucket's subject index and then reads one by one. A listed key whose read answers "no message",
// which a load error gives too, proves no topic gone: the registration answers unavailable and
// writes nothing, and once the key reads again the activation follows every topic.
func TestAnActivationWhoseTopicKeyReadAnswersNoMessageIsUnavailable(t *testing.T) {
	const sid = "ses_absent_topic_key"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	a, histories, _ := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(sid, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	topic, err := native.TopicDigest(gammaTopic)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.TransferTopicKeySubject(sid, transferID, topic)
	if err != nil {
		t.Fatal(err)
	}
	missed, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == "KV_"+native.TransfersBucket && read.Subject == subject
	})
	c, answer := g.register(0, nil)
	if missed.Load() == 0 {
		t.Fatalf("the registration, answered %+v, read no topic key of the transfer", answer)
	}
	g.refused(c, answer, listenerwire.CatchupRefusalUnavailable)
	restore()
	c, answer = g.register(0, nil)
	g.activation(c, answer, key)
}

// The gate finds an activation through the session's heads, which it reads forward by the filter of
// the session's head keys. A read of that filter that answers "no message" below a head the bucket
// still holds proves no head absent: the second context's registration, whose read of the heads
// misses the first context's activation, answers unavailable and writes nothing, rather than
// activating the transfer again, and is ordinary once the heads read again.
func TestARegistrationWhoseSessionHeadsReadAnswersNoMessageIsUnavailable(t *testing.T) {
	sessionHeadsMissed(t, false)
}

// The miss holds when the read's bounded re-read, the session's newest head, answers "no message"
// too: only the subject listing of the session's heads could end the read, and it lists them.
func TestARegistrationWhoseSessionHeadsAndNewestHeadReadsAnswerNoMessageIsUnavailable(t *testing.T) {
	sessionHeadsMissed(t, true)
}

// sessionHeadsMissed registers a second context while every read of the session's heads from a
// sequence answers "no message", and, with newest, the read of the session's newest head too.
func sessionHeadsMissed(t *testing.T, newest bool) {
	t.Helper()
	const sid = "ses_absent_session_head"
	r := newRig(t, rigConfig{sessions: []string{sid}})
	a, histories, _ := startGate(r)
	g := &gate{t: t, r: r, a: a, histories: histories, sid: sid, keyState: native.TransferOpen}
	transferID := id.New()
	histories.Set(sid, moved(t, transferID))
	key := g.put(g.key(native.TransferOpen, transferID, ""))
	first, answer := g.register(0, nil)
	g.activation(first, answer, key)
	heads := "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + "." + sid + ".*"
	newestMissed := &atomic.Int64{}
	missed, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == catchuptest.ContextRecordsStream && read.Subject == heads && missedRead(read, 0, newest, newestMissed)
	})
	second, answer := g.register(1, nil)
	if missed.Load() == 0 {
		t.Fatalf("the second registration, answered %+v, read none of the session's heads", answer)
	}
	requireNewestMissed(t, newest, newestMissed, "the session's heads")
	g.refused(second, answer, listenerwire.CatchupRefusalUnavailable)
	restore()
	second, answer = g.register(1, nil)
	ordinaryRegistration(t, r, second, "the second registration once the heads read again", answer)
	if activated := activationsOf(r, transferID, first, second); len(activated) != 1 || activated[0] != first.ctx {
		t.Fatalf("the contexts %v hold the activation of transfer %s, want the first, %s, alone", activated, transferID, first.ctx)
	}
}
