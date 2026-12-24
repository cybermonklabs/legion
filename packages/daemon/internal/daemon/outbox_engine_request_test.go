package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const engineRequestTestIssue = "TEST-215"
const engineRequestTestID = "00000000-0000-4000-8000-00000000000a"
const engineRequestTestBody = `{"request_id":"` + engineRequestTestID + `","run_epoch":2,"mode_epoch":1,"expected_revision":10,"authority_epoch":1,"session_attempt":"00000000-0000-4000-8000-00000000000b"}`

func engineRequestOutboxFixture(t *testing.T, client dispatch.Client, at *time.Time) (*outbox, context.Context) {
	t.Helper()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	request := record.EngineRequest{ID: engineRequestTestID, Kind: "architect_authority", Issue: engineRequestTestIssue,
		RunEpoch: 2, ModeEpoch: 1, ExpectedRevision: 10, Body: []byte(engineRequestTestBody)}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.QueueEngineRequest(ctx, tx, w.records, request, *at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &outbox{pool: w.pool, records: w.records, dispatch: client, project: "test", dispatchProject: w.dispatchProject,
		now: func() time.Time { return *at }, log: quietLogger()}, ctx
}

func TestEngineRequestOutboxRetriesTheSameCommittedRequest(t *testing.T) {
	t.Parallel()
	for _, lose := range []bool{true, false} {
		t.Run(fmt.Sprintf("lose reply=%t", lose), func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			committed := make(map[string]string)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				var req struct {
					RequestID string `json:"request_id"`
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/"+engineRequestTestIssue+"/architect-authority" ||
					err != nil || json.Unmarshal(body, &req) != nil {
					t.Errorf("wrong engine request: %s %s, body %q, error %v", r.Method, r.URL.Path, body, err)
					http.Error(w, "wrong request", http.StatusBadRequest)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				bodies = append(bodies, string(body))
				if earlier, exists := committed[req.RequestID]; exists && earlier != string(body) {
					t.Errorf("request %s changed across attempts", req.RequestID)
					http.Error(w, "request ID reused", http.StatusConflict)
					return
				}
				committed[req.RequestID] = string(body)
				if lose && len(bodies) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"request_id":%q,"request_kind":"architect_authority","answer":"committed","current_revision":11,"result":null}`, req.RequestID)
			}))
			defer server.Close()
			now := time.Now().UTC()
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
			runner, ctx := engineRequestOutboxFixture(t, client, &now)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if lose {
				got, ok, err := record.ReadEngineRequest(ctx, runner.pool, engineRequestTestID)
				if err != nil || !ok || got.State != "owed" || outboxRows(t, runner.pool) != 1 {
					t.Fatalf("silence did not keep the request owed: %+v, %t, %v", got, ok, err)
				}
			}
			now = now.Add(time.Minute)
			restarted := &outbox{pool: runner.pool, records: record.NewStore(), dispatch: client, dispatchProject: "TEST",
				now: func() time.Time { return now }, log: quietLogger()}
			if err := restarted.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			got, ok, err := record.ReadEngineRequest(ctx, restarted.pool, engineRequestTestID)
			if err != nil || !ok || got.State != "committed" || got.Answer.CurrentRevision != 11 || outboxRows(t, restarted.pool) != 0 {
				t.Fatalf("request after restart = %+v, %t, %v", got, ok, err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := 1
			if lose {
				want++
			}
			if len(bodies) != want || len(committed) != 1 || committed[engineRequestTestID] != engineRequestTestBody {
				t.Fatalf("Dispatch saw bodies %q and effects %v, want %d posts with one committed effect", bodies, committed, want)
			}
		})
	}
}

func TestEngineRequestOutboxTellsArchitectOnceOnRefusal(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprintf(w, `{"request_id":%q,"request_kind":"architect_authority","answer":"refused","reason":"authority_stale","current_revision":11,"result":null}`, engineRequestTestID)
	}))
	defer server.Close()
	now := time.Now().UTC()
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	runner, ctx := engineRequestOutboxFixture(t, client, &now)
	putOutboxIssue(t, runner.pool, runner.records, record.Issue{Key: engineRequestTestIssue, Project: "TEST",
		Tree: engineRequestTestIssue, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Phase: phase.Implementing, Status: "in_progress", Generation: 1, LastDispatchSeq: 10})
	const architect = "legion-test-test-215-architect"
	const session = "ses-architect"
	runner.supervisor, _ = newOutboxSupervisor(t, runner.project, t.TempDir())
	if _, _, err := createPinnedForTest(t, runner.supervisor, ctx, supervise.Claim{
		Token: architect, Project: runner.project, Tree: engineRequestTestIssue, Issue: engineRequestTestIssue,
		Role: claim.RoleArchitect, State: supervise.StateWorking, Session: session, Generation: 1,
	}, ""); err != nil {
		t.Fatal(err)
	}
	publisher := &holderPublisher{holder: func() string { return session }}
	publisher.setAbsent(notify.RoleTopicPrefix + "architect")
	runner.notices = publisher
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok, err := record.ReadEngineRequest(ctx, runner.pool, engineRequestTestID)
	if err != nil || !ok || got.State != "refused" {
		t.Fatalf("refused request = %+v, %t, %v", got, ok, err)
	}
	w := &workflowRuntime{pool: runner.pool, dispatchProject: "TEST", outbox: runner}
	var watermark int64
	wire := fmt.Appendf(nil, `{"type":"request.answered","event_id":"dispatch-1","event_seq":1,"project":"TEST","issue_key":%q,"revision":11,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"request_id":%q,"request_kind":"architect_authority","answer":"refused","reason":"authority_stale","current_revision":11,"result":null}}`, engineRequestTestIssue, engineRequestTestID)
	w.engineEvents = &engineTestJournal{wire}
	if err := w.consumeEngineDelivery(ctx, &watermark, "notifications.dispatch.engine.TEST.TEST-215.request.answered", wire); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	attempts, delivered := publisher.snapshot()
	if attempts != 1 || len(delivered) != 1 ||
		delivered[0].topic != notify.RoleTopicPrefix+architect || delivered[0].holder != session ||
		!strings.Contains(delivered[0].message, "authority_stale") || !strings.Contains(delivered[0].message, engineRequestTestID) {
		t.Fatalf("refusal replay: %d publish attempts and deliveries %+v, want one refusal to the issue's architect", attempts, delivered)
	}
}

func TestEngineRequestWaitsForSnapshotBeforePosting(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/"+engineRequestTestIssue+"/architect-authority" {
			t.Errorf("unexpected engine request: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"request_id":%q,"request_kind":"architect_authority","answer":"committed","current_revision":11,"result":null}`, engineRequestTestID)
	}))
	defer server.Close()
	now := time.Now().UTC()
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	runner, ctx := engineRequestOutboxFixture(t, client, &now)
	ready := false
	runner.engineProjectionReady = func() bool { return ready }
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	owed, found, err := record.ReadEngineRequest(ctx, runner.pool, engineRequestTestID)
	if err != nil || !found || owed.State != "owed" || calls.Load() != 0 || outboxRows(t, runner.pool) != 1 {
		t.Fatalf("before recovery: request %+v, found %t, error %v, POSTs %d", owed, found, err, calls.Load())
	}
	now = now.Add(time.Minute)
	ready = true
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	committed, found, err := record.ReadEngineRequest(ctx, runner.pool, engineRequestTestID)
	if err != nil || !found || committed.State != "committed" || calls.Load() != 1 {
		t.Fatalf("after recovery: request %+v, found %t, error %v, POSTs %d", committed, found, err, calls.Load())
	}
}
