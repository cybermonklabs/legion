package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestClearingAnIntakeFailureCountsAsSupervision(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t)).(*store.Pool)
	remade := &remadeFailures{seqs: map[remadeFailure]struct{}{{consumer: "consumer", seq: 1}: {}}}
	run := consumerRun{pool: pool, spec: ConsumerSpec{Project: "CAPTURE", Logger: slog.Default(), AckWait: time.Minute}, remade: remade}
	delivery := newDelivery(t, "consumer", "notifications.github.acme.widgets.pr.1", nil, 1, time.Now())
	before := pool.PG().ClassCounts()
	run.acknowledgeUnapplied(context.Background(), delivery, &delivery.metadata, decodedMessage{}, nil)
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

func refuseFailureDeletes(t *testing.T, pool *pgxpool.Pool) (accept func()) {
	t.Helper()
	run := func(statement string) {
		t.Helper()
		if _, err := pool.Exec(testwait.Context(t), statement); err != nil {
			t.Fatal(err)
		}
	}
	run(`create function refuse_clear() returns trigger language plpgsql as $$ begin raise exception 'the store refuses the delete'; end $$`)
	run(`create trigger refuse_clear before delete on intake_failures for each row execute function refuse_clear()`)
	return func() {
		t.Helper()
		run(`drop trigger refuse_clear on intake_failures`)
	}
}

func TestAMessageThatNeverFailedIsAcknowledgedUnappliedWithoutTheStore(t *testing.T) {
	t.Parallel()
	run := productionRun(t, nil, &lockedBuffer{}, clocktest.New(time.Now()))
	delivery := newDelivery(t, "consumer", "notifications.github.acme.widgets.pr.1", nil, 7, time.Now())
	if !run.acknowledgeUnapplied(context.Background(), delivery, &delivery.metadata, decodedMessage{}, nil) {
		t.Fatal("the message did not leave its consumer")
	}
	if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
		t.Fatalf("the message asked %d acks, %d terms and naks %v, want one ack", acks, terms, naks)
	}
}

func TestAMessageWhoseOpenFailureTheStoreKeepsIsGivenUpAtTheBound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	clock := clocktest.New(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC))
	run := productionRun(t, pool, &lockedBuffer{}, clock)
	consumer := githubConsumerName("CAPTURE")
	first := newDelivery(t, consumer, "notifications.github.acme.widgets.pr.1", []byte("{}"), 7, clock.Now())
	run.failed(context.Background(), first, &first.metadata, decodedMessage{}, nakOutcome("handle", "nak", errors.New("the first failure")))
	refuseFailureDeletes(t, pool)
	clock.Advance(run.spec.GiveUpAfter)

	early := first.deliveredAgain(uint64(run.spec.GiveUpDeliveries) - 1)
	if run.acknowledgeUnapplied(context.Background(), early, &early.metadata, decodedMessage{}, nil) {
		t.Fatal("the message left its consumer before the bound, while the store kept its open failure")
	}
	if acks, terms, naks := early.asked(); acks != 0 || terms != 0 || len(naks) != 1 {
		t.Fatalf("before the bound the message asked %d acks, %d terms and naks %v, want one nak", acks, terms, naks)
	}
	last := first.deliveredAgain(uint64(run.spec.GiveUpDeliveries))
	run.acknowledgeUnapplied(context.Background(), last, &last.metadata, decodedMessage{}, nil)
	if acks, terms, naks := last.asked(); acks != 0 || terms != 1 || len(naks) != 0 {
		t.Fatalf("at the bound the message asked %d acks, %d terms and naks %v, want one term", acks, terms, naks)
	}
	if failure, found := intakeRecordOf(t, pool, consumer, 7); !found || failure.GiveUpReason != record.GiveUpBound ||
		!strings.Contains(failure.LastError, "the store refuses the delete") {
		t.Fatalf("the record = %+v (found %t), want it given up at the bound for the refused delete", failure, found)
	}
}

func productionRun(t *testing.T, pool store.TxPool, logs *lockedBuffer, clock Clock) consumerRun {
	t.Helper()
	spec, err := normalizedSpec(ConsumerSpec{Project: "CAPTURE", Repositories: capturedRepositories, NakDelay: time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), Clock: clock, ReadDispatchEvent: readCapturedEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the production run")})
	if err != nil {
		t.Fatalf("normalizedSpec: %v", err)
	}
	return consumerRun{spec: spec, repositories: spec.Repositories, pool: testpg.ForProject(pool), maxAge: notificationStreamMaxAge, names: &issueNames{},
		remade: &remadeFailures{}, refused: NewRecentKeys[string](DroppedSettlementsKept)}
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

func TestTheGiveUpRule(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	consumer := dispatchConsumerName("CAPTURE")
	const subject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	captured := capturedIssueUpdatedEnvelope(t)
	feed := capturedFeed(t)
	retained := notificationStreamMaxAge - 30*time.Second
	for i, row := range []struct {
		name       string
		delivered  uint64
		seeded     bool
		firstAgo   time.Duration
		ended      int
		storedAgo  time.Duration
		retryLater time.Duration
		stop       bool
		succeeds   bool
		held       bool

		handled bool
		nak     time.Duration
		reason  record.IntakeGiveUpReason
	}{
		{name: "a first failure", delivered: 1, handled: true, nak: time.Second},
		{name: "20 deliveries over two hours", delivered: 20, seeded: true, firstAgo: 2 * time.Hour, ended: 19, handled: true, nak: 5 * time.Minute},
		{name: "21 deliveries in 59 minutes", delivered: 21, seeded: true, firstAgo: 59 * time.Minute, ended: 20, handled: true, nak: 5 * time.Minute},
		{name: "21 deliveries in an hour", delivered: 21, seeded: true, firstAgo: time.Hour, ended: 20, handled: true, reason: record.GiveUpBound},
		{name: "30 deliveries in an hour", delivered: 30, seeded: true, firstAgo: time.Hour, ended: 29, handled: true, reason: record.GiveUpBound},
		{name: "a delivery that did not end past the bound", delivered: 22, seeded: true, firstAgo: 2 * time.Hour, ended: 20, reason: record.GiveUpDidNotEnd},
		{name: "a delivery that did not end inside the hour", delivered: 22, seeded: true, firstAgo: 30 * time.Minute, ended: 20, succeeds: true, handled: true},
		{name: "a delivery that did not end below the count", delivered: 3, seeded: true, firstAgo: 2 * time.Hour, ended: 1, succeeds: true, handled: true},
		{name: "a first failure the stream deletes before the next delivery", delivered: 1, storedAgo: retained, handled: true, reason: record.GiveUpRetention},
		{name: "a wait past the stream's age", delivered: 5, seeded: true, ended: 4, retryLater: 80 * time.Hour, handled: true, reason: record.GiveUpRetention},
		{name: "a stop at the bound", delivered: 21, seeded: true, firstAgo: time.Hour, ended: 20, stop: true, handled: true, nak: 5 * time.Minute},
		{name: "a stop the stream deletes before the next delivery", delivered: 1, storedAgo: retained, stop: true, handled: true, reason: record.GiveUpRetention},
		{name: "a recorder a kept review holds back past the bound", delivered: 30, seeded: true, firstAgo: 3 * time.Hour, ended: 29, held: true, handled: true,
			nak: 5 * time.Minute},
		{name: "a recorder a kept review holds back, which the stream deletes before the next delivery", delivered: 30, seeded: true, firstAgo: 3 * time.Hour,
			ended: 29, storedAgo: retained, held: true, handled: true, reason: record.GiveUpRetention},
	} {
		t.Run(row.name, func(t *testing.T) {
			seq := uint64(100 + i)
			stored := now.Add(-row.storedAgo)
			id := int64(4100 + i)
			eventID := fmt.Sprintf("dispatch-%d", id)
			data := feed.renumbered(t, captured, id)
			message := record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject, StreamSeq: seq, StoredAt: stored,
				Payload: data, EventSource: "dispatch", EventID: eventID}
			if row.seeded {
				seedFailure(t, pool, message, row.ended, row.delivered-1, now.Add(-row.firstAgo))
			}
			var reviewID int64
			if row.held {
				reviewID = keepReviewRow(t, pool, message, "review-"+eventID, now)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				calls++
				if row.stop {
					cancel()
				}
				switch {
				case row.succeeds:
					return Result{}, nil
				case row.retryLater > 0:
					return Result{}, &RetryLater{After: row.retryLater, Err: errors.New("GitHub's rate limit")}
				case row.held:
					return Result{}, &KeptReviewHold{PullRequest: PullRequestLink{Repo: "sjawhar/legion", Number: 42}, Source: "github", EventID: "review-" + eventID,
						Err: errors.New("GitHub answered 502"), rowID: reviewID}
				}
				return Result{}, errors.New("the handler fails")
			})
			delivery := newDelivery(t, consumer, subject, data, seq, stored).deliveredAgain(row.delivered)
			run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(now))
			run.spec.ReadDispatchEvent = feed.read
			consumeDelivery(ctx, delivery, run, handler)

			if handled := calls == 1; handled != row.handled {
				t.Errorf("the handler ran %d times, want it run: %t", calls, row.handled)
			}
			acks, terms, naks := delivery.asked()
			switch {
			case row.reason != "" && (terms != 1 || acks != 0 || len(naks) != 0):
				t.Errorf("asked %d acks, %d terms and naks %v of JetStream, want the message terminated", acks, terms, naks)
			case row.nak != 0 && (len(naks) != 1 || naks[0] != row.nak || acks != 0 || terms != 0):
				t.Errorf("asked %d acks, %d terms and naks %v of JetStream, want one nak of %s", acks, terms, naks, row.nak)
			case row.succeeds && (acks != 1 || terms != 0 || len(naks) != 0):
				t.Errorf("asked %d acks, %d terms and naks %v of JetStream, want the message acknowledged", acks, terms, naks)
			}
			got, found := intakeRecordOf(t, pool, consumer, seq)
			switch {
			case row.reason != "":
				if !found || !got.GivenUp() || got.GiveUpReason != row.reason || !got.GivenUpAt.Equal(now) {
					t.Fatalf("the record = %+v (found %t), want it given up at %s for %q", got, found, now, row.reason)
				}
			case row.succeeds:
				if found {
					t.Fatalf("the record = %+v, want the open failure deleted by the fact that applied", got)
				}
			case row.stop:
				if !found || got.GivenUp() || got.EndedDelivery != row.ended {
					t.Fatalf("the record = %+v (found %t), want the open failure as the deliveries before the stop left it, ended at %d", got, found, row.ended)
				}
			default:
				if !found || got.GivenUp() || got.Deliveries != int(row.delivered) || got.EndedDelivery != int(row.delivered) {
					t.Fatalf("the record = %+v (found %t), want an open failure ended at delivery %d", got, found, row.delivered)
				}
				if want := now.Add(-row.firstAgo); !got.FirstFailedAt.Equal(want) {
					t.Fatalf("the first failure = %s, want %s", got.FirstFailedAt, want)
				}
			}
			if row.held {
				var marker *int64
				if err := pool.QueryRow(context.Background(), `select held_review_id from intake_failures where consumer = $1 and stream_seq = $2`,
					consumer, seq).Scan(&marker); err != nil {
					t.Fatalf("read the hold: %v", err)
				}
				if marker == nil || *marker != reviewID {
					t.Fatalf("the failure's hold = %v, want the kept review %d whose read failed", marker, reviewID)
				}
			}
		})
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
		decoded, err := decodeMessage(row.subject, "CAPTURE", capturedRepositories, nil, row.data, nil)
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

func TestAnEventOfARepositoryNoLongerFollowedIsAcknowledgedOnceItsFailureIsDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	run := productionRun(t, pool, &lockedBuffer{}, clocktest.New(time.Now()))
	consumer := githubConsumerName(run.spec.Project)
	first := newDelivery(t, consumer, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1), 1, time.Now())
	consumeDelivery(ctx, first, run, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails }))
	if _, found := intakeRecordOf(t, pool, consumer, 1); !found {
		t.Fatal("UNKNOWN: the event left no open failure, so this case tests nothing")
	}
	run.repositories = []ghrepo.Repository{ghrepo.MustParse("acme/another")}
	refuseFailureDeletes(t, pool)
	refused := first.deliveredAgain(2)
	handled := consumeDelivery(ctx, refused, run)
	if acks, _, naks := refused.asked(); handled || acks != 0 || len(naks) != 1 {
		t.Errorf("while the store refuses the delete: handled %t, %d acks and %d naks; want the event put back", handled, acks, len(naks))
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse_clear on intake_failures`); err != nil {
		t.Fatal(err)
	}
	again := first.deliveredAgain(3)
	handled = consumeDelivery(ctx, again, run)
	_, found := intakeRecordOf(t, pool, consumer, 1)
	if acks, _, _ := again.asked(); !handled || acks != 1 || found {
		t.Errorf("once the store takes the delete: handled %t, %d acks and an open failure: %t; want it acknowledged with none", handled, acks, found)
	}
}
