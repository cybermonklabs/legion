package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTheBootStartsTheNextChangeOfAMergedChildReopenedWhileTheDaemonWasDownAndLeavesItsParentWorking(t *testing.T) {
	t.Parallel()
	const parent, child = "CAPTURE-20", "CAPTURE-21"
	const ruling = "a next change does not interrupt current tasks (R22), and only a merge StartNextChange acted on proves delivery " +
		"(the owner's ruling of 2026-12-27 19:58:01Z)"
	pool := isolatedOutboxPool(t)
	w := bootRuntimeOn(t, pool, func(rw http.ResponseWriter, r *http.Request) {
		if serveFixtureRankOrder(t, rw, r, "CAPTURE", []string{parent, child}) || servedBootCall(t, rw, r, "CAPTURE") {
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/issues/") && strings.HasSuffix(r.URL.Path, "/workflow") {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusNotFound)
			if err := json.NewEncoder(rw).Encode(map[string]string{"code": "NO_ROUTE", "error": "no route for GET " + r.URL.Path,
				"hint": "GET /api/v2 lists every route"}); err != nil {
				t.Errorf("write %s: %v", r.URL.Path, err)
			}
			return
		}
		var body any
		switch key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v1/issues/"); {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues":
			body = []map[string]any{
				{"key": parent, "title": parent, "status": "in_progress", "rank": "A", "labels": []string{"legion"}, "parent": nil,
					"eligible": true, "last_seq": 1, "claim": nil, "resolved_repo": "acme/widgets"},
				{"key": child, "title": child, "status": "todo", "rank": "B", "labels": []string{"legion"}, "parent": parent,
					"eligible": true, "last_seq": 6, "claim": nil, "resolved_repo": "acme/widgets"},
			}
		case r.Method == http.MethodGet && ofIssue && strings.HasSuffix(key, "/events"):
			body = []json.RawMessage{}
		default:
			t.Logf("Dispatch request %s %s is not served", r.Method, r.URL.Path)
			http.Error(rw, "not served", http.StatusNotFound)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(rw).Encode(body); err != nil {
			t.Errorf("write %s: %v", r.URL.Path, err)
		}
	})
	seedStartedParent(t, pool, parent)
	seedTickIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: child, Tree: parent, Parent: record.ParentOf(parent), Phase: phase.Done, Generation: 1, TreeGeneration: 1,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "B", HandedOver: true, LastDispatchSeq: 5})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.PutMergeSnapshot(ctx, tx, child, record.Merge{Number: 12, Head: "head-12", SHA: "merge-12", Base: "main",
			Repo: "acme/widgets", MergedAt: time.Now().UTC().Add(-24 * time.Hour)}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: parent, Role: claim.RoleImplementer, Claim: "implementer", Entry: 1,
			EntryTask: "Continue " + parent + ". Issue: " + parent + ". Phase: implementing.", EntryRaisedAt: time.Now().UTC().Add(-time.Hour)})
	}); err != nil {
		t.Fatalf("seed %s's merge and %s's worker: %v", child, parent, err)
	}

	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("the boot's reconcile: %v", err)
	}

	read := func(key string) record.Issue {
		t.Helper()
		var got *record.Issue
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got, err = record.NewStore().Issue(ctx, tx, key)
			return err
		}); err != nil || got == nil {
			t.Fatalf("read %s: %v (recorded %t)", key, err, got != nil)
		}
		return *got
	}
	if got := read(child); !record.OnNextChange(got) || got.Generation != 2 {
		t.Fatalf("%s after the boot listed it at todo = generation %d, next change %d, phase %s; want its next change 2, opened by "+
			"StartNextChange in the boot's listing transaction: %s", child, got.Generation, got.NextChange, got.Phase, ruling)
	}
	if got := read(parent); got.Phase != phase.Implementing || got.ChildrenWait != nil {
		t.Fatalf("%s after the boot = phase %s, held start %+v; want implementing and no wait, also where Dispatch serves no task workflow "+
			"and the record's children-first rule judges the parent: %s", parent, got.Phase, got.ChildrenWait, ruling)
	}
	var retirements int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where payload::text like '%retire_task%'`).Scan(&retirements); err != nil {
		t.Fatalf("count the retirements: %v", err)
	}
	if retirements != 0 {
		t.Fatalf("the boot queued %d task retirements, want none: %s's worker keeps working (%s)", retirements, parent, ruling)
	}
	if holders := slotHolders(t, pool); !slices.Contains(holders, parent) {
		t.Fatalf("after the boot the slot is held by %v, want %s to keep it: %s", holders, parent, ruling)
	}
}
