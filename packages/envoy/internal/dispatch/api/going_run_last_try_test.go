package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w commandWitness) lastTryOf(t *testing.T, path string) {
	t.Helper()
	seedExec(t, w.db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/"))
}

func (w commandWitness) approveAll(t *testing.T, words string, keys ...string) string {
	t.Helper()
	changes, ticks := make([]agentwire.PlanChange, len(keys)), make([]commandTick, len(keys))
	for i, key := range keys {
		changes[i], ticks[i] = goingClose(t, key), commandTick{Row: i, Tick: true}
	}
	path, _ := w.propose(t, words, changes...)
	requireCommandStatus(t, "approve "+words, w.review(t, path, w.readPlan(t, path), ticks...), http.StatusOK)
	return path
}

func TestTheLastTryGivesEachLaterChangeOneCallAndThenItsFinalCallWithNoWait(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	keys := []string{createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Harbour work"), w.fileIssue(t, "Pier work")}
	path := w.approveAll(t, "close the three", keys...)
	w.lastTryOf(t, path)
	var held sync.Mutex
	calls := map[string]int{}
	full := http.NewServeMux()
	full.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		held.Lock()
		calls[strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")]++
		held.Unlock()
		WriteJSON(out, apicode.EditQueueFull.Status(), errorBody{Code: apicode.EditQueueFull.Name(), Error: "the edit queue is full"})
	})
	w.server.goingWrites = full
	w.plannerCarriesOut(t, 2*time.Second)
	plan := w.readPlan(t, path)
	for i, key := range keys {
		if row := plan.Rows[i]; row.State != "failed" || row.Reason != "the edit queue is full" {
			t.Fatalf("change %d is %s %q, want failed with the queue's refusal", i+1, row.State, row.Reason)
		}
		if i > 0 && calls[key] != 2 {
			t.Fatalf("change %d was called %d times on the run's last try, after change 1 used up its try; want one call and the final one", i+1, calls[key])
		}
	}
	if calls[keys[0]] < 3 {
		t.Fatalf("change 1 was called %d times, want its retries and then the final call", calls[keys[0]])
	}
}

func TestARunThatEndsWithApprovedChangesUnmadeSaysWhichWereNotMade(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	path := w.approveAll(t, "close both", createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Harbour work"))
	before := w.issues(t)
	w.lastTryOf(t, path)
	w.lapseMembershipInWrites(t, 1000)
	w.plannerCarriesOut(t, lastTryAtOnce)
	w.unchanged(t, before)
	var state, reason string
	if err := w.db.Pool.QueryRow(ctx, `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`,
		strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if want := "CALL_FAILED: approved changes 1 and 2 were not made"; state != "failed" || reason != want {
		t.Fatalf("the run is %s %q, want failed %q: change 2 was never tried", state, reason, want)
	}
}

func TestTheLastTryOfAChangeThatMeetsAServerFaultKeepsItsLastNamedRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		first  errorBody
		told   string
	}{
		{"after a named refusal", apicode.EditQueueFull.Status(), errorBody{Code: apicode.EditQueueFull.Name(), Error: "the edit queue is full"}, "the edit queue is full"},
		{"after server faults alone", http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"}, goingRowUnwrittenWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := w.approveClose(t, issue)
			before := w.issues(t)
			w.lastTryOf(t, path)
			writes := 0
			faulty := http.NewServeMux()
			faulty.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				writes++
				if writes == 1 {
					WriteJSON(out, tc.status, tc.first)
					return
				}
				WriteJSON(out, http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"})
			})
			w.server.goingWrites = faulty
			w.plannerCarriesOut(t, lastTryAtOnce)
			if row := w.readPlan(t, path).Rows[0]; row.State != "failed" || row.Reason != tc.told || writes != 2 {
				t.Fatalf("after %d writes the change is %s %q, want failed %q after two", writes, row.State, row.Reason, tc.told)
			}
			w.unchanged(t, before)
		})
	}
}

func TestAChangeWhoseWriteCommitsAfterItsLastTryWasAnsweredIsDone(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	path := w.approveClose(t, issue)
	w.lastTryOf(t, path)
	seedExec(t, w.db, "make a landing's commit wait", `create function hold_landing() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(4242);
			return null;
		end $$`)
	seedExec(t, w.db, "hold each landing at its commit", `create constraint trigger hold_landing after insert on going_plan_landings
		deferrable initially deferred for each row execute function hold_landing()`)
	gate, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.WithoutCancel(ctx))
	var gatePID int
	if err := gate.QueryRow(ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock(4242)) held`).Scan(&gatePID); err != nil {
		t.Fatal(err)
	}
	queued := func() int {
		var count int
		if err := w.db.Pool.QueryRow(ctx, `with recursive waiting(pid) as (
				select pid from pg_locks where not granted and $1 = any(pg_blocking_pids(pid))
				union
				select blocked.pid from pg_locks blocked, waiting
				where not blocked.granted and waiting.pid = any(pg_blocking_pids(blocked.pid))
			) select count(*) from waiting`, gatePID).Scan(&count); err != nil {
			return -1
		}
		return count
	}
	routes, writes := w.server.goingWrites, 0
	lost := http.NewServeMux()
	lost.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		writes++
		if writes == 2 {
			go routes.ServeHTTP(httptest.NewRecorder(), r.WithContext(context.WithoutCancel(r.Context())))
			testwait.Until(t, "the last try's write to wait at its commit", func() (int, bool) { n := queued(); return n, n >= 1 })
		}
		WriteJSON(out, http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"})
	})
	w.server.goingWrites = lost
	released := make(chan struct{})
	go func() {
		defer close(released)
		for queued() < 2 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		_ = gate.Rollback(context.WithoutCancel(ctx))
	}()
	w.plannerCarriesOut(t, lastTryAtOnce)
	testwait.Receive(t, "the commit to be let through", released)
	w.requireClosedOnce(t, path, issue)
}
