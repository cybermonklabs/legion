//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	releaseRequestTTL  = time.Hour
	goingRunsAge       = 2 * releaseRequestTTL
	releaseSweepPeriod = time.Second
	headSweepPeriod    = time.Hour
	unknownWrite       = "dispatch_a_write_no_build_of_dispatch_knows"
)

type gatedDecisions struct {
	*plannerDecisions
	url, roots string
	entered    chan struct{}
	mu         sync.Mutex
	gate       chan struct{}
}

func newGatedDecisions(t *testing.T) *gatedDecisions {
	t.Helper()
	d := &gatedDecisions{plannerDecisions: newPlannerDecisions(t), entered: make(chan struct{}, 64)}
	server := httptest.NewTLSServer(http.HandlerFunc(d.serveGated))
	t.Cleanup(server.Close)
	t.Cleanup(d.open)
	d.url = server.URL
	d.roots = filepath.Join(t.TempDir(), "gated-decisions.pem")
	if err := os.WriteFile(d.roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatalf("write the stand-in's certificate: %v", err)
	}
	return d
}

func (d *gatedDecisions) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gate == nil {
		d.gate = make(chan struct{})
	}
}

func (d *gatedDecisions) open() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gate != nil {
		close(d.gate)
		d.gate = nil
	}
}

func (d *gatedDecisions) serveGated(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	gate := d.gate
	d.mu.Unlock()
	if gate != nil {
		select {
		case d.entered <- struct{}{}:
		default:
		}
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
	}
	d.serve(w, r)
}

func goingRunState(t *testing.T, head *dispatchProcess, id string) (string, string) {
	t.Helper()
	var run struct {
		State      string `json:"state"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(head.call(t, http.MethodGet, "/api/v2/going-runs/"+id, "", http.StatusOK), &run); err != nil {
		t.Fatalf("read command-bar run %s: %v", id, err)
	}
	return run.State, run.StopReason
}

func requireGoingRunState(t *testing.T, head *dispatchProcess, id string, want ...string) string {
	t.Helper()
	var state, reason string
	testwait.Eventually(t, "command-bar run "+id+" to be "+strings.Join(want, " or "), func() bool {
		state, reason = goingRunState(t, head, id)
		return slices.Contains(want, state) || state == "failed"
	})
	if !slices.Contains(want, state) {
		t.Fatalf("command-bar run %s is %s (%s); want %s", id, state, reason, strings.Join(want, " or "))
	}
	return state
}

type savedGoingRun struct {
	state  string
	events int
}

func savedRun(t *testing.T, head *dispatchProcess, pool *store.Pool, id string) savedGoingRun {
	t.Helper()
	var saved savedGoingRun
	saved.state, _ = goingRunState(t, head, id)
	if err := pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid`, id).Scan(&saved.events); err != nil {
		t.Fatalf("count the events of run %s: %v", id, err)
	}
	return saved
}

func interactionState(t *testing.T, pool *store.Pool, id string) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(t.Context(), `select coalesce((select state from graph_nodes where kind = 'interaction' and id = $1), '')`, id).Scan(&state); err != nil {
		t.Fatalf("read the interaction node of run %s: %v", id, err)
	}
	return state
}

func ageGoingRecords(t *testing.T, pool *store.Pool, age time.Duration, runs []string) {
	t.Helper()
	ctx := t.Context()
	rows, err := pool.Query(ctx, `
		select c.table_name::text, array_agg(c.column_name::text order by c.ordinal_position)
		from information_schema.columns c
		join information_schema.tables b on b.table_schema = c.table_schema and b.table_name = c.table_name and b.table_type = 'BASE TABLE'
		where c.table_schema = current_schema() and left(c.table_name::text, 6) = 'going_' and c.data_type = 'timestamp with time zone'
		group by c.table_name
		order by c.table_name`)
	if err != nil {
		t.Fatalf("read the going tables' times: %v", err)
	}
	type aged struct {
		name    string
		columns []string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (aged, error) {
		var table aged
		return table, row.Scan(&table.name, &table.columns)
	})
	if err != nil || !slices.ContainsFunc(tables, func(table aged) bool { return table.name == "going_runs" }) {
		t.Fatalf("the going tables with times are %v (%v); want going_runs among them", tables, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, table := range tables {
		sets := make([]string, len(table.columns))
		for i, column := range table.columns {
			name := pgx.Identifier{column}.Sanitize()
			sets[i] = name + " = " + name + " - make_interval(secs => $1)"
		}
		if _, err := tx.Exec(ctx, "update "+pgx.Identifier{table.name}.Sanitize()+" set "+strings.Join(sets, ", "), age.Seconds()); err != nil {
			t.Fatalf("date %s back %s: %v", table.name, age, err)
		}
	}
	if _, err := tx.Exec(ctx, `update graph_nodes set made_at = made_at - make_interval(secs => $1)
		where kind = 'interaction' and id = any($2::text[])`, age.Seconds(), runs); err != nil {
		t.Fatalf("date the runs' interaction nodes back %s: %v", age, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func releaseSwept(t *testing.T, pool *store.Pool) {
	t.Helper()
	var request string
	if err := pool.QueryRow(t.Context(), `
		insert into going_requests (author, project, words, created_at, ends_at)
		values ('{}'::jsonb, '', 'a pause of the bar the previous release sweeps', now() - make_interval(secs => $1), now() - make_interval(secs => $1) + interval '30 seconds')
		returning id::text`, goingRunsAge.Seconds()).Scan(&request); err != nil {
		t.Fatalf("record a going request for the previous release's sweep: %v", err)
	}
	testwait.Eventually(t, "a pass of the previous release's sweep, which deletes a going request "+goingRunsAge.String()+" old", func() bool {
		var left int
		if err := pool.QueryRow(t.Context(), `select count(*) from going_requests where id = $1::uuid`, request).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left == 0
	})
}

func recordRunAtShape(t *testing.T, pool *store.Pool, words string, shape int) string {
	t.Helper()
	ctx := t.Context()
	id := uuid.NewString()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []struct {
		sql       string
		arguments []any
	}{
		{`insert into going_runs (id, author_login, words, conversation_id, level, mode, state, shape, line)
			values ($1::uuid, $2, $3, $1::uuid, 'standard', 'ask', 'queued', $4, 'do')`, []any{id, dispatchTestLogin, words, shape}},
		{`insert into going_run_grants (run_id, kind, login) values ($1::uuid, 'header', $2)`, []any{id, dispatchTestLogin}},
		{`select pg_notify($1, $2)`, []any{goingrun.RunsChannel, id}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.arguments...); err != nil {
			t.Fatalf("record a run at shape %d: %v", shape, err)
		}
	}
	if err := facts.Follow(ctx, tx); err != nil {
		t.Fatalf("give the run at shape %d its graph node: %v", shape, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return id
}

type shownPlan struct {
	Plan    int    `json:"plan"`
	Version string `json:"version"`
}

func readShownPlan(t *testing.T, head *dispatchProcess, id string) shownPlan {
	t.Helper()
	var plan shownPlan
	if err := json.Unmarshal(head.call(t, http.MethodGet, "/api/v2/going-runs/"+id+"/plan", "", http.StatusOK), &plan); err != nil || plan.Plan < 1 {
		t.Fatalf("read the plan of run %s: %+v, %v", id, plan, err)
	}
	return plan
}

func approveFirstRow(t *testing.T, head *dispatchProcess, id string, plan shownPlan) httpAnswer {
	t.Helper()
	body, err := json.Marshal(map[string]any{"decision": "approve", "plan": plan.Plan, "version": plan.Version,
		"rows": []map[string]any{{"row": 0, "tick": true}}})
	if err != nil {
		t.Fatal(err)
	}
	return head.send(t, http.MethodPut, "/api/v2/going-runs/"+id+"/plan-review", string(body), asKeyed(dispatchTestLogin, uuid.NewString()))
}

func errorFrames(t *testing.T, pool *store.Pool, id string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from going_run_events where run_id = $1::uuid and name = 'error'`, id).Scan(&count); err != nil {
		t.Fatalf("count the error frames of run %s: %v", id, err)
	}
	return count
}

// TestARunSurvivesTheReleaseBeforeIt: a run that one build saved goes on, or fails with its reason,
// on the next build (check c25). The previous release and the head serve one database. The previous
// release's maintenance sweep deletes a going request an hour after it was asked, and states gone
// each interaction node of that source whose request is gone. The head's runs, a finished one and
// one whose plan waits, are dated 2 h back with every record of them. After a pass of that sweep
// both are still there as the head saved them, a third run that works while the release sweeps gets
// no error frame, the waiting plan runs on the head when it is approved, and a run saved at a
// going_run_shape above the head's stays unclaimed. Then, on the head alone, a saved plan row that
// names a write the head does not know is refused before it runs, with a reason that names it.
func TestARunSurvivesTheReleaseBeforeIt(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, map[string]string{
		"DISPATCH_TEST_HOOKS":                      "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": releaseSweepPeriod.String(),
	})
	decisions := newGatedDecisions(t)
	head := builds.startCurrent(t, standInGroup("DISPATCH_COMMAND_BAR_MODEL_", "anthropic", map[string]string{
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": headSweepPeriod.String(),
		"DISPATCH_TEST_MODEL_URL":                  modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"issues":[{"title":"Test the harbour beacon"}]}`}}).URL,
		"DISPATCH_DECISION_MODEL":                  "jev-latest",
		"DISPATCH_DECISION_MODEL_ENDPOINT":         decisions.url,
		"DISPATCH_DECISION_MODEL_TOKEN_FILE":       writeFile(t, "decision-token", "two-build-bearer"),
		"SSL_CERT_FILE":                            decisions.roots,
	}))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the head's output:\n%s", head.Output.String())
		}
	})
	pool := builds.database.Pool
	key, _ := head.createIssue(t)
	fileWords := "file a beacon test like " + key + " for STOP"
	create := map[string]string{"project:$0": "STOP"}

	decisions.answer(nil, nil)
	finished := startCommandBarRun(t, head, dispatchTestLogin, "look over "+key, "two-build-finished")
	requireGoingRunState(t, head, finished, "done", "stopped")
	decisions.answer([]string{"op:create"}, create)
	waiting := startCommandBarRun(t, head, dispatchTestLogin, fileWords, "two-build-waiting")
	requireGoingRunState(t, head, waiting, "waiting")
	unknown := startCommandBarRun(t, head, dispatchTestLogin, fileWords, "two-build-unknown")
	requireGoingRunState(t, head, unknown, "waiting")
	kept := map[string]savedGoingRun{finished: savedRun(t, head, pool, finished), waiting: savedRun(t, head, pool, waiting)}
	ageGoingRecords(t, pool, goingRunsAge, []string{finished, waiting, unknown})

	unclaimed := recordRunAtShape(t, pool, fileWords, goingrun.Shape+1)
	decisions.close()
	working := startCommandBarRun(t, head, dispatchTestLogin, fileWords, "two-build-working")
	testwait.Receive(t, "the working run's first decision", decisions.entered)
	releaseSwept(t, pool)
	decisions.open()
	requireGoingRunState(t, head, working, "waiting")
	if frames := errorFrames(t, pool, working); frames != 0 {
		t.Fatalf("the run that worked while the previous release swept holds %d error frames; want none", frames)
	}
	for id, before := range kept {
		if now := savedRun(t, head, pool, id); now != before {
			t.Fatalf("after the previous release's sweep, run %s is %+v; want %+v, as the head saved it", id, now, before)
		}
		if state := interactionState(t, pool, id); state == "gone" || state == "" {
			t.Fatalf("after the previous release's sweep, the interaction node of run %s is %q; want it kept", id, state)
		}
	}
	if answer := approveFirstRow(t, head, waiting, readShownPlan(t, head, waiting)); answer.status != http.StatusOK {
		t.Fatalf("approve the waiting plan on the head: %s", answer)
	}
	requireGoingRunState(t, head, waiting, "done")
	var state string
	var leased bool
	if err := pool.QueryRow(t.Context(), `select state, lease_token is not null from going_runs where id = $1::uuid`, unclaimed).Scan(&state, &leased); err != nil {
		t.Fatalf("read the run at shape %d: %v", goingrun.Shape+1, err)
	}
	if state != "queued" || leased {
		t.Fatalf("the run saved at shape %d is %s (leased %t) after the head worked other runs; want it queued and unclaimed", goingrun.Shape+1, state, leased)
	}

	if err := previous.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("stop the previous release: %v", err)
	}
	previous.WaitExit(t, "the previous release's stop")
	plan := readShownPlan(t, head, unknown)
	if _, err := pool.Exec(t.Context(), `update going_plan_rows set change = jsonb_set(change::jsonb, '{tool}', to_jsonb($2::text))::json
		where run_id = $1::uuid and plan = $3 and row = 0`, unknown, unknownWrite, plan.Plan); err != nil {
		t.Fatalf("name a write no build knows in the saved plan of run %s: %v", unknown, err)
	}
	answer := approveFirstRow(t, head, unknown, plan)
	if answer.status < 400 || answer.status >= 500 || !strings.Contains(string(answer.body), unknownWrite) {
		t.Fatalf("approve a saved row that names %s: %s; want a refusal that names it", unknownWrite, answer)
	}
	if state, _ := goingRunState(t, head, unknown); state != "waiting" {
		t.Fatalf("the run whose saved row names %s is %s after the refusal; want its plan still waiting", unknownWrite, state)
	}
}
