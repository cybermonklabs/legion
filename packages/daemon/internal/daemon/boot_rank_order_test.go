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

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	if holders := slotHolders(t, w); !slices.Equal(holders, committed[:1]) {
		t.Fatalf("the boot granted the one slot to %v, want %v, first in Dispatch's committed order %v (R58): the boot takes the order before it admits, so neither key order (CAPTURE-1) nor board rank (CAPTURE-2, of %v) takes the slot",
			holders, committed[:1], committed, roots)
	}
	if line := startingLine(t, w); !slices.Equal(line, committed[1:]) {
		t.Fatalf("the starting part of the line after the boot = %v, want the roots that hold no slot in Dispatch's committed order %v: neither by key nor by the board ranks %v",
			line, committed[1:], roots)
	}
}

// R53: the boot recovers from current facts. A committed order Dispatch cannot read (a blocked_by
// cycle, or a dependency closure past its bound) answers 200 with unread, and the boot goes on:
// the line keeps the order the daemon took last, and where it took none, R58's creation order
// without rank, the issue number (CAPTURE-9 before CAPTURE-10), not key order or board rank.
func TestTheBootGoesOnWhenDispatchCannotReadTheCommittedOrder(t *testing.T) {
	t.Parallel()
	roots := []struct{ key, rank string }{{"CAPTURE-10", "A"}, {"CAPTURE-11", "B"}, {"CAPTURE-9", "C"}}
	listing := make([]map[string]any, 0, len(roots))
	for _, root := range roots {
		listing = append(listing, map[string]any{"key": root.key, "title": root.key, "status": "todo", "rank": root.rank,
			"labels": []string{"legion"}, "parent": nil, "eligible": true, "last_seq": 2, "claim": nil, "resolved_repo": "acme/widgets"})
	}
	for _, tc := range []struct {
		name   string
		stored []string
		want   []string
	}{
		{"no order taken before: issue number", nil, []string{"CAPTURE-9", "CAPTURE-10", "CAPTURE-11"}},
		{"an order taken before: that order", []string{"CAPTURE-11", "CAPTURE-9", "CAPTURE-10"}, []string{"CAPTURE-11", "CAPTURE-9", "CAPTURE-10"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int64
			pool := isolatedOutboxPool(t)
			w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
				var body any
				switch key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/CAPTURE/rank-order":
					asked.Add(1)
					body = map[string]any{"project": "CAPTURE", "revision": 3,
						"unread": map[string]string{"code": "RANK_BOUND", "reason": "the delivery rank dependency closure contains a cycle"}}
				case servedBootCall(t, rw, r, "CAPTURE"):
					return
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
			if tc.stored != nil {
				seedFixtureOrder(t, pool, "CAPTURE", tc.stored...)
			}

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("the boot's reconcile, with Dispatch answering the committed order unread: %v; want the boot to go on from current facts (R53)", err)
			}
			if got := asked.Load(); got != 1 {
				t.Fatalf("the boot asked Dispatch for the committed order %d times, want once", got)
			}
			if holders := slotHolders(t, w); !slices.Equal(holders, tc.want[:1]) {
				t.Fatalf("the boot granted the one slot to %v, want %v of the order %v (R58)", holders, tc.want[:1], tc.want)
			}
			if line := startingLine(t, w); !slices.Equal(line, tc.want[1:]) {
				t.Fatalf("the starting part of the line after the boot = %v, want %v (R58), not key order or the board ranks %v", line, tc.want[1:], roots)
			}
		})
	}
}

// R58: the relist reads Dispatch's committed order with its listing and grants a free slot only
// once it holds both. CAPTURE-971 comes first in the order, and the daemon last heard it eligible;
// the relisted listing says a new blocker holds it. A grant on the order before the listing is
// installed would give CAPTURE-971 the slot on the eligibility from before the relist.
func TestTheRelistGrantsAFreeSlotOnlyOnceItHoldsTheRelistedEligibility(t *testing.T) {
	t.Parallel()
	const blocked, ready = "CAPTURE-971", "CAPTURE-972"
	pool := isolatedOutboxPool(t)
	consumers, _ := bootClaimConsumersOn(t, pool)
	records := record.NewStore()
	seedWaitingRoot(t, pool, blocked, "A")
	seedWaitingRoot(t, pool, ready, "B")
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range []string{blocked, ready} {
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: "CAPTURE", Seq: 1, Status: record.Carry("todo"),
				Parent: record.Carry(""), Eligible: record.Carry(true), Labels: record.Carry([]string{"legion"})}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed what the daemon last heard of %s and %s: %v", blocked, ready, err)
	}
	eligible, held := true, false
	client := &droppingDispatch{}
	client.listed = []dispatch.IssueSummary{
		{Key: blocked, ResolvedRepo: "acme/widgets", Title: blocked, Status: "todo", Rank: "A", HandedOver: true, Labels: []string{"legion"}, LastSeq: 2, Eligible: &held},
		{Key: ready, ResolvedRepo: "acme/widgets", Title: ready, Status: "todo", Rank: "B", HandedOver: true, Labels: []string{"legion"}, LastSeq: 1, Eligible: &eligible},
	}
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", quietLogger())
	w := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine, handlers: admit.Handlers(records, "CAPTURE", engine, admission),
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "relist-boot",
		log: quietLogger(), consumers: consumers, installs: &installations{}, issueReconcileWake: make(chan struct{}, 1)}

	if left := w.reconcileIssues(t.Context(), issueReconcileOnGap, nil); left.all || len(left.issues) != 0 {
		t.Fatalf("the relist left %+v owed, want it done", left)
	}
	if holders := slotHolders(t, w); !slices.Equal(holders, []string{ready}) {
		t.Fatalf("after the relist the slot is held by %v, want %s: %s is first in Dispatch's committed order, but the relisted listing says it is not eligible, so the free slot goes to the next eligible root (R58), not by the eligibility from before the relist",
			holders, ready, blocked)
	}
}

func slotHolders(t *testing.T, w *workflowRuntime) []string {
	t.Helper()
	var holders []string
	if err := store.TransactWith(t.Context(), w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		slots, err := w.records.Slots(ctx, tx)
		for _, slot := range slots {
			holders = append(holders, slot.Issue)
		}
		return err
	}); err != nil {
		t.Fatalf("read the slots: %v", err)
	}
	return holders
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
