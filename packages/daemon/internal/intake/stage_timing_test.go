package intake

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The real turn and advisory lock hold the handling at its boundaries. Only the test moves the
// measurement clock. The commit hook stays blocked until the test observes the committed write,
// the released turn and the absence of a premature timing line.
func TestIntakeStageTimingAttributesRealBoundaries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	raw := migratedPool(t)
	createWrites(t, raw)
	pool := store.NewPool(raw)
	turn, err := pool.FactTurn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer turn()
	locker, err := raw.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(context.Background()) }()
	if err := SerializeFacts(ctx, locker); err != nil {
		t.Fatal(err)
	}

	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	measured := &stageTimingClock{Clock: fake}
	logs := &lockedBuffer{}
	spec, err := normalizedSpec(wakeSpec(logs))
	if err != nil {
		t.Fatal(err)
	}
	spec.AckWait, spec.HandlerLimit = testwait.Remaining(t), testwait.Remaining(t)
	table, sample := timingTable(t, spec.Project, intakeTimingFacts, spec.Logger)
	sample.clock = measured
	sample.start()
	defer sample.stop()
	hookEntered, hookRelease := make(chan struct{}), make(chan struct{})
	letHookReturn := sync.OnceFunc(func() { close(hookRelease) })
	defer letHookReturn()
	handler := stageTimingReader{clock: fake, Handler: handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		fake.Advance(4 * time.Second)
		store.OnCommit(ctx, func() {
			close(hookEntered)
			<-hookRelease
		})
		return writeHandler("timed", nil).Apply(ctx, tx, fact)
	})}
	delivery := &wakeDelivery{data: envelopeJSON(t, "timed-wake", "envoy", `{"kind":"agent_message","session":"timed-session","at":1793610000000}`)}
	metadata, _ := delivery.Metadata()
	run := consumerRun{spec: spec, consumer: tableRow(spec.Project, "wake"), pool: stageTimingPool{Pool: pool, clock: fake}, names: &issueNames{},
		remade: &remadeFailures{}, dropped: newDroppedSettlements(), timing: timingOf(t, table, wakeConsumerName(spec.Project))}
	done := make(chan bool, 1)
	go func() { done <- consumeMessage(ctx, delivery, metadata, run, []Handler{handler}) }()

	// start and take read the clock once each. The third read ends preparation and precedes
	// FactTurn, which cannot answer while the test holds the turn.
	testwait.Eventually(t, "the handling to finish preparation before the held turn", func() bool { return measured.reads.Load() >= 3 })
	fake.Advance(2 * time.Second)
	turn()
	testwait.Eventually(t, "the handling to wait for the held advisory lock", func() bool {
		var waiting int
		err := raw.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting)
		return err == nil && waiting == 1
	})
	fake.Advance(3 * time.Second)
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the committed fact's remaining hook", hookEntered)
	if got := writeCount(t, raw); got != 1 {
		t.Fatalf("writes visible during the commit hook = %d, want 1", got)
	}
	released, err := pool.FactTurn(ctx)
	if err != nil {
		t.Fatalf("take the turn while a later commit hook is held: %v", err)
	}
	released()
	if line := logLine(logs.String(), intakeTimingFact); line != "" {
		t.Fatalf("timing was logged before the commit hook returned: %s", line)
	}
	fake.Advance(6 * time.Second)
	letHookReturn()
	if !testwait.Receive(t, "the timed handling to return", done) {
		t.Fatalf("the timed handling was not acknowledged:\n%s", logs)
	}
	line := logLine(logs.String(), intakeTimingFact)
	for i, field := range intakeStageFields {
		if got := timingDuration(t, line, field); got != time.Duration(i+1)*time.Second {
			t.Errorf("%s = %s, want %ds: %s", field, got, i+1, line)
		}
	}
	if timingDuration(t, line, "total") != 21*time.Second || logValue(line, "commit_observed") != "true" ||
		logValue(line, "last_stage") != "after_commit" || logValue(line, "outcome") != "applied" {
		t.Fatalf("timing does not describe the completed commit and hooks: %s", line)
	}
}

type stageTimingClock struct {
	clock.Clock
	reads atomic.Int64
}

func (c *stageTimingClock) Now() time.Time {
	at := c.Clock.Now()
	c.reads.Add(1)
	return at
}

type stageTimingReader struct {
	Handler
	clock *clocktest.Fake
}

func (h stageTimingReader) ReadFact(ctx context.Context, _ store.TxPool, _ Fact) context.Context {
	h.clock.Advance(time.Second)
	return ctx
}

type stageTimingPool struct {
	*store.Pool
	clock *clocktest.Fake
}

func (p stageTimingPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return stageTimingTx{Tx: tx, clock: p.clock}, nil
}

type stageTimingTx struct {
	pgx.Tx
	clock *clocktest.Fake
}

func (tx stageTimingTx) Commit(ctx context.Context) error {
	tx.clock.Advance(5 * time.Second)
	return tx.Tx.Commit(ctx)
}

// Each consumer of the table spends only its own allowance, its share of one fixed budget.
// Simultaneous consumers still write exactly one fact line per accepted handling, and coverage
// reports the facts excluded by the count limit.
func TestIntakeStageTimingLimitsAndCoverage(t *testing.T) {
	t.Parallel()
	// The real budget: the table's seven rows share 3,000 fact lines in table order, the
	// remainder one line each to the first rows, and each row's kind comes from its fields.
	fullLogs := &lockedBuffer{}
	fullTable, full := timingTable(t, "CAPTURE", intakeTimingFacts, slog.New(slog.NewTextHandler(fullLogs, nil)))
	name := func(kind string) string { return tableRow("CAPTURE", kind).Name }
	budgets := []struct {
		name, kind string
		limit      uint64
	}{
		{name("dispatch"), "dispatch", 429},
		{name("project"), "dispatch", 429},
		{name("github"), "github", 429},
		{name("wake"), "wake", 429},
		{name("private-dispatch"), "dispatch", 428},
		{name("private-project"), "dispatch", 428},
		{name("private-wake"), "wake", 428},
	}
	if len(fullTable) != len(budgets) || len(full.consumers) != len(budgets) {
		t.Fatalf("the table has %d rows and the sample %d, want %d each", len(fullTable), len(full.consumers), len(budgets))
	}
	var sum uint64
	for i, want := range budgets {
		c := &full.consumers[i]
		if c.name != want.name || c.kind != want.kind || c.limit != want.limit || fullTable[i].timing != c {
			t.Errorf("row %d's sample is %s, kind %s, budget %d, bound to its row %t; want %s, kind %s, budget %d, bound",
				i, c.name, c.kind, c.limit, fullTable[i].timing == c, want.name, want.kind, want.limit)
		}
		sum += c.limit
	}
	if sum != 3000 {
		t.Errorf("the rows' budgets sum to %d, want 3000", sum)
	}
	full.start()
	full.stop()
	for _, want := range budgets {
		requireLogLine(t, fullLogs, intakeTimingStart, "consumer="+want.name+" ", "facts_per_consumer="+strconv.FormatUint(want.limit, 10))
		requireLogLine(t, fullLogs, intakeTimingEnd, "consumer="+want.name+" ", "sampled=0", "excluded=0", "reason=intake_stopped")
	}
	if starts, ends := strings.Count(fullLogs.String(), intakeTimingStart), strings.Count(fullLogs.String(), intakeTimingEnd); starts != 7 || ends != 7 {
		t.Fatalf("start lines = %d, end lines = %d, want 7 each:\n%s", starts, ends, fullLogs)
	}
	// No split of a total between any number of rows sums above that total, or below it.
	for rows := 1; rows <= 64; rows++ {
		for _, total := range []uint64{0, 1, uint64(rows) - 1, uint64(rows), uint64(rows) + 1, 1000, intakeTimingFacts, intakeTimingFacts + 1} {
			var sum uint64
			for row := range rows {
				sum += timingAllowance(total, rows, row)
			}
			if sum != total {
				t.Errorf("%d rows share a total of %d as %d", rows, total, sum)
			}
		}
	}

	// A small budget, 17 lines: three for each of the first three rows and two for each other row.
	// Every row runs at once, and each spends its own allowance and no other's.
	logs := &lockedBuffer{}
	table, sample := timingTable(t, "CAPTURE", 17, slog.New(slog.NewTextHandler(logs, nil)))
	limits := []uint64{3, 3, 3, 2, 2, 2, 2}
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	sample.clock = fake
	sample.start()
	defer sample.stop()
	var group sync.WaitGroup
	for i, row := range table {
		group.Add(1)
		go func() {
			defer group.Done()
			c := row.timing
			for n := range uint64(5) {
				timing := c.take()
				if (timing != nil) != (n < limits[i]) {
					t.Errorf("%s take %d accepted = %t, want %t", c.name, n+1, timing != nil, n < limits[i])
				}
				if timing != nil {
					timing.mark(returnedStage)
					c.finish(timing, decodedMessage{EventID: "not-logged", Fact: ListenerWake{}}, nil, ackOutcome())
				}
			}
		}()
	}
	done := make(chan struct{})
	go func() { group.Wait(); close(done) }()
	testwait.Receive(t, "all consumers to spend their timing allowance", done)
	fake.Advance(intakeTimingWindow)
	if got := strings.Count(logs.String(), intakeTimingFact); got != 17 {
		t.Fatalf("fact lines = %d, want 17:\n%s", got, logs)
	}
	for i, row := range table {
		c := row.timing
		requireLogLine(t, logs, intakeTimingStart, "consumer="+c.name+" ", fmt.Sprintf("facts_per_consumer=%d", limits[i]))
		requireLogLine(t, logs, intakeTimingEnd, "consumer="+c.name+" ", fmt.Sprintf("sampled=%d", limits[i]),
			fmt.Sprintf("excluded=%d", 5-limits[i]), "reason=window_elapsed")
		if timing := c.take(); timing != nil {
			t.Error("a closed sample accepted another fact")
		}
	}
	sample.stop()
	if got := strings.Count(logs.String(), intakeTimingEnd); got != 7 {
		t.Fatalf("end lines after another stop = %d, want 7:\n%s", got, logs)
	}
}

// The time bound is exclusive. A fact admitted just before it is still logged after its hooks
// return, before coverage. Later facts are not timed or counted after the window closes.
func TestIntakeStageTimingWindowBoundary(t *testing.T) {
	t.Parallel()
	logs := &lockedBuffer{}
	table, sample := timingTable(t, "CAPTURE", intakeTimingFacts, slog.New(slog.NewTextHandler(logs, nil)))
	dispatch := timingOf(t, table, dispatchConsumerName("CAPTURE"))
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	sample.clock = fake
	sample.start()
	defer sample.stop()
	fake.Advance(intakeTimingWindow - time.Nanosecond)
	timing := dispatch.take()
	if timing == nil {
		t.Fatal("a fact just before the window's end was excluded")
	}
	fake.Advance(time.Nanosecond)
	for i := range sample.consumers {
		if sample.consumers[i].take() != nil {
			t.Error("a fact at the window's end was sampled")
		}
	}
	if line := logLine(logs.String(), intakeTimingEnd); line != "" {
		t.Fatalf("coverage preceded an admitted fact's return: %s", line)
	}
	fake.Advance(time.Second)
	timing.mark(returnedStage)
	dispatch.finish(timing, decodedMessage{EventID: "before-the-end", Fact: DispatchIssue{}}, nil, ackOutcome())
	for i := range sample.consumers {
		want := "sampled=0"
		if &sample.consumers[i] == dispatch {
			want = "sampled=1"
		}
		requireLogLine(t, logs, intakeTimingEnd, "consumer="+sample.consumers[i].name+" ", want, "excluded=0", "reason=window_elapsed")
	}
	if strings.Index(logs.String(), intakeTimingEnd) < strings.Index(logs.String(), intakeTimingFact) {
		t.Fatalf("coverage preceded the timing line:\n%s", logs)
	}
}

// A late commit hook must release the turn but cannot rewrite the already logged unknown outcome
// or its timing snapshot. The watcher and caller can use this record on different goroutines.
func TestIntakeStageTimingLateCommit(t *testing.T) {
	t.Parallel()
	logs := &lockedBuffer{}
	table, sample := timingTable(t, "CAPTURE", intakeTimingFacts, slog.New(slog.NewTextHandler(logs, nil)))
	wake := timingOf(t, table, wakeConsumerName("CAPTURE"))
	fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	sample.clock = fake
	sample.start()
	defer sample.stop()
	timing := wake.take()
	ctx := withFactTiming(context.Background(), timing)
	if applyTiming(ctx, true) != nil || applyTiming(ctx, false) != timing || applyTiming(ctx, false) != nil {
		t.Fatal("joined or nested applications took the delivery's measurements")
	}
	for stage := preparedStage; stage <= handledStage; stage++ {
		fake.Advance(time.Second)
		timing.mark(stage)
	}
	var released atomic.Int64
	late := timing.release(sync.OnceFunc(func() { released.Add(1) }))
	fake.Advance(2 * time.Second)
	timing.mark(returnedStage)
	before := timing.appendAttributes(nil)
	wake.finish(timing, decodedMessage{EventID: "private-event-id", Fact: ListenerWake{}}, nil,
		nakOutcome("", "", store.ErrCommitOutcomeUnknown))
	fake.Advance(3 * time.Second)
	done := make(chan struct{})
	go func() { late(); close(done) }()
	testwait.Receive(t, "the late commit hook", done)
	late()
	if released.Load() != 1 || !reflect.DeepEqual(timing.appendAttributes(nil), before) {
		t.Fatal("the late hook did not release once or changed the frozen timing snapshot")
	}
	line := logLine(logs.String(), intakeTimingFact)
	if logValue(line, "outcome") != "commit_unknown" || logValue(line, "commit_observed") != "false" ||
		logValue(line, "last_stage") != "commit" || timingDuration(t, line, "commit") != 2*time.Second ||
		timingDuration(t, line, "after_commit") != 0 || strings.Contains(logs.String(), "private-event-id") ||
		strings.Count(logs.String(), intakeTimingFact) != 1 {
		t.Fatalf("the unknown outcome was not frozen or exposed the raw identity:\n%s", logs)
	}
}

// Early outcomes use real preparation and transaction paths. A stopped stage owns the remaining
// time, while later stages are zero rather than being mistaken for completed work.
func TestIntakeStageTimingEarlyOutcomes(t *testing.T) {
	t.Parallel()
	pool := store.NewPool(migratedPool(t))
	for _, row := range []struct {
		name, outcome, last string
		fact                Fact
		prepareError        bool
		handlerError        error
		duplicate           bool
	}{
		{name: "preparation failed", outcome: "retry", last: "prepare", fact: DispatchIssue{Key: "CAPTURE-3"}, prepareError: true},
		{name: "unrecorded checks", outcome: "no_transaction", last: "prepare", fact: PullRequestChecks{Repo: "sjawhar/legion", Number: 42}},
		{name: "handler failed", outcome: "retry", last: "commit", fact: ListenerWake{}, handlerError: errors.New("private handler error")},
		{name: "waiting", outcome: "waiting", last: "commit", fact: ListenerWake{}, handlerError: &RetryLater{Waiting: true, Err: errors.New("private wait reason")}},
		{name: "duplicate", outcome: "duplicate", last: "after_commit", fact: ListenerWake{}, duplicate: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			fake := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			logs := &lockedBuffer{}
			spec, err := normalizedSpec(consumerSpec(logs))
			if err != nil {
				t.Fatal(err)
			}
			spec.AckWait = testwait.Remaining(t)
			if row.prepareError {
				spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
					fake.Advance(time.Second)
					return issue, errors.New("private preparation error")
				}
			}
			table, sample := timingTable(t, spec.Project, intakeTimingFacts, spec.Logger)
			sample.clock = fake
			sample.start()
			defer sample.stop()
			consumer, source := wakeConsumerName(spec.Project), "envoy"
			switch row.fact.(type) {
			case DispatchIssue:
				consumer, source = dispatchConsumerName(spec.Project), "dispatch"
			case PullRequestChecks:
				consumer, source = githubConsumerName(spec.Project), "github"
			}
			timed := timingOf(t, table, consumer)
			decoded := decodedMessage{Source: source, EventID: row.name, Fact: row.fact}
			if row.duplicate {
				if _, err := ApplyFact(ctx, pool, decoded.Source, decoded.EventID, decoded.Fact); err != nil {
					t.Fatal(err)
				}
			}
			timing := timed.take()
			var called int
			handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				called++
				fake.Advance(time.Second)
				return Result{}, row.handlerError
			})
			log := func(level slog.Level, text string, attrs ...any) { spec.Logger.Log(ctx, level, text, attrs...) }
			outcome := handleMessage(withFactTiming(ctx, timing), log, nil, spec, pool, decoded, []Handler{handler}, newDroppedSettlements())
			timing.mark(returnedStage)
			timed.finish(timing, decoded, nil, outcome)
			line := logLine(logs.String(), intakeTimingFact)
			if logValue(line, "outcome") != row.outcome || logValue(line, "last_stage") != row.last {
				t.Fatalf("outcome or last stage differs: %s", line)
			}
			if (row.prepareError || row.duplicate || row.outcome == "no_transaction") && called != 0 {
				t.Fatalf("an early outcome ran the handler %d times", called)
			}
			if row.last == "prepare" {
				for _, field := range intakeStageFields[1:] {
					if timingDuration(t, line, field) != 0 {
						t.Errorf("an unentered %s stage has a duration: %s", field, line)
					}
				}
			}
			if strings.Contains(line, "private") {
				t.Fatalf("timing exposed an error or payload: %s", line)
			}
		})
	}
}

// This is the diagnostic's real PG/NATS sample, not a replay or a direct ApplyFact call: one
// distinct fact through each of the table's seven consumers, the private ones included. Run with
// -v to retain its actual log lines in go test's output on success.
func TestIntakeStageTimingSample(t *testing.T) {
	// Not parallel: this sample must contain a real fact under five seconds, a wall-clock bound other tests' load can consume.
	raw := migratedPool(t)
	createWrites(t, raw)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: privateFamilies})
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.AckWait, spec.HandlerLimit = testwait.Remaining(t), testwait.Remaining(t)
	consumers, err := OpenConsumers(testwait.Context(t), js, store.NewPool(raw), spec)
	if err != nil {
		t.Fatal(err)
	}
	stop := runConsumers(t, consumers, writeHandler("sampled", nil))
	defer stop()
	update := func(id string) []byte {
		return envelopeJSON(t, id, "dispatch", fmt.Sprintf(`{"project":%q,"seq":6,"type":"project.updated","payload":{"key":%q}}`, spec.Project, spec.Project))
	}
	wake := func(id string) []byte {
		return envelopeJSON(t, id, "envoy", `{"kind":"agent_message","session":"stage-sample-session","at":1793610000000}`)
	}
	private := func(subject string) string { return subjectforms.PrivateSubject(spec.Project, subject) }
	// One row for each consumer, in table order. Each event has an id of its own, so each is
	// applied rather than answered as a duplicate.
	rows := []struct {
		consumer, subject, class string
		data                     []byte
		budget                   uint64
	}{
		{dispatchConsumerName(spec.Project), "notifications.dispatch.issue.CAPTURE-3.issue.updated", "intake.DispatchIssue", capturedIssueUpdatedEnvelope(t), 429},
		{tableRow(spec.Project, "project").Name, projectUpdatedSubject(spec.Project), "intake.ProjectUpdated", update("stage-sample-project"), 429},
		{githubConsumerName(spec.Project), "notifications.github.sjawhar.legion.push.branch.legion/LEGION-208", "push", capturedGitHubEnvelope(t, "push.json"), 429},
		{wakeConsumerName(spec.Project), legionWakeSubject, "wake", wake("stage-sample-wake"), 429},
		{privateDispatchConsumerName(spec.Project), privateIssueSubject, "intake.DispatchIssue",
			envelopeWithID(t, capturedIssueUpdatedEnvelope(t), "stage-sample-private-issue"), 428},
		{tableRow(spec.Project, "private-project").Name, private(projectUpdatedSubject(spec.Project)), "intake.ProjectUpdated", update("stage-sample-private-project"), 428},
		{tableRow(spec.Project, "private-wake").Name, private(legionWakeSubject), "wake", wake("stage-sample-private-wake"), 428},
	}
	consumerNames := make([]string, 0, len(rows))
	for _, row := range rows {
		consumerNames = append(consumerNames, row.consumer)
	}
	if names := tableNames(spec.Project); !slices.Equal(consumerNames, names) {
		t.Fatalf("the sample's rows are %q, want the table's %q", consumerNames, names)
	}
	published := make([]*jetstream.PubAck, len(rows))
	for i, row := range rows {
		published[i] = publish(t, js, row.subject, row.data)
	}
	for i, row := range rows {
		assertAcknowledgedThrough(t, stream, row.consumer, published[i])
	}
	stop()
	if got := writeCount(t, raw); got != len(rows) {
		t.Fatalf("committed writes = %d, want one from each of the %d consumers", got, len(rows))
	}
	fast := false
	for i, row := range rows {
		line := logLine(logs.String(), intakeTimingFact, "consumer="+row.consumer+" ")
		if logValue(line, "subject_class") != row.class || logValue(line, "outcome") != "applied" ||
			logValue(line, "commit_observed") != "true" || logValue(line, "last_stage") != "after_commit" {
			t.Fatalf("no complete applied timing for %s: %s\n%s", row.consumer, line, logs)
		}
		var sum time.Duration
		for _, field := range intakeStageFields {
			sum += timingDuration(t, line, field)
		}
		total := timingDuration(t, line, "total")
		if sum != total {
			t.Errorf("stages = %s, total = %s: %s", sum, total, line)
		}
		fast = fast || total < 5*time.Second
		if key := logValue(line, "event_key"); len(key) != 64 {
			t.Errorf("event_key = %q, want a SHA-256 digest", key)
		} else if _, err := hex.DecodeString(key); err != nil {
			t.Errorf("event_key = %q, want a SHA-256 digest in hex", key)
		}
		for _, field := range []string{"stream_seq", "delivery_seq"} {
			if value, err := strconv.ParseUint(logValue(line, field), 10, 64); err != nil || value == 0 {
				t.Errorf("%s is not a real stream position: %s", field, line)
			}
		}
		if seq := logValue(line, "stream_seq"); seq != strconv.FormatUint(published[i].Sequence, 10) {
			t.Errorf("%s's stream_seq = %s, want its event's stream sequence %d: %s", row.consumer, seq, published[i].Sequence, line)
		}
		requireLogLine(t, logs, intakeTimingStart, "consumer="+row.consumer+" ", fmt.Sprintf("facts_per_consumer=%d", row.budget))
		requireLogLine(t, logs, intakeTimingEnd, "consumer="+row.consumer+" ", "sampled=1", "excluded=0", "reason=intake_stopped")
	}
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, "stage timing") {
			fmt.Println(line)
		}
	}
	if !fast {
		t.Fatalf("the real sample contained no fact under five seconds:\n%s", logs)
	}
}

// Class labels come from decoded fact types, not arbitrary payload text or subject segments.
func TestIntakeStageTimingClassifiesDecodedFacts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ fixture, subject, class string }{
		{"push.json", "notifications.github.sjawhar.legion.push.branch.legion/LEGION-208", "push"},
		{"push-base.json", "notifications.github.sjawhar.legion.push.branch.main", "push"},
		{"pr-opened.json", "notifications.github.sjawhar.legion.pr.42", "pr"},
		{"pr-closed.json", "notifications.github.sjawhar.legion.pr.42", "pr"},
		{"pr-merged.json", "notifications.github.sjawhar.legion.pr.42", "pr"},
		{"pr-synchronized.json", "notifications.github.sjawhar.legion.pr.42", "pr"},
		{"review.json", "notifications.github.sjawhar.legion.pr.42.review", "review"},
		{"checks.json", "notifications.github.sjawhar.legion.pr.42.checks", "checks"},
	} {
		decoded, err := decodeMessage(row.subject, "CAPTURE", capturedRepositories, nil, capturedGitHubEnvelope(t, row.fixture), nil)
		if err != nil || decoded.Fact == nil {
			t.Fatalf("decode %s: fact = %T, error = %v", row.fixture, decoded.Fact, err)
		}
		class, factType := timingClass("github", decoded.Fact)
		if class != row.class || factType != fmt.Sprintf("%T", decoded.Fact) {
			t.Errorf("%s class = %s, fact = %s, want %s and the concrete fact type", row.fixture, class, factType, row.class)
		}
	}
	decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil,
		capturedIssueUpdatedEnvelope(t), nil)
	if err != nil || decoded.Fact == nil {
		t.Fatalf("decode Dispatch issue update: %v", err)
	}
	if class, _ := timingClass("dispatch", decoded.Fact); class != "intake.DispatchIssue" {
		t.Errorf("Dispatch class = %s, want the decoded event family", class)
	}
}

func timingDuration(t *testing.T, line, field string) time.Duration {
	t.Helper()
	value := logValue(line, field)
	duration, err := time.ParseDuration(value)
	if err != nil || duration < 0 {
		t.Fatalf("%s = %q, want a nonnegative duration in: %s", field, value, line)
	}
	return duration
}

// timingTable is project's consumer table (natsgrant.DaemonConsumers) as OpenConsumers builds it,
// with no consumer opened, and the stage sample that binds a share of total to each of its rows.
func timingTable(t *testing.T, project string, total uint64, log *slog.Logger) ([]*tableConsumer, *stageSample) {
	t.Helper()
	rows, err := natsgrant.DaemonConsumers(project)
	if err != nil {
		t.Fatal(err)
	}
	table := make([]*tableConsumer, 0, len(rows))
	for _, row := range rows {
		table = append(table, &tableConsumer{DaemonConsumer: row, progress: &consumerProgress{}})
	}
	return table, newStageSample(table, total, log)
}

// timingOf is the sample bound to the row of table named name.
func timingOf(t *testing.T, table []*tableConsumer, name string) *consumerSample {
	t.Helper()
	for _, row := range table {
		if row.Name == name {
			return row.timing
		}
	}
	t.Fatalf("the consumer table holds no %s", name)
	return nil
}
