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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

var readBackNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

var readBackStored = readBackNow.Add(-time.Minute)

var readBackConsumer = dispatchConsumerName("ACME")

const otherSession = "00000000-0000-7000-8000-000000000009"

type feedRead struct {
	key string
	id  int64
}

func (r feedRead) String() string { return fmt.Sprintf("%s/%d", r.key, r.id) }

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

func (f *dispatchFeed) store(key string, id int64, event []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events[feedRead{key, id}] = json.RawMessage(bytes.Clone(event))
}

func (f *dispatchFeed) published(t *testing.T, event string) []byte {
	t.Helper()
	pair := pairOf(t, []byte(event), nil)
	f.store(pair.key, pair.id, pair.event)
	return envelopeJSON(t, pair.eventID(), "dispatch", event)
}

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

func (f *dispatchFeed) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failure = err
}

func (f *dispatchFeed) answer() { f.fail(nil) }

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

func (f *dispatchFeed) log() []feedStep {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]feedStep(nil), f.steps...)
}

func (f *dispatchFeed) reads() []feedRead {
	var reads []feedRead
	for _, step := range f.log() {
		if step.read != nil {
			reads = append(reads, *step.read)
		}
	}
	return reads
}

func (f *dispatchFeed) prepared() []feedStep {
	var prepared []feedStep
	for _, step := range f.log() {
		if step.read == nil {
			prepared = append(prepared, step)
		}
	}
	return prepared
}

func (f *dispatchFeed) spec(logs *lockedBuffer) ConsumerSpec {
	return ConsumerSpec{Project: "ACME", NakDelay: time.Second,
		Logger: slog.New(slog.NewJSONHandler(logs, nil)), Clock: clocktest.New(readBackNow),
		ReadDispatchEvent: f.read, ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(nil, "the read-back rig"),
		PrepareRepository: f.prepareRepository, PrepareArtifact: f.prepareArtifact}
}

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

func (h *factsHandler) handed() (read, applied []Fact) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Fact(nil), h.read...), append([]Fact(nil), h.applied...)
}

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

func (p *refusingClearPool) Project() string { return pg.ProjectOf(p.TxPool) }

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
		run: consumerRun{spec: spec, pool: pool, maxAge: notificationStreamMaxAge, names: &issueNames{},
			remade: &remadeFailures{}}}
}

func (r *readBack) message(subject string, data []byte, seq uint64, stored time.Time) *fakeDelivery {
	return newDelivery(r.t, dispatchConsumerName(r.run.spec.Project), subject, data, seq, stored)
}

func (r *readBack) deliver(d *fakeDelivery) *fakeDelivery {
	consumeDelivery(context.Background(), d, r.run, r.facts)
	return d
}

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

type ackWatch struct {
	*fakeDelivery
	onAck func()
}

func (d *ackWatch) Ack() error {
	d.onAck()
	return d.fakeDelivery.Ack()
}

func (r *readBack) seedFailure(subject string, data []byte, seq uint64, eventID string) {
	r.t.Helper()
	seedFailure(r.t, r.raw, record.IntakeMessage{Project: "ACME", Consumer: readBackConsumer, Subject: subject, StreamSeq: seq,
		StoredAt: readBackStored, Payload: data, EventSource: "dispatch", EventID: eventID}, 1, 1, readBackNow.Add(-30*time.Second))
}

func (r *readBack) openFailure(seq uint64) (record.IntakeFailure, bool) {
	r.t.Helper()
	return intakeRecordOf(r.t, r.raw, readBackConsumer, seq)
}

func (r *readBack) givenUp(subject string, data []byte, seq uint64) record.IntakeFailure {
	r.t.Helper()
	decoded, err := decodeMessage(subject, "ACME", data, nil)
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

func (r *readBack) replay(id int64) ReplayedGiveUp {
	r.t.Helper()
	giveUps, err := NewGiveUps(Records{Pool: r.pool, Spec: r.run.spec}, r.facts)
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

func (r *readBack) processed(eventID string) (all, these int) {
	r.t.Helper()
	return processedFacts(r.t, r.raw, "dispatch", eventID)
}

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

type notStoredWant struct {
	subject, eventID string
	read             bool
	issue            string
	seq              int64
}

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

func (r *readBack) requireNoNotStoredLine(t *testing.T) {
	t.Helper()
	if lines := r.linesSaying(DispatchEventNotStoredLine); len(lines) != 0 {
		t.Errorf("%d lines say %q, want none: %v", len(lines), DispatchEventNotStoredLine, lines)
	}
}

func (r *readBack) requireReads(t *testing.T, want ...feedRead) {
	t.Helper()
	if got := r.feed.reads(); !reflect.DeepEqual(got, want) {
		t.Errorf("the reader of Dispatch's events was asked %v, want %v", got, want)
	}
}

func (r *readBack) requireNothingHandled(t *testing.T) {
	t.Helper()
	if read, applied := r.facts.handed(); len(read) != 0 || len(applied) != 0 {
		t.Errorf("the handler's ReadFact was handed %+v and its Apply %+v, want neither called", read, applied)
	}
}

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

func (r *readBack) requireNothingPrepared(t *testing.T) {
	t.Helper()
	if prepared := r.feed.prepared(); len(prepared) != 0 {
		t.Errorf("the preparers ran %v, want neither run", prepared)
	}
}

func (r *readBack) requireNotProcessed(t *testing.T) {
	t.Helper()
	if all, _ := r.processed(""); all != 0 {
		t.Errorf("processed_events holds %d facts, want none", all)
	}
}

func (r *readBack) requireProcessedOnce(t *testing.T, eventID string) {
	t.Helper()
	if all, these := r.processed(eventID); all != 1 || these != 1 {
		t.Errorf("processed_events holds %d facts, %d of them dispatch/%s, want that one fact once", all, these, eventID)
	}
}

func (r *readBack) requirePreparedWith(t *testing.T, fact Fact) {
	t.Helper()
	var want []feedStep
	switch fact.(type) {
	case DispatchIssue:
		want = []feedStep{{preparer: "PrepareRepository", fact: fact}}
	case DispatchArtifact:
		want = []feedStep{{preparer: "PrepareArtifact", fact: fact}}
	}
	if got := r.feed.prepared(); !reflect.DeepEqual(got, want) {
		t.Errorf("the preparers were handed %v, want %v", got, want)
	}
}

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

func requireAsked(t *testing.T, d *fakeDelivery, acks, terms, naks int) {
	t.Helper()
	gotAcks, gotTerms, gotNaks := d.asked()
	if gotAcks != acks || gotTerms != terms || len(gotNaks) != naks {
		t.Errorf("the delivery asked JetStream for %d acknowledgements, %d terminations and naks %v, want %d, %d and %d naks",
			gotAcks, gotTerms, gotNaks, acks, terms, naks)
	}
}

const readBackDir = "testdata/dispatch-readback"

type capturedPair struct {
	subject  string
	envelope []byte
	event    []byte
	key      string
	id       int64
	seq      int64
}

func (p capturedPair) eventID() string { return fmt.Sprintf("dispatch-%d", p.id) }

func (p capturedPair) asked() feedRead { return feedRead{p.key, p.id} }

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

func testReportPair(t *testing.T) capturedPair {
	t.Helper()
	const subject = "notifications.dispatch.issue.ACME-1.test_report.recorded"
	event := dispatchEventJSON(t, "test_report.recorded", map[string]any{
		"kind": "system", "id": "dispatch-test-reports",
	}, map[string]any{
		"report_id": 4, "repository": "acme/widgets", "commit": "1111111111111111111111111111111111111111",
		"run_id": 720, "run_attempt": 2, "run_kind": "main",
	})
	event = editedJSON(t, event, func(fields map[string]any) {
		fields["issue_key"] = "ACME-1"
	})
	pair := pairOf(t, event, nil)
	pair.envelope = editedJSON(t, envelopeJSON(t, pair.eventID(), "dispatch", string(event)), func(fields map[string]any) {
		fields["topic"] = subject
	})
	pair.subject = subject
	return pair
}

func agentReportPair(t *testing.T) capturedPair {
	t.Helper()
	const subject = "notifications.dispatch.issue.ACME-1.workflow.report.accepted"
	pair := checkStatePair(t)
	event := editedJSON(t, pair.event, func(event map[string]any) {
		event["type"] = "workflow.report.accepted"
		event["payload"] = map[string]any{
			"run":     "00000000-0000-4000-8000-0000000000aa",
			"receipt": "00000000-0000-4000-8000-0000000000bb",
		}
	})
	envelope := editedJSON(t, envelopeJSON(t, pair.eventID(), "dispatch", string(event)), func(fields map[string]any) {
		fields["topic"] = subject
	})
	pair = pairOf(t, event, envelope)
	pair.subject = subject
	return pair
}

func supersessionPair(t *testing.T) capturedPair {
	t.Helper()
	const subject = "notifications.dispatch.issue.ACME-1.result.superseded"
	previous := readBackPair(t, "result-retracted")
	event := editedJSON(t, previous.event, func(fields map[string]any) {
		source := object(t, fields, "payload")
		fields["type"] = "result.superseded"
		fields["payload"] = map[string]any{
			"result_id": source["result_id"], "check_block_id": source["check_block_id"], "commit_sha": source["commit_sha"],
			"supersedes": "00000000-0000-4000-8000-0000000000d1",
		}
	})
	envelope := editedJSON(t, envelopeJSON(t, previous.eventID(), "dispatch", string(event)), func(fields map[string]any) {
		fields["topic"] = subject
	})
	pair := pairOf(t, event, envelope)
	pair.subject = subject
	return pair
}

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

func object(t *testing.T, fields map[string]any, key string) map[string]any {
	t.Helper()
	inner, ok := fields[key].(map[string]any)
	if !ok {
		t.Fatalf("the event holds %s = %v, want an object", key, fields[key])
	}
	return inner
}

func sessionActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func decodedEnvelope(t *testing.T, subject string, envelope []byte) Fact {
	t.Helper()
	decoded, err := decodeMessage(subject, "ACME", envelope, nil)
	if err != nil {
		t.Fatalf("decode the envelope on %s: %v", subject, err)
	}
	return decoded.Fact
}

func decodedEvent(t *testing.T, key string, event []byte) Fact {
	t.Helper()
	fact, _, err := DecodeDispatchEvent("ACME", key, event)
	if err != nil {
		t.Fatalf("decode the feed's event of %s: %v", key, err)
	}
	return fact
}
