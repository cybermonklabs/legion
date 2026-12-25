package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	held := dispatch.IssueSummary{Key: "CAPTURE-1", ResolvedRepo: liveRepo, Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
	seedHoldReleaseRoot(t, pool, records, held)
	const target = 1000
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{held}, target, intake.DispatchConsumerPosition{})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	feed := openHoldReleaseDispatch(t, pool, log)
	handlers := []intake.Handler{blockers.NewMirror(records, "CAPTURE"), engine, admission}
	feed.consumeUpdate(t, feed.publishUpdate(t, held), target, handlers)
	if !admission.HoldsIssue(held.Key) {
		t.Fatalf("%s released before the quiet poll checked its revision", held.Key)
	}

	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: handlers,
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: feed.consumers, dispatch: feed.client,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldRelease(ctx); close(done) }()

	testwait.Eventually(t, "the quiet stream's poll to release the root whose update applied", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}

func TestPollHoldReleaseKeepsOtherRootHeldWhenOneEventIsGivenUp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, pinned, lagging = "LEGION", "LEGION-301", "LEGION-302"
	const giveUpDeliveries = 3
	pool := isolatedOutboxPool(t)
	js := workflowJetStream(t, workflowNATS(t))
	board := newLiveDispatch(t, project)
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	board.listing()
	roots := []struct{ key, rank string }{{pinned, "A"}, {lagging, "B"}}
	var pinnedEvent json.RawMessage
	var pinnedID, laggingID string
	for _, root := range roots {
		board.show(root.key, "todo")
		board.sequence(root.key, root.rank, 2)
		raw, id := board.storeNext(map[string]any{
			"issue_key": root.key, "project": project, "seq": 2, "type": "issue.updated", "notify": true,
			"actor": map[string]string{"kind": "user", "id": "operator"},
			"payload": map[string]any{"key": root.key, "status": "todo", "rank": root.rank, "title": root.key,
				"labels": []string{"legion"}, "last_seq": 2, "resolved_repo": liveRepo, "changed": []string{"title"}},
		})
		board.logEvents(root.key, raw)
		if root.key == pinned {
			pinnedEvent, pinnedID = raw, id
		} else {
			laggingID = id
		}
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: project, Repositories: []ghrepo.Repository{ghrepo.MustParse(liveRepo)}, AckWait: time.Second, Logger: log,
		NakDelay: 10 * time.Millisecond, NakDelayCap: 40 * time.Millisecond, GiveUpDeliveries: giveUpDeliveries, GiveUpAfter: 300 * time.Millisecond,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}

	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 2, project, log)
	var failures atomic.Int64
	failing := applyFunc(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == pinned && issue.Seq == 2 {
			failures.Add(1)
			return intake.Result{}, errors.New("the pinned event's handling fails every time")
		}
		return engine.Apply(ctx, tx, fact)
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, root := range roots {
			if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{
				Key: root.key, Tree: root.key, Project: project, Title: "before the update", Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
				Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: root.rank, HandedOver: true, LastDispatchSeq: 1,
			}); err != nil {
				return err
			}
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{
				Key: root.key, Project: project, Seq: 1, Applied: true,
				Status: record.Carry("todo"), Rank: record.Carry(root.rank), Labels: record.Carry([]string{"legion"}),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed roots and their applied revisions: %v", err)
	}

	subject := "notifications.dispatch.issue." + project + "." + pinned + ".issue.updated"
	publishEnvelopeOn(t, js, subject, "dispatch", pinnedID, string(pinnedEvent))
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target == 0 {
		t.Fatalf("read the shared boot target: %d (%v)", target, err)
	}
	position, err := consumers.DispatchPosition(ctx)
	if err != nil || position.AckFloorStream >= target || position.Idle {
		t.Fatalf("position before delivery = %+v (%v), want busy below target %d", position, err, target)
	}
	listed, err := client.ListIssues(ctx, project, []string{"todo"})
	if err != nil || len(listed) != 2 {
		t.Fatalf("boot listing = %+v (%v), want both roots", listed, err)
	}
	reconcileAdmission(t, pool, admission, listed, target, position)
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{failing, admission},
		dispatchProject: project, bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: consumers, dispatch: client,
	}
	drainFixtureRank(t, pool, admission, client, w.handlers...)
	if err := w.releaseCaughtUpKeys(ctx, position); err != nil {
		t.Fatalf("check held roots before the consumer reaches the target: %v", err)
	}
	if reads := board.issueLogReads(lagging); !slices.Contains(reads, lagging+">1") {
		t.Fatalf("pre-floor reads of %s = %v, want history after its applied revision 1", lagging, reads)
	}
	if slots := slotHolders(t, pool); !admission.HoldsIssue(pinned) || !admission.HoldsIssue(lagging) || len(slots) != 0 {
		t.Fatalf("before floor %d, holds = %t/%t and slots = %v, want both roots held and no slots",
			target, admission.HoldsIssue(pinned), admission.HoldsIssue(lagging), slots)
	}

	run, cancel := context.WithCancel(ctx)
	consumed := make(chan error, 1)
	go func() { consumed <- consumers.Run(run, w.handlers...) }()
	polled := make(chan struct{})
	go func() { w.pollHoldRelease(run); close(polled) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the hold-release poll to return after its cancel", polled)
		if err := testwait.Receive(t, "the consumers' run to return after its cancel", consumed); err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	testwait.Eventually(t, "the real acknowledgement floor to reach the shared target", func() bool {
		position, err := consumers.DispatchPosition(ctx)
		if err != nil {
			t.Fatalf("read Dispatch position after retry: %v", err)
		}
		return position.AckFloorStream >= target
	})
	var receiptSubject []byte
	var eventSource, eventID, reason string
	var givenUp bool
	var deliveries int
	if err := pool.QueryRow(ctx, `select subject, coalesce(event_source, ''), coalesce(event_id, ''), coalesce(give_up_reason, ''),
			given_up_at is not null, deliveries from intake_failures where project = $1 and consumer = $2 and stream_seq = $3`,
		project, "legion-go-"+project+"-dispatch", target).Scan(&receiptSubject, &eventSource, &eventID, &reason, &givenUp, &deliveries); err != nil {
		t.Fatalf("read the give-up at stream sequence %d: %v", target, err)
	}
	if !givenUp || reason != string(record.GiveUpBound) || string(receiptSubject) != subject || eventSource != "dispatch" || eventID != pinnedID {
		t.Fatalf("give-up at %d = %t %q for %s %s on %s, want bound for dispatch %s on %s",
			target, givenUp, reason, eventSource, eventID, receiptSubject, pinnedID, subject)
	}
	if calls := failures.Load(); calls < giveUpDeliveries || deliveries < giveUpDeliveries {
		t.Fatalf("the pinned event was handled %d times with %d deliveries, want at least %d of each", calls, deliveries, giveUpDeliveries)
	}

	testwait.Eventually(t, "the root whose event was given up to release", func() bool { return !admission.HoldsIssue(pinned) })
	drainFixtureRank(t, pool, admission, client, w.handlers...)
	var applied int64
	var otherGiveUp bool
	if err := pool.QueryRow(ctx, `select applied_seq, exists (select 1 from intake_failures where event_id = $2 and given_up_at is not null)
			from dispatch_issues where key = $1`, lagging, laggingID).Scan(&applied, &otherGiveUp); err != nil {
		t.Fatalf("read the other root's event progress: %v", err)
	}
	if applied != 1 || otherGiveUp {
		t.Fatalf("%s has applied sequence %d and give-up %t, want sequence 1 and no give-up of its update", lagging, applied, otherGiveUp)
	}
	if slots, held := slotHolders(t, pool), admission.HoldsIssue(lagging); !held || !slices.Equal(slots, []string{pinned}) {
		t.Fatalf("after %s's give-up, %s held = %t and slots = %v, want it held and only %s slotted", pinned, lagging, held, slots, pinned)
	}
}

func TestPollHoldReleaseReleasesBootHoldBeforeFirstTick(t *testing.T) {
	t.Parallel()
	const root = "CAPTURE-1"
	const bound = 5 * time.Second
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	held := dispatch.IssueSummary{Key: root, ResolvedRepo: liveRepo, Title: "held at restart", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
	seedHoldReleaseRoot(t, pool, records, held)
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{held}, 5, intake.DispatchConsumerPosition{})
	if !admission.HoldsIssue(root) {
		t.Fatalf("%s is not held after reconcile", root)
	}
	if issue := readIssue(t, pool, root); issue == nil || issue.LastDispatchSeq != 1 {
		t.Fatalf("the held record after reconcile = %+v, want Dispatch sequence 1", issue)
	}

	feed := openHoldReleaseDispatch(t, pool, log)
	feed.giveUpUpdate(t, pool, records, held)
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: time.Hour,
		consumers: feed.consumers, dispatch: feed.client,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.pollHoldReleaseWith(ctx, reader)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the hold-release poll to return after its cancel", done)
	})

	testwait.WithinPolling(t, bound, 20*time.Millisecond, "the first Dispatch position read before the hour-long poll tick", func() bool {
		reader.mu.Lock()
		defer reader.mu.Unlock()
		return reader.calls > 0
	})
	testwait.WithinPolling(t, bound, 20*time.Millisecond, root+" to be released by the first Dispatch proof", func() bool {
		return !admission.HoldsIssue(root)
	})
	if issue := readIssue(t, pool, root); issue == nil || issue.LastDispatchSeq != 2 {
		t.Fatalf("the released record = %+v, want Dispatch sequence 2", issue)
	}
}

func TestPollHoldReleaseRetriesAFailedPositionRead(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	held := dispatch.IssueSummary{Key: "CAPTURE-1", ResolvedRepo: liveRepo, Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
	seedHoldReleaseRoot(t, pool, records, held)
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{held}, 5, intake.DispatchConsumerPosition{})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	feed := openHoldReleaseDispatch(t, pool, log)
	feed.giveUpUpdate(t, pool, records, held)
	reader := &failingPositionReader{failures: 3, position: intake.DispatchConsumerPosition{AckFloorStream: 5}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 20 * time.Millisecond,
		consumers: feed.consumers, dispatch: feed.client,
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
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	held := dispatch.IssueSummary{Key: "CAPTURE-1", ResolvedRepo: liveRepo, Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
	seedHoldReleaseRoot(t, pool, records, held)
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{held}, 5, intake.DispatchConsumerPosition{})
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind record, want it held")
	}

	feed := openHoldReleaseDispatch(t, pool, log)
	feed.giveUpUpdate(t, pool, records, held)
	failing := &failingOnceHandler{}
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true}}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission, failing},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 20 * time.Millisecond,
		consumers: feed.consumers, dispatch: feed.client,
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
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	held := dispatch.IssueSummary{Key: "CAPTURE-1", ResolvedRepo: liveRepo, Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
	seedHoldReleaseRoot(t, pool, records, held)
	const target = 40
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{held}, target, intake.DispatchConsumerPosition{})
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

	feed := openHoldReleaseDispatch(t, pool, log)
	feed.giveUpUpdate(t, pool, records, held)
	reader := &movingPositionReader{reach: target}
	positions := &positionCounter{admission: admission}
	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission, positions},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 5 * time.Millisecond,
		consumers: feed.consumers, dispatch: feed.client,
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
		dispatch: &pilotDispatch{summaries: []dispatch.IssueSummary{
			{Key: "CAPTURE-1", ResolvedRepo: "sjawhar/legion", Title: "todo root", Status: "todo", Rank: "A", HandedOver: true},
			{Key: "CAPTURE-2", ResolvedRepo: "sjawhar/legion", Title: "backlog root", Status: "backlog", Rank: "B", HandedOver: true},
		}},
		dispatchProject: "CAPTURE", consumers: consumers, bootID: "pilot-boot", log: log,
		holdPollInterval: 10 * time.Millisecond,
	}
	startFixtureRankReader(t, w)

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
		position, err := heldSnapshotPosition(ctx, tx, admission, "LEGION-RACE", 1)
		if err != nil {
			return err
		}
		_, err = admission.Apply(ctx, tx, position)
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
	drainFixtureRank(t, pool, admission, &outboxDispatch{}, engine, admission)
	if holders := slotHolders(t, pool); !slices.Equal(holders, []string{"LEGION-RACE"}) {
		t.Fatalf("slot holders after the closing pass and rank read = %v, want LEGION-RACE alone", holders)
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
		position, err := heldSnapshotPosition(ctx, tx, admission, "LEGION-RACE", 1)
		if err != nil {
			return err
		}
		_, err = admission.Apply(ctx, tx, position)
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
	drainFixtureRank(t, pool, admission, &outboxDispatch{}, engine, admission)
	if holders := slotHolders(t, pool); !slices.Equal(holders, []string{"LEGION-RACE"}) {
		t.Fatalf("slot holders after the closing pass and rank read = %v, want LEGION-RACE alone", holders)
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

func reconcileAdmission(t *testing.T, pool *store.Pool, admission *admit.Admission, summaries []dispatch.IssueSummary, target int64, position intake.DispatchConsumerPosition) {
	t.Helper()
	listed := make([]intake.DispatchIssue, len(summaries))
	for i, summary := range summaries {
		listed[i] = intake.ListedIssue(summary)
	}
	if err := store.TransactScoped(context.Background(), pool, "the boot's reconcile", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, listed, target, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func heldSnapshotPosition(ctx context.Context, tx pgx.Tx, admission *admit.Admission, key string, revision int64) (intake.DispatchConsumerPosition, error) {
	target, candidates, err := admission.HoldCandidates(ctx, tx)
	if err != nil {
		return intake.DispatchConsumerPosition{}, err
	}
	hold, held := candidates[key]
	if !held || hold.ListedSeq != revision || hold.AppliedSeq >= revision {
		return intake.DispatchConsumerPosition{}, fmt.Errorf("held snapshot of %s at revision %d: candidate is %+v (held %t)", key, revision, hold, held)
	}
	hold.CheckedSeq, hold.SnapshotSeq = revision, revision
	return intake.DispatchConsumerPosition{
		AckFloorStream: target,
		HoldProof:      &intake.DispatchHoldProof{Target: target, Keys: map[string]intake.DispatchHold{key: hold}},
	}, nil
}

func seedHoldReleaseRoot(t *testing.T, pool *store.Pool, records *record.Postgres, root dispatch.IssueSummary) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{
			Key: root.Key, Repo: root.ResolvedRepo, DefaultBranch: "main", GitHubRepo: root.ResolvedRepo,
			Project: "CAPTURE", Title: root.Title, Tree: root.Key, Phase: phase.Admitted, Generation: 1,
			Status: "todo", DispatchStatus: "todo", Rank: root.Rank, HandedOver: true, LastDispatchSeq: 1,
		}); err != nil {
			return err
		}
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: root.Key, Project: "CAPTURE", Seq: 1, Applied: true,
			Status: record.Carry("todo"), Rank: record.Carry(root.Rank), Labels: record.Carry([]string{dispatch.LegionLabel}),
		})
	}); err != nil {
		t.Fatalf("seed %s and its applied revision: %v", root.Key, err)
	}
}

type holdReleaseDispatch struct {
	board     *liveDispatch
	client    *dispatch.HTTPClient
	consumers *intake.Consumers
	stream    jetstream.Stream
	js        jetstream.JetStream
}

func openHoldReleaseDispatch(t *testing.T, pool *store.Pool, log *slog.Logger) *holdReleaseDispatch {
	t.Helper()
	const project = "CAPTURE"
	js := workflowJetStream(t, workflowNATS(t))
	board := newLiveDispatch(t, project)
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	consumers, err := intake.OpenConsumers(t.Context(), js, pool, intake.ConsumerSpec{
		Project: project, Repositories: []ghrepo.Repository{ghrepo.MustParse(liveRepo)}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatalf("open hold-release consumers: %v", err)
	}
	stream, err := js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the hold-release stream: %v", err)
	}
	return &holdReleaseDispatch{board: board, client: client, consumers: consumers, stream: stream, js: js}
}

func (d *holdReleaseDispatch) publishUpdate(t *testing.T, issue dispatch.IssueSummary) record.IntakeMessage {
	t.Helper()
	d.board.place(issue.Key, issue.Status, "", issue.HandedOver)
	d.board.sequence(issue.Key, issue.Rank, issue.LastSeq)
	raw, id := d.board.storeNext(map[string]any{
		"issue_key": issue.Key, "project": d.board.project, "seq": issue.LastSeq, "type": "issue.updated", "notify": true,
		"actor": map[string]string{"kind": "user", "id": "operator"},
		"payload": map[string]any{"key": issue.Key, "status": issue.Status, "rank": issue.Rank, "title": issue.Title,
			"labels": liveDispatchLabels(issue.HandedOver), "last_seq": issue.LastSeq, "resolved_repo": issue.ResolvedRepo, "changed": []string{"title"}},
	})
	d.board.logEvents(issue.Key, raw)
	subject := "notifications.dispatch.issue." + d.board.project + "." + issue.Key + ".issue.updated"
	publishEnvelopeOn(t, d.js, subject, "dispatch", id, string(raw))
	message, err := d.stream.GetLastMsgForSubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("read the published update of %s: %v", issue.Key, err)
	}
	return record.IntakeMessage{
		Project: d.board.project, Consumer: "legion-go-" + d.board.project + "-dispatch", Subject: message.Subject,
		StreamSeq: message.Sequence, StreamCreated: d.stream.CachedInfo().Created, StoredAt: message.Time,
		Headers: record.IntakeHeaders(message.Header), Payload: message.Data, EventSource: "dispatch", EventID: id,
	}
}

func (d *holdReleaseDispatch) giveUpUpdate(t *testing.T, pool *store.Pool, records *record.Postgres, issue dispatch.IssueSummary) {
	t.Helper()
	message := d.publishUpdate(t, issue)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		now := time.Now()
		const failure = "the update could not be applied"
		noted, err := records.NoteFailure(ctx, tx, message, 3, failure, now)
		if err != nil {
			return err
		}
		if _, given, err := records.GiveUpIntakeMessage(ctx, tx, d.board.project, noted.ID, record.GiveUpBound, failure, now); err != nil {
			return err
		} else if !given {
			return fmt.Errorf("intake failure %d was not given up", noted.ID)
		}
		return nil
	}); err != nil {
		t.Fatalf("give up the update of %s: %v", issue.Key, err)
	}
}

func (d *holdReleaseDispatch) consumeUpdate(t *testing.T, message record.IntakeMessage, target int64, handlers []intake.Handler) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { result <- d.consumers.Run(ctx, handlers...) }()
	defer func() {
		cancel()
		if err := testwait.Receive(t, "the hold-release consumer to return", result); err != nil {
			t.Errorf("consume the update: %v", err)
		}
	}()
	testwait.Eventually(t, "the Dispatch consumer to acknowledge the update and become idle below the target", func() bool {
		position, err := d.consumers.DispatchPosition(ctx)
		if err != nil {
			t.Fatalf("read the Dispatch position after the update: %v", err)
		}
		return position.Idle && position.AckFloorStream >= int64(message.StreamSeq) && position.AckFloorStream < target
	})
}

const slotTakenMessage = "admission: slot taken"

func TestAHeldRootKeepsItsPlaceOnTheRuntimeWhileTheRootBehindItTakesAFreeSlot(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	const target = 1000
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	feed := openHoldReleaseDispatch(t, pool, log)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", log)
	handlers := []intake.Handler{blockers.NewMirror(records, "CAPTURE"), engine, admission}
	held := dispatch.IssueSummary{Key: "CAPTURE-1", ResolvedRepo: liveRepo, Title: "held", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2}
	next := dispatch.IssueSummary{Key: "CAPTURE-2", ResolvedRepo: liveRepo, Title: "next", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1}
	for _, root := range []dispatch.IssueSummary{held, next} {
		seedHoldReleaseRoot(t, pool, records, root)
	}
	reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{held, next}, target, intake.DispatchConsumerPosition{})
	feed.board.show(next.Key, next.Status)
	feed.board.sequence(next.Key, next.Rank, next.LastSeq)
	feed.consumeUpdate(t, feed.publishUpdate(t, held), target, handlers)
	drainFixtureRank(t, pool, admission, feed.client, handlers...)

	if !admission.HoldsIssue(held.Key) || admission.HoldsIssue(next.Key) {
		t.Fatalf("holds after boot = %t/%t, want only %s held", admission.HoldsIssue(held.Key), admission.HoldsIssue(next.Key), held.Key)
	}
	if slotted := slotHolders(t, pool); !slices.Equal(slotted, []string{next.Key}) {
		t.Fatalf("slots after boot = %v, want only %s while %s is held", slotted, next.Key, held.Key)
	}

	w := &workflowRuntime{
		pool: pool, admission: admission, handlers: handlers,
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log,
		holdPollInterval: 20 * time.Millisecond, consumers: feed.consumers, dispatch: feed.client,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldRelease(ctx); close(done) }()

	testwait.Eventually(t, "the held root takes the free slot once the quiet poll confirms its revision", func() bool {
		return slices.Contains(tickSlotted(t, pool), held.Key)
	})
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)

	if admission.HoldsIssue(held.Key) {
		t.Fatalf("%s still held after the quiet poll confirmed its revision and gave it the slot", held.Key)
	}
	if slotted := slotHolders(t, pool); !slices.Equal(slotted, []string{held.Key, next.Key}) {
		t.Fatalf("slots after the release = %v, want both %s and %s", slotted, held.Key, next.Key)
	}
}

func TestBootReadmitsTheCaughtUpRootWhileTheDispatchBacklogRemains(t *testing.T) {
	t.Parallel()
	bootReadmitsCaughtUpRoot(t, "", false)
}

func TestBootReadmitsARootWithACommentAfterItsLastIssueUpdate(t *testing.T) {
	t.Parallel()
	bootReadmitsCaughtUpRoot(t, "comment.created", false)
}

func TestBootReadmitsARootWithACheckAfterItsLastIssueUpdate(t *testing.T) {
	t.Parallel()
	bootReadmitsCaughtUpRoot(t, "check.state_changed", false)
}

func TestBootKeepsTheRootHeldWhenDispatchChangesBeforeTheGrant(t *testing.T) {
	t.Parallel()
	bootReadmitsCaughtUpRoot(t, "", true)
}

func bootReadmitsCaughtUpRoot(t *testing.T, tail string, changeBeforeGrant bool) {
	t.Helper()
	ctx := t.Context()
	p := newLiveProofWith(t, workflowNATS(t), false, true)
	p.cfg.AdmissionCap = 2
	p.cfg.WorkerRPCTimeout = time.Minute
	project := p.cfg.Project
	returned, removing := project+"-501", project+"-502"
	first, later := project+"-503", project+"-504"
	runtime := func() overrides {
		o := fakeRuntime(fake.NewRuntime(), &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.githubAPI = admissionIssuesGitHub(t)
		return o
	}
	startDaemon(t, p.cfg, runtime()).stop()
	rebindHeldPorts(t, &p.cfg)

	type root struct{ key, rank string }
	for _, r := range []root{{returned, "A"}, {removing, "B"}} {
		p.board.show(r.key, "todo")
		p.board.sequence(r.key, r.rank, 2)
		p.board.retainStatusChange(r.key, 2, "todo", "", false)
	}
	var tailPayload map[string]any
	switch tail {
	case "comment.created":
		tailPayload = map[string]any{"id": "ordinary-comment", "body": "The latest update is ready."}
	case "check.state_changed":
		tailPayload = map[string]any{"issue": returned, "repo": liveRepo, "head": strings.Repeat("a", 40),
			"checks": []string{"smoke"}, "check": "smoke", "state": "yes"}
	}
	if tailPayload != nil {
		p.board.sequence(returned, "A", 3)
	}
	p.board.listing()
	if err := store.Transact(ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, r := range []root{{returned, "A"}, {removing, "B"}} {
			if err := recordtest.WriteIssue(ctx, tx, p.records, record.Issue{
				Key: r.key, Tree: r.key, Project: project, Title: r.key, Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
				OwnState: record.IssueAdmitted, Generation: 1, TreeGeneration: 1, Phase: phase.Done, Status: "backlog",
				DispatchStatus: "backlog", Rank: r.rank, HandedOver: true, LastDispatchSeq: 1,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	type deliveryGate struct {
		arrived chan struct{}
		allow   chan struct{}
		signal  func()
		release func()
	}
	gates := map[string]deliveryGate{}
	for _, key := range []string{first, later} {
		arrived, allow := make(chan struct{}), make(chan struct{})
		gates["/api/v1/issues/"+key+"/events"] = deliveryGate{
			arrived, allow, sync.OnceFunc(func() { close(arrived) }), sync.OnceFunc(func() { close(allow) }),
		}
	}
	var raceArmed, issueChanged, grantRefused atomic.Bool
	changeIssue := sync.OnceFunc(func() {
		p.board.place(returned, "todo", "", false)
		p.board.retainIssueUpdate(returned, 3, "todo", "", false, "labels")
		p.board.sequence(returned, "A", 3)
		issueChanged.Store(true)
	})
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if gate, ok := gates[req.URL.Path]; ok && req.URL.Query().Has("ids") {
			gate.signal()
			select {
			case <-gate.allow:
			case <-req.Context().Done():
				return
			}
		}
		if changeBeforeGrant && raceArmed.Load() {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+returned && req.URL.RawQuery == "exclude=artifacts" && !issueChanged.Load():
				snapshot := httptest.NewRecorder()
				p.board.ServeHTTP(snapshot, req)
				var row struct {
					LastSeq int64 `json:"last_seq"`
				}
				if err := json.Unmarshal(snapshot.Body.Bytes(), &row); snapshot.Code != http.StatusOK || err != nil || row.LastSeq != 2 {
					t.Errorf("issued row before the label removal = %s (status %d), error %v, want sequence 2", snapshot.Body, snapshot.Code, err)
					http.Error(w, "invalid issue row fixture", http.StatusInternalServerError)
					return
				}
				changeIssue()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(snapshot.Body.Bytes())
				return
			case req.Method == http.MethodPatch && req.URL.Path == "/api/v1/issues/"+returned:
				reply := httptest.NewRecorder()
				p.board.ServeHTTP(reply, req)
				if reply.Code == http.StatusConflict {
					grantRefused.Store(true)
				}
				for name, values := range reply.Header() {
					w.Header()[name] = values
				}
				w.WriteHeader(reply.Code)
				_, _ = w.Write(reply.Body.Bytes())
				return
			}
		}
		p.board.ServeHTTP(w, req)
	})))
	t.Cleanup(server.Close)
	p.cfg.DispatchURL = server.URL

	send := func(key, status, rank string, seq int64, labels, changed []string) {
		p.publishDispatch("notifications.dispatch.issue."+project+"."+key+".issue.updated", map[string]any{
			"issue_key": key, "project": project, "seq": seq, "type": "issue.updated", "notify": true,
			"actor": map[string]string{"kind": "user", "id": "operator"},
			"payload": map[string]any{"key": key, "status": status, "rank": rank, "title": key,
				"labels": labels, "last_seq": seq, "resolved_repo": liveRepo, "changed": changed},
		})
	}
	send(first, "triage", "Y", 1, []string{}, []string{"labels"})
	send(returned, "todo", "A", 2, []string{"legion"}, []string{"status"})
	send(removing, "todo", "B", 2, []string{"legion"}, []string{"status"})
	send(later, "triage", "Z", 1, []string{}, []string{"labels"})
	if tailPayload != nil {
		stored, id := p.board.storeNext(map[string]any{
			"issue_key": returned, "project": project, "seq": 3, "type": tail, "notify": true,
			"actor": map[string]string{"kind": "user", "id": "operator"}, "payload": tailPayload,
		})
		p.board.mu.Lock()
		p.board.retained[returned] = append(p.board.retained[returned], liveDispatchEvent{seq: 3, raw: stored})
		p.board.mu.Unlock()
		p.publishEnvelope("notifications.dispatch.issue."+project+"."+returned+"."+tail, "dispatch", id, string(stored))
	}
	send(removing, "todo", "B", 3, []string{}, []string{"labels"})

	const backlog = 512
	const streamName = "ENVOY_NOTIFICATIONS"
	for i := range backlog {
		p.publishDispatch("notifications.dispatch.issue."+project+"."+later+".comment.created", map[string]any{
			"issue_key": later, "project": project, "seq": i + 2, "type": "comment.created", "notify": true,
			"actor":   map[string]string{"kind": "user", "id": "operator"},
			"payload": map[string]any{"id": "backlog", "body": "An unrelated comment."},
		})
	}
	stream, err := p.js.Stream(ctx, streamName)
	if err != nil {
		t.Fatal(err)
	}
	target := stream.CachedInfo().State.LastSeq
	consumer, err := stream.Consumer(ctx, "legion-go-"+project+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	position := func() *jetstream.ConsumerInfo {
		t.Helper()
		info, err := consumer.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	firstGate, laterGate := gates["/api/v1/issues/"+first+"/events"], gates["/api/v1/issues/"+later+"/events"]
	defer firstGate.release()
	defer laterGate.release()
	daemon := startDaemon(t, p.cfg, runtime())
	testwait.Receive(t, "the first pending event stops the consumer", firstGate.arrived)
	if slots := tickSlotted(t, p.st.Pool()); len(slots) != 0 {
		t.Fatalf("the boot listing took slots before any returned event applied: %v", slots)
	}
	raceArmed.Store(true)
	firstGate.release()
	testwait.Receive(t, "both roots' returned events were delivered before the later gate", laterGate.arrived)
	for _, key := range []string{returned, removing} {
		var last, applied int64
		if err := p.st.Pool().QueryRow(ctx, `select i.last_dispatch_seq, d.applied_seq
			from issues i join dispatch_issues d on d.key = i.key where i.key = $1`, key).Scan(&last, &applied); err != nil {
			t.Fatalf("read %s after its event and before the pending removal: %v", key, err)
		}
		if last != 2 || applied != 2 {
			t.Fatalf("%s has workflow sequence %d and applied event sequence %d, want both 2", key, last, applied)
		}
	}
	if changeBeforeGrant {
		testwait.WithinPolling(t, 12*time.Second, 20*time.Millisecond, "Dispatch to refuse the stale grant after its label removal", func() bool {
			if slots := tickSlotted(t, p.st.Pool()); len(slots) != 0 {
				t.Fatalf("admission granted %v after Dispatch removed the label and before the consumer applied the removal", slots)
			}
			return issueChanged.Load() && grantRefused.Load()
		})
		info := position()
		if info.AckFloor.Stream >= target || info.NumPending+uint64(info.NumAckPending) == 0 {
			t.Fatalf("the stale grant was refused without the pending backlog: floor %d, target %d", info.AckFloor.Stream, target)
		}
		return
	}
	testwait.WithinPolling(t, 12*time.Second, 20*time.Millisecond, "the caught-up returned root to take a slot with the removing event pending", func() bool {
		slots := tickSlotted(t, p.st.Pool())
		if slices.Contains(slots, removing) {
			t.Fatalf("the root with a pending label removal took a slot: %v", slots)
		}
		return slices.Contains(slots, returned)
	})
	info := position()
	if info.AckFloor.Stream >= target || target-info.AckFloor.Stream < backlog || info.NumPending+uint64(info.NumAckPending) == 0 {
		t.Fatalf("the returned root took a slot without the seeded backlog: floor %d, target %d, pending %d + %d",
			info.AckFloor.Stream, target, info.NumPending, info.NumAckPending)
	}
	if active := daemon.state().Admission.Active; !slices.Equal(active, []string{returned}) {
		t.Fatalf("the daemon's active issues before the backlog drained = %v, want only %s", active, returned)
	}
	t.Logf("returned root took a slot at floor %d below target %d, with %d messages waiting for delivery or acknowledgement",
		info.AckFloor.Stream, target, info.NumPending+uint64(info.NumAckPending))
	laterGate.release()
	testwait.Eventually(t, "the backlog drains after the removal", func() bool {
		info := position()
		return info.AckFloor.Stream >= target && info.NumPending+uint64(info.NumAckPending) == 0
	})
	var applied int64
	var handedOver bool
	if err := p.st.Pool().QueryRow(ctx, `select d.applied_seq, i.handed_over
		from issues i join dispatch_issues d on d.key = i.key where i.key = $1`, removing).Scan(&applied, &handedOver); err != nil {
		t.Fatalf("read the issue with the removing event after the backlog drained: %v", err)
	}
	if applied != 3 || handedOver {
		t.Fatalf("the issue with the removing event is handed over %t at applied sequence %d, want its label removed at 3", handedOver, applied)
	}
	if slots := tickSlotted(t, p.st.Pool()); !slices.Equal(slots, []string{returned}) {
		t.Fatalf("after the backlog drained, slots = %v, want only the returned root", slots)
	}
}
func TestHeldReleaseUsesExactReceiptsWhenTheAppliedMirrorIsMissing(t *testing.T) {
	t.Parallel()
	runCase := func(t *testing.T, useEarlierPosition bool) {
		ctx := t.Context()
		const project = "CAPTURE"
		const recorded, unreceipted, backlog = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3"
		roots := []struct{ key, rank, status string }{{recorded, "A", "todo"}, {unreceipted, "B", "todo"}, {backlog, "C", "backlog"}}
		pool := isolatedOutboxPool(t)
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		feed := openHoldReleaseDispatch(t, pool, log)
		feed.board.listing()
		ids := make(map[string]string, len(roots))
		for _, root := range roots {
			feed.board.show(root.key, root.status)
			feed.board.sequence(root.key, root.rank, 2)
			creation, id := feed.board.storeNext(map[string]any{
				"issue_key": root.key, "project": project, "seq": 1, "type": "issue.created", "notify": true,
				"actor": map[string]string{"kind": "user", "id": "operator"},
				"payload": map[string]any{"key": root.key, "status": root.status, "rank": root.rank, "title": root.key,
					"labels": []string{dispatch.LegionLabel}, "last_seq": 1, "resolved_repo": liveRepo},
			})
			comment, _ := feed.board.storeNext(map[string]any{
				"issue_key": root.key, "project": project, "seq": 2, "type": "comment.created", "notify": true,
				"actor":   map[string]string{"kind": "user", "id": "operator"},
				"payload": map[string]string{"id": root.key + "-comment", "body": "An ordinary comment."},
			})
			feed.board.logEvents(root.key, creation, comment)
			ids[root.key] = id
			if root.key != unreceipted {
				publishEnvelopeOn(t, feed.js, "notifications.dispatch.issue."+project+"."+root.key+".issue.created", "dispatch", id, string(creation))
			}
		}

		records := record.NewStore()
		engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
		admission := admit.New(records, engine, 2, project, log)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, root := range roots[:2] {
				if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{
					Key: root.key, Tree: root.key, Project: project, Title: root.key, Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
					Phase: phase.Admitted, Generation: 1, Status: root.status, DispatchStatus: root.status, Rank: root.rank, HandedOver: true, LastDispatchSeq: 1,
				}); err != nil {
					return err
				}
				if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{
					Key: root.key, Project: project, Seq: 1, Status: record.Carry(root.status),
					Rank: record.Carry(root.rank), Labels: record.Carry([]string{dispatch.LegionLabel}),
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed the legacy workflow rows and unapplied mirrors: %v", err)
		}

		target, err := feed.consumers.DispatchTarget(ctx)
		if err != nil || target <= 0 {
			t.Fatalf("read the shared boot target: %d (%v)", target, err)
		}
		before, err := feed.consumers.DispatchPosition(ctx)
		if err != nil || before.Idle || before.AckFloorStream >= target {
			t.Fatalf("position before delivery = %+v (%v), want busy below target %d", before, err, target)
		}
		listing, err := feed.client.ListIssues(ctx, project, []string{"todo", "backlog"})
		if err != nil || len(listing) != len(roots) {
			t.Fatalf("boot listing = %+v (%v), want %d roots", listing, err, len(roots))
		}
		reconcileAdmission(t, pool, admission, listing, target, before)
		w := &workflowRuntime{
			pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
			dispatchProject: project, bootID: "legacy-mirror", log: log, consumers: feed.consumers, dispatch: feed.client,
		}
		run, cancel := context.WithCancel(ctx)
		consumed := make(chan error, 1)
		go func() { consumed <- feed.consumers.Run(run, w.handlers...) }()
		t.Cleanup(func() {
			cancel()
			if err := testwait.Receive(t, "the Dispatch consumer to return", consumed); err != nil {
				t.Errorf("consume the creations: %v", err)
			}
		})
		var reached intake.DispatchConsumerPosition
		testwait.Eventually(t, "the real acknowledgement floor to reach the target", func() bool {
			position, err := feed.consumers.DispatchPosition(ctx)
			if err != nil {
				t.Fatalf("read the Dispatch position: %v", err)
			}
			reached = position
			return position.AckFloorStream >= target
		})
		applied, err := intake.Applied(ctx, pool, "dispatch", []string{ids[recorded], ids[unreceipted], ids[backlog]})
		if err != nil || !applied[ids[recorded]] || applied[ids[unreceipted]] || !applied[ids[backlog]] {
			t.Fatalf("applied creation receipts = %v (%v), want only %s and %s", applied, err, ids[recorded], ids[backlog])
		}
		for _, root := range roots {
			if !admission.HoldsIssue(root.key) {
				t.Fatalf("%s is not held before the release check", root.key)
			}
		}
		for _, root := range roots[:2] {
			var workflowSeq, mirrorSeq int64
			if err := pool.QueryRow(ctx, `select i.last_dispatch_seq, d.applied_seq from issues i join dispatch_issues d on d.key = i.key
				where i.key = $1`, root.key).Scan(&workflowSeq, &mirrorSeq); err != nil || workflowSeq != 1 || mirrorSeq != 0 {
				t.Fatalf("%s has workflow revision %d and applied mirror revision %d (%v), want 1 and 0", root.key, workflowSeq, mirrorSeq, err)
			}
		}
		var backlogRecorded, givenUp bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from issues where key = $1) or exists(select 1 from dispatch_issues where key = $1),
			exists(select 1 from intake_failures where project = $2 and given_up_at is not null)`, backlog, project).Scan(&backlogRecorded, &givenUp); err != nil || backlogRecorded || givenUp {
			t.Fatalf("backlog row exists = %t, terminal give-up exists = %t (%v), want neither", backlogRecorded, givenUp, err)
		}
		drainFixtureRank(t, pool, admission, feed.client, w.handlers...)
		if slots := slotHolders(t, pool); len(slots) != 0 {
			t.Fatalf("slots before the release check = %v, want none", slots)
		}

		position := reached
		if useEarlierPosition {
			position = before
		}
		if err := w.releaseCaughtUpKeys(ctx, position); err != nil {
			t.Fatalf("check held roots at sampled floor %d (target %d): %v", position.AckFloorStream, target, err)
		}
		var held []string
		for _, root := range roots {
			if admission.HoldsIssue(root.key) {
				held = append(held, root.key)
			}
		}
		if !slices.Equal(held, []string{unreceipted}) {
			t.Errorf("held at sampled floor %d (target %d) = %v, want only %s without its creation receipt", position.AckFloorStream, target, held, unreceipted)
		}
		drainFixtureRank(t, pool, admission, feed.client, w.handlers...)
		if slots := slotHolders(t, pool); !slices.Equal(slots, []string{recorded}) {
			t.Errorf("slots after release = %v, want only the recorded todo root %s", slots, recorded)
		}
	}
	t.Run("at_the_floor", func(t *testing.T) { runCase(t, false) })
	t.Run("below_the_floor", func(t *testing.T) { runCase(t, true) })
}
func TestAnUnrecordedChildBlockerWithAnAppliedCreationDoesNotHoldTheAdmissionLine(t *testing.T) {
	t.Parallel()
	const project = "CAPTURE"
	const root, next, child, parent = "CAPTURE-1", "CAPTURE-2", "CAPTURE-3", "CAPTURE-4"
	for _, tc := range []struct {
		name              string
		pendingUpdate     bool
		heldParent        bool
		liveParent        bool
		withoutReceipt    bool
		wantChildRecorded bool
		wantHeld          []string
		wantSlots         []string
	}{
		{name: "unheld_parent", wantSlots: []string{next}},
		{name: "pending_relationship_update", pendingUpdate: true, wantHeld: []string{root, child}, wantSlots: []string{next}},
		{name: "held_parent", heldParent: true, wantHeld: []string{root, child, parent}, wantSlots: []string{next}},
		{name: "live_parent", liveParent: true, wantChildRecorded: true, wantSlots: []string{next}},
		{name: "live_parent_without_receipt", liveParent: true, withoutReceipt: true, wantHeld: []string{root, child}, wantSlots: []string{next, parent}},
		{name: "live_parent_pending_relationship", liveParent: true, pendingUpdate: true, wantHeld: []string{root, child}, wantSlots: []string{next, parent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			feed := openHoldReleaseDispatch(t, pool, log)
			feed.board.listing()
			feed.board.show(root, "todo")
			feed.board.sequence(root, "A", 2)
			feed.board.block(root, []string{child})
			feed.board.show(next, "todo")
			feed.board.sequence(next, "B", 1)
			feed.board.place(child, "todo", parent, false)
			feed.board.sequence(child, "C", 2)
			feed.board.place(parent, "backlog", "", false)
			feed.board.sequence(parent, "D", 1)
			cap := 1
			var initialSlots, childBlockers []string
			if tc.liveParent {
				feed.board.show(parent, "in_progress")
				feed.board.sequence(parent, "A", 1)
				childBlockers = []string{parent}
				feed.board.block(child, childBlockers)
				cap++
				initialSlots = []string{next, parent}
			}

			creation, creationID := feed.board.storeNext(map[string]any{
				"issue_key": child, "project": project, "seq": 1, "type": "issue.created", "notify": true,
				"actor": map[string]string{"kind": "user", "id": "operator"},
				"payload": map[string]any{"key": child, "status": "todo", "rank": "C", "title": child, "parent": parent,
					"labels": []string{}, "last_seq": 1, "resolved_repo": liveRepo, "blocked_by": childBlockers},
			})
			feed.board.logEvents(child, creation)
			for _, key := range []string{root, child} {
				comment, id := feed.board.storeNext(map[string]any{
					"issue_key": key, "project": project, "seq": 2, "type": "comment.created", "notify": true,
					"actor":   map[string]string{"kind": "user", "id": "operator"},
					"payload": map[string]string{"id": key + "-comment", "body": "An ordinary comment."},
				})
				feed.board.logEvents(key, comment)
				if key == root {
					publishEnvelopeOn(t, feed.js, "notifications.dispatch.issue."+project+"."+root+".comment.created", "dispatch", id, string(comment))
				}
			}

			records := record.NewStore()
			steps := config.DesignGateRootIssues.Steps()
			repo := ghrepo.MustParse(liveRepo)
			repositories := newRepositories(project, ghrepo.Renames{})
			repositories.fill(repo)
			branches := newDefaultBranches(roleTokens{}, repositories, "", defaultBranchTTL, time.Now)
			branches.read[liveRepo] = defaultBranchRead{repository: ghbranch.Repository{Name: repo, DefaultBranch: "main"}, at: time.Now()}
			w := &workflowRuntime{
				pool: pool, records: records, repositories: repositories, defaultBranches: branches,
				dispatchProject: project, bootID: "unrecorded-child", log: log, consumers: feed.consumers, dispatch: feed.client,
			}
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: w, Steps: steps}, log, workflowtest.Core)
			admission := admit.New(records, engine, cap, project, log)
			w.engine, w.admission = engine, admission
			w.handlers = []intake.Handler{blockers.NewMirror(records, project), engine, admission}

			wantApplied := int64(1)
			if tc.withoutReceipt {
				wantApplied = 0
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutDispatchIssue(ctx, tx, record.DispatchReading{
						Key: child, Project: project, Seq: 1, Status: record.Carry("todo"), Parent: record.Carry(parent),
						Blockers: record.Carry(childBlockers), Rank: record.Carry("C"), Labels: record.Carry([]string{}),
					})
				}); err != nil {
					t.Fatalf("seed the child's observed row without applying its creation: %v", err)
				}
			} else {
				fact, unread, err := intake.DecodeDispatchEvent(project, child, creation)
				if err != nil || fact == nil || len(unread) != 0 {
					t.Fatalf("decode the child's stored creation: fact=%+v unread=%v error=%v", fact, unread, err)
				}
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", creationID, fact, w.handlers...); err != nil {
					t.Fatalf("apply the child's stored creation: %v", err)
				}
			}
			for _, summary := range []dispatch.IssueSummary{
				{Key: root, ResolvedRepo: liveRepo, Title: root, Rank: "A"},
				{Key: next, ResolvedRepo: liveRepo, Title: next, Rank: "B"},
			} {
				seedHoldReleaseRoot(t, pool, records, summary)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutDispatchIssue(ctx, tx, record.DispatchReading{
					Key: root, Project: project, Seq: 1, Blockers: record.Carry([]string{child}),
				})
			}); err != nil {
				t.Fatalf("seed the leading root's Dispatch blocker: %v", err)
			}

			target, err := feed.consumers.DispatchTarget(ctx)
			if err != nil || target <= 0 {
				t.Fatalf("read the boot target: %d (%v)", target, err)
			}
			position, err := feed.consumers.DispatchPosition(ctx)
			if err != nil || position.Idle || position.AckFloorStream >= target {
				t.Fatalf("boot position = %+v (%v), want busy below %d with the root's comment pending", position, err, target)
			}
			listing, err := feed.client.ListIssues(ctx, project, []string{"todo", "backlog", "in_progress"})
			if err != nil || len(listing) != 4 {
				t.Fatalf("read the fixture listing: %+v (%v), want all four issues", listing, err)
			}
			if !tc.heldParent {
				listing = slices.DeleteFunc(listing, func(issue dispatch.IssueSummary) bool { return issue.Key == parent })
			}
			reconcileAdmission(t, pool, admission, listing, target, position)
			drainFixtureRank(t, pool, admission, feed.client, w.handlers...)
			if !admission.HoldsIssue(root) || !admission.HoldsIssue(child) || admission.HoldsIssue(next) || admission.HoldsIssue(parent) != tc.heldParent {
				t.Fatalf("boot holds for %s/%s/%s/%s = %t/%t/%t/%t, want true/true/false/%t", root, child, next, parent,
					admission.HoldsIssue(root), admission.HoldsIssue(child), admission.HoldsIssue(next), admission.HoldsIssue(parent), tc.heldParent)
			}
			if slots := slotHolders(t, pool); !slices.Equal(slots, []string{next}) {
				t.Fatalf("slots while the leading root is held = %v, want only %s", slots, next)
			}
			var childRecorded, parentRecorded, givenUp bool
			var childApplied int64
			if err := pool.QueryRow(ctx, `select exists(select 1 from issues where key = $1), exists(select 1 from issues where key = $2),
				applied_seq, exists(select 1 from intake_failures where project = $3 and given_up_at is not null)
				from dispatch_issues where key = $1`, child, parent, project).Scan(&childRecorded, &parentRecorded, &childApplied, &givenUp); err != nil ||
				childRecorded || parentRecorded || childApplied != wantApplied || givenUp {
				t.Fatalf("child recorded=%t, parent recorded=%t, child applied=%d, give-up=%t (%v); want false, false, %d, false",
					childRecorded, parentRecorded, childApplied, givenUp, err, wantApplied)
			}
			if tc.liveParent {
				seedLiveTree(t, pool, parent)
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutDispatchIssue(ctx, tx, record.DispatchReading{
						Key: parent, Project: project, Seq: 1, Status: record.Carry("in_progress"),
						Rank: record.Carry("A"), Labels: record.Carry([]string{dispatch.LegionLabel}),
					})
				}); err != nil {
					t.Fatalf("mirror the still-running parent: %v", err)
				}
				live, err := store.ReadOnly(ctx, pool, "check that the child's parent is a live workflow root", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					issue, err := records.Issue(ctx, tx, parent)
					if err != nil || issue == nil || issue.Tree != parent {
						return false, err
					}
					return record.TreeLive(ctx, records, tx, *issue, steps)
				})
				if err != nil || !live || admission.HoldsIssue(parent) {
					t.Fatalf("parent %s live=%t held=%t (%v), want an unheld live workflow root", parent, live, admission.HoldsIssue(parent), err)
				}
				drainFixtureRank(t, pool, admission, feed.client, w.handlers...)
				if slots := slotHolders(t, pool); !slices.Equal(slots, initialSlots) {
					t.Fatalf("slots before the release check = %v, want %v", slots, initialSlots)
				}
			}
			const checkedChildSeq = 3
			if tc.wantChildRecorded {
				comment, _ := feed.board.storeNext(map[string]any{
					"issue_key": child, "project": project, "seq": checkedChildSeq, "type": "comment.created", "notify": true,
					"actor":   map[string]string{"kind": "user", "id": "operator"},
					"payload": map[string]string{"id": "after-boot", "body": "A comment after the boot listing."},
				})
				feed.board.sequence(child, "C", checkedChildSeq)
				feed.board.logEvents(child, comment)
			}

			var pendingID string
			if tc.pendingUpdate {
				const newParent = "CAPTURE-5"
				feed.board.place(newParent, "backlog", "", false)
				feed.board.sequence(newParent, "E", 1)
				feed.board.place(child, "todo", newParent, false)
				feed.board.sequence(child, "C", 3)
				update, id := feed.board.storeNext(map[string]any{
					"issue_key": child, "project": project, "seq": 3, "type": "issue.updated", "notify": true,
					"actor": map[string]string{"kind": "user", "id": "operator"},
					"payload": map[string]any{"key": child, "status": "todo", "rank": "C", "title": child, "parent": newParent,
						"labels": []string{}, "last_seq": 3, "resolved_repo": liveRepo, "blocked_by": childBlockers, "changed": []string{"parent"}},
				})
				pendingID = id
				feed.board.logEvents(child, update)
				subject := "notifications.dispatch.issue." + project + "." + child + ".issue.updated"
				publishEnvelopeOn(t, feed.js, subject, "dispatch", id, string(update))
				message, err := feed.stream.GetLastMsgForSubject(ctx, subject)
				if err != nil || int64(message.Sequence) <= target {
					t.Fatalf("stored child relationship update = %+v (%v), want a message above the boot target %d", message, err, target)
				}
				consumer, err := feed.stream.Consumer(ctx, "legion-go-"+project+"-dispatch")
				if err != nil {
					t.Fatal(err)
				}
				info, err := consumer.Info(ctx)
				if err != nil || info.NumPending != 2 || info.Delivered.Stream >= message.Sequence {
					t.Fatalf("Dispatch consumer = %+v (%v), want both messages pending and the child update undelivered", info, err)
				}
			}
			eventIDs := []string{creationID}
			if tc.pendingUpdate {
				eventIDs = append(eventIDs, pendingID)
			}
			applied, err := intake.Applied(ctx, pool, "dispatch", eventIDs)
			if err != nil || applied[creationID] != !tc.withoutReceipt || applied[pendingID] {
				t.Fatalf("applied receipts = %v (%v), want creation %s applied=%t and no relationship-update receipt", applied, err, creationID, !tc.withoutReceipt)
			}
			if err := w.releaseCaughtUpKeys(ctx, position); err != nil {
				t.Fatalf("check the held Dispatch issues: %v", err)
			}
			if reads := feed.board.issueLogReads(child); tc.pendingUpdate && len(reads) != 0 || !tc.pendingUpdate && !slices.Contains(reads, child+">0") {
				t.Errorf("the child's history reads = %v, pending update=%t: a pending event must stop the check before history", reads, tc.pendingUpdate)
			}

			var held []string
			for _, key := range []string{root, next, child, parent} {
				if admission.HoldsIssue(key) {
					held = append(held, key)
				}
			}
			if !slices.Equal(held, tc.wantHeld) {
				t.Errorf("holds after the release check = %v, want %v", held, tc.wantHeld)
			}
			drainFixtureRank(t, pool, admission, feed.client, w.handlers...)
			if slots := slotHolders(t, pool); !slices.Equal(slots, tc.wantSlots) {
				t.Errorf("slots after the release check = %v, want %v", slots, tc.wantSlots)
			}
			state, err := store.ReadOnly(ctx, pool, "read the root's remaining Dispatch blocker", func(ctx context.Context, tx pgx.Tx) (api.State, error) {
				return projection.Project(ctx, projection.Inputs{Tx: tx, Store: records, Project: project, Cap: cap, Steps: steps, Now: time.Now()})
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantChildRecorded {
				if recorded := readIssue(t, pool, child); recorded == nil || recorded.Tree != parent || intake.ParentKey(recorded.Parent) != parent ||
					recorded.Phase != phase.Admitted || recorded.LastDispatchSeq != checkedChildSeq {
					t.Errorf("the release check recorded %s as %+v, want an admitted child in %s at checked sequence %d", child, recorded, parent, checkedChildSeq)
				}
				if waiting := readIssue(t, pool, parent); waiting == nil || waiting.Phase != phase.AwaitingChildren ||
					waiting.ChildrenWait == nil || !slices.Contains(waiting.ChildrenWait.Children, child) {
					t.Errorf("the parent %s after releasing its slot = %+v, want it waiting on child %s", parent, waiting, child)
				}
			} else if _, recorded := state.Issues[child]; recorded {
				t.Errorf("the release check recorded %s without a verified creation under a live parent", child)
			}
			if waits, found := blockedOn(state, root); !found || !slices.Equal(waits, []string{child}) {
				t.Errorf("%s waits on %v (listed=%t), want its unfinished Dispatch blocker %s", root, waits, found, child)
			}
		})
	}
}

func TestHeldChildWithAppliedCreationAndGivenUpUpdateRecordsTheConfirmedRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, child, parent = "CAPTURE", "CAPTURE-3", "CAPTURE-4"
	const creationSeq, listedSeq, checkedSeq = 1, 2, 3
	const giveUpDeliveries = 3
	pool := isolatedOutboxPool(t)
	js := workflowJetStream(t, workflowNATS(t))
	board := newLiveDispatch(t, project)
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	board.listing()
	board.show(parent, "in_progress")
	board.sequence(parent, "A", 1)
	board.place(child, "todo", parent, false)
	board.sequence(child, "C", listedSeq)
	board.block(child, []string{parent})
	creation, creationID := board.storeNext(map[string]any{
		"issue_key": child, "project": project, "seq": creationSeq, "type": "issue.created", "notify": true,
		"actor": map[string]string{"kind": "user", "id": "operator"},
		"payload": map[string]any{"key": child, "status": "todo", "rank": "B", "title": child, "parent": parent,
			"labels": []string{}, "last_seq": creationSeq, "resolved_repo": liveRepo, "blocked_by": []string{parent}},
	})
	update, updateID := board.storeNext(map[string]any{
		"issue_key": child, "project": project, "seq": listedSeq, "type": "issue.updated", "notify": true,
		"actor": map[string]string{"kind": "user", "id": "operator"},
		"payload": map[string]any{"key": child, "status": "todo", "rank": "C", "title": child, "parent": parent,
			"labels": []string{}, "last_seq": listedSeq, "resolved_repo": liveRepo, "blocked_by": []string{parent}, "changed": []string{"rank"}},
	})
	board.logEvents(child, creation, update)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: project, Repositories: []ghrepo.Repository{ghrepo.MustParse(liveRepo)}, AckWait: time.Second, Logger: log,
		NakDelay: 10 * time.Millisecond, NakDelayCap: 40 * time.Millisecond, GiveUpDeliveries: giveUpDeliveries, GiveUpAfter: 300 * time.Millisecond,
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
	})
	if err != nil {
		t.Fatalf("open the Dispatch consumer: %v", err)
	}
	records := record.NewStore()
	steps := config.DesignGateRootIssues.Steps()
	repo := ghrepo.MustParse(liveRepo)
	repositories := newRepositories(project, ghrepo.Renames{})
	repositories.fill(repo)
	branches := newDefaultBranches(roleTokens{}, repositories, "", defaultBranchTTL, time.Now)
	branches.read[liveRepo] = defaultBranchRead{repository: ghbranch.Repository{Name: repo, DefaultBranch: "main"}, at: time.Now()}
	w := &workflowRuntime{
		pool: pool, records: records, repositories: repositories, defaultBranches: branches,
		dispatchProject: project, bootID: "mixed-held-child", log: log, consumers: consumers, dispatch: client,
	}
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: w, Steps: steps}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, project, log)
	var failures atomic.Int64
	failUpdate := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if issue, ok := fact.(intake.DispatchIssue); ok && issue.Key == child && issue.Seq == listedSeq {
			failures.Add(1)
			return intake.Result{}, errors.New("the child's rank update fails on every delivery")
		}
		return intake.Result{}, nil
	})
	w.engine, w.admission = engine, admission
	w.handlers = []intake.Handler{failUpdate, blockers.NewMirror(records, project), engine, admission}
	fact, unread, err := intake.DecodeDispatchEvent(project, child, creation)
	if err != nil || fact == nil || len(unread) != 0 {
		t.Fatalf("decode the child's stored creation: fact=%+v unread=%v error=%v", fact, unread, err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", creationID, fact, w.handlers...); err != nil {
		t.Fatalf("apply the child's stored creation before the parent runs: %v", err)
	}

	subject := "notifications.dispatch.issue." + project + "." + child + ".issue.updated"
	publishEnvelopeOn(t, js, subject, "dispatch", updateID, string(update))
	target, err := consumers.DispatchTarget(ctx)
	if err != nil || target <= 0 {
		t.Fatalf("read the update's boot target: %d (%v)", target, err)
	}
	before, err := consumers.DispatchPosition(ctx)
	if err != nil || before.Idle || before.AckFloorStream >= target {
		t.Fatalf("position before delivery = %+v (%v), want busy below target %d", before, err, target)
	}
	listing, err := client.ListIssues(ctx, project, []string{"todo"})
	if err != nil {
		t.Fatalf("read the boot listing: %v", err)
	}
	listing = slices.DeleteFunc(listing, func(issue dispatch.IssueSummary) bool { return issue.Key != child })
	if len(listing) != 1 || listing[0].LastSeq != listedSeq || listing[0].Rank != "C" {
		t.Fatalf("the child's boot listing = %+v, want revision %d with the updated rank", listing, listedSeq)
	}
	reconcileAdmission(t, pool, admission, listing, target, before)
	if !admission.HoldsIssue(child) || admission.HoldsIssue(parent) {
		t.Fatalf("boot holds for child and parent = %t/%t, want only the child held", admission.HoldsIssue(child), admission.HoldsIssue(parent))
	}

	run, cancel := context.WithCancel(ctx)
	consumed := make(chan error, 1)
	go func() { consumed <- consumers.Run(run, w.handlers...) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the Dispatch consumer to return", consumed); err != nil {
			t.Errorf("consume the child's update: %v", err)
		}
	})
	var reached intake.DispatchConsumerPosition
	testwait.Eventually(t, "the real acknowledgement floor to reach the update's boot target", func() bool {
		position, err := consumers.DispatchPosition(ctx)
		if err != nil {
			t.Fatalf("read the Dispatch position: %v", err)
		}
		reached = position
		return position.AckFloorStream >= target
	})
	var terminal bool
	var reason string
	var deliveries int
	if err := pool.QueryRow(ctx, `select given_up_at is not null, coalesce(give_up_reason, ''), deliveries
		from intake_failures where project = $1 and consumer = $2 and stream_seq = $3 and subject = $4
		and event_source = 'dispatch' and event_id = $5`, project, "legion-go-"+project+"-dispatch", target, []byte(subject), updateID).
		Scan(&terminal, &reason, &deliveries); err != nil {
		t.Fatalf("read %s's give-up for %s at stream sequence %d: %v", child, updateID, target, err)
	}
	if !terminal || reason != string(record.GiveUpBound) || deliveries < giveUpDeliveries || failures.Load() < giveUpDeliveries {
		t.Fatalf("give-up for %s = terminal:%t reason:%q deliveries:%d handler failures:%d, want the bound reached",
			updateID, terminal, reason, deliveries, failures.Load())
	}
	applied, err := intake.Applied(ctx, pool, "dispatch", []string{creationID, updateID})
	if err != nil || !applied[creationID] || applied[updateID] {
		t.Fatalf("applied receipts = %v (%v), want only the child's creation %s", applied, err, creationID)
	}
	var childRecorded, parentRecorded bool
	var mirrorSeq int64
	if err := pool.QueryRow(ctx, `select exists(select 1 from issues where key = $1), exists(select 1 from issues where key = $2), applied_seq
		from dispatch_issues where key = $1`, child, parent).Scan(&childRecorded, &parentRecorded, &mirrorSeq); err != nil ||
		childRecorded || parentRecorded || mirrorSeq != creationSeq {
		t.Fatalf("child recorded=%t, parent recorded=%t, child mirror applied=%d (%v), want false, false, %d",
			childRecorded, parentRecorded, mirrorSeq, err, creationSeq)
	}

	seedLiveTree(t, pool, parent)
	live, err := store.ReadOnly(ctx, pool, "check the child's parent is now live", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := records.Issue(ctx, tx, parent)
		if err != nil || issue == nil || issue.Tree != parent {
			return false, err
		}
		return record.TreeLive(ctx, records, tx, *issue, steps)
	})
	if err != nil || !live || admission.HoldsIssue(parent) || !admission.HoldsIssue(child) {
		t.Fatalf("parent live=%t held=%t, child held=%t (%v), want a live unheld parent and its child still held", live,
			admission.HoldsIssue(parent), admission.HoldsIssue(child), err)
	}
	comment, _ := board.storeNext(map[string]any{
		"issue_key": child, "project": project, "seq": checkedSeq, "type": "comment.created", "notify": true,
		"actor":   map[string]string{"kind": "user", "id": "operator"},
		"payload": map[string]string{"id": "after-give-up", "body": "An ordinary comment after the rank update."},
	})
	board.sequence(child, "C", checkedSeq)
	board.logEvents(child, comment)
	authoritative, err := client.IssueRow(ctx, child)
	if err != nil || authoritative.LastSeq != checkedSeq || authoritative.Status != "todo" || authoritative.HandedOver || intake.ParentKey(authoritative.Parent) != parent {
		t.Fatalf("Dispatch's current child row = %+v (%v), want unlabelled todo under %s at revision %d", authoritative, err, parent, checkedSeq)
	}
	if err := w.releaseCaughtUpKeys(ctx, reached); err != nil {
		t.Fatalf("release the held child at floor %d: %v", reached.AckFloorStream, err)
	}
	recorded := readIssue(t, pool, child)
	if recorded == nil || recorded.Tree != parent || intake.ParentKey(recorded.Parent) != parent || admission.HoldsIssue(child) {
		t.Fatalf("child after release = %+v, held=%t, want it recorded under %s with the hold cleared", recorded, admission.HoldsIssue(child), parent)
	}
	if recorded.LastDispatchSeq != checkedSeq {
		t.Fatalf("%s was recorded at revision %d after confirming revision %d with the Dispatch floor at %d", child, recorded.LastDispatchSeq, checkedSeq, reached.AckFloorStream)
	}
}

func TestFirstBootUsesOnlyStoredEventsBeforeItsNewConsumerAndKeepsTheirReceipts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, old, undelivered = "CAPTURE", "CAPTURE-1", "CAPTURE-2"
	pool := isolatedOutboxPool(t)
	js := workflowJetStream(t, workflowNATS(t))
	board := newLiveDispatch(t, project)
	board.listing()
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)

	publishCreation := func(key, rank string) string {
		board.place(key, "todo", "", true)
		board.sequence(key, rank, 1)
		payload, id := board.storeNext(map[string]any{
			"issue_key": key, "project": project, "seq": 1, "type": "issue.created", "notify": true,
			"actor": map[string]string{"kind": "user", "id": "operator"},
			"payload": map[string]any{"key": key, "title": key, "status": "todo", "rank": rank, "resolved_repo": liveRepo,
				"labels": []string{dispatch.LegionLabel}, "last_seq": 1},
		})
		board.logEvents(key, payload)
		publishEnvelopeOn(t, js, "notifications.dispatch.issue."+project+"."+key+".issue.created", "dispatch", id, string(payload))
		return id
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	open := func() *intake.Consumers {
		t.Helper()
		consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
			Project: project, Repositories: []ghrepo.Repository{ghrepo.MustParse(liveRepo)}, AckWait: time.Second, Logger: log,
			ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent,
		})
		if err != nil {
			t.Fatalf("open Dispatch consumers: %v", err)
		}
		return consumers
	}

	oldID := publishCreation(old, "A")
	consumers := open()
	const durable = "legion-go-CAPTURE-dispatch"
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", durable)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := consumer.Info(ctx)
	if err != nil || initial.Config.DeliverPolicy != jetstream.DeliverNewPolicy || initial.Delivered.Consumer != 0 ||
		initial.Delivered.Stream == 0 || initial.Delivered.Stream != initial.AckFloor.Stream || initial.NumPending != 0 {
		t.Fatalf("new-only durable Info = %+v (%v), want it to start after the stored creation", initial, err)
	}
	undeliveredID := publishCreation(undelivered, "B")
	skipped, err := consumer.Next(jetstream.FetchMaxWait(3 * time.Second))
	if err != nil {
		t.Fatalf("read the first notification after the durable started: %v", err)
	}
	metadata, err := skipped.Metadata()
	if err != nil || metadata.Sequence.Stream <= initial.Delivered.Stream ||
		skipped.Subject() != "notifications.dispatch.issue."+project+"."+undelivered+".issue.created" {
		t.Fatalf("first delivered notification = %+v (%v), want %s's creation after the start offset", metadata, err, undelivered)
	}
	if err := skipped.DoubleAck(ctx); err != nil {
		t.Fatalf("acknowledge the later creation without applying it: %v", err)
	}
	receipts, err := intake.Applied(ctx, pool, "dispatch", []string{oldID, undeliveredID})
	if err != nil || len(receipts) != 0 {
		t.Fatalf("initial applied receipts = %v (%v), want neither creation applied", receipts, err)
	}
	var giveUps int
	if err := pool.QueryRow(ctx, "select count(*) from intake_failures where project = $1 and given_up_at is not null", project).Scan(&giveUps); err != nil || giveUps != 0 {
		t.Fatalf("initial terminal failures = %d (%v), want none", giveUps, err)
	}

	records := record.NewStore()
	boot := func(feed *intake.Consumers) {
		t.Helper()
		engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
		admission := admit.New(records, engine, 1, project, log)
		w := &workflowRuntime{pool: pool, records: records, admission: admission, consumers: feed, dispatch: client,
			dispatchProject: project, bootID: "new-durable", log: log, handlers: []intake.Handler{blockers.NewMirror(records, project), engine, admission}}
		target, err := feed.DispatchTarget(ctx)
		if err != nil {
			t.Fatal(err)
		}
		position, err := feed.DispatchPosition(ctx)
		if err != nil || !position.Idle || position.AckFloorStream < target {
			t.Fatalf("position after acknowledgement = %+v (%v), want idle at target %d", position, err, target)
		}
		issues, err := client.ListIssues(ctx, project, []string{"todo"})
		if err != nil || len(issues) != 2 {
			t.Fatalf("boot listing = %+v (%v), want both roots", issues, err)
		}
		reconcileAdmission(t, pool, admission, issues, target, position)
		drainFixtureRank(t, pool, admission, client, w.handlers...)
		if !admission.HoldsIssue(old) || !admission.HoldsIssue(undelivered) {
			t.Fatalf("boot released a root before checking it. Holds: %t/%t", admission.HoldsIssue(old), admission.HoldsIssue(undelivered))
		}
		if err := w.releaseCaughtUpKeys(ctx, position); err != nil {
			t.Fatal(err)
		}
		drainFixtureRank(t, pool, admission, client, w.handlers...)
		if admission.HoldsIssue(old) || !admission.HoldsIssue(undelivered) || !slices.Equal(slotHolders(t, pool), []string{old}) {
			t.Fatalf("boot proof left holds %t/%t and slots %v, record for %s = %+v; want only the original issue to clear and take a slot",
				admission.HoldsIssue(old), admission.HoldsIssue(undelivered), slotHolders(t, pool), old, readIssue(t, pool, old))
		}
	}
	boot(consumers)
	receipts, err = intake.Applied(ctx, pool, "dispatch", []string{oldID, undeliveredID})
	if err != nil || !receipts[oldID] || receipts[undeliveredID] {
		t.Fatalf("boot proof left receipts %v (%v), want only %s's original creation", receipts, err, old)
	}
	consumers.Close()
	comment, _ := board.storeNext(map[string]any{
		"issue_key": old, "project": project, "seq": 2, "type": "comment.created", "notify": true,
		"actor":   map[string]string{"kind": "user", "id": "operator"},
		"payload": map[string]string{"id": "after-first-boot", "body": "A passive revision before restarting."},
	})
	board.sequence(old, "A", 2)
	board.logEvents(old, comment)
	restarted := open()
	defer restarted.Close()
	boot(restarted)
}

func TestAProvedRootCanPassItsUnrecordedBacklogEpic(t *testing.T) {
	t.Parallel()
	const project, root, epic = "CAPTURE", "CAPTURE-1", "CAPTURE-2"
	const listedRootSeq = 2
	for _, tc := range []struct {
		name            string
		pending         bool
		operational     bool
		changedAtGrant  bool
		epicAfterReopen string
		wantSlots       []string
	}{
		{name: "unrecorded_backlog_epic", wantSlots: []string{root}},
		{name: "pending_epic_eligibility_update", pending: true},
		{name: "recorded_operational_parent", operational: true, wantSlots: []string{epic}},
		{name: "epic_changed_during_root_grant", changedAtGrant: true},
		{name: "reopened_epic_in_progress", epicAfterReopen: "in_progress", wantSlots: []string{root}},
		{name: "reopened_epic_with_pending_change", epicAfterReopen: "in_progress", pending: true},
		{name: "reopened_epic_moved_to_todo", epicAfterReopen: "todo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			feed := openHoldReleaseDispatch(t, pool, log)
			feed.board.listing()
			feed.board.place(root, "todo", epic, true)
			feed.board.sequence(root, "A", listedRootSeq)
			feed.board.place(epic, "backlog", "", false)
			feed.board.sequence(epic, "B", 1)
			epicCreation, epicID := feed.board.storeNext(map[string]any{
				"issue_key": epic, "project": project, "seq": 1, "type": "issue.created", "notify": true,
				"actor": map[string]string{"kind": "user", "id": "operator"},
				"payload": map[string]any{"key": epic, "status": "backlog", "title": epic, "rank": "B",
					"labels": []string{}, "last_seq": 1, "resolved_repo": liveRepo},
			})
			feed.board.logEvents(epic, epicCreation)
			epicSeq, epicStatus := int64(1), "backlog"
			rootPhase, rootStatus, rootChanged := phase.Admitted, "todo", "title"
			unreceipted := []string{epicID}
			type epicUpdate struct {
				raw json.RawMessage
				id  string
			}
			storeEpicStatus := func(seq int64, status, actorKind, actorID string) epicUpdate {
				feed.board.place(epic, status, "", false)
				feed.board.sequence(epic, "B", seq)
				raw, id := feed.board.storeNext(map[string]any{
					"issue_key": epic, "project": project, "seq": seq, "type": "issue.updated", "notify": true,
					"actor": map[string]string{"kind": actorKind, "id": actorID},
					"payload": map[string]any{"key": epic, "status": status, "rank": "B", "title": epic,
						"labels": []string{}, "last_seq": seq, "resolved_repo": liveRepo, "changed": []string{"status"}},
				})
				feed.board.logEvents(epic, raw)
				return epicUpdate{raw: raw, id: id}
			}
			if tc.epicAfterReopen != "" {
				rootPhase, rootStatus, rootChanged = phase.Done, "done", "status"
				closed := storeEpicStatus(2, "done", "user", "operator")
				unreceipted = append(unreceipted, closed.id)
			}
			update, rootID := feed.board.storeNext(map[string]any{
				"issue_key": root, "project": project, "seq": listedRootSeq, "type": "issue.updated", "notify": true,
				"actor": map[string]string{"kind": "user", "id": "operator"},
				"payload": map[string]any{"key": root, "status": "todo", "title": root, "rank": "A", "parent": epic,
					"labels": []string{dispatch.LegionLabel}, "last_seq": listedRootSeq, "resolved_repo": liveRepo, "changed": []string{rootChanged}},
			})
			feed.board.logEvents(root, update)
			var epicUpdates []epicUpdate
			if tc.epicAfterReopen != "" {
				epicSeq, epicStatus = 3, "in_progress"
				epicUpdates = append(epicUpdates, storeEpicStatus(epicSeq, epicStatus, "system", "parent-status-rule"))
				epicSeq++
				comment, _ := feed.board.storeNext(map[string]any{
					"issue_key": epic, "project": project, "seq": epicSeq, "type": "comment.created", "notify": true,
					"actor":   map[string]string{"kind": "system", "id": "parent-status-rule"},
					"payload": map[string]string{"id": "epic-reopened", "body": "Dispatch moved this issue from `done` to `in_progress` when its child reopened."},
				})
				feed.board.logEvents(epic, comment)
				feed.board.sequence(epic, "B", epicSeq)
				if tc.epicAfterReopen == "todo" {
					epicSeq++
					epicStatus = "todo"
					epicUpdates = append(epicUpdates, storeEpicStatus(epicSeq, epicStatus, "user", "operator"))
				}
			}

			var rootGrant atomic.Int64
			client := dispatch.New(feed.board.url, api.DaemonAPIVersion(), roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPatch || req.URL.Path != "/api/v1/issues/"+root {
					return http.DefaultTransport.RoundTrip(req)
				}
				body, err := req.GetBody()
				if err != nil {
					return nil, err
				}
				defer body.Close()
				var grant struct {
					ExpectedSequence int64  `json:"expected_sequence"`
					Status           string `json:"status"`
				}
				if err := json.NewDecoder(body).Decode(&grant); err != nil {
					return nil, err
				}
				response, err := http.DefaultTransport.RoundTrip(req)
				if err == nil && response.StatusCode == http.StatusOK && grant.Status == "" {
					rootGrant.Store(grant.ExpectedSequence)
					if tc.changedAtGrant {
						feed.board.show(epic, "todo")
						feed.board.sequence(epic, "B", 2)
					}
				}
				return response, err
			}))
			records := record.NewStore()
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Steps: steps}, log, workflowtest.Core)
			cap := 1
			if tc.operational {
				cap++
			}
			admission := admit.New(records, engine, cap, project, log)
			w := &workflowRuntime{
				pool: pool, records: records, engine: engine, admission: admission,
				handlers:     []intake.Handler{blockers.NewMirror(records, project), engine, admission},
				repositories: newRepositories(project, ghrepo.Renames{}), dispatch: client,
				dispatchProject: project, bootID: "backlog-epic", log: log, consumers: feed.consumers,
			}
			parent := epic
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{
					Key: root, Project: project, Tree: root, Parent: &parent, Title: "before the update", Repo: liveRepo, GitHubRepo: liveRepo,
					DefaultBranch: "main", Phase: rootPhase, Generation: 1, Status: rootStatus, DispatchStatus: rootStatus, Rank: "A",
					HandedOver: true, LastDispatchSeq: 1,
				}); err != nil {
					return err
				}
				if rootPhase == phase.Done {
					if err := records.ConfirmNeverMerged(ctx, tx, root); err != nil {
						return err
					}
				}
				return records.PutDispatchIssue(ctx, tx, record.DispatchReading{
					Key: root, Project: project, Seq: 1, Applied: true, Status: record.Carry(rootStatus),
					Parent: record.Carry(epic), Rank: record.Carry("A"), Labels: record.Carry([]string{dispatch.LegionLabel}),
				})
			}); err != nil {
				t.Fatalf("seed the handed root at its earlier revision: %v", err)
			}
			if before := readIssue(t, pool, root); before == nil || before.LastDispatchSeq != 1 || before.Status != rootStatus {
				t.Fatalf("root before boot = %+v, want %s at the previously applied revision 1", before, rootStatus)
			}
			target, err := feed.consumers.DispatchTarget(ctx)
			if err != nil || target != 0 {
				t.Fatalf("boot stream target = %d (%v), want the empty stream", target, err)
			}
			position, err := feed.consumers.DispatchPosition(ctx)
			if err != nil || !position.Idle || position.AckFloorStream != 0 {
				t.Fatalf("boot Dispatch position = %+v (%v), want idle at floor 0", position, err)
			}
			if err := w.reconcile(ctx); err != nil {
				t.Fatalf("reconcile the idle boot listing: %v", err)
			}
			if !admission.HoldsIssue(root) || !admission.HoldsIssue(epic) {
				t.Fatalf("boot holds for root and epic = %t/%t, want both", admission.HoldsIssue(root), admission.HoldsIssue(epic))
			}
			rootSubject := "notifications.dispatch.issue." + project + "." + root + ".issue.updated"
			epicSubject := "notifications.dispatch.issue." + project + "." + epic + ".issue.updated"
			publishEnvelopeOn(t, feed.js, rootSubject, "dispatch", rootID, string(update))
			lastSubject := rootSubject
			received := []string{rootID}
			for _, event := range epicUpdates {
				publishEnvelopeOn(t, feed.js, epicSubject, "dispatch", event.id, string(event.raw))
				lastSubject = epicSubject
				received = append(received, event.id)
			}
			message, err := feed.stream.GetLastMsgForSubject(ctx, lastSubject)
			if err != nil {
				t.Fatalf("read the last stored update: %v", err)
			}
			feed.consumeUpdate(t, record.IntakeMessage{StreamSeq: message.Sequence}, int64(message.Sequence)+1, w.handlers)
			if got := readIssue(t, pool, root); got == nil || got.LastDispatchSeq != listedRootSeq || got.Tree != root || intake.ParentKey(got.Parent) != epic {
				t.Fatalf("root after applying its update = %+v, want its own tree at revision %d under %s", got, listedRootSeq, epic)
			}
			if tc.epicAfterReopen != "" {
				if got := readIssue(t, pool, root); got.Status != "todo" || got.DispatchStatus != "todo" {
					t.Fatalf("root after reopening = %+v, want the applied todo waiting for a slot", got)
				}
				if parent, err := client.IssueRow(ctx, epic); err != nil || parent.LastSeq != epicSeq || parent.Status != epicStatus ||
					parent.HandedOver || readIssue(t, pool, epic) != nil {
					t.Fatalf("epic after Dispatch's reopen = %+v (%v), want unrecorded, unhanded %s at revision %d", parent, err, epicStatus, epicSeq)
				}
			}
			if tc.operational {
				seedLiveTree(t, pool, epic)
				live, err := store.ReadOnly(ctx, pool, "read the held epic's live workflow", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					parent, err := records.Issue(ctx, tx, epic)
					if err != nil || parent == nil {
						return false, err
					}
					return record.TreeLive(ctx, records, tx, *parent, steps)
				})
				if err != nil || !live {
					t.Fatalf("the held parent is live = %t (%v), want a live workflow", live, err)
				}
			}
			applied, err := intake.Applied(ctx, pool, "dispatch", append(slices.Clone(received), unreceipted...))
			if err != nil || len(applied) != len(received) ||
				slices.ContainsFunc(received, func(id string) bool { return !applied[id] }) {
				t.Fatalf("applied receipts = %v (%v), want only the exact events %v", applied, err, received)
			}
			var epicGiveUp bool
			if err := pool.QueryRow(ctx, `select exists(select 1 from intake_failures where project = $1
				and event_source = 'dispatch' and event_id = any($2) and given_up_at is not null)`, project, unreceipted).Scan(&epicGiveUp); err != nil || epicGiveUp {
				t.Fatalf("terminal receipt for the epic's skipped events %v = %t (%v), want none", unreceipted, epicGiveUp, err)
			}
			if tc.pending {
				const blocker = "CAPTURE-3"
				feed.board.place(blocker, "todo", "", false)
				feed.board.sequence(blocker, "C", 1)
				feed.board.block(epic, []string{blocker})
				epicSeq++
				feed.board.sequence(epic, "B", epicSeq)
				change, changeID := feed.board.storeNext(map[string]any{
					"issue_key": epic, "project": project, "seq": epicSeq, "type": "issue.updated", "notify": true,
					"actor": map[string]string{"kind": "user", "id": "operator"},
					"payload": map[string]any{"key": epic, "status": epicStatus, "title": epic, "rank": "B", "labels": []string{},
						"last_seq": epicSeq, "resolved_repo": liveRepo, "blocked_by": []string{blocker}, "changed": []string{"blocked_by"}},
				})
				feed.board.logEvents(epic, change)
				publishEnvelopeOn(t, feed.js, epicSubject, "dispatch", changeID, string(change))
				if parent, err := client.IssueRow(ctx, epic); err != nil || parent.Status != epicStatus || parent.LastSeq != epicSeq ||
					!slices.Equal(parent.BlockedBy, []string{blocker}) {
					t.Fatalf("epic with pending blocker change = %+v (%v), want the same %s status at revision %d", parent, err, epicStatus, epicSeq)
				}
				pending, err := feed.stream.GetLastMsgForSubject(ctx, epicSubject)
				if err != nil {
					t.Fatalf("read the epic's pending eligibility update: %v", err)
				}
				position, err = feed.consumers.DispatchPosition(ctx)
				if err != nil || position.Idle || int64(pending.Sequence) <= position.AckFloorStream {
					t.Fatalf("epic update at %d, position %+v (%v), want the update pending above the floor", pending.Sequence, position, err)
				}
			} else {
				position, err = feed.consumers.DispatchPosition(ctx)
				if err != nil || !position.Idle || position.AckFloorStream != int64(message.Sequence) {
					t.Fatalf("position before the release = %+v (%v), want idle at the last acknowledged update %d", position, err, message.Sequence)
				}
			}
			drainFixtureRank(t, pool, admission, client, w.handlers...)
			if !admission.HoldsIssue(root) || !admission.HoldsIssue(epic) {
				t.Fatal("both the independently caught-up root and its epic must still be held before the release check")
			}
			if slots := slotHolders(t, pool); slices.Contains(slots, root) {
				t.Fatalf("root already took a slot before the release check: %v", slots)
			}
			if err := w.releaseCaughtUpKeys(ctx, position); err != nil {
				t.Fatalf("check the root and epic holds: %v", err)
			}
			if got := rootGrant.Load(); got != listedRootSeq {
				t.Fatalf("Dispatch accepted the root's admission check at revision %d, want its current revision %d", got, listedRootSeq)
			}
			if got, want := admission.HoldsIssue(root), !slices.Contains(tc.wantSlots, root); got != want {
				t.Errorf("root held after Dispatch confirmed its revision = %t, want %t", got, want)
			}
			if !admission.HoldsIssue(epic) {
				t.Error("the epic's own hold cleared without its event proof")
			}
			applied, err = intake.Applied(ctx, pool, "dispatch", unreceipted)
			if err != nil || len(applied) != 0 {
				t.Errorf("epic event receipts after the root check = %v (%v), want no credit for the epic's older events", applied, err)
			}
			if got := readIssue(t, pool, epic); (got != nil) != tc.operational {
				t.Errorf("epic record after the release check = %+v, want record present=%t", got, tc.operational)
			}
			drainFixtureRank(t, pool, admission, client, w.handlers...)
			if slots := slotHolders(t, pool); !slices.Equal(slots, tc.wantSlots) {
				t.Errorf("slot holders after the release check = %v, want %v", slots, tc.wantSlots)
			}
		})
	}
}
