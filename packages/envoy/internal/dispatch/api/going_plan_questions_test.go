package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheApprovalAndTheApplyAskTheListenerWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	var held atomic.Bool
	asked, answered := make(chan struct{}), make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !found {
			http.NotFound(w, r)
			return
		}
		if held.Load() {
			select {
			case asked <- struct{}{}:
			case <-r.Context().Done():
				return
			}
			select {
			case <-answered:
			case <-r.Context().Done():
				return
			}
		}
		writeSessionRecord(t, w, `[]`, session)
	}))
	testcleanup.Add(t, listener.Close)
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: storetest.Open(t), envoyURL: listener.URL})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Held by a session that is gone")
	seedExec(t, w.db, "give the issue's claim to a session", `update issues
		set claimed_by = jsonb_build_object('kind', 'session', 'id', 's-gone'), claimed_at = now() where key = $1`, issue)
	path, client := w.propose(t, "Claim the issue", e4Claim(t, issue))
	plan := w.readPlan(t, path)

	atEachQuestion := func(what string, act, probe func()) {
		t.Helper()
		held.Store(true)
		done := make(chan struct{})
		go func() {
			defer close(done)
			act()
		}()
		questions, limit := 0, testwait.Context(t)
		for {
			select {
			case <-asked:
				probe()
				questions++
				answered <- struct{}{}
			case <-done:
				held.Store(false)
				if questions == 0 {
					t.Fatalf("%s asked the listener nothing, so this proves nothing", what)
				}
				return
			case <-limit.Done():
				t.Fatalf("%s did not end", what)
			}
		}
	}

	var review *httptest.ResponseRecorder
	atEachQuestion("the approval", func() { review = w.review(t, path, plan, commandTick{Row: 0, Tick: true}) }, func() {
		if _, err := w.db.Pool.Exec(t.Context(), `select 1 from going_runs where id = $1::uuid for no key update nowait`, plan.Run); err != nil {
			t.Errorf("lock the run's row while the approval asks the listener: %v", err)
		}
	})
	requireCommandStatus(t, "approve the claim", review, http.StatusOK)

	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	var answer agentwire.CallAnswer
	var err error
	atEachQuestion("the apply", func() {
		answer, err = client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	}, func() { requireGoingGateIdle(t, w.db, run.ID) })
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("apply the claim: %d %s (%v)", answer.Status, answer.Body, err)
	}
	var holder string
	if err := w.db.Pool.QueryRow(t.Context(), `select claimed_by->>'id' from issues where key = $1`, issue).Scan(&holder); err != nil || holder != commandWitnessAlice {
		t.Fatalf("the issue's claim is held by %q (%v), want %s", holder, err, commandWitnessAlice)
	}
}
