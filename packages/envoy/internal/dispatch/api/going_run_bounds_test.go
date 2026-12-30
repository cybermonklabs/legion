package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runLeaseTerm is goingrun's lease term, which this package cannot read.
const runLeaseTerm = 30 * time.Second

// heldProse stands in for the command-bar model. Each call says that it came in and then waits for
// release. A deaf one ignores its call's cancellation and waits for its test to end. bounded says
// whether the last call's context had a deadline.
type heldProse struct {
	entered chan string
	release chan struct{}
	deaf    <-chan struct{}
	titles  string
	bounded atomic.Bool
}

func (h *heldProse) Write(ctx context.Context, _ changeplan.Bound, _, input string) (changeplan.Written, error) {
	_, bounded := ctx.Deadline()
	h.bounded.Store(bounded)
	h.entered <- input
	written := changeplan.Written{Words: h.titles, Tokens: proseTokens}
	if h.deaf != nil {
		select {
		case <-h.release:
		case <-h.deaf:
		}
		return written, nil
	}
	select {
	case <-h.release:
		return written, nil
	case <-ctx.Done():
		return changeplan.Written{}, ctx.Err()
	}
}

// heldDecisions stands in for the decision model. It takes each call and answers none of them,
// counts the calls it holds at once, and keeps the body of each call.
type heldDecisions struct {
	entered  chan struct{}
	inFlight atomic.Int32
	peak     atomic.Int32
	mu       sync.Mutex
	bodies   []string
}

func (h *heldDecisions) saw(words string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, body := range h.bodies {
		if strings.Contains(body, words) {
			return true
		}
	}
	return false
}

func holdDecisions(t *testing.T, served ...*server) *heldDecisions {
	t.Helper()
	h := &heldDecisions{entered: make(chan struct{}, 128)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, string(body))
		h.mu.Unlock()
		now := h.inFlight.Add(1)
		defer h.inFlight.Add(-1)
		for peak := h.peak.Load(); now > peak && !h.peak.CompareAndSwap(peak, now); peak = h.peak.Load() {
		}
		h.entered <- struct{}{}
		<-r.Context().Done()
	}))
	testcleanup.Add(t, provider.Close)
	for _, s := range served {
		s.deps.Decider = &Decider{timeout: time.Hour, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
			Kind: agentloop.SystemOne, BaseURL: provider.URL,
			Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
		}}}
		s.deps.ChangeWriter = scriptedTitles("")
	}
	return h
}

func runIDOf(path string) string { return strings.TrimPrefix(path, commandBarRuns+"/") }

type runLease struct {
	state, token, owner string
	ends                time.Time
	live                bool
	kills               int
	reason              string
}

func readRunLease(t *testing.T, w commandWitness, id string) runLease {
	t.Helper()
	var lease runLease
	if err := w.db.Pool.QueryRow(t.Context(), `select state, coalesce(lease_token::text, ''), coalesce(lease_owner, ''),
		coalesce(lease_ends_at, 'epoch'), coalesce(lease_ends_at > clock_timestamp(), false), kills, coalesce(stop_reason, '')
		from going_runs where id = $1::uuid`, id).Scan(&lease.state, &lease.token, &lease.owner, &lease.ends, &lease.live, &lease.kills, &lease.reason); err != nil {
		t.Fatal(err)
	}
	return lease
}

func runCount(t *testing.T, w commandWitness, query string, args ...any) int {
	t.Helper()
	var n int
	if err := w.db.Pool.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func endLeases(t *testing.T, w commandWitness, ids ...string) {
	t.Helper()
	seedExec(t, w.db, "end the leases, as the 30 s term would", `update going_runs set lease_ends_at = clock_timestamp() - interval '1 second'
		where id = any($1::uuid[])`, ids)
}

func TestAStaleOwnerWritesNothing(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}})
	prose := &heldProse{entered: make(chan string, 4), release: make(chan struct{}), titles: `{"issues":[{"title":"Test the navigation beacon"}]}`}
	w.server.deps.ChangeWriter = prose
	id := runIDOf(w.ask(t, goingRunInput{Words: "file a beacon test for " + commandWitnessProject, Line: "do"}))
	first := w.server.changePlanner(ctx)
	claim, refusal := first.claim(ctx, agentwire.ClaimRequest{Instance: "first-owner"})
	if refusal != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the first owner claims the run: %+v, %v", claim.Run, refusal)
	}
	old := *claim.Run
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		first.workChange(ctx, "first-owner", old)
	}()
	testwait.Receive(t, "the first owner's prose call", prose.entered)

	// The prose call is held for longer than a lease term. The lease stays live only if its
	// renewal goes on beside the call.
	held, start := time.Now(), readRunLease(t, w, id)
	for time.Since(held) < runLeaseTerm+10*time.Second {
		testwait.Span(t, time.Second, "a renewal sends no signal that a test can wait for, so the test reads the lease each second")
		if lease := readRunLease(t, w, id); !lease.live || lease.token != old.LeaseToken {
			t.Fatalf("%s into the held prose call the lease is %+v; want the first owner's live lease", time.Since(held).Round(time.Second), lease)
		}
	}
	if renewed := readRunLease(t, w, id); !renewed.ends.After(start.ends.Add(5 * time.Second)) {
		t.Fatalf("the lease ends at %s, as it did at the start of the call; want it renewed during the call", renewed.ends)
	}

	// Renewal now cannot reach the database, the lease ends, and a second owner takes the run.
	blocker, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.WithoutCancel(ctx))
	if _, err := blocker.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('going_agent:' || $1, 0))`, "first-owner"); err != nil {
		t.Fatal(err)
	}
	endLeases(t, w, id)
	second := w.server.changePlanner(ctx)
	taken, refusal := second.claim(ctx, agentwire.ClaimRequest{Instance: "second-owner"})
	if refusal != nil || taken.Run == nil || taken.Run.ID != id || taken.Run.LeaseToken == old.LeaseToken {
		t.Fatalf("the second owner takes the run: %+v, %v", taken.Run, refusal)
	}
	steps := runCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid`, id)
	close(prose.release)
	testwait.Receive(t, "the first owner to stop", stopped)
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if after := runCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid`, id); after != steps {
		t.Errorf("the first owner saved %d steps after the takeover", after-steps)
	}
	if plans := runCount(t, w, `select count(*) from going_plans where run_id = $1::uuid`, id); plans != 0 {
		t.Errorf("the first owner saved %d plans after the takeover", plans)
	}
	if lease := readRunLease(t, w, id); lease.state != "working" || lease.owner != "second-owner" || lease.token != taken.Run.LeaseToken {
		t.Errorf("after the first owner stopped, the run is %+v; want it at work under the second owner's lease", lease)
	}

	// The same requests, sent under each lease: the old one is refused, the current one is taken.
	next := runCount(t, w, `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, id)
	step := agentwire.StepRequest{Run: id, LeaseToken: old.LeaseToken, Step: next, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: "Late"}
	read := agentwire.CallRequest{Run: id, LeaseToken: old.LeaseToken, Step: next + 1, Call: 1, Kind: agentwire.KindRoute, Tool: "dispatch_whoami"}
	if _, refusal := first.step(ctx, step); refusal == nil || refusal.Code != agentwire.CodeStaleLease {
		t.Errorf("a step under the old lease is answered %v; want %s", refusal, agentwire.CodeStaleLease)
	}
	if _, refusal := first.call(ctx, read); refusal == nil || refusal.Code != agentwire.CodeStaleLease {
		t.Errorf("a call under the old lease is answered %v; want %s", refusal, agentwire.CodeStaleLease)
	}
	step.LeaseToken, read.LeaseToken = taken.Run.LeaseToken, taken.Run.LeaseToken
	if _, refusal := second.step(ctx, step); refusal != nil {
		t.Errorf("a step under the current lease is refused: %v", refusal)
	}
	if answer, refusal := second.call(ctx, read); refusal != nil || answer.Status != http.StatusOK {
		t.Errorf("a call under the current lease is answered %d, %v; want 200", answer.Status, refusal)
	}
}

func TestAStoppedPlannerMakesEachChangeOnce(t *testing.T) {
	t.Parallel()
	titles := []string{"Paint the hull", "Check the anchor chain", "Replace the bilge pump", "Test the navigation beacon",
		"Inspect the life rafts", "Service the main engine", "Renew the harbour permit"}
	const stoppedAt = 3 // the change at which the first planner stops
	for _, tc := range []struct {
		point string
		made  int // the changes made when the first planner has stopped
	}{
		{"before a write", stoppedAt - 1},
		{"during a write", stoppedAt - 1},
		{"after a write's commit", stoppedAt},
	} {
		t.Run(tc.point, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			var changes []agentwire.PlanChange
			for _, title := range titles {
				changes = append(changes, agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
					"project": commandWitnessProject, "title": title})})
			}
			path, _ := w.propose(t, "file the ship's work", changes...)
			id := runIDOf(path)
			plan := w.readPlan(t, path)
			var ticks []commandTick
			for _, row := range plan.Rows {
				ticks = append(ticks, commandTick{Row: row.Number, Tick: true})
			}
			requireCommandStatus(t, "approve the seven changes", w.review(t, path, plan, ticks...), http.StatusOK)

			process, crash := context.WithCancel(t.Context())
			defer crash()
			lost := errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"}
			routes, writes, stopping := w.server.goingWrites, new(atomic.Int32), http.NewServeMux()
			stopping.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if writes.Add(1) != stoppedAt {
					routes.ServeHTTP(out, r)
					return
				}
				switch tc.point {
				case "before a write":
					crash()
					WriteJSON(out, http.StatusInternalServerError, lost)
				case "during a write":
					routes.ServeHTTP(out, r) // waits in the issue's insert until the crash ends its request
				default:
					routes.ServeHTTP(httptest.NewRecorder(), r)
					crash()
					WriteJSON(out, http.StatusInternalServerError, lost)
				}
			})
			w.server.goingWrites = stopping
			const holdKey = 1588018
			var blocker interface{ Rollback(context.Context) error }
			if tc.point == "during a write" {
				seedExec(t, w.db, "hold the third change's insert", `create function hold_third_change() returns trigger language plpgsql as $$
					begin
						if new.title = '`+titles[stoppedAt-1]+`' then perform pg_advisory_xact_lock(`+fmt.Sprint(holdKey)+`); end if;
						return new;
					end $$;
					create trigger hold_third_change before insert on issues for each row execute function hold_third_change()`)
				held, err := w.db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer held.Rollback(context.WithoutCancel(t.Context()))
				if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock($1)`, holdKey); err != nil {
					t.Fatal(err)
				}
				blocker = held
			}

			first := w.server.changePlanner(process)
			first.rowTime = time.Hour
			claim, refusal := first.claim(process, agentwire.ClaimRequest{Instance: "first-owner"})
			if refusal != nil || claim.Run == nil || claim.Run.ID != id {
				t.Fatalf("the first planner claims the approved run: %+v, %v", claim.Run, refusal)
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				first.workChange(process, "first-owner", *claim.Run)
			}()
			if blocker != nil {
				testwait.Until(t, "the third change to wait inside its transaction", func() (int, bool) {
					waiting := runCount(t, w, `select count(*) from pg_locks where locktype = 'advisory' and not granted and objid = $1
						and database = (select oid from pg_database where datname = current_database())`, holdKey)
					return waiting, waiting == 1
				})
				crash()
			}
			testwait.Receive(t, "the first planner to stop", stopped)
			if blocker != nil {
				if err := blocker.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			made := func() map[string]int {
				counts := map[string]int{}
				for _, issue := range w.issues(t) {
					counts[issue.title]++
				}
				return counts
			}
			before := made()
			for at, title := range titles {
				if want := min(1, max(0, tc.made-at)); before[title] != want {
					t.Fatalf("when the first planner stopped, %q was made %d times, want %d", title, before[title], want)
				}
			}
			if lease := readRunLease(t, w, id); lease.state != "working" || lease.owner != "first-owner" {
				t.Fatalf("the stopped planner left the run %+v; want it at work under the first planner's lease", lease)
			}

			endLeases(t, w, id)
			w.plannerCarriesOut(t, time.Hour)
			done := w.reaches(t, path, "done")
			w.requireRowsDone(t, done, len(titles))
			after, keys := made(), map[string]bool{}
			for _, title := range titles {
				if after[title] != 1 {
					t.Errorf("%q was made %d times, want once", title, after[title])
				}
			}
			for _, row := range done.Plan.Rows {
				keys[row.Created] = row.Created != ""
			}
			if len(keys) != len(titles) {
				t.Errorf("the seven changes name %d made issues, want seven: %v", len(keys), keys)
			}
			if landed := runCount(t, w, `select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null`, id); landed != len(titles) {
				t.Errorf("the run kept %d written changes, want %d", landed, len(titles))
			}
		})
	}
}

func TestAPanicInARunStopsNoRequest(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	closeIt := &scriptedDecisions{yes: []string{"op:status"}, picks: map[string]string{"status:" + issue: "done"}}
	script := scriptDecisions(t, w.server, closeIt)
	var readFault, proseFault, writeFault atomic.Bool
	reads, writes := w.server.agentReads, w.server.goingWrites
	w.server.agentReads = faultyReads{reads: reads, fault: &readFault}
	faulty := http.NewServeMux()
	faulty.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writeFault.CompareAndSwap(true, false) {
			panic("a planted fault in a write")
		}
		writes.ServeHTTP(out, r)
	})
	w.server.goingWrites = faulty
	w.server.deps.ChangeWriter = panickingProse{fault: &proseFault, titles: `{"issues":[{"title":"Test the navigation beacon"}]}`}
	runPlanner(t, w.server)

	requireKilled := func(what, path string) {
		t.Helper()
		w.reaches(t, path, "failed")
		if lease := readRunLease(t, w, runIDOf(path)); lease.reason != "AGENT_KILLED: planning the change panicked" {
			t.Errorf("after a panic in %s the run failed with %q; want AGENT_KILLED and its cause", what, lease.reason)
		}
		requireCommandStatus(t, "read the issue after a panic in "+what, dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+issue, nil, ""), http.StatusOK)
	}
	readFault.Store(true)
	requireKilled("a read", w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"}))

	script.Store(&scriptedDecisions{yes: []string{"op:create"}})
	proseFault.Store(true)
	requireKilled("a planning step", w.ask(t, goingRunInput{Words: "file a beacon test for " + commandWitnessProject, Line: "do"}))

	script.Store(closeIt)
	path := w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
	writeFault.Store(true)
	w.approve(t, path)
	requireKilled("an approved write", path)
	if status := runCount(t, w, `select count(*) from issues where key = $1 and status = 'done'`, issue); status != 0 {
		t.Fatalf("the write that panicked closed %s", issue)
	}

	path = w.ask(t, goingRunInput{Words: "close " + issue, Line: "do"})
	w.approve(t, path)
	w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
}

type faultyReads struct {
	reads http.Handler
	fault *atomic.Bool
}

func (f faultyReads) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	if f.fault.CompareAndSwap(true, false) {
		panic("a planted fault in a read")
	}
	f.reads.ServeHTTP(out, r)
}

type panickingProse struct {
	fault  *atomic.Bool
	titles string
}

func (p panickingProse) Write(context.Context, changeplan.Bound, string, string) (changeplan.Written, error) {
	if p.fault.CompareAndSwap(true, false) {
		panic("a planted fault in a prose call")
	}
	return changeplan.Written{Words: p.titles, Tokens: proseTokens}, nil
}

func TestARunThatDoesNotEndFreesItsPlace(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	scriptDecisions(t, w.server, &scriptedDecisions{yes: []string{"op:create"}})
	prose := &heldProse{entered: make(chan string, 16), release: make(chan struct{}), deaf: t.Context().Done(), titles: `{"issues":[{"title":"Test the navigation beacon"}]}`}
	w.server.deps.ChangeWriter = prose
	w.server.deps.Answerer = &answerProse{bounds: make(chan going.Bound, 16)}
	const callTime = time.Second
	runPlanner(t, w.server, func(a *AgentListener) { a.proseTime = callTime })

	var stuck []string
	for _, person := range []http.Handler{w.alice, w.alice, w.bob, w.bob} {
		res := dispatchRequest(t, person, http.MethodPost, commandBarRuns, goingRunInput{Words: "file a beacon test for " + commandWitnessProject, Line: "do"}, "")
		requireCommandStatus(t, "start a run whose prose call never ends", res, http.StatusCreated)
		stuck = append(stuck, decodeBody[struct{ ID string }](t, res).ID)
		testwait.Receive(t, "the run's prose call", prose.entered)
	}
	fifth := w.ask(t, goingRunInput{Words: "what changed this week?", Line: "ask"})

	// The four runs fill the server's places past their prose call's deadline, and their leases stop renewing.
	testwait.Span(t, callTime+time.Second, "a call past its deadline sends no signal that a test can wait for")
	ends := map[string]time.Time{}
	for _, id := range stuck {
		ends[id] = readRunLease(t, w, id).ends
	}
	w.server.goingRunEvents.Wake()
	testwait.Span(t, 500*time.Millisecond, "a renewal that a wake starts sends no signal that a test can wait for")
	for _, id := range stuck {
		if lease := readRunLease(t, w, id); !lease.ends.Equal(ends[id]) || !lease.live {
			t.Fatalf("after its call's deadline a stuck run's lease is %+v, was renewed to end at %s; want it live and not renewed", lease, ends[id])
		}
	}
	if lease := readRunLease(t, w, runIDOf(fifth)); lease.state != "queued" {
		t.Fatalf("the fifth run is %s while four stuck runs hold the places; want it queued", lease.state)
	}

	// Each time the leases end, the planner takes the stuck runs again, oldest first. The third
	// time ends them, and the fifth run gets a place.
	for round := 1; round <= 3; round++ {
		endLeases(t, w, stuck...)
		testwait.Until(t, fmt.Sprintf("the planner to take the stuck runs a %d time", round+1), func() (string, bool) {
			w.server.goingRunEvents.Wake()
			var states []string
			for _, id := range stuck {
				lease := readRunLease(t, w, id)
				states = append(states, fmt.Sprintf("%s after %d stops", lease.state, lease.kills))
				if round < 3 && (lease.kills != round || !lease.live) || round == 3 && lease.state != "failed" {
					return strings.Join(states, " "), false
				}
			}
			return strings.Join(states, " "), true
		})
		if round < 3 {
			for range stuck {
				testwait.Receive(t, "a stuck run's prose call again", prose.entered)
			}
			if lease := readRunLease(t, w, runIDOf(fifth)); lease.state != "queued" {
				t.Fatalf("the fifth run is %s while four stuck runs hold the places; want it queued", lease.state)
			}
		}
	}
	for _, id := range stuck {
		if lease := readRunLease(t, w, id); lease.reason != "AGENT_KILLED: the work on this run stopped three times without an end" {
			t.Errorf("a stuck run ended with %q; want AGENT_KILLED", lease.reason)
		}
	}
	w.reaches(t, fifth, "done")
}

func TestEachBoundOfABackgroundRun(t *testing.T) {
	t.Parallel()
	// R16's numbers. The test names them itself, so that a change of the code's constants fails it.
	const specRunPlaces, specCallSlots, testHold = 4, 16, 3 * time.Second
	started := func(t *testing.T, mux http.Handler, login string) {
		t.Helper()
		res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: "tidy the ferry work", Line: "do"}, login)
		requireCommandStatus(t, "start a run for "+login, res, http.StatusCreated)
	}
	twoServers := func(t *testing.T, logins ...string) (http.Handler, commandWitness, *heldDecisions, []*server) {
		t.Helper()
		mux, db, _, one := newRegisteredTestServer(t, testServerOptions{})
		_, _, _, two := newRegisteredTestServer(t, testServerOptions{store: db})
		seedPeople(t, db, logins...)
		model := holdDecisions(t, one, two)
		slow := func(a *AgentListener) { a.decisionTime = time.Hour }
		runPlanner(t, one, slow)
		runPlanner(t, two, slow)
		return mux, commandWitness{db: db, server: one}, model, []*server{one, two}
	}
	working := func(t *testing.T, w commandWitness, by string) map[string]int {
		t.Helper()
		rows, err := w.db.Pool.Query(t.Context(), `select `+by+`, count(*) from going_runs
			where state = 'working' and lease_ends_at > clock_timestamp() group by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		counts := map[string]int{}
		for rows.Next() {
			var key string
			var n int
			if err := rows.Scan(&key, &n); err != nil {
				t.Fatal(err)
			}
			counts[key] = n
		}
		return counts
	}
	// settle waits for the calls that the runs at work make, and then for a span with no further
	// call. Each wake sends a planner that waits for its claim back to the database at once, so
	// the span does not pass only because a planner still sleeps in its claim wait.
	settle := func(t *testing.T, model *heldDecisions, servers []*server, calls int) {
		t.Helper()
		for range calls {
			testwait.Receive(t, "a run's decision call", model.entered)
		}
		for _, s := range servers {
			s.goingRunEvents.Wake()
		}
		testwait.Quiet(t, "another decision call", model.entered, 3*time.Second,
			"a run that waits for a place makes no call, so only its absence over a span shows it waits")
	}

	t.Run("one person's runs", func(t *testing.T) {
		t.Parallel()
		const alice = "alice@bounds.example"
		mux, w, model, servers := twoServers(t, alice)
		for range 5 {
			started(t, mux, alice)
		}
		settle(t, model, servers, 3)
		if got := working(t, w, "author_login")[alice]; got != 3 {
			t.Fatalf("on two servers %d of one person's 5 runs work, want 3", got)
		}
		for range 18 {
			started(t, mux, alice)
		}
		if queued := runCount(t, w, `select count(*) from going_runs where author_login = $1 and state = 'queued'`, alice); queued != 20 {
			t.Fatalf("the person has %d queued runs, want 20", queued)
		}
		refused := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: "tidy the ferry work", Line: "do"}, alice)
		if refused.Code != http.StatusTooManyRequests || !strings.Contains(refused.Body.String(), apicode.GoingRunQueueFull.Name()) {
			t.Fatalf("the 21st queued run is answered %d %s; want 429 %s", refused.Code, refused.Body, apicode.GoingRunQueueFull.Name())
		}
	})

	t.Run("each server's runs", func(t *testing.T) {
		t.Parallel()
		var people []string
		for i := range 6 {
			people = append(people, fmt.Sprintf("person-%d@bounds.example", i))
		}
		mux, w, model, servers := twoServers(t, people...)
		for _, login := range people {
			started(t, mux, login)
			started(t, mux, login)
		}
		settle(t, model, servers, 2*specRunPlaces)
		by := working(t, w, "lease_owner")
		if len(by) != 2 {
			t.Fatalf("the runs work on %d servers, want 2: %v", len(by), by)
		}
		for owner, n := range by {
			if n != specRunPlaces {
				t.Errorf("server %s works on %d runs, want %d", owner, n, specRunPlaces)
			}
		}
	})

	t.Run("a run with no time limit", func(t *testing.T) {
		t.Parallel()
		for _, held := range []string{"a decision call", "a prose call"} {
			t.Run(held, func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
				titles := `{"issues":[{"title":"Test the navigation beacon"}]}`
				answers := scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}}
				release, entered := make(chan struct{}), make(chan struct{}, 4)
				prose := &heldProse{entered: make(chan string, 4), release: release, titles: titles}
				if held == "a decision call" {
					hold := answers
					hold.held, hold.left, hold.release, hold.holdOn = entered, make(chan struct{}), release, `"op:create"`
					scriptDecisions(t, w.server, &hold)
					w.server.deps.ChangeWriter = scriptedTitles(titles)
				} else {
					scriptDecisions(t, w.server, &answers)
					w.server.deps.ChangeWriter = prose
				}
				runPlanner(t, w.server, func(a *AgentListener) { a.decisionTime = time.Hour })
				path := w.ask(t, goingRunInput{Words: "file a beacon test like " + issue + " for " + commandWitnessProject, Line: "do"})
				id := runIDOf(path)
				if held == "a decision call" {
					testwait.Receive(t, "the held decision call", entered)
				} else {
					testwait.Receive(t, "the held prose call", prose.entered)
				}
				before := readRunLease(t, w, id)
				seedExec(t, w.db, "ask the run a day ago", `update going_runs set created_at = created_at - interval '1 day' where id = $1::uuid`, id)
				testwait.Span(t, testHold, "a run that goes on working sends no signal that a test can wait for")
				testwait.Until(t, "the run's holder to renew its lease", func() (string, bool) {
					w.server.goingRunEvents.Wake()
					lease := readRunLease(t, w, id)
					return fmt.Sprintf("%+v", lease), lease.ends.After(before.ends)
				})
				if err := goingrun.Recover(t.Context(), w.server.deps.Store.Pool); err != nil {
					t.Fatal(err)
				}
				if lease := readRunLease(t, w, id); lease.state != "working" || !lease.live || lease.token != before.token || lease.kills != 0 {
					t.Fatalf("a run asked a day ago and held in %s for %s is %+v; want it working on its lease %s, never taken up or stopped", held, testHold, lease, before.token)
				}
				if prose.bounded.Load() {
					t.Fatal("the prose call of a run worked under a deadline of the run's; want no time limit on a run")
				}
				close(release)
				if plan := w.reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) == 0 {
					t.Fatalf("the run held in %s planned %+v once it was released; want the new issue", held, plan)
				}
			})
		}
	})

	t.Run("calls at once", func(t *testing.T) {
		t.Parallel()
		var people []string
		for i := range 7 {
			people = append(people, fmt.Sprintf("caller-%d@bounds.example", i))
		}
		mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
		seedPeople(t, db, people...)
		model := holdDecisions(t, served)
		w := commandWitness{db: db, server: served}
		planner := runPlanner(t, served, func(a *AgentListener) { a.decisionTime = time.Hour; a.leaseSlots.Store(20) })
		type begun struct{ id, login string }
		byWords := map[string]begun{}
		for _, login := range people {
			for part := range 3 {
				words := fmt.Sprintf("tidy the ferry work of %s part %d", login, part)
				res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Line: "do"}, login)
				requireCommandStatus(t, "start a run for "+login, res, http.StatusCreated)
				byWords[words] = begun{id: decodeBody[struct{ ID string }](t, res).ID, login: login}
			}
		}
		settle(t, model, []*server{served}, specCallSlots)
		if peak, slots := model.peak.Load(), len(planner.slots); peak != specCallSlots || slots != specCallSlots {
			t.Fatalf("%d decision calls ran at once and %d call slots are in use, want %d", peak, slots, specCallSlots)
		}
		if runs := working(t, w, "lease_owner"); len(runs) != 1 || sumOf(runs) != 20 {
			t.Fatalf("the server works on %v runs, want 20 in its 20 places, 4 of them waiting for a call slot", runs)
		}

		var calling begun
		for words, run := range byWords {
			if model.saw(words) {
				calling = run
				break
			}
		}
		if calling.id == "" {
			t.Fatal("no held decision call names the words of a run, so no run can be stopped in its call")
		}
		requireCommandStatus(t, "stop a run in its decision call",
			dispatchRequest(t, mux, http.MethodPut, commandBarRuns+"/"+calling.id+"/state", map[string]string{"state": "stopped"}, calling.login), http.StatusOK)
		testwait.Receive(t, "the 17th decision call, once the stopped run gives its call slot back", model.entered)
		served.goingRunEvents.Wake()
		testwait.Quiet(t, "an 18th decision call", model.entered, 3*time.Second,
			"a run that waits for a call slot makes no call, so only its absence over a span shows it waits")
		if calls, slots := model.inFlight.Load(), len(planner.slots); calls != specCallSlots || slots != specCallSlots {
			t.Fatalf("after one of %d calls stopped, %d decision calls run and %d call slots are in use, want %d", specCallSlots, calls, slots, specCallSlots)
		}
		if ended := runCount(t, w, `select count(*) from going_runs where state not in ('queued', 'working') and id <> $1::uuid`, calling.id); ended != 0 {
			t.Fatalf("%d runs that waited for a call slot ended, want each to wait for its slot", ended)
		}
	})

	t.Run("Continue after a bound", func(t *testing.T) {
		t.Parallel()
		const fastCalls = 6
		w := newCommandWitness(t)
		createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		words, yes := w.childrenToRaise(t, 1)
		child := yes[len(yes)-1]
		var made atomic.Int64
		scriptDecisions(t, w.server, &scriptedDecisions{yes: yes, picks: map[string]string{"priority:" + child: "2"}, seen: func([]byte) { made.Add(1) }})
		w.server.deps.ChangeWriter = scriptedTitles("")
		first := w.ask(t, goingRunInput{Words: words, Line: "do", Level: "fast"})
		setRunCalls(t, w, runIDOf(first), fastCalls-1)
		runPlanner(t, w.server)
		requireStoppedAtBound(t, w, w.settled(t, first), "CALL_BUDGET")
		if got := made.Load(); got != 1 {
			t.Fatalf("a fast run with 1 of its %d calls left made %d decisions, want 1", fastCalls, got)
		}
		next := w.ask(t, goingRunInput{Words: words, Line: "do", Level: "fast", Continues: runIDOf(first)})
		plan := w.reaches(t, next, "waiting").Plan
		if plan == nil || len(plan.Rows) != 1 || plan.Rows[0].Item != child || !strings.Contains(string(plan.Rows[0].After), "2") {
			t.Fatalf("the run that Continue started planned %+v, want %s raised to priority 2", plan, child)
		}
		if used := runUsedOf(t, w, runIDOf(next)); used.Calls == 0 || used.Calls >= fastCalls {
			t.Fatalf("the run that Continue started holds %d model calls, want a budget of its own, not the %d the first run spent", used.Calls, fastCalls)
		}
	})
}

func sumOf(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}
