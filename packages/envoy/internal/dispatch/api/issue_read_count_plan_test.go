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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The count of a large issue remains bounded after pgx's fifth execution, when a connection
// can otherwise replace its custom plan with the generic plan. auto_explain records the plan
// that actually ran, rather than a second execution made solely for the test.
func TestIssueReadCountKeepsItsCustomPlan(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fixtureHandler, _, _ := newTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: time.Hour})
	fixture := buildFullIssueRead(t, fixtureHandler)
	plans := &explainedStatements{}
	single, backend := explainingConnection(t, database, plans,
		"set plan_cache_mode = force_generic_plan", "set work_mem = '4MB'")
	handler, _, _ := newTestServer(t, testServerOptions{store: single, identity: headerIdentity(database), settle: time.Hour})
	ctx := context.Background()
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
	plans.take(t)
	controlReq := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key, nil)
	controlReq.Header.Set("Authorization", "Bearer agent-token")
	controlReq = controlReq.WithContext(refs.WithCountStatement(controlReq.Context(), refstest.Main1c54deaeStatement(t)))
	control := httptest.NewRecorder()
	handler.ServeHTTP(control, controlReq)
	if control.Code != http.StatusOK {
		t.Fatalf("pre-change control: status %d: %s", control.Code, control.Body.String())
	}
	foundControl := false
	for _, plan := range plans.take(t) {
		if issueCountStatement(plan.text) {
			if foundControl || plan.backend != backend {
				t.Fatal("the pre-change control counted the issue more than once or on another connection")
			}
			foundControl = true
			t.Logf("pre-change control: issue backlink count touched %.0f shared buffers", plan.buffers)
			if plan.buffers <= 1500 {
				t.Errorf("pre-change control touched %.0f shared buffers, within the 1500 bound", plan.buffers)
			}
		}
	}
	if !foundControl {
		t.Fatal("the pre-change control reported no issue backlink plan")
	}
	first := bytes.Clone(control.Body.Bytes())
	var countSQL string
	for i := range 7 {
		plans.take(t)
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key, nil)
		req.Header.Set("Authorization", "Bearer agent-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("read %d: status %d: %s", i+1, response.Code, response.Body.String())
		}
		if !bytes.Equal(first, response.Body.Bytes()) {
			t.Fatalf("read %d changed the pre-change answer", i+1)
		}
		found := false
		for _, plan := range plans.take(t) {
			if issueCountStatement(plan.text) {
				if found || plan.backend != backend {
					t.Fatalf("read %d counted the issue more than once or on another connection", i+1)
				}
				found = true
				countSQL = plan.text
				t.Logf("read %d: issue backlink count touched %.0f shared buffers", i+1, plan.buffers)
				if plan.buffers > 1500 {
					t.Errorf("read %d: issue count touched %.0f shared buffers, want at most 1500", i+1, plan.buffers)
				}
			}
		}
		if !found {
			t.Fatalf("read %d reported no issue backlink plan", i+1)
		}
	}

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
	var queued *pgx.QueuedQuery
	for _, candidate := range batch.QueuedQueries {
		if issueCountStatement(candidate.SQL) {
			if queued != nil {
				t.Fatal("the independent control obtained more than one issue count")
			}
			queued = candidate
		}
	}
	if queued == nil || queued.SQL != countSQL {
		t.Fatal("the independent control did not obtain the issue count statement that ran")
	}
	tempBlocks := func(raw json.RawMessage) float64 {
		t.Helper()
		var root struct {
			Read    float64 `json:"Temp Read Blocks"`
			Written float64 `json:"Temp Written Blocks"`
		}
		if err := json.Unmarshal(raw, &root); err != nil {
			t.Fatalf("decode count plan: %v", err)
		}
		return root.Read + root.Written
	}
	for _, control := range []struct {
		memory string
		spills bool
	}{
		{memory: "4MB", spills: true},
		{memory: "8MB"},
	} {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, queued.SQL,
			[]string{"set local plan_cache_mode = force_custom_plan", "set local work_mem = '" + control.memory + "'"}, queued.Arguments...)
		blocks := tempBlocks(plan)
		t.Logf("independent %s custom plan: %.0f temp blocks", control.memory, blocks)
		if (blocks > 0) != control.spills {
			t.Errorf("independent %s custom plan used %.0f temp blocks; spill wanted %v", control.memory, blocks, control.spills)
		}
	}

	plans.take(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+fixture.key, nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("tuple-history read: status %d: %s", response.Code, response.Body.String())
	}
	found := false
	for _, plan := range plans.take(t) {
		if issueCountStatement(plan.text) {
			if found || plan.backend != backend || plan.text != countSQL {
				t.Fatal("the tuple-history read counted the issue more than once, on another connection, or using another statement")
			}
			found = true
			blocks := tempBlocks(plan.plan)
			t.Logf("actual issue count plan: %.0f temp blocks", blocks)
			if blocks != 0 {
				t.Errorf("the issue read spilled %.0f temp blocks despite its local work_mem", blocks)
			}
		}
	}
	if !found {
		t.Fatal("the tuple-history read reported no issue backlink plan")
	}
	var generic, custom int64
	err := single.Pool.QueryRow(ctx, `select generic_plans, custom_plans from pg_prepared_statements where statement = $1`, countSQL).Scan(&generic, &custom)
	if err != nil {
		t.Fatalf("read the issue count's prepared plans: %v", err)
	}
	t.Logf("issue count plans: %d generic, %d custom", generic, custom)
	if generic != 0 || custom < 8 {
		t.Errorf("the issue count ran %d generic and %d custom plans, want 0 generic and at least 8 custom", generic, custom)
	}
	var mode string
	if err := single.Pool.QueryRow(ctx, `show plan_cache_mode`).Scan(&mode); err != nil || mode != "force_generic_plan" {
		t.Errorf("connection plan mode = %q, error %v; want force_generic_plan", mode, err)
	}
	var workMem string
	if err := single.Pool.QueryRow(ctx, `show work_mem`).Scan(&workMem); err != nil || workMem != "4MB" {
		t.Errorf("connection work_mem = %q, error %v; want 4MB", workMem, err)
	}
	t.Logf("restored session settings: plan_cache_mode=%s work_mem=%s", mode, workMem)
}
