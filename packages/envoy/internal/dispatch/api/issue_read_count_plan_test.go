package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The request backend starts with generic plans forced; auto_explain observes each request's
// actual plan without executing another measured query.
func TestIssueReadCountKeepsItsCustomPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fixtureHandler, _, deps := newTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: time.Hour})
	fixture := buildFullIssueRead(t, fixtureHandler)
	plans := &explainedStatements{}
	// The handler runs on a request pool (store.OpenRequestPool), which copies connection
	// parameters and OnNotice from the system pool it opens beside but replaces AfterConnect
	// with runAsRequestRole. Pin the pool to one connection with forced generic plans and
	// 4 MB work_mem from startup, then load auto_explain on that request backend inside one
	// transaction under a transaction-local owner switch so the session settings stay loaded
	// while the role returns to dispatch_app on commit. Fixture and identity work stay on
	// database, whose connections report no plans.
	instrumented := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = plans.notice
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
		config.ConnConfig.RuntimeParams["work_mem"] = "4MB"
	})
	requests := storetest.Request(t, instrumented)
	ctx := context.Background()
	// The request pool hands out no connection, so the backend's own state is configured and
	// read through statements under a viewer that sees no project (requestBackend).
	viewed := store.WithViewer(ctx, model.Viewer{})
	setupTx, err := requests.Pool.Begin(viewed)
	if err != nil {
		t.Fatalf("begin the request backend setup: %v", err)
	}
	defer func() { _ = setupTx.Rollback(ctx) }()
	for _, statement := range []string{
		"select set_config('role', 'none', true)",
		"load 'auto_explain'",
		"set auto_explain.log_min_duration = 0",
		"set auto_explain.log_analyze = on",
		"set auto_explain.log_buffers = on",
		"set auto_explain.log_format = json",
		"set auto_explain.log_level = notice",
	} {
		if _, err := setupTx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the request backend: %v", statement, err)
		}
	}
	if err := setupTx.Commit(ctx); err != nil {
		t.Fatalf("commit the request backend setup: %v", err)
	}
	backend := requestBackend(t, requests)
	handlerDeps := deps
	handlerDeps.Store = requests
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler, t.Context(), handlerDeps).Wait)
	var comment string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key,author,body)
		values ($1,'{"kind":"user","id":"alice"}','Cost fixture') returning id::text`, fixture.key).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
		 select $1::uuid,'b'||n,$1::text||'#b'||n,n,'paragraph','sha','excerpt',1,now() from generate_series(1,3000) n where $2 <> ''`,
		`insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
		 select $1::uuid,'b'||n,$1::text||'#b'||n,'issue',$2,'mentions' from generate_series(1,3000) n`,
		`insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
		 select $1::uuid,'noise'||n,$1::text||'#noise'||n,'issue','NOISE-'||n,'mentions' from generate_series(1,10000) n where $2 <> ''`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, comment, fixture.key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `analyze comment_blocks,comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}
	// A no-count read must leave every statement it ran under the generic session plan.
	// Run it before counted reads so their custom counts cannot contaminate this check.
	plans.take(t)
	noCountReq := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key+"?referenced_by_count=none", nil)
	noCountReq.Header.Set("Authorization", "Bearer agent-token")
	noCountResponse := httptest.NewRecorder()
	handler.ServeHTTP(noCountResponse, noCountReq)
	if noCountResponse.Code != http.StatusOK {
		t.Fatalf("no-count read: status %d: %s", noCountResponse.Code, noCountResponse.Body.String())
	}
	noCountPlans := plans.take(t)
	if len(noCountPlans) == 0 {
		t.Fatal("no-count read reported no plans")
	}
	rowSQL := issueRowStatementAt(ctx)
	foundRow := false
	for _, plan := range noCountPlans {
		if plan.backend != backend {
			t.Fatalf("no-count read ran on backend %d, want %d", plan.backend, backend)
		}
		if issueCountStatement(plan.text) {
			t.Fatal("no-count read reported an issue backlink count")
		}
		foundRow = foundRow || plan.text == rowSQL
		var generic, custom int64
		if err := requests.Pool.QueryRow(viewed, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, plan.text).Scan(&generic, &custom); err != nil {
			t.Fatalf("read no-count statement's prepared plans: %v\n%s", err, plan.text)
		}
		if generic == 0 || custom != 0 {
			t.Errorf("no-count statement ran %d generic and %d custom plans, want generic and no custom:\n%s", generic, custom, plan.text)
		}
	}
	if !foundRow {
		t.Fatal("no-count read reported no issue-row plan")
	}
	t.Logf("no-count read: checked %d statements for generic-only planning", len(noCountPlans))

	readCount := func(label string, requestContext context.Context) ([]byte, explainedStatement) {
		t.Helper()
		plans.take(t)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key, nil)
		req.Header.Set("Authorization", "Bearer agent-token")
		if requestContext != nil {
			req = req.WithContext(requestContext)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", label, response.Code, response.Body.String())
		}
		var count explainedStatement
		found := false
		for _, plan := range plans.take(t) {
			if issueCountStatement(plan.text) {
				if found {
					t.Fatalf("%s reported more than one issue backlink plan", label)
				}
				if plan.backend != backend {
					t.Fatalf("%s counted on backend %d, want %d", label, plan.backend, backend)
				}
				count, found = plan, true
			}
		}
		if !found {
			t.Fatalf("%s reported no issue backlink plan", label)
		}
		return bytes.Clone(response.Body.Bytes()), count
	}
	controlContext := refs.WithCountStatement(ctx, refstest.Main1c54deaeStatement(t))
	first, control := readCount("pre-change control", controlContext)
	t.Logf("pre-change control: issue backlink count touched %.0f shared buffers", control.buffers)
	if control.buffers <= 1500 {
		t.Errorf("pre-change control touched %.0f shared buffers, within the 1500 bound", control.buffers)
	}
	const reads = 7
	var countSQL string
	for i := range reads {
		body, plan := readCount("counted read", nil)
		if !bytes.Equal(first, body) {
			t.Fatalf("read %d changed the pre-change answer", i+1)
		}
		if countSQL != "" && countSQL != plan.text {
			t.Fatalf("read %d used a different issue count statement", i+1)
		}
		countSQL = plan.text
		t.Logf("read %d: issue backlink count touched %.0f shared buffers", i+1, plan.buffers)
		if plan.buffers > 1500 {
			t.Errorf("read %d: issue count touched %.0f shared buffers, want at most 1500", i+1, plan.buffers)
		}
	}
	if control.text == countSQL {
		t.Fatal("pre-change control used the current issue count statement")
	}
	var rowGeneric, rowCustom int64
	if err := requests.Pool.QueryRow(viewed, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, rowSQL).Scan(&rowGeneric, &rowCustom); err != nil {
		t.Fatalf("read the issue row's prepared plans: %v", err)
	}
	if rowGeneric == 0 || rowCustom != 0 {
		t.Errorf("issue row ran %d generic and %d custom plans, want generic and no custom", rowGeneric, rowCustom)
	}
	t.Logf("issue row before count: %d generic plans, %d custom plans", rowGeneric, rowCustom)

	// The tuple history makes a 4 MB sort spill while the same custom plan fits in 8 MB.
	// It is added after the buffer-cost comparison so the two controls measure their own fixtures.
	if _, err := database.Pool.Exec(ctx, `insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		select 'block','SORT-2/doc-'||(n/2)::text||'#b1',
		       'mentions','issue',$1,now(),'{"kind":"user","id":"alice"}',0,true
		from generate_series(1,50000) n`, fixture.key); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze graph_tuples`); err != nil {
		t.Fatal(err)
	}
	batch := &pgx.Batch{}
	if err := refs.QueueBacklinkCounts(ctx, batch, model.Actor{}, "issue", []string{fixture.key}, nil, map[string]int{}); err != nil {
		t.Fatal(err)
	}
	if len(batch.QueuedQueries) != 1 || batch.QueuedQueries[0].SQL != countSQL {
		t.Fatal("the independent control did not obtain exactly the issue count statement that ran")
	}
	queued := batch.QueuedQueries[0]
	for _, control := range []struct {
		memory string
		spills bool
	}{
		{memory: "4MB", spills: true},
		{memory: "8MB"},
	} {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, queued.SQL,
			[]string{"set local plan_cache_mode = force_custom_plan", "set local work_mem = '" + control.memory + "'"}, queued.Arguments...)
		var root analyzedNode
		if err := json.Unmarshal(plan, &root); err != nil {
			t.Fatalf("decode independent %s count plan: %v", control.memory, err)
		}
		blocks := root.TempReadBlocks + root.TempWriteBlocks
		t.Logf("independent %s custom plan: %.0f temp blocks", control.memory, blocks)
		if (blocks > 0) != control.spills {
			t.Errorf("independent %s custom plan used %.0f temp blocks; spill wanted %v", control.memory, blocks, control.spills)
		}
	}

	_, plan := readCount("tuple-history read", nil)
	if plan.text != countSQL {
		t.Fatal("the tuple-history read used another issue count statement")
	}
	t.Logf("actual issue count plan: %.0f temp blocks", plan.temp)
	if plan.temp != 0 {
		t.Errorf("the issue read spilled %.0f temp blocks despite its local work_mem", plan.temp)
	}
	var generic, custom int64
	if err := requests.Pool.QueryRow(viewed, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, countSQL).Scan(&generic, &custom); err != nil {
		t.Fatalf("read the issue count's prepared plans: %v", err)
	}
	t.Logf("issue count plans: %d generic, %d custom", generic, custom)
	if generic != 0 || custom < reads+1 {
		t.Errorf("the issue count ran %d generic and %d custom plans, want 0 generic and at least %d custom", generic, custom, reads+1)
	}
	var mode string
	if err := requests.Pool.QueryRow(viewed, `select current_setting('plan_cache_mode')`).Scan(&mode); err != nil || mode != "force_generic_plan" {
		t.Errorf("connection plan mode = %q, error %v; want force_generic_plan", mode, err)
	}
	var workMem string
	if err := requests.Pool.QueryRow(viewed, `select current_setting('work_mem')`).Scan(&workMem); err != nil || workMem != "4MB" {
		t.Errorf("connection work_mem = %q, error %v; want 4MB", workMem, err)
	}
	t.Logf("restored session settings: plan_cache_mode=%s work_mem=%s", mode, workMem)
}
