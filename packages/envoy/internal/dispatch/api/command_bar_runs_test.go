package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commandBarRuns = "/api/v2/going-runs"

func startCommandBarRun(t *testing.T, handler http.Handler, login string) string {
	t.Helper()
	res := dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, login)
	if res.Code != http.StatusCreated {
		t.Fatalf("create run: status=%d body=%s", res.Code, res.Body)
	}
	run := decodeBody[struct{ ID, State string }](t, res)
	if run.ID == "" || run.State != "queued" {
		t.Fatalf("created run = %+v, want id and queued state", run)
	}
	return run.ID
}

func TestCommandBarRunCreateReadResumeAndStop(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	run := startCommandBarRun(t, handler, "alice")
	path := commandBarRuns + "/" + run
	res := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if res.Code != http.StatusOK || decodeBody[struct{ Words string }](t, res).Words != "What changed?" {
		t.Fatalf("read run: status=%d body=%s", res.Code, res.Body)
	}
	lease, err := goingrun.Claim(t.Context(), db.Pool, "worker", 1)
	if err != nil || lease == nil || lease.ID != run {
		t.Fatalf("claim run: %+v, %v", lease, err)
	}
	if sequence, err := goingrun.Append(t.Context(), db.Pool, run, lease.LeaseToken, []goingrun.Frame{
		{Name: "text", Data: []byte(`{"text":"first"}`)},
		{Name: "text", Data: []byte(`{"text":"second"}`)},
	}); err != nil || sequence != 2 {
		t.Fatalf("write with live lease: sequence=%d, %v", sequence, err)
	}
	for range 2 {
		res = dispatchRequest(t, handler, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "alice")
		if res.Code != http.StatusOK || decodeBody[struct{ State string }](t, res).State != "stopped" {
			t.Fatalf("stop run: status=%d body=%s", res.Code, res.Body)
		}
	}
	if _, err := goingrun.Append(t.Context(), db.Pool, run, lease.LeaseToken, []goingrun.Frame{
		{Name: "text", Data: []byte(`{"text":"write after stop"}`)},
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("write with stopped run's lease: %v, want no rows", err)
	}
	request := newDispatchRequest(t, http.MethodGet, path+"/events", nil, "alice")
	request.Header.Set("Last-Event-ID", "1")
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, request)
	body := res.Body.String()
	if res.Code != http.StatusOK || strings.Contains(body, "id: 1\n") || !strings.Contains(body, "id: 2\nevent: text\n") || !strings.Contains(body, "id: 3\nevent: end\n") || strings.Count(body, "event: end\n") != 1 {
		t.Fatalf("resume run: status=%d body=%s", res.Code, body)
	}
}

func TestCommandBarRunOwnerAndInputRefusals(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	run := startCommandBarRun(t, handler, "alice")
	path := commandBarRuns + "/" + run
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, path, nil},
		{http.MethodGet, path + "/events", nil},
		{http.MethodPut, path + "/state", map[string]string{"state": "stopped"}},
	} {
		res := dispatchRequest(t, handler, route.method, route.path, route.body, "bob")
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"GOING_RUN_NOT_FOUND"`) {
			t.Errorf("%s %s: status=%d body=%s", route.method, route.path, res.Code, res.Body)
		}
	}
	res := dispatchRequest(t, handler, http.MethodPut, path+"/state", map[string]string{"state": "running"}, "alice")
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"STATE_INVALID"`) {
		t.Errorf("unknown state: status=%d body=%s", res.Code, res.Body)
	}
	res = dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if res.Code != http.StatusOK || decodeBody[struct{ State string }](t, res).State != "queued" {
		t.Fatalf("foreign and invalid state writes must leave the run queued: status=%d body=%s", res.Code, res.Body)
	}
	res = dispatchRequest(t, handler, http.MethodPost, commandBarRuns, map[string]string{"words": "Read this", "mode": "unknown"}, "alice")
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), `"RUN_MODE_UNKNOWN"`) {
		t.Errorf("unknown mode: status=%d body=%s", res.Code, res.Body)
	}
	req := httptest.NewRequest(http.MethodPost, commandBarRuns, strings.NewReader(`{"words":"Read this"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer agent-token")
	res = httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || !strings.Contains(res.Body.String(), `"RUN_NEEDS_PERSON_CREDENTIAL"`) {
		t.Errorf("shared token: status=%d body=%s", res.Code, res.Body)
	}
}

func TestCommandBarRunMaintenanceKeepsYoungRun(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	kept := startCommandBarRun(t, handler, "alice")
	ctx, pool := t.Context(), db.Pool
	if _, err := pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TEST', 'Run retention', 'alice')`); err != nil {
		t.Fatal(err)
	}
	res := dispatchRequest(t, handler, http.MethodPost, commandBarRuns,
		map[string]any{"words": "What changed?", "context": map[string]string{"project": "TEST"}}, "alice")
	if res.Code != http.StatusCreated {
		t.Fatalf("create run to expire: status=%d body=%s", res.Code, res.Body)
	}
	old := decodeBody[struct{ ID string }](t, res).ID
	descendants := priorRunDescendants(t, db, old)
	before, err := graphstore.NodeRevision(ctx, pool, graphstore.KindInteraction, old)
	if err != nil || before == "" {
		t.Fatalf("interaction revision before retention = %q, err=%v", before, err)
	}
	if _, err := pool.Exec(ctx, `update going_runs set created_at = now() - interval '9 days' where id = $1`, old); err != nil {
		t.Fatal(err)
	}
	var legacy string
	if err := pool.QueryRow(ctx, `
		insert into going_runs (id, author_login, words, conversation_id, continues, state, shape, created_at)
		values (gen_random_uuid(), 'alice', 'Continue', $1::uuid, $1::uuid, 'done', 1, now() - interval '8 days')
		returning id::text
	`, old).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	transactionsBefore := len(graphTransactionIDs(t, db))
	head := lockstep.HoldRow(t, db, &lockstep.Hold{Name: "the missing interaction's author head"},
		`select 1 from graph_node_heads where kind = 'person' and id = 'alice' for no key update`)
	call := storetest.SingleConnection(t, db)
	pid := singleConnectionBackend(t, ctx, call)
	blockedCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- goingrun.Sweep(blockedCtx, call.Pool) }()
	if err, returned := storetest.WaitForQueuedBehind(t, head.Tx, pid, done); returned {
		t.Fatalf("sweep answered before its opening plan took the author head: %v", err)
	}
	holder := lockstep.HoldRow(t, db, &lockstep.Hold{Name: "the interaction row while the sweep waits on its plan"},
		graphstore.NodeRowLockSQL+` nowait`, graphstore.KindInteraction, old)
	head.Release()
	if err := testwait.Receive(t, "the sweep to skip the locked interaction", done); err != nil {
		t.Fatalf("sweep with a locked interaction: %v", err)
	}
	if got := len(graphTransactionIDs(t, db)); got != transactionsBefore {
		t.Fatalf("sweep with a locked node committed %d graph transactions", got-transactionsBefore)
	}
	var held int
	if err := pool.QueryRow(ctx, `select count(*) from going_runs where id in ($1::uuid, $2::uuid)`, old, legacy).Scan(&held); err != nil || held != 2 {
		t.Fatalf("sweep with a locked node retained %d of 2 runs, err=%v", held, err)
	}
	holder.Release()
	maintenancePass(t.Context(), db.Pool, nil)
	for _, tc := range []struct {
		id    string
		count int
	}{{kept, 1}, {old, 0}, {legacy, 0}} {
		var count int
		if err := db.Pool.QueryRow(t.Context(), `select count(*) from going_runs where id = $1`, tc.id).Scan(&count); err != nil || count != tc.count {
			t.Errorf("retained run %s: count=%d, want %d: %v", tc.id, count, tc.count, err)
		}
	}
	swept, err := graphstore.NodeRevision(ctx, pool, graphstore.KindInteraction, old)
	if err != nil || swept == "" || swept == before {
		t.Fatalf("interaction revision after retention = %q, previous=%q, err=%v", swept, before, err)
	}
	var writer, service string
	var personal bool
	if err := pool.QueryRow(ctx, `
		select writer_kind, service, person_id is not null or session_id is not null or acting_credential_id is not null or session_proven
		from graph_transactions where id = $1::uuid
	`, swept).Scan(&writer, &service, &personal); err != nil {
		t.Fatal(err)
	}
	if writer != "service" || service != "system:going-sweep" || personal {
		t.Fatalf("retention graph writer = %s %q, personal metadata=%t", writer, service, personal)
	}
	for _, node := range append(descendants,
		graphstore.Node{Kind: graphstore.KindInteraction, ID: old},
		graphstore.Node{Kind: graphstore.KindInteraction, ID: legacy},
	) {
		if state := priorNodeState(t, db, node.Kind, node.ID); state != "gone" {
			t.Errorf("expired node %s/%s state = %q, want gone", node.Kind, node.ID, state)
		}
		last, err := graphstore.NodeRevision(ctx, pool, node.Kind, node.ID)
		if err != nil || last != swept {
			t.Errorf("expired node %s/%s revision = %q, want %q, err=%v", node.Kind, node.ID, last, swept, err)
		}
	}
	if got := len(graphTransactionIDs(t, db)); got != transactionsBefore+1 {
		t.Fatalf("retention committed %d graph transactions, want one", got-transactionsBefore)
	}
	if _, err := pool.Exec(ctx, `
		insert into going_runs (id, author_login, words, state, created_at)
		values ($1::uuid, 'alice', 'Already gone', 'done', now() - interval '8 days')
	`, old); err != nil {
		t.Fatal(err)
	}
	if err := goingrun.Sweep(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from going_runs where id = $1::uuid`, old).Scan(&held); err != nil || held != 0 {
		t.Fatalf("sweep retained %d rows for an already-gone interaction, err=%v", held, err)
	}
	if got := len(graphTransactionIDs(t, db)); got != transactionsBefore+1 {
		t.Errorf("deleting an already-gone run added %d graph transactions", got-transactionsBefore-1)
	}
}
