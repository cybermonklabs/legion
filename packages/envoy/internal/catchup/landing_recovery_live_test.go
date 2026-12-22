//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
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
)

// unlandedLandingWait is the landing_wait of a replica whose test needs a landing wait to run out:
// the answer it checks is the one a wait that ends unlanded gives.
const unlandedLandingWait = 500 * time.Millisecond

// recoveryReplicaConfig starts a replica on the service's default landing_wait, so a test whose
// answer needs a head value to land does not depend on how soon a loaded machine copies the record.
func recoveryReplicaConfig() replicaConfig {
	return replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}}
}

// unlandedReplicaConfig starts a replica whose landing waits end after unlandedLandingWait.
func unlandedReplicaConfig() replicaConfig {
	return replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=" + unlandedLandingWait.String()}}
}

func pauseHeadSource(t *testing.T, r *rig, epoch uint64) {
	t.Helper()
	paused, err := r.js.PauseConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch), time.Now().Add(24*time.Hour))
	if err != nil || !paused.Paused {
		t.Fatalf("pause head source %d: %+v, %v", epoch, paused, err)
	}
	awaitHeadSourcePaused(t, r, epoch, true)
}

func resumeHeadSource(t *testing.T, r *rig, epoch uint64) {
	t.Helper()
	resumed, err := r.js.ResumeConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch))
	if err != nil || resumed.Paused {
		t.Fatalf("resume head source %d: %+v, %v", epoch, resumed, err)
	}
	awaitHeadSourcePaused(t, r, epoch, false)
}

// awaitHeadSourcePaused waits until the consumer's own leader reports the paused state. The meta
// leader answers a pause or a resume once it proposes the change, before the consumer's leader
// applies it, and a source message written in between waits for the next heartbeat.
func awaitHeadSourcePaused(t *testing.T, r *rig, epoch uint64, want bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("head source %d's leader to report paused %v", epoch, want), func() (bool, bool) {
		consumer, err := r.js.PushConsumer(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadSourceConsumer(epoch))
		if err != nil {
			t.Fatal(err)
		}
		info, err := consumer.Info(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.Paused, info.Paused == want
	})
}

func landingSample(t *testing.T, s *catchup.Service, name string) float64 {
	t.Helper()
	out := httptest.NewRecorder()
	s.Handler().ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(out.Body.String()) {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(line), name+" "); ok {
			value, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
	}
	return 0
}

// An ordinary write of envoy_context_records counts as unreflected until a reading that started
// after ENVOY_NOTIFICATIONS stored its record, not after the bucket's acknowledgement: a reading
// that starts before that store and ends after it keeps a follow's head counted, and only the next
// reading releases it. Its landing_wait is below the 200 ms before a landing wait syncs, so the
// follow's head is the one ordinary write counted.
func TestAnOrdinaryWriteStaysUnreflectedUntilAReadingAfterItsRecordLanded(t *testing.T) {
	r := newRig(t, rigConfig{})
	var holding atomic.Bool
	held, release := make(chan struct{}, 1), make(chan struct{})
	hooks := catchup.Hooks{AdmissionReading: func(ctx context.Context) {
		if holding.CompareAndSwap(true, false) {
			held <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}, ClockSkew: new(time.Duration)}
	a := r.start("a", 0, replicaConfig{hooks: hooks, env: []string{catchup.LandingWaitSetting + "=180ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("a reading after the registration landed leaves %d bytes counted", unreflected)
	}
	before := r.writer.Head(c.sid, c.ctx).Revision
	pauseHeadSource(t, r, 1)
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
	follow := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, request))
	revision := testwait.Until(t, "the bucket to acknowledge the follow's head", func() (uint64, bool) {
		revision := r.writer.Head(c.sid, c.ctx).Revision
		return revision, revision > before
	})
	if got := testwait.Receive(t, "the follow's answer", follow); got.err != nil || got.answer.Refusal == nil || got.answer.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("a follow whose head the paused source holds back answered %+v, %v; want unavailable", got.answer, got.err)
	}
	holding.Store(true)
	first := make(chan asked[uint64], 1)
	go func() {
		unreflected, err := catchup.AdmissionReadForTest(testnats.Context(t), a.service)
		first <- asked[uint64]{answer: unreflected, err: err}
	}()
	testwait.Receive(t, "the first reading to send its request", held)
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, revision)
	if _, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err != nil || stale {
		t.Fatalf("the follow's head did not land once the source resumed: stale %v, %v", stale, err)
	}
	close(release)
	got := testwait.Receive(t, "the first reading", first)
	if got.err != nil || got.answer == 0 {
		t.Fatalf("a reading that started before the follow's record landed released it: %d bytes counted, %v", got.answer, got.err)
	}
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("a reading that started after the follow's record landed leaves %d bytes counted", unreflected)
	}
}

func admissionRead(t *testing.T, s *catchup.Service) uint64 {
	t.Helper()
	unreflected, err := catchup.AdmissionReadForTest(testnats.Context(t), s)
	if err != nil {
		t.Fatal(err)
	}
	return unreflected
}

// Ordinary writes leave the count by the replica's own readings, whether or not a caller still
// waits for their landing (the sixth soft-limit run). With the source held past landing_wait, the
// part requests of three registrations in parts, each under a fresh change id on a new context,
// write creation records, and the manifests of those registrations answer unavailable. B_w is set to
// those three records, so a fourth new context's first part request is refused. No later write
// touches those keys. Once the source stores the three heads, within a few readings the replica's
// unreflected bytes are zero, and the fourth context's part request, an ordinary write that needs
// that room, writes its creation record.
func TestWritesWhoseLandingWaitEndedLeaveTheCountByTheReplicasReadings(t *testing.T) {
	r := newRig(t, rigConfig{})
	env := []string{catchup.LandingWaitSetting + "=180ms"}
	noSkew := catchup.Hooks{ClockSkew: new(time.Duration)}
	a := r.start("a", 0, replicaConfig{hooks: noSkew, env: env})
	pauseHeadSource(t, r, 1)
	stagedHeld(t, r, r.contextOf(1, rigSession, 0))
	charge := admissionRead(t, a.service)
	resumeHeadSource(t, r, 1)
	a.proxy.Cut()

	b := r.start("b", 0, replicaConfig{hooks: noSkew, env: append(env, catchup.WriterBytesSetting+"="+strconv.FormatUint(3*charge, 10))})
	pauseHeadSource(t, r, 1)
	held := make([]*contextClient, 3)
	creations := make([]uint64, 3)
	for i := range held {
		held[i] = r.contextOf(1, rigSession, i+1)
		creations[i] = stagedHeld(t, r, held[i])
	}
	fourth := r.contextOf(1, rigSession, 4)
	text, err := listenerwire.EncodeCatchupTopicText(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	item := native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text}
	if refusal := partRefusal(t, fourth, newChangeID(), item); refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		t.Fatalf("a part request past B_w answered %+v, want unavailable with its retry", refusal)
	}
	if h := r.writer.Head(fourth.sid, fourth.ctx); h.Revision != 0 {
		t.Fatalf("a part request refused at B_w wrote its head: %+v", h)
	}
	resumeHeadSource(t, r, 1)
	for i, c := range held {
		r.writer.Landed(c.sid, c.ctx, creations[i])
	}
	for reading := 1; admissionRead(t, b.service) != 0; reading++ {
		if reading == 3 {
			t.Fatalf("%d readings after the source stored the three heads leave their bytes counted", reading)
		}
	}
	sendContextPart(fourth, listenerwire.CatchupVerbRegister, newChangeID(), item)
	if h := r.writer.Head(fourth.sid, fourth.ctx); h.Creation == nil {
		t.Fatalf("the part request admitted after the readings left the head %+v, want its creation record", h)
	}
}

// stagedHeld sends c, a new context, its registration in parts under a fresh change id while the
// source is held: its part requests, the first of which writes the creation record, then its
// manifest, which answers unavailable once its landing wait has passed landing_wait. It returns the
// creation record's revision.
func stagedHeld(t *testing.T, r *rig, c *contextClient) uint64 {
	t.Helper()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	change := newChangeID()
	stageRegistration(c, change, parts)
	created := r.writer.Head(c.sid, c.ctx)
	if created.Creation == nil {
		t.Fatalf("the part requests of %s left the head %+v, want its creation record", c.ctx, created)
	}
	reply := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic, betaTopic))
	if reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalUnavailable {
		t.Fatalf("the manifest of %s while the source is held answered %+v, want unavailable", c.ctx, reply)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != created.Revision {
		t.Fatalf("the manifest of %s moved its head from %d to %d", c.ctx, created.Revision, h.Revision)
	}
	return created.Revision
}

// partRefusal sends c one part request of a registration under change, carrying items, and fails t
// unless it is refused; it returns the refusal.
func partRefusal(t *testing.T, c *contextClient, change string, items ...native.ContextPartItem) native.ContextRefusal {
	t.Helper()
	body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbRegister), body)
	if err != nil {
		t.Fatal(err)
	}
	refusal, err := native.DecodeContextRefusal(msg.Data)
	if err != nil {
		t.Fatalf("the part request of %s answered %q, want a refusal: %v", c.ctx, msg.Data, err)
	}
	return refusal
}

// followHeldBack sends a follow of betaTopic in c while proxy holds back every publish on c's head
// key, and returns that hold once the first publish is held back and the follow has answered: each
// of its head writes timed out unanswered.
func followHeldBack(t *testing.T, proxy *testnats.Proxy, c *contextClient) *testnats.Withheld {
	t.Helper()
	held := proxy.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), "")
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
	follow := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, request))
	testwait.Receive(t, "the follow's head write to be held back", held.Held())
	if got := testwait.Receive(t, "the follow's answer", follow); got.err != nil || got.answer.Result != nil {
		t.Fatalf("a follow whose head writes were held back answered %+v, %v; want no commit", got.answer, got.err)
	}
	return held
}

// An ordinary write whose answer never came is decided by its read-back: a follow's head writes,
// held back until the follow has answered, then reach the bucket. A reading finds the stored write
// and keeps it counted while the source is held, and the first reading after the source stores it
// leaves no byte counted.
func TestAnUnansweredWriteTheBucketStoredLeavesTheCountOnceTheSourceStoresIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=180ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	before := r.writer.Head(c.sid, c.ctx).Revision
	pauseHeadSource(t, r, 1)
	followHeldBack(t, a.pinned, c).Release()
	revision := testwait.Until(t, "the held-back head write to be stored", func() (uint64, bool) {
		revision := r.writer.Head(c.sid, c.ctx).Revision
		return revision, revision > before
	})
	if unreflected := admissionRead(t, a.service); unreflected == 0 {
		t.Fatal("a reading while the source holds back the stored write counts no byte of it")
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, revision)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("the first reading after the source stored the write leaves %d bytes counted", unreflected)
	}
}

// noMessage is the "no message" a test answers a read with in the place of the stream's leader:
// nats-server v2.15.4 answers it for a load error and from a leader that lost its quorum too.
var noMessage = fmt.Errorf("%w: answered by the test as a leader that lost its quorum", bus.ErrNoMessage)

// A read-back that finds nothing keeps the write counted, since "no message" proves no absence: a
// follow's head writes, held back until the follow has answered, reach the bucket while the source is
// paused, and every read of the head key's records answers "no message". The readings keep the
// stored write counted; once the reads answer again a reading finds it and keeps it counted for the
// source, and the first reading after the source stores it leaves no byte counted.
func TestAReadBackThatFindsNothingKeepsTheWriteCounted(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=180ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	before := r.writer.Head(c.sid, c.ctx).Revision
	pauseHeadSource(t, r, 1)
	followHeldBack(t, a.pinned, c).Release()
	revision := testwait.Until(t, "the held-back head write to be stored", func() (uint64, bool) {
		revision := r.writer.Head(c.sid, c.ctx).Revision
		return revision, revision > before
	})
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	var misses atomic.Int64
	restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == key {
			misses.Add(1)
			return bus.SubjectMessage{}, noMessage
		}
		return leader()
	})
	t.Cleanup(restore)
	for i := range 2 {
		if unreflected := admissionRead(t, a.service); unreflected == 0 {
			t.Fatalf("reading %d, whose read-back of the stored head write answered no message, counts no byte of it", i+1)
		}
	}
	if misses.Load() == 0 {
		t.Fatalf("no read of %s was answered no message", key)
	}
	restore()
	if unreflected := admissionRead(t, a.service); unreflected == 0 {
		t.Fatal("a reading that finds the stored write while the source holds it back counts no byte of it")
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, revision)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("the first reading after the source stored the write leaves %d bytes counted", unreflected)
	}
}

// A read-back of a different record keeps the write counted: the bucket keeps one version of each
// key, so a later record of the key may have replaced the write's own. A follow's head writes are
// held back for good while the source is paused, and another write of the head key lands after the
// revision they were conditional on. A reading keeps them counted, since their record, if the bucket
// stored one, lies at or below that later record; the first reading after the source stores the
// later record leaves no byte counted.
func TestAReadBackOfADifferentRecordKeepsTheWriteCounted(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=180ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	h := r.writer.Head(c.sid, c.ctx)
	pauseHeadSource(t, r, 1)
	followHeldBack(t, a.pinned, c)
	counted := admissionRead(t, a.service)
	if counted == 0 {
		t.Fatal("a reading after the follow answered counts no byte of its unanswered writes")
	}
	other := r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision)
	if unreflected := admissionRead(t, a.service); unreflected < counted {
		t.Fatalf("a reading whose read-back found another record of the head key at %d left %d of %d bytes counted", other, unreflected, counted)
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, other)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("the first reading after the source stored the record at %d leaves %d bytes counted", other, unreflected)
	}
}

// A refusal of a conditional write keeps it counted, since a server that lost its leadership can
// refuse a write another server stores: a follow's head write is refused because a write of the head
// key, which the test lands, came first. At the follow's next write the refused one still counts,
// and the first reading after the follow's commit has landed leaves no byte counted.
func TestARefusalOfAConditionalWriteKeepsItCounted(t *testing.T) {
	r := newRig(t, rigConfig{})
	held := &heldWrite{}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: held.hook, ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=180ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("a reading after the registration landed leaves %d bytes counted", unreflected)
	}
	h := r.writer.Head(c.sid, c.ctx)
	first, proceedFirst := held.arm(c.contextSubject())
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
	follow := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, request))
	testwait.Receive(t, "the follow's commit to reach its write", first)
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, *h.Value, h.Revision))
	second, proceedSecond := held.arm(c.contextSubject())
	close(proceedFirst)
	testwait.Receive(t, "the follow's commit to write again after the refusal", second)
	unreflected, awaiting, err := catchup.CountedForTest(a.service)
	close(proceedSecond)
	if err != nil {
		t.Fatal(err)
	}
	if unreflected == 0 || awaiting != 1 {
		t.Fatalf("after the refusal of the follow's head write, %d bytes in %d writes stay counted; want the refused write's", unreflected, awaiting)
	}
	if got := testwait.Receive(t, "the follow's answer", follow); got.err != nil || got.answer.Result == nil {
		t.Fatalf("the follow after the refusal answered %+v, %v; want its commit", got.answer, got.err)
	}
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("the first reading after the follow's commit landed leaves %d bytes counted", unreflected)
	}
}

// lostSyncs holds back the acknowledgements of the next two puts of h.sync on a replica's pinned
// connection, armed at the first landing read of a head subject for a revision above a given one: a
// commit's own landing wait, after which the bucket stores nothing before its syncs. It runs on the
// replica's goroutine, so it only tells the test.
type lostSyncs struct {
	armed   atomic.Pointer[syncArm]
	reached chan lostAt
}

type syncArm struct {
	subject string
	above   uint64
	pinned  *testnats.Proxy
	service *catchup.Service
}

// lostAt is what lostSyncs found at the commit's landing read: the commit's revision, the held
// acknowledgements, and the replica's counted bytes and writes then.
type lostAt struct {
	commit      uint64
	acks        []*testnats.Withheld
	unreflected uint64
	awaiting    int
	err         error
}

func (g *lostSyncs) reading(_ context.Context, subject string, revision uint64) {
	arm := g.armed.Load()
	if arm == nil || arm.subject != subject || revision <= arm.above || !g.armed.CompareAndSwap(arm, nil) {
		return
	}
	at := lostAt{commit: revision}
	for seq := revision + 1; seq <= revision+2; seq++ {
		at.acks = append(at.acks, arm.pinned.WithholdPublishAck(catchuptest.ContextRecordsStream, seq))
	}
	at.unreflected, at.awaiting, at.err = catchup.CountedForTest(arm.service)
	g.reached <- at
}

// Two lost puts of h.sync leave the count at the first reading that covers a later put of the key,
// acknowledged on the same pinned connection, whose record has landed, and not before: a client keeps
// no reconnect buffer and the pinned connection never reconnects, so a lost put's record, if any,
// lies below the later put's. A follow commits while its source is paused, and its landing wait puts
// h.sync three times: the acknowledgements of the first two are held back, and the third is
// acknowledged. A reading while the source holds the third put's record back keeps both lost puts
// counted; the first reading after that record lands leaves no byte counted.
func TestTwoLostSyncPutsLeaveTheCountAtTheReadingThatCoversALaterLandedPut(t *testing.T) {
	r := newRig(t, rigConfig{})
	syncs := &lostSyncs{reached: make(chan lostAt, 1)}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{LandingReading: syncs.reading, ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=8s"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("a reading after the registration landed leaves %d bytes counted", unreflected)
	}
	before := r.writer.Head(c.sid, c.ctx).Revision
	pauseHeadSource(t, r, 1)
	syncs.armed.Store(&syncArm{subject: c.contextSubject(), above: before, pinned: a.pinned, service: a.service})
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
	follow := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, request))
	at := testwait.Receive(t, "the follow's commit to wait for its landing", syncs.reached)
	for _, ack := range at.acks {
		t.Cleanup(ack.Release)
	}
	if at.err != nil {
		t.Fatal(at.err)
	}
	landingUnavailable(t, "the follow whose source is paused", testwait.Receive(t, "the follow's answer", follow))
	for i, ack := range at.acks {
		select {
		case <-ack.Held():
		default:
			t.Fatalf("the acknowledgement of the sync put at %d was not held back", at.commit+1+uint64(i))
		}
	}
	last, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	if err != nil {
		t.Fatal(err)
	}
	acknowledged := last.Sequence
	if acknowledged != at.commit+3 {
		t.Fatalf("h.sync holds revision %d, want the third put's at %d", acknowledged, at.commit+3)
	}
	unreflected, awaiting, err := catchup.CountedForTest(a.service)
	if err != nil {
		t.Fatal(err)
	}
	if awaiting != at.awaiting+3 {
		t.Fatalf("%d writes stay counted after the landing wait's three puts, want the %d before them and all three", awaiting, at.awaiting)
	}
	if held := admissionRead(t, a.service); held != unreflected {
		t.Fatalf("a reading while the source holds back the third put's record leaves %d of %d bytes counted", held, unreflected)
	}
	resumeHeadSource(t, r, 1)
	testwait.Until(t, "the source to store the third put's record", func() (uint64, bool) {
		sourced := sourcedSync(t, r)
		return sourced, sourced >= acknowledged
	})
	if left := admissionRead(t, a.service); left != 0 {
		t.Fatalf("the first reading after the third put's record landed leaves %d bytes counted, want both lost puts released with it", left)
	}
}

// A write whose connection had ended before its send stored nothing, and leaves the count at once
// (bus.ErrConnectionEnded): a follow's head write is held after its admission until the replica's
// pinned connection is cut and its client has seen the end.
func TestAWriteWhoseConnectionEndedBeforeItsSendLeavesTheCountAtOnce(t *testing.T) {
	r := newRig(t, rigConfig{})
	hold := newBucketHold()
	t.Cleanup(hold.end)
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: hold.writing, ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=180ms"}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	if unreflected := admissionRead(t, a.service); unreflected != 0 {
		t.Fatalf("a reading after the registration landed leaves %d bytes counted", unreflected)
	}
	pinned := catchup.PinnedClientForTest(a.service)
	hold.arm(catchuptest.HeadKey(t, c.sid, c.ctx))
	request := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: newChangeID(), Topics: []string{betaTopic}}
	follow := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, request))
	testwait.Receive(t, "the follow's head write to be admitted and held", hold.reached)
	if unreflected, _, err := catchup.CountedForTest(a.service); err != nil || unreflected == 0 {
		t.Fatalf("the admitted head write counts %d bytes, %v; want its charge", unreflected, err)
	}
	a.pinned.Cut()
	testwait.Until(t, "the pinned client to see its connection end", func() (struct{}, bool) {
		return struct{}{}, !pinned.Connected()
	})
	hold.end()
	if got := testwait.Receive(t, "the follow's answer", follow); got.err != nil || got.answer.Result != nil {
		t.Fatalf("the follow whose head write found its connection ended answered %+v, %v; want no commit", got.answer, got.err)
	}
	if unreflected, awaiting, err := catchup.CountedForTest(a.service); err != nil || unreflected != 0 || awaiting != 0 {
		t.Fatalf("after the write that sent nothing, %d bytes in %d writes stay counted, %v; want none", unreflected, awaiting, err)
	}
}

func landingUnavailable(t *testing.T, what string, result asked[changeReply]) {
	t.Helper()
	if result.err != nil {
		t.Fatalf("%s: %v", what, result.err)
	}
	refused := result.answer.Refusal
	if result.answer.Result != nil || refused == nil || refused.Refused != native.ContextRefusalUnavailable || refused.RetryAfterMs != 1000 {
		t.Fatalf("%s = %+v, want unavailable with a 1000 ms retry", what, result.answer)
	}
}

func TestLandingWaitKeepsBothChangesUntilTheSourceResumes(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, unlandedReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	pauseHeadSource(t, r, 1)
	waits := landingWaitsOf(t, a, "step2")
	seconds := landingSample(t, a.service, landingSecondsSeries+"_sum")
	observations := counter(t, a.service, landingSecondsSeries+"_count")
	first, second := newChangeID(), newChangeID()
	follow := listenerwire.CatchupFollowRequest{RequestID: newRequestID(), Change: first, Topics: []string{"notifications.github.acme.landing.issue.1"}}
	firstAnswer := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, encode(t, follow))
	committed := testwait.Until(t, "the follow's head write while its source is paused", func() (catchuptest.StoredHead, bool) {
		h := r.writer.Head(c.sid, c.ctx)
		return h, h.Value != nil && h.Value.Change.ID == first
	})
	unfollow := listenerwire.CatchupUnfollowRequest{RequestID: newRequestID(), Change: second, Topics: follow.Topics}
	secondAnswer := askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbUnfollow, encode(t, unfollow))
	landingUnavailable(t, "the committed follow awaiting its source", testwait.Receive(t, "the follow's unavailable answer", firstAnswer))
	landingUnavailable(t, "the unwritten second change", testwait.Receive(t, "the second change's unavailable answer", secondAnswer))
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != committed.Revision || h.Value.Change.ID != first {
		t.Fatalf("the second change overwrote an unlanded head: %+v, want revision %d", h, committed.Revision)
	}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && (record.Value.Change.ID == first || record.Value.Change.ID == second) {
			t.Fatalf("a paused source landed a pending change: %+v", record)
		}
	}
	if got := landingWaitsOf(t, a, "step2") - waits; got < 2 {
		t.Fatalf("landing waits increased by %d, want both blocked waits counted", got)
	}
	if got := counter(t, a.service, landingSecondsSeries+"_count") - observations; got < 2 {
		t.Fatalf("landing duration observations increased by %d, want both waits", got)
	}
	if got := landingSample(t, a.service, landingSecondsSeries+"_sum") - seconds; got < 2*unlandedLandingWait.Seconds() {
		t.Fatalf("landing duration increased by %g seconds, want at least %g", got, 2*unlandedLandingWait.Seconds())
	}
	if got, n := landingSample(t, a.service, landingSecondsSeries+"_sum")-seconds, counter(t, a.service, landingSecondsSeries+"_count")-observations; got > float64(n)*(unlandedLandingWait+time.Second).Seconds() {
		t.Fatalf("landing duration increased by %g seconds over %d waits, want each wait to end once landing_wait %s has passed", got, n, unlandedLandingWait)
	}
	resumeHeadSource(t, r, 1)
	cut := r.writer.Landed(c.sid, c.ctx, committed.Revision)
	result, refusal := c.followAs(first, follow.Topics...)
	if got := stored(t, "the first change's retry", result, refusal); got != cut {
		t.Fatalf("the first retry answered %d, want its original sourced position %d", got, cut)
	}
	result, refusal = c.unfollowAs(second, follow.Topics...)
	secondCut := stored(t, "the second change's retry", result, refusal)
	if secondCut <= cut {
		t.Fatalf("second cut %d is not after first cut %d", secondCut, cut)
	}
	counts := map[string]int{}
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil {
			counts[record.Value.Change.ID]++
		}
	}
	if counts[first] != 1 || counts[second] != 1 || len(r.writer.Head(c.sid, c.ctx).Value.Follows) != 0 {
		t.Fatalf("resumed changes = %v, want each once and the unfollow in force", counts)
	}
}

// The landing series as an operator queries them. A test reads them by these names, never through
// the package's constants, so a renamed series fails it.
const (
	landingWaitsSeries   = "envoy_context_landing_waits"
	landingSecondsSeries = "envoy_context_landing_seconds"
)

// landingWaitsOf is replica a's count of landing waits under path.
func landingWaitsOf(t *testing.T, a *replica, path string) int64 {
	t.Helper()
	return counter(t, a.service, landingWaitsSeries+`{path="`+path+`"}`)
}

// Each landing wait counts under the path that waits: with the head source paused and landing_wait
// 250 ms, a follow counts under step2, a tail check over a head value a test identity wrote under
// tail_check, a catchup-retirements request under retirement, and a collection pass that waits for
// its record under collector. Each row raises its own label alone. The retirement row reads the
// counts once its commit's landing wait has had landing_wait and a margin to end.
func TestEachLandingWaitCountsUnderThePathThatWaits(t *testing.T) {
	const landingWait = 250 * time.Millisecond
	paths := []string{"step2", "tail_check", "retirement", "collector"}
	for _, row := range []struct {
		path    string
		prepare func(t *testing.T, r *rig, c *contextClient, clock *collectionClock)
		run     func(t *testing.T, r *rig, a *replica, c *contextClient)
	}{
		{path: "step2", run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			result, refusal := c.followAs(newChangeID(), betaTopic)
			contextRefusedAs(t, "the follow while the source is paused", native.ContextRefusalUnavailable, result, refusal)
		}},
		{path: "tail_check", run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			h := r.writer.Head(c.sid, c.ctx)
			v := h.Value
			v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
			r.writer.WriteHead(c.sid, c.ctx, *v, h.Revision)
			tailUnavailable(t, "the tail check over the head value the paused source holds back", c.tailCheck())
		}},
		{path: "retirement", run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			request := listenerwire.CatchupOwnerRetirementRequest{SessionID: c.sid, ContextID: c.ctx, Term: 1, Revision: r.writer.Head(c.sid, c.ctx).Revision}
			r.writer.OwnerRetirementRequest(0, encode(t, request))
			testwait.Until(t, "the owner's retirement to commit", func() (uint64, bool) {
				h := r.writer.Head(c.sid, c.ctx)
				return h.Revision, h.Value != nil && h.Value.Change.ID == catchup.OwnerRetirementChange(request)
			})
			testwait.Span(t, landingWait+2*time.Second, "the retirement's landing wait counts itself once landing_wait passes with the source paused; "+
				"a wait counted under another label, or under none, raises no count the test could wait for")
		}},
		{path: "collector", prepare: func(t *testing.T, r *rig, c *contextClient, clock *collectionClock) {
			c.retired()
			clock.advance(73 * time.Hour)
		}, run: func(t *testing.T, r *rig, a *replica, c *contextClient) {
			// A pass whose wait for its record passes landing_wait ends with that wait's error; the
			// row reads the wait's count.
			_ = catchup.NewCollectorForTest(a.service, catchup.CollectionAgesForTest{}).Pass(testnats.Context(t))
		}},
	} {
		t.Run(row.path, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=" + landingWait.String()}})
			c := r.contextOf(1, rigSession, 0)
			c.registered(alphaTopic)
			if row.prepare != nil {
				row.prepare(t, r, c, clock)
			}
			pauseHeadSource(t, r, 1)
			before := map[string]int64{}
			for _, path := range paths {
				before[path] = landingWaitsOf(t, a, path)
			}
			row.run(t, r, a, c)
			for _, path := range paths {
				got := landingWaitsOf(t, a, path) - before[path]
				if path == row.path && got < 1 || path != row.path && got != 0 {
					t.Errorf("the %s row counted %d landing waits under %s, want its waits under %s alone", row.path, got, path, row.path)
				}
			}
		})
	}
}

func unconfirmedRegistration(t *testing.T, r *rig, c *contextClient) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	request := c.registerRequest()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	creation := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(c.sid, c.ctx, creation)
	for i, part := range parts {
		key, err := native.ContextAuthorityKey(c.sid, c.ctx, uint64(i))
		if err != nil {
			t.Fatal(err)
		}
		r.writer.WriteKey(key, part, 0)
	}
	identity := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
	value := listenerwire.CatchupContextHead{
		Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
		Registration: listenerwire.CatchupHeadRegistration{ID: request.Change, Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}}},
		Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: request.Change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}}, Parts: uint64(len(parts)),
	}
	revision := r.writer.WriteHead(c.sid, c.ctx, value, creation)
	return request, revision, r.writer.Landed(c.sid, c.ctx, revision)
}

// committedBeforeReplicaLoss commits a new context's acknowledged registration on a replica that
// is lost before its confirmation reaches NATS, so the library gets no answer: the registration's
// commit stays unconfirmed. It returns the acknowledged registration, which the library retries
// under its change id, the commit's revision and the position its record landed at.
func committedBeforeReplicaLoss(t *testing.T, r *rig, c *contextClient) (listenerwire.CatchupRegisterRequest, uint64, uint64) {
	t.Helper()
	a := r.start("lost-replica", 0, recoveryReplicaConfig())
	held := a.pinned.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), `"stream":"`+r.writer.RegistrationStream()+`"`)
	defer held.Release()
	first := c.registerRequest()
	request := acknowledging(first, challenged(t, "the registration of a new context", c.registerWith(first)).Challenge)
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	body, subject := encode(t, request), c.subject(listenerwire.CatchupVerbRegister)
	done := make(chan error, 1)
	go func() {
		_, err := c.conn.RequestWithContext(ctx, subject, body)
		done <- err
	}()
	testwait.Receive(t, "the first replica's confirmation before its publish reaches NATS", held.Held())
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Registration.ContextRetirementPair != nil || h.Value.Change.ID != request.Change {
		t.Fatalf("the first replica did not leave its committed, unconfirmed registration: %+v", h)
	}
	cut := r.writer.Landed(c.sid, c.ctx, h.Revision)
	a.proxy.Cut()
	a.pinned.Cut()
	cancel()
	testwait.Receive(t, "the library to lose the first replica's answer", done)
	return request, h.Revision, cut
}

// expireUnconfirmed lets the record of an unconfirmed registration at cut expire from
// ENVOY_NOTIFICATIONS, then stores two notifications, so the stream's first retained sequence, which
// it returns, lies below its tail.
func expireUnconfirmed(t *testing.T, r *rig, cut uint64) uint64 {
	t.Helper()
	config := r.streamInfo(bus.Stream).Config
	// The server refuses an age below the stream's duplicates window, so the window shrinks with it.
	duplicates := config.Duplicates
	config.MaxAge, config.Duplicates = 150*time.Millisecond, 100*time.Millisecond
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the unconfirmed registration's sourced record to expire", func() (error, bool) {
		_, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, cut)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	config.MaxAge, config.Duplicates = 0, duplicates
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	first := r.writer.Notification("notifications.github.acme.landing.issue.2", []byte("keeps the first retained sequence distinct from the tail"))
	r.writer.Notification("notifications.github.acme.landing.issue.3", []byte("tail"))
	return first
}

// An expired unconfirmed registration uses the proved first sequence (case 12, first run): a
// registration commits, its replica is lost before its confirmation, and its record expires. The
// library's retry, on another replica, classifies the registration by the expiry fallback: its step
// 2 proves the landing by a sync, confirms the registration at the stream's first sequence and
// identity then, writes no witness, and answers that pair with seq equal to registration_seq. A
// retry of the confirmed registration answers the same and writes nothing.
func TestAnExpiredUnconfirmedRegistrationUsesTheProvedFirstSequence(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	request, _, cut := committedBeforeReplicaLoss(t, r, c)
	first := expireUnconfirmed(t, r, cut)
	a := r.start("retry", 2, recoveryReplicaConfig())
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result := admitted(t, "the expired registration's retry", c.registerWith(retryOf(request)))
	if result.Commit.RegistrationSeq != first || result.Commit.Seq != first || result.Commit.RegistrationStream != r.writer.RegistrationStream() {
		t.Fatalf("expired confirmation = %+v, want first retained sequence %d and the captured stream identity", result.Commit, first)
	}
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value.Registration.ContextRetirementPair == nil || h.Value.Registration.Seq != first || h.Value.Registration.Stream != result.Commit.RegistrationStream {
		t.Fatalf("confirmation did not persist its descriptor pair: %+v", h)
	}
	if h.Value.Registration.Witness != nil {
		t.Errorf("the expiry fallback's confirmation wrote the witness %+v, want none", h.Value.Registration.Witness)
	}
	sync, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	if err != nil || sync.Sequence <= before {
		t.Fatalf("quiet registration's expiration was not proved by a new sync: %+v, %v", sync, err)
	}
	landed, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || landed == 0 {
		t.Fatalf("the confirmation itself did not land: %d, %v", landed, err)
	}
	before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	again := admitted(t, "the confirmed retry", c.registerWith(retryOf(request)))
	if !sameCommit(result.Commit, again.Commit) || r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq != before {
		t.Fatalf("confirmed retry changed its descriptor or wrote again: first %+v, retry %+v", result.Commit, again.Commit)
	}
}

// The confirmation that commits decides for every reader of an expired unconfirmed registration
// (case 12, second and third runs), over step 2's expiry fallback confirmation, which writes no
// witness. In the second run catch-up's fallback confirmation is held at its pinned proxy while the
// partition owner's test-written confirmation, with the record's own position, lands first: the
// held confirmation is refused, the retry reads the head again and answers the owner's pair. In the
// third run one retry's fallback confirmation, of the stream's first sequence, is held, and then so
// is that of a tail check of the context on either replica, while a test identity deletes that first
// message, so a second retry reads the next first sequence and its confirmation commits: the held
// ones are refused, and both retries and the tail check answer the committed pair.
func TestAnOwnerConfirmationWinsAConcurrentCatchupConfirmation(t *testing.T) {
	t.Run("the partition owner's confirmation", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		c := r.contextOf(1, rigSession, 0)
		request, revision, cut := committedBeforeReplicaLoss(t, r, c)
		first := expireUnconfirmed(t, r, cut)
		a := r.start("a", 0, recoveryReplicaConfig())
		held := a.pinned.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), fmt.Sprintf(`"seq":%d,"stream":`, first))
		defer held.Release()
		answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, retryOf(request)))
		testwait.Receive(t, "catch-up's fallback confirmation to reach its conditional write", held.Held())
		value := *r.writer.Head(c.sid, c.ctx).Value
		r.writer.Confirm(c.sid, c.ctx, value, revision, cut)
		owner := r.writer.Head(c.sid, c.ctx)
		held.Release()
		got := testwait.Receive(t, "the losing confirmer to read the owner's descriptor", answer)
		if got.err != nil || got.answer.Result == nil {
			t.Fatalf("the losing confirmation did not read the head again: %+v, %v", got.answer, got.err)
		}
		answersPair(t, "the retry whose confirmation lost", *got.answer.Result, request.Change, native.ContextRetirementPair{Seq: cut, Stream: r.writer.RegistrationStream()})
		if h := r.writer.Head(c.sid, c.ctx); h.Revision != owner.Revision || h.Value.Registration.Witness != nil {
			t.Errorf("the owner's confirmation did not stand: the head is %+v, want the owner's at %d with no witness", h, owner.Revision)
		}
	})
	t.Run("two catch-up replicas", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		c := r.contextOf(1, rigSession, 0)
		request, _, cut := committedBeforeReplicaLoss(t, r, c)
		first := expireUnconfirmed(t, r, cut)
		key := catchuptest.HeadKey(t, c.sid, c.ctx)
		firstConfirmation := fmt.Sprintf(`"seq":%d,"stream":`, first)
		// Each write of the head key passes the hook just before its publish, which the replica's
		// Withhold then holds where it confirms the first sequence.
		writing := make(chan struct{}, 8)
		config := recoveryReplicaConfig()
		config.hooks.BucketWriting = func(_ context.Context, subject string) {
			if subject == key {
				select {
				case writing <- struct{}{}:
				default:
				}
			}
		}
		a := r.start("a", 0, config)
		held := a.pinned.Withhold(key, firstConfirmation)
		defer held.Release()
		answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, retryOf(request)))
		testwait.Receive(t, "the first retry's fallback confirmation to reach its conditional write", held.Held())
		testwait.Receive(t, "the first retry's fallback confirmation to have passed its write's hook", writing)
		b := r.start("b", 1, config)
		heldB := b.pinned.Withhold(key, firstConfirmation)
		defer heldB.Release()
		tail := askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()}))
		testwait.Receive(t, "the tail check's fallback confirmation of the first sequence to reach its write", writing)
		stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.DeleteMsg(testnats.Context(t), first); err != nil {
			t.Fatal(err)
		}
		next := r.streamInfo(bus.Stream).State.FirstSeq
		pair := native.ContextRetirementPair{Seq: next, Stream: r.writer.RegistrationStream()}
		answersPair(t, "the second retry", admitted(t, "the second retry", c.registerWith(retryOf(request))), request.Change, pair)
		committed := r.writer.Head(c.sid, c.ctx)
		held.Release()
		heldB.Release()
		got := testwait.Receive(t, "the first retry's answer", answer)
		if got.err != nil || got.answer.Result == nil {
			t.Fatalf("the first retry, whose confirmation lost, answered %+v, %v", got.answer, got.err)
		}
		answersPair(t, "the first retry", *got.answer.Result, request.Change, pair)
		checked := testwait.Receive(t, "the tail check's answer", tail)
		if result := checked.answer.Result; checked.err != nil || result == nil || result.Registration.Change != request.Change ||
			result.Registration.Seq != pair.Seq || result.Registration.Stream != pair.Stream {
			raw, _ := json.Marshal(checked.answer)
			t.Errorf("the tail check whose confirmation of the first sequence %d lost answered %s (%v), want the committed pair %+v of %s", first, raw, checked.err, pair, request.Change)
		}
		if h := r.writer.Head(c.sid, c.ctx); h.Revision != committed.Revision || h.Value.Registration.ContextRetirementPair == nil || h.Value.Registration.Seq != next || h.Value.Registration.Witness != nil {
			t.Errorf("the head is %+v, want the confirmation at %d of the first sequence %d with no witness", h, committed.Revision, next)
		}
	})
}

// A landing wait passes over a message no source stored, and the server refuses a forged source
// header (case 13): while the paused source holds a head's write back, a test identity's publishes on
// the head and sync subjects with a forged Nats-Stream-Source are refused, the same bodies stored
// with no header leave the landing wait to pass landing_wait, and once the source resumes the
// genuine record lands the head.
func TestLandingIgnoresUnheaderedMessagesAndTheServerRefusesForgedSources(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, unlandedReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	_, revision, _ := unconfirmedRegistration(t, r, c)
	head := r.writer.Head(c.sid, c.ctx)
	legitimate := r.writer.Records(c.sid, c.ctx)
	header := natsgo.Header(legitimate[len(legitimate)-1].Header).Get("Nats-Stream-Source")
	pauseHeadSource(t, r, 1)
	value := *head.Value
	value.Lost = listenerwire.CatchupContextLossMark("kept")
	pending := r.writer.WriteHead(c.sid, c.ctx, value, revision)
	// Neither unheadered message holds a head value: a reader that took the one on the head subject for
	// a record would fail on its body, where one that passes it over waits out landing_wait.
	body := encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()})
	for _, subject := range []string{c.contextSubject(), native.ContextSyncSubject} {
		if _, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: natsgo.Header{"Nats-Stream-Source": {header}}, Data: body}); err == nil {
			t.Fatalf("the server accepted a forged source header on %s", subject)
		}
		r.writer.Notification(subject, body)
	}
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if !catchup.CollectionLandingWaitForTest(err) || stale || seq != 0 {
		t.Fatalf("the landing wait over unheadered messages ended at seq %d stale %v error %v, want it to pass landing_wait with the head unlanded", seq, stale, err)
	}
	if r.writer.Head(c.sid, c.ctx).Revision != pending {
		t.Fatal("a landing decision rewrote the pending head")
	}
	resumeHeadSource(t, r, 1)
	want := r.writer.Landed(c.sid, c.ctx, pending)
	seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || stale || seq != want {
		t.Fatalf("the genuine source did not prove landing: seq %d stale %v error %v, want %d", seq, stale, err, want)
	}
}

// A message on a context's head subject without the source header is no record of the change it
// names (case 13): a test identity stores there, unheadered, a head value whose newest change is a
// follow F, and the follow sent as F then commits a record of its own, which the source stored.
func TestAnUnheaderedMessageThatNamesAChangeIsNoRecordOfIt(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	digest, err := native.TopicDigest(betaTopic)
	if err != nil {
		t.Fatal(err)
	}
	follow := newChangeID()
	forged := *r.writer.Head(c.sid, c.ctx).Value
	forged.StatusBefore, forged.Follows = listenerwire.CatchupStatusRegistered, slices.Sorted(slices.Values(append(slices.Clone(forged.Follows), digest)))
	forged.Change = listenerwire.CatchupHeadChange{ID: follow, Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}}}}
	unheadered := r.writer.Notification(c.contextSubject(), encode(t, forged))
	result, refusal := c.followAs(follow, betaTopic)
	if seq := stored(t, "the follow the unheadered message names", result, refusal); seq == unheadered {
		t.Errorf("the follow the unheadered message names answered that message's sequence %d, want a record of its own", seq)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != follow || !slices.Contains(h.Value.Follows, digest) {
		t.Errorf("the follow the unheadered message names left the head %+v, want its own commit following %s", h, betaTopic)
	}
}

func TestLandingDoesNotTakeDeleteOrPurgeMarkersForRecords(t *testing.T) {
	for _, operation := range []string{"DEL", "PURGE"} {
		t.Run(operation, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, recoveryReplicaConfig())
			cid := contextIDOf(t, rigSession, 0)
			revision := r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0)
			creation := r.writer.Landed(rigSession, cid, revision)
			header := map[string][]string{"KV-Operation": {operation}, "Nats-TTL": {"72h"}}
			if operation == "PURGE" {
				header["Nats-Rollup"] = []string{"sub"}
			}
			marker, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: catchuptest.HeadKey(t, rigSession, cid), Header: header}, "", revision)
			if err != nil {
				t.Fatal(err)
			}
			r.writer.Landed(rigSession, cid, marker)
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, cid)
			if err != nil || stale || seq != 0 {
				t.Fatalf("%s marker became a head record: seq %d stale %v error %v", operation, seq, stale, err)
			}
			if _, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, creation); err != nil {
				t.Fatalf("%s marker removed an earlier notification: %v", operation, err)
			}
			other := contextIDOf(t, rigSession, 1)
			next := r.writer.WriteHead(rigSession, other, listenerwire.CatchupContextCreation{Create: true}, 0)
			want := r.writer.Landed(rigSession, other, next)
			seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, other)
			if err != nil || stale || seq != want {
				t.Fatalf("a later context could not land behind %s: %d, %v, %v", operation, seq, stale, err)
			}
		})
	}
}

// A restore of ENVOY_NOTIFICATIONS alone starts the next epoch and writes no bucket recovery
// record: only ENVOY_NOTIFICATIONS's source names the new epoch's consumer, and a head written
// after the restore lands through it.
func TestAHeadLandsThroughTheEpochANotificationsRestoreStarts(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	before := contextIDOf(t, rigSession, 0)
	revision := r.writer.WriteHead(rigSession, before, listenerwire.CatchupContextCreation{Create: true}, 0)
	r.writer.Landed(rigSession, before, revision)
	r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "test-written-notifications-recovery", PreviousStreamID: r.writer.NotificationsIdentity(),
		StreamID: "notifications-after-restore", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
	})
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision+1)
	after := contextIDOf(t, rigSession, 1)
	next := r.writer.WriteHead(rigSession, after, listenerwire.CatchupContextCreation{Create: true}, 0)
	want := r.writer.Landed(rigSession, after, next)
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, rigSession, after)
	if err != nil || stale || seq != want {
		t.Fatalf("a head written in the epoch a notifications restore started did not land: seq %d stale %v error %v, want seq %d", seq, stale, err, want)
	}
}

// A stream restored twice holds both records in its configuration metadata (case 21): two
// test-written restores of ENVOY_NOTIFICATIONS, the second from the identity the first gave, leave
// both recovery records in the stream's metadata, and the chain read from one status answer of the
// stream links its identity now through both records to the first identity, and maps a sequence of
// the first identity at the first restore's restored_through across both restores.
func TestAStreamRestoredTwiceHoldsBothRecordsInItsConfigurationMetadata(t *testing.T) {
	r := newRig(t, rigConfig{})
	original := r.writer.NotificationsIdentity()
	kept := r.writer.Notification(alphaTopic, []byte(`{"source":"kept"}`))
	through := r.writer.Notification(alphaTopic, []byte(`{"source":"restored"}`))
	first := listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-first-restore", PreviousStreamID: original, StreamID: "notifications-after-the-first-restore", RestoredThrough: through}
	r.writer.RestoreNotifications(first)
	second := listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-second-restore", PreviousStreamID: first.StreamID, StreamID: "notifications-after-the-second-restore", RestoredThrough: kept}
	r.writer.RestoreNotifications(second)
	status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatal(err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, status.ID, status.Metadata)
	if err != nil {
		t.Fatalf("decode the recovery records of %s restored twice: %v", bus.Stream, err)
	}
	want := []listenerwire.RecoveryLink{
		{RecoveryID: first.RecoveryID, From: original, To: first.StreamID, RestoredThrough: through},
		{RecoveryID: second.RecoveryID, From: first.StreamID, To: second.StreamID, RestoredThrough: kept},
	}
	if links := chain.Links(); !slices.Equal(links, want) {
		t.Errorf("%s restored twice holds the records %+v, want both %+v", bus.Stream, links, want)
	}
	path, ok := chain.Path(original)
	ids := make([]string, len(path))
	for i, link := range path {
		ids[i] = link.RecoveryID
	}
	if !ok || chain.Identity != second.StreamID || !slices.Equal(ids, []string{second.RecoveryID, first.RecoveryID}) {
		t.Errorf("the chain at %s walks back to %s through %v (%t), want the second restore and then the first", chain.Identity, original, ids, ok)
	}
	if mapped, ok := chain.Map(original, through); !ok || mapped != kept {
		t.Errorf("the first identity's sequence %d maps to %d (%t), want %d, the second restore's restored_through", through, mapped, ok, kept)
	}
}

func writeBucketRecovery(t *testing.T, r *rig, previous string, boundary, epoch uint64) {
	t.Helper()
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	identity := fmt.Sprintf("test-written-bucket-epoch-%d", epoch)
	config.Metadata[bus.StreamIDMetadataKey] = identity
	config.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+identity] = string(encode(t, listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: "test-written-bucket-recovery", PreviousStreamID: previous, StreamID: identity, RestoredThrough: boundary, Epoch: epoch, SyncCompleted: true,
	}))
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
}

// restoredHeadHistory is (24j)'s state: a registration that no reader has confirmed, held by the
// bucket's snapshot; five later writes of its head and eight of h.sync that the snapshot does not
// hold, each stored by the first epoch's source; a restore of the bucket from that snapshot, with
// the loss mark on the head where lossMark; and the second epoch's source, paused, from the write
// after the restore's last. So the earlier epoch's newest records of the head and sync subjects name
// revisions above those the restored bucket's next writes take.
func restoredHeadHistory(t *testing.T, lossMark bool) (*rig, *contextClient) {
	t.Helper()
	r := newRig(t, rigConfig{})
	return r, restoreHeadHistory(t, r, lossMark)
}

// restoreHeadHistory makes restoredHeadHistory's state on r and returns its context.
func restoreHeadHistory(t *testing.T, r *rig, lossMark bool) *contextClient {
	t.Helper()
	c := r.contextOf(1, rigSession, 0)
	unconfirmedRegistration(t, r, c)
	snapshotHead := r.writer.Head(c.sid, c.ctx)
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "snapshot-bucket-identity"}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	boundary := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	lost := *snapshotHead.Value
	lost.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	lostRevision := snapshotHead.Revision
	for range 5 {
		lostRevision = r.writer.WriteHead(c.sid, c.ctx, lost, lostRevision)
		r.writer.Landed(c.sid, c.ctx, lostRevision)
	}
	earlierSyncs(t, r)
	config = r.streamInfo(bus.Stream).Config
	config.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	if err := r.js.DeleteStream(testnats.Context(t), catchuptest.ContextRecordsStream); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitMetaApplied(t)
	if err := testnats.RestoreStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream, snapshot); err != nil {
		t.Fatal(err)
	}
	r.cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, catchuptest.ContextRecordsStream)
	if lossMark {
		restored := *snapshotHead.Value
		restored.Lost = listenerwire.CatchupLostKept
		r.writer.WriteHead(c.sid, c.ctx, restored, snapshotHead.Revision)
	}
	writeBucketRecovery(t, r, "snapshot-bucket-identity", boundary, 2)
	catchuptest.AttachHeadSource(t, r.cluster, 2, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq+1)
	pauseHeadSource(t, r, 2)
	return c
}

// earlierSyncs puts h.sync eight times, as landing waits do, and waits until the source has stored
// the last.
func earlierSyncs(t *testing.T, r *rig) {
	t.Helper()
	revision := uint64(0)
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	switch {
	case err == nil:
		revision = msg.Sequence
	case !errors.Is(err, bus.ErrNoMessage):
		t.Fatal(err)
	}
	for range 8 {
		revision = r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), revision)
	}
	testwait.Until(t, "the source to store the last sync record", func() (uint64, bool) {
		sourced := sourcedSync(t, r)
		return sourced, sourced == revision
	})
}

// sourcedSync is the revision the newest record of the sync subject names, 0 where the subject holds
// none.
func sourcedSync(t *testing.T, r *rig) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(natsgo.Header(msg.Header).Get("Nats-Stream-Source"))
	if len(fields) < 2 {
		t.Fatalf("the newest record of %s at %d names no source", native.ContextSyncSubject, msg.Sequence)
	}
	revision, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func TestRestoredHeadsUseTheBucketBoundaryAndPreRestoreHistoryWithoutSync(t *testing.T) {
	for _, lossMark := range []bool{false, true} {
		t.Run(fmt.Sprintf("loss-mark-%t", lossMark), func(t *testing.T) {
			r, c := restoredHeadHistory(t, lossMark)
			a := r.start("restored", 2, recoveryReplicaConfig())
			before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || stale || seq != 0 {
				t.Fatalf("restored snapshot value was not proved landed: seq %d stale %v error %v", seq, stale, err)
			}
			if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
				t.Fatalf("restored value needed a sync: bucket sequence %d -> %d", before, after)
			}
			if lossMark {
				if confirmed, err := catchup.ConfirmHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
					t.Fatalf("a confirmation asked of the restored lost head wrote %+v", confirmed)
				}
				if h := r.writer.Head(c.sid, c.ctx); h.Value.Lost != listenerwire.CatchupLostKept || h.Value.Registration.ContextRetirementPair != nil || r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq != before {
					t.Fatalf("a confirmation asked of the restored lost head left %+v and moved the bucket, want the lost head unconfirmed", h)
				}
			}
		})
	}
}

func TestPreRestoreHistoryCannotLandANewRegistrationOrCollection(t *testing.T) {
	for _, collection := range []bool{false, true} {
		t.Run(fmt.Sprintf("collection-%t", collection), func(t *testing.T) {
			r, c := restoredHeadHistory(t, true)
			config := unlandedReplicaConfig()
			var pauseCommit atomic.Bool
			config.hooks.RecordWriting = func(_ context.Context, subject string) {
				if subject == c.contextSubject() && pauseCommit.CompareAndSwap(true, false) {
					pauseHeadSource(t, r, 2)
				}
			}
			a := r.start("a", 2, config)
			h := r.writer.Head(c.sid, c.ctx)
			if collection {
				value := *h.Value
				value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
				r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
				seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
				if err == nil || stale || seq != 0 {
					t.Fatalf("old history falsely landed a new lost-head collection: seq %d stale %v error %v", seq, stale, err)
				}
			} else {
				request := c.registerRequest()
				request = acknowledging(request, challenged(t, "the registration over the restored loss mark", c.registerWith(request)).Challenge)
				resumeHeadSource(t, r, 2)
				pauseCommit.Store(true)
				reply := c.registerWith(request)
				if reply.Result != nil || reply.Refusal == nil || reply.Refusal.Refused != native.ContextRefusalUnavailable || reply.Refusal.RetryAfterMs != 1000 {
					t.Fatalf("old history falsely landed a new registration: %+v", reply)
				}
				current := r.writer.Head(c.sid, c.ctx)
				if current.Value.Change.ID != request.Change || current.Value.Lost != "" || current.Value.Registration.ContextRetirementPair != nil {
					t.Fatalf("the new registration was not left committed and unconfirmed: %+v", current)
				}
			}
			pending := r.writer.Head(c.sid, c.ctx)
			previousTail := r.streamInfo(bus.Stream).State.LastSeq
			resumeHeadSource(t, r, 2)
			want := testwait.Until(t, "the new epoch to source the pending write", func() (uint64, bool) {
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					if record.Seq > previousTail && record.Revision == pending.Revision {
						return record.Seq, true
					}
				}
				return 0, false
			})
			seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
			if err != nil || stale || seq != want {
				t.Fatalf("new epoch did not land its pending write: seq %d stale %v error %v, want %d", seq, stale, err, want)
			}
		})
	}
}

func TestALateEarlierConsumerHashRemainsPreRestoreHistory(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, _, _ = unconfirmedRegistration(t, r, c)
	before := r.writer.Head(c.sid, c.ctx)
	oldSource := r.streamInfo(bus.Stream).Config.Sources[0]
	pauseHeadSource(t, r, 1)
	value := *before.Value
	value.Lost = listenerwire.CatchupContextLossMark("kept")
	revision := r.writer.WriteHead(c.sid, c.ctx, value, before.Revision)
	writeBucketRecovery(t, r, "earlier-bucket-identity", before.Revision, 2)
	config := r.streamInfo(bus.Stream).Config
	config.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	catchuptest.AttachHeadSource(t, r.cluster, 2, revision+1)
	pauseHeadSource(t, r, 2)
	// Reattach the paused old consumer only to deliver its already pending history after epoch 2.
	config = r.streamInfo(bus.Stream).Config
	config.Sources = append(config.Sources, oldSource)
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	resumeHeadSource(t, r, 1)
	late := r.writer.Landed(c.sid, c.ctx, revision)
	records := r.writer.Records(c.sid, c.ctx)
	if late <= records[1].Seq || natsgo.Header(records[len(records)-1].Header).Get("Nats-Stream-Source") == "" {
		t.Fatal("the earlier consumer did not deliver a real sourced message after epoch 2 attached")
	}
	// Once it has delivered that history, the old consumer must not source later syncs as well:
	// two live sources would race to put the newest sync record.
	pauseHeadSource(t, r, 1)
	a := r.start("a", 2, unlandedReplicaConfig())
	seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err == nil || stale || seq != 0 {
		t.Fatalf("late old-epoch message became a current record: seq %d stale %v error %v", seq, stale, err)
	}
	resumeHeadSource(t, r, 2)
	seq, stale, err = catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
	if err != nil || stale || seq != 0 {
		t.Fatalf("current-epoch sync did not classify the late message as pre-restore history: seq %d stale %v error %v", seq, stale, err)
	}
}

func TestLandingRequiresReadableValidBucketRecoveryMetadata(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, recoveryReplicaConfig())
	c := r.contextOf(1, rigSession, 0)
	_, _, _ = unconfirmedRegistration(t, r, c)
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	held := a.proxy.Withhold("$JS.API.STREAM.INFO."+catchuptest.ContextRecordsStream, "")
	defer held.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	done := make(chan error, 1)
	go func() {
		_, _, err := catchup.AwaitHeadLandingForTest(ctx, a.service, c.sid, c.ctx)
		done <- err
	}()
	testwait.Receive(t, "the bucket recovery metadata read", held.Held())
	cancel()
	if err := testwait.Receive(t, "the failed metadata read's landing error", done); err == nil {
		t.Fatal("an unread recovery state authorized landing")
	}
	held.Release()
	config := r.streamInfo(catchuptest.ContextRecordsStream).Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "invalid-recovery", listenerwire.CatchupRecoveryMetadataPrefix + "invalid-recovery": `{"recovery_id":"missing-bucket-facts","previous_stream_id":"previous","stream_id":"invalid-recovery","restored_through":9007199254740991}`}
	if _, err := r.js.UpdateStream(testnats.Context(t), config); err != nil {
		t.Fatal(err)
	}
	if _, _, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx); err == nil {
		t.Fatal("invalid bucket recovery metadata authorized landing")
	}
	if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != before {
		t.Fatalf("a failed metadata read guessed a sync or a landing write: %d -> %d", before, got)
	}
}

// followRefusedOverTheLostHead fails t unless a follow of c, whose head the bucket holds as lost, is
// refused unknown and writes nothing: no confirmation, no witness record and no sync.
func followRefusedOverTheLostHead(t *testing.T, r *rig, c *contextClient, lost catchuptest.StoredHead) {
	t.Helper()
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal := c.followAs(newChangeID(), alphaTopic)
	contextRefusedAs(t, "the follow over the lost head", native.ContextRefusalUnknown, result, refusal)
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != lost.Revision || h.Value == nil || h.Value.Lost == "" || h.Value.Registration.ContextRetirementPair != nil || h.Value.Registration.Witness != nil {
		t.Errorf("the follow over the lost head at %d left the head %+v, want it lost, unconfirmed and with no witness", lost.Revision, h)
	}
	if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
		t.Errorf("the follow over the lost head moved the bucket's last sequence from %d to %d", before, after)
	}
}

// A step 2 neither confirms nor lands on an earlier epoch's record (case 24j): a restore of the
// bucket writes a loss mark on the head of a registration no reader has confirmed, the new epoch's
// source is paused, and the earlier epoch's newest records of the head and sync subjects name higher
// revisions than the restored bucket's next writes (restoredHeadHistory). A follow's step 2 writes
// no confirmation and no witness record on the lost head, nor anything else, before and after the
// source resumes. In the second run ENVOY_NOTIFICATIONS is restored after the bucket and begins a
// later epoch: a value that the bucket restore's own epoch sourced still lands at its record, with
// no sync. In the third run the restore writes no loss mark and a test identity confirms the
// registration after it: a tail check's landing wait syncs, and so does a follow's step 2 waiting for
// that confirmation's landing; neither sync wait ends on the earlier epoch's sync record, so the tail
// check and the follow each answer unavailable once landing_wait passes, having written nothing but
// the landing wait's sync; once the source resumes, the follow commits.
func TestAStep2NeitherConfirmsNorLandsOnAnEarlierEpochsRecord(t *testing.T) {
	t.Run("the restore's loss mark", func(t *testing.T) {
		r, c := restoredHeadHistory(t, true)
		r.start("a", 2, recoveryReplicaConfig())
		lost := r.writer.Head(c.sid, c.ctx)
		followRefusedOverTheLostHead(t, r, c, lost)
		resumeHeadSource(t, r, 2)
		followRefusedOverTheLostHead(t, r, c, lost)
	})
	t.Run("a later epoch of ENVOY_NOTIFICATIONS", func(t *testing.T) {
		r, c := restoredHeadHistory(t, true)
		tail := r.streamInfo(bus.Stream).State.LastSeq
		resumeHeadSource(t, r, 2)
		h := r.writer.Head(c.sid, c.ctx)
		value := *h.Value
		value.Collect = &listenerwire.CatchupHeadCollect{Keys: 1}
		collected := r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
		want := testwait.Until(t, "the bucket restore's epoch to source the collection record", func() (uint64, bool) {
			for _, record := range recordsAfter(r, c, tail) {
				if record.Revision == collected {
					return record.Seq, true
				}
			}
			return 0, false
		})
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{
			RecoveryID: "test-written-later-epoch", PreviousStreamID: r.writer.NotificationsIdentity(),
			StreamID: "notifications-after-the-bucket", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq,
		})
		catchuptest.AttachHeadSource(t, r.cluster, 3, collected+1)
		a := r.start("a", 2, recoveryReplicaConfig())
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		seq, stale, err := catchup.AwaitHeadLandingForTest(testnats.Context(t), a.service, c.sid, c.ctx)
		if err != nil || stale || seq != want {
			t.Fatalf("the value the bucket restore's epoch sourced, read once a later epoch began, landed at %d (stale %v, %v), want its record at %d", seq, stale, err, want)
		}
		if after := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; after != before {
			t.Fatalf("the value's landing needed a sync: the bucket moved from %d to %d", before, after)
		}
		followRefusedOverTheLostHead(t, r, c, r.writer.Head(c.sid, c.ctx))
	})
	t.Run("the earlier epoch's sync record", func(t *testing.T) {
		r, c := restoredHeadHistory(t, false)
		h := r.writer.Head(c.sid, c.ctx)
		var cut uint64
		for _, record := range r.writer.Records(c.sid, c.ctx) {
			if record.Revision == h.Revision && cut == 0 {
				cut = record.Seq
			}
		}
		confirmation := *h.Value
		stream := r.writer.RegistrationStream()
		confirmation.Registration.Identity.Revision, confirmation.Change.Identity.Revision = new(h.Revision), new(h.Revision)
		confirmation.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: stream}
		confirmation.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: confirmation.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: cut, Stream: stream}}
		confirmed := r.writer.WriteHead(c.sid, c.ctx, confirmation, h.Revision)
		r.start("a", 2, unlandedReplicaConfig())
		before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		sent := time.Now()
		tailUnavailable(t, "the tail check whose landing wait syncs", c.tailCheck())
		if waited := time.Since(sent); waited < unlandedLandingWait {
			t.Errorf("the tail check answered unavailable after %s, before landing_wait %s passed", waited, unlandedLandingWait)
		}
		if now := r.writer.Head(c.sid, c.ctx); now.Revision != confirmed {
			t.Errorf("the tail check moved the head from the confirmation at %d to %+v", confirmed, now)
		}
		if sync, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject); err != nil || sync.Sequence <= before {
			t.Errorf("the tail check's landing wait put no sync after the bucket's %d: %+v, %v", before, sync, err)
		}
		onlyLandingSyncs(t, r, "the tail check whose landing wait syncs", before)
		before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		change := newChangeID()
		result, refusal := c.followAs(change, alphaTopic)
		if refused := contextRefusedAs(t, "the follow whose landing wait syncs", native.ContextRefusalUnavailable, result, refusal); refused.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
			t.Errorf("the follow whose landing wait syncs answered %+v, want its one-second retry", refused)
		}
		if now := r.writer.Head(c.sid, c.ctx); now.Revision != confirmed {
			t.Errorf("the follow whose landing wait passed landing_wait moved the head from the confirmation at %d to %+v", confirmed, now)
		}
		onlyLandingSyncs(t, r, "the follow whose landing wait syncs", before, "$KV."+native.ContextRecordsBucket+"."+collectionTopic(t, c.ctx, alphaTopic))
		if earlier, last := sourcedSync(t, r), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; earlier <= last {
			t.Fatalf("the newest sync record names %d, not above the bucket's last write %d: no earlier epoch's sync record could have ended the wait", earlier, last)
		}
		resumeHeadSource(t, r, 2)
		result, refusal = c.followAs(change, alphaTopic)
		stored(t, "the follow once the source resumed", result, refusal)
	})
}
