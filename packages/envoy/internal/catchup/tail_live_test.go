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

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// readerCreates is how many of subjects create a consumer of ENVOY_MAILBOXES, a reader.
func readerCreates(subjects []string) int {
	n := 0
	for _, subject := range subjects {
		if strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+native.MailboxStream+".") {
			n++
		}
	}
	return n
}

// A context already current costs the classification's reads and a tail comparison, and creates no
// reader: its tail check answers the mailbox stream's tail, and the replica makes no reader for it,
// starts no read and publishes no consumer create; a catch-up read from behind the tail does make
// one.
func TestACurrentReconnectCreatesNoReader(t *testing.T) {
	r := newRig(t, rigConfig{})
	var reads atomic.Int64
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		Started:  func(context.Context, listenerwire.CatchupQueuedRequest) { reads.Add(1) },
		Captured: func(context.Context, listenerwire.CatchupQueuedRequest, uint64) { reads.Add(1) },
	}})
	ctx := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	tail := c.tail()
	if tail.TailSeq != copies[len(copies)-1] {
		t.Errorf("the tail check answered the tail %d, want the last copy %d", tail.TailSeq, copies[len(copies)-1])
	}
	if n := readerCreates(a.subjects(t)); n != 0 || reads.Load() != 0 {
		t.Errorf("the tail check of a current context made %d readers and %d read steps, want none", n, reads.Load())
	}
	if readers := r.readers(); len(readers) != 0 {
		t.Errorf("ENVOY_MAILBOXES holds the consumers %v after a tail check, want none", readers)
	}
	got := c.catchUp(0)
	if !slices.Equal(got.handled, copies) {
		t.Fatalf("the catch-up from behind the tail handled %v, want %v", got.handled, copies)
	}
	if n := readerCreates(a.subjects(t)); n == 0 {
		t.Errorf("the catch-up from behind the tail made no reader, so the control proves nothing")
	}
}

// The tail answer names the identity of ENVOY_MAILBOXES from its stream metadata at the read,
// never a stored copy's Envoy-Mailbox-Stream-Id: a copy whose header names another identity does
// not change it, and once a restore gives the stream a new identity the next tail names that.
func TestTheTailAnswerNamesTheIdentityFromStreamMetadata(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := r.ownContext()
	identity := r.writer.MailboxIdentity()
	copied := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx, MailboxStreamID: "copied-identity"})
	c := r.client(1, ctx)
	tail := c.tail()
	if tail.MailboxStreamID != identity || tail.TailSeq != copied {
		t.Errorf("the tail check answered identity %q and tail %d, want the stream metadata's %q and the copy %d", tail.MailboxStreamID, tail.TailSeq, identity, copied)
	}
	r.writer.SetMailboxIdentity("restored-identity")
	if restored := c.tail(); restored.MailboxStreamID != "restored-identity" {
		t.Errorf("after the restore the tail check answered identity %q, want restored-identity", restored.MailboxStreamID)
	}
}

// clockReading is one reading of a test clock: the time it returned, and the sequence of the copy
// the clock stored in ENVOY_MAILBOXES before it returned.
type clockReading struct {
	at  time.Time
	seq uint64
	err error
}

// A clock that stores a sibling's copy on each reading shows that the stream tail is captured
// after the reading, while an own-mailbox frames answer still names only its own newest copy.
func TestTheServiceTimeIsReadBeforeTheTailAndReturnedInTheTailAndReadAnswers(t *testing.T) {
	r := newRig(t, rigConfig{})
	js, err := jetstream.New(r.cluster.Connect(t, 0, r.cluster.Writer), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the clock's JetStream: %v", err)
	}
	stamped, err := native.SessionMailboxSubject(rigSession, newContext())
	if err != nil {
		t.Fatalf("the clock's mailbox: %v", err)
	}
	var mu sync.Mutex
	var readings []clockReading
	var armed atomic.Bool
	now := func() time.Time {
		at := time.Now()
		if armed.Load() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reading := clockReading{at: at}
			ack, err := js.Publish(ctx, stamped, []byte("clock"))
			if err == nil {
				reading.seq = ack.Sequence
			}
			reading.err = err
			mu.Lock()
			readings = append(readings, reading)
			mu.Unlock()
		}
		return at
	}
	var captured atomic.Uint64
	r.start("a", 0, replicaConfig{now: now, hooks: catchup.Hooks{Captured: func(_ context.Context, _ listenerwire.CatchupQueuedRequest, tail uint64) {
		captured.Store(tail)
	}}})
	ctx := r.ownContext()
	ownCopy := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx})
	c := r.client(1, ctx)
	armed.Store(true)
	reading := func(what string, at time.Time, tail uint64) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		for _, reading := range readings {
			if reading.err != nil {
				t.Fatalf("the clock could not store its copy: %v", reading.err)
			}
			if reading.at.Equal(at) {
				if reading.seq > tail {
					t.Errorf("%s names the time %s and the tail %d, but the copy its clock reading stored is at %d: the tail was captured before the clock was read", what, at, tail, reading.seq)
				}
				return
			}
		}
		t.Errorf("%s names the time %s, which no reading of the service's clock returned", what, at)
	}
	tail := c.tail()
	reading("the tail answer", tail.TailAt, tail.TailSeq)
	id := newRequestID()
	c.send(own(id, 0))
	answer, _ := c.answerOf(id)
	result := resultOf(t, "the read", id, answer)
	reading("the read's capture", result.TailAt, captured.Load())
	if result.TailSeq != ownCopy {
		t.Errorf("the own-mailbox answer names tail %d, want its own copy %d, not a clock copy from its sibling", result.TailSeq, ownCopy)
	}
}

// A read whose mailbox stream identity changes while it runs starts again from a new capture: its
// answer names the new identity, and the frames of the read that started again name it too and
// chain from the stream's first copy, since the context's position names the old identity, which
// the answer reports as stream_replaced.
func TestAReadWhoseIdentityChangesDuringItStartsAgain(t *testing.T) {
	r := newRig(t, rigConfig{})
	ctx := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	old := r.writer.MailboxIdentity()
	id := newRequestID()
	framed := make(chan struct{}, 1)
	changed := make(chan struct{})
	var once sync.Once
	var captures atomic.Int64
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{
		Captured: func(_ context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
			if request.Request.RequestID == id {
				captures.Add(1)
			}
		},
		Framed: func(ctx context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
			if request.Request.RequestID != id {
				return
			}
			once.Do(func() {
				framed <- struct{}{}
				select {
				case <-changed:
				case <-ctx.Done():
				}
			})
		},
	}})
	c := r.client(1, ctx)
	tail := c.tail()
	r.writer.Position(rigSession, ctx, native.NativePosition{MailboxStreamID: old, AccountedSeq: tail.TailSeq, AccountedAt: tail.TailAt})
	c.send(own(id, 0))
	testwait.Receive(t, "the read's first frame", framed)
	r.writer.SetMailboxIdentity("identity-after-the-change")
	close(changed)
	answer, at := c.answerOf(id)
	result := resultOf(t, "the read whose identity changed", id, answer)
	if result.MailboxStreamID != "identity-after-the-change" {
		t.Errorf("the answer names the identity %q, want the one after the change", result.MailboxStreamID)
	}
	if result.Gap == nil || result.Gap.Kind != native.GapKindStreamReplaced || result.Gap.FirstSeq != copies[0] {
		t.Errorf("the answer's gap is %+v, want stream_replaced from the first copy %d", result.Gap, copies[0])
	}
	if n := captures.Load(); n < 2 {
		t.Errorf("the read captured its tail %d times, want it to start again after the change", n)
	}
	var after []native.Frame
	for _, f := range c.framesOf(id, at) {
		if f.frame.MailboxStreamID == "identity-after-the-change" {
			after = append(after, f.frame)
		}
	}
	last := uint64(0)
	var seqs []uint64
	for _, f := range after {
		if f.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want %d", f.Sequence, f.LastSequence, last)
		}
		last = f.Sequence
		seqs = append(seqs, f.Sequence)
	}
	if !slices.Equal(seqs, copies) {
		t.Errorf("the read that started again sent the frames %v under the new identity, want every copy %v", seqs, copies)
	}
}

// A tail check answers registered with the resolved registration ((24d) with O): an earlier context
// O of the session registers before (24d)'s state is built, whose registration's record landed at
// old35, ENVOY_NOTIFICATIONS was restored through 33 and the new epoch landed the head again at new40.
// O's position then holds a watermark under the current mailbox identity, lower and older than N's
// captured triple. The first tail check writes the witness new40. Once every record through it has
// expired, O's among them, a fresh replica's first tail check meets a wildcard with no record,
// answers unavailable and puts its replica's sync, and once that sync lands its retry answers the
// registration in force's change id, new40 under the new identity's stream, N's captured triple and
// O's watermark as the first watermark: O counts by the registration identity its head key holds,
// whose records are gone.
func TestATailCheckAnswersRegisteredWithTheResolvedRegistration(t *testing.T) {
	r := newRig(t, rigConfig{})
	o := r.contextOf(1, rigSession, 1)
	r.register(o.sid, o.ctx)
	for range 2 {
		r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: o.sid, ContextID: o.ctx})
	}
	state := testWrittenResolution(t, r, "24d")
	c := state.c
	registration := r.writer.Head(c.sid, c.ctx).Value.Registration
	captured := registration.Watermark
	new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
	if captured.Seq < 2 || captured.MailboxStreamID != r.writer.MailboxIdentity() {
		t.Fatalf("N captured the triple %+v, want a tail of at least 2 under %s", captured, r.writer.MailboxIdentity())
	}
	earlier := native.NativePosition{MailboxStreamID: captured.MailboxStreamID, AccountedSeq: captured.Seq - 1, AccountedAt: captured.At.Add(-time.Minute)}
	r.writer.Position(o.sid, o.ctx, earlier)
	a := r.start("a", 0, replicaConfig{})
	first := registeredTail(t, "the first tail check after the restore", c.tailCheck())
	if first.Registration.Seq != new40.Seq || first.Registration.Stream != new40.Stream {
		t.Errorf("the first tail check answered the registration %+v, want new40 %+v", first.Registration, new40)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Value.Registration.Witness == nil || h.Value.Registration.Witness.Seq != new40.Seq || h.Value.Registration.Witness.Stream != new40.Stream {
		t.Fatalf("the first tail check left the head %+v, want the witness new40", h)
	}
	state.expireThrough = r.streamInfo(bus.Stream).State.LastSeq
	state.expireRecords(t, r)
	if err := a.service.Stop(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	r.start("b", 2, replicaConfig{})
	const what = "the fresh replica's tail check"
	tailUnavailable(t, what+" before its replica's sync lands", c.tailCheck())
	awaitSyncLanded(t, r)
	answersRegistration(t, what, registeredTail(t, what, c.tailCheck()).Registration, registration, new40, earlier.AccountedSeq, earlier.AccountedAt)
}

// answersRegistration fails t unless got, the registration of the tail result what answered, names
// reg's change id, pair, reg's captured triple and the first watermark accountedSeq at accountedAt.
func answersRegistration(t *testing.T, what string, got listenerwire.CatchupTailRegistration, reg listenerwire.CatchupHeadRegistration, pair native.ContextRetirementPair, accountedSeq uint64, accountedAt time.Time) {
	t.Helper()
	captured := reg.Watermark
	if got.Change != reg.ID || got.Seq != pair.Seq || got.Stream != pair.Stream ||
		got.Watermark.MailboxStreamID != captured.MailboxStreamID || got.Watermark.Seq != captured.Seq || !got.Watermark.At.Equal(captured.At) {
		t.Errorf("%s answered the registration %+v, want change %s at %+v with the captured triple %+v", what, got, reg.ID, pair, captured)
	}
	if got.AccountedSeq != accountedSeq || !got.AccountedAt.Equal(accountedAt) {
		t.Errorf("%s answered the first watermark %d at %s, want %d at %s", what, got.AccountedSeq, got.AccountedAt, accountedSeq, accountedAt)
	}
}

func TestATailCheckOfAHeldContextAnswersUnavailableIn10SecondsAndWritesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	revision := putContextHold(t, r, c, listenerwire.CatchupContextHold{Replica: "1111111111111111", Attempt: "2222222222222222"}, 0)
	before := len(a.pinnedSubjects(t))
	request := listenerwire.CatchupTailRequest{RequestID: newRequestID()}
	raw, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbTail), encode(t, request))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](raw.Data)
	if err != nil || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != 10000 {
		t.Fatalf("held tail answered %s, %v", raw.Data, err)
	}
	for _, subject := range a.pinnedSubjects(t)[before:] {
		if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+".") {
			t.Errorf("held tail wrote %s", subject)
		}
	}
	if n := counter(t, a.service, `envoy_catchup_unavailable_answers_total{reason="context_held"}`); n != 1 {
		t.Errorf("context_held = %d, want one", n)
	}
	subject, _ := native.ContextHoldKeySubject(c.sid, c.ctx)
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, bus.SubjectWrite{Subject: subject, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {"30s"}}}, "", revision); err != nil {
		t.Fatal(err)
	}
	if answer := c.tailCheck(); answer.Result == nil {
		t.Fatalf("tail after hold deletion = %+v", answer)
	}
}
