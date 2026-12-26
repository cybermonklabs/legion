package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestDaemonPublishesArchitectNoticesForEnvoy(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_ARCHITECT_NOTICE_DELIVERY") != "1" {
		t.Skip("run the architect notice proof in scripts/e2e/docs/daemon-go-job.md")
	}
	artifacts := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if !filepath.IsAbs(artifacts) {
		t.Fatal("the proof needs the Go Job's absolute artifact directory")
	}
	t.Run("merge-unread", func(t *testing.T) {
		r := newMergeReadRig(t)
		r.runner.engine = workflow.New(r.records, workflow.Config{Project: "ACME", Clock: r.clock}, quietLogger(), workflowtest.Core)
		r.withWorkflow()
		r.productionCheck(70, "m70")
		r.queue()
		r.drain(5)
		r.toldWhatTheRecordLacks()
		r.runner.supervisor, _ = newOutboxSupervisor(t, "acme", t.TempDir())
		captureArchitectNotice(t, artifacts, r.runner, "ACME-1", "merge-unread", "legion-acme-acme-1-architect", "acme/widgets#70", false, true)
	})
	t.Run("production-check-held", func(t *testing.T) {
		r := newBuilderRig(t)
		issue := checkRoot()
		r.put(issue)
		r.openTree(issue.Key)
		r.sup.store = r.st
		r.sup.deps.Runtime = podFacts{lacks: map[claim.Role]string{claim.RoleTester: "old-pod"}}.over(r.rt)
		now := time.Now().UTC().Truncate(time.Microsecond)
		seedCheckPodWithUnpushedWork(t, r, issue.Key, now)
		clock := func() time.Time { return now }
		engine := workflow.New(r.records, workflow.Config{Project: builderProject, Clock: clock}, quietLogger(), workflowtest.Core)
		r.runner.handlers, r.runner.now = []intake.Handler{engine}, clock
		check := openCheck(issue, "a1b2c3d4")
		check.Role, check.LookOpen, check.WakeAt, check.BoundAt = claim.RoleTester, false, &now, now.Add(6*time.Hour)
		putProductionCheck(t, r.pool, r.records, check)
		runProductionLookWake(t, r, check)
		r.run()
		wantOneHeldNotice(t, r, check)
		captureArchitectNotice(t, artifacts, r.runner, issue.Key, "production-check-held", "legion-legion-legion-208-architect", "acme/widgets#42", true)
	})
	t.Run("event-given-up", func(t *testing.T) {
		now := time.Now().UTC()
		runner, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
		noticeTree(t, runner.pool, runner.records, true)
		runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
		enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-2", record.Notice{
			Kind: record.EventGivenUpNotice, Role: claim.RoleArchitect, Reason: "Legion could not process event dispatch-27.",
		}, now))
		captureArchitectNotice(t, artifacts, runner, "LEGION-2", "event-given-up", "legion-legion-legion-2-architect", "dispatch-27", true)
	})
	t.Run("closed-check-failed", func(t *testing.T) {
		now := time.Now().UTC()
		runner, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
		issue := checkRoot()
		issue.Key, issue.Tree = "LEGION-1", "LEGION-1"
		issue.ClosedOnChecksAt = &now
		putOutboxIssue(t, runner.pool, runner.records, issue)
		runner.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
		engine := workflow.New(runner.records, workflow.Config{Project: runner.dispatchProject, Clock: runner.now}, quietLogger(), workflowtest.Core)
		if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.Apply(ctx, tx, intake.DispatchResultChanged{Key: issue.Key, Seq: 20, ResultID: "result-9", Check: "c-after", Verdict: "fail"})
			return err
		}); err != nil {
			t.Fatalf("apply the result that arrives after closure: %v", err)
		}
		captureArchitectNotice(t, artifacts, runner, issue.Key, "closed-check-failed", "legion-legion-legion-1-architect", "result-9", true)
	})
}

func captureArchitectNotice(t *testing.T, artifacts string, runner *outbox, issue, kind, role, text string, wantKeeps ...bool) {
	t.Helper()
	var id int64
	var due time.Time
	if err := runner.pool.QueryRow(t.Context(), `select id, next_at from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = $2`, issue, kind).Scan(&id, &due); err != nil || due.After(runner.now()) {
		t.Fatalf("no due %s notice for %s: row %d due %v, error %v", kind, issue, id, due, err)
	}
	var mu sync.Mutex
	var attempts []listenerRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"the role has no holder","reason":"unclaimed","claim_revision":0}`)
			return
		}
		body, err := io.ReadAll(req.Body)
		var wire listenerwire.PublishRequest
		if err != nil || req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" || json.Unmarshal(body, &wire) != nil {
			t.Errorf("unexpected request %s %s: %v", req.Method, req.URL.Path, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		attempts = append(attempts, listenerRequest{method: req.Method, path: req.URL.Path, header: req.Header.Clone(), body: body})
		mu.Unlock()
		if wire.Keep != nil && *wire.Keep {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"kept":true,"kept_reason":"unclaimed"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"the role has no holder","reason":"unclaimed","claim_revision":0}`)
	}))
	t.Cleanup(server.Close)
	broker := newCredentialBroker(t, mintsTheDaemonsToken)
	cfg := listenerBrokerConfig(server.URL)
	cfg.Project = runner.dispatchProject
	credentials, err := settleCredentials(t.Context(), cfg, "", "", contractDeclarationEvery, getenvOf(podIdentity(t, broker.url)), quietLogger())
	if err != nil {
		t.Fatalf("configure the daemon's listener credential: %v", err)
	}
	runner.notices = credentials.listener.publisher(server.URL)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(attempts) != len(wantKeeps) {
		t.Fatalf("row %d: %d publish requests, want keep sequence %v", id, len(attempts), wantKeeps)
	}
	var key string
	for i, req := range attempts {
		var got listenerwire.PublishRequest
		if err := json.Unmarshal(req.body, &got); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			key = got.DedupeKey
		}
		if got.Topic != "notifications.role."+role || got.Message != kind+" on "+issue || got.Payload == nil || !strings.Contains(*got.Payload, text) ||
			key == "" || got.DedupeKey != key || got.Keep == nil || *got.Keep != wantKeeps[i] {
			t.Fatalf("row %d attempt %d: wrong address, content, key or keep: %s", id, i+1, req.body)
		}
		name := kind + ".json"
		if !wantKeeps[i] {
			name = kind + "-direct.json"
		}
		if err := os.WriteFile(filepath.Join(artifacts, name), req.body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, req := range attempts {
		requireDPoP(t, server.URL, req, daemonBrokerToken)
	}
	t.Logf("captured %s outbox row %d to %s, keep=%v", kind, id, role, wantKeeps)
}
