package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestCommandRetirementBeforePlanSend(t *testing.T) {
	probe := &commandSnapshotClose{}
	f := seedCommandDocument(t, newHeaderCommandWitnessWithOptions(t, testServerOptions{tracer: probe}))
	path, _ := f.propose(t, commandDocumentWords, f.suggestChange(t))
	plan := f.readPlan(t, path)
	probe.withdraw = func() { retireTestDocument(t, f.db, f.artifact) }
	probe.watch.Store(true)
	out := dispatchRequest(t, f.alice, http.MethodGet, path+"/plan", nil, "")
	if probe.watch.Load() {
		t.Fatal("the source snapshot did not close")
	}
	if out.Code != http.StatusNotFound || strings.Contains(out.Body.String(), plan.Run) || strings.Contains(out.Body.String(), f.artifact) {
		t.Fatalf("retired Plan reached the response: %d %s", out.Code, out.Body)
	}
}

func TestCommandDocumentOwnerHeldThroughSend(t *testing.T) {
	for _, route := range []string{"plan", "status", "reversal", "replay"} {
		t.Run(route, func(t *testing.T) {
			f := newCommandDocument(t)
			method := http.MethodGet
			var path string
			switch route {
			case "plan", "status":
				path, _ = f.propose(t, commandDocumentWords, f.suggestChange(t))
				if route == "plan" {
					path += "/plan"
				}
			default:
				plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
				method = http.MethodPut
				path = commandBarRuns + "/" + plan.Run + "/reversal"
			}
			request := func() *http.Request {
				r := httptest.NewRequest(method, path, nil)
				if method == http.MethodPut {
					r.Header.Set(contracts.IdempotencyKeyHeader, "command-doc-lock")
				}
				return r
			}
			if route == "replay" {
				res := httptest.NewRecorder()
				f.alice.ServeHTTP(res, request())
				requireCommandStatus(t, "warm receipt", res, http.StatusOK)
			}
			canRetire := func() bool {
				tx, err := f.db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				locked, err := store.TryLockOwners(t.Context(), tx, store.IssueOwner(f.issue))
				if err != nil {
					t.Fatal(err)
				}
				return len(locked) == 1
			}
			if !canRetire() {
				t.Fatal("issue lock unavailable before send")
			}
			checked := false
			out := &commandWire{ResponseRecorder: httptest.NewRecorder(), check: func() {
				checked = true
				if canRetire() {
					t.Error("retirement crossed document delivery")
				}
			}}
			f.alice.ServeHTTP(out, request())
			requireCommandStatus(t, "document reply", out.ResponseRecorder, http.StatusOK)
			if !checked || !canRetire() || replayed(out.ResponseRecorder) != (route == "replay") {
				t.Fatal("incorrect response or owner lock persisted")
			}
		})
	}
}
