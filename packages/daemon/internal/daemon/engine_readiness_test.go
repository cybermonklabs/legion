package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestEngineSnapshotUnavailableDoesNotDelayLegacyIntake(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	var snapshotCalls atomic.Int32
	cfg := workflowConfigOn(t, natsURL, func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/v2/engine/snapshot" && snapshotCalls.Add(1) == 1:
				http.NotFound(w, r)
			case servedBootCall(t, w, r, project):
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode([]any{}); err != nil {
					t.Errorf("write Dispatch listing: %v", err)
				}
			default:
				t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL)
				http.NotFound(w, r)
			}
		})
	})
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.AdvanceEngineFeedCursor(ctx, tx, cfg.Project, 9)
	}); err != nil {
		t.Fatal(err)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)
	js := workflowJetStream(t, natsURL)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "legacy intake pulling after a 404 and a below-watermark snapshot", func() bool {
		consumer, err := js.Consumer(ctx, engineFeedStream, "legion-go-"+cfg.Project+"-dispatch")
		if err != nil {
			return false
		}
		info, err := consumer.Info(ctx)
		return err == nil && info.NumWaiting > 0 && snapshotCalls.Load() >= 2
	})
	if watermark, err := record.EngineFeedCursor(ctx, st.Pool(), cfg.Project); err != nil || watermark != 9 {
		t.Fatalf("engine watermark = %d, error %v; want the saved watermark 9", watermark, err)
	}
}

type engineFeedSubscriptionCount struct {
	jetstream.Consumer
	calls atomic.Int32
}

func (c *engineFeedSubscriptionCount) Messages(opts ...jetstream.PullMessagesOpt) (jetstream.MessagesContext, error) {
	c.calls.Add(1)
	return c.Consumer.Messages(opts...)
}

func TestEngineFeedRetriesBootWithoutUsingStaleA2(t *testing.T) {
	t.Parallel()
	w, rt, fact := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.AdvanceEngineFeedCursor(ctx, tx, "TEST", 9)
	}); err != nil {
		t.Fatal(err)
	}
	const oldA1Issue = "TEST-217"
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: oldA1Issue, Project: "TEST", Status: "in_progress",
			RunEpoch: 1, Revision: 4, Mode: "a1", ModeEpoch: 1, Legion: true, AppliedEventSeq: 4})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	js := workflowJetStream(t, workflowNATS(t))
	consumer, err := openEngineFeed(ctx, js, "TEST")
	if err != nil {
		t.Fatal(err)
	}
	counted := &engineFeedSubscriptionCount{Consumer: consumer}
	w.engineFeed = counted
	var reads atomic.Int32
	attempt := make(chan int32)
	proceed := make(chan struct{})
	unexpectedRead := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/engine/snapshot" || r.URL.Query().Get("project") != "TEST" {
			t.Errorf("unexpected engine request: %s %s", r.Method, r.URL)
			http.NotFound(out, r)
			return
		}
		n := reads.Add(1)
		if n > 4 {
			select {
			case unexpectedRead <- struct{}{}:
			default:
			}
			http.Error(out, "feed already restored", http.StatusBadRequest)
			return
		}
		select {
		case attempt <- n:
		case <-r.Context().Done():
			return
		}
		select {
		case <-proceed:
		case <-r.Context().Done():
			return
		}
		if n == 1 {
			http.NotFound(out, r)
			return
		}
		snapshot := engineevent.EngineSnapshot{
			Project: "TEST", Watermark: 10, Rank: engineevent.EngineSnapshotRank{OrderedKeys: []string{}},
			Issues: []engineevent.EngineSnapshotIssue{
				{IssueKey: fact.IssueKey, Status: "in_progress", Revision: 11, RunEpoch: 3, Mode: "a2", ModeEpoch: 1, ModeState: "active", Legion: true, CreatedAt: "2026-01-01T00:00:00Z"},
				{IssueKey: oldA1Issue, Status: "in_progress", Revision: 8, RunEpoch: 2, Mode: "a1", ModeEpoch: 1, ModeState: "active", Legion: true, CreatedAt: "2026-01-01T00:00:00Z"},
			},
			Obligations: []engineevent.EngineSnapshotObligation{}, Plans: []engineevent.EngineSnapshotPlan{},
			ArchitectAuthority: []engineevent.EngineSnapshotAuthority{},
			SessionRequests: []engineevent.EngineSnapshotSessionRequest{{IssueKey: fact.IssueKey, State: "open",
				RequestID: fact.Payload.RequestID, Role: fact.Payload.Role, RuntimeHandle: &fact.Payload.RuntimeHandle,
				RunEpoch: 3, ModeEpoch: 1}},
		}
		switch n {
		case 2:
			snapshot.Watermark = 8
		case 3:
			snapshot.SessionRequests[0].RequestID = "not-a-request-id"
		}
		out.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(out).Encode(snapshot); err != nil {
			t.Errorf("write snapshot: %v", err)
		}
	}))
	defer server.Close()
	w.dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	firstLive := []byte(`{"event_id":"dispatch-11","event_seq":11,"type":"issue.eligibility_changed","issue_key":"TEST-215","project":"TEST","revision":12,"run_epoch":3,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"eligible":true,"eligibility_revision":5}}`)
	var published atomic.Bool
	w.engineEvents = engineJournalReaderFunc(func(ctx context.Context, project string, after int64) (engineevent.EngineEventsPage, error) {
		var journal engineTestJournal
		if published.Load() {
			journal = append(journal, firstLive)
		}
		return journal.EngineEventsAfter(ctx, project, after)
	})
	w.engineStartChanged = make(chan struct{}, 1)
	running, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	done := make(chan struct{})
	replayed := make(chan struct{})
	startsDone := make(chan struct{})
	var feedErr error
	go func() {
		defer close(done)
		feedErr = w.runEngineFeed(pg.Worker(running, pg.ClassFacts), replayed)
	}()
	go func() {
		defer close(startsDone)
		runEngineAfterReplay(pg.Worker(running, pg.ClassSupervise), replayed, w.runEngineRequestedStarts)
	}()
	defer func() {
		cancel()
		<-done
		<-startsDone
	}()
	stale := supervise.Claim{Issue: fact.IssueKey, Role: claim.RoleArchitect, Token: "legion-test-test-215-architect"}
	legacy := supervise.Claim{Issue: "TEST-216", Role: claim.RoleArchitect, Token: "legion-test-test-216-architect"}
	oldA1 := supervise.Claim{Issue: oldA1Issue, Role: claim.RoleArchitect, Token: "legion-test-test-217-architect",
		Generation: 1, Session: "old-a1"}
	for want := int32(1); want <= 4; want++ {
		select {
		case n := <-attempt:
			if n != want {
				t.Fatalf("snapshot attempt %d, want %d", n, want)
			}
		case <-done:
			t.Fatalf("engine feed exited before snapshot attempt %d: %v", want, feedErr)
		case <-running.Done():
			t.Fatalf("engine feed did not start snapshot attempt %d", want)
		}
		if counted.calls.Load() != 0 || len(rt.CallsOf("Spawn")) != 0 {
			t.Fatalf("engine subscribed or spawned before snapshot attempt %d could finish", want)
		}
		if err := w.checkEngineLaunch(ctx, stale); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("engine launch during recovery: %v; want snapshot wait", err)
		}
		if err := w.recordEngineReceipt(ctx, stale); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("engine receipt during recovery: %v; want snapshot wait", err)
		}
		worker := stale
		worker.Role = claim.RoleImplementer
		if _, err := w.prepareEngineLaunch(ctx, worker); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("prepare engine launch during recovery: %v; want snapshot wait", err)
		}
		if err := w.checkEngineLaunch(ctx, oldA1); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("A1 launch during recovery: %v; want snapshot wait", err)
		}
		if err := w.recordEngineReceipt(ctx, oldA1); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("old A1 receipt during recovery: %v; want snapshot wait", err)
		}
		if err := w.checkEngineLaunch(ctx, legacy); err != nil {
			t.Fatalf("engine snapshot blocked a legacy launch: %v", err)
		}
		if _, err := w.prepareEngineLaunch(ctx, legacy); err != nil {
			t.Fatalf("engine snapshot blocked legacy launch preparation: %v", err)
		}
		if err := w.recordEngineReceipt(ctx, legacy); err != nil {
			t.Fatalf("engine snapshot blocked a legacy receipt: %v", err)
		}
		select {
		case proceed <- struct{}{}:
		case <-running.Done():
			t.Fatal(running.Err())
		}
	}
	select {
	case <-replayed:
	case <-done:
		t.Fatalf("engine feed exited before the startup replay: %v", feedErr)
	case <-running.Done():
		t.Fatal(running.Err())
	}
	published.Store(true)
	const subject = "notifications.dispatch.engine.TEST.TEST-215.issue.eligibility_changed"
	if _, err := js.Publish(ctx, subject, firstLive); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the restored feed applying its first live event", func() bool {
		row, found, err := record.ReadEngineIssue(ctx, w.pool, fact.IssueKey)
		if err != nil {
			t.Fatal(err)
		}
		return found && row.RunEpoch == 3 && row.AppliedEventSeq == 11 && row.Eligible
	})
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the launch worker starting the recovered attempt", func() bool {
		return len(rt.CallsOf("Spawn")) > 0
	})
	select {
	case <-unexpectedRead:
		t.Fatal("the live feed polled Dispatch without a gap")
	case <-done:
		t.Fatalf("the live feed exited: %v", feedErr)
	case <-time.After(1100 * time.Millisecond):
	}
	cancel()
	<-done
	<-startsDone
	if feedErr != nil || reads.Load() != 4 || counted.calls.Load() != 1 || len(rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("engine feed = %v, snapshots %d, subscriptions %d, spawns %d; want nil, 4, 1, 1",
			feedErr, reads.Load(), counted.calls.Load(), len(rt.CallsOf("Spawn")))
	}
}

func TestA2ClaimDoesNotBecomeLegacyWhenItsProjectionIsMissing(t *testing.T) {
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const attempt = "00000000-0000-4000-8000-000000000001"
	c := supervise.Claim{Issue: "TEST-215", Token: "legion-test-test-215-architect",
		Role: claim.RoleArchitect, Generation: 5, Session: "retired-session"}
	w := &workflowRuntime{pool: pool, records: records}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{
			ID: attempt, Issue: c.Issue, Claim: string(c.Token), Role: string(c.Role), RunEpoch: 1,
			ModeEpoch: 1, IntentAt: time.Now(), SessionID: c.Session, Revision: 1,
		})
		if err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, attempt, c.Generation, c.Session); err != nil {
			return err
		}
		_, _, err = record.FinishSessionAttempt(ctx, tx, attempt, c.Generation, "ended", "run_epoch_advanced", time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.recordEngineReceipt(ctx, c); !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("receipt without the A2 projection = %v; want refusal for the known retired launch", err)
	}
	c.Session = "legacy-session"
	if err := w.recordEngineReceipt(ctx, c); err != nil {
		t.Fatalf("a legacy session with no recorded attempt was refused: %v", err)
	}
}
