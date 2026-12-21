package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// goingRunsRig is a server on the harness's database: its handler, which History is read
// through, and the database the runs are written to as the route that starts a run writes them.
type goingRunsRig struct {
	handler  http.Handler
	database *store.Store
}

func newGoingRunsRig(t *testing.T) goingRunsRig {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	return goingRunsRig{handler: handler, database: database}
}

// run records one ended run of login's, the first of a conversation of its own, and answers its
// id.
func (rig goingRunsRig) run(t *testing.T, login, words string) string {
	t.Helper()
	return rig.follow(t, login, words, "")
}

// follow records one ended run of login's following continues, in its conversation, or the first
// of a conversation of its own where continues is empty, and answers its id.
func (rig goingRunsRig) follow(t *testing.T, login, words, continues string) string {
	t.Helper()
	id := uuid.NewString()
	var follows *string
	if continues != "" {
		follows = &continues
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into going_runs (id, author_login, words, context, conversation_id, continues, level, mode, state, shape, created_at, finished_at)
		values ($1::uuid, $2, $3, '{"path": "/issues/DEMO-12", "project": "DEMO", "issue": "DEMO-12", "block": ""}'::jsonb,
		  coalesce((select coalesce(conversation_id, id) from going_runs where id = $4::uuid), $1::uuid), $4::uuid,
		  'standard', 'ask', 'done', $5, clock_timestamp(), clock_timestamp())
	`, id, login, words, follows, goingRunShape); err != nil {
		t.Fatalf("record the run %q: %v", words, err)
	}
	return id
}

// age moves a run's created_at back by age.
func (rig goingRunsRig) age(t *testing.T, id string, age time.Duration) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update going_runs set created_at = now() - $2::interval where id = $1::uuid
	`, id, age.String()); err != nil {
		t.Fatalf("age the run: %v", err)
	}
}

// touched adds issue to the run's issues, as a request of the run that landed on it does.
func (rig goingRunsRig) touched(t *testing.T, id, issue string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update going_runs set issues = array_append(issues, $2) where id = $1::uuid
	`, id, issue); err != nil {
		t.Fatalf("add %s to the run's issues: %v", issue, err)
	}
}

// list reads GET /api/v1/me/going-runs as login (goingHistory).
func (rig goingRunsRig) list(t *testing.T, login, query string) goingConversationsPage {
	t.Helper()
	return goingHistory(t, rig.handler, login, query)
}

// goingHistory reads History, GET /api/v1/me/going-runs with query, from handler as login.
func goingHistory(t *testing.T, handler http.Handler, login, query string) goingConversationsPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/going-runs"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list %s's conversations%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return decodeBody[goingConversationsPage](t, response)
}

// goingConversationIDs is the id of each conversation of page, in order.
func goingConversationIDs(page goingConversationsPage) []string {
	ids := make([]string, 0, len(page.Rows))
	for _, conversation := range page.Rows {
		ids = append(ids, conversation.ID)
	}
	return ids
}

// A run is stored under its caller and read back by that caller alone, its conversation whose
// run started last first; a second person reads none of it, and the route takes no login that
// could name another.
func TestGoingRunsAreReadByTheirCallerAloneNewestFirst(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	older := rig.run(t, "alice", "what moved yesterday?")
	rig.age(t, older, time.Hour)
	newer := rig.run(t, "alice", "close DEMO-12")

	page := rig.list(t, "alice", "")
	if got := goingConversationIDs(page); !slices.Equal(got, []string{newer, older}) || page.Total != 2 || page.Limit != 50 || page.Offset != 0 {
		t.Fatalf("alice's conversations = %v (total %d, limit %d, offset %d), want [%s %s] newest first on the default page",
			got, page.Total, page.Limit, page.Offset, newer, older)
	}
	if runs := page.Rows[0].Runs; len(runs) != 1 || runs[0].ID != newer || runs[0].Words != "close DEMO-12" ||
		runs[0].Context == nil || runs[0].Context.Issue != "DEMO-12" || runs[0].State != "done" {
		t.Fatalf("the newest conversation holds %+v, want alice's run with its words and context", runs)
	}
	if got := rig.list(t, "alice", "?limit=1&offset=1"); !slices.Equal(goingConversationIDs(got), []string{older}) || got.Total != 2 {
		t.Fatalf("alice's second page of one = %v (total %d), want [%s] of 2", goingConversationIDs(got), got.Total, older)
	}
	if got := rig.list(t, "bob", ""); len(got.Rows) != 0 || got.Total != 0 {
		t.Fatalf("bob reads %v of alice's conversations, want none", goingConversationIDs(got))
	}
	if _, err := readGoingRun(context.Background(), rig.database.Pool, newer, "bob"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("bob reading alice's run by id: %v, want pgx.ErrNoRows", err)
	}
}

// A follow-up is listed in the conversation of the run it follows, its runs newest first, and
// the conversation is listed by its newest run.
func TestGoingRunsAConversationHoldsItsRunsNewestFirst(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	first := rig.run(t, "alice", "which colour are plums?")
	rig.age(t, first, 2*time.Hour)
	other := rig.run(t, "alice", "something else")
	rig.age(t, other, time.Hour)
	next := rig.follow(t, "alice", "and pears?", first)

	page := rig.list(t, "alice", "")
	if got := goingConversationIDs(page); !slices.Equal(got, []string{first, other}) {
		t.Fatalf("alice's conversations = %v, want [%s %s]: the one followed up now first", got, first, other)
	}
	runs := page.Rows[0].Runs
	if len(runs) != 2 || runs[0].ID != next || runs[1].ID != first || runs[0].Continues == nil || *runs[0].Continues != first ||
		runs[0].Conversation != first || runs[1].Conversation != first {
		t.Fatalf("the conversation holds %+v, want the follow-up %s, continuing %s, then %s", runs, next, first, first)
	}
}

// ?issue= keeps the caller's conversations with a run whose landed requests touched the issue,
// and a second person who has no such run reads nothing over the same issue.
func TestGoingRunsIssueFilterReadsThePersonsRunAlone(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	wrote := rig.run(t, "alice", "start DEMO-12")
	rig.touched(t, wrote, "DEMO-12")
	rig.run(t, "alice", "nothing about either")
	bobs := rig.run(t, "bob", "start DEMO-99")
	rig.touched(t, bobs, "DEMO-99")

	if got := goingConversationIDs(rig.list(t, "alice", "?issue=DEMO-12")); !slices.Equal(got, []string{wrote}) {
		t.Fatalf("alice's conversations over DEMO-12 = %v, want the run that wrote it [%s]", got, wrote)
	}
	if got := goingConversationIDs(rig.list(t, "bob", "?issue=DEMO-12")); len(got) != 0 {
		t.Fatalf("bob's conversations over DEMO-12 = %v, want none: the run over it is alice's", got)
	}
	if got := goingConversationIDs(rig.list(t, "alice", "?issue=DEMO-99")); len(got) != 0 {
		t.Fatalf("alice's conversations over DEMO-99 = %v, want none: the run over it is bob's", got)
	}
}

// ?q= keeps the conversations with a run whose words hold the text in any case.
func TestGoingRunsWordsFilter(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	for _, words := range []string{"Start DEMO-1", "start DEMO-2", "start DEMO-3", "start DEMO-4", "what is DEMO-5?"} {
		rig.run(t, "alice", words)
	}
	if got := rig.list(t, "alice", "?q=start%20demo"); len(got.Rows) != 4 || got.Total != 4 {
		t.Fatalf("alice's conversations whose words hold 'start demo' = %v, want the four in any case", goingConversationIDs(got))
	}
	if got := goingConversationIDs(rig.list(t, "alice", "?q=DEMO-5")); len(got) != 1 {
		t.Fatalf("alice's conversations whose words hold DEMO-5 = %v, want one", got)
	}
}

// The line on top a run was started from is written by the route that starts it and read back
// with the run: the start's answer, GET /api/v1/going/runs/{id} and History each carry it. A run
// started with no line (a follow-up typed in the box, the side panel, a Continue) carries null,
// and a line that is none of ask, do and file starts nothing.
func TestGoingRunsRecordTheLineOnTopTheyWereStartedFrom(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	lineOf := func(run goingRun) string {
		if run.Line == nil {
			return "null"
		}
		return *run.Line
	}
	// runs is each run started, by id, with the line it was started from ("null" for none).
	runs := map[string]string{}
	start := func(t *testing.T, want string, body map[string]any) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/runs", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/going/runs %v answered %d %s", body, response.Code, response.Body.String())
		}
		started := decodeBody[goingRun](t, response)
		if got := lineOf(started); got != want {
			t.Errorf("the start of %q answers the line %s, want %s", body["words"], got, want)
		}
		runs[started.ID] = want
	}
	start(t, goingLineDo, map[string]any{"words": "close DEMO-12", "line": goingLineDo})
	start(t, goingLineAsk, map[string]any{"words": "what moved on DEMO-12?", "line": goingLineAsk})
	start(t, goingLineFile, map[string]any{"words": "the export fails", "kind": agentwire.RunNewIssue, "line": goingLineFile})
	start(t, "null", map[string]any{"words": "and its comments"})
	for id, want := range runs {
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/going/runs/"+id, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET the run %s answered %d %s", id, response.Code, response.Body.String())
		}
		if got := lineOf(decodeBody[goingRun](t, response)); got != want {
			t.Errorf("GET the run %s reads the line %s, want %s", id, got, want)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode the run %s: %v", id, err)
		}
		if line, named := raw["line"]; !named || (want == "null" && string(line) != "null") {
			t.Errorf("the run %s answers line as %s (named %v), want it named, null for a run started from no line", id, line, named)
		}
	}
	page := rig.list(t, "alice", "")
	listed := 0
	for _, conversation := range page.Rows {
		for _, run := range conversation.Runs {
			listed++
			if got := lineOf(run); got != runs[run.ID] {
				t.Errorf("History reads the run %s's line as %s, want %s", run.ID, got, runs[run.ID])
			}
		}
	}
	if listed != len(runs) {
		t.Errorf("History lists %d runs, want the %d started", listed, len(runs))
	}

	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/runs", map[string]any{"words": "close DEMO-12", "line": "maybe"}, "alice")
	if response.Code != http.StatusBadRequest || decodeBody[refusalAnswer](t, response).Code != apicode.GoingInput.V1Name() {
		t.Errorf("a run on the line maybe answered %d %s, want 400 %s", response.Code, response.Body.String(), apicode.GoingInput.V1Name())
	}
	if got := rig.list(t, "alice", ""); got.Total != len(runs) {
		t.Errorf("after the refused start alice has %d conversations, want %d: it started nothing", got.Total, len(runs))
	}
}

// A conversation whose newest run is older than seven days is not read, even before the sweep
// deletes it; one inside them is.
func TestGoingRunsOlderThanSevenDaysAreNotReturned(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	old := rig.run(t, "alice", "eight days ago")
	rig.touched(t, old, "DEMO-12")
	rig.age(t, old, 8*24*time.Hour)
	kept := rig.run(t, "alice", "six days ago")
	rig.touched(t, kept, "DEMO-12")
	rig.age(t, kept, 6*24*time.Hour)

	for _, query := range []string{"", "?issue=DEMO-12"} {
		if got := goingConversationIDs(rig.list(t, "alice", query)); !slices.Equal(got, []string{kept}) {
			t.Fatalf("alice's conversations%s = %v, want the 6-day one alone [%s]", query, got, kept)
		}
	}
	if _, err := readGoingRun(context.Background(), rig.database.Pool, old, "alice"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("reading the 8-day run: %v, want pgx.ErrNoRows", err)
	}
}

// The maintenance pass deletes a conversation whose newest run is older than seven days and keeps
// one inside them. The sweep ticks on a fake clock, which the test moves to its first tick once the
// sweep has armed it.
func TestGoingRunsSweepDeletesARunPastSevenDays(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	old := rig.run(t, "alice", "eight days ago")
	rig.age(t, old, 8*24*time.Hour)
	kept := rig.run(t, "alice", "six days ago")
	rig.age(t, kept, 6*24*time.Hour)

	stored := func(id string) bool {
		var count int
		if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from going_runs where id = $1::uuid`, id).Scan(&count); err != nil {
			t.Fatalf("count the run: %v", err)
		}
		return count == 1
	}
	leases := sweepLeases(t, rig.database)
	start := time.Now()
	fake := clocktest.New(start)
	runSweep(t, func(ctx context.Context) {
		runMaintenanceSweepOn(ctx, fake, rig.database.Pool, MaintenanceSweepInterval, leases, nil, nil)
	})
	due := start.Add(MaintenanceSweepInterval)
	fake.AwaitArmedCountAt(t, "the maintenance sweep's first tick", due, 1)
	fake.Set(due)
	waitUntil(t, "the 8-day run deleted by a maintenance pass", func() bool { return !stored(old) })
	if !stored(kept) {
		t.Fatal("the maintenance pass deleted the 6-day run, want it kept")
	}
}

// TestTheReaperEndsOnlyARunPastItsBudgetWithNoLease: the reaper stops a working run whose lease ran
// out longer ago than what was left of its level's working time, so no agent took it up for all the
// time it had left: its person reads it stopped with the time budget's reason, its lease is freed,
// and its stream writes the end frame, which offers Continue. It leaves a working run an agent still
// holds, though that run has spent its working time and started an hour ago; a working run whose
// lease ran out with more of its working time left than has passed since; and a run that waits, is
// queued or is done, though its lease ran out an hour ago.
func TestTheReaperEndsOnlyARunPastItsBudgetWithNoLease(t *testing.T) {
	t.Parallel()
	rig := newGoingRunsRig(t)
	budget := agent.Levels["standard"].Time
	// record stores a standard run of alice's in state, started started ago, that has worked worked
	// of its working time, under a lease that ends leaseEnds from now (that long ago where it is
	// negative), and answers the run and its lease token.
	record := func(t *testing.T, state string, started, worked, leaseEnds time.Duration) (run, token string) {
		t.Helper()
		run, token = uuid.NewString(), uuid.NewString()
		if _, err := rig.database.Pool.Exec(context.Background(), `
			insert into going_runs (id, author_login, words, conversation_id, level, mode, state, shape, created_at, finished_at,
			  budget_used, lease_token, lease_owner, lease_ends_at)
			values ($1::uuid, 'alice', 'tidy DEMO-12', $1::uuid, 'standard', 'ask', $2, $3, now() - make_interval(secs => $4),
			  case when $2 = 'done' then now() end, jsonb_build_object('calls', 3, 'working_ms', $5::bigint, 'tokens', 0),
			  $6::uuid, 'an agent of this test', now() + make_interval(secs => $7))
		`, run, state, goingRunShape, started.Seconds(), worked.Milliseconds(), token, leaseEnds.Seconds()); err != nil {
			t.Fatalf("record a %s run: %v", state, err)
		}
		return run, token
	}
	// read is the run as its person reads it, GET /api/v1/going/runs/{id}.
	read := func(t *testing.T, run string) string {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/going/runs/"+run, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET run %s answered %d %s", run, response.Code, response.Body.String())
		}
		return strings.TrimSpace(response.Body.String())
	}
	// lease is the run's lease token, empty where none holds it.
	lease := func(t *testing.T, run string) string {
		t.Helper()
		var token string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select coalesce(lease_token::text, '') from going_runs where id = $1::uuid
		`, run).Scan(&token); err != nil {
			t.Fatalf("read run %s's lease: %v", run, err)
		}
		return token
	}
	type leftRun struct{ state, run, token, before string }
	// left records a run the reaper must leave, with what its person reads of it before the reaper.
	left := func(t *testing.T, state string, started, worked, leaseEnds time.Duration) leftRun {
		t.Helper()
		run, token := record(t, state, started, worked, leaseEnds)
		return leftRun{state: state, run: run, token: token, before: read(t, run)}
	}
	// kept checks that the reaper left run: its person reads it as before, the same lease holds it,
	// and its stream holds no frame.
	kept := func(t *testing.T, run leftRun) {
		t.Helper()
		if after := read(t, run.run); after != run.before {
			t.Errorf("the %s run reads %s after the reaper, want it as before: %s", run.state, after, run.before)
		}
		if token := lease(t, run.run); token != run.token {
			t.Errorf("the %s run's lease is %q after the reaper, want the lease %s it held", run.state, token, run.token)
		}
		var frames int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select count(*) from going_run_events where run_id = $1::uuid
		`, run.run).Scan(&frames); err != nil || frames != 0 {
			t.Errorf("the %s run holds %d frames (%v) after the reaper, want none", run.state, frames, err)
		}
	}

	// Its lease ran out 2 minutes ago with 1 minute of its working time left.
	overdue, _ := record(t, "working", 10*time.Minute, budget-time.Minute, -2*time.Minute)
	// An agent holds it for another minute: that agent stops it at its bound itself.
	held := left(t, "working", time.Hour, budget, time.Minute)
	// Its lease ran out 30 seconds ago with all but a minute of its working time left.
	inside := left(t, "working", 2*time.Minute, time.Minute, -30*time.Second)
	var others []leftRun
	for _, state := range []string{"waiting", "queued", "done"} {
		others = append(others, left(t, state, time.Hour, budget, -time.Hour))
	}

	if err := reapGoingRuns(context.Background(), rig.database.Pool); err != nil {
		t.Fatalf("reap: %v", err)
	}

	t.Run("a working run with no live lease past its working budget is stopped TIME_BUDGET with an end frame that offers Continue", func(t *testing.T) {
		var run goingRun
		if err := json.Unmarshal([]byte(read(t, overdue)), &run); err != nil {
			t.Fatal(err)
		}
		if run.State != agentwire.StateStopped || run.StopReason == nil || !strings.HasPrefix(*run.StopReason, agent.ReasonTimeBudget+":") || run.FinishedAt == nil {
			t.Fatalf("the overdue run reads %s, stopped by %v, ended at %v; want it stopped with the reason %s, ended", run.State, run.StopReason, run.FinishedAt, agent.ReasonTimeBudget)
		}
		if token := lease(t, overdue); token != "" {
			t.Errorf("the stopped run is held by the lease %s, want it freed", token)
		}
		stream := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/going/runs/"+overdue+"/events", nil, "alice")
		if stream.Code != http.StatusOK {
			t.Fatalf("the run's stream answered %d %s", stream.Code, stream.Body.String())
		}
		var frames []goingStreamFrame
		for _, block := range strings.Split(strings.TrimSpace(stream.Body.String()), "\n\n") {
			var frame goingStreamFrame
			for _, line := range strings.Split(block, "\n") {
				frame.take(line)
			}
			frames = append(frames, frame)
		}
		var end agentwire.EndFrame
		if len(frames) != 1 || frames[0].name != agentwire.FrameEnd || json.Unmarshal([]byte(frames[0].data), &end) != nil ||
			end.State != agentwire.StateStopped || end.Reason != *run.StopReason || !slices.Equal(end.Offers, []string{agentwire.OfferContinue}) {
			t.Errorf("the run's stream wrote %+v, want the one end frame of the stopped run with its reason, offering %s", frames, agentwire.OfferContinue)
		}
	})

	t.Run("a working run whose lease is live is left", func(t *testing.T) { kept(t, held) })

	t.Run("a working run with no lease inside its budget is left", func(t *testing.T) { kept(t, inside) })

	t.Run("a waiting, queued or done run is left", func(t *testing.T) {
		for _, run := range others {
			kept(t, run)
		}
	})
}

// goingRecoverySnapshot reads the whole saved record of run in one database snapshot.
// normalize leaves out only the state, reason and finish time recovery is allowed to change,
// and the new failure frame; every earlier frame and all saved work still participate.
func goingRecoverySnapshot(t *testing.T, database *store.Store, run string, normalize bool) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(t.Context(), `
		select jsonb_build_object(
		  'run', (select case when $2 then to_jsonb(r) - array['state', 'stop_reason', 'finished_at'] else to_jsonb(r) end
		          from going_runs r where id = $1::uuid),
		  'plans', (select jsonb_agg(to_jsonb(p) order by plan) from going_plans p where run_id = $1::uuid),
		  'rows', (select jsonb_agg(to_jsonb(p) order by plan, row) from going_plan_rows p where run_id = $1::uuid),
		  'steps', (select jsonb_agg(to_jsonb(s) order by step) from going_run_steps s where run_id = $1::uuid),
		  'frames', (select jsonb_agg(to_jsonb(e) order by sequence) from going_run_events e
		             where run_id = $1::uuid and (not $2 or not (name = 'end' and data->>'state' = 'failed'))),
		  'grant', (select to_jsonb(g) from going_run_grants g where run_id = $1::uuid)
		)::text
	`, run, normalize).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// goingRecoveryWaitingPlan prepares a real saved model step and an unapproved plan through the
// run and plan APIs. No agent loop races the person's later answer or recovery's pass.
func goingRecoveryWaitingPlan(t *testing.T, rig goingAgentRig, listener *AgentListener) (string, goingPlanAnswer) {
	t.Helper()
	ctx := t.Context()
	response := dispatchRequest(t, rig.mux, http.MethodPost, "/api/v1/going/runs",
		map[string]any{"words": "Retitle the issue.", "mode": goingModeAsk}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the plan's run: %d %s", response.Code, response.Body.String())
	}
	run := decodeBody[goingRun](t, response).ID
	claimed, err := listener.claimOne(ctx, "prior", []string{run}, 0)
	if err != nil || claimed == nil {
		t.Fatalf("claim the plan's run: %+v, %v", claimed, err)
	}
	if _, refusal := listener.step(ctx, agentwire.StepRequest{
		Run: run, LeaseToken: claimed.LeaseToken, Step: 1, Kind: agentwire.StepModel,
		Body: json.RawMessage(`{"reply":"The saved model work."}`), Note: "Saved model work.",
		Frames: []agentwire.Frame{{Name: "text", Data: json.RawMessage(`"The saved model work."`)}},
	}); refusal != nil {
		t.Fatal(refusal)
	}
	issue := createInteractionIssue(t, rig.mux, "DEMO", "The original title", "Context\n").Key
	arguments, err := json.Marshal(retitle(issue, "The approved title"))
	if err != nil {
		t.Fatal(err)
	}
	result := listener.runCall(ctx, agentwire.CallRequest{
		Run: run, LeaseToken: claimed.LeaseToken, Step: 2, Call: 1, Kind: agentwire.KindPlan,
		Proposal: &agentwire.PlanProposal{Summary: "Retitle the issue.", Changes: []agentwire.PlanChange{
			{Tool: "dispatch_issue_update", Arguments: arguments},
		}},
	})
	if result.refusal != nil {
		t.Fatal(result.refusal)
	}
	if _, refusal := listener.end(ctx, agentwire.EndRequest{
		Run: run, LeaseToken: claimed.LeaseToken, State: agentwire.StateWaiting,
	}); refusal != nil {
		t.Fatal(refusal)
	}
	response = dispatchRequest(t, rig.mux, http.MethodGet, "/api/v1/going/runs/"+run+"/plan", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the waiting plan: %d %s", response.Code, response.Body.String())
	}
	plan := decodeBody[goingPlanAnswer](t, response)
	if plan.State != "waiting" || len(plan.Rows) != 1 {
		t.Fatalf("plan = %+v, want one unapproved row", plan)
	}
	return run, plan
}

func TestQueuedRunRecoveryRespectsLiveProcessCapability(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                        string
		peerShape, runShape         int
		peer, lapsed, healthy, kept bool
	}{
		{name: "empty fleet", runShape: goingRunShape},
		{name: "lapsed capable peer", peer: true, lapsed: true, peerShape: goingRunShape, runShape: goingRunShape},
		{name: "live peer with NULL capability", peer: true, runShape: goingRunShape},
		{name: "live capable peer", peer: true, peerShape: goingRunShape, runShape: goingRunShape, kept: true},
		{name: "higher peer shape protects lower run", peer: true, peerShape: goingRunShape + 1, runShape: goingRunShape, kept: true},
		{name: "newer run waits for a reader", runShape: goingRunShape + 1, kept: true},
		{name: "healthy before registry join", runShape: goingRunShape, healthy: true, kept: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			handler, database, _, healthy := newRegisteredTestServer(t, testServerOptions{answerer: &fakeAnswerer{}})
			rig := goingAgentRig{goingWritesRig: goingWritesRig{mux: handler, served: healthy, database: database}}
			listener := &AgentListener{s: healthy, suspects: map[string]bool{}}
			waiting, _ := goingRecoveryWaitingPlan(t, rig, listener)
			working, _ := rig.working(t, "bob", "Another replica is still working.")
			terminal := (goingRunsRig{handler: handler, database: database}).run(t, "alice", "Already finished.")
			run := rig.queued(t, "alice", row.runShape, "Queued before restart.")
			before := goingRecoverySnapshot(t, database, run, false)
			unchanged := map[string]string{}
			for _, id := range []string{waiting, working, terminal} {
				unchanged[id] = goingRecoverySnapshot(t, database, id, false)
			}
			if row.peer {
				rig.exec(t, `
					insert into server_processes (instance, commit, dashboard_build, signing_keys,
					  owner_lock_protocol, going_run_shape, heartbeat_at)
					values (gen_random_uuid(), 'capable-peer', '', array['shared-key'], $1, nullif($2::integer, 0),
					  now() + case when $3 then interval '-1 hour' else interval '1 hour' end)
				`, store.OwnerLockProtocol, row.peerShape, row.lapsed)
			}
			// Distinct pools model two real server processes sharing the registry and run queue.
			_, _, _, unavailable := newRegisteredTestServer(t, testServerOptions{
				store: storetest.SecondProcess(t, database), answerer: &fakeAnswerer{},
				agentUnavailable: contracts.GoingErrorAgentUnavailable + ": the chat quota is unavailable",
			})
			recover := unavailable.recoverGoingRuns
			if row.healthy {
				recover = healthy.recoverGoingRuns
			}
			if err := recover(ctx); err != nil {
				t.Fatal(err)
			}
			for id, want := range unchanged {
				if after := goingRecoverySnapshot(t, database, id, false); after != want {
					t.Fatalf("recovery changed preserved run %s:\nbefore %s\nafter  %s", id, want, after)
				}
			}
			if row.kept {
				if after := goingRecoverySnapshot(t, database, run, false); after != before {
					t.Fatalf("protected queued run changed:\nbefore %s\nafter  %s", before, after)
				}
				if ends := rig.count(t, `select count(*) from going_run_events where run_id = $1::uuid and name = 'end'`, run); ends != 0 {
					t.Fatalf("protected run has %d terminal events", ends)
				}
				if row.runShape <= goingRunShape {
					claimed, err := listener.claimOne(ctx, "healthy-peer", []string{run}, 0)
					if err != nil || claimed == nil || claimed.ID != run {
						t.Fatalf("healthy replica claim = %+v, %v, want %s", claimed, err, run)
					}
					// Recovery must also leave the healthy replica's newly acquired lease alone.
					held := goingRecoverySnapshot(t, database, run, false)
					if err := recover(ctx); err != nil {
						t.Fatal(err)
					}
					if after := goingRecoverySnapshot(t, database, run, false); after != held {
						t.Fatal("recovery changed the healthy replica's live lease")
					}
				}
			} else {
				response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run, nil, "alice")
				stored := decodeBody[goingRun](t, response)
				if response.Code != http.StatusOK || stored.State != agentwire.StateFailed ||
					stored.StopReason == nil || *stored.StopReason != unavailable.deps.AgentUnavailable || stored.FinishedAt == nil {
					t.Fatalf("unserviceable run = %+v, status %d", stored, response.Code)
				}
				if ends := rig.count(t, `select count(*) from going_run_events where run_id = $1::uuid and name = 'end'
					and data->>'state' = 'failed' and data->>'reason' = $2`, run, unavailable.deps.AgentUnavailable); ends != 1 {
					t.Fatalf("unserviceable run has %d matching failure frames, want 1", ends)
				}
			}
		})
	}
}

func TestQueuedRunRecoveryCommitsItsFailureAndFrameTogether(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: &fakeAnswerer{}})
	rig := goingAgentRig{goingWritesRig: goingWritesRig{mux: handler, served: served, database: database}}
	listener := &AgentListener{s: served, suspects: map[string]bool{}}
	run, plan := goingRecoveryWaitingPlan(t, rig, listener)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/going/runs/"+run+"/plan/approve",
		map[string]any{"plan": plan.Plan, "version": plan.Version}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", response.Code, response.Body.String())
	}
	accepted := decodeBody[goingPlanAnswer](t, response)
	if accepted.State != "approved" || len(accepted.Rows) != 1 || accepted.Rows[0].State != "approved" {
		t.Fatalf("accepted plan = %+v", accepted)
	}
	if grants := rig.count(t, `select count(*) from going_run_grants where run_id = $1::uuid`, run); grants != 1 {
		t.Fatalf("approved run has %d grants, want 1", grants)
	}
	var person agentwire.PersonStep
	var body []byte
	if err := database.Pool.QueryRow(ctx, `select body from going_run_steps where run_id = $1::uuid and kind = $2`,
		run, agentwire.StepPerson).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &person); err != nil || person.Plan != plan.Plan || len(person.Approved) != 1 {
		t.Fatalf("saved accepted answer = %+v, %v", person, err)
	}
	before := goingRecoverySnapshot(t, database, run, false)
	work := goingRecoverySnapshot(t, database, run, true)
	watch, err := database.Pool.Dedicated(ctx, "queued-recovery-notifications")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = watch.Close(context.Background()) })
	if _, err := watch.Exec(ctx, "listen "+GoingRunsChannel); err != nil {
		t.Fatal(err)
	}
	_, _, _, unavailable := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SecondProcess(t, database), answerer: &fakeAnswerer{},
		agentUnavailable: contracts.GoingErrorAgentUnavailable + ": the server quarter cannot serve its least call",
	})
	rig.exec(t, `
		create function refuse_handoff_end() returns trigger language plpgsql as $$
		begin
		  if new.name = 'end' then raise exception 'the test refuses the terminal frame'; end if;
		  return new;
		end $$;
		create trigger refuse_handoff_end before insert on going_run_events
		  for each row execute function refuse_handoff_end()
	`)
	if err := unavailable.recoverGoingRuns(ctx); err == nil {
		t.Fatal("recovery succeeded despite the refused terminal frame")
	}
	if after := goingRecoverySnapshot(t, database, run, false); after != before {
		t.Fatalf("refused recovery changed its saved record:\nbefore %s\nafter  %s", before, after)
	}
	rig.exec(t, `drop trigger refuse_handoff_end on going_run_events; drop function refuse_handoff_end()`)
	for range 2 {
		if err := unavailable.recoverGoingRuns(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if after := goingRecoverySnapshot(t, database, run, true); after != work {
		t.Fatalf("recovery changed saved work or the accepted answer:\nbefore %s\nafter  %s", work, after)
	}
	response = dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run, nil, "alice")
	stored := decodeBody[goingRun](t, response)
	if response.Code != http.StatusOK || stored.State != agentwire.StateFailed ||
		stored.StopReason == nil || *stored.StopReason != unavailable.deps.AgentUnavailable || stored.FinishedAt == nil {
		t.Fatalf("recovered run = %+v, status %d", stored, response.Code)
	}
	if ends := rig.count(t, `select count(*) from going_run_events where run_id = $1::uuid and name = 'end'
		and data->>'state' = 'failed'`, run); ends != 1 {
		t.Fatalf("recovery wrote %d failure frames, want exactly 1", ends)
	}
	stream := dispatchRequest(t, handler, http.MethodGet, "/api/v1/going/runs/"+run+"/events", nil, "alice")
	var last goingStreamFrame
	for _, block := range strings.Split(strings.TrimSpace(stream.Body.String()), "\n\n") {
		var frame goingStreamFrame
		for _, line := range strings.Split(block, "\n") {
			frame.take(line)
		}
		last = frame
	}
	var end agentwire.EndFrame
	if stream.Code != http.StatusOK || last.name != agentwire.FrameEnd || json.Unmarshal([]byte(last.data), &end) != nil ||
		end.State != agentwire.StateFailed || end.Reason != unavailable.deps.AgentUnavailable || len(end.Offers) != 0 {
		t.Fatalf("terminal stream = %d %s", stream.Code, stream.Body.String())
	}
	const barrier = "queued-recovery-barrier"
	if _, err := watch.Exec(ctx, "select pg_notify($1, $2)", GoingRunsChannel, barrier); err != nil {
		t.Fatal(err)
	}
	notification, err := watch.WaitForNotification(ctx)
	if err != nil || notification.Payload != barrier {
		t.Fatalf("recovery notified a worker: %+v, %v", notification, err)
	}
}

func TestQueuedRunRecoveryMakesOneBatchOfProgressPerMaintenancePass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: &fakeAnswerer{}})
	rig := goingAgentRig{goingWritesRig: goingWritesRig{mux: handler, served: served, database: database}}
	var runs []string
	for range goingReapBatch + 1 {
		runs = append(runs, rig.queued(t, "alice", goingRunShape, "Queued before restart."))
	}
	// Fix the queue order on the database's clock rather than on insert timing.
	rig.exec(t, `update going_runs r set created_at = now() - interval '1 minute' + n.position * interval '1 millisecond'
		from unnest($1::uuid[]) with ordinality as n(id, position) where r.id = n.id`, runs)
	served.deps.AgentUnavailable = contracts.GoingErrorAgentUnavailable + ": the chat quota is unavailable"
	pass := func(wantFailed, wantQueued int) {
		t.Helper()
		var recoveryErr error
		maintenancePass(ctx, database.Pool, nil, func(ctx context.Context) error {
			recoveryErr = served.recoverGoingRuns(ctx)
			return recoveryErr
		})
		if recoveryErr != nil {
			t.Fatal(recoveryErr)
		}
		if failed := rig.count(t, `select count(*) from going_runs where state = 'failed'`); failed != wantFailed {
			t.Fatalf("failed runs = %d, want %d", failed, wantFailed)
		}
		if queued := rig.count(t, `select count(*) from going_runs where state = 'queued'`); queued != wantQueued {
			t.Fatalf("queued runs = %d, want %d", queued, wantQueued)
		}
		if frames := rig.count(t, `select count(*) from going_run_events where name = 'end'`); frames != wantFailed {
			t.Fatalf("terminal events = %d, want %d", frames, wantFailed)
		}
	}
	peer := uuid.NewString()
	rig.exec(t, `insert into server_processes (instance, commit, dashboard_build, signing_keys,
		owner_lock_protocol, going_run_shape, heartbeat_at)
		values ($1::uuid, 'healthy-peer', '', array['shared-key'], $2, $3, now() + interval '1 hour')`,
		peer, store.OwnerLockProtocol, goingRunShape)
	pass(0, goingReapBatch+1)
	rig.exec(t, `delete from server_processes where instance = $1::uuid`, peer)
	pass(goingReapBatch, 1)
	var queued string
	if err := database.Pool.QueryRow(ctx, `select id::text from going_runs where state = 'queued'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != runs[len(runs)-1] {
		t.Fatalf("first pass left %s, want the last queued run %s", queued, runs[len(runs)-1])
	}
	pass(goingReapBatch+1, 0)
	pass(goingReapBatch+1, 0)
}

func TestRegisterAdvertisesOnlyAvailableGoingRunCapability(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, unavailable string
		noModel           bool
		want              int
	}{
		{name: "available", want: goingRunShape},
		{name: "no model still starts an agent", noModel: true, want: goingRunShape},
		{name: "unavailable", unavailable: contracts.GoingErrorAgentUnavailable + ": unknown quota"},
	} {
		t.Run(row.name, func(t *testing.T) {
			options := testServerOptions{agentUnavailable: row.unavailable}
			if !row.noModel {
				options.answerer = &fakeAnswerer{}
			}
			_, database, deps := newTestServer(t, options)
			lifetime, stop := context.WithCancel(t.Context())
			background := Register(http.NewServeMux(), lifetime, deps)
			testcleanup.Add(t, func() { stop(); background.Wait() })
			registration, err := processes.Register(t.Context(), database.Pool, processes.Instance{
				SigningKeys: []string{"shared-key"}, GoingRunShape: background.GoingRunShape,
				Clock: clocktest.Held(),
			})
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = registration.Deregister(context.Background()) })
			var shape *int
			if err := database.Pool.QueryRow(t.Context(), `select going_run_shape from server_processes where instance = $1`,
				registration.ID).Scan(&shape); err != nil {
				t.Fatal(err)
			}
			if (shape == nil) != (row.want == 0) || (shape != nil && *shape != row.want) {
				t.Fatalf("registered capability = %v, want %d (NULL for 0)", shape, row.want)
			}
		})
	}
}
