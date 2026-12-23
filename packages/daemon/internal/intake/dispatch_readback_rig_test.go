package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The rig of the read-back tests: the daemon reads each delivered
// Dispatch fact back from Dispatch by the subject's owner and the raw envelope id
// (ConsumerSpec.ReadDispatchEvent or ReadDispatchProjectEvent) before it prepares or applies it.
// It applies only the stored event. Rows use project ACME, or another daemon project for foreign
// issue captures, and deliver a message as
// a recorded delivery (fakeDelivery): consumeMessage runs its handling to the end before it
// returns, so a row reads what the handling asked of JetStream, of the reader, of the preparers and
// of the handler right after, with no wait.

// readBackNow is the clock of the read-back rows: each delivery, failure, give-up and replay of
// theirs is at it.
var readBackNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// readBackStored is when the stream stored a read-back row's message: a minute before
// readBackNow, so the stream keeps it long past its next delivery.
var readBackStored = readBackNow.Add(-time.Minute)

// readBackConsumer is the Dispatch durable of project ACME.
var readBackConsumer = dispatchConsumerName("ACME")

// otherSession is a session no capture names, the actor a row puts in a copy of an event to make
// it another event's.
const otherSession = "00000000-0000-7000-8000-000000000009"

// feedRead is one read of the fake Dispatch's event feed: the issue key and the id asked.
type feedRead struct {
	key string
	id  int64
}

func (r feedRead) String() string { return fmt.Sprintf("%s/%d", r.key, r.id) }

// feedStep is one call a handling made of the rig: a read of the feed (read set), or a preparation
// (preparer PrepareRepository, PrepareArtifact or PrepareForceStart) of fact.
type feedStep struct {
	read     *feedRead
	preparer string
	fact     Fact
}

func (s feedStep) String() string {
	if s.read != nil {
		return "read " + s.read.String()
	}
	return fmt.Sprintf("%s %+v", s.preparer, s.fact)
}

// dispatchFeed is a fake Dispatch's event feed, keyed by issue key and id as Dispatch's GET
// /api/v1/issues/{key}/events?ids={id} reads it, and the preparers of the consumers' spec. Its
// reader (read) answers the event it stores under the key and the id asked and true, false where
// it stores none (a forged row stores none), and failure while one is set; each read and each
// preparation is kept, in order (steps). PrepareRepository hands the issue on with PreparedAgainst
// set to marker where one is set, and PrepareArtifact and PrepareForceStart hand their fact on as
// it is.
type dispatchFeed struct {
	mu      sync.Mutex
	events  map[feedRead]json.RawMessage
	failure error
	marker  string
	steps   []feedStep
}

func newDispatchFeed() *dispatchFeed {
	return &dispatchFeed{events: map[feedRead]json.RawMessage{}}
}

// store makes the feed hold event as issue key's event id.
func (f *dispatchFeed) store(key string, id int64, event []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events[feedRead{key, id}] = json.RawMessage(bytes.Clone(event))
}

// published is the Envoy envelope of event, a Dispatch event as Dispatch's feed answers it, under
// the id Dispatch's publisher names it by (dispatch-<id>), once the feed stores event under its
// issue key and id: Dispatch publishes an event only after it stores it.
func (f *dispatchFeed) published(t *testing.T, event string) []byte {
	t.Helper()
	pair := pairOf(t, []byte(event), nil)
	f.store(pair.key, pair.id, pair.event)
	return envelopeJSON(t, pair.eventID(), "dispatch", event)
}

// renumbered is envelope, the Envoy envelope of a Dispatch event, made the envelope of another
// event of the feed: its event takes id, and its event_id and dedupe key dispatch-<id>, once the
// feed stores that event under its issue key and id.
func (f *dispatchFeed) renumbered(t *testing.T, envelope []byte, id int64) []byte {
	t.Helper()
	eventID := fmt.Sprintf("dispatch-%d", id)
	var event []byte
	renumbered := editedJSON(t, envelope, func(fields map[string]any) {
		payload, ok := fields["payload"].(string)
		if !ok {
			t.Fatalf("the envelope %s carries no payload string", envelope)
		}
		event = editedJSON(t, []byte(payload), func(event map[string]any) { event["id"] = id })
		fields["payload"], fields["event_id"], fields["dedupe_key"] = string(event), eventID, eventID
	})
	pair := pairOf(t, event, renumbered)
	f.store(pair.key, pair.id, pair.event)
	return renumbered
}

// fail makes each read until answer fails with err.
func (f *dispatchFeed) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failure = err
}

// answer makes each read answer again.
func (f *dispatchFeed) answer() { f.fail(nil) }

// read is the consumers' ReadDispatchEvent.
func (f *dispatchFeed) read(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	asked := feedRead{key, id}
	f.steps = append(f.steps, feedStep{read: &asked})
	if f.failure != nil {
		return nil, false, f.failure
	}
	event, ok := f.events[asked]
	if !ok {
		return nil, false, nil
	}
	return json.RawMessage(bytes.Clone(event)), true, nil
}

func (f *dispatchFeed) prepareRepository(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, feedStep{preparer: "PrepareRepository", fact: issue})
	if f.marker != "" {
		issue.PreparedAgainst = f.marker
	}
	return issue, nil
}

func (f *dispatchFeed) prepareArtifact(_ context.Context, artifact DispatchArtifact) (DispatchArtifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, feedStep{preparer: "PrepareArtifact", fact: artifact})
	return artifact, nil
}

func (f *dispatchFeed) prepareForceStart(_ context.Context, force ForceStart) (ForceStart, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, feedStep{preparer: "PrepareForceStart", fact: force})
	return force, nil
}

// log is every read and preparation made so far, in order.
func (f *dispatchFeed) log() []feedStep {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feedStep(nil), f.steps...)
}

// reads is every read made so far, in order.
func (f *dispatchFeed) reads() []feedRead {
	var reads []feedRead
	for _, step := range f.log() {
		if step.read != nil {
			reads = append(reads, *step.read)
		}
	}
	return reads
}

// prepared is every preparation made so far, in order.
func (f *dispatchFeed) prepared() []feedStep {
	var prepared []feedStep
	for _, step := range f.log() {
		if step.read == nil {
			prepared = append(prepared, step)
		}
	}
	return prepared
}

// spec is the consumers' spec of project ACME as the daemon's connect sets it (a NakDelay of 1 s,
// the production bound) with the feed's reader and preparers, its lines written as JSON to logs,
// at readBackNow.
func (f *dispatchFeed) spec(logs *lockedBuffer) ConsumerSpec {
	return ConsumerSpec{Project: "ACME", Repositories: capturedRepositories, NakDelay: time.Second,
		Logger: slog.New(slog.NewJSONHandler(logs, nil)), Clock: clocktest.New(readBackNow),
		ReadDispatchEvent: f.read, ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(nil, "the read-back rig"),
		PrepareRepository: f.prepareRepository, PrepareArtifact: f.prepareArtifact, PrepareForceStart: f.prepareForceStart}
}

// factsHandler is a handler that keeps each fact it is handed, in order: each its ReadFact reads
// (it is a Reader, which ApplyFact runs before the fact's transaction) and each its Apply applies.
type factsHandler struct {
	mu      sync.Mutex
	read    []Fact
	applied []Fact
}

func (h *factsHandler) ReadFact(ctx context.Context, _ store.TxPool, fact Fact) context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.read = append(h.read, fact)
	return ctx
}

func (h *factsHandler) Apply(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, fact)
	return Result{}, nil
}

// handed is every fact ReadFact read and every fact Apply applied so far.
func (h *factsHandler) handed() (read, applied []Fact) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Fact(nil), h.read...), append([]Fact(nil), h.applied...)
}

// refusingClearPool is a pool (store.TxPool) that stands for a PostgreSQL refusing the delete of a
// message's open failure (record.Postgres.ClearIntakeFailure): while refuse is on, each such delete
// fails before it reaches the server, and every other statement, the record of a failure and its
// give-up among them, passes through. refused counts the deletes it refused.
type refusingClearPool struct {
	store.TxPool
	refuse  atomic.Bool
	refused atomic.Int32
}

var errClearRefused = errors.New("the test refuses the delete of the open failure")

func (p *refusingClearPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.TxPool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return refusingClearTx{Tx: tx, pool: p}, nil
}

// Project is the project of the pool p wraps (pg.ProjectOf).
func (p *refusingClearPool) Project() string { return pg.ProjectOf(p.TxPool) }

// refusingClearTx is a transaction of refusingClearPool's.
type refusingClearTx struct {
	pgx.Tx
	pool *refusingClearPool
}

func (tx refusingClearTx) Unwrap() pgx.Tx { return tx.Tx }

func (tx refusingClearTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "delete from intake_failures") && tx.pool.refuse.Load() {
		tx.pool.refused.Add(1)
		return pgconn.CommandTag{}, errClearRefused
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

// readBack is one row's Dispatch durable: a database of its own unless newReadBackOn shares one
// (raw), reached through pool, which can refuse the delete of an open failure, the fake feed and
// preparers (feed), a handler that keeps what it is handed (facts), the durable's lines (logs), and
// the run consumeMessage reads beside each delivery, on a stream that keeps a message for 72 hours.
type readBack struct {
	t     *testing.T
	raw   *pgxpool.Pool
	pool  *refusingClearPool
	logs  *lockedBuffer
	feed  *dispatchFeed
	facts *factsHandler
	run   consumerRun
}

func newReadBack(t *testing.T) *readBack {
	t.Helper()
	return newReadBackOn(t, migratedPool(t))
}

// newReadBackOn is newReadBack on the database raw, which another rig may share.
func newReadBackOn(t *testing.T, raw *pgxpool.Pool) *readBack {
	t.Helper()
	feed := newDispatchFeed()
	logs := &lockedBuffer{}
	spec, err := normalizedSpec(feed.spec(logs))
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	pool := &refusingClearPool{TxPool: testpg.ForProject(raw)}
	return &readBack{t: t, raw: raw, pool: pool, logs: logs, feed: feed, facts: &factsHandler{},
		run: consumerRun{spec: spec, repositories: spec.Repositories, pool: pool, maxAge: notificationStreamMaxAge, names: &issueNames{},
			remade: &remadeFailures{}, refused: NewRecentKeys[string](DroppedSettlementsKept)}}
}

// message is the first delivery to the rig's durable of data on subject, stored as stream sequence
// seq at stored.
func (r *readBack) message(subject string, data []byte, seq uint64, stored time.Time) *fakeDelivery {
	return newDelivery(r.t, dispatchConsumerName(r.run.spec.Project), subject, data, seq, stored)
}

// deliver runs the rig's durable on d, as consumeConsumer does, with the rig's handler, and
// answers d.
func (r *readBack) deliver(d *fakeDelivery) *fakeDelivery {
	consumeDelivery(context.Background(), d, r.run, r.facts)
	return d
}

// deliverWatchingTheAck is deliver, and answers whether the open failure of d's message was still
// in intake_failures at the moment d was acknowledged, false when it was not acknowledged.
func (r *readBack) deliverWatchingTheAck(d *fakeDelivery) (openAtAck bool) {
	r.t.Helper()
	var readErr error
	watched := &ackWatch{fakeDelivery: d, onAck: func() {
		records, err := readIntakeRecords(context.Background(), r.raw)
		if err != nil {
			readErr = err
			return
		}
		for _, f := range records {
			if f.Consumer == d.metadata.Consumer && f.StreamSeq == d.metadata.Sequence.Stream && !f.GivenUp() {
				openAtAck = true
			}
		}
	}}
	metadata, _ := d.Metadata()
	consumeMessage(context.Background(), watched, metadata, r.run, []Handler{r.facts})
	if readErr != nil {
		r.t.Fatalf("read intake_failures at the acknowledgement: %v", readErr)
	}
	return openAtAck
}

// ackWatch is a delivery that runs onAck at its acknowledgement, before it is answered.
type ackWatch struct {
	*fakeDelivery
	onAck func()
}

func (d *ackWatch) Ack() error {
	d.onAck()
	return d.fakeDelivery.Ack()
}

// seedFailure writes the open failure the first delivery of data, the message on subject at
// stream sequence seq stored at readBackStored, left: one delivery, ended in a recorded failure.
func (r *readBack) seedFailure(subject string, data []byte, seq uint64, eventID string) {
	r.t.Helper()
	seedFailure(r.t, r.raw, record.IntakeMessage{Project: "ACME", Consumer: readBackConsumer, Subject: subject, StreamSeq: seq,
		StoredAt: readBackStored, Payload: data, EventSource: "dispatch", EventID: eventID}, 1, 1, readBackNow.Add(-30*time.Second))
}

// openFailure is the record of the durable's message at stream sequence seq, and false for none.
func (r *readBack) openFailure(seq uint64) (record.IntakeFailure, bool) {
	r.t.Helper()
	return intakeRecordOf(r.t, r.raw, readBackConsumer, seq)
}

// givenUp records data, the message on subject at stream sequence seq, as the intake records a
// decoded message it gives up at its bound after 21 deliveries, and answers the record.
func (r *readBack) givenUp(subject string, data []byte, seq uint64) record.IntakeFailure {
	r.t.Helper()
	decoded, err := decodeMessage(subject, "ACME", capturedRepositories, nil, data, nil)
	if err != nil {
		r.t.Fatalf("decode the message to give up: %v", err)
	}
	message := record.IntakeMessage{Project: "ACME", Consumer: readBackConsumer, Subject: subject, StreamSeq: seq,
		StoredAt: readBackNow.Add(-2 * time.Hour), Payload: data, EventSource: decoded.Source, EventID: decoded.EventID}
	ctx := context.Background()
	var given record.IntakeFailure
	if err := pgx.BeginFunc(ctx, r.raw, func(tx pgx.Tx) error {
		records := record.NewStore()
		failure, err := records.NoteFailure(ctx, tx, message, 21, "the read of the Dispatch event failed", readBackNow.Add(-time.Hour))
		if err != nil {
			return err
		}
		var gaveUp bool
		given, gaveUp, err = records.GiveUpIntakeMessage(ctx, tx, "ACME", failure.ID, record.GiveUpBound, "the read of the Dispatch event failed",
			readBackNow.Add(-time.Minute))
		if err == nil && !gaveUp {
			err = errors.New("it had no open failure to give up")
		}
		return err
	}); err != nil {
		r.t.Fatalf("give up message %d: %v", seq, err)
	}
	return given
}

// replay replays give-up id through the rig's spec, pool and handler, as the operator's replay
// does.
func (r *readBack) replay(id int64) ReplayedGiveUp {
	r.t.Helper()
	giveUps, err := NewGiveUps(Records{Pool: r.pool, Spec: r.run.spec, Repositories: func() []ghrepo.Repository { return capturedRepositories }}, r.facts)
	if err != nil {
		r.t.Fatalf("NewGiveUps: %v", err)
	}
	answer, err := giveUps.Replay(context.Background(), record.IntakeSelector{ID: id}, "operator")
	if err != nil {
		r.t.Fatalf("replay give-up %d: %v", id, err)
	}
	if len(answer.Replayed) != 1 {
		r.t.Fatalf("the replay of give-up %d answered %+v, want that one record", id, answer)
	}
	return answer.Replayed[0]
}

// processed is how many facts processed_events holds, and how many of source dispatch's eventID.
func (r *readBack) processed(eventID string) (all, these int) {
	r.t.Helper()
	return processedFacts(r.t, r.raw, "dispatch", eventID)
}

// lines is each line the rig's durable wrote, as slog's JSON handler wrote its fields.
func (r *readBack) lines() []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(r.logs.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			r.t.Fatalf("read the durable's line %q: %v", line, err)
		}
		lines = append(lines, fields)
	}
	return lines
}

// linesSaying is each line of the rig's durable whose message is msg.
func (r *readBack) linesSaying(msg string) []map[string]any {
	r.t.Helper()
	var saying []map[string]any
	for _, line := range r.lines() {
		if line["msg"] == msg {
			saying = append(saying, line)
		}
	}
	return saying
}

// notStoredWant is what the line of a dropped Dispatch fact (DispatchEventNotStoredLine) names: the
// subject the fact came on and its envelope's event id, and, for a fact whose read showed that
// Dispatch stores no event of the id (read), the subject's issue, the sequence the delivered
// payload claims and Dispatch's answer.
type notStoredWant struct {
	subject, eventID string
	read             bool
	issue            string
	seq              int64
}

// requireNotStoredLine fails t unless the rig's durable wrote exactly one
// DispatchEventNotStoredLine, at WARN, naming what want names.
func (r *readBack) requireNotStoredLine(t *testing.T, want notStoredWant) {
	t.Helper()
	lines := r.linesSaying(DispatchEventNotStoredLine)
	if len(lines) != 1 {
		t.Errorf("%d lines say %q, want one at WARN for %s on %s; the durable's lines:\n%s", len(lines), DispatchEventNotStoredLine,
			want.eventID, want.subject, r.logs.String())
		return
	}
	line := lines[0]
	fields := map[string]string{"level": "WARN", "subject": want.subject, "event_id": want.eventID}
	if want.read {
		fields["issue"], fields["seq"] = want.issue, strconv.FormatInt(want.seq, 10)
	}
	for key, value := range fields {
		if got := fmt.Sprint(line[key]); got != value {
			t.Errorf("the line of the dropped fact says %s=%s, want %s: %v", key, got, value, line)
		}
	}
	if answer, _ := line["dispatch_answer"].(string); want.read && strings.TrimSpace(answer) == "" {
		t.Errorf("the line of the dropped fact names no dispatch_answer, the answer of the read that showed the event missing: %v", line)
	}
}

// requireNoNotStoredLine fails t when the rig's durable wrote a DispatchEventNotStoredLine.
func (r *readBack) requireNoNotStoredLine(t *testing.T) {
	t.Helper()
	if lines := r.linesSaying(DispatchEventNotStoredLine); len(lines) != 0 {
		t.Errorf("%d lines say %q, want none: %v", len(lines), DispatchEventNotStoredLine, lines)
	}
}

// requireReads fails t unless the reader of Dispatch's events was asked want, in that order, and
// nothing else.
func (r *readBack) requireReads(t *testing.T, want ...feedRead) {
	t.Helper()
	if got := r.feed.reads(); !reflect.DeepEqual(got, want) {
		t.Errorf("the reader of Dispatch's events was asked %v, want %v", got, want)
	}
}

// requireNothingHandled fails t when the handler was handed a fact, to read or to apply.
func (r *readBack) requireNothingHandled(t *testing.T) {
	t.Helper()
	if read, applied := r.facts.handed(); len(read) != 0 || len(applied) != 0 {
		t.Errorf("the handler's ReadFact was handed %+v and its Apply %+v, want neither called", read, applied)
	}
}

// requireApplied fails t unless the handler read and applied want, once each, and nothing else.
func (r *readBack) requireApplied(t *testing.T, want Fact) {
	t.Helper()
	read, applied := r.facts.handed()
	if len(applied) != 1 || !reflect.DeepEqual(applied[0], want) {
		t.Errorf("the handler applied %+v, want once %+v", applied, want)
	}
	if len(read) != 1 {
		t.Errorf("the handler's ReadFact was handed %+v, want the applied fact once", read)
	}
}

// requireNothingPrepared fails t when a preparer ran.
func (r *readBack) requireNothingPrepared(t *testing.T) {
	t.Helper()
	if prepared := r.feed.prepared(); len(prepared) != 0 {
		t.Errorf("the preparers ran %v, want neither run", prepared)
	}
}

// requireNotProcessed fails t when processed_events holds a fact.
func (r *readBack) requireNotProcessed(t *testing.T) {
	t.Helper()
	if all, _ := r.processed(""); all != 0 {
		t.Errorf("processed_events holds %d facts, want none", all)
	}
}

// requireProcessedOnce fails t unless processed_events holds source dispatch's eventID once, and
// no other fact.
func (r *readBack) requireProcessedOnce(t *testing.T, eventID string) {
	t.Helper()
	if all, these := r.processed(eventID); all != 1 || these != 1 {
		t.Errorf("processed_events holds %d facts, %d of them dispatch/%s, want that one fact once", all, these, eventID)
	}
}

// requirePreparedWith fails t unless the preparer of fact's type, and no other, was handed fact
// once: PrepareRepository an issue fact, PrepareArtifact a review, version or digest fact,
// PrepareForceStart a Force start request, and none any other fact.
func (r *readBack) requirePreparedWith(t *testing.T, fact Fact) {
	t.Helper()
	var want []feedStep
	switch fact.(type) {
	case DispatchIssue:
		want = []feedStep{{preparer: "PrepareRepository", fact: fact}}
	case DispatchArtifact:
		want = []feedStep{{preparer: "PrepareArtifact", fact: fact}}
	case ForceStart:
		want = []feedStep{{preparer: "PrepareForceStart", fact: fact}}
	}
	if got := r.feed.prepared(); !reflect.DeepEqual(got, want) {
		t.Errorf("the preparers were handed %v, want %v", got, want)
	}
}

// factField is fact's field at path, its names joined by dots (Mark.Seq).
func factField(t *testing.T, fact Fact, path string) any {
	t.Helper()
	value := reflect.ValueOf(fact)
	for name := range strings.SplitSeq(path, ".") {
		if value.Kind() != reflect.Struct {
			t.Fatalf("%T has no field %s", fact, path)
		}
		if value = value.FieldByName(name); !value.IsValid() {
			t.Fatalf("%T has no field %s", fact, path)
		}
	}
	return value.Interface()
}

// requireAsked fails t unless d asked JetStream for acks acknowledgements, terms terminations and
// naks naks.
func requireAsked(t *testing.T, d *fakeDelivery, acks, terms, naks int) {
	t.Helper()
	gotAcks, gotTerms, gotNaks := d.asked()
	if gotAcks != acks || gotTerms != terms || len(gotNaks) != naks {
		t.Errorf("the delivery asked JetStream for %d acknowledgements, %d terminations and naks %v, want %d, %d and %d naks",
			gotAcks, gotTerms, gotNaks, acks, terms, naks)
	}
}

// readBackDir holds the captured pairs of the read-back (its README names each file).
const readBackDir = "testdata/dispatch-readback"

// capturedPair is one Dispatch event as the read-back meets it: the envelope off the bus, the
// subject it came on (its topic: the key alone, the form Dispatch's publisher writes), and the
// event Dispatch's feed answered for the envelope's id, with that event's issue key, id and
// sequence.
type capturedPair struct {
	subject  string
	envelope []byte
	event    []byte
	key      string
	id       int64
	seq      int64
}

// eventID is the envelope's event_id, the id the fact is recorded under.
func (p capturedPair) eventID() string { return fmt.Sprintf("dispatch-%d", p.id) }

// asked is the read of the pair's event by its issue key and id.
func (p capturedPair) asked() feedRead { return feedRead{p.key, p.id} }

// readBackPair is the captured pair variant of testdata/dispatch-readback: <variant>.envelope.json
// and <variant>.ids.json, whose answer holds exactly the one event the envelope's event_id names.
func readBackPair(t *testing.T, variant string) capturedPair {
	t.Helper()
	envelope := readBackCapture(t, variant+".envelope.json")
	answer := readBackCapture(t, variant+".ids.json")
	var events []json.RawMessage
	if err := json.Unmarshal(answer, &events); err != nil || len(events) != 1 {
		t.Fatalf("the captured feed answer of %s is %s (%v), want one event", variant, answer, err)
	}
	pair := pairOf(t, events[0], envelope)
	var head struct {
		EventID string `json:"event_id"`
		Topic   string `json:"topic"`
	}
	if err := json.Unmarshal(envelope, &head); err != nil || head.EventID != pair.eventID() {
		t.Fatalf("the captured envelope of %s names event %q (%v), want %s, the feed's event", variant, head.EventID, err, pair.eventID())
	}
	pair.subject = head.Topic
	return pair
}

// digestPair is a pair of the read-back that is no capture (checkStatePair is the other): no
// Dispatch at the head writes artifact.digest, so its event is packages/contracts' hash-gate
// fixture in the event's envelope (hashGateEvent), event 9041 of ACME-7 at sequence 41, and the
// Envoy envelope carries that event on the subject Dispatch's publisher would name it by.
func digestPair(t *testing.T) capturedPair {
	t.Helper()
	const subject = "notifications.dispatch.issue.ACME-7.artifact.digest"
	event := hashGateEvent(t, "artifact-digest.json", 41, "2026-11-27T18:00:01.5Z", dispatch.Actor{Kind: "system", ID: "digest-fill"})
	envelope := editedJSON(t, envelopeJSON(t, "dispatch-9041", "dispatch", string(event)), func(fields map[string]any) {
		fields["topic"] = subject
	})
	pair := pairOf(t, event, envelope)
	pair.subject = subject
	return pair
}

// checkStatePair is the other pair of the read-back that is no capture: no Dispatch of this source
// writes check.state_changed, so its event is the check form of packages/contracts'
// check-state-changed fixture in the event's envelope (checkStateEvent), event 941 of ACME-1 at
// sequence 41, and the Envoy envelope carries that event on the subject Dispatch's publisher would
// name it by, in the shape digestPair's has.
func checkStatePair(t *testing.T) capturedPair {
	t.Helper()
	const subject = "notifications.dispatch.issue.ACME-1.check.state_changed"
	fixture := readCheckStateChangedFixture(t)
	event := checkStateEvent(t, fixture, "ACME-1", 41, fixture.CheckForm)
	envelope := editedJSON(t, envelopeJSON(t, "dispatch-941", "dispatch", string(event)), func(fields map[string]any) {
		fields["topic"] = subject
	})
	pair := pairOf(t, event, envelope)
	pair.subject = subject
	return pair
}

// forceStartPair is a pair of the read-back built from the authorized request Dispatch's Force
// start route stores (model.ForceStartRequest) in its issue.force_start_requested event, event 951
// of ACME-1 at sequence 41, and the Envoy envelope carries that event on the subject Dispatch's
// publisher would name it by, in the shape digestPair's has. The daemon decodes only the request's
// id and the event's sequence; the request itself is read again by its id before it applies
// (PrepareForceStart).
func forceStartPair(t *testing.T) capturedPair {
	t.Helper()
	const subject = "notifications.dispatch.issue.ACME-1.issue.force_start_requested"
	event, err := json.Marshal(map[string]any{
		"id": 951, "issue_key": "ACME-1", "seq": 41, "notify": true, "type": "issue.force_start_requested",
		"created_at": "2026-12-08T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "owner@example.test"},
		"payload": map[string]any{
			"request_id": "b812db76-195c-432d-a076-389a9ce25b14", "project": "ACME", "issue": "ACME-1", "last_seq": 41,
			"labels": []string{"legion"}, "actor": map[string]any{"kind": "user", "id": "owner@example.test"},
			"credential_kind": "cookie", "scopes": []string{"force-start"},
			"created_at": "2026-12-08T12:00:00Z", "deadline": "2026-12-08T12:01:00Z",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	envelope := editedJSON(t, envelopeJSON(t, "dispatch-951", "dispatch", string(event)), func(fields map[string]any) {
		fields["topic"] = subject
	})
	pair := pairOf(t, event, envelope)
	pair.subject = subject
	return pair
}

// pairOf is event, as Dispatch's feed answers it, and envelope, with the event's issue key, id and
// sequence.
func pairOf(t *testing.T, event, envelope []byte) capturedPair {
	t.Helper()
	var head struct {
		ID       int64  `json:"id"`
		IssueKey string `json:"issue_key"`
		Seq      int64  `json:"seq"`
	}
	if err := json.Unmarshal(event, &head); err != nil || head.ID <= 0 || head.IssueKey == "" {
		t.Fatalf("the feed's event %s names id %d of %q (%v), want an event of an issue", event, head.ID, head.IssueKey, err)
	}
	return capturedPair{envelope: envelope, event: event, key: head.IssueKey, id: head.ID, seq: head.Seq}
}

// editedJSON is raw, a JSON object, with edit made on its fields; numbers keep their text.
func editedJSON(t *testing.T, raw []byte, edit func(fields map[string]any)) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		t.Fatalf("read %s: %v", raw, err)
	}
	edit(fields)
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("write the edited %s: %v", raw, err)
	}
	return out
}

// editedEnvelope is envelope with edit made on the fields of the event its payload carries.
func editedEnvelope(t *testing.T, envelope []byte, edit func(event map[string]any)) []byte {
	t.Helper()
	return editedJSON(t, envelope, func(fields map[string]any) {
		payload, ok := fields["payload"].(string)
		if !ok {
			t.Fatalf("the envelope %s carries no payload string", envelope)
		}
		fields["payload"] = string(editedJSON(t, []byte(payload), edit))
	})
}

// object is fields[key], a JSON object, for an edit to change.
func object(t *testing.T, fields map[string]any, key string) map[string]any {
	t.Helper()
	inner, ok := fields[key].(map[string]any)
	if !ok {
		t.Fatalf("the event holds %s = %v, want an object", key, fields[key])
	}
	return inner
}

// sessionActor is the actor of session id as Dispatch writes it.
func sessionActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

// decodedEnvelope is the fact the live decoder reads from envelope on subject, for project ACME.
func decodedEnvelope(t *testing.T, subject string, envelope []byte) Fact {
	t.Helper()
	decoded, err := decodeMessage(subject, "ACME", capturedRepositories, nil, envelope, nil)
	if err != nil {
		t.Fatalf("decode the envelope on %s: %v", subject, err)
	}
	return decoded.Fact
}

// decodedEvent is the fact the decoder reads from event of issue key as Dispatch's feed answers it
// (DecodeDispatchEvent), for project ACME.
func decodedEvent(t *testing.T, key string, event []byte) Fact {
	t.Helper()
	fact, _, err := DecodeDispatchEvent("ACME", key, event)
	if err != nil {
		t.Fatalf("decode the feed's event of %s: %v", key, err)
	}
	return fact
}
