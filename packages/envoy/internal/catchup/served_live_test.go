//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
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

// servedKeySubject is the subject of catch-up's served key in envoy_context_records.
var servedKeySubject = testnats.KVSubject(native.ContextRecordsBucket, listenerwire.CatchupServedKey)

// servedRecord is the served key's newest message read at its stream's leader, nil for none.
func servedRecord(t *testing.T, r *rig) *jetstream.RawStreamMsg {
	t.Helper()
	msg, err := catchup.LastBySubject(testnats.Context(t), r.js, catchuptest.ContextRecordsStream, servedKeySubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the served key at its stream's leader: %v", err)
	}
	return msg
}

// requireMarker fails t unless msg is catch-up's marker stored over the record at sequence over:
// a put that holds the expectation a KV create or update sends, naming over, and a body that
// decodes as the marker.
func requireMarker(t *testing.T, what string, msg *jetstream.RawStreamMsg, over uint64) {
	t.Helper()
	if msg == nil {
		t.Fatalf("%s: the served key holds no message, want catch-up's marker", what)
	}
	if op := msg.Header.Get("KV-Operation"); op != "" {
		t.Fatalf("%s: the served key holds a %s marker at %d, want catch-up's marker", what, op, msg.Sequence)
	}
	if got := msg.Header.Values(natsgo.ExpectedLastSubjSeqHdr); len(got) != 1 || got[0] != strconv.FormatUint(over, 10) {
		t.Errorf("%s: the served key's message at %d holds %s %v, want [%d]", what, msg.Sequence, natsgo.ExpectedLastSubjSeqHdr, got, over)
	}
	if _, err := listenerwire.DecodeCatchupServedMarker(msg.Data); err != nil {
		t.Errorf("%s: the served key's message at %d holds %q, which is no marker: %v", what, msg.Sequence, msg.Data, err)
	}
}

// awaitServes waits until every member holds the interest of each of the replica's endpoints.
func awaitServes(t *testing.T, r *rig) {
	t.Helper()
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
}

// requireNoAnswer fails t unless the replica, serving nothing, holds no subscription of its
// endpoints and $SRV.PING.envoy-catchup has no responder.
func requireNoAnswer(t *testing.T, r *rig, what string) {
	t.Helper()
	testwait.Until(t, "member "+r.cluster.Name(0)+" to list none of catch-up's subscriptions "+what, func() ([]string, bool) {
		subs := catchupSubscriptions(t, r.cluster, 0)
		return subs, len(subs) == 0
	})
	if answer, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Errorf("%s, $SRV.PING.%s answered %v (%v), want no responder", what, catchup.ServiceName, answer, err)
	}
}

// launched starts p in the background and answers the channel its Start's error comes on.
func launched(t *testing.T, p *replica) <-chan error {
	t.Helper()
	started := make(chan error, 1)
	go func() { started <- p.service.Start(testnats.Context(t)) }()
	return started
}

// operatorKV is envoy_context_records as the operator writes it.
func operatorKV(t *testing.T, r *rig) natsgo.KeyValue {
	t.Helper()
	js, err := r.operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	kv, err := js.KeyValue(native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	return kv
}

// marker is catch-up's marker's body, as a planted record carries it.
func marker(t *testing.T) []byte {
	t.Helper()
	body, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode the served marker: %v", err)
	}
	return body
}

// Once the start check passes, the replica stores served before it answers any request, makes a
// collection pass or stores a generation key: with the store held at the pinned proxy, the replica
// tries it again while it lists no endpoint, answers no ping and writes nothing else, and once the
// store lands it serves, its first pass deletes a creation record written 73 hours before by its
// clock, and the pinned connection's publishes put served ahead of the pass's writes. The stored
// marker carries the expectation of a create.
func TestTheServedMarkerIsStoredBeforeAnyAnswerPassOrGenerationKey(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	cid := contextIDOf(t, rigSession, 0)
	r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
	head, err := native.ContextHeadKey(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(73 * time.Hour)
	timers := newPassTimers()
	const every = time.Millisecond
	p := r.on(t).made("a", 0, replicaConfig{now: clock.now, passEvery: every, hooks: catchup.Hooks{PassTimer: timers.hook}})
	held := p.pinned.Withhold(servedKeySubject, "")
	started := launched(t, p)
	testwait.Until(t, "the replica to try its store of served twice", func() (int, bool) {
		n := p.count(t, servedKeySubject)
		return n, n >= 2
	})
	requireNoAnswer(t, r, "while its store of served is held")
	for _, subject := range startWrites(slices.Concat(p.subjects(t), p.pinnedSubjects(t))) {
		if subject != servedKeySubject {
			t.Errorf("while its store of served is held, the replica published %s", subject)
		}
	}
	held.Release()
	if err := testwait.Receive(t, "the replica's Start", started); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	awaitServes(t, r)
	if answer := r.on(t).contextOf(0, rigSession, 1).register(); answer.Result == nil && answer.Challenge == nil && answer.Refusal == nil {
		t.Errorf("the registration was answered %+v, want an answer", answer)
	}
	timers.firstPassMark(t, every)
	timers.take(t, "the wait after the first pass")
	collectionDeleted(t, r, head, "72h")
	pinned := p.pinnedSubjects(t)
	first := slices.Index(pinned, servedKeySubject)
	for i, subject := range pinned {
		key := strings.TrimPrefix(subject, "$KV."+native.ContextRecordsBucket+".")
		if _, generation := listenerwire.ParseCatchupGenerationKey(key); (generation || key == head) && i < first {
			t.Errorf("the pinned connection published %s at %d, before its first store of served at %d", subject, i, first)
		}
	}
	requireMarker(t, "the replica's store at its start", servedRecord(t, r), 0)
}

// limitRecords holds envoy_context_records at the bytes it stores now, refusing every new message,
// and answers the function that lifts the limit, which the test's end runs too. It stores one key
// first, since JetStream takes a limit of 0 bytes as no limit.
func limitRecords(t *testing.T, r *rig) func() {
	t.Helper()
	if _, err := operatorKV(t, r).Put("bytes-held", []byte("held")); err != nil {
		t.Fatalf("store a key in %s before its limit: %v", catchuptest.ContextRecordsStream, err)
	}
	info := r.streamInfo(catchuptest.ContextRecordsStream)
	config := info.Config
	config.MaxBytes, config.Discard = int64(info.State.Bytes), jetstream.DiscardNew
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatalf("limit %s to its stored bytes: %v", catchuptest.ContextRecordsStream, err)
	}
	lifted := false
	lift := func() {
		if lifted {
			return
		}
		lifted = true
		if _, err := r.js.UpdateStream(testnats.Context(t), info.Config); err != nil {
			t.Errorf("lift the limit of %s: %v", catchuptest.ContextRecordsStream, err)
		}
	}
	t.Cleanup(lift)
	return lift
}

// A store of served that the bucket refuses is tried again each second, and the replica answers
// nothing meanwhile: with envoy_context_records held at its stored bytes while the start check
// waits, Dispatch then reporting the step on, the replica tries the store three times, a second
// apart, while it lists no endpoint and answers no ping, and a registration sent then leaves its
// context with no head key, nor any write of one: its connections publish nothing but its stores
// of served, no pull of the queue among them. Once the limit is lifted, a store lands and the
// replica serves.
func TestTheServedStoreRetriesEachSecondAndAnswersNothingMeanwhile(t *testing.T) {
	r := newStartRig(t)
	catchuptest.FanoutOwned(t, r.cluster)
	dispatch := newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOffState))
	c := r.startChecked(t, startConfig{dispatch: dispatch})
	testwait.Until(t, "a start check of the replica to name Dispatch's step", func() (string, bool) {
		return c.logs.String(), c.facts(catchup.FactDispatchStep) >= 1
	})
	lift := limitRecords(t, r)
	dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
	var tries []time.Time
	testwait.Until(t, "the replica to try its store of served three times", func() (string, bool) {
		if n := c.count(t, servedKeySubject); n > len(tries) {
			tries = append(tries, time.Now())
		}
		return strconv.Itoa(len(tries)) + " tries; the replica's log:\n" + c.logs.String(), len(tries) >= 3
	})
	if spent := tries[2].Sub(tries[0]); spent < 1500*time.Millisecond {
		t.Errorf("the replica tried its refused store three times within %s, want a try each second", spent)
	}
	requireNoAnswer(t, r, "while its store of served is refused")
	registration := r.on(t).contextOf(0, rigSession, 1)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
	_, err := registration.conn.RequestWithContext(ctx, registration.subject(listenerwire.CatchupVerbRegister), encode(t, registration.registerRequest()))
	cancel()
	if err == nil {
		t.Errorf("while its store of served is refused, the replica answered a registration")
	}
	if h := r.writer.Head(registration.sid, registration.ctx); h.Revision != 0 {
		t.Errorf("while its store of served is refused, the registration's context has a head key at %d", h.Revision)
	}
	if err := catchup.FlushForTest(testwait.Context(t), c.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	for _, subject := range startWrites(slices.Concat(c.subjects(t), c.pinnedSubjects(t))) {
		if subject != servedKeySubject {
			t.Errorf("while its store of served is refused, the replica published %s, want nothing but its stores of served", subject)
		}
	}
	lift()
	awaitServes(t, r)
	requireMarker(t, "the store after the limit was lifted", servedRecord(t, r), 0)
}

// A store of served whose acknowledgement is lost after it committed is read again, and the
// replica's own marker counts as stored: it serves with no second store, and the key holds the
// first store's message.
func TestTheServedStoreTakesItsOwnMarkerAfterALostAcknowledgement(t *testing.T) {
	r := newRig(t, rigConfig{})
	p := r.on(t).made("a", 0, replicaConfig{})
	next := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq + 1
	lost := p.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, next)
	started := launched(t, p)
	testwait.Receive(t, "the store of served to commit with its acknowledgement held", lost.Held())
	lost.Drop()
	if err := testwait.Receive(t, "the replica's Start", started); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	awaitServes(t, r)
	msg := servedRecord(t, r)
	requireMarker(t, "the store whose acknowledgement was lost", msg, 0)
	if msg.Sequence != next {
		t.Errorf("the served key holds a message at %d, want the first store's at %d", msg.Sequence, next)
	}
	if n := p.count(t, servedKeySubject); n != 1 {
		t.Errorf("the replica published %d stores of served, want the one whose acknowledgement was lost", n)
	}
}

// A store of served that the network drops before it commits is answered with no acknowledgement,
// and the replica reads the key again and stores it on its next try: served stands once the
// replica lists its endpoints.
func TestTheServedStoreRereadsAfterADroppedStore(t *testing.T) {
	r := newRig(t, rigConfig{})
	p := r.on(t).made("a", 0, replicaConfig{})
	held := p.pinned.Withhold(servedKeySubject, "")
	started := launched(t, p)
	testwait.Receive(t, "the replica's first store of served", held.Held())
	held.Drop()
	if err := testwait.Receive(t, "the replica's Start", started); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
		requireMarker(t, "once the replica lists the endpoint "+subject, servedRecord(t, r), 0)
	}
	if n := p.count(t, servedKeySubject); n != 2 {
		t.Errorf("the replica published %d stores of served, want the dropped one and one more", n)
	}
}

// A served key that holds catch-up's marker, stored by another replica, counts as stored: the
// replica serves, stores nothing on the key, and the key keeps its revision.
func TestAServedMarkerThatStandsCountsAsStored(t *testing.T) {
	r := newRig(t, rigConfig{})
	revision, err := operatorKV(t, r).Create(listenerwire.CatchupServedKey, marker(t))
	if err != nil {
		t.Fatalf("store catch-up's marker as another replica: %v", err)
	}
	logs := &logtest.Buffer{}
	p := r.on(t).made("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil))})
	started := launched(t, p)
	testwait.Until(t, "the replica to serve, or to try its store of served twice", func() (string, bool) {
		return logs.String(), len(catchupSubscriptions(t, r.cluster, 0)) > 0 || strings.Count(logs.String(), "catch-up's store of its served marker failed") >= 2
	})
	if err := testwait.Receive(t, "the replica's Start", started); err != nil {
		t.Fatalf("start the replica: %v", err)
	}
	if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) == 0 {
		t.Fatalf("the replica serves nothing over a served key that holds catch-up's marker:\n%s", logs.String())
	}
	if msg := servedRecord(t, r); msg == nil || msg.Sequence != revision {
		t.Errorf("the served key holds %+v, want catch-up's marker at %d", msg, revision)
	}
	if n := p.count(t, servedKeySubject); n != 0 {
		t.Errorf("the replica published %d stores of served over catch-up's marker, want none", n)
	}
}

// The served key outlives Dispatch's step off and the replica's stop: once the replica serves,
// Dispatch reports the step off and the replica stops, and the key keeps its value and revision.
func TestTheServedKeyOutlivesStepOffAndStop(t *testing.T) {
	r := newStartRig(t)
	catchuptest.FanoutOwned(t, r.cluster)
	dispatch := newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
	c := r.startChecked(t, startConfig{dispatch: dispatch})
	c.requireServing(t, r)
	stored := servedRecord(t, r)
	requireMarker(t, "the replica's store at its start", stored, 0)
	dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOffState))
	if err := c.service.Stop(testwait.Context(t)); err != nil {
		t.Fatalf("stop the replica: %v", err)
	}
	if msg := servedRecord(t, r); msg == nil || msg.Sequence != stored.Sequence || string(msg.Data) != string(stored.Data) {
		t.Errorf("after the step off and the stop, the served key holds %+v, want the message at %d", msg, stored.Sequence)
	}
}

// A replica's store at its start writes catch-up's marker over a delete or a purge marker on the
// served key, conditional on that marker's revision, before it answers any request.
func TestTheStartStoreWritesOverADeleteOrPurgeMarker(t *testing.T) {
	r := newRig(t, rigConfig{})
	for _, row := range []struct {
		name  string
		erase func(kv natsgo.KeyValue) error
	}{
		{"delete", func(kv natsgo.KeyValue) error { return kv.Delete(listenerwire.CatchupServedKey) }},
		{"purge", func(kv natsgo.KeyValue) error { return kv.Purge(listenerwire.CatchupServedKey) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			kv := operatorKV(t, r)
			if _, err := kv.Put(listenerwire.CatchupServedKey, []byte("a value to erase")); err != nil {
				t.Fatalf("store a value on the served key: %v", err)
			}
			if err := row.erase(kv); err != nil {
				t.Fatalf("%s the served key: %v", row.name, err)
			}
			erased := servedRecord(t, r)
			if erased == nil || erased.Header.Get("KV-Operation") == "" {
				t.Fatalf("the served key holds %+v after the %s, want its marker", erased, row.name)
			}
			p := r.on(t).made("a", 0, replicaConfig{})
			if err := testwait.Receive(t, "the replica's Start", launched(t, p)); err != nil {
				t.Fatalf("start the replica: %v", err)
			}
			awaitServes(t, r)
			requireMarker(t, "the store over the "+row.name+" marker", servedRecord(t, r), erased.Sequence)
		})
	}
}

// A replica's store at its start writes catch-up's marker over a record the server stored as its
// own on the served key, conditional on that record's revision, before it answers any request: a
// JetStream API answer, a direct get's copy of a key whose body is the marker's form, and that copy
// asked with no_hdr, stored with no header at all.
func TestTheStartStoreWritesOverAServerWrittenRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	kv := operatorKV(t, r)
	const source = "served-form"
	if _, err := kv.Put(source, marker(t)); err != nil {
		t.Fatalf("store a key whose body is the marker's form: %v", err)
	}
	copyOf := func(noHeaders bool) func(t *testing.T) uint64 {
		return func(t *testing.T) uint64 {
			data := `{"last_by_subj":"` + testnats.KVSubject(native.ContextRecordsBucket, source) + `"}`
			if noHeaders {
				data = `{"last_by_subj":"` + testnats.KVSubject(native.ContextRecordsBucket, source) + `","no_hdr":true}`
			}
			return testnats.ServerWritesKey(t, r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, "$JS.API.DIRECT.GET."+catchuptest.ContextRecordsStream, []byte(data))
		}
	}
	for _, row := range []struct {
		name  string
		plant func(t *testing.T) uint64
	}{
		{"api_answer", func(t *testing.T) uint64 {
			return testnats.ServerWritesKey(t, r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, testnats.StreamInfo(catchuptest.ContextRecordsStream), nil)
		}},
		{"direct_get_copy", copyOf(false)},
		{"direct_get_copy_no_hdr", copyOf(true)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := kv.Purge(listenerwire.CatchupServedKey); err != nil {
				t.Fatalf("purge the served key: %v", err)
			}
			planted := row.plant(t)
			p := r.on(t).made("a", 0, replicaConfig{})
			if err := testwait.Receive(t, "the replica's Start", launched(t, p)); err != nil {
				t.Fatalf("start the replica: %v", err)
			}
			awaitServes(t, r)
			requireMarker(t, "the store over the server's "+row.name, servedRecord(t, r), planted)
		})
	}
}

// A replica that has read a confirmation record it cannot take stores no served marker: it reads the
// record while it waits at its start for Dispatch's step, which then turns on, and once its start
// check has passed it publishes no store of served, whose key holds nothing.
func TestAReplicaThatReadABadConfirmationRecordStoresNoServedMarker(t *testing.T) {
	r := newStartRig(t)
	catchuptest.FanoutOwned(t, r.cluster)
	if _, err := r.js.Publish(testnats.Context(t), native.CatchupVisibilitySubject, []byte(`{"form":4,"stream_id":"control","confirmed":1}`)); err != nil {
		t.Fatal(err)
	}
	dispatch := newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOffState))
	c := r.startChecked(t, startConfig{dispatch: dispatch})
	testwait.Until(t, "the replica to read the confirmation record it cannot take", func() (int64, bool) {
		n := counter(t, c.service, catchup.RecordFormRefusedSeries)
		return n, n == 1
	})
	dispatch.answer(catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
	testwait.Until(t, "the replica's start check to pass", func() (int64, bool) {
		waiting := counter(t, c.service, catchup.StartWaitingSeries)
		return waiting, waiting == 0
	})
	testwait.Span(t, 2500*time.Millisecond, "a store of served held back shows only as its absence past two of its tries, a second apart")
	if n := c.count(t, servedKeySubject); n != 0 {
		t.Errorf("the replica published %d stores of served after it read a confirmation record it cannot take, want none", n)
	}
	if msg := servedRecord(t, r); msg != nil {
		t.Errorf("the served key holds a message at %d, stored by a replica that may store nothing", msg.Sequence)
	}
}

// No served key while the start check waits: with Dispatch reporting the step off, and with
// fan-out's readiness entry missing, the replica's start check names the failing fact twice, and
// the served key holds nothing and the replica published no store of it.
func TestNoServedKeyWhileTheStartCheckWaits(t *testing.T) {
	r := newStartRig(t)
	stepOn := func(t *testing.T) *startDispatch {
		return newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOnState))
	}
	for _, row := range []struct {
		name     string
		fact     string
		dispatch func(t *testing.T, r *rig) *startDispatch
	}{
		{"step_off", catchup.FactDispatchStep, func(t *testing.T, r *rig) *startDispatch {
			catchuptest.FanoutOwned(t, r.cluster)
			return newStartDispatch(t, catchuptest.DispatchHealthz(t, catchuptest.DispatchStepOffState))
		}},
		{"entry_missing", catchup.FactFanoutOwnership, func(t *testing.T, r *rig) *startDispatch {
			removeReadiness(t, r)
			return stepOn(t)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := r.on(t)
			c := r.startChecked(t, startConfig{dispatch: row.dispatch(t, r)})
			testwait.Until(t, "two start checks of the replica to name "+row.fact, func() (string, bool) {
				return c.logs.String(), c.facts(row.fact) >= 2
			})
			if msg := servedRecord(t, r); msg != nil {
				t.Errorf("while the start check waits, the served key holds a message at %d", msg.Sequence)
			}
			if err := catchup.FlushForTest(testwait.Context(t), c.service); err != nil {
				t.Fatalf("flush the replica's connections: %v", err)
			}
			if n := c.count(t, servedKeySubject); n != 0 {
				t.Errorf("while the start check waits, the replica published %d stores of served", n)
			}
		})
	}
}

// A serving replica reads served again at each due of its served-key timer, a minute, and stores
// its marker over whatever is not catch-up's marker, conditional on that record's revision, and
// logs the sequence it replaced: a purge marker, a delete marker, a foreign put, a headerless put
// with the marker's body, a direct get's copy, that copy asked with no_hdr, and a pull consumer's
// status record. The replica asks for its first such timer before it serves. ENVOY_NOTIFICATIONS
// holds no message on the served key's subject.
func TestAServingReplicaRewritesTheServedKeyWithinAMinute(t *testing.T) {
	r := newRig(t, rigConfig{})
	kv := operatorKV(t, r)
	const source = "served-form"
	if _, err := kv.Put(source, marker(t)); err != nil {
		t.Fatalf("store a key whose body is the marker's form: %v", err)
	}
	directGet := "$JS.API.DIRECT.GET." + catchuptest.ContextRecordsStream
	request, data := testnats.NoWaitPull(t, r.operator, native.ContextRecordsBucket)
	for _, row := range []struct {
		name  string
		plant func(t *testing.T) uint64
	}{
		{"purge", func(t *testing.T) uint64 {
			if err := kv.Purge(listenerwire.CatchupServedKey); err != nil {
				t.Fatalf("purge the served key: %v", err)
			}
			return servedRecord(t, r).Sequence
		}},
		{"delete", func(t *testing.T) uint64 {
			if err := kv.Delete(listenerwire.CatchupServedKey); err != nil {
				t.Fatalf("delete the served key: %v", err)
			}
			return servedRecord(t, r).Sequence
		}},
		{"foreign_put", func(t *testing.T) uint64 {
			revision, err := kv.Put(listenerwire.CatchupServedKey, []byte(`{"owner":"someone else"}`))
			if err != nil {
				t.Fatalf("put a foreign value on the served key: %v", err)
			}
			return revision
		}},
		{"headerless_marker_body", func(t *testing.T) uint64 {
			revision, err := kv.Put(listenerwire.CatchupServedKey, marker(t))
			if err != nil {
				t.Fatalf("put the marker's body with no expectation: %v", err)
			}
			return revision
		}},
		{"direct_get_copy", func(t *testing.T) uint64 {
			return testnats.ServerWritesKey(t, r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, directGet,
				[]byte(`{"last_by_subj":"`+testnats.KVSubject(native.ContextRecordsBucket, source)+`"}`))
		}},
		{"direct_get_copy_no_hdr", func(t *testing.T) uint64 {
			return testnats.ServerWritesKey(t, r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, directGet,
				[]byte(`{"last_by_subj":"`+testnats.KVSubject(native.ContextRecordsBucket, source)+`","no_hdr":true}`))
		}},
		{"status_record", func(t *testing.T) uint64 {
			return testnats.ServerWritesKey(t, r.operator, native.ContextRecordsBucket, listenerwire.CatchupServedKey, request, data)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &logtest.Buffer{}
			timers := newPassTimers()
			p := r.on(t).made("a", 0, replicaConfig{logger: slog.New(slog.NewJSONHandler(logs, nil)), hooks: catchup.Hooks{ServedTimer: timers.hook}})
			started := launched(t, p)
			var timer passTimer
			ctx := testwait.Context(t)
			for timer.fire == nil {
				select {
				case timer = <-timers.asked:
				case err := <-started:
					if err != nil {
						t.Fatalf("start the replica: %v", err)
					}
					started = nil
				case <-ctx.Done():
					t.Fatalf("the replica asked for no timer of its served key's reads:\n%s", logs.String())
				}
			}
			if timer.d != time.Minute {
				t.Errorf("the replica's served-key timer runs %s, want a minute", timer.d)
			}
			requireNoAnswer(t, r, "while its first served-key timer is held")
			close(timer.resume)
			if started != nil {
				if err := testwait.Receive(t, "the replica's Start", started); err != nil {
					t.Fatalf("start the replica: %v", err)
				}
			}
			awaitServes(t, r)
			planted := row.plant(t)
			timer.fire <- time.Now()
			timers.take(t, "the replica's next served-key timer, once its read at the due has ended")
			requireMarker(t, "the store at the minute's due over the "+row.name, servedRecord(t, r), planted)
			_, ok := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
				replaced, _ := line["replaced"].(float64)
				return line["msg"] == catchup.ServedStoredLine && uint64(replaced) == planted
			})
			if !ok {
				t.Errorf("the replica logged no store of served naming the replaced sequence %d:\n%s", planted, logs.String())
			}
			if _, err := catchup.LastBySubject(testnats.Context(t), r.js, bus.Stream, servedKeySubject); !errors.Is(err, bus.ErrNoMessage) {
				t.Errorf("%s holds a message on %s (%v), want none", bus.Stream, servedKeySubject, err)
			}
			if err := p.service.Stop(testwait.Context(t)); err != nil {
				t.Fatalf("stop the replica: %v", err)
			}
		})
	}
}

// A collection pass never touches the served key: with the replica's clock 73 hours past its store
// of served, a whole pass ends with no error and the key keeps its message.
func TestACollectionPassNeverTouchesTheServedKey(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	a := r.start("a", 0, replicaConfig{now: clock.now})
	stored := servedRecord(t, r)
	requireMarker(t, "the replica's store at its start", stored, 0)
	clock.advance(73 * time.Hour)
	collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
	if msg := servedRecord(t, r); msg == nil || msg.Sequence != stored.Sequence {
		t.Errorf("after a collection pass, the served key holds %+v, want the message at %d", msg, stored.Sequence)
	}
}
