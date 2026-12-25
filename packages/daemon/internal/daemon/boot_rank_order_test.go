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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
		if servedBootCall(t, rw, r, "CAPTURE") {
			return
		}
		var body any
		switch key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			body = listing
		case r.Method == http.MethodGet && ofIssue && strings.HasSuffix(key, "/events"):
			body = []json.RawMessage{}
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

	if err := w.reconcile(context.Background()); err != nil {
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
		appauth.NewInstalled(), slog.New(slog.NewTextHandler(io.Discard, nil)), tokens, repositoriesGitHub(t), nil, "", time.Now, nil, nil, ownActs{}, nil)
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
