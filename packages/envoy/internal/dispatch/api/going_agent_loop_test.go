package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARunKeepsItsBoundsAndItsRecord holds check c11 on the server's planner: a run keeps the
// bounds of its level, its record and its credential, and survives a restart. The History and
// the Inbox halves of c11 are held where those reads are built.
func TestARunKeepsItsBoundsAndItsRecord(t *testing.T) {
	t.Parallel()

	t.Run("a fast run stops before its seventh model call", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		words, yes := w.childrenToRaise(t, 7)
		var made atomic.Int64
		scriptDecisions(t, w.server, &scriptedDecisions{yes: yes, seen: func([]byte) { made.Add(1) }})
		w.server.deps.ChangeWriter = scriptedTitles("")
		runPlanner(t, w.server)

		standard := w.settled(t, w.ask(t, goingRunInput{Words: words, Line: "do", Level: "standard"}))
		if strings.HasPrefix(stopReason(standard), "CALL_BUDGET") || made.Load() <= 6 {
			t.Fatalf("the request at Standard made %d decisions and ended %s %q; want it to need more than a fast run's 6 calls",
				made.Load(), standard.State, stopReason(standard))
		}
		made.Store(0)
		fast := w.settled(t, w.ask(t, goingRunInput{Words: words, Line: "do", Level: "fast"}))
		requireStoppedAtBound(t, w, fast, "CALL_BUDGET")
		if got := made.Load(); got != 6 {
			t.Fatalf("a fast run made %d decisions; want 6, and no seventh", got)
		}
	})

	t.Run("a plan that waits gets a new period when it is approved", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}})
		w.server.deps.ChangeWriter = scriptedTitles("")
		runPlanner(t, w.server)
		path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do", Level: "fast"})
		w.reaches(t, path, "waiting")
		planned := runUsedOf(t, w, runIDOf(path))
		seedExec(t, w.db, "a plan that has waited 10 minutes", `update going_runs set created_at = created_at - interval '10 minutes',
			first_step_at = first_step_at - interval '10 minutes', first_text_at = first_text_at - interval '10 minutes'
			where id = $1::uuid`, runIDOf(path))
		w.approve(t, path)
		run := w.settled(t, path)
		if run.State != "done" {
			t.Fatalf("a plan approved after 10 minutes of waiting ended %s %q; want its change made in a new period", run.State, stopReason(run))
		}
		w.requireRowsDone(t, run, 1)
		if used := runUsedOf(t, w, run.ID); used.WorkingMS-planned.WorkingMS >= time.Minute.Milliseconds() {
			t.Fatalf("carrying out the plan added %d ms of work; the time it waited is in no period", used.WorkingMS-planned.WorkingMS)
		}
	})

	t.Run("a restart during a judgment plans the run again from the start", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		var intents atomic.Int64
		counted := func(body []byte) {
			if bytes.Contains(body, []byte(`"op:status"`)) {
				intents.Add(1)
			}
		}
		held := make(chan struct{}, 4)
		script := scriptDecisions(t, w.server, &scriptedDecisions{held: held, left: make(chan struct{}), holdOn: `"op:status"`, seen: counted})
		w.server.deps.ChangeWriter = scriptedTitles("")
		stop := startPausedPlanner(t, w.server)
		path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
		testwait.Receive(t, "the planner's first judgment", held)
		stop()
		if lease := readRunLease(t, w, runIDOf(path)); lease.state != "working" || lease.owner != plannerInstance {
			t.Fatalf("the run whose planner stopped in a judgment is %+v; want it left under the stopped planner's lease", lease)
		}
		endLeases(t, w, runIDOf(path))
		script.Store(&scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}, seen: counted})
		runPlanner(t, w.server)
		if plan := w.reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) != 1 {
			t.Fatalf("the run planned again under its id holds %+v; want the close", plan)
		}
		if got := intents.Load(); got != 2 {
			t.Fatalf("the run asked what the words ask for %d times; want twice, once in each period", got)
		}
	})

	t.Run("a restart between two writes makes each change once", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		titles := []string{"Paint the hull", "Check the anchor chain"}
		var changes []agentwire.PlanChange
		for _, title := range titles {
			changes = append(changes, agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
				"project": commandWitnessProject, "title": title})})
		}
		path, _ := w.propose(t, "file the ship's work", changes...)
		plan := w.readPlan(t, path)
		requireCommandStatus(t, "approve the two changes", w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
		process, restart := context.WithCancel(t.Context())
		defer restart()
		routes, writes, stopping := w.server.goingWrites, new(atomic.Int32), http.NewServeMux()
		stopping.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
			if writes.Add(1) != 1 {
				routes.ServeHTTP(out, r)
				return
			}
			routes.ServeHTTP(httptest.NewRecorder(), r)
			restart()
			WriteJSON(out, http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"})
		})
		w.server.goingWrites = stopping
		agent, first := w.server.agentOf(process)
		agent.Instance, agent.RowTime = "first-owner", time.Hour
		claim, refusal := first.claim(process, agentwire.ClaimRequest{Instance: agent.Instance})
		if refusal != nil || claim.Run == nil {
			t.Fatalf("the first planner claims the approved run: %+v, %v", claim.Run, refusal)
		}
		agent.Work(process, *claim.Run)
		made := func() map[string]int {
			counts := map[string]int{}
			for _, issue := range w.issues(t) {
				counts[issue.title]++
			}
			return counts
		}
		if before := made(); before[titles[0]] != 1 || before[titles[1]] != 0 {
			t.Fatalf("at the restart the changes were made %v; want the first once and the second not yet", before)
		}
		endLeases(t, w, runIDOf(path))
		w.plannerCarriesOut(t, time.Hour)
		w.requireRowsDone(t, w.reaches(t, path, "done"), len(titles))
		after := made()
		for _, title := range titles {
			if after[title] != 1 {
				t.Errorf("%q was made %d times across the restart, want once", title, after[title])
			}
		}
	})

	t.Run("a run goes on when its bar closes", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
		prose := &heldProse{entered: make(chan string, 4), release: make(chan struct{}), titles: `{"issues":[{"title":"Test the navigation beacon"}]}`}
		w.server.deps.ChangeWriter = prose
		runPlanner(t, w.server)
		path := w.ask(t, goingRunInput{Words: "file a beacon test for " + commandWitnessProject, Line: "do"})

		page := httptest.NewServer(w.alice)
		testcleanup.Add(t, page.Close)
		bar, closeBar := context.WithCancel(t.Context())
		request, err := http.NewRequestWithContext(bar, http.MethodGet, page.URL+path+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		stream, err := page.Client().Do(request)
		if err != nil || stream.StatusCode != http.StatusOK {
			t.Fatalf("the bar opens the run's events: %v %v", stream, err)
		}
		testwait.Receive(t, "the run's prose call while the bar is open", prose.entered)
		closeBar()
		_ = stream.Body.Close()
		close(prose.release)
		if plan := w.reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) == 0 {
			t.Fatalf("the run whose bar closed planned %+v; want its plan", plan)
		}
	})

	t.Run("a second person reads none of the run", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}})
		w.server.deps.ChangeWriter = scriptedTitles("")
		runPlanner(t, w.server)
		path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
		w.reaches(t, path, "waiting")
		for _, read := range []struct{ method, path string }{
			{http.MethodGet, path}, {http.MethodGet, path + "/plan"}, {http.MethodGet, path + "/events"},
		} {
			if res := dispatchRequest(t, w.bob, read.method, read.path, nil, ""); res.Code != http.StatusNotFound {
				t.Errorf("a second person's %s %s answered %d %s; want 404", read.method, read.path, res.Code, res.Body)
			}
		}
		follow := dispatchRequest(t, w.bob, http.MethodPost, commandBarRuns, goingRunInput{Words: "and the hull", Line: "do", Continues: runIDOf(path)}, "")
		if follow.Code != http.StatusNotFound {
			t.Errorf("a second person's follow-up of the first's conversation answered %d %s; want 404", follow.Code, follow.Body)
		}
	})

	t.Run("a revoked token stops the run at its next call", func(t *testing.T) {
		t.Parallel()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		token := mintPersonalToken(t, w.alice, "", "command starter", nil)
		var revoke sync.Once
		scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"},
			seen: func([]byte) {
				revoke.Do(func() {
					requireCommandStatus(t, "revoke the token", dispatchRequest(t, w.alice, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil, ""), http.StatusNoContent)
				})
			}})
		w.server.deps.ChangeWriter = scriptedTitles("")
		runPlanner(t, w.server)
		started := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "close " + issue, Line: "do"}, token.Token)
		requireCommandStatus(t, "start a run with a personal token", started, http.StatusCreated)
		run := w.settled(t, commandBarRuns+"/"+decodeBody[struct{ ID string }](t, started).ID)
		if run.State != "stopped" || !strings.HasPrefix(stopReason(run), "TOKEN_REVOKED") {
			t.Fatalf("the run whose token was revoked is %s %q; want it stopped, naming the revoked token", run.State, stopReason(run))
		}
		if run.Plan != nil && len(run.Plan.Rows) > 0 {
			t.Fatalf("the run planned %+v after its token was revoked", run.Plan.Rows)
		}
	})
}
