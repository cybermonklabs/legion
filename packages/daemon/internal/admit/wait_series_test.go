package admit

import (
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestAdmissionWaitIsLoggedOnceEachWay(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"cap", "waits", "held_key", "tree_cleanup", "not_resumable", "signal", "tick", "p0_bound", "rank"} {
		t.Run(reason, func(t *testing.T) {
			pool := migratedPool(t)
			var logs testlog.Buffer
			a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logs, nil)))
			r := metrics.New("LEGION", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{})
			a.UseMetrics(r)
			for i := range 10 {
				waits := a.readWaits()
				var passed []record.SlotPassed
				if i >= 1 && i < 7 {
					passed = append(passed, record.SlotPassed{Issue: "LEGION-1", Reason: record.SlotPassedReason(reason)})
					if reason == "waits" { waits.reach("LEGION-1", []string{"LEGION-2"}) }
				}
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, _ pgx.Tx) error {
					a.logWaits(ctx, waits, passed)
					return nil
				}); err != nil { t.Fatal(err) }
				response := httptest.NewRecorder()
				r.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
				want := " 0"
				if i >= 1 && i < 7 { want = " 1" }
				found := false
				for _, line := range strings.Split(response.Body.String(), "\n") {
					if strings.HasPrefix(line, "legion_admission_waiting{") && strings.Contains(line, `reason="`+reason+`"`) && strings.HasSuffix(line, want) { found = true }
				}
				if !found { t.Fatalf("pass %d: missing waiting gauge %s=%s: %s", i+1, reason, want, response.Body.String()) }
			}
			begin, end := "admission: an issue began to wait", "admission: an issue no longer waits"
			if reason == "waits" { begin, end = waitMessage, waitEndMessage }
			if got := loggedAs(t, &logs, begin); len(got) != 1 { t.Fatalf("begin lines = %v", got) }
			if got := loggedAs(t, &logs, end); len(got) != 1 { t.Fatalf("end lines = %v", got) }
		})
	}
}

func TestAdmissionPassMeasuresRealWaits(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	pool, a := rootWaiting(t, &logs, "LEGION-ROOT", []string{"LEGION-BLOCKER"}, "LEGION-BLOCKER")
	r := metrics.New("LEGION", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{})
	a.UseMetrics(r)
	for i := range 10 { tick(t, pool, a, fmt.Sprintf("series-%d", i)) }
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{`legion_admission_pass_seconds_count{project="LEGION"} 10`, `legion_admission_waiting{project="LEGION",reason="waits"} 1`} {
		if !strings.Contains(w.Body.String(), want) { t.Errorf("missing %s in %s", want, w.Body.String()) }
	}
}

func TestAdmissionLiveReasonsAreLoggedOnceEachWay(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"cap", "held_key", "signal", "tick", "p0_bound", "tree_cleanup", "rank"} {
		t.Run(reason, func(t *testing.T) {
			pool := migratedPool(t)
			var logs testlog.Buffer
			var a *Admission
			if reason == "signal" || reason == "tick" {
				a = signalAdmission(t, 1, signalsRule(), nil, killsSnapshot(2, 2))
			} else if reason == "p0_bound" {
				a = prioritizedAdmission(t, 1, record.MainRule, map[string]record.Priority{"ACME-1": record.P0, "ACME-2": record.P0})
				bound := 1
				a.UseP0Bound(&bound)
			} else {
				a = ruledAdmission(t, 1, record.MainRule, slog.New(slog.NewJSONHandler(&logs, nil)))
			}
			a.log = slog.New(slog.NewJSONHandler(&logs, nil))
			reg := metrics.New("ACME", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{})
			a.UseMetrics(reg)
			if reason == "cap" || reason == "p0_bound" {
				seedSlottedInPhase(t, pool, acmeProject, "ACME-1", "a", phase.Implementing, nil)
			}
			if reason == "tree_cleanup" {
				inTx(t, pool, func(tx pgx.Tx) {
					ctx := context.Background()
					if _, err := treelifecycle.Open(ctx, tx, "acme", "ACME-2", treelifecycle.AuthorityWorkflow); err != nil { t.Fatal(err) }
					if _, err := treelifecycle.ReserveCleanup(ctx, tx, "acme", "ACME-2", treelifecycle.AuthorityWorkflow); err != nil { t.Fatal(err) }
				})
			}
			for i := range 10 {
				if i == 1 {
					acmeQueuedRoot(t, pool, "ACME-2", "b")
					if reason == "held_key" { a.HoldForCatchUp("ACME-2") }
				}
				if i == 7 {
					if _, err := pool.Exec(context.Background(), `update issues set status = 'done' where key = 'ACME-2'`); err != nil { t.Fatal(err) }
				}
				if reason == "signal" {
					applyThrough(t, pool, a, "signals", fmt.Sprintf("live-%d", i), intake.SignalDeadline{At: fixedNow})
				} else if reason == "rank" {
					rankFact(t, pool, a, fmt.Sprintf("live-%d", i), intake.ControllerTick{})
				} else {
					tickThrough(t, pool, a, fmt.Sprintf("live-%d", i))
				}
				w := httptest.NewRecorder()
				reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
				want := fmt.Sprintf(`legion_admission_waiting{project="ACME",reason="%s"} %d`, reason, boolInt(i >= 1 && i < 7))
				if !strings.Contains(w.Body.String(), want) { t.Fatalf("pass %d: missing %s: %s", i+1, want, w.Body.String()) }
			}
			for _, msg := range []string{"admission: an issue began to wait", "admission: an issue no longer waits"} {
				count := 0
				for _, line := range loggedAs(t, &logs, msg) { if line["issue"] == "ACME-2" && line["reason"] == reason { count++ } }
				if count != 1 { t.Errorf("%s for %s = %d, want 1", msg, reason, count) }
			}
		})
	}
}

func boolInt(b bool) int {
	if b { return 1 }
	return 0
}
