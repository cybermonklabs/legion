//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"strconv"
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
	"github.com/sjawhar/envoy/topology"
)

func TestTheServiceCommitsEquivalentOwnerRetirementRequestsOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	r.start("b", 1, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	head := r.writer.Head(c.sid, c.ctx)
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: head.Revision}
	subject := native.RetirementRequestSubject(0)
	r.writer.Notification(subject, encode(t, request))
	last := r.writer.Notification(subject, []byte(fmt.Sprintf("{\n \"revision\": %d, \"ctx\": %q, \"v\": 2, \"sid\": %q, \"term\": 7\n}", head.Revision, c.ctx, c.sid)))
	retired := testwait.Until(t, "the owner request to commit a retired head", func() (uint64, bool) {
		value := r.writer.Head(c.sid, c.ctx)
		return value.Revision, value.Value != nil && value.Value.Status == listenerwire.CatchupStatusRetired
	})
	cut := r.writer.Landed(c.sid, c.ctx, retired)
	consumer, err := r.js.Consumer(testnats.Context(t), bus.Stream, topology.CatchupRetirementsDurable)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "both equivalent owner requests to be acknowledged", func() (bool, bool) {
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return true, info.AckFloor.Stream >= last
	})
	commits := 0
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if value := record.Value; value != nil && value.Retirement != nil {
			commits++
			if record.Revision != retired || value.Change.ID != catchup.OwnerRetirementChange(request) || value.Retirement.Term != request.Term || value.Retirement.Revision != request.Revision {
				t.Errorf("owner request committed %+v at revision %d, want one retirement at %d of %+v", value, record.Revision, retired, request)
			}
		}
	}
	if commits != 1 {
		t.Errorf("equivalent owner requests made %d retired head records, want one", commits)
	}
	retiredTail(t, r, c, "the tail check after the owner's retirement", cut)
}

// ownerAck is one acknowledgement a replica sent for a delivery of catchup-retirements: the stream
// sequence of the request it answers, the delivery's count, its body, and when the operator's
// subscription heard it.
type ownerAck struct {
	seq       uint64
	delivered uint64
	body      string
	at        time.Time
}

// ownerAcks is every acknowledgement sent for a delivery of catchup-retirements, with its body, as
// the operator's subscription to the durable's acknowledgement subjects hears it.
type ownerAcks struct {
	mu   sync.Mutex
	acks []ownerAck
}

// recordOwnerAcks subscribes the operator to catchup-retirements' acknowledgement subjects, in
// nats-server's subject form and in the form its ack format v2 puts the domain and the account's
// hash first in.
func recordOwnerAcks(t *testing.T, r *rig) *ownerAcks {
	t.Helper()
	acks := &ownerAcks{}
	for _, subject := range []string{
		"$JS.ACK." + bus.Stream + "." + topology.CatchupRetirementsDurable + ".>",
		"$JS.ACK.*.*." + bus.Stream + "." + topology.CatchupRetirementsDurable + ".>",
	} {
		if _, err := r.operator.Subscribe(subject, acks.add); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions to %s's acknowledgements: %v", topology.CatchupRetirementsDurable, err)
	}
	return acks
}

func (a *ownerAcks) add(msg *natsgo.Msg) {
	tokens := strings.Split(msg.Subject, ".")
	var seq, delivered uint64
	for i := 2; i+3 < len(tokens); i++ {
		if tokens[i] == bus.Stream && tokens[i+1] == topology.CatchupRetirementsDurable {
			delivered, _ = strconv.ParseUint(tokens[i+2], 10, 64)
			seq, _ = strconv.ParseUint(tokens[i+3], 10, 64)
			break
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.acks = append(a.acks, ownerAck{seq: seq, delivered: delivered, body: string(msg.Data), at: time.Now()})
}

// of is each acknowledgement of a delivery of the request at seq so far whose body starts with kind,
// in the order they were heard.
func (a *ownerAcks) of(seq uint64, kind string) []ownerAck {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(a.acks), func(ack ownerAck) bool {
		return ack.seq != seq || !strings.HasPrefix(ack.body, kind)
	})
}

// acknowledged waits until the request at seq is acknowledged, and returns the first acknowledgement.
func (a *ownerAcks) acknowledged(t *testing.T, what string, seq uint64) ownerAck {
	t.Helper()
	return testwait.Until(t, what, func() (ownerAck, bool) {
		acked := a.of(seq, "+ACK")
		if len(acked) == 0 {
			return ownerAck{}, false
		}
		return acked[0], true
	})
}

// answered waits for the first answer, other than an in-progress, to a delivery of the request at
// seq whose count is above after, and fails t at once unless that answer is an acknowledgement: a
// negative acknowledgement or a termination ends the wait.
func (a *ownerAcks) answered(t *testing.T, what string, seq, after uint64) ownerAck {
	t.Helper()
	answer := testwait.Until(t, what+" to be answered", func() (ownerAck, bool) {
		for _, ack := range a.of(seq, "") {
			if ack.delivered > after && !strings.HasPrefix(ack.body, "+WPI") {
				return ack, true
			}
		}
		return ownerAck{}, false
	})
	if !strings.HasPrefix(answer.body, "+ACK") {
		t.Fatalf("%s, delivery %d of the request at %d, was answered %q, want an acknowledgement", what, answer.delivered, seq, answer.body)
	}
	return answer
}

// notificationTime is when ENVOY_NOTIFICATIONS stored its message at seq.
func notificationTime(t *testing.T, r *rig, seq uint64) time.Time {
	t.Helper()
	stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	msg, err := stream.GetMsg(testnats.Context(t), seq)
	if err != nil {
		t.Fatalf("read the message at %d of %s: %v", seq, bus.Stream, err)
	}
	return msg.Time
}

// ownerRetirements is each record of c's head subject that holds an owner's retirement.
func ownerRetirements(r *rig, c *contextClient) []catchuptest.HeadRecord {
	return slices.DeleteFunc(r.writer.Records(c.sid, c.ctx), func(record catchuptest.HeadRecord) bool {
		return record.Value == nil || record.Value.Retirement == nil
	})
}

// retiredBy fails t unless c's head key holds the owner's retirement request committed, and returns
// the head.
func retiredBy(t *testing.T, r *rig, c *contextClient, request listenerwire.CatchupOwnerRetirementRequest) catchuptest.StoredHead {
	t.Helper()
	head := r.writer.Head(c.sid, c.ctx)
	if v := head.Value; v == nil || v.Status != listenerwire.CatchupStatusRetired || v.Change.ID != catchup.OwnerRetirementChange(request) ||
		v.Retirement == nil || v.Retirement.Term != request.Term || v.Retirement.Revision != request.Revision {
		t.Fatalf("the head key of %s holds %+v, want the retirement %+v", c.ctx, head, request)
	}
	return head
}

// A request of fan-out's format through catchup-retirements takes effect only on the head revision
// it names: the request that names the head key's current revision commits the retirement, whose
// record lands before the request is acknowledged; the request that names a revision a follow then
// replaced takes no effect, the follow stays in force, and the request is acknowledged.
func TestAnOwnerRetirementRequestCommitsOnlyOnTheRevisionItNames(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	acks := recordOwnerAcks(t, r)
	named := r.contextOf(1, rigSession, 0)
	named.registered(alphaTopic)
	replaced := r.contextOf(1, rigSession, 1)
	replaced.registered(alphaTopic)
	before := r.writer.Head(replaced.sid, replaced.ctx).Revision
	replaced.followed(betaTopic)
	followed := r.writer.Head(replaced.sid, replaced.ctx)
	subject := native.RetirementRequestSubject(0)
	stale := r.writer.Notification(subject, encode(t, listenerwire.CatchupOwnerRetirementRequest{SessionID: replaced.sid, ContextID: replaced.ctx, Term: 7, Revision: before}))
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: named.sid, ContextID: named.ctx, Term: 7, Revision: r.writer.Head(named.sid, named.ctx).Revision}
	current := r.writer.Notification(subject, encode(t, request))
	acks.answered(t, "the request that names a replaced revision", stale, 0)
	acked := acks.acknowledged(t, "the request that names the current revision to be acknowledged", current)
	head := retiredBy(t, r, named, request)
	landed := r.writer.Landed(named.sid, named.ctx, head.Revision)
	if stored := notificationTime(t, r, landed); acked.at.Before(stored) {
		t.Errorf("the request was acknowledged at %s, before its retirement's record landed at %s", acked.at, stored)
	}
	retiredTail(t, r, named, "the tail check of the context the owner's request retired", landed)
	if h := r.writer.Head(replaced.sid, replaced.ctx); h.Revision != followed.Revision || h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRegistered {
		t.Errorf("the request that names the replaced revision %d left the head %+v, want the follow at %d in force", before, h, followed.Revision)
	}
	if retirements := ownerRetirements(r, replaced); len(retirements) != 0 {
		t.Errorf("the request that names the replaced revision %d stored the retirements %+v, want none", before, retirements)
	}
	if tail := replaced.tailCheck(); tail.Result == nil {
		t.Errorf("the tail check after the request that names a replaced revision answered %+v, want the context's tail", tail)
	}
}

// A request whose replica stopped after its commit and before its acknowledgement is delivered
// again: the next replica's handling finds the request's change in the head key, writes nothing to
// the bucket, waits for the record's landing and acknowledges the request, and the context retires
// once.
func TestAnOwnerRetirementRequestStoppedBeforeItsAcknowledgementRetiresOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	var armed atomic.Pointer[listenerwire.CatchupOwnerRetirementRequest]
	var armedSubject atomic.Value
	committed := make(chan uint64, 1)
	hooks := catchup.Hooks{LandingReading: func(ctx context.Context, subject string, revision uint64) {
		request := armed.Load()
		if request == nil || subject != armedSubject.Load() || revision <= request.Revision {
			return
		}
		select {
		case committed <- revision:
		default:
			return
		}
		// The replica stops here, after its commit and before the landing wait that precedes the
		// acknowledgement.
		<-ctx.Done()
	}}
	a := r.start("a", 0, replicaConfig{hooks: hooks})
	acks := recordOwnerAcks(t, r)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	subject, err := native.ContextSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	armedSubject.Store(subject)
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: r.writer.Head(c.sid, c.ctx).Revision}
	armed.Store(&request)
	seq := r.writer.Notification(native.RetirementRequestSubject(0), encode(t, request))
	revision := testwait.Receive(t, "the owner's retirement to commit", committed)
	if early := acks.of(seq, "+ACK"); len(early) != 0 {
		t.Fatalf("the request was acknowledged %+v before its retirement's landing wait", early)
	}
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	bucket := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	r.start("b", 1, replicaConfig{})
	// The stopped replica took the request's first delivery, and may have answered it as it stopped.
	acks.answered(t, "the request delivered again", seq, 1)
	if last := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; last != bucket {
		t.Errorf("the second handling of the request moved the bucket stream's last sequence from %d to %d, want no write", bucket, last)
	}
	head := retiredBy(t, r, c, request)
	if head.Revision != revision {
		t.Errorf("the head key holds the retirement at %d, want the first handling's commit at %d", head.Revision, revision)
	}
	landed := r.writer.Landed(c.sid, c.ctx, revision)
	if retirements := ownerRetirements(r, c); len(retirements) != 1 || retirements[0].Seq != landed {
		t.Errorf("the request stored the retirement records %+v, want one, at %d", retirements, landed)
	}
	retiredTail(t, r, c, "the tail check of the context retired once", landed)
}

// With landing_wait shortened, a request whose retirement's record cannot land, the bucket's source
// paused, is answered by a negative acknowledgement delayed by one second and by no
// acknowledgement: it is delivered again and handled again with no second commit, each wait counted
// under the retirement label. Once the source resumes, the retirement lands once and the request is
// acknowledged after the landing.
func TestAnOwnerRetirementRequestWhoseRecordCannotLandIsNakedUntilItLands(t *testing.T) {
	const landingWait = 250 * time.Millisecond
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: []string{catchup.LandingWaitSetting + "=" + landingWait.String()}})
	acks := recordOwnerAcks(t, r)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: r.writer.Head(c.sid, c.ctx).Revision}
	waits := landingWaitsOf(t, a, "retirement")
	pauseHeadSource(t, r, 1)
	seq := r.writer.Notification(native.RetirementRequestSubject(0), encode(t, request))
	committed := testwait.Until(t, "the owner's retirement to commit", func() (uint64, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h.Revision, h.Value != nil && h.Value.Change.ID == catchup.OwnerRetirementChange(request)
	})
	testwait.Span(t, 4*time.Second, "the source stays paused across several landing waits and one-second negative acknowledgements; "+
		"no state the test reads marks the end of handlings that must keep failing to land")
	nak := fmt.Sprintf(`-NAK {"delay": %d}`, time.Second.Nanoseconds())
	naks := acks.of(seq, "-NAK")
	if len(naks) < 2 || slices.ContainsFunc(naks, func(ack ownerAck) bool { return ack.body != nak }) {
		t.Errorf("while the record could not land the request was naked %+v, want it delivered again and each delivery answered %s", naks, nak)
	}
	if early := acks.of(seq, "+ACK"); len(early) != 0 {
		t.Errorf("the request was acknowledged %+v while its retirement's record could not land", early)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != committed {
		t.Errorf("a later handling of the request moved the head key from %d to %d, want no second commit", committed, h.Revision)
	}
	if got := landingWaitsOf(t, a, "retirement") - waits; got < 2 {
		t.Errorf("the handlings counted %d landing waits under retirement, want one for each", got)
	}
	resumeHeadSource(t, r, 1)
	landed := r.writer.Landed(c.sid, c.ctx, committed)
	acked := acks.acknowledged(t, "the request to be acknowledged once its record landed", seq)
	if stored := notificationTime(t, r, landed); acked.at.Before(stored) {
		t.Errorf("the request was acknowledged at %s, before its retirement's record landed at %s", acked.at, stored)
	}
	retiredBy(t, r, c, request)
	if retirements := ownerRetirements(r, c); len(retirements) != 1 {
		t.Errorf("the request stored the retirement records %+v, want one", retirements)
	}
	retiredTail(t, r, c, "the tail check of the context retired once its record landed", landed)
}

// A request whose body does not decode is terminated and counted, and the valid request behind it
// is delivered and its retirement lands: catchup-retirements holds one unacknowledged delivery at a
// time, so an undecodable request left unanswered would hold every request behind it.
func TestAnUndecodableOwnerRetirementRequestIsTerminatedAndTheNextIsServed(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	acks := recordOwnerAcks(t, r)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	before := counter(t, a.service, catchup.UndecodableRetirementsSeries)
	subject := native.RetirementRequestSubject(0)
	undecodable := r.writer.Notification(subject, []byte("not a retirement request"))
	request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 7, Revision: r.writer.Head(c.sid, c.ctx).Revision}
	valid := r.writer.Notification(subject, encode(t, request))
	// A replica that holds the undecodable request tells the server every third of the durable's
	// AckWait that it is in progress, so an answer other than its termination ends this wait long
	// before the test's deadline.
	testwait.Until(t, "the valid request behind the undecodable one to be acknowledged, or the undecodable one to be answered other than by its termination", func() (string, bool) {
		answered := acks.of(undecodable, "")
		held := slices.ContainsFunc(answered, func(ack ownerAck) bool { return !strings.HasPrefix(ack.body, "+TERM") })
		return fmt.Sprintf("the undecodable request answered %+v", answered), held || len(acks.of(valid, "+ACK")) != 0
	})
	if answered := acks.of(undecodable, ""); len(answered) != 1 || !strings.HasPrefix(answered[0].body, "+TERM") {
		t.Fatalf("the undecodable request was answered %+v, want one termination", answered)
	}
	acks.acknowledged(t, "the valid request behind the undecodable one to be acknowledged", valid)
	if got := counter(t, a.service, catchup.UndecodableRetirementsSeries) - before; got != 1 {
		t.Errorf("%s rose by %d, want one", catchup.UndecodableRetirementsSeries, got)
	}
	head := retiredBy(t, r, c, request)
	retiredTail(t, r, c, "the tail check of the context the valid request retired", r.writer.Landed(c.sid, c.ctx, head.Revision))
}
