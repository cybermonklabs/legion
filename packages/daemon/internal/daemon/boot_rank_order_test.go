package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/blockers"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestTheBootOrdersTheLineByDispatchsCommittedOrder(t *testing.T) {
	t.Parallel()
	committed := []string{"CAPTURE-4", "CAPTURE-3", "CAPTURE-2", "CAPTURE-1"}
	roots := []struct{ key, rank string }{{"CAPTURE-1", "B"}, {"CAPTURE-2", "A"}, {"CAPTURE-3", "D"}, {"CAPTURE-4", "C"}}
	listing := make([]map[string]any, 0, len(roots))
	for _, root := range roots {
		listing = append(listing, map[string]any{"key": root.key, "title": root.key, "status": "todo", "rank": root.rank,
			"labels": []string{"legion"}, "parent": nil, "unmet_blockers": []string{}, "eligible": true, "last_seq": 2, "claim": nil,
			"resolved_repo": "acme/widgets"})
	}
	var asked atomic.Int64
	pool := isolatedOutboxPool(t)
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		if serveFixtureRankOrder(t, rw, r, "CAPTURE", committed) {
			asked.Add(1)
			return
		}
		for _, root := range roots {
			if cutoverSnapshot(r, root.key) {
				writeCutoverSnapshot(t, rw, "CAPTURE", root.key, 2)
				return
			}
		}
		if servedBootCall(t, rw, r, "CAPTURE") {
			return
		}
		var body any
		switch key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/"); {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues":
			body = dispatchtest.Page(r.URL.Query(), listing)
		case r.Method == http.MethodGet && ofIssue && strings.HasSuffix(key, "/events"):
			body = dispatchtest.Page(r.URL.Query(), []json.RawMessage{})
		default:
			t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
			http.Error(rw, "not served", http.StatusNotFound)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(rw).Encode(body); err != nil {
			t.Errorf("write %s: %v", r.URL.Path, err)
		}
	})
	for _, root := range roots {
		seedWaitingRoot(t, pool, root.key, root.rank)
	}

	if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
		t.Fatalf("the boot's reconcile: %v", err)
	}

	if got := asked.Load(); got != 1 {
		t.Fatalf("the boot asked Dispatch for the committed order of CAPTURE %d times, want once", got)
	}
	line := startingLine(t, w)
	want := slices.DeleteFunc(slices.Clone(committed), func(key string) bool { return !slices.Contains(line, key) })
	if len(line) < len(committed)-1 || !slices.Equal(line, want) {
		t.Fatalf("the starting part of the line after the boot = %v, want the roots that hold no slot in Dispatch's committed order %v: neither by key nor by the board ranks %v",
			line, committed, roots)
	}
}

func TestTaskChangesRefreshTheCommittedOrderBeforeAdmission(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	var revision atomic.Int64
	pool := isolatedOutboxPool(t)
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/CAPTURE/rank-order" {
			rw.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(rw).Encode(dispatch.RankOrder{Project: "CAPTURE", Revision: revision.Add(1), Keys: []string{key}}); err != nil {
				t.Error(err)
			}
			return
		}
		if cutoverSnapshot(r, key) {
			writeCutoverSnapshot(t, rw, "CAPTURE", key, 5)
			return
		}
		if !servedBootCall(t, rw, r, "CAPTURE") {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			http.NotFound(rw, r)
		}
	})
	var wantRankRevision atomic.Int64
	queue, err := newTaskIssueQueue(w, w.dispatch.(dispatch.TaskIssueClient), func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			state, err := w.records.RankState(ctx, tx, "CAPTURE")
			if err == nil && (state.Decision == nil || state.Decision.Committed == nil || state.Decision.Committed.Revision != wantRankRevision.Load() ||
				!slices.Equal(state.Decision.Committed.Keys, []string{key})) {
				t.Errorf("the workflow read of %s at revision %d saw stale order %+v, want rank revision %d",
					snapshot.Issue, snapshot.Revision, state.Decision, wantRankRevision.Load())
			}
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, kind := range []string{"plan.recorded", "issue.pull_request_attribution_changed", "pull_request.finalized", report.TaskDependencyChangedEvent} {
		wantRankRevision.Store(int64(i + 1))
		done := make(chan error, 1)
		hint := intake.IssueHint{Issue: key, Kind: kind, Event: int64(i + 1), Reload: true}
		if !queue.offer(t.Context(), hint, func(err error) { done <- err }) {
			t.Fatalf("the queue refused %s", kind)
		}
		if err := testwait.ReceiveWithin(t, taskCutoverObservation, kind, "read the new project order before applying the workflow", done); err != nil {
			t.Fatal(err)
		}
	}
	if got := revision.Load(); got != 4 {
		t.Fatalf("read the project order %d times for four changes", got)
	}
}

func bootRuntimeOn(t *testing.T, pool *store.Pool, serve http.HandlerFunc) *workflowRuntime {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	registerProjectController(t, pool, "CAPTURE")
	cfg := config.Config{Project: "CAPTURE", DispatchURL: dispatchBoard(t, serve), AdmissionCap: 1,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	w, err := openWorkflow(ctx, cfg, st, stateTestRun, "project-id", sharedScratchBroker().daemonTransport(cfg.Project, nil), nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), slog.New(slog.NewTextHandler(io.Discard, nil)), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, nil, func() {})
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	w.bootID = "test-boot"
	w.consumers = bootClaimConsumers(t, pool)
	return w
}

func startingLine(t *testing.T, w *workflowRuntime) []string {
	t.Helper()
	var keys []string
	if err := store.TransactWith(t.Context(), w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		slots, err := w.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		judged, err := blockers.JudgeAdmission(ctx, tx, w.records, w.dispatchProject, w.gatedSteps, slots, 1, time.Now())
		if err != nil {
			return err
		}
		for _, entry := range judged.Line {
			if entry.Part == record.PartStarting {
				keys = append(keys, entry.Issue.Key)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("judge the waiting line: %v", err)
	}
	return keys
}

func serveFixtureRankOrder(t *testing.T, w http.ResponseWriter, r *http.Request, project string, keys []string) bool {
	if keys == nil {
		keys = []string{}
	}
	return serveRankOrder(t, w, r, dispatch.RankOrder{Project: project, Revision: 1, Keys: keys})
}

func serveRankOrder(t *testing.T, w http.ResponseWriter, r *http.Request, order dispatch.RankOrder) bool {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+order.Project+"/rank-order" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(order); err != nil && !clientGone(r, err) {
		t.Errorf("write the committed order: %v", err)
	}
	return true
}
