package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type shelvedEvents struct {
	dispatchtest.Feed
}

func (s *shelvedEvents) shelve(t *testing.T, envelope []byte) []byte {
	t.Helper()
	var wire struct {
		Payload string `json:"payload"`
	}
	var event struct {
		ID       int64  `json:"id"`
		IssueKey string `json:"issue_key"`
	}
	if err := json.Unmarshal(envelope, &wire); err != nil {
		t.Fatalf("read the envelope to shelve its event: %v", err)
	}
	if err := json.Unmarshal([]byte(wire.Payload), &event); err != nil {
		t.Fatalf("read the event to shelve: %v", err)
	}
	s.Store(event.IssueKey, event.ID, json.RawMessage(wire.Payload))
	return envelope
}

func (s *shelvedEvents) readOr(ctx context.Context, key string, id int64, unshelved func(context.Context, string, int64) (json.RawMessage, bool, error)) (json.RawMessage, bool, error) {
	if event, ok, _ := s.Read(ctx, key, id); ok {
		return event, true, nil
	}
	return unshelved(ctx, key, id)
}

func TestPollHoldReleaseClosesAHeldRootOnAQuietStreamWithinABound(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	url := workflowNATS(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the quiet stream's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the quiet stream's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}

	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 1000, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: consumers,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldRelease(ctx); close(done) }()

	testwait.Eventually(t, "the held root releases on the quiet stream's idle ticker", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}

func TestPollHoldReleaseReleasesOnceTheEventThatPinnedTheFloorIsGivenUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const giveUpDeliveries = 3
	var events shelvedEvents
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: time.Second, Logger: log,
		NakDelay: 10 * time.Millisecond, NakDelayCap: 40 * time.Millisecond, GiveUpDeliveries: giveUpDeliveries, GiveUpAfter: 300 * time.Millisecond,
		ReadDispatchEvent:        events.Read,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the controlled consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}

	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "LEGION", log)
	const pinned = "LEGION-301"
	var failures atomic.Int64
	failing := applyFunc(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == pinned {
			failures.Add(1)
			return intake.Result{}, errors.New("the pinned event's handling fails every time")
		}
		return engine.Apply(ctx, tx, fact)
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{
			Key: "LEGION-300", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Title: "edge", Tree: "LEGION-300", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	repo := "acme/widgets"
	ack, err := js.Publish(ctx, "notifications.dispatch.issue."+pinned+".issue.updated",
		events.shelve(t, retainedIssueEnvelope(t, pinned, 401, 3, "todo", map[string]string{"kind": "user", "id": "a-person"}, &repo)))
	if err != nil {
		t.Fatalf("publish the pinned event: %v", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-300", ResolvedRepo: "acme/widgets", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, int64(ack.Sequence), intake.DispatchConsumerPosition{})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	run, cancel := context.WithCancel(ctx)
	consumed := make(chan error, 1)
	go func() { consumed <- consumers.Run(run, failing, admission) }()
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{failing, admission},
		dispatchProject: "LEGION", bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: consumers,
	}
	polled := make(chan struct{})
	go func() { w.pollHoldRelease(run); close(polled) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the hold-release poll to return after its cancel", polled)
		if err := testwait.Receive(t, "the consumers' run to return after its cancel", consumed); err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	testwait.Eventually(t, "the hold releases once the pinned event is given up", func() bool {
		if admission.Held() {
			return false
		}
		var reason string
		if err := pool.QueryRow(ctx, `select coalesce(give_up_reason, '') from intake_failures where consumer = $1 and stream_seq = $2`,
			"legion-go-LEGION-dispatch", int64(ack.Sequence)).Scan(&reason); err != nil || reason != string(record.GiveUpBound) {
			t.Fatalf("the hold released with the pinned event's record at reason %q (%v), want it given up at its bound before the release", reason, err)
		}
		return true
	})
	if calls := failures.Load(); calls < giveUpDeliveries {
		t.Fatalf("the pinned event was handled %d times before its give-up, want at least the %d deliveries of the bound", calls, giveUpDeliveries)
	}
}

func TestAHeldListingWritesNoTodoOverAPersonWhoTookTheIssueBackMeanwhile(t *testing.T) {
	t.Parallel()
	const key, target = "LEGION-755", 5
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", log)
	board := &outboxDispatch{issue: dispatch.Issue{Key: key, Status: "triage", Labels: []string{"legion"}, HandedOver: true, LastSeq: 1,
		StatusSeq: 1, LegionLabelSeq: 1, LegionLabelBy: "user"}, fenced: true}
	runner := &outbox{pool: pool, records: records, log: log, dispatch: board, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runHandovers := func(queuedBy string) {
		t.Helper()
		rows, err := pool.Query(ctx, "select id, payload, created_at from outbox where issue = $1 and kind = $2 order by id", key, string(record.OutboxKindDispatchStatus))
		if err != nil {
			t.Fatalf("read the handovers of %s that %s queued: %v", key, queuedBy, err)
		}
		queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
			queued := record.OutboxRow{Issue: key, Kind: record.OutboxKindDispatchStatus}
			return queued, row.Scan(&queued.ID, &queued.Payload, &queued.CreatedAt)
		})
		if err != nil {
			t.Fatalf("read the handovers of %s that %s queued: %v", key, queuedBy, err)
		}
		for _, row := range queued {
			row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("run the handover of %s that %s queued: %v", key, queuedBy, err)
			}
			if _, err := pool.Exec(ctx, "delete from outbox where id = $1", row.ID); err != nil {
				t.Fatalf("finish the handover of %s that %s queued: %v", key, queuedBy, err)
			}
		}
	}

	labelled := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Title: "Handed over by a person", Status: "triage", Rank: "A", HandedOver: true,
		LabelHandover: board.issue.LabelHandover(), Seq: board.issue.LastSeq}
	listing := dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: "Handed over by a person", Status: "triage", Rank: "A",
		Labels: board.issue.Labels, HandedOver: true, LastSeq: board.issue.LastSeq, StatusSeq: board.issue.StatusSeq,
		LegionLabelSeq: board.issue.LegionLabelSeq, LegionLabelBy: board.issue.LegionLabelBy}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{listing}, target, intake.DispatchConsumerPosition{})
	if !admission.HoldsIssue(key) {
		t.Fatalf("the boot's listing of %s is not held, want it held for the consumer to catch up", key)
	}

	event := labelled
	event.Type = "issue.updated"
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "the-label", event, admit.Handlers(records, "LEGION", engine, admission)...); err != nil {
		t.Fatalf("apply the label's event: %v", err)
	}
	runHandovers("the label's event")
	if board.issue.Status != "todo" {
		t.Fatalf("Dispatch shows %s %s after the label's event was handed over, want todo", key, board.issue.Status)
	}
	board.moved("triage")

	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "caught-up", intake.DispatchConsumerPosition{AckFloorStream: target}, engine, admission); err != nil {
		t.Fatalf("apply the consumer's position at the target: %v", err)
	}
	if admission.Held() {
		t.Fatal("Held() = true once the consumer caught up, want the listing released")
	}
	runHandovers("the released listing")
	if todos := slices.DeleteFunc(slices.Clone(board.landed), func(status string) bool { return status != "todo" }); len(todos) != 1 || board.issue.Status != "triage" {
		t.Fatalf("Dispatch took the statuses %v on %s, which shows %s; want the label's one todo, and the person's triage to stand", board.landed, key, board.issue.Status)
	}
}

func TestPollHoldReleaseRetriesAFailedPositionRead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 5, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	reader := &failingPositionReader{failures: 3, position: intake.DispatchConsumerPosition{AckFloorStream: 5}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()

	testwait.Eventually(t, "the poll retries the failed read and eventually releases", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)

	reader.mu.Lock()
	calls := reader.calls
	reader.mu.Unlock()
	if calls <= reader.failures {
		t.Fatalf("reader calls = %d, want more than the %d injected failures: the poll must retry", calls, reader.failures)
	}
}

func TestPollHoldReleaseRetriesAFailedApplyOfAnUnchangedPosition(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 5, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	failing := &failingOnceHandler{}
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission, failing},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()

	testwait.Eventually(t, "the poll retries the failed apply of an unchanged position and eventually releases", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}

func TestPollHoldReleaseAppliesNoPositionShortOfTheTarget(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	const target = 40
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, target, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	for _, control := range []struct {
		name  string
		floor int64
	}{
		{"zero", 0},
		{"below-target", target - 1},
	} {
		positions := &positionCounter{admission: admission}
		if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "dispatch-position:control:"+control.name,
			intake.DispatchConsumerPosition{AckFloorStream: control.floor}, engine, admission, positions); err != nil {
			t.Fatalf("apply the %s control position: %v", control.name, err)
		}
		if short := positions.shortOf(target); !slices.Equal(short, []int64{control.floor}) {
			t.Fatalf("shortOf(%d) = %v, want [%d]: the check must reject the %s control position",
				target, short, control.floor, control.name)
		}
		if !admission.Held() {
			t.Fatalf("the %s short control position released the hold", control.name)
		}
	}

	reader := &movingPositionReader{reach: target}
	positions := &positionCounter{admission: admission}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission, positions},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()

	testwait.Eventually(t, "the poll releases the hold once the floor reaches the target", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "dispatch-position:control:released",
		intake.DispatchConsumerPosition{}, engine, admission, positions); err != nil {
		t.Fatalf("apply the released control position: %v", err)
	}

	if short := positions.shortOf(target); len(short) > 0 {
		t.Fatalf("counted %d position(s) short of target %d (ack floors %v), want none: the poll must apply no short position while held, and the counter must omit closing positions",
			len(short), target, short)
	}
	if reached := positions.count(); reached == 0 {
		t.Fatal("the poll applied no position, yet the hold released: the release must come from the reached position")
	}
}

type movingPositionReader struct {
	mu    sync.Mutex
	floor int64
	reach int64
}

func (r *movingPositionReader) DispatchPosition(context.Context) (intake.DispatchConsumerPosition, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.floor = min(r.floor+1, r.reach)
	return intake.DispatchConsumerPosition{AckFloorStream: r.floor}, nil
}

type positionCounter struct {
	admission *admit.Admission
	mu        sync.Mutex
	floors    []int64
}

func (c *positionCounter) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	position, ok := fact.(intake.DispatchConsumerPosition)
	if !ok || !c.admission.Held() {
		return intake.Result{}, nil
	}
	pg.OnCommit(ctx, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.floors = append(c.floors, position.AckFloorStream)
	})

	return intake.Result{}, nil
}

func (c *positionCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.floors)
}

func (c *positionCounter) shortOf(target int64) []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var short []int64
	for _, floor := range c.floors {
		if floor < target {
			short = append(short, floor)
		}
	}
	return short
}

type failingOnceHandler struct {
	mu     sync.Mutex
	failed bool
}

func (h *failingOnceHandler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.failed {
		h.failed = true
		return intake.Result{}, errors.New("injected apply failure")
	}
	return intake.Result{}, nil
}

type failingPositionReader struct {
	mu       sync.Mutex
	failures int
	calls    int
	position intake.DispatchConsumerPosition
	gate     chan struct{}
}

func (f *failingPositionReader) park() (release func()) {
	f.mu.Lock()
	gate := make(chan struct{})
	f.gate = gate
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		f.gate = nil
		f.mu.Unlock()
		close(gate)
	}
}

type pilotDispatch struct {
	noArtifacts
	summaries []dispatch.IssueSummary
	t         testing.TB
}

func (d *pilotDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return d.summaries, nil
}
func (d *pilotDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	return childrenIn(d.summaries, parent), nil
}
func (d *pilotDispatch) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *pilotDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *pilotDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *pilotDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}
func (d *pilotDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *pilotDispatch) PostComment(context.Context, string, string, string) error { return nil }
func (d *pilotDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return nil
}
func (d *pilotDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *pilotDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}
func (d *pilotDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *pilotDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "pilotDispatch", key, id)
}
func (d *pilotDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "pilotDispatch", project, id)
}
func (d *pilotDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *pilotDispatch) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *pilotDispatch) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *pilotDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *pilotDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *pilotDispatch) PutGatedSteps(context.Context, string, []string) error { return nil }
func (d *pilotDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *pilotDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *pilotDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *pilotDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
func (d *pilotDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

type filteringDispatch struct {
	noArtifacts
	summaries []dispatch.IssueSummary
	t         testing.TB
}

func (d *filteringDispatch) ListIssues(_ context.Context, _ string, statuses []string) ([]dispatch.IssueSummary, error) {
	if len(statuses) == 0 {
		return d.summaries, nil
	}
	wanted := make(map[string]struct{}, len(statuses))
	for _, status := range statuses {
		wanted[status] = struct{}{}
	}
	var filtered []dispatch.IssueSummary
	for _, summary := range d.summaries {
		if _, ok := wanted[summary.Status]; ok {
			filtered = append(filtered, summary)
		}
	}
	return filtered, nil
}
func (d *filteringDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	return childrenIn(d.summaries, parent), nil
}
func (d *filteringDispatch) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *filteringDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *filteringDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}
func (d *filteringDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}
func (d *filteringDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *filteringDispatch) PostComment(context.Context, string, string, string) error { return nil }
func (d *filteringDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return nil
}
func (d *filteringDispatch) ReleaseClaim(context.Context, string) error { return nil }
func (d *filteringDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}
func (d *filteringDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *filteringDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "filteringDispatch", key, id)
}
func (d *filteringDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "filteringDispatch", project, id)
}
func (d *filteringDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *filteringDispatch) WriteHandoff(context.Context, dispatch.HandoffWrite) (dispatch.Handoff, error) {
	return dispatch.Handoff{}, nil
}
func (d *filteringDispatch) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (d *filteringDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *filteringDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *filteringDispatch) PutGatedSteps(context.Context, string, []string) error {
	return nil
}
func (d *filteringDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *filteringDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *filteringDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *filteringDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
func (d *filteringDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

func TestReconcileHoldsAKeyTheBootListingShowsOutOfTheWorkflowStatusWindow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	url := workflowNATS(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the reconcile's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the reconcile's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	if _, err := js.Publish(context.Background(), "notifications.dispatch.issue.LEGION-EDGE.issue.created", []byte(`{"seq":1,"type":"issue.created","payload":{"status":"backlog"}}`)); err != nil {
		t.Fatalf("publish LEGION-EDGE's own pending event: %v", err)
	}

	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: record.NewStore(), admission: admission, engine: engine, handlers: []intake.Handler{engine, admission}, repositories: newRepositories("CAPTURE", ghrepo.Renames{}),
		dispatch: &filteringDispatch{summaries: []dispatch.IssueSummary{
			{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 2},
		}},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, consumers: consumers,
	}
	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !admission.Held() {
		t.Fatal("Held() = false after a boot listing showed a behind backlog key, want it held")
	}

	if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "seq1-created", intake.DispatchIssue{
		Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Seq: 1, Type: "issue.created", Status: "todo", Title: "edge", Rank: "A", HandedOver: true,
	}, w.handlers...); err != nil {
		t.Fatalf("apply the replayed todo-created event: %v", err)
	}

	var slotted bool
	if err := pool.QueryRow(context.Background(), "select exists(select 1 from slots where issue = $1)", "LEGION-EDGE").Scan(&slotted); err != nil {
		t.Fatalf("query LEGION-EDGE slot: %v", err)
	}
	if slotted {
		t.Fatal("LEGION-EDGE was admitted (an architect start queued) before the backlog event that stops it ever arrived, want it held")
	}
}

func TestReconcileOnThePilotsShapeAdmitsOnlyTheLabeledTodoRootQuickly(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	url := workflowNATS(t)
	conn := testnats.Connect(t, url)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.Publish(context.Background(), "notifications.dispatch.issue.OTHER-1.issue.updated", []byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`)); err != nil {
		t.Fatalf("publish another project's event: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the pilot's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the pilot's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}

	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	w := &workflowRuntime{
		pool: pool, records: record.NewStore(), admission: admission, engine: engine, handlers: []intake.Handler{engine, admission}, repositories: newRepositories("CAPTURE", ghrepo.Renames{}),
		// A listing Dispatch serves carries each issue's sequence and its eligibility. The boot writes the
		// committed order into the copy of Dispatch with the listing, so a row of the order whose eligibility
		// nothing reported would wait (R48), and the backlog root would stay out for that reason, not its status.
		dispatch: &pilotDispatch{summaries: []dispatch.IssueSummary{
			{Key: "CAPTURE-1", ResolvedRepo: "sjawhar/legion", Title: "todo root", Status: "todo", Rank: "A", HandedOver: true, Eligible: new(true), LastSeq: 1},
			{Key: "CAPTURE-2", ResolvedRepo: "sjawhar/legion", Title: "backlog root", Status: "backlog", Rank: "B", HandedOver: true, Eligible: new(true), LastSeq: 1},
		}},
		dispatchProject: "CAPTURE", consumers: consumers, bootID: "pilot-boot", log: log,
		holdPollInterval: 10 * time.Millisecond,
	}
	startFixtureOwedPasses(t, w)

	started := time.Now()
	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldRelease(ctx); close(done) }()

	testwait.Eventually(t, "the labeled todo root is admitted", func() bool {
		var slotted bool
		if err := pool.QueryRow(context.Background(), "select exists(select 1 from slots where issue = $1)", "CAPTURE-1").Scan(&slotted); err != nil {
			return false
		}
		return slotted
	})
	elapsed := time.Since(started)
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
	if elapsed > time.Second {
		t.Fatalf("admission took %s, want it quick", elapsed)
	}

	var backlogSlotted bool
	if err := pool.QueryRow(context.Background(), "select exists(select 1 from slots where issue = $1)", "CAPTURE-2").Scan(&backlogSlotted); err != nil {
		t.Fatalf("query CAPTURE-2 slot: %v", err)
	}
	if backlogSlotted {
		t.Fatal("the backlog root was admitted, want only the todo root")
	}
}
func (f *failingPositionReader) DispatchPosition(ctx context.Context) (intake.DispatchConsumerPosition, error) {
	f.mu.Lock()
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return intake.DispatchConsumerPosition{}, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failures {
		return intake.DispatchConsumerPosition{}, errors.New("injected transient failure")
	}
	return f.position, nil
}

func TestPollHoldReleaseWarnsWhenAHoldPersistsPastItsBound(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	var logBuf syncBuffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 5, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		holdPollInterval: 5 * time.Millisecond, holdWarnAfter: 20 * time.Millisecond, holdWarnEvery: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()

	testwait.Eventually(t, "the poll warns about a hold that has not released", func() bool {
		return strings.Contains(logBuf.String(), "admission: a hold has not released")
	})
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)

	msg := logBuf.String()
	if !strings.Contains(msg, "target=5") || !strings.Contains(msg, "ack_floor=0") {
		t.Fatalf("warn log = %q, want it to name the target and the ack floor", msg)
	}
}

func TestANewerLabeledEventInTheWindowBetweenReleasesCommitAndItsCommitHookIsRecordedThenPromoted(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)

	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-RACE", ResolvedRepo: "sjawhar/legion", Title: "race", Status: "todo", Rank: "A", HandedOver: false, LastSeq: 1},
	}, 10, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind unlabeled record, want it held")
	}

	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	reader := &failingPositionReader{failures: 1 << 20}
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	testwait.Eventually(t, "the poll to have observed the held admission at least once", func() bool {
		reader.mu.Lock()
		defer reader.mu.Unlock()
		return reader.calls > 0
	})

	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, func() {
			if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "label-added-in-race-window", intake.DispatchIssue{
				Key: "LEGION-RACE", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", Title: "race", Rank: "A", HandedOver: true,
			}, engine, admission); err != nil {
				t.Fatalf("apply the racing event: %v", err)
			}
			var recorded bool
			if err := pool.QueryRow(context.Background(), "select exists(select 1 from issues where key = $1)", "LEGION-RACE").Scan(&recorded); err != nil {
				t.Fatalf("query LEGION-RACE record: %v", err)
			}
			if !recorded {
				t.Fatal("LEGION-RACE not recorded in the race window, want it recorded despite pending still (momentarily) holding it")
			}
			var slotted bool
			if err := pool.QueryRow(context.Background(), "select exists(select 1 from slots where issue = $1)", "LEGION-RACE").Scan(&slotted); err != nil {
				t.Fatalf("query LEGION-RACE slot: %v", err)
			}
			if slotted {
				t.Fatal("LEGION-RACE already slotted before pending cleared, want it recorded but not yet promoted (that transaction's own promote still saw it held)")
			}
		})
		_, err := admission.Apply(ctx, tx, intake.DispatchConsumerPosition{AckFloorStream: 10})
		return err
	}); err != nil {
		t.Fatalf("apply position fact: %v", err)
	}

	if admission.Held() {
		t.Fatal("Held() = true after the commit hook ran, want the hold cleared")
	}

	waitPollClosingPass(t, pool)
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
	settleOwedPasses(t, pool, engine, admission)
	if holders := slotHolders(t, pool); !slices.Equal(holders, []string{"LEGION-RACE"}) {
		t.Fatalf("slot holders after the closing pass = %v, want LEGION-RACE alone", holders)
	}
}

func TestPollHoldReleaseRetriesAFailedClosingPass(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)

	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-RACE", ResolvedRepo: "sjawhar/legion", Title: "race", Status: "todo", Rank: "A", HandedOver: false, LastSeq: 1},
	}, 10, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind unlabeled record, want it held")
	}

	failing := &failingOnceHandler{}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission, failing},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	reader := &failingPositionReader{failures: 1 << 20}
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	testwait.Eventually(t, "the poll to have observed the held admission at least once", func() bool {
		reader.mu.Lock()
		defer reader.mu.Unlock()
		return reader.calls > 0
	})

	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		pg.OnCommit(ctx, func() {
			if _, err := intake.ApplyFact(context.Background(), pool, "dispatch", "label-added-in-race-window", intake.DispatchIssue{
				Key: "LEGION-RACE", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", Title: "race", Rank: "A", HandedOver: true,
			}, engine, admission); err != nil {
				t.Fatalf("apply the racing event: %v", err)
			}
		})
		_, err := admission.Apply(ctx, tx, intake.DispatchConsumerPosition{AckFloorStream: 10})
		return err
	}); err != nil {
		t.Fatalf("apply position fact: %v", err)
	}
	if admission.Held() {
		t.Fatal("Held() = true after the commit hook ran, want the hold cleared")
	}

	waitPollClosingPass(t, pool)
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
	settleOwedPasses(t, pool, engine, admission)
	if holders := slotHolders(t, pool); !slices.Equal(holders, []string{"LEGION-RACE"}) {
		t.Fatalf("slot holders after the closing pass = %v, want LEGION-RACE alone", holders)
	}
}

func waitPollClosingPass(t *testing.T, pool *store.Pool) {
	t.Helper()
	testwait.Eventually(t, "the poll commits its closing pass", func() bool {
		var committed bool
		err := pool.QueryRow(t.Context(), `select exists(select 1 from processed_events
			where source = 'dispatch' and event_id like 'dispatch-position:CAPTURE:test-boot:closing:%')`).Scan(&committed)
		if err != nil {
			t.Fatalf("read the closing pass: %v", err)
		}
		return committed
	})
}

// reconcileAdmission runs the boot's listing as reconcileListing does: blockers.Reconcile writes
// the listing into the copy of Dispatch, and admission decides in the same transaction. A listing
// Dispatch serves always carries each issue's `eligible` (R68), so a summary written before that
// field gets Dispatch's eligible answer here, as seedIssueAt gives every seed; with no copy row an
// issue waits like one Dispatch reports not eligible (R48).
func reconcileAdmission(t *testing.T, pool *store.Pool, admission *admit.Admission, summaries []dispatch.IssueSummary, target int64, position intake.DispatchConsumerPosition) {
	t.Helper()
	served := slices.Clone(summaries)
	listed := make([]intake.DispatchIssue, len(served))
	for i := range served {
		if served[i].Eligible == nil {
			served[i].Eligible = new(true)
		}
		listed[i] = intake.ListedIssue(served[i])
	}
	if err := store.TransactScoped(context.Background(), pool, "the boot's reconcile", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		for _, summary := range served {
			if err := blockers.Reconcile(ctx, tx, record.NewStore(), claim.ProjectOfKey(summary.Key), []dispatch.IssueSummary{summary}, nil); err != nil {
				return err
			}
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, listed, target, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

const (
	holdingMessage   = "admission reconcile: holding roots for the Dispatch consumer to reach a stream position"
	releaseMessage   = "admission: the Dispatch consumer has caught up; releasing held roots"
	slotTakenMessage = "admission: slot taken"
)

func TestAHeldRootKeepsItsPlaceOnTheRuntimeWhileTheRootBehindItTakesAFreeSlot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	js := workflowJetStream(t, workflowNATS(t))
	logged := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logged, nil))
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the held root's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the held root's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}

	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 2, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range []struct{ key, rank string }{{"LEGION-HELD", "A"}, {"LEGION-NEXT", "B"}} {
			if err := recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
				Key: seed.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: seed.key, Tree: seed.key, Phase: phase.Admitted,
				Generation: 1, Status: "todo", Rank: seed.rank, HandedOver: true, LastDispatchSeq: 1,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed roots: %v", err)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-HELD", ResolvedRepo: "sjawhar/legion", Title: "LEGION-HELD", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
		{Key: "LEGION-NEXT", ResolvedRepo: "sjawhar/legion", Title: "LEGION-NEXT", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1},
	}, 1000, intake.DispatchConsumerPosition{AckFloorStream: 0, Idle: false})
	settleOwedPasses(t, pool, engine, admission)

	if !admission.Held() {
		t.Fatal("Held() = false after the boot read of a record behind Dispatch, want it held")
	}
	if slotted := strings.Join(tickSlotted(t, pool), ","); slotted != "LEGION-NEXT" {
		t.Fatalf("slots after the boot pass = %q, want LEGION-NEXT alone: the held root keeps its place and the root behind it takes a free slot", slotted)
	}
	booted := logged.String()
	if !strings.Contains(booted, holdingMessage) {
		t.Fatalf("the boot pass logged no hold:\n%s", booted)
	}

	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: consumers,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldRelease(ctx); close(done) }()

	testwait.Eventually(t, "the held root takes the free slot once the quiet stream's idle ticker releases it", func() bool {
		return slices.Contains(tickSlotted(t, pool), "LEGION-HELD")
	})
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)

	text := logged.String()
	var releaseLine string
	var takenBefore, takenAfter []string
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.Contains(line, releaseMessage):
			releaseLine = line
		case strings.Contains(line, slotTakenMessage) && releaseLine == "":
			takenBefore = append(takenBefore, line)
		case strings.Contains(line, slotTakenMessage):
			takenAfter = append(takenAfter, line)
		}
	}
	if releaseLine == "" {
		t.Fatalf("the log names no release of the hold:\n%s", text)
	}
	if len(takenBefore) != 1 || !strings.Contains(takenBefore[0], "issue=LEGION-NEXT") {
		t.Fatalf("slot taken lines before the release = %v, want LEGION-NEXT's alone: the held root takes no slot while it is held", takenBefore)
	}
	if !strings.Contains(releaseLine, "admitted=1") {
		t.Fatalf("release line = %q, want admitted=1: the release itself admits the root it held", releaseLine)
	}
	if len(takenAfter) != 1 || !strings.Contains(takenAfter[0], "issue=LEGION-HELD") {
		t.Fatalf("slot taken lines after the release = %v, want LEGION-HELD's alone", takenAfter)
	}
	if slotted := strings.Join(tickSlotted(t, pool), ","); slotted != "LEGION-HELD,LEGION-NEXT" {
		t.Fatalf("slots after the release = %q, want LEGION-HELD and LEGION-NEXT", slotted)
	}
}
