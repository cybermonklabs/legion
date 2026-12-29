package intake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestClearingAnIntakeFailureCountsAsSupervision(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t)).(*store.Pool)
	remade := &remadeFailures{seqs: map[remadeFailure]struct{}{{consumer: "consumer", seq: 1}: {}}}
	run := consumerRun{pool: pool, spec: ConsumerSpec{Project: "CAPTURE", Logger: slog.Default()}, remade: remade}
	metadata := &jetstream.MsgMetadata{Consumer: "consumer", Sequence: jetstream.SequencePair{Stream: 1}, Timestamp: time.Now()}
	before := pool.PG().ClassCounts()
	run.cleared(context.Background(), metadata)
	after := pool.PG().ClassCounts()
	if remade.has("consumer", 1) {
		t.Fatal("the completed clear did not forget the failure")
	}
	supervise := after[pg.ClassSupervise].Wait.Count - before[pg.ClassSupervise].Wait.Count
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	if supervise != 1 || facts != 0 {
		t.Fatalf("intake failure clear acquisitions: supervise=%d facts=%d, want 1 and 0", supervise, facts)
	}
}

type fakeDelivery struct {
	unexpectedMessage
	subject   string
	data      []byte
	headers   nats.Header
	metadata  jetstream.MsgMetadata
	termFails int
	onTerm    func()

	mu    sync.Mutex
	acks  int
	terms int
	naks  []time.Duration
}

var _ jetstream.Msg = (*fakeDelivery)(nil)

func newDelivery(t testing.TB, consumer, subject string, data []byte, seq uint64, stored time.Time) *fakeDelivery {
	return &fakeDelivery{unexpectedMessage: unexpectedMessage{t: t}, subject: subject, data: data, metadata: jetstream.MsgMetadata{
		Sequence: jetstream.SequencePair{Stream: seq, Consumer: seq}, NumDelivered: 1, Consumer: consumer,
		Stream: notificationStream, Timestamp: stored,
	}}
}

func (d *fakeDelivery) deliveredAgain(n uint64) *fakeDelivery {
	again := &fakeDelivery{unexpectedMessage: d.unexpectedMessage, subject: d.subject, data: d.data, headers: d.headers,
		metadata: d.metadata, onTerm: d.onTerm}
	again.metadata.NumDelivered = n
	again.metadata.Sequence.Consumer = d.metadata.Sequence.Consumer + n - d.metadata.NumDelivered
	return again
}

func (d *fakeDelivery) Metadata() (*jetstream.MsgMetadata, error) {
	metadata := d.metadata
	return &metadata, nil
}
func (d *fakeDelivery) Subject() string      { return d.subject }
func (d *fakeDelivery) Data() []byte         { return d.data }
func (d *fakeDelivery) Headers() nats.Header { return d.headers }
func (d *fakeDelivery) InProgress() error    { return nil }

func (d *fakeDelivery) Ack() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.acks++
	return nil
}

func (d *fakeDelivery) NakWithDelay(delay time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.naks = append(d.naks, delay)
	return nil
}

func (d *fakeDelivery) Term() error {
	if d.onTerm != nil {
		d.onTerm()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.termFails > 0 {
		d.termFails--
		return errors.New("the test's NATS connection is closed")
	}
	d.terms++
	return nil
}

func (d *fakeDelivery) asked() (acks, terms int, naks []time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.acks, d.terms, append([]time.Duration(nil), d.naks...)
}

func consumeDelivery(ctx context.Context, d *fakeDelivery, run consumerRun, handlers ...Handler) bool {
	metadata, _ := d.Metadata()
	return consumeMessage(ctx, d, metadata, run, handlers)
}

func productionRun(t *testing.T, pool store.TxPool, logs *lockedBuffer, clock Clock) consumerRun {
	t.Helper()
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), Clock: clock, ReadDispatchEvent: readCapturedEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the production run")})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	return consumerRun{spec: spec, pool: testpg.ForProject(pool), maxAge: notificationStreamMaxAge, names: &issueNames{},
		remade: &remadeFailures{}}
}

const notificationStreamMaxAge = 72 * time.Hour

func TestTheNakDelayDoublesFromNakDelayToItsCap(t *testing.T) {
	t.Parallel()
	production, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", NakDelay: time.Second,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the nak delay's spec"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the nak delay's spec")})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	if production.NakDelayCap != 5*time.Minute {
		t.Fatalf("the cap a spec that sets none gets = %s, want 5m", production.NakDelayCap)
	}
	short := ConsumerSpec{NakDelay: 20 * time.Millisecond, NakDelayCap: 160 * time.Millisecond,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the nak delay's spec"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the nak delay's spec")}
	for _, row := range []struct {
		spec      ConsumerSpec
		delivered uint64
		want      time.Duration
	}{
		{production, 0, 5 * time.Minute},
		{production, 1, time.Second},
		{production, 2, 2 * time.Second},
		{production, 3, 4 * time.Second},
		{production, 4, 8 * time.Second},
		{production, 5, 16 * time.Second},
		{production, 6, 32 * time.Second},
		{production, 7, 64 * time.Second},
		{production, 8, 128 * time.Second},
		{production, 9, 256 * time.Second},
		{production, 10, 5 * time.Minute},
		{production, 11, 5 * time.Minute},
		{production, 12, 5 * time.Minute},
		{production, 35, 5 * time.Minute},
		{production, 40, 5 * time.Minute},
		{production, 10_000, 5 * time.Minute},
		{short, 0, 160 * time.Millisecond},
		{short, 1, 20 * time.Millisecond},
		{short, 2, 40 * time.Millisecond},
		{short, 3, 80 * time.Millisecond},
		{short, 4, 160 * time.Millisecond},
		{short, 5, 160 * time.Millisecond},
		{short, 12, 160 * time.Millisecond},
		{short, 35, 160 * time.Millisecond},
		{short, 40, 160 * time.Millisecond},
		{short, 10_000, 160 * time.Millisecond},
	} {
		if got := nakDelay(row.delivered, row.spec); got != row.want {
			t.Errorf("nakDelay(%d) at NakDelay %s and cap %s = %s, want %s", row.delivered, row.spec.NakDelay, row.spec.NakDelayCap, got, row.want)
		}
	}
}

func seedFailure(t *testing.T, pool *pgxpool.Pool, message record.IntakeMessage, ended int, delivered uint64, first time.Time) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := records.NoteFailure(ctx, tx, message, ended, "an earlier failure", first); err != nil {
			return err
		}
		if int(delivered) > ended {
			_, err := records.NoteRedelivery(ctx, tx, message, int(delivered), first.Add(time.Minute))
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the open failure of message %d: %v", message.StreamSeq, err)
	}
}

func envelopeWithID(t *testing.T, data []byte, id string) []byte {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("read the envelope: %v", err)
	}
	envelope["event_id"], envelope["dedupe_key"] = id, id
	out, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("write the envelope: %v", err)
	}
	return out
}

func boundRun(t *testing.T, pool store.TxPool, logs *lockedBuffer, clock Clock) consumerRun {
	t.Helper()
	run := productionRun(t, pool, logs, clock)
	run.spec.GiveUpDeliveries, run.spec.GiveUpAfter = 1, 0
	return run
}

func failingHandler(calls *int) Handler {
	return handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		*calls++
		return Result{}, errAlwaysFails
	})
}

func registerCaptureController(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ($1, $2, 1, 'ses-controller', $3, now())`, token, []byte("capability"), []byte("secret")); err != nil {
		t.Fatalf("register CAPTURE's controller: %v", err)
	}
}

func giveUpNotices(t *testing.T, pool *pgxpool.Pool) (notices, count int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select count(*), coalesce(max((payload->>'count')::int), 0) from outbox
		where kind = $1 and payload->>'kind' = $2`, string(record.OutboxKindControllerNotice), string(record.IntakeGaveUpNotice)).
		Scan(&notices, &count); err != nil {
		t.Fatalf("read the intake-gave-up notices: %v", err)
	}
	return notices, count
}

func TestAMessageWhoseSubjectOrEventIDIsNoStorableTextIsRecordedAndGivenUp(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		name, consumer, subject, event string
		noticeSubject, storedEvent     string
		reason                         record.IntakeGiveUpReason
	}{
		{name: "a malformed issue subject with NUL", consumer: dispatchConsumerName("CAPTURE"),
			subject:       "notifications.dispatch.issue.CAPTURE.CAPTURE-\x003.issue.updated",
			noticeSubject: "notifications.dispatch.issue.CAPTURE.CAPTURE-\uFFFD3.issue.updated", reason: record.GiveUpUndecodable},
		{name: "a malformed issue subject with invalid UTF-8", consumer: dispatchConsumerName("CAPTURE"),
			subject:       "notifications.dispatch.issue.CAPTURE.CAPTURE-\xff3.issue.updated",
			noticeSubject: "notifications.dispatch.issue.CAPTURE.CAPTURE-\uFFFD3.issue.updated", reason: record.GiveUpUndecodable},
		{name: "a listener wake whose event ID contains NUL", consumer: WakeConsumerName("CAPTURE"),
			subject: legionWakeSubject, event: "listener-\x00-report", storedEvent: "listener-\uFFFD-report",
			noticeSubject: legionWakeSubject, reason: record.GiveUpBound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			registerCaptureController(t, pool)
			clock := clocktest.New(now)
			run := productionRun(t, pool, &lockedBuffer{}, clock)
			seq := uint64(900 + i)
			body := capturedIssueUpdatedEnvelope(t)
			if tc.event != "" {
				body = envelopeWithID(t, nativeWakeEnvelope(t, "wake"), tc.event)
			}
			delivery := newDelivery(t, tc.consumer, tc.subject, body, seq, now.Add(-time.Minute))
			if _, ours, _ := taskIssueHint(run.spec.Project, delivery, nil); ours {
				t.Fatal("the fixture would take the owned-issue recovery path")
			}
			calls := 0
			consumeDelivery(t.Context(), delivery, run, failingHandler(&calls))
			if tc.event != "" {
				open, found := intakeRecordOf(t, pool, tc.consumer, seq)
				if !found || open.GivenUp() || open.EndedDelivery != 1 || open.EventID != tc.storedEvent || calls != 1 {
					t.Fatalf("first wake failure = %+v, found=%t, handler calls=%d, want one open failure with a storable event ID", open, found, calls)
				}
				clock.Advance(time.Hour)
				delivery = delivery.deliveredAgain(uint64(run.spec.GiveUpDeliveries))
				consumeDelivery(t.Context(), delivery, run, failingHandler(&calls))
			}
			if acks, terms, naks := delivery.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
				t.Fatalf("the deciding delivery asked for %d acknowledgements, %d terms, and naks %v, want one term", acks, terms, naks)
			}
			failure, found := intakeRecordOf(t, pool, tc.consumer, seq)
			if !found || failure.GiveUpReason != tc.reason || failure.Subject != tc.subject || failure.EventID != tc.storedEvent {
				t.Fatalf("failure = %+v, found=%t, want %s with raw subject %q and stored event ID %q",
					failure, found, tc.reason, tc.subject, tc.storedEvent)
			}
			var notices int
			var subject string
			if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->'giveUps'->0->>'subject'), '') from outbox
				where kind = $1 and payload->>'kind' = $2`, string(record.OutboxKindControllerNotice), string(record.IntakeGaveUpNotice)).
				Scan(&notices, &subject); err != nil || notices != 1 || subject != tc.noticeSubject {
				t.Fatalf("give-up notices = %d naming %q, error %v, want one naming %q", notices, subject, err, tc.noticeSubject)
			}
		})
	}
}

func TestTheGiveUpRule(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		delivered uint64
		ended     int
		failedAgo time.Duration
		retry     time.Duration
		stop      bool
		succeed   bool
		reason    record.IntakeGiveUpReason
	}{
		{name: "too few deliveries", delivered: 20, ended: 19, failedAgo: 2 * time.Hour},
		{name: "too little time", delivered: 21, ended: 20, failedAgo: 59 * time.Minute},
		{name: "both bounds reached", delivered: 21, ended: 20, failedAgo: time.Hour, reason: record.GiveUpBound},
		{name: "the previous delivery timed out before the age bound", delivered: 22, ended: 20, failedAgo: 30 * time.Minute, succeed: true},
		{name: "the previous delivery timed out below the count", delivered: 3, ended: 1, failedAgo: 2 * time.Hour, succeed: true},
		{name: "the requested retry outlives retention", delivered: 5, ended: 4, failedAgo: time.Minute, retry: 80 * time.Hour, reason: record.GiveUpRetention},
		{name: "shutdown keeps the earlier failure at the bound", delivered: 21, ended: 20, failedAgo: time.Hour, stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			consumer := WakeConsumerName(run.spec.Project)
			const seq, event = 100, "wake-give-up-bound"
			body := nativeWakeEnvelope(t, event)
			message := record.IntakeMessage{Project: run.spec.Project, Consumer: consumer, Subject: legionWakeSubject,
				StreamSeq: seq, StoredAt: now.Add(-tc.failedAgo), Payload: body, EventSource: "envoy", EventID: event}
			seedFailure(t, pool, message, tc.ended, tc.delivered-1, now.Add(-tc.failedAgo))
			delivery := newDelivery(t, consumer, message.Subject, body, seq, message.StoredAt).deliveredAgain(tc.delivered)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			consumeDelivery(ctx, delivery, run, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				calls++
				if tc.stop {
					cancel()
				}
				if tc.succeed {
					return Result{}, nil
				}
				if tc.retry != 0 {
					return Result{}, &RetryLater{After: tc.retry, Err: errAlwaysFails}
				}
				return Result{}, errAlwaysFails
			}))
			if calls != 1 {
				t.Fatalf("wake handler ran %d times, want once", calls)
			}
			failure, found := intakeRecordOf(t, pool, consumer, seq)
			acks, terms, naks := delivery.asked()
			switch {
			case tc.reason != "":
				if acks != 0 || terms != 1 || len(naks) != 0 || !found || failure.GiveUpReason != tc.reason || !failure.GivenUpAt.Equal(now) {
					t.Fatalf("the wake got acks=%d, terms=%d, naks=%v, failure=%+v (found=%t), want one term and %s recorded", acks, terms, naks, failure, found, tc.reason)
				}
			case tc.succeed:
				if acks != 1 || terms != 0 || len(naks) != 0 || found {
					t.Fatalf("the successful wake got acks=%d, terms=%d, naks=%v, failure=%+v (found=%t), want one ack and no failure", acks, terms, naks, failure, found)
				}
			default:
				ended := int(tc.delivered)
				if tc.stop {
					ended = tc.ended
				}
				if acks != 0 || terms != 0 || !slices.Equal(naks, []time.Duration{5 * time.Minute}) || !found ||
					failure.GivenUp() || failure.Deliveries != int(tc.delivered) ||
					failure.EndedDelivery != ended || !failure.FirstFailedAt.Equal(now.Add(-tc.failedAgo)) {
					t.Fatalf("the wake got acks=%d, terms=%d, naks=%v, failure=%+v (found=%t), want one capped nak and the failure ended at %d",
						acks, terms, naks, failure, found, ended)
				}
			}
		})
	}
}

func TestALongerRetryLaterWaitReplacesTheDoubledDelay(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := dispatchConsumerName("CAPTURE")
	captured := capturedIssueUpdatedEnvelope(t)
	feed := capturedFeed(t)
	for i, row := range []struct {
		name      string
		delivered uint64
		wait      time.Duration
		want      time.Duration
	}{
		{name: "a wait shorter than the doubled delay", delivered: 3, wait: time.Millisecond, want: 4 * time.Second},
		{name: "a wait longer than the doubled delay", delivered: 2, wait: 10 * time.Second, want: 10 * time.Second},
		{name: "a wait above the cap, kept whole", delivered: 12, wait: time.Hour, want: time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &lockedBuffer{}
			data := feed.renumbered(t, captured, int64(4200+i))
			delivery := newDelivery(t, consumer, "notifications.dispatch.issue.CAPTURE-3.issue.updated", data, uint64(200+i), now).deliveredAgain(row.delivered)
			run := productionRun(t, pool, logs, clocktest.New(now))
			run.spec.ReadDispatchEvent = feed.read
			consumeDelivery(context.Background(), delivery, run,
				handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
					return Result{}, &RetryLater{After: row.wait, Err: errors.New("GitHub's rate limit")}
				}))
			if acks, terms, naks := delivery.asked(); acks != 0 || terms != 0 || !slices.Equal(naks, []time.Duration{row.want}) {
				t.Fatalf("asked %d acks, %d terms and naks %v of JetStream, want one nak of %s", acks, terms, naks, row.want)
			}
			requireLogLine(t, logs, "level=WARN", "retryable intake processing failure", "retry_in="+row.want.String(),
				"delivered="+strconv.FormatUint(row.delivered, 10)+" ")
		})
	}
}

func TestTheTermFollowsTheCommittedRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := dispatchConsumerName("CAPTURE")
	captured := capturedIssueUpdatedEnvelope(t)
	feed := capturedFeed(t)
	for i, row := range []struct {
		name       string
		data       []byte
		production bool
		storedAgo  time.Duration
		stopFirst  bool
		reason     record.IntakeGiveUpReason
	}{
		{name: "a give-up at the bound", reason: record.GiveUpBound},
		{name: "a give-up before the handler, after a delivery that did not end", stopFirst: true, reason: record.GiveUpDidNotEnd},
		{name: "a give-up before the stream deletes the message", production: true, storedAgo: notificationStreamMaxAge - 30*time.Second,
			reason: record.GiveUpRetention},
		{name: "a message that does not decode", data: []byte(`{`), reason: record.GiveUpUndecodable},
	} {
		t.Run(row.name, func(t *testing.T) {
			seq := uint64(300 + i)
			data := row.data
			if data == nil {
				data = feed.renumbered(t, captured, int64(4300+i))
			}
			clock := clocktest.New(now)
			run := boundRun(t, pool, &lockedBuffer{}, clock)
			if row.production {
				run = productionRun(t, pool, &lockedBuffer{}, clock)
			}
			run.spec.ReadDispatchEvent = feed.read
			first := newDelivery(t, consumer, "notifications.dispatch.issue.CAPTURE-3.issue.updated", data, seq, now.Add(-row.storedAgo))
			delivery := first
			if row.stopFirst {
				ctx, cancel := context.WithCancel(context.Background())
				consumeDelivery(ctx, first, run, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
					cancel()
					return Result{}, errors.New("the daemon stopped")
				}))
				delivery = first.deliveredAgain(2)
			}
			var committed bool
			var readErr error
			delivery.onTerm = func() { committed, readErr = committedGiveUp(context.Background(), pool, consumer, seq) }
			calls := 0
			consumeDelivery(context.Background(), delivery, run, failingHandler(&calls))
			if _, terms, _ := delivery.asked(); terms != 1 || readErr != nil || !committed {
				t.Fatalf("%d terminations, each finding a committed give-up: %t (%v); want one, after the commit", terms, committed, readErr)
			}
			if got, _ := intakeRecordOf(t, pool, consumer, seq); got.GiveUpReason != row.reason {
				t.Fatalf("the record = %+v, want it given up for %q", got, row.reason)
			}
		})
	}
}

func TestAMessageWhoseTermFailedComesBackAndIsTerminatedWithNoSecondRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := dispatchConsumerName("CAPTURE")
	run := boundRun(t, pool, &lockedBuffer{}, clocktest.New(now))
	calls := 0
	handler := failingHandler(&calls)
	first := newDelivery(t, consumer, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), 400, now.Add(-time.Minute))
	first.termFails = 1
	if consumeDelivery(context.Background(), first, run, handler) {
		t.Fatal("a delivery whose termination failed was reported handled")
	}
	records := intakeRecords(t, pool)
	if len(records) != 1 || !records[0].GivenUp() {
		t.Fatalf("intake_failures after the failed termination = %+v, want the one give-up", records)
	}
	given := records[0]
	if notices, count := giveUpNotices(t, pool); notices != 1 || count != 1 {
		t.Fatalf("the outbox holds %d intake-gave-up notices counting %d, want one counting 1", notices, count)
	}

	for _, delivery := range []struct {
		name  string
		again *fakeDelivery
		calls int
	}{
		{name: "the next delivery", again: first.deliveredAgain(2), calls: 1},
		{name: "a consumer made again at an older stored time", again: first.deliveredAgain(1), calls: 2},
	} {
		consumeDelivery(context.Background(), delivery.again, run, handler)
		if acks, terms, naks := delivery.again.asked(); acks != 0 || terms != 1 || len(naks) != 0 || calls != delivery.calls {
			t.Fatalf("%s: asked %d acks, %d terms and naks %v after %d handler calls, want it terminated after %d", delivery.name, acks, terms, naks, calls, delivery.calls)
		}
		if records := intakeRecords(t, pool); len(records) != 1 || !reflect.DeepEqual(records[0], given) {
			t.Fatalf("%s: intake_failures = %+v, want the one give-up as it was: %+v", delivery.name, records, given)
		}
		if notices, count := giveUpNotices(t, pool); notices != 1 || count != 1 {
			t.Fatalf("%s: the outbox holds %d intake-gave-up notices counting %d, want one counting 1", delivery.name, notices, count)
		}
	}
}

func TestWhileTheRecordCannotBeWrittenTheMessageIsNakedAndRecordedLater(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := dispatchConsumerName("CAPTURE")
	for _, row := range []struct {
		name string
		data []byte
	}{
		{name: "a decoded message whose handler fails", data: capturedIssueUpdatedEnvelope(t)},
		{name: "a message that does not decode", data: []byte(`{`)},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := migratedPool(t)
			pool := &failingRecordPool{TxPool: testpg.ForProject(raw)}
			pool.refuse.Store(true)
			run := boundRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			calls := 0
			first := newDelivery(t, consumer, "notifications.dispatch.issue.CAPTURE-3.issue.updated", row.data, 500, now.Add(-time.Minute))
			for delivered := uint64(1); delivered <= 2; delivered++ {
				delivery := first.deliveredAgain(delivered)
				consumeDelivery(context.Background(), delivery, run, failingHandler(&calls))
				if acks, terms, naks := delivery.asked(); acks != 0 || terms != 0 || !slices.Equal(naks, []time.Duration{nakDelay(delivered, run.spec)}) {
					t.Fatalf("delivery %d while the record is refused: asked %d acks, %d terms and naks %v, want one nak of %s",
						delivered, acks, terms, naks, nakDelay(delivered, run.spec))
				}
			}
			if pool.refused.Load() == 0 {
				t.Fatal("no statement on intake_failures was refused")
			}
			if records := intakeRecords(t, raw); len(records) != 0 {
				t.Fatalf("intake_failures while the record is refused = %+v, want none", records)
			}

			pool.refuse.Store(false)
			later := first.deliveredAgain(3)
			var committed bool
			var readErr error
			later.onTerm = func() { committed, readErr = committedGiveUp(context.Background(), raw, consumer, 500) }
			consumeDelivery(context.Background(), later, run, failingHandler(&calls))
			if _, terms, _ := later.asked(); terms != 1 || readErr != nil || !committed {
				t.Fatalf("the delivery after the refusal ended: %d terminations, finding a committed give-up: %t (%v); want it recorded, then terminated", terms, committed, readErr)
			}
		})
	}
}

func TestAGiveUpWhoseCommitFailsStillRecordsTheDeliverysFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := dispatchConsumerName("CAPTURE")
	raw := migratedPool(t)
	pool := &failingRecordPool{TxPool: testpg.ForProject(raw)}
	run := boundRun(t, pool, &lockedBuffer{}, clocktest.New(now))
	calls := 0
	first := newDelivery(t, consumer, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), 800, now.Add(-time.Minute))
	pool.refuseNextCommit.Store(true)
	consumeDelivery(context.Background(), first, run, failingHandler(&calls))
	if acks, terms, naks := first.asked(); acks != 0 || terms != 0 || !slices.Equal(naks, []time.Duration{nakDelay(1, run.spec)}) {
		t.Fatalf("the delivery whose give-up was refused: asked %d acks, %d terms and naks %v, want one nak of %s", acks, terms, naks, nakDelay(1, run.spec))
	}
	if refused := pool.commitsRefused.Load(); refused != 1 {
		t.Fatalf("%d commits were refused, want the give-up's alone", refused)
	}
	open, found := intakeRecordOf(t, raw, consumer, 800)
	if !found || open.GivenUp() || open.Deliveries != 1 || open.EndedDelivery != 1 || open.LastError != errAlwaysFails.Error() {
		t.Fatalf("the record after the refused give-up = %+v (found %t), want an open failure ended at delivery 1 with the handler's error", open, found)
	}

	again := first.deliveredAgain(2)
	consumeDelivery(context.Background(), again, run, failingHandler(&calls))
	if calls != 2 {
		t.Fatalf("the handler ran %d times, want it run at the next delivery too", calls)
	}
	given, _ := intakeRecordOf(t, raw, consumer, 800)
	if _, terms, _ := again.asked(); terms != 1 || given.GiveUpReason != record.GiveUpBound || given.LastError != errAlwaysFails.Error() {
		t.Fatalf("the next delivery made %d terminations and left %+v, want the message given up at the bound with the handler's error", terms, given)
	}
}

func TestAGiveUpIsLoggedOnceAtError(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	logs := &lockedBuffer{}
	run := boundRun(t, pool, logs, clocktest.New(now))
	long := strings.Repeat("the database refused the write; ", 100)
	first := newDelivery(t, dispatchConsumerName("CAPTURE"), "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t), 600, now.Add(-time.Minute))
	first.termFails = 1
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errors.New(long) })
	consumeDelivery(context.Background(), first, run, handler)
	consumeDelivery(context.Background(), first.deliveredAgain(2), run, handler)

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	var giveUps, wholes []string
	for _, line := range lines {
		switch {
		case strings.Contains(line, "intake: a message was given up"):
			giveUps = append(giveUps, line)
		case strings.Contains(line, "error in full"):
			wholes = append(wholes, line)
		}
	}
	if len(giveUps) != 1 || !strings.Contains(giveUps[0], "level=ERROR") || !strings.Contains(giveUps[0], "delivered=1 ") ||
		!strings.Contains(giveUps[0], "…") || strings.Contains(giveUps[0], long) {
		t.Fatalf("give-up lines = %q, want one at ERROR at delivery 1 with the error as the record cuts it", giveUps)
	}
	if len(wholes) != 1 || !strings.Contains(wholes[0], long) || !strings.Contains(wholes[0], "part=1 parts=1") {
		t.Fatalf("lines of the whole error = %q, want one part holding all %d characters", wholes, len(long))
	}
}

func TestTheProductionScheduleGivesUpBeforeTheStreamDeletesTheMessage(t *testing.T) {
	t.Parallel()
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", NakDelay: time.Second,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the production schedule's spec"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the production schedule's spec")})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	if spec.GiveUpDeliveries != 21 || spec.GiveUpAfter != time.Hour || spec.NakDelayCap != 5*time.Minute || spec.RetentionMargin != time.Minute {
		t.Fatalf("the defaults = count %d, hour %s, cap %s, margin %s; want 21, 1h, 5m and 1m", spec.GiveUpDeliveries, spec.GiveUpAfter, spec.NakDelayCap, spec.RetentionMargin)
	}
	var delays time.Duration
	for delivered := uint64(1); delivered < uint64(spec.GiveUpDeliveries); delivered++ {
		delays += nakDelay(delivered, spec)
	}
	if delays != 3811*time.Second {
		t.Fatalf("the delays before delivery %d add up to %s, want 3811s", spec.GiveUpDeliveries, delays)
	}
	if delays < spec.GiveUpAfter {
		t.Fatalf("delivery %d comes %s after the first, before the hour: the count and the hour do not meet there", spec.GiveUpDeliveries, delays)
	}
	if longest := time.Duration(spec.GiveUpDeliveries)*HandlerLimitCeiling + delays + spec.GiveUpAfter; longest >= notificationStreamMaxAge-spec.RetentionMargin {
		t.Fatalf("the longest a failing message waits for its give-up is %s, want under the stream's %s less %s", longest, notificationStreamMaxAge, spec.RetentionMargin)
	}
}

func TestAnotherProjectsIssueEventIsNoFactBeforeItsPayloadIsRead(t *testing.T) {
	t.Parallel()
	captured := capturedIssueUpdatedEnvelope(t)
	for _, row := range []struct {
		subject        string
		data           []byte
		fails, neither bool
	}{
		{subject: "notifications.dispatch.issue.LEGION-7.issue.updated", data: []byte(`{`)},
		{subject: "notifications.dispatch.issue.LEGION.LEGION-7.issue.updated", data: []byte(`{`)},
		{subject: "notifications.dispatch.issue.CAPTURE-7.issue.updated", data: []byte(`{`), fails: true},
		{subject: "notifications.dispatch.issue.CAPTURE.issue.updated", data: []byte(`{`), fails: true},
		{subject: "notifications.dispatch.issue.CAPTURE.issue.updated", data: captured, fails: true, neither: true},
	} {
		decoded, err := decodeMessage(row.subject, "CAPTURE", row.data, nil)
		switch {
		case !row.fails && (err != nil || decoded.Fact != nil):
			t.Errorf("decode %s of %q = %#v, %v; want no fact and no error", row.subject, row.data, decoded.Fact, err)
		case row.fails && err == nil:
			t.Errorf("decode %s of %q = %#v; want an error", row.subject, row.data, decoded.Fact)
		case row.neither && !errors.Is(err, errIssueNameInNeitherForm):
			t.Errorf("decode %s = %v; want a name in neither form", row.subject, err)
		}
	}
}
